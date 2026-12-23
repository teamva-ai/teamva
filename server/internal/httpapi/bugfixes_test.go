package httpapi

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
	"github.com/teamva-ai/teamva/server/internal/domain"
	"github.com/teamva-ai/teamva/server/internal/store"
)

func TestResourceFilesBlockGitAndSecretDotfilesAndSandboxXHTML(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := newTestRepository(t)
	router := newRouterWithOrigins(repo, nil, "res-files", true, []string{testBrowserOrigin})
	auth := testLoginHeaders(t, repo, router)
	userID := testLocalUserID(repo, t)
	compID := computerID(t, repo)

	project, err := repo.CreateProject(t.Context(), userID, domain.Project{
		ComputerID: compID, Name: "Resource Security Project",
	})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(".git/config", "[core]\nrepositoryformatversion = 0\n")
	mustWrite("sub/.git/HEAD", "ref: refs/heads/main\n")
	mustWrite(".env", "API_SECRET=never-expose\n")
	mustWrite(".env.local", "LOCAL_SECRET=never-expose\n")
	mustWrite("nested/.env.production", "PROD_SECRET=never-expose\n")
	mustWrite(".dev.vars", "CF_SECRET=never-expose\n")
	mustWrite(".env.example", "API_SECRET=placeholder\n")
	mustWrite(".env.sample", "SAMPLE=1\n")
	mustWrite(".env.template", "TEMPLATE=1\n")
	mustWrite("src/app.ts", "export const ok = true;\n")
	mustWrite("evil.xhtml", `<html xmlns="http://www.w3.org/1999/xhtml"><script>alert(1)</script></html>`)
	mustWrite("icon.svg", `<svg xmlns="http://www.w3.org/2000/svg"></svg>`)
	_ = os.Symlink(filepath.Join(root, ".env"), filepath.Join(root, "link-to-env.txt"))
	_ = os.Symlink(filepath.Join(root, ".git", "config"), filepath.Join(root, "link-to-git.txt"))

	res, err := repo.CreateResource(t.Context(), userID, domain.ProjectResource{
		ProjectID: project.ID, Name: "Workspace", Kind: "code_directory", Path: root, Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}

	contentBase := "/v1/projects/" + project.ID + "/resources/" + res.ID + "/files/content"
	treeBase := "/v1/projects/" + project.ID + "/resources/" + res.ID + "/files/tree"
	searchBase := "/v1/projects/" + project.ID + "/files/search"

	for _, blocked := range []string{
		".git/config", "sub/.git/HEAD", ".env", ".env.local", "nested/.env.production",
		".dev.vars", "link-to-env.txt", "link-to-git.txt",
	} {
		request(t, router, http.MethodGet, contentBase+"?path="+blocked, nil, auth, http.StatusForbidden)
	}
	for _, blockedDir := range []string{".git", "sub/.git"} {
		request(t, router, http.MethodGet, treeBase+"?path="+blockedDir, nil, auth, http.StatusForbidden)
	}

	// Allowed templates must remain readable.
	for _, allowed := range []string{".env.example", ".env.sample", ".env.template"} {
		req := httptest.NewRequest(http.MethodGet, contentBase+"?path="+allowed, nil)
		for k, v := range auth {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected %s to be readable, got %d: %s", allowed, rec.Code, rec.Body.String())
		}
	}

	// .xhtml must be served as text/plain; charset=utf-8 (never executable XHTML), and SVG must have CSP: sandbox.
	{
		req := httptest.NewRequest(http.MethodGet, contentBase+"?path=evil.xhtml", nil)
		for k, v := range auth {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
			t.Fatalf("evil.xhtml status=%d content-type=%q", rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	{
		req := httptest.NewRequest(http.MethodGet, contentBase+"?path=icon.svg", nil)
		for k, v := range auth {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Security-Policy") != "sandbox" {
			t.Fatalf("icon.svg status=%d csp=%q", rec.Code, rec.Header().Get("Content-Security-Policy"))
		}
	}

	// Tree listing must omit .git, .env, .env.local, .dev.vars, and symlinks to them.
	tree := decodeData[ResourceFileTree](t, request(t, router, http.MethodGet, treeBase, nil, auth, http.StatusOK))
	for _, entry := range tree.Entries {
		switch entry.Name {
		case ".git", ".env", ".env.local", ".dev.vars", "link-to-env.txt", "link-to-git.txt":
			t.Fatalf("tree leaked blocked entry %q", entry.Name)
		}
	}

	// searchProjectFiles: validate limit, omit directories by default, include with include_dirs=1, never leak secrets.
	for _, badLimit := range []string{"0", "-1", "abc"} {
		request(t, router, http.MethodGet, searchBase+"?limit="+badLimit, nil, auth, http.StatusBadRequest)
	}
	searchRes := decodeData[struct {
		Items []ProjectFileSearchHit `json:"items"`
	}](t, request(t, router, http.MethodGet, searchBase+"?limit=500", nil, auth, http.StatusOK))
	if len(searchRes.Items) == 0 {
		t.Fatal("expected search results")
	}
	for _, hit := range searchRes.Items {
		if hit.IsDir {
			t.Fatalf("searchProjectFiles included directory without include_dirs=1: %+v", hit)
		}
		if isBlockedResourceRelPath(hit.RelPath) || strings.HasPrefix(hit.RelPath, "link-to-") {
			t.Fatalf("searchProjectFiles leaked secret/git path: %+v", hit)
		}
	}
	withDirs := decodeData[struct {
		Items []ProjectFileSearchHit `json:"items"`
	}](t, request(t, router, http.MethodGet, searchBase+"?include_dirs=1", nil, auth, http.StatusOK))
	foundDir := false
	for _, hit := range withDirs.Items {
		if hit.IsDir && hit.RelPath == "src" {
			foundDir = true
		}
	}
	if !foundDir {
		t.Fatalf("expected include_dirs=1 to return src directory, got %+v", withDirs.Items)
	}
}

type stubGitOpsRuntime struct {
	rolledBack int
}

func (*stubGitOpsRuntime) NotifyIssueActivation(string) {}
func (*stubGitOpsRuntime) GetRunCheckpoint(context.Context, string) (*nodeprotocol.RunCheckpointRecord, error) {
	return &nodeprotocol.RunCheckpointRecord{}, nil
}
func (s *stubGitOpsRuntime) RollbackRunCheckpoint(context.Context, nodeprotocol.RollbackCheckpointRequest) (nodeprotocol.RollbackCheckpointResult, error) {
	s.rolledBack++
	return nodeprotocol.RollbackCheckpointResult{RolledBackAt: time.Now().UTC()}, nil
}
func (*stubGitOpsRuntime) GetGitWorktreeStatus(context.Context, nodeprotocol.GitWorktreeStatusRequest) (nodeprotocol.GitWorktreeStatusResult, error) {
	return nodeprotocol.GitWorktreeStatusResult{}, nil
}
func (*stubGitOpsRuntime) CommitGitChanges(context.Context, nodeprotocol.GitCommitRequest) (nodeprotocol.GitCommitResult, error) {
	return nodeprotocol.GitCommitResult{}, nil
}
func (*stubGitOpsRuntime) MergeIssueWorktree(context.Context, nodeprotocol.GitMergeWorktreeRequest) (nodeprotocol.GitMergeWorktreeResult, error) {
	return nodeprotocol.GitMergeWorktreeResult{}, nil
}
func (*stubGitOpsRuntime) CleanupIssueWorktrees(context.Context, string) error { return nil }
func (*stubGitOpsRuntime) CreateGitPullRequest(context.Context, nodeprotocol.GitCreatePRRequest) (nodeprotocol.GitCreatePRResult, error) {
	return nodeprotocol.GitCreatePRResult{}, nil
}

func TestIssueUpdateAndRollbackPaginatePast200Runs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := newTestRepository(t)
	rt := &stubGitOpsRuntime{}
	router := newRouterWithOrigins(repo, rt, "runs-200", true, []string{testBrowserOrigin})
	auth := testLoginHeaders(t, repo, router)
	userID := testLocalUserID(repo, t)
	compID := computerID(t, repo)

	svc, err := repo.UpsertAgentService(t.Context(), userID, domain.AgentService{
		ComputerID: compID, Provider: "codex", Status: "ready", LoginStatus: "authenticated",
		Capabilities: map[string]any{"read_only": true}, CapabilityVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	agentA, err := repo.CreateConfiguredAgent(t.Context(), userID, domain.Agent{
		ComputerID: compID, AgentServiceID: svc.ID, Name: "Agent A", Status: domain.AgentActive,
	}, "work", nil)
	if err != nil {
		t.Fatal(err)
	}
	agentB, err := repo.CreateConfiguredAgent(t.Context(), userID, domain.Agent{
		ComputerID: compID, AgentServiceID: svc.ID, Name: "Agent B", Status: domain.AgentActive,
	}, "work", nil)
	if err != nil {
		t.Fatal(err)
	}
	project, err := repo.CreateProject(t.Context(), userID, domain.Project{ComputerID: compID, Name: "Many Runs"})
	if err != nil {
		t.Fatal(err)
	}
	issue, err := repo.CreateIssue(t.Context(), userID, domain.Issue{ProjectID: project.ID, Title: "205 runs", WorktreeHint: false})
	if err != nil {
		t.Fatal(err)
	}

	// Insert 1 oldest writable run by Agent A, 1 slightly newer writable run by Agent B, and 202 newer read-only runs!
	// Because ListRunsByIssuePage orders newest-first (LIMIT 200), the oldest writable runs are on page 2!
	baseTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	insertRun := func(id, agentID string, readOnly int, status string, offset int) {
		t.Helper()
		ts := baseTime.Add(time.Duration(offset) * time.Second).Format("2006-01-02T15:04:05.000000000Z")
		_, execErr := repo.db.ExecContext(t.Context(), `
			INSERT INTO runs (id, issue_id, agent_id, project_id, computer_id, status, agent_service_id, provider,
			                  read_only, lease_epoch, input, idempotency_key, purpose, snapshot, version, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 'codex', ?, 1, '[]', ?, 'work', '{}', 1, ?, ?)
		`, id, issue.ID, agentID, project.ID, compID, status, svc.ID, readOnly, "idem_"+id, ts, ts)
		if execErr != nil {
			t.Fatal(execErr)
		}
	}
	insertRun("run_target_oldest", agentA.ID, 0, domain.RunSucceeded, 0)
	insertRun("run_other_agent", agentB.ID, 0, domain.RunSucceeded, 1)
	for i := 0; i < 205; i++ {
		insertRun(fmt.Sprintf("run_readonly_%03d", i), agentA.ID, 1, domain.RunSucceeded, 10+i)
	}

	// 1. Toggling worktree_hint must still see the writable run on page 2 and reject with worktree_mode_locked!
	res := request(t, router, http.MethodPatch, "/v1/issues/"+issue.ID, map[string]any{
		"worktree_hint":    true,
		"expected_version": issue.Version,
	}, auth, http.StatusConflict)
	if res.Error == nil || res.Error.Code != "worktree_mode_locked" {
		t.Fatalf("expected worktree_mode_locked across >200 runs, got %+v", res.Error)
	}

	// 2. Rollback of run_target_oldest without confirm_cross_agent must see run_other_agent on page 2!
	rb := request(t, router, http.MethodPost, "/v1/runs/run_target_oldest/checkpoint/rollback", map[string]any{}, auth, http.StatusConflict)
	if rb.Error == nil || rb.Error.Code != "cross_agent_rollback_confirm" {
		t.Fatalf("expected cross_agent_rollback_confirm across >200 runs, got %+v", rb.Error)
	}
}

func TestWorkRecordsActionVerbAndFailedInspirationsAssistantAttribution(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := newTestRepository(t)
	router := newRouterWithOrigins(repo, nil, "work-bug35", true, []string{testBrowserOrigin})
	auth := testLoginHeaders(t, repo, router)
	userID := testLocalUserID(repo, t)
	compID := computerID(t, repo)

	svc, err := repo.UpsertAgentService(t.Context(), userID, domain.AgentService{
		ComputerID: compID, Provider: "codex", Status: "ready", LoginStatus: "authenticated",
		Capabilities: map[string]any{"read_only": true}, CapabilityVersion: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := repo.CreateConfiguredAgent(t.Context(), userID, domain.Agent{
		ComputerID: compID, AgentServiceID: svc.ID, Name: "Graph Agent", Status: domain.AgentActive,
	}, "work", nil)
	if err != nil {
		t.Fatal(err)
	}
	project, err := repo.CreateProject(t.Context(), userID, domain.Project{ComputerID: compID, Name: "Work Action Project"})
	if err != nil {
		t.Fatal(err)
	}
	graph, err := repo.CreateConversationGraph(t.Context(), userID,
		domain.ConversationGraph{ProjectID: project.ID, Title: "G"},
		domain.ConversationNode{AgentID: agent.ID, Title: "N", Width: 400, Height: 320},
	)
	if err != nil {
		t.Fatal(err)
	}
	nodeID := graph.Nodes[0].ID
	goal, _, err := repo.CreateConversationGoal(t.Context(), userID, nodeID, "g1", "Finish goal", nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. POST /v1/conversation-nodes/:node_id/goals/:goal_id/pause must record goal.pause, NOT goal.create!
	request(t, router, http.MethodPost, "/v1/conversation-nodes/"+nodeID+"/goals/"+goal.ID+"/pause",
		map[string]any{"expected_version": goal.Version}, auth, http.StatusOK)

	// 2. Failed POST /v1/work-assistant/sessions/:session_id/messages on an inspirations session (runtime == nil -> 400)
	// must record action="assistant.message", object_type="assistant_message", object_id=session.ID, and link to /inspirations!
	inspSession, err := repo.CreateAssistantSession(t.Context(), userID, "Inspire Chat", domain.AssistantInspirations)
	if err != nil {
		t.Fatal(err)
	}
	request(t, router, http.MethodPost, "/v1/work-assistant/sessions/"+inspSession.ID+"/messages",
		map[string]any{"body": "help brainstorm"}, auth, http.StatusBadRequest)

	page, err := repo.QueryWorkRecords(t.Context(), userID, domain.WorkQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	foundGoalPause := false
	foundFailedAssistant := false
	for _, item := range page.Items {
		if item.ObjectID == goal.ID && item.Action == "goal.pause" {
			foundGoalPause = true
		}
		if item.Action == "assistant.message" && item.Outcome == "failed" &&
			item.ObjectType == "assistant_message" && item.ObjectID == inspSession.ID {
			foundFailedAssistant = true
			links, linkErr := repo.WorkRecordLinks(t.Context(), userID, item)
			if linkErr != nil {
				t.Fatal(linkErr)
			}
			hasInspURL := false
			for _, l := range links {
				if l.URL == "/inspirations?session="+inspSession.ID {
					hasInspURL = true
				}
			}
			if !hasInspURL {
				t.Fatalf("expected /inspirations?session=%s link, got %+v", inspSession.ID, links)
			}
		}
	}
	if !foundGoalPause {
		t.Fatalf("expected goal.pause work record, got %+v", page.Items)
	}
	if !foundFailedAssistant {
		t.Fatalf("expected failed assistant.message work record attributed to session %s, got %+v", inspSession.ID, page.Items)
	}
}

func TestMemoriesValidationAndPaginationCursorsRejectMalformed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := newTestRepository(t)
	router := newRouterWithOrigins(repo, nil, "mem-cursor", true, []string{testBrowserOrigin})
	auth := testLoginHeaders(t, repo, router)
	compID := computerID(t, repo)
	project := decodeData[domain.Project](t, request(t, router, http.MethodPost, "/v1/projects", map[string]any{
		"computer_id": compID, "name": "Validation Project",
	}, auth, http.StatusCreated))

	memBase := "/v1/projects/" + project.ID + "/memories"
	// Empty title + custom kind allowed!
	created := decodeData[domain.ProjectMemoryEntry](t, request(t, router, http.MethodPost, memBase, map[string]any{
		"key": "arch-note", "kind": "custom-kind", "title": "", "content": "Valid memory content",
	}, auth, http.StatusCreated))
	if created.Kind != "custom-kind" || created.Title == "" {
		t.Fatalf("unexpected memory: %+v", created)
	}

	// NUL bytes and whitespace-only content rejected!
	for _, badBody := range []map[string]any{
		{"key": "k2", "kind": "fact", "content": "   "},
		{"key": "k\x002", "kind": "fact", "content": "valid"},
		{"key": "k2", "kind": "fa\x00ct", "content": "valid"},
		{"key": "k2", "kind": "fact", "title": "ti\x00tle", "content": "valid"},
		{"key": "k2", "kind": "fact", "content": "con\x00tent"},
	} {
		request(t, router, http.MethodPost, memBase, badBody, auth, http.StatusBadRequest)
	}
	request(t, router, http.MethodPatch, memBase+"/"+created.ID, map[string]any{
		"content": "", "expected_version": created.Version,
	}, auth, http.StatusBadRequest)
	request(t, router, http.MethodPatch, memBase+"/"+created.ID, map[string]any{
		"content": "bad\x00byte", "expected_version": created.Version,
	}, auth, http.StatusBadRequest)

	// Malformed cursors on issues, audit-events, inspirations must return 400 invalid_argument!
	for _, path := range []string{
		"/v1/projects/" + project.ID + "/issues?cursor=malformed-cursor",
		"/v1/audit-events?cursor=malformed-cursor",
		"/v1/inspirations?cursor=malformed-cursor",
		"/v1/inspirations/groups?cursor=malformed-cursor",
	} {
		res := request(t, router, http.MethodGet, path, nil, auth, http.StatusBadRequest)
		if res.Error == nil || res.Error.Code != "invalid_argument" {
			t.Fatalf("%s expected invalid_argument, got %+v", path, res.Error)
		}
	}

	// Valid encoded offset cursor works cleanly on issues and inspirations.
	validOffsetCursor := base64.RawURLEncoding.EncodeToString([]byte(`{"offset":0}`))
	request(t, router, http.MethodGet, "/v1/projects/"+project.ID+"/issues?cursor="+validOffsetCursor, nil, auth, http.StatusOK)
	request(t, router, http.MethodGet, "/v1/inspirations?cursor="+validOffsetCursor, nil, auth, http.StatusOK)
}

func TestRunErrorClosesSSEImmediatelyAndIssueEventsHonorReconnectCursor(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo, user, issue, _, run := issueHistoryFixture(t)
	wake := make(chan struct{}, 2)
	api := &API{store: repo, runtime: &silentHistoryEvents{wake: wake}}
	router := gin.New()
	router.GET("/runs/:run_id/events/stream", func(c *gin.Context) {
		c.Set(userKey, user)
		api.streamRunEventsWithHeartbeat(c, 15*time.Second)
	})
	router.GET("/issues/:issue_id/events", func(c *gin.Context) {
		c.Set(userKey, user)
		api.streamIssueEvents(c)
	})
	srv := httptest.NewServer(router)
	defer srv.Close()

	// Append an output.delta (runtime seq 1 -> server seq 2) and a terminal run.error (willRetry != true, server seq 3).
	now := time.Now().UTC()
	if _, err := repo.ApplyLocalEvents(t.Context(), []nodeprotocol.RunEvent{
		{ID: "evt_delta_1", RunID: run.ID, LeaseEpoch: run.LeaseEpoch, Sequence: 1, Type: "output.delta", Payload: map[string]any{"text": "old-chunk"}, OccurredAt: now},
		{ID: "evt_err_2", RunID: run.ID, LeaseEpoch: run.LeaseEpoch, Sequence: 2, Type: "run.error", Payload: map[string]any{"message": "provider crashed"}, OccurredAt: now},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. streamRunEventsWithHeartbeat must close immediately (< 1s, not 15s stall) upon seeing terminal run.error!
	start := time.Now()
	resp, err := srv.Client().Get(srv.URL + "/runs/" + run.ID + "/events/stream")
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(resp.Body)
	sawRunError := false
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), "event:run.error") {
			sawRunError = true
		}
	}
	resp.Body.Close()
	if !sawRunError || time.Since(start) > 2*time.Second {
		t.Fatalf("run.error SSE did not close promptly: saw=%v elapsed=%s", sawRunError, time.Since(start))
	}

	// 2. streamIssueEvents with after=runID:3 must NOT replay old-chunk (seq 2), and invalid after must 400!
	badResp, err := srv.Client().Get(srv.URL + "/issues/" + issue.ID + "/events?after=bad:notanumber")
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed issue SSE after cursor, got %d", badResp.StatusCode)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/issues/"+issue.ID+"/events?after="+run.ID+":3", nil)
	issueResp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer issueResp.Body.Close()
	var lines []string
	issueScanner := bufio.NewScanner(issueResp.Body)
	for issueScanner.Scan() {
		lines = append(lines, issueScanner.Text())
	}
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "old-chunk") || strings.Contains(joined, "run.queued") {
		t.Fatalf("reconnect with after cursor replayed already-seen events:\n%s", joined)
	}
}

func TestEstimateJSONValueCountsAnonymousEmbeddedStructFields(t *testing.T) {
	largePage := store.IssuePage{
		Page: domain.Page[domain.Issue]{
			Items: []domain.Issue{{
				Versioned:   domain.Versioned{ID: "iss_1", Version: 1},
				Title:       "Embedded Issue",
				Description: strings.Repeat("A", 32<<10),
			}},
			NextCursor: "next_cursor_token",
		},
		Total: 1,
	}
	// Budget of 4 KiB must reject a 32 KiB embedded IssuePage before encoding!
	if _, err := encodeBoundedJSON(largePage, 4<<10); !errors.Is(err, errJSONResponseBudget) {
		t.Fatalf("expected errJSONResponseBudget for oversized embedded IssuePage, got %v", err)
	}
	// Adequate budget of 64 KiB must succeed and contain the embedded items.
	encoded, err := encodeBoundedJSON(largePage, 64<<10)
	if err != nil {
		t.Fatalf("unexpected error with adequate budget: %v", err)
	}
	var roundTrip map[string]any
	if err := json.Unmarshal(encoded, &roundTrip); err != nil || roundTrip["items"] == nil || roundTrip["total"] == nil {
		t.Fatalf("embedded fields missing in encoded JSON: %v", err)
	}
}
