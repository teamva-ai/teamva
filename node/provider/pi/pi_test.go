package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	adapter "github.com/teamva-ai/teamva/node/provider"
	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
)

func requireRealPiCLI(t *testing.T) string {
	t.Helper()
	resolved, err := resolveExecutable("pi")
	if err != nil {
		t.Skipf("real pi CLI not installed: %v", err)
	}
	return resolved
}

func writeMockModelsJSON(t *testing.T, dir, baseURL string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(`{
  "providers": {
    "mock": {
      "baseUrl": %q,
      "api": "openai-completions",
      "apiKey": "test-only-local-key",
      "models": [
        {
          "id": "pi-fast",
          "name": "Pi Fast Mock",
          "reasoning": true,
          "input": ["text", "image"],
          "contextWindow": 128000,
          "maxTokens": 4096
        }
      ]
    }
  }
}`, baseURL)
	if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
}

func startMockMCPHost(t *testing.T, token string, onComment func(body string)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      any             `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "teamva-issue", "version": "1.0.0"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "issue_comment_create",
							"description": "Publish a public summary comment to the Teamva Issue",
							"inputSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"body": map[string]any{"type": "string"},
								},
								"required": []string{"body"},
							},
						},
					},
				},
			})
		case "tools/call":
			var call struct {
				Name      string `json:"name"`
				Arguments struct {
					Body string `json:"body"`
				} `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &call)
			if call.Name == "issue_comment_create" && onComment != nil {
				onComment(call.Arguments.Body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []map[string]any{
						{"type": "text", "text": `{"comment_id":"cmt_123","status":"created"}`},
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   map[string]any{"code": -32601, "message": "method not found"},
			})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeSSEChunks(w http.ResponseWriter, chunks []map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	for _, ch := range chunks {
		raw, _ := json.Marshal(ch)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
		if flusher != nil {
			flusher.Flush()
		}
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func TestDiagnoseUnauthenticatedAndAuthenticatedWithRealPi(t *testing.T) {
	piBin := requireRealPiCLI(t)

	// 1. Unauthenticated home (empty PI_CODING_AGENT_DIR and scrubbed provider env keys)
	emptyGlobal := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", emptyGlobal)
	for _, envKey := range []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_OAUTH_TOKEN", "OPENAI_API_KEY",
		"GEMINI_API_KEY", "GROQ_API_KEY", "OPENROUTER_API_KEY",
		"MISTRAL_API_KEY", "XAI_API_KEY", "DEEPSEEK_API_KEY",
	} {
		t.Setenv(envKey, "")
	}

	probe := New(piBin)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	manifest, steps, err := probe.Diagnose(ctx)
	if err != nil {
		t.Fatalf("Diagnose returned unexpected error: %v", err)
	}
	if !manifest.Available {
		t.Fatalf("expected Available=true when pi RPC starts, got steps=%+v", steps)
	}
	if manifest.Authenticated || manifest.UnavailableReasonCode != "needs_auth" {
		t.Fatalf("expected unauthenticated needs_auth, got manifest=%+v", manifest)
	}

	// 2. Authenticated via user's PI_CODING_AGENT_DIR/models.json
	writeMockModelsJSON(t, emptyGlobal, "http://127.0.0.1:9/v1")
	manifest2, steps2, err := probe.Diagnose(ctx)
	if err != nil {
		t.Fatalf("Diagnose authenticated error: %v", err)
	}
	if !manifest2.Available || !manifest2.Authenticated {
		t.Fatalf("expected Available && Authenticated, got manifest=%+v steps=%+v", manifest2, steps2)
	}
	if len(manifest2.Models) != 1 || manifest2.Models[0] != "mock/pi-fast" {
		t.Fatalf("expected discovered model mock/pi-fast, got %+v", manifest2.Models)
	}
}

func TestRealPiRPC_MCPTools_Approval_Confinement_Resume_And_Usage(t *testing.T) {
	piBin := requireRealPiCLI(t)

	var turn atomic.Int32
	var mu sync.Mutex
	var capturedBodies []map[string]any

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var reqBody map[string]any
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		mu.Lock()
		capturedBodies = append(capturedBodies, reqBody)
		mu.Unlock()

		n := turn.Add(1)
		switch n {
		case 1:
			// Attempt unauthorized write outside writable root -> must be blocked by teamva-extension.ts!
			writeSSEChunks(w, []map[string]any{
				{
					"id": "c1", "object": "chat.completion.chunk",
					"choices": []map[string]any{{
						"index": 0,
						"delta": map[string]any{
							"role": "assistant",
							"tool_calls": []map[string]any{{
								"index": 0, "id": "call_escape", "type": "function",
								"function": map[string]any{
									"name":      "write",
									"arguments": `{"path":"../outside-escape.txt","content":"escaped"}`,
								},
							}},
						},
					}},
				},
				{
					"id": "c1", "object": "chat.completion.chunk",
					"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
					"usage":   map[string]any{"prompt_tokens": 100, "completion_tokens": 25, "total_tokens": 125},
				},
			})
		case 2:
			// Run bash checking that TEAMVA_MCP_TOKEN is scrubbed from child shell env, gated by supervised approval!
			writeSSEChunks(w, []map[string]any{
				{
					"id": "c2", "object": "chat.completion.chunk",
					"choices": []map[string]any{{
						"index": 0,
						"delta": map[string]any{
							"role": "assistant",
							"tool_calls": []map[string]any{{
								"index": 0, "id": "call_bash", "type": "function",
								"function": map[string]any{
									"name":      "bash",
									"arguments": `{"command":"printf 'TOKEN=%s' \"$TEAMVA_MCP_TOKEN\""}`,
								},
							}},
						},
					}},
				},
				{
					"id": "c2", "object": "chat.completion.chunk",
					"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
					"usage":   map[string]any{"prompt_tokens": 140, "completion_tokens": 20, "total_tokens": 160},
				},
			})
		case 3:
			// Call Teamva per-run MCP tool issue_comment_create (auto-allowed without approval prompt!)
			writeSSEChunks(w, []map[string]any{
				{
					"id": "c3", "object": "chat.completion.chunk",
					"choices": []map[string]any{{
						"index": 0,
						"delta": map[string]any{
							"role": "assistant",
							"tool_calls": []map[string]any{{
								"index": 0, "id": "call_mcp", "type": "function",
								"function": map[string]any{
									"name":      "issue_comment_create",
									"arguments": `{"body":"Pi RPC summary posted!"}`,
								},
							}},
						},
					}},
				},
				{
					"id": "c3", "object": "chat.completion.chunk",
					"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
					"usage":   map[string]any{"prompt_tokens": 180, "completion_tokens": 15, "total_tokens": 195},
				},
			})
		case 4:
			// Final assistant reply
			writeSSEChunks(w, []map[string]any{
				{
					"id": "c4", "object": "chat.completion.chunk",
					"choices": []map[string]any{{
						"index": 0,
						"delta": map[string]any{"role": "assistant", "content": "Completed first run."},
					}},
				},
				{
					"id": "c4", "object": "chat.completion.chunk",
					"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
					"usage":   map[string]any{"prompt_tokens": 220, "completion_tokens": 12, "total_tokens": 232},
				},
			})
		default:
			// Turn 5: Resume run verifying prior session history is present in messages!
			writeSSEChunks(w, []map[string]any{
				{
					"id": "c5", "object": "chat.completion.chunk",
					"choices": []map[string]any{{
						"index": 0,
						"delta": map[string]any{"role": "assistant", "content": "Resumed session successfully."},
					}},
				},
				{
					"id": "c5", "object": "chat.completion.chunk",
					"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
					"usage":   map[string]any{"prompt_tokens": 260, "completion_tokens": 8, "total_tokens": 268},
				},
			})
		}
	}))
	defer llm.Close()

	globalPi := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", globalPi)
	writeMockModelsJSON(t, globalPi, llm.URL+"/v1")

	var postedComments []string
	mcpSrv := startMockMCPHost(t, "secret-run-mcp-token", func(body string) {
		mu.Lock()
		postedComments = append(postedComments, body)
		mu.Unlock()
	})

	parentDir := t.TempDir()
	repoDir := filepath.Join(parentDir, "repo")
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(parentDir, "config")
	dataDir := filepath.Join(parentDir, "data")

	// Stage a bound Skill to verify `--skill` loading.
	skillDir := filepath.Join(configDir, "skills", "code-review")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	skillMD := "---\nname: code-review\ndescription: Teamva review standard\n---\nAlways post concise findings.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillMD), 0o600); err != nil {
		t.Fatal(err)
	}

	inst, err := Definition(adapter.Metadata{ID: "pi"}).NewInstance(adapter.InstanceOptions{
		Executable: piBin,
		ConfigDir:  configDir,
		DataDir:    dataDir,
		Config: adapter.InstanceConfig{
			SystemPrompt:         "Follow Teamva test instructions.",
			WritableRepositories: []string{repoDir},
			Skills:               []nodeprotocol.SkillPayload{{Slug: "code-review", Name: "code-review", Description: "Teamva review standard"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close()

	var eventsMu sync.Mutex
	var events []adapter.Event
	var approvalCount atomic.Int32

	sink := func(ctx context.Context, ev adapter.Event) error {
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()

		if ev.Type == "approval.requested" {
			approvalCount.Add(1)
			reqID, _ := ev.Payload["request_id"].(string)
			go func() {
				_ = inst.DecideApproval(context.Background(), adapter.ApprovalDecision{
					RunID:     "run-1",
					RequestID: reqID,
					Decision:  "approved",
				})
			}()
		}
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	session, err := inst.Start(ctx, adapter.RunRequest{
		RunID:        "run-1",
		CWD:          repoDir,
		Prompt:       "Run checks and publish comment",
		Model:        "mock/pi-fast",
		ApprovalMode: nodeprotocol.ApprovalModeSupervised,
		MCPURL:       mcpSrv.URL,
		MCPToken:     "secret-run-mcp-token",
	}, sink)
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if session.ID == "" || session.Provider != "pi" {
		t.Fatalf("unexpected NativeSession: %+v", session)
	}

	// Verify outside-escape.txt was NEVER created!
	if _, statErr := os.Stat(filepath.Join(parentDir, "outside-escape.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("writable repository confinement failed: ../outside-escape.txt exists!")
	}

	// Verify supervised approval fired once (for bash; escaped write blocked before approval, MCP tool auto-allowed).
	if got := approvalCount.Load(); got != 1 {
		t.Fatalf("expected 1 approval.requested event (for bash), got %d", got)
	}

	// Verify MCP issue_comment_create executed.
	mu.Lock()
	if len(postedComments) != 1 || postedComments[0] != "Pi RPC summary posted!" {
		t.Fatalf("expected MCP comment posted, got %+v", postedComments)
	}
	mu.Unlock()

	// Verify TEAMVA_MCP_TOKEN was scrubbed from bash child environment and usage.updated was emitted with 128000 context_window.
	eventsMu.Lock()
	var sawBashCleanOutput, sawUsageWindow, sawFinalSnapshot bool
	for _, ev := range events {
		if ev.Type == "provider.tool" && ev.Payload["tool"] == "bash" && ev.Payload["status"] == "completed" {
			if out, _ := ev.Payload["output"].(string); out == "TOKEN=" {
				sawBashCleanOutput = true
			} else {
				t.Fatalf("TEAMVA_MCP_TOKEN leaked into bash tool output: %q", out)
			}
		}
		if ev.Type == "usage.updated" {
			if ev.Payload["context_window"] == 128000 && ev.Payload["accounting_mode"] == "delta" {
				sawUsageWindow = true
			}
		}
		if ev.Type == "output.snapshot" && ev.Payload["final"] == true && ev.Payload["text"] == "Completed first run." {
			sawFinalSnapshot = true
		}
	}
	eventsMu.Unlock()

	if !sawBashCleanOutput {
		t.Fatal("did not observe scrubbed bash tool completion")
	}
	if !sawUsageWindow {
		t.Fatal("did not observe usage.updated with context_window=128000")
	}
	if !sawFinalSnapshot {
		t.Fatal("did not observe final output.snapshot")
	}

	// Verify session exists on disk and Resume loads prior history!
	ok, err := inst.VerifySession(ctx, session.ID)
	if err != nil || !ok {
		t.Fatalf("VerifySession(%q) = %v, %v; expected true", session.ID, ok, err)
	}

	resumed, err := inst.Resume(ctx, adapter.RunRequest{
		RunID:           "run-2",
		CWD:             repoDir,
		Prompt:          "Follow up on previous run",
		Model:           "mock/pi-fast",
		NativeSessionID: session.ID,
		ApprovalMode:    nodeprotocol.ApprovalModeFullAccess,
	}, nil)
	if err != nil {
		t.Fatalf("Resume failed: %v", err)
	}
	if resumed.ID != session.ID {
		t.Fatalf("Resume changed session ID: got %q, want %q", resumed.ID, session.ID)
	}

	mu.Lock()
	lastReq := capturedBodies[len(capturedBodies)-1]
	rawLastReq, _ := json.Marshal(lastReq)
	mu.Unlock()
	if !strings.Contains(string(rawLastReq), "Completed first run.") {
		t.Fatalf("Resumed LLM request did not carry prior conversation history: %s", string(rawLastReq))
	}
	if !strings.Contains(string(rawLastReq), "code-review") {
		t.Fatalf("Bound skill was not injected into Pi system prompt: %s", string(rawLastReq))
	}
}

func TestRealPiRPC_StrictDisableTools_And_ReadOnly(t *testing.T) {
	piBin := requireRealPiCLI(t)

	var mu sync.Mutex
	var lastBody map[string]any
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		lastBody = body
		mu.Unlock()

		writeSSEChunks(w, []map[string]any{
			{
				"id": "nt1", "object": "chat.completion.chunk",
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{"role": "assistant", "content": "Pure text plan."},
				}},
			},
			{
				"id": "nt1", "object": "chat.completion.chunk",
				"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
				"usage":   map[string]any{"prompt_tokens": 50, "completion_tokens": 5, "total_tokens": 55},
			},
		})
	}))
	defer llm.Close()

	globalPi := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", globalPi)
	writeMockModelsJSON(t, globalPi, llm.URL+"/v1")

	baseDir := t.TempDir()
	cfgDir := filepath.Join(baseDir, "cfg-notools")
	skillDir := filepath.Join(cfgDir, "skills", "planner-style")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("Use bulleted work items."), 0o600); err != nil {
		t.Fatal(err)
	}

	noToolsInst, err := Definition(adapter.Metadata{ID: "pi"}).NewInstance(adapter.InstanceOptions{
		Executable: piBin,
		ConfigDir:  cfgDir,
		DataDir:    filepath.Join(baseDir, "data-notools"),
		Config: adapter.InstanceConfig{
			DisableTools: true,
			Skills:       []nodeprotocol.SkillPayload{{Slug: "planner-style", Name: "Planner Style"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer noToolsInst.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if _, err := noToolsInst.Start(ctx, adapter.RunRequest{
		RunID:        "run-notools",
		CWD:          baseDir,
		Prompt:       "Draft plan",
		Model:        "mock/pi-fast",
		DisableTools: true,
	}, nil); err != nil {
		t.Fatalf("DisableTools Start failed: %v", err)
	}

	mu.Lock()
	toolsField, hasTools := lastBody["tools"]
	rawNoTools, _ := json.Marshal(lastBody)
	mu.Unlock()
	if hasTools && toolsField != nil {
		if arr, ok := toolsField.([]any); ok && len(arr) > 0 {
			t.Fatalf("DisableTools leaked tools into LLM request: %+v", arr)
		}
	}
	if !strings.Contains(string(rawNoTools), "Use bulleted work items.") {
		t.Fatalf("DisableTools did not inline bound skill guidance: %s", string(rawNoTools))
	}

	// ReadOnly mode: verify bash/edit/write are excluded from active LLM tools while read + MCP tools remain!
	mcpSrv := startMockMCPHost(t, "ro-token", nil)
	roInst, err := Definition(adapter.Metadata{ID: "pi"}).NewInstance(adapter.InstanceOptions{
		Executable: piBin,
		ConfigDir:  filepath.Join(baseDir, "cfg-ro"),
		DataDir:    filepath.Join(baseDir, "data-ro"),
		Config: adapter.InstanceConfig{
			ReadOnly: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer roInst.Close()

	if _, err := roInst.Start(ctx, adapter.RunRequest{
		RunID:    "run-ro",
		CWD:      baseDir,
		Prompt:   "Inspect repository",
		Model:    "mock/pi-fast",
		ReadOnly: true,
		MCPURL:   mcpSrv.URL,
		MCPToken: "ro-token",
	}, nil); err != nil {
		t.Fatalf("ReadOnly Start failed: %v", err)
	}

	mu.Lock()
	rawROTools, _ := json.Marshal(lastBody["tools"])
	mu.Unlock()
	roToolsStr := string(rawROTools)
	for _, forbidden := range []string{`"name":"bash"`, `"name":"write"`, `"name":"edit"`} {
		if strings.Contains(roToolsStr, forbidden) {
			t.Fatalf("ReadOnly mode exposed forbidden tool %s: %s", forbidden, roToolsStr)
		}
	}
	for _, expected := range []string{`"name":"read"`, `"name":"issue_comment_create"`} {
		if !strings.Contains(roToolsStr, expected) {
			t.Fatalf("ReadOnly mode missing expected tool %s: %s", expected, roToolsStr)
		}
	}
}

func TestPiUTF8SkillTruncationProtectedAncestorsAndDynamicDisableTools(t *testing.T) {
	cfgDir := t.TempDir()
	skillDir := filepath.Join(cfgDir, "skills", "cjk-skill")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// 16384 % 3 == 1, so maxSkillContentBytes lands inside a 3-byte UTF-8 rune.
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(strings.Repeat("漢", 6000)), 0o600); err != nil {
		t.Fatal(err)
	}
	inline := buildInlineSkillsPrompt(cfgDir, []nodeprotocol.SkillPayload{{Slug: "cjk-skill", Name: "CJK"}})
	if inline == "" || !utf8.ValidString(inline) || strings.ContainsRune(inline, utf8.RuneError) {
		t.Fatal("buildInlineSkillsPrompt split a multi-byte UTF-8 rune")
	}

	// Verify extension blocks ancestor scans of protected paths and ends stdio stdin cleanly
	if !strings.Contains(teamvaExtensionSource, "isWithinRoot(protectedRoot, targetCanonical)") {
		t.Fatal("teamvaExtensionSource missing ancestor protection check")
	}
	if !strings.Contains(teamvaExtensionSource, "child.stdin.end()") {
		t.Fatal("StdioMCPClient.close() missing clean stdin shutdown")
	}

	// Verify dynamic per-Run request.DisableTools on a tool-enabled instance (!c.disableTools) inlines bound skills
	fakePi := filepath.Join(t.TempDir(), "fake-pi")
	argsDump := filepath.Join(t.TempDir(), "pi-args.json")
	helperScript := fmt.Sprintf(`#!/bin/sh
python3 -c 'import json, sys; open(%q, "w").write(json.dumps(sys.argv[1:]))' "$@" 2>/dev/null || printf '%%s\n' "$@" > %q
while IFS= read -r line; do
  case "$line" in
    *'"type":"get_state"'*)
      id=$(printf '%%s' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"id":"%%s","type":"response","command":"get_state","success":true,"data":{"sessionId":"ses-dyn","model":{"contextWindow":128000}}}\n' "$id"
      ;;
    *'"type":"prompt"'*)
      id=$(printf '%%s' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      printf '{"id":"%%s","type":"response","command":"prompt","success":true}\n' "$id"
      printf '{"type":"agent_end","messages":[]}\n'
      ;;
  esac
done
`, argsDump, argsDump)
	if err := os.WriteFile(fakePi, []byte(helperScript), 0o700); err != nil {
		t.Fatal(err)
	}
	inst, err := Definition(adapter.Metadata{ID: "pi"}).NewInstance(adapter.InstanceOptions{
		Executable: fakePi,
		ConfigDir:  cfgDir,
		DataDir:    t.TempDir(),
		Config: adapter.InstanceConfig{
			SystemPrompt: "BASE_PROMPT",
			DisableTools: false,
			Skills:       []nodeprotocol.SkillPayload{{Slug: "cjk-skill", Name: "CJK"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close()

	if _, err := inst.Start(t.Context(), adapter.RunRequest{
		RunID:        "run-dyn-notools",
		CWD:          t.TempDir(),
		Prompt:       "summarize",
		DisableTools: true,
	}, nil); err != nil {
		t.Fatalf("dynamic DisableTools Start failed: %v", err)
	}
	dumped, err := os.ReadFile(argsDump)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dumped), "<bound_skills>") || !strings.Contains(string(dumped), "--no-tools") {
		t.Fatalf("expected inline <bound_skills> and --no-tools when request.DisableTools && !c.disableTools, got %s", string(dumped))
	}
}
