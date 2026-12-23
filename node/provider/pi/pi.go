package pi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	adapter "github.com/teamva-ai/teamva/node/provider"
	providerprocess "github.com/teamva-ai/teamva/node/provider/process"
	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
)

const maxRPCLineBytes = 16 << 20

type Client struct {
	executable           string
	configDir            string
	dataDir              string
	agentDir             string
	sessionDir           string
	readOnly             bool
	disableTools         bool
	computerUse          bool
	systemPrompt         string
	skills               []nodeprotocol.SkillPayload
	skillDirs            []string
	writableRepositories []string

	runMu     sync.Mutex
	mu        sync.Mutex
	activeRun *activeRunState
	closed    bool
}

type rpcProcess struct {
	tree        *providerprocess.Tree
	stdin       io.WriteCloser
	writeMu     sync.Mutex
	stdinClosed bool
	pendingMu   sync.Mutex
	pending     map[string]chan rpcResponse
	nextID      atomic.Int64
	done        chan struct{}
	stderrMu    sync.Mutex
	stderrBuf   bytes.Buffer
}

type rpcResponse struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   string          `json:"error,omitempty"`
}

type activeRunState struct {
	runID         string
	cwd           string
	approvalMode  string
	readOnly      bool
	disableTools  bool
	contextWindow int
	proc          *rpcProcess
	sink          adapter.Sink
	cancelCtx     context.Context

	stateMu        sync.Mutex
	sessionID      string
	msgIndex       int
	currentMsgID   string
	currentMsgBuf  strings.Builder
	reasonIndex    int
	currentReason  string
	reasonBuf      strings.Builder
	lastError      string
	aborted        bool
	agentEnded     bool
	agentEndCh     chan struct{}
	compactionSeq  int
	activeCompact  string

	approvalsMu sync.Mutex
	approvals   map[string]chan adapter.ApprovalDecision
}

func New(executable string) *Client {
	if strings.TrimSpace(executable) == "" {
		executable = "pi"
	}
	return &Client{executable: executable}
}

func (c *Client) Name() string { return "pi" }

func (c *Client) Probe(ctx context.Context) (adapter.CapabilityManifest, error) {
	manifest, _, err := c.Diagnose(ctx)
	return manifest, err
}

