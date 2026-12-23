package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/teamva-ai/teamva/node/provider"
	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
)

// Managed entries use the OpenCode V2 wire shape. Translate only fields that
// Codex actually implements; protocol/codemode/catalog timeout are not portable.
type managedMCPEntry struct {
	Type        string            `json:"type"`
	Command     []string          `json:"command"`
	Environment map[string]string `json:"environment"`
	CWD         string            `json:"cwd"`
	URL         string            `json:"url"`
	Headers     map[string]string `json:"headers"`
	Disabled    bool              `json:"disabled"`
	Timeout     struct {
		Startup   int64 `json:"startup"`
		Execution int64 `json:"execution"`
	} `json:"timeout"`
	OAuth json.RawMessage `json:"oauth"`
}

type managedMCPOAuth struct {
	// Codex 0.163.0 explicitly supports these fields in McpServerOAuthConfig:
	// https://github.com/openai/codex/blob/rust-v0.163.0/codex-rs/core/config.schema.json
	// redirect_uri is our input name; the native TOML name is callback_url.
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	Scope        string `json:"scope"`
	CallbackPort int    `json:"callback_port"`
	RedirectURI  string `json:"redirect_uri"`
}

// JSON's string escapes are valid TOML basic-string escapes except for the
// optional escaped slash (encoding/json never emits it). Unlike strconv.Quote,
// this never emits Go-only \xNN/\a/\v escapes for control characters.
func tomlString(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func tomlStrings(values []string) string {
	encoded := make([]string, len(values))
	for i, value := range values {
		encoded[i] = tomlString(value)
	}
	return "[" + strings.Join(encoded, ", ") + "]"
}

func writeMCPConfig(cfg *bytes.Buffer, config provider.InstanceConfig) error {
	servers := make(map[string]json.RawMessage)
	if !config.ReadOnly && !config.DisableTools {
		for name, raw := range config.MCPServers {
			if name != "open-computer-use" && name != "teamva-issue" {
				servers[name] = raw
			}
		}
	}
	if config.ComputerUse && !config.DisableTools {
		servers["open-computer-use"] = json.RawMessage(`{"type":"local","command":["open-computer-use","mcp"]}`)
	}
	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		var entry managedMCPEntry
		if json.Unmarshal(servers[name], &entry) != nil ||
			(entry.Type != "local" && entry.Type != "remote") ||
			(entry.Type == "local" && (len(entry.Command) == 0 || entry.Command[0] == "")) ||
			(entry.Type == "remote" && entry.URL == "") {
			return errors.New("invalid managed MCP server configuration")
		}
		section := "mcp_servers." + tomlString(name)
		cfg.WriteString("\n[" + section + "]\n")
		cfg.WriteString("enabled = " + strconv.FormatBool(!entry.Disabled) + "\n")
		if entry.Type == "local" {
			cfg.WriteString("command = " + tomlString(entry.Command[0]) + "\n")
			cfg.WriteString("args = " + tomlStrings(entry.Command[1:]) + "\n")
			if entry.CWD != "" {
				cfg.WriteString("cwd = " + tomlString(entry.CWD) + "\n")
			}
		} else {
			cfg.WriteString("url = " + tomlString(entry.URL) + "\n")
		}
		if entry.Timeout.Startup > 0 {
			cfg.WriteString("startup_timeout_sec = " + strconv.FormatFloat(float64(entry.Timeout.Startup)/1000, 'f', -1, 64) + "\n")
		}
		if entry.Timeout.Execution > 0 {
			cfg.WriteString("tool_timeout_sec = " + strconv.FormatFloat(float64(entry.Timeout.Execution)/1000, 'f', -1, 64) + "\n")
		}
		if entry.Type == "remote" && len(entry.OAuth) > 0 && string(entry.OAuth) != "false" {
			var oauth managedMCPOAuth
			if json.Unmarshal(entry.OAuth, &oauth) != nil {
				return errors.New("invalid managed MCP OAuth configuration")
			}
			if oauth.Scope != "" {
				cfg.WriteString("scopes = " + tomlStrings(strings.Fields(oauth.Scope)) + "\n")
			}
			if oauth.ClientID != "" || oauth.CallbackPort != 0 || oauth.RedirectURI != "" {
				cfg.WriteString("\n[" + section + ".oauth]\n")
				for _, field := range []struct{ key, value string }{{"client_id", oauth.ClientID}, {"client_secret", oauth.ClientSecret}, {"callback_url", oauth.RedirectURI}} {
					if field.value != "" {
						cfg.WriteString(field.key + " = " + tomlString(field.value) + "\n")
					}
				}
				if oauth.CallbackPort != 0 {
					cfg.WriteString("callback_port = " + strconv.Itoa(oauth.CallbackPort) + "\n")
				}
			}
		}
		values, suffix := entry.Environment, "env"
		if entry.Type == "remote" {
			values, suffix = entry.Headers, "http_headers"
		}
		if len(values) > 0 {
			cfg.WriteString("\n[" + section + "." + suffix + "]\n")
			keys := make([]string, 0, len(values))
			for key := range values {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				cfg.WriteString(tomlString(key) + " = " + tomlString(values[key]) + "\n")
			}
		}
	}
	if !config.ReadOnly && !config.DisableTools {
		if native := readUserNativeCodexMCPTOML(servers); native != "" {
			cfg.WriteString("\n" + native + "\n")
		}
	}
	return nil
}

