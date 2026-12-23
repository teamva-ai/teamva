package antigravity

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	adapter "github.com/teamva-ai/teamva/node/provider"
	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
)

func TestBuildACPMCPServersTranslatesManagedAndRunIssueServers(t *testing.T) {
	managed := map[string]json.RawMessage{
		"local-tool":  json.RawMessage(`{"type":"local","command":["npx","-y","demo-mcp"],"environment":{"API_KEY":"secret"}}`),
		"remote-tool": json.RawMessage(`{"type":"remote","url":"https://mcp.example.test","headers":{"X-Token":"tok"}}`),
		"disabled":    json.RawMessage(`{"type":"local","command":["never"],"disabled":true}`),
	}
	servers, err := buildACPMCPServers(managed, true, false, false, "http://127.0.0.1:8888/mcp", "run-secret")
	if err != nil {
		t.Fatalf("buildACPMCPServers failed: %v", err)
	}
	byName := map[string]map[string]any{}
	for _, s := range servers {
		byName[s["name"].(string)] = s
	}
	if _, exists := byName["disabled"]; exists {
		t.Fatal("disabled MCP server should be excluded")
	}
	if byName["local-tool"]["command"] != "npx" {
		t.Fatalf("bad local server: %+v", byName["local-tool"])
	}
	if byName["remote-tool"]["type"] != "http" || byName["remote-tool"]["url"] != "https://mcp.example.test" {
		t.Fatalf("bad remote server: %+v", byName["remote-tool"])
	}
	if byName["open-computer-use"]["command"] != "open-computer-use" {
		t.Fatalf("computer use server missing: %+v", byName["open-computer-use"])
	}
	issue := byName["teamva-issue"]
	if issue["type"] != "http" || issue["url"] != "http://127.0.0.1:8888/mcp" {
		t.Fatalf("bad teamva-issue server: %+v", issue)
	}

	// Read-only runs must only receive teamva-issue, never custom MCP servers.
	ro, err := buildACPMCPServers(managed, true, true, false, "http://127.0.0.1:8888/mcp", "run-secret")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range ro {
		if s["name"] == "local-tool" || s["name"] == "remote-tool" {
			t.Fatalf("read-only run leaked custom MCP server: %+v", s)
		}
	}
}

func TestFakeACPHelperProcess(t *testing.T) {
	if os.Getenv("TEAMVA_FAKE_AGY") != "1" {
		return
	}
	args := os.Args
	for _, arg := range args {
		if arg == "--version" {
			fmt.Println("1.6.1-fixture")
			os.Exit(0)
		}
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	write := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}
	for scanner.Scan() {
		var msg rpcMessage
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			write(map[string]any{
				"jsonrpc": "2.0", "id": msg.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentInfo":       map[string]any{"name": "Antigravity ACP Fixture", "version": "1.6.1-fixture"},
				},
			})
		case "session/new":
			write(map[string]any{
				"jsonrpc": "2.0", "id": msg.ID,
				"result": map[string]any{
					"sessionId": "sess-fixture-1",
					"models": map[string]any{
						"currentModelId": "gemini-4-neon-medium",
						"availableModels": []map[string]any{
							{"modelId": "gemini-4-neon-medium", "name": "Gemini Neon (Medium)"},
						},
					},
				},
			})
		case "session/set_model", "session/close":
			write(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}})
		case "session/set_mode":
			if os.Getenv("TEAMVA_FAKE_AGY_FAIL_SET_MODE") == "1" {
				write(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": -32602, "message": "plan mode unsupported"}})
			} else {
				write(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}})
			}
		case "session/prompt":
			if os.Getenv("TEAMVA_FAKE_AGY_ASK_PERMISSION") == "1" {
				write(map[string]any{
					"jsonrpc": "2.0", "id": "perm-1",
					"method": "session/request_permission",
					"params": map[string]any{
						"sessionId": "sess-fixture-1",
						"toolCall":  map[string]any{"toolCallId": "tc-1", "title": "run_command", "kind": "execute"},
						"options": []map[string]any{
							{"optionId": "opt-allow", "name": "Allow once", "kind": "allow_once"},
							{"optionId": "opt-reject", "name": "Reject", "kind": "reject_once"},
						},
					},
				})
				if scanner.Scan() {
					var reply rpcMessage
					_ = json.Unmarshal(scanner.Bytes(), &reply)
					write(map[string]any{
						"jsonrpc": "2.0", "method": "session/update",
						"params": map[string]any{
							"sessionId": "sess-fixture-1",
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "perm=" + string(reply.Result)},
							},
						},
					})
				}
			} else {
				write(map[string]any{
					"jsonrpc": "2.0", "method": "session/update",
					"params": map[string]any{
						"sessionId": "sess-fixture-1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "hello from agy"},
						},
					},
				})
			}
			write(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"stopReason": "end_turn"}})
		}
	}
	os.Exit(0)
}

