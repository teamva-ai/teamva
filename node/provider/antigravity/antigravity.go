package antigravity

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	adapter "github.com/teamva-ai/teamva/node/provider"
	"github.com/teamva-ai/teamva/node/provider/process"
	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
)

type Client struct {
	adapter.UnsupportedOperations
	executable           string
	readOnly             bool
	disableTools         bool
	computerUse          bool
	systemPrompt         string
	mcpServers           map[string]json.RawMessage
	writableRepositories []string

	runMu  sync.Mutex
	mu     sync.Mutex
	proc   *acpProcess
	closed bool
}

type acpProcess struct {
	argsKey     string
	tree        *providerprocess.Tree
	stdin       io.WriteCloser
	writeMu     sync.Mutex
	stdinClosed bool
	pendingMu   sync.Mutex
	pending     map[int64]chan rpcMessage
	nextID      atomic.Int64
	done        chan struct{}

	runMu      sync.RWMutex
	currentRun *activeRunState
}

type activeRunState struct {
	runID        string
	approvalMode string
	readOnly     bool
	disableTools bool
	sink         adapter.Sink
	messageID    string
	reasonID     string

	stateMu     sync.Mutex
	sessionID   string
	outputBuf   strings.Builder
	reasonBuf   strings.Builder
	approvalsMu sync.Mutex
	approvals   map[string]chan adapter.ApprovalDecision
	cancelCtx   context.Context
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("antigravity acp rpc %d: %s", e.Code, e.Message)
}

func New(executable string) *Client {
	if strings.TrimSpace(executable) == "" {
		executable = "agy"
	}
	return &Client{executable: executable}
}

func (c *Client) Name() string { return "antigravity" }

func (c *Client) Probe(ctx context.Context) (adapter.CapabilityManifest, error) {
	manifest, _, err := c.Diagnose(ctx)
	return manifest, err
}

