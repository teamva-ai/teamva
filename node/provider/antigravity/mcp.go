package antigravity

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
)

type managedMCPEntry struct {
	Type        string            `json:"type"`
	Command     []string          `json:"command"`
	Environment map[string]string `json:"environment"`
	CWD         string            `json:"cwd"`
	URL         string            `json:"url"`
	Headers     map[string]string `json:"headers"`
	Disabled    bool              `json:"disabled"`
}

// buildACPMCPServers converts Teamva-managed MCP entries and the run-scoped
// teamva-issue HTTP server into the ACP session/new mcpServers array.
func buildACPMCPServers(
	managed map[string]json.RawMessage,
	computerUse, readOnly, disableTools bool,
	runMCPURL, runMCPToken string,
) ([]map[string]any, error) {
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

	names := make([]string, 0, len(servers))
	for name := range servers {
		names = append(names, name)
	}
	sort.Strings(names)

	result := make([]map[string]any, 0, len(names)+1)
	for _, name := range names {
		var entry managedMCPEntry
		if json.Unmarshal(servers[name], &entry) != nil ||
			(entry.Type != "local" && entry.Type != "remote") ||
			(entry.Type == "local" && (len(entry.Command) == 0 || entry.Command[0] == "")) ||
			(entry.Type == "remote" && entry.URL == "") {
			return nil, errors.New("invalid managed MCP server configuration")
		}
		if entry.Disabled {
			continue
		}
		if entry.Type == "local" {
			item := map[string]any{
				"name":    name,
				"command": entry.Command[0],
				"args":    nonNilStrings(entry.Command[1:]),
				"env":     acpEnvList(entry.Environment),
			}
			if strings.TrimSpace(entry.CWD) != "" {
				item["cwd"] = entry.CWD
			}
			result = append(result, item)
		} else {
			item := map[string]any{
				"type":    "http",
				"name":    name,
				"url":     entry.URL,
				"headers": acpHeaderList(entry.Headers),
			}
			result = append(result, item)
		}
	}

	if !disableTools && strings.TrimSpace(runMCPURL) != "" && strings.TrimSpace(runMCPToken) != "" {
		result = append(result, map[string]any{
			"type": "http",
			"name": "teamva-issue",
			"url":  runMCPURL,
			"headers": []map[string]string{
				{"name": "Authorization", "value": "Bearer " + runMCPToken},
			},
		})
	}
	return result, nil
}

func nonNilStrings(values []string) []string {
	if len(values) == 0 {
		return []string{}
	}
	out := make([]string, len(values))
	copy(out, values)
	return out
}

func acpEnvList(values map[string]string) []map[string]string {
	if len(values) == 0 {
		return []map[string]string{}
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]string{"name": k, "value": values[k]})
	}
	return out
}

func acpHeaderList(values map[string]string) []map[string]string {
	return acpEnvList(values)
}