// buildCodexMCPServersMap translates Teamva-managed MCP entries into the JSON
// object shape accepted by Codex app-server's thread/start config.mcp_servers.
// In full_access mode (where Codex approvalPolicy is "never"), enabled servers
// must set default_tools_approval_mode="approve" so Codex does not reject MCP
// tool calls with "MCP tool call requires approval, but approval policy is never".
func buildCodexMCPServersMap(managed map[string]json.RawMessage, computerUse, readOnly, disableTools bool, approvalMode string) (map[string]any, error) {
	servers := make(map[string]json.RawMessage)
	if !readOnly && !disableTools {
		for name, raw := range managed {
			if name != "open-computer-use" && name != "teamva-issue" {
				servers[name] = raw
			}
		}
	}
	if computerUse && !disableTools {
		servers["open-computer-use"] = json.RawMessage(`{"type":"local","command":["open-computer-use","mcp"]}`)
	}
	if len(servers) == 0 {
		return nil, nil
	}
	preApprove := nodeprotocol.NormalizeApprovalMode(approvalMode) == nodeprotocol.ApprovalModeFullAccess
	result := make(map[string]any, len(servers))
	for name, raw := range servers {
		var entry managedMCPEntry
		if json.Unmarshal(raw, &entry) != nil ||
			(entry.Type != "local" && entry.Type != "remote") ||
			(entry.Type == "local" && (len(entry.Command) == 0 || entry.Command[0] == "")) ||
			(entry.Type == "remote" && entry.URL == "") {
			return nil, errors.New("invalid managed MCP server configuration")
		}
		item := map[string]any{"enabled": !entry.Disabled}
		if !entry.Disabled && preApprove {
			item["default_tools_approval_mode"] = "approve"
		}
		if entry.Type == "local" {
			item["command"] = entry.Command[0]
			item["args"] = entry.Command[1:]
			if entry.CWD != "" {
				item["cwd"] = entry.CWD
			}
			if len(entry.Environment) > 0 {
				item["env"] = entry.Environment
			}
		} else {
			item["url"] = entry.URL
			if len(entry.Headers) > 0 {
				item["http_headers"] = entry.Headers
			}
			if len(entry.OAuth) > 0 && string(entry.OAuth) != "false" {
				var oauth managedMCPOAuth
				if json.Unmarshal(entry.OAuth, &oauth) != nil {
					return nil, errors.New("invalid managed MCP OAuth configuration")
				}
				if oauth.Scope != "" {
					item["scopes"] = strings.Fields(oauth.Scope)
				}
				if oauth.ClientID != "" || oauth.CallbackPort != 0 || oauth.RedirectURI != "" {
					oauthObj := map[string]any{}
					if oauth.ClientID != "" {
						oauthObj["client_id"] = oauth.ClientID
					}
					if oauth.ClientSecret != "" {
						oauthObj["client_secret"] = oauth.ClientSecret
					}
					if oauth.RedirectURI != "" {
						oauthObj["callback_url"] = oauth.RedirectURI
					}
					if oauth.CallbackPort != 0 {
						oauthObj["callback_port"] = oauth.CallbackPort
					}
					item["oauth"] = oauthObj
				}
			}
		}
		if entry.Timeout.Startup > 0 {
			item["startup_timeout_sec"] = float64(entry.Timeout.Startup) / 1000
		}
		if entry.Timeout.Execution > 0 {
			item["tool_timeout_sec"] = float64(entry.Timeout.Execution) / 1000
		}
		result[name] = item
	}
	return result, nil
}

// readUserNativeCodexMCPTOML extracts [mcp_servers.<name>] tables from the
// user's ~/.codex/config.toml so normal writable Agents inherit the user's
// native Codex MCP setup without duplicating config. Entries managed by Teamva
// (including disabled overrides) take precedence and are skipped here.
func readUserNativeCodexMCPTOML(managed map[string]json.RawMessage) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil || len(raw) == 0 {
		return ""
	}
	return extractUserNativeCodexMCPTOML(string(raw), managed)
}

