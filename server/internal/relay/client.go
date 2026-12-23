package relay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

const (
	defaultRelayPingInterval = 25 * time.Second
	defaultRelayReadTimeout  = 75 * time.Second
	defaultRelayDialTimeout  = 15 * time.Second
	defaultRelayWriteTimeout = 15 * time.Second
	maxRelaySSELineBytes     = 1 << 20
	maxRelayFrameBodyBytes   = 12 << 20
	maxRelayClients          = 64
	maxSeenHandshakeNonces   = 4096
	handshakeNonceTTL        = 10 * time.Minute
)

type Manager struct {
	configPath     string
	localBaseURL   string
	internalSecret string
	httpClient     *http.Client
	pingInterval   time.Duration
	readTimeout    time.Duration

	mu         sync.Mutex
	cfg        Config
	connected  bool
	lastError  string
	clients    map[string]*clientState
	seenNonces map[[16]byte]time.Time
	runGen     uint64
	cancelRun  context.CancelFunc
	closed     bool
}

type sseEntry struct {
	token  uint64
	cancel context.CancelFunc
}

type clientState struct {
	cipher       *SessionCipher
	sendMu       sync.Mutex
	httpClient   *http.Client
	sseClient    *http.Client
	lastActive   time.Time
	cancelMu     sync.Mutex
	nextSSEToken uint64
	sseStops     map[string]sseEntry
}

func noFollowRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func newClientState(cipher *SessionCipher) *clientState {
	// Each E2E client receives its own isolated cookie jar so HttpOnly session
	// cookies returned inside encrypted http_res frames work seamlessly for
	// browser clients without sharing cookies across different relay clients.
	jar, _ := cookiejar.New(nil)
	return &clientState{
		cipher:     cipher,
		httpClient: &http.Client{Timeout: 120 * time.Second, Jar: jar, CheckRedirect: noFollowRedirect},
		sseClient:  &http.Client{Jar: jar, CheckRedirect: noFollowRedirect},
		lastActive: time.Now(),
		sseStops:   make(map[string]sseEntry),
	}
}

func parseTunnelPath(rawPath string) (string, string, bool) {
	if !strings.HasPrefix(rawPath, "/") || strings.HasPrefix(rawPath, "//") || strings.ContainsAny(rawPath, "\r\n\x00") {
		return "", "", false
	}
	u, err := url.ParseRequestURI(rawPath)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" {
		return "", "", false
	}
	if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return "", "", false
	}
	if strings.ContainsRune(u.Path, '\x00') || strings.ContainsRune(u.Path, '\\') {
		return "", "", false
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == ".." {
			return "", "", false
		}
	}
	cleanPath := path.Clean(u.Path)
	if !strings.HasPrefix(cleanPath, "/") || strings.HasPrefix(cleanPath, "//") {
		return "", "", false
	}
	return cleanPath, u.RawQuery, true
}

func isValidTunnelPath(rawPath string) bool {
	_, _, ok := parseTunnelPath(rawPath)
	return ok
}

