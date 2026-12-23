package pi

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/teamva-ai/teamva/node/provider"
	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
)

const (
	extensionFilename  = "teamva-extension.ts"
	managedMCPFilename = "pi-mcp.json"

	maxSkillContentBytes = 16 * 1024
	maxTotalSkillsBytes  = 64 * 1024
)

type managedMCPEntry struct {
	Type        string            `json:"type"`
	Command     []string          `json:"command,omitempty"`
	Environment map[string]string `json:"environment,omitempty"`
	CWD         string            `json:"cwd,omitempty"`
	URL         string            `json:"url,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Disabled    bool              `json:"disabled,omitempty"`
}

type stagedMCPServer struct {
	Name        string            `json:"name"`
	Type        string            `json:"type"`
	Command     []string          `json:"command,omitempty"`
	Environment map[string]string `json:"environment,omitempty"`
	CWD         string            `json:"cwd,omitempty"`
	URL         string            `json:"url,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Disabled    bool              `json:"disabled,omitempty"`
}

func Definition(metadata provider.Metadata) provider.Definition {
	return provider.Definition{
		Metadata:    metadata,
		NewProbe:    func(executable string) (provider.Adapter, error) { return New(executable), nil },
		NewInstance: newInstance,
		Configure:   WriteConfig,
	}
}

func newInstance(options provider.InstanceOptions) (provider.Adapter, error) {
	if options.ConfigDir != "" {
		if err := WriteConfig(options.ConfigDir, options.Config); err != nil {
			return nil, fmt.Errorf("write pi config: %w", err)
		}
	}

	client := New(options.Executable)
	client.configDir = options.ConfigDir
	client.readOnly = options.Config.ReadOnly
	client.disableTools = options.Config.DisableTools
	client.computerUse = options.Config.ComputerUse && !options.Config.DisableTools
	client.writableRepositories = provider.CanonicalWritableRepositories(options.Config.WritableRepositories)

	// Build effective system prompt (SystemPrompt + WorkspaceInstructions +
	// DisableTools bound-skill instruction fallback).
	client.skills = append([]nodeprotocol.SkillPayload(nil), options.Config.Skills...)
	client.systemPrompt = composeSystemPrompt(options.ConfigDir, options.Config)

	if !options.Config.DisableTools && options.ConfigDir != "" {
		for _, skill := range options.Config.Skills {
			slug := strings.TrimSpace(skill.Slug)
			if slug == "" {
				continue
			}
			skillDir := filepath.Join(options.ConfigDir, "skills", provider.SafePathSegment(slug))
			if info, err := os.Stat(skillDir); err == nil && info.IsDir() {
				client.skillDirs = append(client.skillDirs, skillDir)
			}
		}
	}

	dataDir := options.DataDir
	if dataDir == "" && options.ConfigDir != "" {
		dataDir = filepath.Join(options.ConfigDir, "data")
	}
	if dataDir != "" {
		if err := ensurePrivateRealDir(dataDir); err != nil {
			return nil, fmt.Errorf("prepare pi data home: %w", err)
		}
		agentDir := filepath.Join(dataDir, "pi-agent")
		if err := ensurePrivateRealDir(agentDir); err != nil {
			return nil, fmt.Errorf("prepare pi agent dir: %w", err)
		}
		sessionDir := filepath.Join(dataDir, "sessions")
		if err := ensurePrivateRealDir(sessionDir); err != nil {
			return nil, fmt.Errorf("prepare pi session dir: %w", err)
		}
		client.dataDir = dataDir
		client.agentDir = agentDir
		client.sessionDir = sessionDir
		linkUserPiFiles(agentDir)
	}

	return client, nil
}

