package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/teamva-ai/teamva/server/internal/domain"
	"github.com/teamva-ai/teamva/server/internal/httpapi"
	"github.com/teamva-ai/teamva/server/internal/relay"
	"golang.org/x/net/websocket"
)

func TestStartLocalAutoPortFallsBackWhenPersistedPortIsBusy(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	first, err := StartLocal(ctx, LocalConfig{
		Address:        "127.0.0.1:0",
		DataDir:        dataDir,
		DisableRuntime: true,
	})
	if err != nil {
		t.Fatalf("initial StartLocal failed: %v", err)
	}
	firstPort := first.listener.Addr().(*net.TCPAddr).Port
	if err := first.Close(ctx); err != nil {
		t.Fatalf("close initial instance: %v", err)
	}

	// Occupy the persisted port before restarting with auto-port "127.0.0.1:0".
	blocker, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strings.Split(first.Endpoint().Origin, ":")[2]))
	if err != nil {
		t.Fatalf("occupy persisted port %d: %v", firstPort, err)
	}
	defer blocker.Close()

	restarted, err := StartLocal(ctx, LocalConfig{
		Address:        "127.0.0.1:0",
		DataDir:        dataDir,
		DisableRuntime: true,
	})
	if err != nil {
		t.Fatalf("restarted StartLocal crashed instead of falling back to port 0: %v", err)
	}
	defer restarted.Close(ctx)

	newPort := restarted.listener.Addr().(*net.TCPAddr).Port
	if newPort == 0 || newPort == firstPort {
		t.Fatalf("expected new fallback port != %d, got %d", firstPort, newPort)
	}
	persisted, err := restarted.repository.NetworkAccess(ctx)
	if err != nil || persisted.Port != newPort {
		t.Fatalf("expected persisted port %d, got %+v err=%v", newPort, persisted, err)
	}
}