func (c *Client) Diagnose(ctx context.Context) (adapter.CapabilityManifest, []nodeprotocol.DiagnosticStep, error) {
	manifest := adapter.CapabilityManifest{
		Provider:          "pi",
		Streaming:         true,
		Resume:            true,
		Interrupt:         true,
		Approval:          true,
		MaxParallelRuns:   1,
		CapabilityVersion: 1,
	}
	steps := make([]nodeprotocol.DiagnosticStep, 0, 5)

	started := time.Now()
	resolved, err := resolveExecutable(c.executable)
	if err != nil {
		manifest.UnavailableReasonCode = "executable_not_found"
		steps = append(steps, diagnosticStep("executable", "CLI executable", "failed", "Pi CLI (pi) not found in PATH", err.Error(), started))
		steps = append(steps, skippedSteps("version", "server", "authentication", "models")...)
		return manifest, steps, nil
	}
	steps = append(steps, diagnosticStep("executable", "CLI executable", "success", "Found Pi CLI", resolved, started))

	started = time.Now()
	versionCmd := exec.Command(resolved, "--version")
	versionCmd.Env = buildPiEnv(os.Environ(), "", nil)
	versionOut, err := providerprocess.CombinedOutput(ctx, versionCmd, 1<<20)
	if err != nil {
		manifest.UnavailableReasonCode = "executable_failed"
		steps = append(steps, diagnosticStep("version", "CLI version", "failed", "Unable to execute pi --version", strings.TrimSpace(string(versionOut)), started))
		steps = append(steps, skippedSteps("server", "authentication", "models")...)
		return manifest, steps, nil
	}
	manifest.ProviderVersion = firstLine(strings.TrimSpace(string(versionOut)))
	steps = append(steps, diagnosticStep("version", "CLI version", "success", "Read Pi version", manifest.ProviderVersion, started))

	started = time.Now()
	probeAgentDir := c.agentDir
	var cleanupDir string
	if probeAgentDir == "" {
		tmpDir, mkErr := os.MkdirTemp("", "teamva-pi-probe-")
		if mkErr != nil {
			manifest.UnavailableReasonCode = "server_start_failed"
			steps = append(steps, diagnosticStep("server", "RPC runtime", "failed", "Failed to prepare temporary probe directory", mkErr.Error(), started))
			steps = append(steps, skippedSteps("authentication", "models")...)
			return manifest, steps, nil
		}
		cleanupDir = tmpDir
		probeAgentDir = filepath.Join(tmpDir, "pi-agent")
		_ = os.MkdirAll(probeAgentDir, 0o700)
		linkUserPiFiles(probeAgentDir)
	}
	if cleanupDir != "" {
		defer os.RemoveAll(cleanupDir)
	}

	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	args := []string{
		"--mode", "rpc",
		"--no-session",
		"--no-extensions",
		"--no-skills",
		"--no-prompt-templates",
		"--no-themes",
	}
	proc, err := spawnRPCProcess(resolved, args, os.TempDir(), probeAgentDir, nil, nil)
	if err != nil {
		manifest.UnavailableReasonCode = "server_start_failed"
		steps = append(steps, diagnosticStep("server", "RPC runtime", "failed", "Failed to start pi --mode rpc", err.Error(), started))
		steps = append(steps, skippedSteps("authentication", "models")...)
		return manifest, steps, nil
	}
	defer proc.close()

	var stateRes struct {
		SessionID string `json:"sessionId"`
	}
	if err := proc.call(probeCtx, "get_state", nil, &stateRes); err != nil {
		manifest.UnavailableReasonCode = "server_start_failed"
		steps = append(steps, diagnosticStep("server", "RPC runtime", "failed", "Pi RPC get_state handshake failed", proc.decorateError(err), started))
		steps = append(steps, skippedSteps("authentication", "models")...)
		return manifest, steps, nil
	}
	manifest.Available = true
	steps = append(steps, diagnosticStep("server", "RPC runtime", "success", "Connected to Pi JSONL RPC runtime", manifest.ProviderVersion, started))

	started = time.Now()
	var modelsRes struct {
		Models []struct {
			Provider      string `json:"provider"`
			ID            string `json:"id"`
			Name          string `json:"name"`
			ContextWindow int    `json:"contextWindow"`
		} `json:"models"`
	}
	if err := proc.call(probeCtx, "get_available_models", nil, &modelsRes); err != nil {
		manifest.UnavailableReasonCode = "needs_auth"
		steps = append(steps, diagnosticStep("authentication", "Authentication", "failed", "Failed to query authenticated models from Pi", err.Error(), started))
		steps = append(steps, skippedSteps("models")...)
		return manifest, steps, nil
	}

	seen := make(map[string]struct{}, len(modelsRes.Models))
	models := make([]string, 0, len(modelsRes.Models))
	for _, m := range modelsRes.Models {
		id := formatPiModelID(m.Provider, m.ID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		models = append(models, id)
	}
	if len(models) == 0 {
		manifest.UnavailableReasonCode = "needs_auth"
		steps = append(steps, diagnosticStep(
			"authentication",
			"Authentication",
			"failed",
			"No authenticated models available; run `pi` and execute `/login`, or configure API credentials in ~/.pi/agent/auth.json",
			"",
			started,
		))
		steps = append(steps, skippedSteps("models")...)
		return manifest, steps, nil
	}

	manifest.Authenticated = true
	manifest.Models = models
	steps = append(steps, diagnosticStep("authentication", "Authentication", "success", "Pi CLI has authenticated model providers", "", started))

	started = time.Now()
	steps = append(steps, diagnosticStep("models", "Models", "success", fmt.Sprintf("Discovered %d models", len(models)), models[0], started))
	return manifest, steps, nil
}

func (c *Client) Start(ctx context.Context, request adapter.RunRequest, sink adapter.Sink) (adapter.NativeSession, error) {
	return c.run(ctx, request, sink, false)
}

func (c *Client) Resume(ctx context.Context, request adapter.RunRequest, sink adapter.Sink) (adapter.NativeSession, error) {
	return c.run(ctx, request, sink, strings.TrimSpace(request.NativeSessionID) != "")
}

func (c *Client) run(ctx context.Context, request adapter.RunRequest, sink adapter.Sink, resume bool) (adapter.NativeSession, error) {
	c.runMu.Lock()
	defer c.runMu.Unlock()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return adapter.NativeSession{}, errors.New("pi client is closed")
	}
	c.mu.Unlock()

	resolved, err := resolveExecutable(c.executable)
	if err != nil {
		return adapter.NativeSession{}, fmt.Errorf("pi executable not found: %w", err)
	}

	readOnly := request.ReadOnly || c.readOnly
	disableTools := request.DisableTools || c.disableTools
	approvalMode := nodeprotocol.NormalizeApprovalMode(request.ApprovalMode)

	agentDir := c.agentDir
	var tempDir string
	if agentDir == "" {
		tmp, mkErr := os.MkdirTemp("", "teamva-pi-run-")
		if mkErr != nil {
			return adapter.NativeSession{}, mkErr
		}
		tempDir = tmp
		agentDir = filepath.Join(tmp, "pi-agent")
		if err := os.MkdirAll(agentDir, 0o700); err != nil {
			_ = os.RemoveAll(tmp)
			return adapter.NativeSession{}, err
		}
		linkUserPiFiles(agentDir)
	} else {
		linkUserPiFiles(agentDir)
	}
	if tempDir != "" {
		defer os.RemoveAll(tempDir)
	}

	extPath := ""
	if !disableTools {
		if c.configDir != "" {
			candidate := filepath.Join(c.configDir, extensionFilename)
			if _, statErr := os.Stat(candidate); statErr != nil {
				if writeErr := writePrivateFile(candidate, []byte(teamvaExtensionSource)); writeErr != nil {
					return adapter.NativeSession{}, writeErr
				}
			}
			extPath = candidate
		} else {
			if tempDir == "" {
				tmp, mkErr := os.MkdirTemp("", "teamva-pi-ext-")
				if mkErr != nil {
					return adapter.NativeSession{}, mkErr
				}
				tempDir = tmp
				defer os.RemoveAll(tempDir)
			}
			extPath = filepath.Join(tempDir, extensionFilename)
			if err := writePrivateFile(extPath, []byte(teamvaExtensionSource)); err != nil {
				return adapter.NativeSession{}, err
			}
		}
	}

	args := []string{
		"--mode", "rpc",
		"--no-extensions",
		"--no-skills",
		"--no-prompt-templates",
		"--no-themes",
	}

	if c.sessionDir != "" {
		args = append(args, "--session-dir", c.sessionDir)
		if resume {
			if sessionFile := findSessionFile(c.sessionDir, request.NativeSessionID); sessionFile != "" {
				args = append(args, "--session", sessionFile)
			}
		}
	} else {
		args = append(args, "--no-session")
	}

	if model := strings.TrimSpace(request.Model); model != "" {
		args = append(args, "--model", model)
	}

	effectivePrompt := c.systemPrompt
	if disableTools {
		args = append(args, "--no-tools", "--no-context-files")
		if request.DisableTools && !c.disableTools && c.configDir != "" && len(c.skills) > 0 {
			if skillsBlock := buildInlineSkillsPrompt(c.configDir, c.skills); skillsBlock != "" {
				if strings.TrimSpace(effectivePrompt) != "" {
					effectivePrompt += "\n\n" + skillsBlock
				} else {
					effectivePrompt = skillsBlock
				}
			}
		}
	} else {
		if extPath != "" {
			args = append(args, "-e", extPath)
		}
		for _, skillDir := range c.skillDirs {
			args = append(args, "--skill", skillDir)
		}
	}
	if strings.TrimSpace(effectivePrompt) != "" {
		args = append(args, "--append-system-prompt", effectivePrompt)
	}

	cwd := strings.TrimSpace(request.CWD)
	if cwd == "" {
		cwd = os.TempDir()
	}

	writableJSON, _ := json.Marshal(c.writableRepositories)
	protected := make([]string, 0, 8)
	if c.dataDir != "" {
		protected = append(protected, c.dataDir)
	}
	if agentDir != "" {
		protected = append(protected, agentDir)
	}
	if c.sessionDir != "" {
		protected = append(protected, c.sessionDir)
	}
	mcpConfigFile := ""
	if c.configDir != "" {
		protected = append(protected,
			filepath.Join(c.configDir, managedMCPFilename),
			filepath.Join(c.configDir, extensionFilename),
			filepath.Join(c.configDir, "AGENTS.md"),
		)
	}
	stagedMCP := ""
	if agentDir != "" {
		stagedMCP = filepath.Join(agentDir, managedMCPFilename)
	}
	if !disableTools {
		if !readOnly && c.configDir != "" {
			candidateMCP := filepath.Join(c.configDir, managedMCPFilename)
			if rawMCP, readErr := os.ReadFile(candidateMCP); readErr == nil {
				if stagedMCP != "" && writePrivateFile(stagedMCP, rawMCP) == nil {
					mcpConfigFile = stagedMCP
					defer func() { _ = os.Remove(stagedMCP) }()
				} else {
					mcpConfigFile = candidateMCP
				}
			}
		}
		if extPath != "" {
			protected = append(protected, extPath)
		}
	}
	if mcpConfigFile == "" && stagedMCP != "" {
		_ = os.Remove(stagedMCP)
	}
	protectedJSON, _ := json.Marshal(protected)

	extraEnv := map[string]string{
		"TEAMVA_READ_ONLY":       boolEnv(readOnly),
		"TEAMVA_APPROVAL_MODE":   approvalMode,
		"TEAMVA_WRITABLE_ROOTS":  string(writableJSON),
		"TEAMVA_PROTECTED_PATHS": string(protectedJSON),
	}
	if !disableTools {
		if strings.TrimSpace(request.MCPURL) != "" && strings.TrimSpace(request.MCPToken) != "" {
			extraEnv["TEAMVA_MCP_URL"] = request.MCPURL
			extraEnv["TEAMVA_MCP_TOKEN"] = request.MCPToken
		}
		if !readOnly && mcpConfigFile != "" {
			extraEnv["TEAMVA_MCP_CONFIG_FILE"] = mcpConfigFile
		}
		if strings.TrimSpace(request.ToolRequestDir) != "" {
			extraEnv["TEAMVA_TOOL_REQUEST_DIR"] = request.ToolRequestDir
		}
	}

	runState := &activeRunState{
		runID:        request.RunID,
		cwd:          cwd,
		approvalMode: approvalMode,
		readOnly:     readOnly,
		disableTools: disableTools,
		sink:         sink,
		cancelCtx:    ctx,
		agentEndCh:   make(chan struct{}),
		approvals:    make(map[string]chan adapter.ApprovalDecision),
	}

	proc, err := spawnRPCProcess(resolved, args, cwd, agentDir, extraEnv, runState)
	if err != nil {
		return adapter.NativeSession{}, err
	}
	runState.proc = proc

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		proc.close()
		return adapter.NativeSession{}, errors.New("pi client is closed")
	}
	c.activeRun = runState
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		if c.activeRun == runState {
			c.activeRun = nil
		}
		c.mu.Unlock()
		proc.close()
	}()

	var stateRes struct {
		SessionID string `json:"sessionId"`
		Model     struct {
			ContextWindow int `json:"contextWindow"`
		} `json:"model"`
	}
	if err := proc.call(ctx, "get_state", nil, &stateRes); err != nil {
		wrapped := fmt.Errorf("pi rpc handshake failed: %s", proc.decorateError(err))
		_ = runState.emit(context.Background(), "run.finished", map[string]any{"status": "failed", "reason": wrapped.Error()})
		return adapter.NativeSession{}, wrapped
	}

	runState.stateMu.Lock()
	runState.sessionID = stateRes.SessionID
	if stateRes.Model.ContextWindow > 0 {
		runState.contextWindow = stateRes.Model.ContextWindow
	}
	runState.stateMu.Unlock()

	promptCmd := map[string]any{
		"message": request.Prompt,
	}
	if images := buildPiImages(request.Attachments); len(images) > 0 {
		promptCmd["images"] = images
	}

	if err := proc.call(ctx, "prompt", promptCmd, nil); err != nil {
		native := adapter.NativeSession{ID: stateRes.SessionID, Provider: "pi"}
		if ctx.Err() != nil {
			_ = proc.sendCommandNoWait("abort", nil)
			_ = runState.emit(context.Background(), "run.finished", map[string]any{"status": "cancelled"})
			return native, ctx.Err()
		}
		_ = runState.emit(context.Background(), "run.finished", map[string]any{"status": "failed", "reason": err.Error()})
		return native, err
	}

	select {
	case <-runState.agentEndCh:
	case <-proc.done:
		if !runState.isAgentEnded() {
			native := adapter.NativeSession{ID: runState.getSessionID(), Provider: "pi"}
			if ctx.Err() != nil {
				_ = runState.emit(context.Background(), "run.finished", map[string]any{"status": "cancelled"})
				return native, ctx.Err()
			}
			exitErr := fmt.Errorf("pi rpc process exited before completing turn: %s", proc.stderrString())
			_ = runState.emit(context.Background(), "run.finished", map[string]any{"status": "failed", "reason": exitErr.Error()})
			return native, exitErr
		}
	case <-ctx.Done():
		_ = proc.sendCommandNoWait("abort", nil)
		select {
		case <-runState.agentEndCh:
		case <-time.After(1500 * time.Millisecond):
		}
		native := adapter.NativeSession{ID: runState.getSessionID(), Provider: "pi"}
		_ = runState.emit(context.Background(), "run.finished", map[string]any{"status": "cancelled"})
		return native, ctx.Err()
	}

	// Query final session ID in case Pi rotated or initialized it lazily.
	stateCtx, stateCancel := context.WithTimeout(context.Background(), 2*time.Second)
	var endState struct {
		SessionID string `json:"sessionId"`
	}
	if proc.call(stateCtx, "get_state", nil, &endState) == nil && endState.SessionID != "" {
		runState.stateMu.Lock()
		runState.sessionID = endState.SessionID
		runState.stateMu.Unlock()
	}
	stateCancel()

	runState.stateMu.Lock()
	sessionID := runState.sessionID
	lastErr := runState.lastError
	aborted := runState.aborted
	runState.stateMu.Unlock()

	native := adapter.NativeSession{ID: sessionID, Provider: "pi"}
	if aborted || ctx.Err() != nil {
		_ = runState.emit(context.Background(), "run.finished", map[string]any{"status": "cancelled"})
		if ctx.Err() != nil {
			return native, ctx.Err()
		}
		return native, nil
	}
	if lastErr != "" {
		_ = runState.emit(context.Background(), "run.finished", map[string]any{"status": "failed", "reason": lastErr})
		return native, errors.New(lastErr)
	}

	_ = runState.emit(ctx, "run.finished", map[string]any{"status": "succeeded"})
	return native, nil
}