func isBlockedRelayLocalAdminRequest(method, rawPath string) bool {
	cleanPath, _, ok := parseTunnelPath(rawPath)
	if !ok {
		return true
	}
	upperMethod := strings.ToUpper(strings.TrimSpace(method))
	if cleanPath == "/desktop" || strings.HasPrefix(cleanPath, "/desktop/") {
		return true
	}
	segments := strings.Split(strings.TrimPrefix(cleanPath, "/"), "/")
	// Block GET/PUT/POST (and all methods) on /v1/system/programming-tools/*/model-providers*.
	if len(segments) >= 5 &&
		segments[0] == "v1" &&
		segments[1] == "system" &&
		segments[2] == "programming-tools" &&
		segments[4] == "model-providers" {
		return true
	}
	// Block PATCH/POST (any mutating method) on /v1/computers/*/computer-use*.
	if len(segments) >= 4 &&
		segments[0] == "v1" &&
		segments[1] == "computers" &&
		segments[3] == "computer-use" {
		if upperMethod != http.MethodGet && upperMethod != http.MethodHead {
			return true
		}
	}
	// Block /v1/projects/*/resources/*/open (local OS directory opener).
	if len(segments) >= 6 &&
		segments[0] == "v1" &&
		segments[1] == "projects" &&
		segments[3] == "resources" &&
		segments[5] == "open" {
		return true
	}
	// Block /v1/computers/*/skill-packages/*/open (local OS directory opener).
	if len(segments) >= 6 &&
		segments[0] == "v1" &&
		segments[1] == "computers" &&
		segments[3] == "skill-packages" &&
		segments[5] == "open" {
		return true
	}
	if upperMethod == http.MethodGet || upperMethod == http.MethodHead {
		return false
	}
	if cleanPath == "/v1/system/network-access" ||
		strings.HasPrefix(cleanPath, "/v1/system/network-access/") ||
		cleanPath == "/v1/system/relay" ||
		strings.HasPrefix(cleanPath, "/v1/system/relay/") ||
		cleanPath == "/v1/system/programming-tools" ||
		strings.HasPrefix(cleanPath, "/v1/system/programming-tools/") ||
		cleanPath == "/v1/mcp/servers" ||
		strings.HasPrefix(cleanPath, "/v1/mcp/servers/") {
		return true
	}
	return false
}

func NewManager(configPath, localBaseURL string, internalSecret ...string) (*Manager, error) {
	cfg, err := LoadConfig(configPath)
	if err != nil {
		return nil, err
	}
	secret := ""
	if len(internalSecret) > 0 {
		secret = internalSecret[0]
	}
	m := &Manager{
		configPath:     configPath,
		localBaseURL:   strings.TrimRight(localBaseURL, "/"),
		internalSecret: secret,
		httpClient:     &http.Client{Timeout: 120 * time.Second},
		pingInterval:   defaultRelayPingInterval,
		readTimeout:    defaultRelayReadTimeout,
		cfg:            cfg,
		clients:        make(map[string]*clientState),
		seenNonces:     make(map[[16]byte]time.Time),
	}
	if cfg.Enabled {
		m.startLocked()
	}
	return m, nil
}

func (m *Manager) Status() PublicStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return PublicStatus{
		Enabled:       m.cfg.Enabled,
		Connected:     m.connected,
		RelayURL:      m.cfg.RelayURL,
		TunnelID:      m.cfg.TunnelID,
		HostTokenSet:  strings.TrimSpace(m.cfg.HostToken) != "",
		PassphraseSet: strings.TrimSpace(m.cfg.Passphrase) != "",
		ActiveClients: len(m.clients),
		LastError:     m.lastError,
	}
}

func (m *Manager) Update(patch Config) (PublicStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	next := Config{
		Enabled:    patch.Enabled,
		RelayURL:   strings.TrimSpace(patch.RelayURL),
		TunnelID:   strings.TrimSpace(patch.TunnelID),
		HostToken:  patch.HostToken,
		Passphrase: patch.Passphrase,
	}
	if next.HostToken == KeepSecretSentinel {
		next.HostToken = m.cfg.HostToken
	}
	if next.Passphrase == KeepSecretSentinel {
		next.Passphrase = m.cfg.Passphrase
	}
	if err := next.Validate(); err != nil {
		return PublicStatus{}, err
	}
	if err := SaveConfig(m.configPath, next); err != nil {
		return PublicStatus{}, err
	}
	m.stopLocked()
	m.cfg = next
	m.lastError = ""
	if next.Enabled && !m.closed {
		m.startLocked()
	}
	return PublicStatus{
		Enabled:       m.cfg.Enabled,
		Connected:     m.connected,
		RelayURL:      m.cfg.RelayURL,
		TunnelID:      m.cfg.TunnelID,
		HostTokenSet:  strings.TrimSpace(m.cfg.HostToken) != "",
		PassphraseSet: strings.TrimSpace(m.cfg.Passphrase) != "",
		ActiveClients: len(m.clients),
		LastError:     m.lastError,
	}, nil
}

