package relay

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestE2EHandshakeRoundTripAndReplayProtection(t *testing.T) {
	ch, c2h, err := StartClientHandshake("my-tunnel", "super-secret-passphrase")
	if err != nil {
		t.Fatal(err)
	}
	hostCipher, h2c, err := HostAcceptHandshake("my-tunnel", "cli_1", "super-secret-passphrase", c2h)
	if err != nil {
		t.Fatal(err)
	}
	clientCipher, err := ch.Finish("cli_1", h2c)
	if err != nil {
		t.Fatal(err)
	}

	ct, err := clientCipher.Encrypt([]byte(`{"op":"http_req","id":"1","method":"GET","path":"/v1/healthz"}`))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := hostCipher.Decrypt(ct)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pt), "/v1/healthz") {
		t.Fatalf("unexpected plaintext: %s", pt)
	}
	if _, err := hostCipher.Decrypt(ct); err == nil {
		t.Fatal("replayed frame must be rejected")
	}

	if _, _, err := HostAcceptHandshake("my-tunnel", "cli_2", "wrong-passphrase", c2h); err == nil {
		t.Fatal("wrong passphrase must be rejected by host")
	}
}

func TestManagerEndToEndBlindRelayHTTPAndSSE(t *testing.T) {
	// 1. Local Teamva loopback backend fixture.
	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/events/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			fmt.Fprint(w, "data: {\"ok\":true}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		if r.URL.Path == "/v1/oversized" {
			w.Header().Set("Content-Type", "application/octet-stream")
			chunk := make([]byte, 1<<20)
			for i := 0; i < 17; i++ {
				_, _ = w.Write(chunk)
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"secret-local-ok"}`))
	}))
	defer localSrv.Close()

	// 2. Blind in-memory relay server that records every wire frame to prove E2E secrecy.
	var mu sync.Mutex
	var hostConn *websocket.Conn
	var clientConn *websocket.Conn
	var observedWire []string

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
			mu.Lock()
			observedWire = append(observedWire, raw)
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
		_ = websocket.Message.Send(ws, `{"type":"hello","client_id":"cli_test"}`)
		for {
			var raw string
			if err := websocket.Message.Receive(ws, &raw); err != nil {
				return
			}
			mu.Lock()
			observedWire = append(observedWire, raw)
			h := hostConn
			mu.Unlock()
			if h != nil {
				_ = websocket.Message.Send(h, raw)
			}
		}
	}))
	relaySrv := httptest.NewServer(relayMux)
	defer relaySrv.Close()

	// 3. Start host Manager.
	cfgPath := filepath.Join(t.TempDir(), "relay.json")
	mgr, err := NewManager(cfgPath, localSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	if _, err := mgr.Update(Config{
		Enabled:    true,
		RelayURL:   relaySrv.URL,
		TunnelID:   "home-box",
		Passphrase: "very-strong-passphrase",
	}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Status().Connected {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !mgr.Status().Connected {
		t.Fatalf("host manager did not connect: %+v", mgr.Status())
	}

	// 4. External E2E client connects through blind relay.
	wsURL := strings.Replace(relaySrv.URL, "http://", "ws://", 1) + "/ws/client?tunnel=home-box"
	cws, err := websocket.Dial(wsURL, "", relaySrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cws.Close()

	var helloRaw string
	if err := websocket.Message.Receive(cws, &helloRaw); err != nil {
		t.Fatal(err)
	}
	ch, c2h, err := StartClientHandshake("home-box", "very-strong-passphrase")
	if err != nil {
		t.Fatal(err)
	}
	c2hJSON, _ := json.Marshal(c2h)
	envBytes, _ := json.Marshal(Envelope{Type: "handshake_c2h", ClientID: "cli_test", Payload: string(c2hJSON)})
	if err := websocket.Message.Send(cws, string(envBytes)); err != nil {
		t.Fatal(err)
	}

	var h2cRaw string
	if err := websocket.Message.Receive(cws, &h2cRaw); err != nil {
		t.Fatal(err)
	}
	var h2cEnv Envelope
	_ = json.Unmarshal([]byte(h2cRaw), &h2cEnv)
	var h2c HandshakeH2C
	_ = json.Unmarshal([]byte(h2cEnv.Payload), &h2c)
	clientCipher, err := ch.Finish("cli_test", h2c)
	if err != nil {
		t.Fatal(err)
	}

	// Send encrypted HTTP request.
	reqPlain, _ := json.Marshal(TunnelMessage{Op: "http_req", ID: "r1", Method: "GET", Path: "/v1/healthz"})
	encReq, err := clientCipher.Encrypt(reqPlain)
	if err != nil {
		t.Fatal(err)
	}
	reqEnv, _ := json.Marshal(Envelope{Type: "cipher", ClientID: "cli_test", Payload: encReq})
	if err := websocket.Message.Send(cws, string(reqEnv)); err != nil {
		t.Fatal(err)
	}

	var resRaw string
	if err := websocket.Message.Receive(cws, &resRaw); err != nil {
		t.Fatal(err)
	}
	var resEnv Envelope
	_ = json.Unmarshal([]byte(resRaw), &resEnv)
	pt, err := clientCipher.Decrypt(resEnv.Payload)
	if err != nil {
		t.Fatal(err)
	}
	var resMsg TunnelMessage
	_ = json.Unmarshal(pt, &resMsg)
	bodyBytes, _ := base64.StdEncoding.DecodeString(resMsg.BodyB64)
	if resMsg.Status != 200 || string(bodyBytes) != `{"status":"secret-local-ok"}` {
		t.Fatalf("unexpected decrypted response: status=%d body=%s", resMsg.Status, bodyBytes)
	}

	// Verify local-only admin mutations and protocol-relative paths are blocked at tunnel boundary.
	for _, tc := range []struct {
		id     string
		method string
		path   string
		want   int
	}{
		{"adm1", "PUT", "/v1/system/network-access", 403},
		{"adm2", "PUT", "/v1/system/relay", 403},
		{"adm3", "GET", "/desktop/bootstrap?nonce=abc", 403},
		{"bad1", "GET", "//evil.example/x", 400},
		{"big1", "GET", "/v1/oversized", 413},
	} {
		p, _ := json.Marshal(TunnelMessage{Op: "http_req", ID: tc.id, Method: tc.method, Path: tc.path})
		enc, _ := clientCipher.Encrypt(p)
		env, _ := json.Marshal(Envelope{Type: "cipher", ClientID: "cli_test", Payload: enc})
		if err := websocket.Message.Send(cws, string(env)); err != nil {
			t.Fatal(err)
		}
		var raw string
		if err := websocket.Message.Receive(cws, &raw); err != nil {
			t.Fatal(err)
		}
		var rEnv Envelope
		_ = json.Unmarshal([]byte(raw), &rEnv)
		dec, err := clientCipher.Decrypt(rEnv.Payload)
		if err != nil {
			t.Fatalf("%s decrypt failed: %v", tc.id, err)
		}
		var rMsg TunnelMessage
		_ = json.Unmarshal(dec, &rMsg)
		if rMsg.Status != tc.want {
			t.Fatalf("%s status=%d want=%d", tc.id, rMsg.Status, tc.want)
		}
	}

	// Fire 16 concurrent pipelined HTTP requests to verify serialized Encrypt+Send monotonic sequence ordering!
	const burst = 16
	for i := 0; i < burst; i++ {
		p, _ := json.Marshal(TunnelMessage{Op: "http_req", ID: fmt.Sprintf("burst_%d", i), Method: "GET", Path: "/v1/healthz"})
		enc, _ := clientCipher.Encrypt(p)
		env, _ := json.Marshal(Envelope{Type: "cipher", ClientID: "cli_test", Payload: enc})
		if err := websocket.Message.Send(cws, string(env)); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < burst; i++ {
		var raw string
		if err := websocket.Message.Receive(cws, &raw); err != nil {
			t.Fatal(err)
		}
		var rEnv Envelope
		_ = json.Unmarshal([]byte(raw), &rEnv)
		dec, err := clientCipher.Decrypt(rEnv.Payload)
		if err != nil {
			t.Fatalf("concurrent burst frame %d failed sequence/decrypt check: %v", i, err)
		}
		var rMsg TunnelMessage
		_ = json.Unmarshal(dec, &rMsg)
		if rMsg.Status != 200 {
			t.Fatalf("concurrent burst frame %d status=%d", i, rMsg.Status)
		}
	}

	// Verify the blind relay NEVER saw plaintext business data or passphrase.
	mu.Lock()
	defer mu.Unlock()
	for _, frame := range observedWire {
		if strings.Contains(frame, "secret-local-ok") || strings.Contains(frame, "very-strong-passphrase") || strings.Contains(frame, "/v1/healthz") {
			t.Fatalf("blind relay observed plaintext data: %s", frame)
		}
	}
}

func TestTunnelPathCanonicalizationAndBlockedLocalAdminRoutes(t *testing.T) {
	for _, invalid := range []string{
		"",
		"v1/projects",
		"//evil.example/v1/projects",
		"/v1/../system/relay",
		"/v1/%2e%2e/system/relay",
		"/%2e%2e/desktop/bootstrap",
		"/v1/projects\x00/issues",
		"/v1/projects%00/issues",
		"/v1/system\\relay",
		"/v1/system%5crelay",
		"http://127.0.0.1/v1/projects",
	} {
		if isValidTunnelPath(invalid) {
			t.Fatalf("expected invalid tunnel path %q to be rejected", invalid)
		}
	}

	for _, tc := range []struct {
		method  string
		path    string
		blocked bool
	}{
		{"GET", "/desktop/bootstrap?nonce=123", true},
		{"GET", "/%64esktop/bootstrap", true},
		{"GET", "/./desktop/bootstrap", true},
		{"PUT", "/v1/system/%72elay", true},
		{"PUT", "/v1/system//network-access", true},
		{"GET", "/v1/system/network-access", false},
		{"GET", "/v1/system/relay", false},
		{"PUT", "/v1/system/programming-tools/opencode", true},
		{"GET", "/v1/system/programming-tools", false},
		{"GET", "/v1/system/programming-tools/opencode/model-providers", true},
		{"PUT", "/v1/system/programming-tools/opencode/model-providers", true},
		{"POST", "/v1/system/programming-tools/opencode/model-providers/test", true},
		{"GET", "/v1/system/programming-tools/opencode/%6dodel-providers", true},
		{"POST", "/v1/mcp/servers", true},
		{"PUT", "/v1/mcp/servers/demo", true},
		{"DELETE", "/v1/mcp/servers/demo", true},
		{"POST", "/v1/mcp/%73ervers/demo/connect", true},
		{"PATCH", "/v1/computers/cmp_1/computer-use", true},
		{"POST", "/v1/computers/cmp_1/computer-use", true},
		{"PATCH", "/v1/computers/cmp_1/%63omputer-use", true},
		{"GET", "/v1/computers/cmp_1/computer-use", false},
		{"POST", "/v1/computers/cmp_1/skill-packages/pkg_1/open", true},
		{"GET", "/v1/computers/cmp_1/skill-packages/pkg_1/open", true},
		{"POST", "/v1/computers/cmp_1/%73kill-packages/pkg_1/open", true},
		{"POST", "/v1/projects", false},
	} {
		if got := isBlockedRelayLocalAdminRequest(tc.method, tc.path); got != tc.blocked {
			t.Fatalf("isBlockedRelayLocalAdminRequest(%s, %q) = %v, want %v", tc.method, tc.path, got, tc.blocked)
		}
	}
}

func TestRelayConfigValidationAndBuildHostWSURL(t *testing.T) {
	base := Config{
		Enabled:    true,
		RelayURL:   "https://relay.example.com:8443/prefix",
		TunnelID:   "my-box_01",
		Passphrase: "very-strong-passphrase",
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("expected valid config, got: %v", err)
	}

	for _, goodURL := range []string{
		"http://relay.example.com",
		"https://relay.example.com:8443/prefix",
		"ws://relay.example.com",
		"wss://relay.example.com:8443",
	} {
		cfg := base
		cfg.RelayURL = goodURL
		if err := cfg.Validate(); err != nil {
			t.Fatalf("expected RelayURL %q to pass validation, got: %v", goodURL, err)
		}
	}

	for _, badURL := range []string{
		"",
		"ftp://relay.example.com",
		"http://",
		"https:///path",
		"https://user:pass@relay.example.com",
		"https://relay.example.com:99999",
		"https://relay.example.com:abc",
		"https://relay.example.com:",
		"https://relay.example.com#frag",
	} {
		cfg := base
		cfg.RelayURL = badURL
		if err := cfg.Validate(); err == nil {
			t.Fatalf("expected RelayURL %q to fail validation", badURL)
		}
	}

	wsURL, origin, err := buildHostWSURL("https://relay.example.com/sub/?region=ap-east", "box-1")
	if err != nil {
		t.Fatalf("buildHostWSURL failed: %v", err)
	}
	if origin != "https://relay.example.com" {
		t.Fatalf("unexpected origin: %s", origin)
	}
	if wsURL != "wss://relay.example.com/sub/ws/host?region=ap-east&tunnel=box-1" {
		t.Fatalf("unexpected wsURL: %s", wsURL)
	}
}

func TestManagerInternalSecretHeaderAndHalfOpenReadDeadlineReconnect(t *testing.T) {
	var observedSecret string
	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observedSecret = r.Header.Get(InternalHeader)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer localSrv.Close()

	var mu sync.Mutex
	connectCount := 0
	var hostConn *websocket.Conn
	var clientConn *websocket.Conn

	relayMux := http.NewServeMux()
	relayMux.Handle("/ws/host", websocket.Handler(func(ws *websocket.Conn) {
		mu.Lock()
		connectCount++
		attempt := connectCount
		hostConn = ws
		mu.Unlock()
		for {
			var raw string
			if err := websocket.Message.Receive(ws, &raw); err != nil {
				return
			}
			var env Envelope
			_ = json.Unmarshal([]byte(raw), &env)
			if env.Type == "ping" {
				// On first connection, deliberately drop pongs to simulate an evicted half-open socket.
				if attempt >= 2 {
					_ = websocket.Message.Send(ws, `{"type":"pong"}`)
				}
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

	mgr, err := NewManager(filepath.Join(t.TempDir(), "relay.json"), localSrv.URL, "real-internal-secret")
	if err != nil {
		t.Fatal(err)
	}
	mgr.pingInterval = 40 * time.Millisecond
	mgr.readTimeout = 120 * time.Millisecond
	defer mgr.Close()

	if _, err := mgr.Update(Config{
		Enabled:    true,
		RelayURL:   relaySrv.URL,
		TunnelID:   "reconnect-box",
		Passphrase: "very-strong-passphrase",
	}); err != nil {
		t.Fatal(err)
	}

	// Wait until the silent first connection times out and reconnects (attempt >= 2).
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		c := connectCount
		mu.Unlock()
		if c >= 2 && mgr.Status().Connected {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	mu.Lock()
	gotConnects := connectCount
	mu.Unlock()
	if gotConnects < 2 {
		t.Fatalf("expected half-open socket to time out and reconnect, connectCount=%d", gotConnects)
	}

	// Now send a request trying to spoof InternalHeader and verify Manager overwrites it.
	wsURL := strings.Replace(relaySrv.URL, "http://", "ws://", 1) + "/ws/client?tunnel=reconnect-box"
	cws, err := websocket.Dial(wsURL, "", relaySrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer cws.Close()

	ch, c2h, err := StartClientHandshake("reconnect-box", "very-strong-passphrase")
	if err != nil {
		t.Fatal(err)
	}
	c2hJSON, _ := json.Marshal(c2h)
	envBytes, _ := json.Marshal(Envelope{Type: "handshake_c2h", ClientID: "cli_spoof", Payload: string(c2hJSON)})
	if err := websocket.Message.Send(cws, string(envBytes)); err != nil {
		t.Fatal(err)
	}
	var h2cRaw string
	if err := websocket.Message.Receive(cws, &h2cRaw); err != nil {
		t.Fatal(err)
	}
	var h2cEnv Envelope
	_ = json.Unmarshal([]byte(h2cRaw), &h2cEnv)
	var h2c HandshakeH2C
	_ = json.Unmarshal([]byte(h2cEnv.Payload), &h2c)
	clientCipher, err := ch.Finish("cli_spoof", h2c)
	if err != nil {
		t.Fatal(err)
	}

	reqPlain, _ := json.Marshal(TunnelMessage{
		Op:      "http_req",
		ID:      "spoof1",
		Method:  "GET",
		Path:    "/v1/projects",
		Headers: map[string]string{"x-teamva-relay-internal": "attacker-forged"},
	})
	encReq, _ := clientCipher.Encrypt(reqPlain)
	reqEnv, _ := json.Marshal(Envelope{Type: "cipher", ClientID: "cli_spoof", Payload: encReq})
	if err := websocket.Message.Send(cws, string(reqEnv)); err != nil {
		t.Fatal(err)
	}
	var resRaw string
	if err := websocket.Message.Receive(cws, &resRaw); err != nil {
		t.Fatal(err)
	}
	if observedSecret != "real-internal-secret" {
		t.Fatalf("observed internal header = %q, want real-internal-secret", observedSecret)
	}
}

func TestDerivePSKAndHandshakeReplayAndClientCap(t *testing.T) {
	if maxRelayFrameBodyBytes != 12<<20 {
		t.Fatalf("maxRelayFrameBodyBytes = %d, want %d", maxRelayFrameBodyBytes, 12<<20)
	}
	psk := DerivePSK("tun-1", "my-secret-pass")
	if len(hex.EncodeToString(psk[:])) != 64 {
		t.Fatalf("unexpected PSK hex length")
	}

	mgr, err := NewManager(filepath.Join(t.TempDir(), "relay.json"), "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	var nonce1 [16]byte
	nonce1[0] = 1
	if !mgr.registerHandshakeClient(mgr.runGen, "cli_0", nonce1, nil) {
		t.Fatal("first handshake registration should succeed")
	}
	if !mgr.isHandshakeNonceSeen(nonce1, time.Now()) {
		t.Fatal("expected nonce1 to be marked seen")
	}
	if mgr.registerHandshakeClient(mgr.runGen, "cli_replay", nonce1, nil) {
		t.Fatal("replayed nonce1 must be rejected")
	}

	// Fill past maxRelayClients and verify oldest clients are evicted.
	for i := 2; i <= maxRelayClients+6; i++ {
		var n [16]byte
		n[0] = byte(i)
		n[1] = byte(i >> 8)
		if !mgr.registerHandshakeClient(mgr.runGen, fmt.Sprintf("cli_%d", i), n, nil) {
			t.Fatalf("registration %d failed", i)
		}
	}
	if got := mgr.Status().ActiveClients; got != maxRelayClients {
		t.Fatalf("ActiveClients = %d, want %d", got, maxRelayClients)
	}
}

func TestClientStateSSETokenDoesNotCancelReplacement(t *testing.T) {
	st := newClientState(nil)
	ctx1, cancel1 := context.WithCancel(context.Background())
	tok1 := st.registerSSE("stream-1", cancel1)

	ctx2, cancel2 := context.WithCancel(context.Background())
	tok2 := st.registerSSE("stream-1", cancel2)

	if ctx1.Err() == nil {
		t.Fatal("expected stream 1 to be cancelled by replacement")
	}
	st.stopSSEToken("stream-1", tok1)
	if ctx2.Err() != nil {
		t.Fatal("stale token1 must not cancel replacement stream 2")
	}
	st.stopSSEToken("stream-1", tok2)
	if ctx2.Err() == nil {
		t.Fatal("matching token2 must cancel stream 2")
	}
}

func TestHostAcceptHandshakeWithPSKAndNoCookieJarAndSSESendError(t *testing.T) {
	ch, c2h, err := StartClientHandshake("psk-tun", "strong-passphrase")
	if err != nil {
		t.Fatal(err)
	}
	psk := DerivePSK("psk-tun", "strong-passphrase")
	if _, _, err := HostAcceptHandshakeWithPSK([]byte("short"), "psk-tun", "cli_1", c2h); err == nil {
		t.Fatal("short PSK must be rejected")
	}
	hostCipher, h2c, err := HostAcceptHandshakeWithPSK(psk[:], "psk-tun", "cli_1", c2h)
	if err != nil {
		t.Fatalf("HostAcceptHandshakeWithPSK failed: %v", err)
	}
	if _, err := ch.Finish("cli_1", h2c); err != nil {
		t.Fatalf("client Finish failed: %v", err)
	}

	st := newClientState(hostCipher)
	st2 := newClientState(hostCipher)
	if st.httpClient.Jar == nil || st.sseClient.Jar == nil {
		t.Fatal("clientState HTTP/SSE clients must retain a per-client cookie jar for HttpOnly relay sessions")
	}
	if st.httpClient.Jar != st.sseClient.Jar {
		t.Fatal("clientState HTTP and SSE clients must share the same per-client cookie jar")
	}
	if st.httpClient.Jar == st2.httpClient.Jar {
		t.Fatal("distinct relay clients must not share a cookie jar")
	}

	// Verify handleSSEOpen terminates cleanly when sendEnv fails.
	linesSent := 0
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for i := 0; i < 5; i++ {
			fmt.Fprintf(w, "data: line-%d\n\n", i)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer sseSrv.Close()

	mgr, err := NewManager(filepath.Join(t.TempDir(), "relay.json"), sseSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	mgr.handleSSEOpen(context.Background(), "cli_1", st, TunnelMessage{
		Op:   "sse_open",
		ID:   "sse_err",
		Path: "/v1/events",
	}, func(env Envelope) error {
		linesSent++
		return fmt.Errorf("simulated websocket write failure")
	})
	if linesSent != 1 {
		t.Fatalf("expected SSE stream to stop after first send error, got %d sends", linesSent)
	}
}