func (c *Client) Steer(ctx context.Context, runID, prompt string, attachments []nodeprotocol.Attachment) error {
	runState, err := c.requireActiveRun(runID)
	if err != nil {
		return err
	}
	params := map[string]any{
		"message": prompt,
	}
	if images := buildPiImages(attachments); len(images) > 0 {
		params["images"] = images
	}
	return runState.proc.call(ctx, "steer", params, nil)
}

func (c *Client) Interrupt(ctx context.Context, runID string) error {
	runState, err := c.requireActiveRun(runID)
	if err != nil {
		return err
	}
	runState.stateMu.Lock()
	runState.aborted = true
	runState.stateMu.Unlock()
	return runState.proc.call(ctx, "abort", nil, nil)
}

func (c *Client) DecideApproval(_ context.Context, decision adapter.ApprovalDecision) error {
	runState, err := c.requireActiveRun(decision.RunID)
	if err != nil {
		return fmt.Errorf("pi approval %s is not pending (run %s)", decision.RequestID, decision.RunID)
	}
	runState.approvalsMu.Lock()
	ch, ok := runState.approvals[decision.RequestID]
	if ok {
		delete(runState.approvals, decision.RequestID)
	}
	runState.approvalsMu.Unlock()
	if !ok {
		return fmt.Errorf("pi approval %s is not pending (run %s)", decision.RequestID, decision.RunID)
	}
	select {
	case ch <- decision:
	default:
	}
	return nil
}