func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.stopLocked()
	m.mu.Unlock()
}

func (m *Manager) startLocked() {
	m.runGen++
	gen := m.runGen
	ctx, cancel := context.WithCancel(context.Background())
	m.cancelRun = cancel
	cfg := m.cfg
	go m.loop(ctx, gen, cfg)
}

func (m *Manager) stopLocked() {
	m.runGen++
	if m.cancelRun != nil {
		m.cancelRun()
		m.cancelRun = nil
	}
	m.connected = false
	for id, st := range m.clients {
		st.stopAllSSE()
		delete(m.clients, id)
	}
}

func (m *Manager) loop(ctx context.Context, gen uint64, cfg Config) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		established, err := m.runOnce(ctx, gen, cfg)
		m.mu.Lock()
		if m.runGen == gen {
			m.connected = false
			for id, st := range m.clients {
				st.stopAllSSE()
				delete(m.clients, id)
			}
			if err != nil && ctx.Err() == nil {
				m.lastError = err.Error()
			}
		}
		m.mu.Unlock()

		if established {
			backoff = time.Second
		}
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 15*time.Second {
			backoff *= 2
		}
	}
}

func buildHostWSURL(rawBase, tunnelID string) (string, string, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawBase))
	if err != nil {
		return "", "", err
	}
	switch parsed.Scheme {
	case "https", "wss":
		parsed.Scheme = "wss"
	case "http", "ws":
		parsed.Scheme = "ws"
	default:
		return "", "", errors.New("unsupported relay_url scheme")
	}
	if parsed.Hostname() == "" {
		return "", "", errors.New("relay_url missing host")
	}
	originScheme := "http"
	if parsed.Scheme == "wss" {
		originScheme = "https"
	}
	origin := originScheme + "://" + parsed.Host
	basePath := strings.TrimRight(parsed.Path, "/")
	parsed.Path = basePath + "/ws/host"
	parsed.RawPath = ""
	parsed.Fragment = ""
	q := parsed.Query()
	q.Set("tunnel", tunnelID)
	parsed.RawQuery = q.Encode()
	return parsed.String(), origin, nil
}

func dialWebSocket(ctx context.Context, wsCfg *websocket.Config) (*websocket.Conn, error) {
	if wsCfg == nil || wsCfg.Location == nil {
		return nil, errors.New("missing websocket config")
	}
	host := wsCfg.Location.Host
	if _, _, err := net.SplitHostPort(host); err != nil {
		port := "80"
		if wsCfg.Location.Scheme == "wss" {
			port = "443"
		}
		host = net.JoinHostPort(wsCfg.Location.Hostname(), port)
	}
	dialer := &net.Dialer{Timeout: defaultRelayDialTimeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, err
	}
	if wsCfg.Location.Scheme == "wss" {
		var tlsCfg *tls.Config
		if wsCfg.TlsConfig != nil {
			tlsCfg = wsCfg.TlsConfig.Clone()
		} else {
			tlsCfg = &tls.Config{}
		}
		if tlsCfg.ServerName == "" {
			tlsCfg.ServerName = wsCfg.Location.Hostname()
		}
		tlsConn := tls.Client(rawConn, tlsCfg)
		hsCtx, cancel := context.WithTimeout(ctx, defaultRelayDialTimeout)
		err = tlsConn.HandshakeContext(hsCtx)
		cancel()
		if err != nil {
			_ = rawConn.Close()
			return nil, err
		}
		rawConn = tlsConn
	}
	_ = rawConn.SetDeadline(time.Now().Add(defaultRelayDialTimeout))
	wsConn, err := websocket.NewClient(wsCfg, rawConn)
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	_ = rawConn.SetDeadline(time.Time{})
	return wsConn, nil
}