func TestRelayInternalSecretMarksLoopbackRelayRequestsAsRemote(t *testing.T) {
	ctx := context.Background()
	local := startTestLocal(t, t.TempDir(), "relay-remote-mark")
	defer local.Close(ctx)

	var mu sync.Mutex
	var hostConn *websocket.Conn
	var clientConn *websocket.Conn

	relayMux := http.NewServeMux()
	relayMux.Handle("/ws/host", websocket.Handler(func(ws *websocket.Conn) {
		mu.Lock()
		hostConn = ws
		mu.Unlock()
		for {
			var raw string
			if err := websocket.Message.Receive(ws, &raw); err != nil {
				return
			}
			var env relay.Envelope
			_ = json.Unmarshal([]byte(raw), &env)
			if env.Type == "ping" {
				_ = websocket.Message.Send(ws, `{"type":"pong"}`)
				continue
			}
			mu.Lock()
			c := clientConn
			mu.Unlock()
			if c != nil {
				_ = websocket.Message.Send(c, raw)
			}
		}
	}))
	relayMux.Handle("/ws/client", websocket.Handler(func(ws *websocket.Conn) {
		mu.Lock()
		clientConn = ws
		mu.Unlock()
		for {
			var raw string
			if err := websocket.Message.Receive(ws, &raw); err != nil {
				return
			}
			mu.Lock()
			h := hostConn
			mu.Unlock()
			if h != nil {
				_ = websocket.Message.Send(h, raw)
			}
		}
	}))
	relaySrv := httptest.NewServer(relayMux)
	defer relaySrv.Close()

	// Configure relay directly on local host.
	origin := local.Endpoint().Origin
	localClient := newTestClient(t)
	boot := mutateJSON[testBootstrap](t, localClient, origin, "POST", "/v1/auth/local-session", "", map[string]any{})
	_ = mutateJSON[httpapi.RelayView](t, localClient, origin, "PUT", "/v1/system/relay", boot.CSRFToken, map[string]any{
		"enabled":    true,
		"relay_url":  relaySrv.URL,
		"tunnel_id":  "e2e-mark-test",
		"passphrase": "very-strong-passphrase",
	})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if local.relay.Status().Connected {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !local.relay.Status().Connected {
		t.Fatalf("relay did not connect: %+v", local.relay.Status())
	}

	// Connect an E2E client over the blind relay.
	wsURL := strings.Replace(relaySrv.URL, "http://", "ws://", 1) + "/ws/client?tunnel=e2e-mark-test"
	cws, err := websocket.Dial(wsURL, "", relaySrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cws.Close()

	ch, c2h, err := relay.StartClientHandshake("e2e-mark-test", "very-strong-passphrase")
	if err != nil {
		t.Fatal(err)
	}
	c2hJSON, _ := json.Marshal(c2h)
	envBytes, _ := json.Marshal(relay.Envelope{Type: "handshake_c2h", ClientID: "cli_1", Payload: string(c2hJSON)})
	if err := websocket.Message.Send(cws, string(envBytes)); err != nil {
		t.Fatal(err)
	}
	var h2cRaw string
	if err := websocket.Message.Receive(cws, &h2cRaw); err != nil {
		t.Fatal(err)
	}
	var h2cEnv relay.Envelope
	_ = json.Unmarshal([]byte(h2cRaw), &h2cEnv)
	var h2c relay.HandshakeH2C
	_ = json.Unmarshal([]byte(h2cEnv.Payload), &h2c)
	cipher, err := ch.Finish("cli_1", h2c)
	if err != nil {
		t.Fatal(err)
	}

	callRelay := func(id, method, path string, body any, headers map[string]string) (int, []byte) {
		t.Helper()
		var bodyB64 string
		if body != nil {
			rawBody, _ := json.Marshal(body)
			bodyB64 = base64.StdEncoding.EncodeToString(rawBody)
		}
		plain, _ := json.Marshal(relay.TunnelMessage{
			Op:      "http_req",
			ID:      id,
			Method:  method,
			Path:    path,
			Headers: headers,
			BodyB64: bodyB64,
		})
		enc, err := cipher.Encrypt(plain)
		if err != nil {
			t.Fatal(err)
		}
		wire, _ := json.Marshal(relay.Envelope{Type: "cipher", ClientID: "cli_1", Payload: enc})
		if err := websocket.Message.Send(cws, string(wire)); err != nil {
			t.Fatal(err)
		}
		var resWire string
		if err := websocket.Message.Receive(cws, &resWire); err != nil {
			t.Fatal(err)
		}
		var resEnv relay.Envelope
		_ = json.Unmarshal([]byte(resWire), &resEnv)
		pt, err := cipher.Decrypt(resEnv.Payload)
		if err != nil {
			t.Fatal(err)
		}
		var resMsg relay.TunnelMessage
		_ = json.Unmarshal(pt, &resMsg)
		decodedBody, _ := base64.StdEncoding.DecodeString(resMsg.BodyB64)
		return resMsg.Status, decodedBody
	}

	// Bootstrap a session over Relay (cookie jar in clientState retains am_session).
	status, sessBody := callRelay("s1", "POST", "/v1/auth/local-session", map[string]any{}, map[string]string{"Content-Type": "application/json"})
	if status != http.StatusOK {
		t.Fatalf("relay local-session status=%d body=%s", status, sessBody)
	}
	var sessResp struct {
		Data struct {
			CSRFToken string `json:"csrf_token"`
		} `json:"data"`
	}
	_ = json.Unmarshal(sessBody, &sessResp)
	csrfHeaders := map[string]string{"Content-Type": "application/json", "X-CSRF-Token": sessResp.Data.CSRFToken}

	// 1. GET /v1/system/network-access and GET /v1/system/relay must report can_manage: false!
	for _, sysPath := range []string{"/v1/system/network-access", "/v1/system/relay"} {
		st, b := callRelay("get_"+sysPath, "GET", sysPath, nil, nil)
		if st != http.StatusOK || !strings.Contains(string(b), `"can_manage":false`) {
			t.Fatalf("%s over relay returned status=%d body=%s", sysPath, st, b)
		}
	}

	// 2. GET /v1/mcp/servers must be blocked as remote (403 local_access_required)!
	mcpStatus, mcpBody := callRelay("mcp_get", "GET", "/v1/mcp/servers", nil, nil)
	if mcpStatus != http.StatusForbidden || !strings.Contains(string(mcpBody), "local_access_required") {
		t.Fatalf("GET /v1/mcp/servers over relay: status=%d body=%s", mcpStatus, mcpBody)
	}

	// 3. Percent-encoded local-admin bypass attempts must be blocked (403)!
	bypassStatus, _ := callRelay("enc_bypass", "PUT", "/v1/system/%72elay", map[string]any{"enabled": false}, csrfHeaders)
	if bypassStatus != http.StatusForbidden {
		t.Fatalf("encoded PUT /v1/system/%%72elay status=%d, want 403", bypassStatus)
	}

	// 4. Work operation over Relay must record entry_type == "remote"!
	computers := getJSON[domain.Page[domain.Computer]](t, localClient, origin, "/v1/computers")
	projStatus, projBody := callRelay("create_proj", "POST", "/v1/projects", map[string]any{
		"computer_id": computers.Items[0].ID,
		"name":        "Relay Created Project",
	}, map[string]string{
		"Content-Type": "application/json",
		"X-CSRF-Token": sessResp.Data.CSRFToken,
		"X-Work-Entry": "wails", // Even if client claims wails, remote marker overrides to "remote"!
	})
	if projStatus != http.StatusCreated {
		t.Fatalf("POST /v1/projects over relay status=%d body=%s", projStatus, projBody)
	}
	records := mutateJSON[domain.WorkPage](t, localClient, origin, "POST", "/v1/work-records/query", boot.CSRFToken, domain.WorkQuery{
		Search: "Relay Created Project",
	})
	if len(records.Items) == 0 || records.Items[0].EntryType != "remote" {
		t.Fatalf("expected entry_type=remote on relay work record, got %+v", records.Items)
	}
}