func (c *Client) Diagnose(ctx context.Context) (adapter.CapabilityManifest, []nodeprotocol.DiagnosticStep, error) {
	manifest := adapter.CapabilityManifest{
		Provider:          "antigravity",
		Streaming:         true,
		Resume:            true,
		Interrupt:         true,
		Approval:          true,
		MaxParallelRuns:   1,
		CapabilityVersion: 1,
	}
	steps := make([]nodeprotocol.DiagnosticStep, 0, 5)

	started := time.Now()
	resolved, err := exec.LookPath(c.executable)
	if err != nil {
		manifest.UnavailableReasonCode = "executable_not_found"
		steps = append(steps, diagnosticStep("executable", "CLI executable", "failed", "Antigravity CLI (agy) not found in PATH", err.Error(), started))
		steps = append(steps, skippedSteps("version", "server", "authentication", "models")...)
		return manifest, steps, nil
	}
	steps = append(steps, diagnosticStep("executable", "CLI executable", "success", "Found Antigravity CLI", resolved, started))

	started = time.Now()
	versionOut, err := providerprocess.CombinedOutput(ctx, exec.Command(resolved, "--version"), 1<<20)
	if err != nil {
		manifest.UnavailableReasonCode = "executable_failed"
		steps = append(steps, diagnosticStep("version", "CLI version", "failed", "Unable to execute agy --version", strings.TrimSpace(string(versionOut)), started))
		steps = append(steps, skippedSteps("server", "authentication", "models")...)
		return manifest, steps, nil
	}
	manifest.ProviderVersion = strings.TrimSpace(string(versionOut))
	steps = append(steps, diagnosticStep("version", "CLI version", "success", "Read Antigravity version", manifest.ProviderVersion, started))

	started = time.Now()
	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	proc, err := spawnACPProcess(resolved, nil)
	if err != nil {
		manifest.UnavailableReasonCode = "server_start_failed"
		steps = append(steps, diagnosticStep("server", "ACP server", "failed", "Failed to start agy acp", err.Error(), started))
		steps = append(steps, skippedSteps("authentication", "models")...)
		return manifest, steps, nil
	}
	defer proc.close()

	var initRes struct {
		AgentInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"agentInfo"`
	}
	if err := proc.call(probeCtx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		"clientInfo": map[string]any{"name": "teamva", "version": "1.0.0"},
	}, &initRes); err != nil {
		manifest.UnavailableReasonCode = "server_start_failed"
		steps = append(steps, diagnosticStep("server", "ACP server", "failed", "ACP initialize handshake failed", err.Error(), started))
		steps = append(steps, skippedSteps("authentication", "models")...)
		return manifest, steps, nil
	}
	if manifest.ProviderVersion == "" && initRes.AgentInfo.Version != "" {
		manifest.ProviderVersion = initRes.AgentInfo.Version
	}
	manifest.Available = true
	steps = append(steps, diagnosticStep("server", "ACP server", "success", "Connected to Antigravity ACP server", initRes.AgentInfo.Name+" "+initRes.AgentInfo.Version, started))

	started = time.Now()
	var newSessRes struct {
		SessionID string `json:"sessionId"`
		Models    struct {
			CurrentModelID  string `json:"currentModelId"`
			AvailableModels []struct {
				ModelID string `json:"modelId"`
				Name    string `json:"name"`
			} `json:"availableModels"`
		} `json:"models"`
	}
	if err := proc.call(probeCtx, "session/new", map[string]any{
		"cwd":        os.TempDir(),
		"mcpServers": []any{},
	}, &newSessRes); err != nil {
		manifest.UnavailableReasonCode = "needs_auth"
		steps = append(steps, diagnosticStep("authentication", "Authentication", "failed", "Not authenticated; run `agy acp --login` in your terminal", err.Error(), started))
		steps = append(steps, skippedSteps("models")...)
		return manifest, steps, nil
	}
	if newSessRes.SessionID != "" {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = proc.call(closeCtx, "session/close", map[string]any{"sessionId": newSessRes.SessionID}, nil)
		closeCancel()
	}
	manifest.Authenticated = true
	steps = append(steps, diagnosticStep("authentication", "Authentication", "success", "Antigravity CLI is authenticated", "", started))

	started = time.Now()
	models := make([]string, 0, len(newSessRes.Models.AvailableModels))
	for _, m := range newSessRes.Models.AvailableModels {
		if strings.TrimSpace(m.ModelID) != "" {
			models = append(models, m.ModelID)
		}
	}
	manifest.Models = models
	steps = append(steps, diagnosticStep("models", "Models", "success", fmt.Sprintf("Discovered %d models", len(models)), newSessRes.Models.CurrentModelID, started))
	return manifest, steps, nil
}

func (c *Client) Start(ctx context.Context, request adapter.RunRequest, sink adapter.Sink) (adapter.NativeSession, error) {
	return c.run(ctx, request, sink, false)
}

func (c *Client) Resume(ctx context.Context, request adapter.RunRequest, sink adapter.Sink) (adapter.NativeSession, error) {
	return c.run(ctx, request, sink, request.NativeSessionID != "")
}

func (c *Client) ensureProcess(ctx context.Context, resolved string, extraArgs []string) (*acpProcess, error) {
	key := resolved + "\x00" + strings.Join(extraArgs, "\x00")
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errors.New("antigravity client is closed")
	}
	if c.proc != nil && c.proc.argsKey == key && c.proc.isAlive() {
		proc := c.proc
		c.mu.Unlock()
		return proc, nil
	}
	old := c.proc
	c.proc = nil
	c.mu.Unlock()
	if old != nil {
		old.close()
	}

	proc, err := spawnACPProcess(resolved, extraArgs)
	if err != nil {
		return nil, err
	}
	proc.argsKey = key
	if err := proc.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		"clientInfo": map[string]any{"name": "teamva", "version": "1.0.0"},
	}, nil); err != nil {
		proc.close()
		return nil, err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		proc.close()
		return nil, errors.New("antigravity client is closed")
	}
	c.proc = proc
	c.mu.Unlock()
	return proc, nil
}

func (c *Client) dropProcess(proc *acpProcess) {
	c.mu.Lock()
	if c.proc == proc {
		c.proc = nil
	}
	c.mu.Unlock()
	if proc != nil {
		proc.close()
	}
}

func (c *Client) run(ctx context.Context, request adapter.RunRequest, sink adapter.Sink, resume bool) (adapter.NativeSession, error) {
	c.runMu.Lock()
	defer c.runMu.Unlock()

	readOnly := request.ReadOnly || c.readOnly
	disableTools := request.DisableTools || c.disableTools
	approvalMode := nodeprotocol.NormalizeApprovalMode(request.ApprovalMode)

	resolved, err := exec.LookPath(c.executable)
	if err != nil {
		return adapter.NativeSession{}, fmt.Errorf("antigravity executable not found: %w", err)
	}

	mcpServers, err := buildACPMCPServers(c.mcpServers, c.computerUse, readOnly, disableTools, request.MCPURL, request.MCPToken)
	if err != nil {
		return adapter.NativeSession{}, err
	}

	extraArgs := make([]string, 0, 4)
	if !readOnly && !disableTools && approvalMode == nodeprotocol.ApprovalModeFullAccess {
		extraArgs = append(extraArgs, "--dangerously-skip-permissions")
	}
	for _, repo := range c.writableRepositories {
		if repo != "" && repo != request.CWD {
			extraArgs = append(extraArgs, "--add-dir", repo)
		}
	}

	proc, err := c.ensureProcess(ctx, resolved, extraArgs)
	if err != nil {
		return adapter.NativeSession{}, err
	}

	runState := &activeRunState{
		runID:        request.RunID,
		approvalMode: approvalMode,
		readOnly:     readOnly,
		disableTools: disableTools,
		sink:         sink,
		messageID:    "agy-msg-" + request.RunID,
		reasonID:     "agy-reason-" + request.RunID,
		approvals:    make(map[string]chan adapter.ApprovalDecision),
		cancelCtx:    ctx,
	}
	proc.setCurrentRun(runState)
	defer proc.clearCurrentRun(runState)

	cwd := request.CWD
	if strings.TrimSpace(cwd) == "" {
		cwd = os.TempDir()
	}

	var sessionID string
	loaded := false
	if resume && request.NativeSessionID != "" {
		loadParams := map[string]any{
			"sessionId":  request.NativeSessionID,
			"cwd":        cwd,
			"mcpServers": mcpServers,
		}
		var loadRes struct {
			SessionID string `json:"sessionId"`
		}
		if err := proc.call(ctx, "session/load", loadParams, &loadRes); err == nil {
			sessionID = loadRes.SessionID
			if sessionID == "" {
				sessionID = request.NativeSessionID
			}
			loaded = true
		}
	}
	if !loaded {
		newParams := map[string]any{
			"cwd":        cwd,
			"mcpServers": mcpServers,
		}
		effectivePrompt := strings.TrimSpace(c.systemPrompt)
		if disableTools {
			noToolsNotice := "All tools are disabled for this turn. Do not call any tools, read files, or run commands; answer directly in text."
			if effectivePrompt != "" {
				effectivePrompt += "\n\n" + noToolsNotice
			} else {
				effectivePrompt = noToolsNotice
			}
		}
		if effectivePrompt != "" {
			newParams["_meta"] = map[string]any{
				"antigravity": map[string]any{
					"systemPrompt": map[string]any{"append": effectivePrompt},
				},
			}
		}
		var newRes struct {
			SessionID string `json:"sessionId"`
		}
		if err := proc.call(ctx, "session/new", newParams, &newRes); err != nil {
			c.dropProcess(proc)
			return adapter.NativeSession{}, err
		}
		sessionID = newRes.SessionID
	}

	runState.stateMu.Lock()
	runState.sessionID = sessionID
	runState.stateMu.Unlock()

	if strings.TrimSpace(request.Model) != "" {
		if err := proc.call(ctx, "session/set_model", map[string]any{
			"sessionId": sessionID,
			"modelId":   request.Model,
		}, nil); err != nil {
			return adapter.NativeSession{}, fmt.Errorf("antigravity set_model %s failed: %w", request.Model, err)
		}
	}

	if modeID := acpModeForRun(readOnly, disableTools, approvalMode); modeID != "" {
		if err := proc.call(ctx, "session/set_mode", map[string]any{
			"sessionId": sessionID,
			"modeId":    modeID,
		}, nil); err != nil && (readOnly || disableTools) {
			return adapter.NativeSession{}, fmt.Errorf("antigravity set_mode %s failed: %w", modeID, err)
		}
	}

	promptBlocks := buildACPPromptBlocks(request.Prompt, request.Attachments)
	var promptRes struct {
		StopReason string `json:"stopReason"`
	}
	promptErr := proc.call(ctx, "session/prompt", map[string]any{
		"sessionId": sessionID,
		"prompt":    promptBlocks,
	}, &promptRes)

	runState.stateMu.Lock()
	finalText := runState.outputBuf.String()
	finalReason := runState.reasonBuf.String()
	runState.stateMu.Unlock()

	if finalText != "" || finalReason != "" {
		snapshotCtx, cancelSnapshot := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if finalText != "" {
			_ = runState.emit(snapshotCtx, "output.snapshot", map[string]any{
				"id":    runState.messageID,
				"text":  finalText,
				"final": true,
			})
		}
		if finalReason != "" {
			_ = runState.emit(snapshotCtx, "reasoning.snapshot", map[string]any{
				"id":     runState.reasonID,
				"text":   finalReason,
				"status": "completed",
			})
		}
		cancelSnapshot()
	}

	native := adapter.NativeSession{ID: sessionID, Provider: "antigravity"}
	if promptErr != nil {
		if ctx.Err() != nil {
			_ = proc.notify("session/cancel", map[string]any{"sessionId": sessionID})
			_ = runState.emit(context.Background(), "run.finished", map[string]any{"status": "cancelled"})
			c.dropProcess(proc)
			return native, ctx.Err()
		}
		_ = runState.emit(context.Background(), "run.finished", map[string]any{"status": "failed", "reason": promptErr.Error()})
		if !proc.isAlive() {
			c.dropProcess(proc)
		}
		return native, promptErr
	}
	status := "succeeded"
	if promptRes.StopReason == "cancelled" {
		status = "cancelled"
	}
	_ = runState.emit(ctx, "run.finished", map[string]any{"status": status})
	return native, nil
}

func acpModeForRun(readOnly, disableTools bool, approvalMode string) string {
	if readOnly || disableTools {
		return "plan"
	}
	switch nodeprotocol.NormalizeApprovalMode(approvalMode) {
	case nodeprotocol.ApprovalModeAutoEdits:
		return "accept-edits"
	case nodeprotocol.ApprovalModeSupervised:
		return "default"
	default:
		return "accept-edits"
	}
}

func buildACPPromptBlocks(prompt string, attachments []nodeprotocol.Attachment) []map[string]any {
	blocks := make([]map[string]any, 0, 1+len(attachments))
	if strings.TrimSpace(prompt) != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": prompt})
	}
	for _, att := range attachments {
		mimeType, data := parseDataURL(att.DataURL, att.MimeType)
		if data == "" {
			continue
		}
		blocks = append(blocks, map[string]any{
			"type":     "image",
			"mimeType": mimeType,
			"data":     data,
		})
	}
	if len(blocks) == 0 {
		blocks = append(blocks, map[string]any{"type": "text", "text": ""})
	}
	return blocks
}

func parseDataURL(dataURL, fallbackMime string) (string, string) {
	if strings.HasPrefix(dataURL, "data:") {
		rest := strings.TrimPrefix(dataURL, "data:")
		if header, payload, ok := strings.Cut(rest, ","); ok {
			mime := fallbackMime
			if m, _, hasSemi := strings.Cut(header, ";"); hasSemi && m != "" {
				mime = m
			} else if header != "" {
				mime = header
			}
			if _, err := base64.StdEncoding.DecodeString(payload); err == nil {
				return mime, payload
			}
		}
	}
	return fallbackMime, ""
}

type runNotActiveError struct {
	provider string
	runID    string
}

func (e *runNotActiveError) Error() string {
	return fmt.Sprintf("%s run %s is not active", e.provider, e.runID)
}

func (e *runNotActiveError) RunNotActive() bool { return true }

func (c *Client) Interrupt(_ context.Context, runID string) error {
	c.mu.Lock()
	proc := c.proc
	c.mu.Unlock()
	if proc == nil {
		return &runNotActiveError{provider: c.Name(), runID: runID}
	}
	runState := proc.getCurrentRun()
	if runState == nil || runState.runID != runID {
		return &runNotActiveError{provider: c.Name(), runID: runID}
	}
	runState.stateMu.Lock()
	sid := runState.sessionID
	runState.stateMu.Unlock()
	if sid == "" {
		return &runNotActiveError{provider: c.Name(), runID: runID}
	}
	return proc.notify("session/cancel", map[string]any{"sessionId": sid})
}

func (c *Client) DecideApproval(_ context.Context, decision adapter.ApprovalDecision) error {
	c.mu.Lock()
	proc := c.proc
	c.mu.Unlock()
	if proc == nil {
		return fmt.Errorf("antigravity approval %s is not pending (run %s)", decision.RequestID, decision.RunID)
	}
	runState := proc.getCurrentRun()
	if runState == nil || runState.runID != decision.RunID {
		return fmt.Errorf("antigravity approval %s is not pending (run %s)", decision.RequestID, decision.RunID)
	}
	runState.approvalsMu.Lock()
	ch, ok := runState.approvals[decision.RequestID]
	if ok {
		delete(runState.approvals, decision.RequestID)
	}
	runState.approvalsMu.Unlock()
	if !ok {
		return fmt.Errorf("antigravity approval %s is not pending (run %s)", decision.RequestID, decision.RunID)
	}
	select {
	case ch <- decision:
	default:
	}
	return nil
}

func (c *Client) VerifySession(_ context.Context, sessionID string) (bool, error) {
	return strings.TrimSpace(sessionID) != "", nil
}

func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	proc := c.proc
	c.proc = nil
	c.mu.Unlock()
	if proc != nil {
		proc.close()
	}
	return nil
}

func spawnACPProcess(executable string, extraArgs []string) (*acpProcess, error) {
	args := append([]string{"acp"}, extraArgs...)
	cmd := exec.Command(executable, args...)
	stdinReader, stdinWriter, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		_ = stdinReader.Close()
		_ = stdinWriter.Close()
		return nil, err
	}
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		_ = stdinReader.Close()
		_ = stdinWriter.Close()
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		return nil, err
	}
	cmd.Stdin = stdinReader
	cmd.Stdout = stdoutWriter
	cmd.Stderr = stderrWriter

	tree, err := providerprocess.Start(cmd)
	_ = stdinReader.Close()
	_ = stdoutWriter.Close()
	_ = stderrWriter.Close()
	if err != nil {
		_ = stdinWriter.Close()
		_ = stdoutReader.Close()
		_ = stderrReader.Close()
		return nil, err
	}

	proc := &acpProcess{
		tree:    tree,
		stdin:   stdinWriter,
		pending: make(map[int64]chan rpcMessage),
		done:    make(chan struct{}),
	}
	go func() {
		defer stderrReader.Close()
		_, _ = io.Copy(io.Discard, stderrReader)
	}()
	go proc.readLoop(stdoutReader)
	return proc, nil
}

func (p *acpProcess) isAlive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *acpProcess) setCurrentRun(r *activeRunState) {
	p.runMu.Lock()
	p.currentRun = r
	p.runMu.Unlock()
}

func (p *acpProcess) getCurrentRun() *activeRunState {
	p.runMu.RLock()
	r := p.currentRun
	p.runMu.RUnlock()
	return r
}

func (p *acpProcess) clearCurrentRun(r *activeRunState) {
	p.runMu.Lock()
	if p.currentRun == r {
		p.currentRun = nil
	}
	p.runMu.Unlock()
}

func (p *acpProcess) close() {
	if p.tree != nil {
		// Terminate the process tree before closing stdin so descendants are
		// killed cleanly rather than orphaned if the leader exits on EOF.
		_ = p.tree.Close()
	}
	p.writeMu.Lock()
	if !p.stdinClosed && p.stdin != nil {
		p.stdinClosed = true
		_ = p.stdin.Close()
	}
	p.writeMu.Unlock()
}

func (p *acpProcess) writeJSON(payload any) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.stdinClosed || p.stdin == nil {
		return os.ErrClosed
	}
	_, err = p.stdin.Write(append(encoded, '\n'))
	return err
}

func (p *acpProcess) notify(method string, params any) error {
	return p.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (p *acpProcess) call(ctx context.Context, method string, params any, out any) error {
	id := p.nextID.Add(1)
	ch := make(chan rpcMessage, 1)
	p.pendingMu.Lock()
	p.pending[id] = ch
	p.pendingMu.Unlock()
	defer func() {
		p.pendingMu.Lock()
		delete(p.pending, id)
		p.pendingMu.Unlock()
	}()

	if err := p.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}); err != nil {
		return err
	}

	select {
	case msg, ok := <-ch:
		if !ok {
			return errors.New("antigravity acp process exited")
		}
		if msg.Error != nil {
			return msg.Error
		}
		if out != nil && len(msg.Result) > 0 {
			return json.Unmarshal(msg.Result, out)
		}
		return nil
	case <-p.done:
		return errors.New("antigravity acp process exited")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *acpProcess) readLoop(reader io.ReadCloser) {
	defer close(p.done)
	defer reader.Close()
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		if msg.Method == "" && len(msg.ID) > 0 {
			var id int64
			if json.Unmarshal(msg.ID, &id) == nil {
				p.pendingMu.Lock()
				ch, ok := p.pending[id]
				p.pendingMu.Unlock()
				if ok {
					select {
					case ch <- msg:
					default:
					}
				}
			}
			continue
		}
		switch msg.Method {
		case "session/update":
			if r := p.getCurrentRun(); r != nil {
				r.handleSessionUpdate(msg.Params)
			}
		case "session/request_permission":
			go p.handlePermissionRequest(msg.ID, msg.Params)
		default:
			if len(msg.ID) > 0 {
				_ = p.writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(msg.ID),
					"error":   map[string]any{"code": -32601, "message": "method not supported"},
				})
			}
		}
	}
	if scanner.Err() != nil && p.tree != nil {
		_ = p.tree.Terminate()
	}
}

func (r *activeRunState) handleSessionUpdate(raw json.RawMessage) {
	var params struct {
		Update map[string]any `json:"update"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || params.Update == nil {
		return
	}
	update := params.Update
	kind, _ := update["sessionUpdate"].(string)
	ctx := r.cancelCtx
	if ctx == nil {
		ctx = context.Background()
	}
	switch kind {
	case "agent_message_chunk":
		text := extractContentText(update["content"])
		if text != "" {
			r.stateMu.Lock()
			r.outputBuf.WriteString(text)
			r.stateMu.Unlock()
			_ = r.emit(ctx, "output.delta", map[string]any{
				"message_id": r.messageID,
				"text":       text,
			})
		}
	case "agent_thought_chunk":
		text := extractContentText(update["content"])
		if text != "" {
			r.stateMu.Lock()
			r.reasonBuf.WriteString(text)
			reasonText := r.reasonBuf.String()
			r.stateMu.Unlock()
			_ = r.emit(ctx, "reasoning.snapshot", map[string]any{
				"id":     r.reasonID,
				"text":   reasonText,
				"status": "running",
			})
		}
	case "tool_call", "tool_call_update":
		callID := firstString(update, "toolCallId", "id")
		toolName := firstString(update, "title", "toolName", "name", "kind")
		status := firstString(update, "status")
		if status == "" {
			status = "running"
		}
		payload := map[string]any{
			"id":     callID,
			"tool":   toolName,
			"status": status,
		}
		if rawInput, ok := update["rawInput"]; ok {
			payload["input"] = rawInput
		}
		if rawOutput, ok := update["rawOutput"]; ok {
			payload["output"] = rawOutput
		}
		_ = r.emit(ctx, "provider.tool", payload)
	case "usage_update", "turn_usage":
		if payload, ok := normalizeACPUsage(update); ok {
			_ = r.emit(ctx, "usage.updated", payload)
		}
	}
}

func normalizeACPUsage(update map[string]any) (map[string]any, bool) {
	source := update
	if nested, ok := update["usage"].(map[string]any); ok && len(nested) > 0 {
		source = nested
	}
	inputTokens, hasInput := firstInt64(source, "input_tokens", "inputTokens", "input", "promptTokens", "prompt_tokens")
	outputTokens, hasOutput := firstInt64(source, "output_tokens", "outputTokens", "output", "completionTokens", "completion_tokens")
	totalTokens, hasTotal := firstInt64(source, "total_tokens", "totalTokens", "total", "used")
	if !hasTotal && (hasInput || hasOutput) {
		totalTokens = inputTokens + outputTokens
		hasTotal = true
	}
	if !hasInput && !hasOutput && !hasTotal {
		return nil, false
	}
	payload := map[string]any{
		"accounting_mode": "delta",
		"input_tokens":    inputTokens,
		"output_tokens":   outputTokens,
		"total_tokens":    totalTokens,
	}
	if cacheRead, ok := firstInt64(source, "cache_read_tokens", "cacheReadTokens", "cached_input_tokens", "cachedInputTokens"); ok {
		payload["cache_read_tokens"] = cacheRead
	}
	if cacheWrite, ok := firstInt64(source, "cache_write_tokens", "cacheWriteTokens"); ok {
		payload["cache_write_tokens"] = cacheWrite
	}
	if ctxWindow, ok := firstInt64(source, "context_window", "contextWindow", "model_context_window", "size"); ok && ctxWindow > 0 {
		payload["context_window"] = ctxWindow
	} else if ctxWindow, ok := firstInt64(update, "context_window", "contextWindow", "model_context_window", "size"); ok && ctxWindow > 0 {
		payload["context_window"] = ctxWindow
	}
	return payload, true
}

func firstInt64(values map[string]any, keys ...string) (int64, bool) {
	for _, k := range keys {
		raw, exists := values[k]
		if !exists || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case float64:
			if v >= 0 {
				return int64(v), true
			}
		case int64:
			if v >= 0 {
				return v, true
			}
		case int:
			if v >= 0 {
				return int64(v), true
			}
		case json.Number:
			if n, err := v.Int64(); err == nil && n >= 0 {
				return n, true
			}
		}
	}
	return 0, false
}

type acpPermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

func (p *acpProcess) handlePermissionRequest(rawID json.RawMessage, rawParams json.RawMessage) {
	r := p.getCurrentRun()
	if r == nil {
		p.replyPermission(rawID, "cancelled", "")
		return
	}
	var params struct {
		SessionID string `json:"sessionId"`
		ToolCall  struct {
			ToolCallID string         `json:"toolCallId"`
			Title      string         `json:"title"`
			Kind       string         `json:"kind"`
			RawInput   map[string]any `json:"rawInput"`
		} `json:"toolCall"`
		Options []acpPermissionOption `json:"options"`
	}
	if err := json.Unmarshal(rawParams, &params); err != nil {
		p.replyPermission(rawID, "cancelled", "")
		return
	}

	allowOnce := findOption(params.Options, "allow_once", "allow_always")
	allowAlways := findOption(params.Options, "allow_always", "allow_once")
	rejectOnce := findOption(params.Options, "reject_once", "reject_always")

	if r.disableTools {
		p.replyPermission(rawID, "selected", rejectOnce)
		return
	}

	toolName := params.ToolCall.Title
	if toolName == "" {
		toolName = params.ToolCall.Kind
	}
	if r.readOnly {
		if acpReadOnlyAllowsTool(params.ToolCall.Kind, toolName) {
			p.replyPermission(rawID, "selected", allowAlways)
		} else {
			p.replyPermission(rawID, "selected", rejectOnce)
		}
		return
	}
	if r.approvalMode == nodeprotocol.ApprovalModeFullAccess || acpAutoAllowsTool(r.approvalMode, params.ToolCall.Kind, toolName) {
		p.replyPermission(rawID, "selected", allowAlways)
		return
	}

	reqID := strings.Trim(string(rawID), `"`)
	if reqID == "" {
		reqID = params.ToolCall.ToolCallID
	}
	ch := make(chan adapter.ApprovalDecision, 1)
	r.approvalsMu.Lock()
	r.approvals[reqID] = ch
	r.approvalsMu.Unlock()
	defer func() {
		r.approvalsMu.Lock()
		delete(r.approvals, reqID)
		r.approvalsMu.Unlock()
	}()

	ctx := r.cancelCtx
	if ctx == nil {
		ctx = context.Background()
	}
	_ = r.emit(ctx, "approval.requested", map[string]any{
		"request_id":  reqID,
		"action_kind": toolName,
		"normalized_action": map[string]any{
			"kind":  params.ToolCall.Kind,
			"title": params.ToolCall.Title,
			"input": params.ToolCall.RawInput,
		},
		"risk": "high",
	})

	select {
	case decision := <-ch:
		if decision.Decision == "approved" {
			chosen := allowOnce
			if decision.Scope == "session" || decision.Scope == "always" {
				chosen = allowAlways
			}
			p.replyPermission(rawID, "selected", chosen)
		} else {
			p.replyPermission(rawID, "selected", rejectOnce)
		}
	case <-p.done:
		return
	case <-ctx.Done():
		p.replyPermission(rawID, "cancelled", "")
	}
}