func (m *Manager) runOnce(ctx context.Context, gen uint64, cfg Config) (bool, error) {
	wsURL, origin, err := buildHostWSURL(cfg.RelayURL, cfg.TunnelID)
	if err != nil {
		return false, err
	}
	wsCfg, err := websocket.NewConfig(wsURL, origin)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(cfg.HostToken) != "" {
		wsCfg.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.HostToken))
	}
	conn, err := dialWebSocket(ctx, wsCfg)
	if err != nil {
		return false, err
	}
	defer conn.Close()

	pingDone := make(chan struct{})
	defer close(pingDone)

	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-pingDone:
		}
	}()

	m.mu.Lock()
	if m.runGen != gen {
		m.mu.Unlock()
		return false, ctx.Err()
	}
	m.connected = true
	m.lastError = ""
	m.mu.Unlock()

	var writeMu sync.Mutex
	sendEnv := func(env Envelope) error {
		encoded, err := json.Marshal(env)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(defaultRelayWriteTimeout))
		return websocket.Message.Send(conn, string(encoded))
	}

	pingInterval := m.pingInterval
	if pingInterval <= 0 {
		pingInterval = defaultRelayPingInterval
	}
	readTimeout := m.readTimeout
	if readTimeout <= 0 {
		readTimeout = defaultRelayReadTimeout
	}

	// Keep-alive ping loop.
	go func() {
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-pingDone:
				return
			case <-ticker.C:
				_ = sendEnv(Envelope{Type: "ping"})
			}
		}
	}()

	// Precompute the PBKDF2 PSK once per connection so incoming handshake_c2h
	// frames cannot trigger repeated 100k-iteration PBKDF2 work in the read loop.
	psk := DerivePSK(cfg.TunnelID, cfg.Passphrase)

	for {
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		var raw string
		if err := websocket.Message.Receive(conn, &raw); err != nil {
			return true, err
		}
		var env Envelope
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			continue
		}
		switch env.Type {
		case "pong":
			continue
		case "close":
			m.removeClient(env.ClientID)
		case "handshake_c2h":
			var c2h HandshakeC2H
			if err := json.Unmarshal([]byte(env.Payload), &c2h); err != nil {
				_ = sendEnv(Envelope{Type: "error", ClientID: env.ClientID, Payload: "invalid handshake"})
				continue
			}
			nonceKey, ok := decodeHandshakeNonce(c2h.CNonce)
			if !ok {
				_ = sendEnv(Envelope{Type: "error", ClientID: env.ClientID, Payload: "invalid client nonce"})
				continue
			}
			if m.isHandshakeNonceSeen(nonceKey, time.Now()) {
				_ = sendEnv(Envelope{Type: "error", ClientID: env.ClientID, Payload: "replayed handshake nonce"})
				continue
			}
			sess, h2c, err := HostAcceptHandshakeWithPSK(psk[:], cfg.TunnelID, env.ClientID, c2h)
			if err != nil {
				_ = sendEnv(Envelope{Type: "error", ClientID: env.ClientID, Payload: err.Error()})
				continue
			}
			if !m.registerHandshakeClient(gen, env.ClientID, nonceKey, sess) {
				_ = sendEnv(Envelope{Type: "error", ClientID: env.ClientID, Payload: "replayed handshake nonce"})
				continue
			}

			encodedH2C, _ := json.Marshal(h2c)
			_ = sendEnv(Envelope{Type: "handshake_h2c", ClientID: env.ClientID, Payload: string(encodedH2C)})
		case "cipher":
			st := m.getClient(env.ClientID)
			if st == nil {
				_ = sendEnv(Envelope{Type: "error", ClientID: env.ClientID, Payload: "unauthenticated client"})
				continue
			}
			pt, err := st.cipher.Decrypt(env.Payload)
			if err != nil {
				m.removeClient(env.ClientID)
				_ = sendEnv(Envelope{Type: "error", ClientID: env.ClientID, Payload: "decrypt failed"})
				continue
			}
			var msg TunnelMessage
			if err := json.Unmarshal(pt, &msg); err != nil {
				continue
			}
			switch msg.Op {
			case "http_req":
				go m.handleHTTPRequest(ctx, env.ClientID, st, msg, sendEnv)
			case "sse_open":
				go m.handleSSEOpen(ctx, env.ClientID, st, msg, sendEnv)
			case "sse_close":
				st.stopSSE(msg.ID)
			}
		}
	}
}