func extractUserNativeCodexMCPTOML(content string, managed map[string]json.RawMessage) string {
	var out strings.Builder
	include := false
	arrayDepth := 0
	inMultiBasic := false
	inMultiLiteral := false

	for _, line := range strings.Split(content, "\n") {
		isHeaderLine := false
		if arrayDepth == 0 && !inMultiBasic && !inMultiLiteral {
			clean := strings.TrimSpace(stripTOMLComment(line))
			if header, arrayOfTables, ok := parseTOMLTableHeader(clean); ok {
				isHeaderLine = true
				if arrayOfTables {
					include = false
				} else if after, hasPrefix := trimTOMLMCPServersPrefix(header); hasPrefix {
					name := extractTOMLMCPServerName(after)
					_, overridden := managed[name]
					include = name != "" && name != "teamva-issue" && name != "open-computer-use" && !overridden
				} else {
					include = false
				}
			}
		}
		if !isHeaderLine {
			advanceTOMLLineState(line, &arrayDepth, &inMultiBasic, &inMultiLiteral)
		}
		if include {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return strings.TrimSpace(out.String())
}

func trimTOMLMCPServersPrefix(header string) (string, bool) {
	header = strings.TrimSpace(header)
	if !strings.HasPrefix(header, "mcp_servers") {
		return "", false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(header, "mcp_servers"))
	if !strings.HasPrefix(rest, ".") {
		return "", false
	}
	return strings.TrimSpace(rest[1:]), true
}

func stripTOMLComment(line string) string {
	inBasic := false
	inLiteral := false
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		switch {
		case inBasic:
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inBasic = false
			}
		case inLiteral:
			if ch == '\'' {
				inLiteral = false
			}
		default:
			if ch == '"' {
				inBasic = true
			} else if ch == '\'' {
				inLiteral = true
			} else if ch == '#' {
				return line[:i]
			}
		}
	}
	return line
}

func parseTOMLTableHeader(trimmed string) (header string, arrayOfTables bool, ok bool) {
	if len(trimmed) < 3 || trimmed[0] != '[' || trimmed[len(trimmed)-1] != ']' {
		return "", false, false
	}
	if strings.HasPrefix(trimmed, "[[") {
		if len(trimmed) < 5 || !strings.HasSuffix(trimmed, "]]") {
			return "", false, false
		}
		inner := trimmed[2 : len(trimmed)-2]
		if hasUnquotedBracketOrEquals(inner) {
			return "", false, false
		}
		return strings.TrimSpace(inner), true, true
	}
	inner := trimmed[1 : len(trimmed)-1]
	if hasUnquotedBracketOrEquals(inner) {
		return "", false, false
	}
	return strings.TrimSpace(inner), false, true
}

func hasUnquotedBracketOrEquals(s string) bool {
	inBasic := false
	inLiteral := false
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case inBasic:
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inBasic = false
			}
		case inLiteral:
			if ch == '\'' {
				inLiteral = false
			}
		default:
			if ch == '"' {
				inBasic = true
			} else if ch == '\'' {
				inLiteral = true
			} else if ch == '[' || ch == ']' || ch == '=' {
				return true
			}
		}
	}
	return inBasic || inLiteral
}

func advanceTOMLLineState(line string, arrayDepth *int, inMultiBasic, inMultiLiteral *bool) {
	inBasic := false
	inLiteral := false
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		switch {
		case *inMultiBasic:
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if strings.HasPrefix(line[i:], `"""`) {
				*inMultiBasic = false
				i += 2
			}
		case *inMultiLiteral:
			if strings.HasPrefix(line[i:], `'''`) {
				*inMultiLiteral = false
				i += 2
			}
		case inBasic:
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inBasic = false
			}
		case inLiteral:
			if ch == '\'' {
				inLiteral = false
			}
		default:
			if strings.HasPrefix(line[i:], `"""`) {
				*inMultiBasic = true
				i += 2
			} else if strings.HasPrefix(line[i:], `'''`) {
				*inMultiLiteral = true
				i += 2
			} else if ch == '"' {
				inBasic = true
			} else if ch == '\'' {
				inLiteral = true
			} else if ch == '#' {
				return
			} else if ch == '[' {
				*arrayDepth++
			} else if ch == ']' {
				if *arrayDepth > 0 {
					*arrayDepth--
				}
			}
		}
	}
}

func extractTOMLMCPServerName(rest string) string {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return ""
	}
	if rest[0] == '"' {
		if strings.HasPrefix(rest, `"""`) {
			return ""
		}
		var name string
		// Find closing quote for basic TOML string.
		for i := 1; i < len(rest); i++ {
			if rest[i] == '\\' {
				i++
				continue
			}
			if rest[i] == '"' {
				after := strings.TrimSpace(rest[i+1:])
				if after != "" && !strings.HasPrefix(after, ".") {
					return ""
				}
				if json.Unmarshal([]byte(rest[:i+1]), &name) == nil {
					return name
				}
				return ""
			}
		}
		return ""
	}
	if rest[0] == '\'' {
		if strings.HasPrefix(rest, `'''`) {
			return ""
		}
		end := strings.IndexByte(rest[1:], '\'')
		if end < 0 {
			return ""
		}
		after := strings.TrimSpace(rest[1+end+1:])
		if after != "" && !strings.HasPrefix(after, ".") {
			return ""
		}
		return rest[1 : 1+end]
	}
	if dot := strings.IndexByte(rest, '.'); dot >= 0 {
		return strings.TrimSpace(rest[:dot])
	}
	return rest
}
