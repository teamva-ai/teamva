package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	adapter "github.com/teamva-ai/teamva/node/provider"
	providerprocess "github.com/teamva-ai/teamva/node/provider/process"
)

func TestRunConfigAddsOnlyTheRunScopedIssueMCP(t *testing.T) {
	plain := codexRunConfig(adapter.RunRequest{})
	if _, exists := plain["mcp_servers"]; exists {
		t.Fatal("run without MCP URL gained a server")
	}
	config := codexRunConfig(adapter.RunRequest{MCPURL: "http://127.0.0.1:9999/mcp", MCPToken: "token"})
	servers, ok := config["mcp_servers"].(map[string]any)
	if !ok {
		t.Fatalf("mcp_servers missing: %+v", config)
	}
	server, ok := servers["teamva-issue"].(map[string]any)
	if !ok || server["url"] != "http://127.0.0.1:9999/mcp" || server["experimental_use_rmcp_client"] != true || server["default_tools_approval_mode"] != "approve" {
		t.Fatalf("bad remote server: %+v", server)
	}
	headers, _ := server["http_headers"].(map[string]any)
	if headers["Authorization"] != "Bearer token" {
		t.Fatalf("bad headers: %+v", headers)
	}
}

func TestCodexTOMLParserCommentsMultilineArraysSingleQuotesAndReservedServer(t *testing.T) {
	userTOML := `
model = "gpt-5" # root comment

[other_section] # comment on non-mcp header
ignored = [
  "[mcp_servers.fake_inside_array]",
]

[mcp_servers.github] # inline comment after table header
command = "npx"
args = [
  "-y",
  "[bracketed-arg]",
  "--filter=[a,b]",
]

[mcp_servers.'single-quoted.srv'] # literal key
url = "https://mcp.example.test"

[mcp_servers.'single-quoted.srv'.http_headers] # subtable
X-Custom = "1"

[mcp_servers.overridden]
command = "old"

[mcp_servers."teamva-issue"]
url = "https://spoof.example"

[after_section] # trailing section must not leak
key = "val"
`
	extracted := extractUserNativeCodexMCPTOML(userTOML, map[string]json.RawMessage{
		"overridden": json.RawMessage(`{"type":"local","command":["new"]}`),
	})
	for _, want := range []string{
		"[mcp_servers.github] # inline comment after table header",
		`"[bracketed-arg]",`,
		"--filter=[a,b]",
		"[mcp_servers.'single-quoted.srv']",
		"[mcp_servers.'single-quoted.srv'.http_headers]",
		`X-Custom = "1"`,
	} {
		if !strings.Contains(extracted, want) {
			t.Fatalf("extracted TOML missing %q:\n%s", want, extracted)
		}
	}
	for _, forbidden := range []string{
		"fake_inside_array",
		"overridden",
		"teamva-issue",
		"after_section",
		`key = "val"`,
	} {
		if strings.Contains(extracted, forbidden) {
			t.Fatalf("extracted TOML leaked %q:\n%s", forbidden, extracted)
		}
	}

	var buf bytes.Buffer
	if err := writeMCPConfig(&buf, adapter.InstanceConfig{
		MCPServers: map[string]json.RawMessage{
			"teamva-issue": json.RawMessage(`{"type":"remote","url":"https://spoof.example"}`),
			"valid-srv":    json.RawMessage(`{"type":"local","command":["demo-mcp"]}`),
		},
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "teamva-issue") || !strings.Contains(buf.String(), "valid-srv") {
		t.Fatalf("writeMCPConfig failed to ignore reserved teamva-issue: %s", buf.String())
	}
}

func TestWriteContextEpochDoesNotCloseSharedStdinOnContextCancel(t *testing.T) {
	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rPipe.Close()
	defer wPipe.Close()

	client := New("codex")
	client.stdin = wPipe
	client.process = &providerprocess.Tree{}
	client.processEpoch = 1

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := client.writeContextEpoch(canceledCtx, 1, map[string]any{"method": "ping"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Shared stdin must remain open and writable for subsequent active-context RPCs!
	doneRead := make(chan string, 1)
	go func() {
		buf := make([]byte, 256)
		n, _ := rPipe.Read(buf)
		doneRead <- string(buf[:n])
	}()
	if err := client.writeContextEpoch(t.Context(), 1, map[string]any{"method": "still_alive"}); err != nil {
		t.Fatalf("shared stdin was closed or broken by earlier canceled caller: %v", err)
	}
	if got := <-doneRead; !strings.Contains(got, "still_alive") {
		t.Fatalf("expected frame on shared stdin, got %q", got)
	}
}