func (m *Manager) handleHTTPRequest(ctx context.Context, clientID string, st *clientState, msg TunnelMessage, sendEnv func(Envelope) error) {
	cleanPath, rawQuery, ok := parseTunnelPath(msg.Path)
	if !ok {
		m.sendEncrypted(clientID, st, TunnelMessage{Op: "http_res", ID: msg.ID, Status: http.StatusBadRequest, Error: "invalid path"}, sendEnv)
		return
	}
	if isBlockedRelayLocalAdminRequest(msg.Method, msg.Path) {
		forbiddenBody := []byte(`{"error":{"code":"local_access_required","message":"This setting can only be modified directly on the local host."}}`)
		m.sendEncrypted(clientID, st, TunnelMessage{
			Op:      "http_res",
			ID:      msg.ID,
			Status:  http.StatusForbidden,
			Headers: map[string]string{"Content-Type": "application/json"},
			BodyB64: base64.StdEncoding.EncodeToString(forbiddenBody),
		}, sendEnv)
		return
	}
	body, err := base64.StdEncoding.DecodeString(msg.BodyB64)
	if err != nil && msg.BodyB64 != "" {
		m.sendEncrypted(clientID, st, TunnelMessage{Op: "http_res", ID: msg.ID, Status: http.StatusBadRequest, Error: "invalid body"}, sendEnv)
		return
	}
	targetURL := m.localBaseURL + cleanPath
	if rawQuery != "" {
		targetURL += "?" + rawQuery
	}
	req, err := http.NewRequestWithContext(ctx, msg.Method, targetURL, bytes.NewReader(body))
	if err != nil {
		m.sendEncrypted(clientID, st, TunnelMessage{Op: "http_res", ID: msg.ID, Status: http.StatusBadGateway, Error: err.Error()}, sendEnv)
		return
	}
	for k, v := range msg.Headers {
		if strings.EqualFold(k, "host") || strings.EqualFold(k, "content-length") ||
			strings.EqualFold(k, "origin") || strings.EqualFold(k, "referer") ||
			strings.EqualFold(k, InternalHeader) {
			continue
		}
		req.Header.Set(k, v)
	}
	if m.internalSecret != "" {
		req.Header.Set(InternalHeader, m.internalSecret)
	}
	// Rewrite Origin to match the local loopback origin so same-origin CSRF
	// checks pass for authenticated E2E clients without weakening loopback rules.
	req.Header.Set("Origin", m.localBaseURL)
	resp, err := st.httpClient.Do(req)
	if err != nil {
		m.sendEncrypted(clientID, st, TunnelMessage{Op: "http_res", ID: msg.ID, Status: http.StatusBadGateway, Error: err.Error()}, sendEnv)
		return
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxRelayFrameBodyBytes+1))
	if err != nil {
		m.sendEncrypted(clientID, st, TunnelMessage{Op: "http_res", ID: msg.ID, Status: http.StatusBadGateway, Error: err.Error()}, sendEnv)
		return
	}
	if len(respBody) > maxRelayFrameBodyBytes {
		errPayload := []byte(`{"error":{"code":"relay_payload_too_large","message":"Response exceeds 12 MiB single-frame E2E relay limit; request a byte Range"}}`)
		m.sendEncrypted(clientID, st, TunnelMessage{
			Op:      "http_res",
			ID:      msg.ID,
			Status:  http.StatusRequestEntityTooLarge,
			Headers: map[string]string{"Content-Type": "application/json; charset=utf-8"},
			BodyB64: base64.StdEncoding.EncodeToString(errPayload),
		}, sendEnv)
		return
	}
	outHeaders := make(map[string]string, len(resp.Header))
	var setCookies []string
	for k, vals := range resp.Header {
		if strings.EqualFold(k, "set-cookie") {
			setCookies = append(setCookies, vals...)
			continue
		}
		if len(vals) > 0 {
			outHeaders[k] = strings.Join(vals, ", ")
		}
	}
	m.sendEncrypted(clientID, st, TunnelMessage{
		Op:         "http_res",
		ID:         msg.ID,
		Status:     resp.StatusCode,
		Headers:    outHeaders,
		SetCookies: setCookies,
		BodyB64:    base64.StdEncoding.EncodeToString(respBody),
	}, sendEnv)
}