func (p *acpProcess) replyPermission(rawID json.RawMessage, outcome, optionID string) {
	resultOutcome := map[string]any{"outcome": outcome}
	if outcome == "selected" && optionID != "" {
		resultOutcome["optionId"] = optionID
	} else if outcome == "selected" && optionID == "" {
		resultOutcome["outcome"] = "cancelled"
	}
	_ = p.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(rawID),
		"result":  map[string]any{"outcome": resultOutcome},
	})
}

func findOption(options []acpPermissionOption, preferred, fallback string) string {
	for _, opt := range options {
		if opt.Kind == preferred {
			return opt.OptionID
		}
	}
	for _, opt := range options {
		if opt.Kind == fallback {
			return opt.OptionID
		}
	}
	return ""
}

var teamvaReadOnlyMCPTools = map[string]bool{
	"issue_get":           true,
	"issue_list":          true,
	"issue_comment_list":  true,
	"issue_agents_list":   true,
	"issue_agent_status":  true,
	"issue_agent_context": true,
	"memory_list":         true,
	"memory_get":          true,
	"work_records_query":  true,
	"work_record_get":     true,
	"work_history_read":   true,
	"work_records_list":   true,
	"inspiration_list":    true,
	"inspiration_get":     true,
	"inspirations_list":   true,
}

