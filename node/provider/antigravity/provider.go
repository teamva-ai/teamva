package antigravity

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/teamva-ai/teamva/node/provider"
)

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
			return nil, err
		}
	}
	client := New(options.Executable)
	client.readOnly = options.Config.ReadOnly
	client.disableTools = options.Config.DisableTools
	client.computerUse = options.Config.ComputerUse
	var promptSections []string
	if sp := strings.TrimSpace(options.Config.SystemPrompt); sp != "" {
		promptSections = append(promptSections, sp)
	}
	if wsPath := strings.TrimSpace(options.Config.WorkspaceInstructions); wsPath != "" {
		if raw, err := os.ReadFile(wsPath); err == nil {
			if ws := strings.TrimSpace(string(raw)); ws != "" {
				promptSections = append(promptSections, ws)
			}
		}
	}
	if !options.Config.DisableTools && len(options.Config.Skills) > 0 {
		if skillsPrompt := buildBoundSkillsPrompt(options.ConfigDir, options.Config.Skills); skillsPrompt != "" {
			promptSections = append(promptSections, skillsPrompt)
		}
	}
	client.systemPrompt = strings.Join(promptSections, "\n\n")
	client.mcpServers = options.Config.MCPServers
	client.writableRepositories = provider.CanonicalWritableRepositories(options.Config.WritableRepositories)
	return client, nil
}

func WriteConfig(configDir string, config provider.InstanceConfig) error {
	if configDir == "" {
		return nil
	}
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(
		filepath.Join(configDir, "AGENTS.md"),
		[]byte("# Agent Instructions\n\n"+config.SystemPrompt+"\n"),
		0o600,
	)
}