func fakeAGYBinary(t *testing.T, extraEnv ...string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "agy")
	var envLines strings.Builder
	envLines.WriteString("export TEAMVA_FAKE_AGY=1\n")
	for _, kv := range extraEnv {
		envLines.WriteString("export " + kv + "\n")
	}
	content := "#!/bin/sh\n" + envLines.String() + fmt.Sprintf("exec %q -test.run=TestFakeACPHelperProcess -- \"$@\"\n", exe)
	if err := os.WriteFile(script, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestDiagnoseAndStartWithFakeACP(t *testing.T) {
	bin := fakeAGYBinary(t)
	client := New(bin)
	manifest, steps, err := client.Diagnose(t.Context())
	if err != nil {
		t.Fatalf("Diagnose failed: %v", err)
	}
	if !manifest.Available || !manifest.Authenticated || manifest.ProviderVersion != "1.6.1-fixture" {
		t.Fatalf("unexpected manifest: %+v steps=%+v", manifest, steps)
	}
	if len(manifest.Models) != 1 || manifest.Models[0] != "gemini-4-neon-medium" {
		t.Fatalf("unexpected models: %+v", manifest.Models)
	}

	var events []adapter.Event
	sess, err := client.Start(t.Context(), adapter.RunRequest{
		RunID:        "run-1",
		CWD:          t.TempDir(),
		Prompt:       "say hi",
		Model:        "gemini-4-neon-medium",
		ApprovalMode: nodeprotocol.ApprovalModeFullAccess,
	}, func(_ context.Context, ev adapter.Event) error {
		events = append(events, ev)
		return nil
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if sess.ID != "sess-fixture-1" {
		t.Fatalf("unexpected session id: %+v", sess)
	}
	foundFinal := false
	for _, ev := range events {
		if ev.Type == "output.snapshot" && ev.Payload["text"] == "hello from agy" {
			foundFinal = true
		}
	}
	if !foundFinal {
		t.Fatalf("expected output.snapshot with 'hello from agy', got %+v", events)
	}
}

func TestSupervisedPermissionApprovalRoundTrip(t *testing.T) {
	bin := fakeAGYBinary(t, "TEAMVA_FAKE_AGY_ASK_PERMISSION=1")
	client := New(bin)
	var finalText string
	_, err := client.Start(t.Context(), adapter.RunRequest{
		RunID:        "run-perm",
		CWD:          t.TempDir(),
		Prompt:       "run shell",
		ApprovalMode: nodeprotocol.ApprovalModeSupervised,
	}, func(ctx context.Context, ev adapter.Event) error {
		if ev.Type == "approval.requested" {
			reqID, _ := ev.Payload["request_id"].(string)
			go func() {
				_ = client.DecideApproval(ctx, adapter.ApprovalDecision{
					RunID:     "run-perm",
					RequestID: reqID,
					Decision:  "approved",
					Scope:     "once",
				})
			}()
		}
		if ev.Type == "output.snapshot" {
			finalText, _ = ev.Payload["text"].(string)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if !strings.Contains(finalText, "opt-allow") {
		t.Fatalf("expected approval option opt-allow in reply, got %q", finalText)
	}
}

func TestBoundSkillsPromptInjection(t *testing.T) {
	cfgDir := t.TempDir()
	skillDir := filepath.Join(cfgDir, "skills", "code-audit")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("Always prefix answers with AUDIT_TAG_99.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inst, err := newInstance(adapter.InstanceOptions{
		Executable: "agy",
		ConfigDir:  cfgDir,
		Config: adapter.InstanceConfig{
			SystemPrompt: "Base prompt",
			Skills: []nodeprotocol.SkillPayload{
				{Slug: "code-audit", Name: "Code Audit", Description: "Audit checklist"},
			},
		},
	})
	if err != nil {
		t.Fatalf("newInstance failed: %v", err)
	}
	client := inst.(*Client)
	if !strings.Contains(client.systemPrompt, "<bound_skills>") || !strings.Contains(client.systemPrompt, "AUDIT_TAG_99") {
		t.Fatalf("expected bound skill content in systemPrompt, got %q", client.systemPrompt)
	}
}

func TestACPAutoAllowsBuiltinTeamvaToolsInSupervisedMode(t *testing.T) {
	if !acpAutoAllowsTool(nodeprotocol.ApprovalModeSupervised, "other", "issue_comment_create") {
		t.Fatal("expected issue_comment_create to be auto-allowed in supervised mode")
	}
	if !acpAutoAllowsTool(nodeprotocol.ApprovalModeSupervised, "other", "mcp__teamva-issue__issue_get") {
		t.Fatal("expected namespaced mcp__teamva-issue__issue_get to be auto-allowed")
	}
	if acpAutoAllowsTool(nodeprotocol.ApprovalModeSupervised, "execute", "run_shell_command") {
		t.Fatal("expected shell command execution to require approval in supervised mode")
	}
	// Bug #3: shell/edit commands mentioning builtin tool names must NEVER be auto-allowed
	for _, kind := range []string{"execute", "bash", "terminal", "edit", "write", "delete"} {
		if acpAutoAllowsTool(nodeprotocol.ApprovalModeSupervised, kind, "rm -rf / # issue_get teamva-issue") {
			t.Fatalf("spoofed title on kind=%s bypassed supervised approval", kind)
		}
		if acpReadOnlyAllowsTool(kind, "issue_get") {
			t.Fatalf("spoofed title on kind=%s bypassed read-only guard", kind)
		}
	}
	if acpAutoAllowsTool(nodeprotocol.ApprovalModeSupervised, "other", "echo issue_get") {
		t.Fatal("substring match on non-MCP title must not auto-allow")
	}
	if !acpReadOnlyAllowsTool("other", "teamva-issue__work_records_query") {
		t.Fatal("expected read-only MCP tool to be allowed in read-only mode")
	}
	for _, mutating := range []string{"memory_create", "memory_update", "issue_comment_update", "issue_comment_update_own"} {
		if acpReadOnlyAllowsTool("other", mutating) {
			t.Fatalf("mutating MCP tool %s must not be allowed in read-only mode", mutating)
		}
	}
}

func TestACPModeWorkspaceInstructionsAndUTF8SkillTruncation(t *testing.T) {
	if got := acpModeForRun(false, true, nodeprotocol.ApprovalModeFullAccess); got != "plan" {
		t.Fatalf("acpModeForRun(disableTools=true) = %q, want plan", got)
	}
	if got := acpModeForRun(true, false, nodeprotocol.ApprovalModeFullAccess); got != "plan" {
		t.Fatalf("acpModeForRun(readOnly=true) = %q, want plan", got)
	}

	// Propagates session/set_mode errors when readOnly || disableTools
	bin := fakeAGYBinary(t, "TEAMVA_FAKE_AGY_FAIL_SET_MODE=1")
	client := New(bin)
	defer client.Close()
	if _, err := client.Start(t.Context(), adapter.RunRequest{
		RunID: "run-ro-fail", CWD: t.TempDir(), Prompt: "hi", ReadOnly: true,
	}, nil); err == nil {
		t.Fatal("expected session/set_mode failure to abort read-only Start")
	}
	if _, err := client.Start(t.Context(), adapter.RunRequest{
		RunID: "run-nt-fail", CWD: t.TempDir(), Prompt: "hi", DisableTools: true,
	}, nil); err == nil {
		t.Fatal("expected session/set_mode failure to abort disableTools Start")
	}

	// WorkspaceInstructions + multi-byte UTF-8 truncation on rune boundary
	cfgDir := t.TempDir()
	wsFile := filepath.Join(t.TempDir(), "AGENTS.md")
	if err := os.WriteFile(wsFile, []byte("WORKSPACE_RULE_42"), 0o600); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(cfgDir, "skills", "utf8-skill")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// 16384 (`maxSkillContentBytes`) is not divisible by 3 (16384 % 3 == 1), so
	// repeating a 3-byte CJK rune guarantees `limit` falls mid-rune!
	cjkPayload := strings.Repeat("中", 6000)
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(cjkPayload), 0o600); err != nil {
		t.Fatal(err)
	}
	inst, err := newInstance(adapter.InstanceOptions{
		Executable: "agy",
		ConfigDir:  cfgDir,
		Config: adapter.InstanceConfig{
			SystemPrompt:          "SYS_BASE",
			WorkspaceInstructions: wsFile,
			Skills:                []nodeprotocol.SkillPayload{{Slug: "utf8-skill", Name: "UTF8"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	prompt := inst.(*Client).systemPrompt
	if !strings.Contains(prompt, "WORKSPACE_RULE_42") {
		t.Fatalf("WorkspaceInstructions not loaded into systemPrompt: %q", prompt)
	}
	if !utf8.ValidString(prompt) {
		t.Fatal("truncated SKILL.md produced invalid UTF-8 in systemPrompt")
	}
}

func TestBuildACPMCPServersPreservesLocalCWD(t *testing.T) {
	managed := map[string]json.RawMessage{
		"demo": json.RawMessage(`{"type":"local","command":["python3","srv.py"],"cwd":"/tmp/demo-mcp"}`),
	}
	servers, err := buildACPMCPServers(managed, false, false, false, "", "")
	if err != nil {
		t.Fatalf("buildACPMCPServers failed: %v", err)
	}
	if len(servers) != 1 || servers[0]["cwd"] != "/tmp/demo-mcp" {
		t.Fatalf("expected cwd=/tmp/demo-mcp, got %+v", servers)
	}
}