var teamvaMutatingMCPTools = map[string]bool{
	"issue_comment_create":     true,
	"issue_comment_update":     true,
	"issue_comment_update_own": true,
	"memory_create":            true,
	"memory_update":            true,
}

func normalizeTeamvaMCPToolName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return ""
	}
	for _, mcpPrefix := range []string{"mcp__", "mcp:", "mcp/"} {
		if strings.HasPrefix(n, mcpPrefix+"teamva-issue") {
			n = strings.TrimPrefix(n, mcpPrefix)
			break
		}
	}
	if strings.HasPrefix(n, "teamva-issue") {
		rest := strings.TrimPrefix(n, "teamva-issue")
		for _, sep := range []string{"__", "_", "/", ":", "."} {
			if strings.HasPrefix(rest, sep) {
				n = strings.TrimPrefix(rest, sep)
				break
			}
		}
	}
	return n
}

func isTeamvaBuiltinMCPTool(name string) bool {
	canon := normalizeTeamvaMCPToolName(name)
	return teamvaReadOnlyMCPTools[canon] || teamvaMutatingMCPTools[canon]
}

func isTeamvaReadOnlyMCPTool(name string) bool {
	canon := normalizeTeamvaMCPToolName(name)
	return teamvaReadOnlyMCPTools[canon]
}