func (m *Manager) handleSSEOpen(ctx context.Context, clientID string, st *clientState, msg TunnelMessage, sendEnv func(Envelope) error) {
	cleanPath, rawQuery, ok := parseTunnelPath(msg.Path)
	if !ok {
		m.sendEncrypted(clientID, st, TunnelMessage{Op: "sse_close", ID: msg.ID, Error: "invalid path"}, sendEnv)
		return
	}
	if isBlockedRelayLocalAdminRequest(http.MethodGet, msg.Path) {
		m.sendEncrypted(clientID, st, TunnelMessage{Op: "sse_close", ID: msg.ID, Error: "local_access_required"}, sendEnv)
		return
	}
	sseCtx, cancel := context.WithCancel(ctx)
	sseToken := st.registerSSE(msg.ID, cancel)
	defer func() {
		st.stopSSEToken(msg.ID, sseToken)
		cancel()
	}()

	targetURL := m.localBaseURL + cleanPath
	if rawQuery != "" {
		targetURL += "?" + rawQuery
	}
	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		m.sendEncrypted(clientID, st, TunnelMessage{Op: "sse_close", ID: msg.ID, Error: err.Error()}, sendEnv)
		return
	}
	for k, v := range msg.Headers {
		if strings.EqualFold(k, "host") || strings.EqualFold(k, "origin") ||
			strings.EqualFold(k, "referer") || strings.EqualFold(k, InternalHeader) {
			continue
		}
		req.Header.Set(k, v)
	}
	if m.internalSecret != "" {
		req.Header.Set(InternalHeader, m.internalSecret)
	}
	req.Header.Set("Origin", m.localBaseURL)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := st.sseClient.Do(req)
	if err != nil {
		m.sendEncrypted(clientID, st, TunnelMessage{Op: "sse_close", ID: msg.ID, Error: err.Error()}, sendEnv)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		m.sendEncrypted(clientID, st, TunnelMessage{
			Op:     "sse_close",
			ID:     msg.ID,
			Status: resp.StatusCode,
			Error:  fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode),
		}, sendEnv)
		return
	}

	reader := bufio.NewReader(resp.Body)
	for {
		line, readErr := readBoundedSSELine(reader, maxRelaySSELineBytes)
		if len(line) > 0 {
			if err := m.sendEncrypted(clientID, st, TunnelMessage{Op: "sse_chunk", ID: msg.ID, Data: line}, sendEnv); err != nil {
				return
			}
		}
		if readErr != nil {
			errText := ""
			if !errors.Is(readErr, io.EOF) && sseCtx.Err() == nil {
				errText = readErr.Error()
			}
			_ = m.sendEncrypted(clientID, st, TunnelMessage{Op: "sse_close", ID: msg.ID, Error: errText}, sendEnv)
			return
		}
	}
}

func readBoundedSSELine(reader *bufio.Reader, maxBytes int) (string, error) {
	var buf bytes.Buffer
	for {
		fragment, err := reader.ReadSlice('\n')
		if buf.Len()+len(fragment) > maxBytes {
			return "", errors.New("sse line exceeds maximum allowed length")
		}
		buf.Write(fragment)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buf.String(), err
		}
	}
}

func (m *Manager) sendEncrypted(clientID string, st *clientState, msg TunnelMessage, sendEnv func(Envelope) error) error {
	plain, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	// Hold per-client sendMu across Encrypt and WebSocket delivery so sequence
	// numbers on the wire remain strictly monotonic under concurrent HTTP + SSE.
	st.sendMu.Lock()
	defer st.sendMu.Unlock()
	payload, err := st.cipher.Encrypt(plain)
	if err != nil {
		return err
	}
	return sendEnv(Envelope{Type: "cipher", ClientID: clientID, Payload: payload})
}