func (c *Client) VerifySession(_ context.Context, sessionID string) (bool, error) {
	trimmed := strings.TrimSpace(sessionID)
	if trimmed == "" {
		return false, nil
	}
	if c.sessionDir == "" {
		return true, nil
	}
	return findSessionFile(c.sessionDir, trimmed) != "", nil
}

func (c *Client) Close() error {
	c.mu.Lock()
	c.closed = true
	runState := c.activeRun
	c.activeRun = nil
	c.mu.Unlock()
	if runState != nil && runState.proc != nil {
		runState.proc.close()
	}
	return nil
}

type runNotActiveError struct {
	provider string
	runID    string
}

func (e *runNotActiveError) Error() string {
	return fmt.Sprintf("%s run %s is not active", e.provider, e.runID)
}

func (e *runNotActiveError) RunNotActive() bool { return true }

func (c *Client) requireActiveRun(runID string) (*activeRunState, error) {
	c.mu.Lock()
	runState := c.activeRun
	c.mu.Unlock()
	if runState == nil || (runID != "" && runState.runID != runID) {
		return nil, &runNotActiveError{provider: c.Name(), runID: runID}
	}
	return runState, nil
}

func spawnRPCProcess(
	executable string,
	args []string,
	cwd string,
	agentDir string,
	extraEnv map[string]string,
	runState *activeRunState,
) (*rpcProcess, error) {
	cmd := exec.Command(executable, args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	cmd.Env = buildPiEnv(os.Environ(), agentDir, extraEnv)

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

	proc := &rpcProcess{
		tree:    tree,
		stdin:   stdinWriter,
		pending: make(map[string]chan rpcResponse),
		done:    make(chan struct{}),
	}

	go func() {
		defer stderrReader.Close()
		buf := make([]byte, 4096)
		for {
			n, readErr := stderrReader.Read(buf)
			if n > 0 {
				proc.stderrMu.Lock()
				if proc.stderrBuf.Len() < 32*1024 {
					proc.stderrBuf.Write(buf[:n])
				}
				proc.stderrMu.Unlock()
			}
			if readErr != nil {
				return
			}
		}
	}()

	go proc.readLoop(stdoutReader, runState)
	return proc, nil
}

func (p *rpcProcess) close() {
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

func (p *rpcProcess) stderrString() string {
	p.stderrMu.Lock()
	defer p.stderrMu.Unlock()
	return strings.TrimSpace(p.stderrBuf.String())
}

func (p *rpcProcess) decorateError(err error) string {
	if err == nil {
		return ""
	}
	stderr := p.stderrString()
	if stderr == "" {
		return err.Error()
	}
	return err.Error() + " (" + firstLine(stderr) + ")"
}

func (p *rpcProcess) writeJSON(payload any) error {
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

func (p *rpcProcess) sendCommandNoWait(commandType string, fields map[string]any) error {
	payload := make(map[string]any, len(fields)+2)
	for k, v := range fields {
		payload[k] = v
	}
	payload["id"] = fmt.Sprintf("req-%d", p.nextID.Add(1))
	payload["type"] = commandType
	return p.writeJSON(payload)
}

func (p *rpcProcess) call(ctx context.Context, commandType string, fields map[string]any, out any) error {
	id := fmt.Sprintf("req-%d", p.nextID.Add(1))
	ch := make(chan rpcResponse, 1)
	p.pendingMu.Lock()
	p.pending[id] = ch
	p.pendingMu.Unlock()
	defer func() {
		p.pendingMu.Lock()
		delete(p.pending, id)
		p.pendingMu.Unlock()
	}()

	payload := make(map[string]any, len(fields)+2)
	for k, v := range fields {
		payload[k] = v
	}
	payload["id"] = id
	payload["type"] = commandType

	if err := p.writeJSON(payload); err != nil {
		return err
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return errors.New("pi rpc process exited")
		}
		if !resp.Success {
			msg := strings.TrimSpace(resp.Error)
			if msg == "" {
				msg = fmt.Sprintf("pi rpc command %s failed", commandType)
			}
			return errors.New(msg)
		}
		if out != nil && len(resp.Data) > 0 {
			return json.Unmarshal(resp.Data, out)
		}
		return nil
	case <-p.done:
		return errors.New("pi rpc process exited")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *rpcProcess) readLoop(reader io.ReadCloser, runState *activeRunState) {
	defer close(p.done)
	defer reader.Close()

	br := bufio.NewReaderSize(reader, 64<<10)
	for {
		line, err := readJSONLine(br, maxRPCLineBytes)
		if len(line) > 0 {
			p.dispatchLine(line, runState)
		}
		if err != nil {
			return
		}
	}
}

// readJSONLine splits strictly on '\n' as mandated by Pi's JSONL framing spec
// (avoiding Unicode line separators U+2028/U+2029 and supporting up to 16 MiB lines).
func readJSONLine(br *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := br.ReadSlice('\n')
		buf = append(buf, frag...)
		if len(buf) > maxBytes {
			return nil, errors.New("pi rpc jsonl line exceeded maximum size")
		}
		if err == nil {
			return bytes.TrimSpace(buf), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimSpace(buf), err
	}
}

func (p *rpcProcess) dispatchLine(line []byte, runState *activeRunState) {
	var head struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(line, &head); err != nil || head.Type == "" {
		return
	}
	if head.Type == "response" && head.ID != "" {
		var resp rpcResponse
		if err := json.Unmarshal(line, &resp); err == nil {
			p.pendingMu.Lock()
			ch, ok := p.pending[resp.ID]
			p.pendingMu.Unlock()
			if ok {
				select {
				case ch <- resp:
				default:
				}
			}
		}
		return
	}
	if runState == nil {
		return
	}
	if head.Type == "extension_ui_request" {
		go p.handleExtensionUIRequest(line, runState)
		return
	}
	runState.handleEvent(head.Type, line)
}

func (p *rpcProcess) handleExtensionUIRequest(raw []byte, r *activeRunState) {
	var req struct {
		ID      string `json:"id"`
		Method  string `json:"method"`
		Title   string `json:"title"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &req); err != nil || req.ID == "" {
		return
	}

	switch req.Method {
	case "notify", "setStatus", "setWidget", "setTitle", "set_editor_text":
		return
	case "confirm":
		// Interactive tool approval request from teamva-extension.ts.
	default:
		_ = p.writeJSON(map[string]any{
			"type":      "extension_ui_response",
			"id":        req.ID,
			"cancelled": true,
		})
		return
	}

	if r.disableTools {
		_ = p.writeJSON(map[string]any{
			"type":      "extension_ui_response",
			"id":        req.ID,
			"confirmed": false,
		})
		return
	}

	normalized := map[string]any{
		"kind":  "tool",
		"title": req.Title,
	}
	var parsedMsg map[string]any
	if err := json.Unmarshal([]byte(req.Message), &parsedMsg); err == nil && parsedMsg != nil {
		for k, v := range parsedMsg {
			normalized[k] = v
		}
	} else if strings.TrimSpace(req.Message) != "" {
		normalized["message"] = req.Message
	}

	actionKind := strings.TrimSpace(req.Title)
	if actionKind == "" {
		if tool, ok := normalized["tool"].(string); ok && tool != "" {
			actionKind = tool
		} else {
			actionKind = "tool"
		}
	}

	ch := make(chan adapter.ApprovalDecision, 1)
	r.approvalsMu.Lock()
	r.approvals[req.ID] = ch
	r.approvalsMu.Unlock()
	defer func() {
		r.approvalsMu.Lock()
		delete(r.approvals, req.ID)
		r.approvalsMu.Unlock()
	}()

	ctx := r.cancelCtx
	if ctx == nil {
		ctx = context.Background()
	}
	_ = r.emit(ctx, "approval.requested", map[string]any{
		"provider_id":       "pi",
		"request_id":        req.ID,
		"action_kind":       actionKind,
		"normalized_action": normalized,
		"risk":              "high",
	})

	select {
	case decision := <-ch:
		approved := decision.Decision == "approved" || decision.Decision == "allow"
		_ = p.writeJSON(map[string]any{
			"type":      "extension_ui_response",
			"id":        req.ID,
			"confirmed": approved,
		})
	case <-p.done:
		return
	case <-ctx.Done():
		_ = p.writeJSON(map[string]any{
			"type":      "extension_ui_response",
			"id":        req.ID,
			"cancelled": true,
		})
	}
}

func (r *activeRunState) handleEvent(eventType string, raw []byte) {
	ctx := r.cancelCtx
	if ctx == nil {
		ctx = context.Background()
	}

	switch eventType {
	case "message_start":
		var ev struct {
			Message struct {
				Role string `json:"role"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &ev) == nil && ev.Message.Role == "assistant" {
			r.stateMu.Lock()
			r.msgIndex++
			r.currentMsgID = fmt.Sprintf("pi-msg-%s-%d", r.runID, r.msgIndex)
			r.currentMsgBuf.Reset()
			r.reasonBuf.Reset()
			r.currentReason = ""
			r.stateMu.Unlock()
		}

	case "message_update":
		var ev struct {
			AssistantMessageEvent struct {
				Type    string `json:"type"`
				Delta   string `json:"delta"`
				Content string `json:"content"`
			} `json:"assistantMessageEvent"`
		}
		if json.Unmarshal(raw, &ev) != nil {
			return
		}
		switch ev.AssistantMessageEvent.Type {
		case "text_delta":
			if ev.AssistantMessageEvent.Delta == "" {
				return
			}
			r.stateMu.Lock()
			if r.currentMsgID == "" {
				r.msgIndex++
				r.currentMsgID = fmt.Sprintf("pi-msg-%s-%d", r.runID, r.msgIndex)
			}
			msgID := r.currentMsgID
			r.currentMsgBuf.WriteString(ev.AssistantMessageEvent.Delta)
			r.stateMu.Unlock()

			_ = r.emit(ctx, "output.delta", map[string]any{
				"provider_id": "pi",
				"message_id":  msgID,
				"text":        ev.AssistantMessageEvent.Delta,
			})

		case "thinking_start":
			r.stateMu.Lock()
			if r.currentReason == "" {
				r.reasonIndex++
				r.currentReason = fmt.Sprintf("pi-reason-%s-%d", r.runID, r.reasonIndex)
				r.reasonBuf.Reset()
			}
			r.stateMu.Unlock()

		case "thinking_delta":
			if ev.AssistantMessageEvent.Delta == "" {
				return
			}
			r.stateMu.Lock()
			if r.currentReason == "" {
				r.reasonIndex++
				r.currentReason = fmt.Sprintf("pi-reason-%s-%d", r.runID, r.reasonIndex)
			}
			reasonID := r.currentReason
			r.reasonBuf.WriteString(ev.AssistantMessageEvent.Delta)
			text := r.reasonBuf.String()
			r.stateMu.Unlock()

			_ = r.emit(ctx, "reasoning.snapshot", map[string]any{
				"provider_id": "pi",
				"id":          reasonID,
				"text":        text,
				"status":      "running",
			})

		case "thinking_end":
			r.stateMu.Lock()
			reasonID := r.currentReason
			text := r.reasonBuf.String()
			if text == "" && ev.AssistantMessageEvent.Content != "" {
				text = ev.AssistantMessageEvent.Content
			}
			r.currentReason = ""
			r.reasonBuf.Reset()
			r.stateMu.Unlock()

			if reasonID != "" && text != "" {
				_ = r.emit(ctx, "reasoning.snapshot", map[string]any{
					"provider_id": "pi",
					"id":          reasonID,
					"text":        text,
					"status":      "completed",
				})
			}
		}

	case "message_end":
		var ev struct {
			Message struct {
				Role         string `json:"role"`
				StopReason   string `json:"stopReason"`
				ErrorMessage string `json:"errorMessage"`
				Content      []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
				Usage struct {
					Input       int `json:"input"`
					Output      int `json:"output"`
					CacheRead   int `json:"cacheRead"`
					CacheWrite  int `json:"cacheWrite"`
					TotalTokens int `json:"totalTokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &ev) != nil || ev.Message.Role != "assistant" {
			return
		}

		r.stateMu.Lock()
		if r.currentMsgID == "" {
			r.msgIndex++
			r.currentMsgID = fmt.Sprintf("pi-msg-%s-%d", r.runID, r.msgIndex)
		}
		msgID := r.currentMsgID
		fullText := r.currentMsgBuf.String()
		if fullText == "" {
			var sb strings.Builder
			for _, block := range ev.Message.Content {
				if block.Type == "text" && block.Text != "" {
					sb.WriteString(block.Text)
				}
			}
			fullText = sb.String()
		}
		ctxWindow := r.contextWindow
		if ev.Message.StopReason == "aborted" {
			r.aborted = true
		} else if ev.Message.StopReason == "error" {
			errMsg := strings.TrimSpace(ev.Message.ErrorMessage)
			if errMsg == "" {
				errMsg = "Pi model request failed"
			}
			r.lastError = errMsg
		} else {
			r.lastError = ""
		}
		r.stateMu.Unlock()

		if fullText != "" {
			_ = r.emit(ctx, "output.snapshot", map[string]any{
				"provider_id": "pi",
				"id":          msgID,
				"text":        fullText,
				"final":       ev.Message.StopReason != "toolUse",
			})
		}

		u := ev.Message.Usage
		if ev.Message.StopReason != "aborted" && ev.Message.StopReason != "error" &&
			(u.Input+u.Output+u.CacheRead+u.CacheWrite+u.TotalTokens > 0) {
			usagePayload := map[string]any{
				"provider_id":        "pi",
				"accounting_mode":    "delta",
				"input_tokens":       u.Input,
				"output_tokens":      u.Output,
				"cache_read_tokens":  u.CacheRead,
				"cache_write_tokens": u.CacheWrite,
				"total_tokens":       u.TotalTokens,
			}
			if ctxWindow > 0 {
				usagePayload["context_window"] = ctxWindow
			}
			_ = r.emit(ctx, "usage.updated", usagePayload)
		}

	case "tool_execution_start":
		var ev struct {
			ToolCallID string `json:"toolCallId"`
			ToolName   string `json:"toolName"`
			Args       any    `json:"args"`
		}
		if json.Unmarshal(raw, &ev) != nil {
			return
		}
		_ = r.emit(ctx, "provider.tool", map[string]any{
			"provider_id": "pi",
			"id":          ev.ToolCallID,
			"tool":        ev.ToolName,
			"status":      "running",
			"input":       ev.Args,
		})

	case "tool_execution_update":
		var ev struct {
			ToolCallID    string `json:"toolCallId"`
			ToolName      string `json:"toolName"`
			Args          any    `json:"args"`
			PartialResult any    `json:"partialResult"`
		}
		if json.Unmarshal(raw, &ev) != nil {
			return
		}
		payload := map[string]any{
			"provider_id": "pi",
			"id":          ev.ToolCallID,
			"tool":        ev.ToolName,
			"status":      "running",
		}
		if ev.Args != nil {
			payload["input"] = ev.Args
		}
		if text := extractPiResultText(ev.PartialResult); text != "" {
			payload["output"] = text
		}
		_ = r.emit(ctx, "provider.tool", payload)

	case "tool_execution_end":
		var ev struct {
			ToolCallID string `json:"toolCallId"`
			ToolName   string `json:"toolName"`
			Result     any    `json:"result"`
			IsError    bool   `json:"isError"`
		}
		if json.Unmarshal(raw, &ev) != nil {
			return
		}
		status := "completed"
		if ev.IsError {
			status = "failed"
		}
		payload := map[string]any{
			"provider_id": "pi",
			"id":          ev.ToolCallID,
			"tool":        ev.ToolName,
			"status":      status,
		}
		if outText := extractPiResultText(ev.Result); outText != "" {
			if ev.IsError {
				payload["error"] = outText
			} else {
				payload["output"] = outText
			}
		}
		_ = r.emit(ctx, "provider.tool", payload)

		if !ev.IsError && (ev.ToolName == "edit" || ev.ToolName == "write") {
			_ = r.emit(ctx, "files.changed", map[string]any{
				"provider_id": "pi",
				"id":          ev.ToolCallID,
			})
		}

	case "compaction_start":
		r.stateMu.Lock()
		r.compactionSeq++
		compID := fmt.Sprintf("pi-compact-%s-%d", r.runID, r.compactionSeq)
		r.activeCompact = compID
		r.stateMu.Unlock()
		_ = r.emit(ctx, "context.compaction", map[string]any{
			"provider_id": "pi",
			"id":          compID,
			"status":      "running",
		})

	case "compaction_end":
		var ev struct {
			Aborted      bool   `json:"aborted"`
			ErrorMessage string `json:"errorMessage"`
		}
		_ = json.Unmarshal(raw, &ev)
		r.stateMu.Lock()
		compID := r.activeCompact
		if compID == "" {
			r.compactionSeq++
			compID = fmt.Sprintf("pi-compact-%s-%d", r.runID, r.compactionSeq)
		}
		r.activeCompact = ""
		r.stateMu.Unlock()
		status := "completed"
		if ev.Aborted || ev.ErrorMessage != "" {
			status = "failed"
		}
		_ = r.emit(ctx, "context.compaction", map[string]any{
			"provider_id": "pi",
			"id":          compID,
			"status":      status,
		})

	case "auto_retry_start":
		var ev struct {
			Attempt      int    `json:"attempt"`
			MaxAttempts  int    `json:"maxAttempts"`
			ErrorMessage string `json:"errorMessage"`
		}
		if json.Unmarshal(raw, &ev) == nil {
			_ = r.emit(ctx, "provider.event", map[string]any{
				"provider_id": "pi",
				"kind":        "error",
				"willRetry":   true,
				"attempt":     ev.Attempt,
				"maxAttempts": ev.MaxAttempts,
				"message":     ev.ErrorMessage,
			})
		}

	case "agent_end":
		r.stateMu.Lock()
		if !r.agentEnded {
			r.agentEnded = true
			close(r.agentEndCh)
		}
		r.stateMu.Unlock()
	}
}

func (r *activeRunState) isAgentEnded() bool {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	return r.agentEnded
}

func (r *activeRunState) getSessionID() string {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	return r.sessionID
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

func extractPiResultText(raw any) string {
	m, ok := raw.(map[string]any)
	if !ok {
		if s, isStr := raw.(string); isStr {
			return s
		}
		return ""
	}
	content, ok := m["content"].([]any)
	if !ok {
		return ""
	}
	var b strings.Builder
	for _, item := range content {
		block, ok := item.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := block["type"].(string)
		switch typ {
		case "text":
			if text, ok := block["text"].(string); ok {
				b.WriteString(text)
			}
		case "image":
			mimeType, _ := block["mimeType"].(string)
			data, _ := block["data"].(string)
			if mimeType != "" && data != "" {
				fmt.Fprintf(&b, "\n![image](data:%s;base64,%s)\n", mimeType, data)
			}
		}
	}
	return b.String()
}

func buildPiImages(attachments []nodeprotocol.Attachment) []map[string]any {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(attachments))
	for _, att := range attachments {
		mimeType, data := parseDataURL(att.DataURL, att.MimeType)
		if data == "" || mimeType == "" {
			continue
		}
		out = append(out, map[string]any{
			"type":     "image",
			"mimeType": mimeType,
			"data":     data,
		})
	}
	return out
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

func formatPiModelID(providerName, modelID string) string {
	p := strings.TrimSpace(providerName)
	id := strings.TrimSpace(modelID)
	if id == "" {
		return ""
	}
	if p == "" || strings.HasPrefix(id, p+"/") {
		return id
	}
	return p + "/" + id
}

func findSessionFile(sessionDir, sessionID string) string {
	if sessionDir == "" || strings.TrimSpace(sessionID) == "" {
		return ""
	}
	cleanID := strings.TrimSpace(sessionID)
	if strings.ContainsAny(cleanID, `/\`) {
		return ""
	}
	entries, err := os.ReadDir(sessionDir)
	if err != nil {
		return ""
	}
	suffix := "_" + cleanID + ".jsonl"
	exact := cleanID + ".jsonl"
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == exact || strings.HasSuffix(name, suffix) {
			return filepath.Join(sessionDir, name)
		}
	}
	return ""
}

func resolveExecutable(configured string) (string, error) {
	trimmed := strings.TrimSpace(configured)
	if trimmed == "" {
		trimmed = "pi"
	}
	if resolved, err := exec.LookPath(trimmed); err == nil {
		return resolved, nil
	}
	if trimmed != "pi" {
		return "", fmt.Errorf("executable %q not found", trimmed)
	}
	var candidates []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".local", "bin", "pi"),
			filepath.Join(home, ".npm-global", "bin", "pi"),
		)
	}
	candidates = append(candidates, "/opt/homebrew/bin/pi", "/usr/local/bin/pi")
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", errors.New("pi executable not found in PATH")
}

func buildPiEnv(base []string, agentDir string, extra map[string]string) []string {
	filtered := make([]string, 0, len(base)+len(extra)+4)
	for _, kv := range base {
		key, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(key, "TEAMVA_") ||
			key == "PI_CODING_AGENT_DIR" ||
			key == "PI_OFFLINE" ||
			key == "PI_TELEMETRY" {
			continue
		}
		filtered = append(filtered, kv)
	}
	if agentDir != "" {
		filtered = append(filtered, "PI_CODING_AGENT_DIR="+agentDir)
	}
	filtered = append(filtered, "PI_OFFLINE=1", "PI_TELEMETRY=0")
	for k, v := range extra {
		filtered = append(filtered, k+"="+v)
	}
	return filtered
}

func boolEnv(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

func firstLine(s string) string {
	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return strings.TrimSpace(s)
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
		"server":         "RPC runtime",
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