func acpAutoAllowsTool(mode, kind, title string) bool {
	k := strings.ToLower(strings.TrimSpace(kind))
	t := strings.ToLower(strings.TrimSpace(title))
	switch k {
	case "execute", "bash", "terminal", "shell", "command":
		return false
	case "edit", "write", "delete", "move", "patch":
		return mode == nodeprotocol.ApprovalModeAutoEdits
	case "read", "search", "fetch", "think":
		return true
	}
	return isTeamvaBuiltinMCPTool(t) || isTeamvaBuiltinMCPTool(k)
}

func acpReadOnlyAllowsTool(kind, title string) bool {
	k := strings.ToLower(strings.TrimSpace(kind))
	t := strings.ToLower(strings.TrimSpace(title))
	switch k {
	case "execute", "bash", "terminal", "shell", "command", "edit", "write", "delete", "move", "patch":
		return false
	case "read", "search", "fetch", "think":
		return true
	}
	return isTeamvaReadOnlyMCPTool(t) || isTeamvaReadOnlyMCPTool(k)
}

func (r *activeRunState) emit(ctx context.Context, eventType string, payload map[string]any) error {
	if r.sink == nil {
		return nil
	}
	return r.sink(ctx, adapter.Event{
		RunID:      r.runID,
		Type:       eventType,
		Payload:    payload,
		OccurredAt: time.Now().UTC(),
	})
}