func WriteConfig(configDir string, config provider.InstanceConfig) error {
	if configDir == "" {
		return nil
	}
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return err
	}
	if err := writePrivateFile(filepath.Join(configDir, "AGENTS.md"), []byte("# Agent Instructions\n\n"+config.SystemPrompt+"\n")); err != nil {
		return err
	}

	extPath := filepath.Join(configDir, extensionFilename)
	mcpPath := filepath.Join(configDir, managedMCPFilename)

	if config.DisableTools {
		_ = os.Remove(extPath)
		_ = os.Remove(mcpPath)
		return nil
	}

	if err := writePrivateFile(extPath, []byte(teamvaExtensionSource)); err != nil {
		return err
	}

	servers, err := buildStagedMCPServers(config.MCPServers, config.ComputerUse, config.ReadOnly, config.DisableTools)
	if err != nil {
		return err
	}
	if len(servers) == 0 {
		if err := os.Remove(mcpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	encoded, err := json.MarshalIndent(servers, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(mcpPath, encoded)
}

func buildStagedMCPServers(
	managed map[string]json.RawMessage,
	computerUse, readOnly, disableTools bool,
) ([]stagedMCPServer, error) {
	if disableTools {
		return nil, nil
	}
	rawServers := make(map[string]json.RawMessage)
	if !readOnly {
		for name, raw := range managed {
			if name == "open-computer-use" || name == "teamva-issue" {
				continue
			}
			rawServers[name] = raw
		}
	}
	if computerUse {
		rawServers["open-computer-use"] = json.RawMessage(`{"type":"local","command":["open-computer-use","mcp"]}`)
	}
	if len(rawServers) == 0 {
		return nil, nil
	}

	names := make([]string, 0, len(rawServers))
	for name := range rawServers {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]stagedMCPServer, 0, len(names))
	for _, name := range names {
		var entry managedMCPEntry
		if err := json.Unmarshal(rawServers[name], &entry); err != nil {
			return nil, errors.New("invalid managed MCP server configuration")
		}
		if (entry.Type != "local" && entry.Type != "remote") ||
			(entry.Type == "local" && (len(entry.Command) == 0 || strings.TrimSpace(entry.Command[0]) == "")) ||
			(entry.Type == "remote" && strings.TrimSpace(entry.URL) == "") {
			return nil, errors.New("invalid managed MCP server configuration")
		}
		if entry.Disabled {
			continue
		}
		out = append(out, stagedMCPServer{
			Name:        name,
			Type:        entry.Type,
			Command:     entry.Command,
			Environment: entry.Environment,
			CWD:         entry.CWD,
			URL:         entry.URL,
			Headers:     entry.Headers,
		})
	}
	return out, nil
}

func composeSystemPrompt(configDir string, config provider.InstanceConfig) string {
	var sections []string
	if sp := strings.TrimSpace(config.SystemPrompt); sp != "" {
		sections = append(sections, sp)
	}
	if wsPath := strings.TrimSpace(config.WorkspaceInstructions); wsPath != "" {
		if raw, err := os.ReadFile(wsPath); err == nil {
			if ws := strings.TrimSpace(string(raw)); ws != "" {
				sections = append(sections, ws)
			}
		}
	}
	// When DisableTools is active, `--no-skills` and `--no-tools` prevent Pi
	// from discovering or reading SKILL.md files via tools, while the Provider
	// contract permits bound Skills to contribute pure instruction text.
	if config.DisableTools && configDir != "" && len(config.Skills) > 0 {
		if skillsBlock := buildInlineSkillsPrompt(configDir, config.Skills); skillsBlock != "" {
			sections = append(sections, skillsBlock)
		}
	}
	return strings.Join(sections, "\n\n")
}

func buildInlineSkillsPrompt(configDir string, skills []nodeprotocol.SkillPayload) string {
	var b strings.Builder
	b.WriteString("<bound_skills>\n")
	totalBytes := 0
	added := 0
	for _, skill := range skills {
		slug := strings.TrimSpace(skill.Slug)
		if slug == "" {
			continue
		}
		skillFile := filepath.Join(configDir, "skills", provider.SafePathSegment(slug), "SKILL.md")
		raw, err := os.ReadFile(skillFile)
		if err != nil {
			continue
		}
		name := strings.TrimSpace(skill.Name)
		if name == "" {
			name = slug
		}
		remaining := maxTotalSkillsBytes - totalBytes
		if remaining <= 0 {
			break
		}
		limit := maxSkillContentBytes
		if remaining < limit {
			limit = remaining
		}
		chunk := truncateUTF8Bytes(raw, limit)
		added++
		totalBytes += len(chunk)
		fmt.Fprintf(&b, "<skill slug=%q name=%q>\n%s\n</skill>\n", slug, name, strings.TrimSpace(string(chunk)))
	}
	if added == 0 {
		return ""
	}
	b.WriteString("</bound_skills>")
	return b.String()
}

func truncateUTF8Bytes(raw []byte, limit int) []byte {
	if len(raw) <= limit {
		return raw
	}
	if limit <= 0 {
		return nil
	}
	for i := 0; i < utf8.UTFMax && limit > 0; i++ {
		r, width := utf8.DecodeLastRune(raw[:limit])
		if r != utf8.RuneError || width != 1 {
			break
		}
		b := raw[limit-1]
		if b < utf8.RuneSelf {
			break
		}
		limit--
		if utf8.RuneStart(b) {
			break
		}
	}
	return raw[:limit]
}

func userPiAgentDir() string {
	if configured := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); configured != "" {
		if strings.HasPrefix(configured, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				configured = filepath.Join(home, configured[2:])
			}
		}
		if filepath.IsAbs(configured) {
			return configured
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".pi", "agent")
}

// linkUserPiFiles symlinks only the user's native authentication and custom
// model catalog into the isolated Pi agent directory so global extensions,
// global skills, and user settings cannot weaken Teamva's isolation boundary.
func linkUserPiFiles(targetAgentDir string) {
	sourceDir := userPiAgentDir()
	if sourceDir == "" || sourceDir == targetAgentDir {
		return
	}
	for _, filename := range []string{"auth.json", "models.json"} {
		src := filepath.Join(sourceDir, filename)
		dst := filepath.Join(targetAgentDir, filename)
		_ = provider.LinkAuth(src, dst)
	}
}

func ensurePrivateRealDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("directory must be a private non-symlink directory")
	}
	return nil
}

func writePrivateFile(path string, content []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, content, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