func decodeHandshakeNonce(raw string) ([16]byte, bool) {
	var out [16]byte
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(decoded) != 16 {
		return out, false
	}
	copy(out[:], decoded)
	return out, true
}

func (m *Manager) isHandshakeNonceSeen(nonce [16]byte, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	ts, exists := m.seenNonces[nonce]
	return exists && now.Sub(ts) <= handshakeNonceTTL
}

func (m *Manager) registerHandshakeClient(gen uint64, clientID string, nonce [16]byte, sess *SessionCipher) bool {
	now := time.Now()
	var evicted []*clientState

	m.mu.Lock()
	if m.runGen != gen {
		m.mu.Unlock()
		return false
	}
	if ts, exists := m.seenNonces[nonce]; exists && now.Sub(ts) <= handshakeNonceTTL {
		m.mu.Unlock()
		return false
	}
	if len(m.seenNonces) >= maxSeenHandshakeNonces {
		for k, ts := range m.seenNonces {
			if now.Sub(ts) > handshakeNonceTTL {
				delete(m.seenNonces, k)
			}
		}
		for len(m.seenNonces) >= maxSeenHandshakeNonces {
			var oldestKey [16]byte
			var oldestTime time.Time
			first := true
			for k, ts := range m.seenNonces {
				if first || ts.Before(oldestTime) {
					oldestKey = k
					oldestTime = ts
					first = false
				}
			}
			delete(m.seenNonces, oldestKey)
		}
	}
	m.seenNonces[nonce] = now

	if old, ok := m.clients[clientID]; ok {
		evicted = append(evicted, old)
		delete(m.clients, clientID)
	}
	for len(m.clients) >= maxRelayClients {
		var oldestID string
		var oldestTime time.Time
		first := true
		for id, st := range m.clients {
			if first || st.lastActive.Before(oldestTime) {
				oldestID = id
				oldestTime = st.lastActive
				first = false
			}
		}
		if oldestID == "" {
			break
		}
		evicted = append(evicted, m.clients[oldestID])
		delete(m.clients, oldestID)
	}
	m.clients[clientID] = newClientState(sess)
	m.mu.Unlock()

	for _, st := range evicted {
		st.stopAllSSE()
	}
	return true
}

func (m *Manager) getClient(clientID string) *clientState {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.clients[clientID]
	if st != nil {
		st.lastActive = time.Now()
	}
	return st
}

func (m *Manager) removeClient(clientID string) {
	m.mu.Lock()
	st, ok := m.clients[clientID]
	if ok {
		delete(m.clients, clientID)
	}
	m.mu.Unlock()
	if ok {
		st.stopAllSSE()
	}
}

func (s *clientState) registerSSE(id string, cancel context.CancelFunc) uint64 {
	s.cancelMu.Lock()
	var prev context.CancelFunc
	if existing, ok := s.sseStops[id]; ok {
		prev = existing.cancel
	}
	s.nextSSEToken++
	token := s.nextSSEToken
	s.sseStops[id] = sseEntry{token: token, cancel: cancel}
	s.cancelMu.Unlock()
	if prev != nil {
		prev()
	}
	return token
}

func (s *clientState) stopSSEToken(id string, token uint64) {
	s.cancelMu.Lock()
	var cancel context.CancelFunc
	if existing, ok := s.sseStops[id]; ok && existing.token == token {
		cancel = existing.cancel
		delete(s.sseStops, id)
	}
	s.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *clientState) stopSSE(id string) {
	s.cancelMu.Lock()
	var cancel context.CancelFunc
	if existing, ok := s.sseStops[id]; ok {
		cancel = existing.cancel
		delete(s.sseStops, id)
	}
	s.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *clientState) stopAllSSE() {
	s.cancelMu.Lock()
	stops := s.sseStops
	s.sseStops = make(map[string]sseEntry)
	s.cancelMu.Unlock()
	for _, entry := range stops {
		entry.cancel()
	}
}