func extractContentText(content any) string {
	formatBlock := func(m map[string]any) string {
		if text, ok := m["text"].(string); ok && text != "" {
			return text
		}
		if typ, _ := m["type"].(string); typ == "image" {
			mimeType, _ := m["mimeType"].(string)
			data, _ := m["data"].(string)
			if mimeType != "" && data != "" {
				return fmt.Sprintf("\n![image](data:%s;base64,%s)\n", mimeType, data)
			}
		}
		return ""
	}
	switch typed := content.(type) {
	case map[string]any:
		return formatBlock(typed)
	case []any:
		var b strings.Builder
		for _, item := range typed {
			if m, ok := item.(map[string]any); ok {
				b.WriteString(formatBlock(m))
			}
		}
		return b.String()
	}
	return ""
}

func firstString(values map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := values[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func diagnosticStep(id, label, status, message, detail string, started time.Time) nodeprotocol.DiagnosticStep {
	return nodeprotocol.DiagnosticStep{
		ID:         id,
		Label:      label,
		Status:     status,
		Message:    message,
		Detail:     detail,
		DurationMS: time.Since(started).Milliseconds(),
	}
}

func skippedSteps(ids ...string) []nodeprotocol.DiagnosticStep {
	labels := map[string]string{
		"version":        "CLI version",
		"server":         "ACP server",
		"authentication": "Authentication",
		"models":         "Models",
	}
	steps := make([]nodeprotocol.DiagnosticStep, 0, len(ids))
	for _, id := range ids {
		steps = append(steps, nodeprotocol.DiagnosticStep{
			ID:      id,
			Label:   labels[id],
			Status:  "skipped",
			Message: "Skipped because an earlier check failed",
		})
	}
	return steps
}
