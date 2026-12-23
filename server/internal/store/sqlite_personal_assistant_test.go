package store

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
	"github.com/teamva-ai/teamva/server/internal/domain"
)

func TestPersonalAssistantSessionIsolationWithoutSchemaChange(t *testing.T) {
	fixture := newSQLiteAgentTestFixture(t)
	t.Cleanup(func() { _ = fixture.repository.Close() })
	s := fixture.repository
	ctx := t.Context()
	userID := fixture.user.ID

	lumi, err := s.EnsureGeneralAgent(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConfigureGeneralAgent(ctx, userID, fixture.service.ID, "test-model", lumi.Version); err != nil {
		t.Fatal(err)
	}

	personalSession, err := s.CreateAssistantSession(ctx, userID, "", domain.AssistantPersonal)
	if err != nil {
		t.Fatal(err)
	}
	if personalSession.Scope != domain.AssistantPersonal {
		t.Fatalf("expected scope=personal, got %q", personalSession.Scope)
	}
	if personalSession.Title != "个人助理" {
		t.Fatalf("expected default title 个人助理, got %q", personalSession.Title)
	}

	workSession, err := s.CreateAssistantSession(ctx, userID, "work", domain.AssistantWorkHistory)
	if err != nil {
		t.Fatal(err)
	}
	inspSession, err := s.CreateAssistantSession(ctx, userID, "insp", domain.AssistantInspirations)
	if err != nil {
		t.Fatal(err)
	}

	personalList, err := s.ListAssistantSessions(ctx, userID, domain.AssistantPersonal)
	if err != nil {
		t.Fatal(err)
	}
	if len(personalList) != 1 || personalList[0].ID != personalSession.ID || personalList[0].Scope != domain.AssistantPersonal {
		t.Fatalf("unexpected personal sessions: %+v", personalList)
	}

	workList, err := s.ListAssistantSessions(ctx, userID, domain.AssistantWorkHistory)
	if err != nil {
		t.Fatal(err)
	}
	if len(workList) != 1 || workList[0].ID != workSession.ID || workList[0].Scope != domain.AssistantWorkHistory {
		t.Fatalf("unexpected work_history sessions: %+v", workList)
	}

	inspList, err := s.ListAssistantSessions(ctx, userID, domain.AssistantInspirations)
	if err != nil {
		t.Fatal(err)
	}
	if len(inspList) != 1 || inspList[0].ID != inspSession.ID || inspList[0].Scope != domain.AssistantInspirations {
		t.Fatalf("unexpected inspirations sessions: %+v", inspList)
	}

	run, err := s.SendAssistantMessage(ctx, userID, personalSession.ID, "personal-turn-1", domain.AssistantMessageRequest{
		Body: "帮我看看所有项目状态",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !run.ReadOnly || run.Purpose != "work_assistant" || run.AssistantSessionID != personalSession.ID {
		t.Fatalf("unexpected personal assistant run: %+v", run)
	}

	scope, err := s.GetRunScope(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if scope.AssistantScope != string(domain.AssistantPersonal) {
		t.Fatalf("expected GetRunScope AssistantScope=personal, got %q", scope.AssistantScope)
	}

	var payloadJSON string
	if err := s.db.QueryRowContext(ctx, `SELECT payload FROM command_outbox WHERE idempotency_key = ?`, "run.start:"+run.ID).Scan(&payloadJSON); err != nil {
		t.Fatal(err)
	}
	var start nodeprotocol.StartRunPayload
	if err := json.Unmarshal([]byte(payloadJSON), &start); err != nil {
		t.Fatal(err)
	}
	if start.AssistantScope != "personal" {
		t.Fatalf("expected StartRunPayload.AssistantScope=personal, got %q", start.AssistantScope)
	}
	if !strings.Contains(start.Prompt, `"projects_count"`) {
		t.Fatalf("expected lightweight summary in prompt, got: %s", start.Prompt)
	}
}

func TestPersonalWorkspaceOverviewAggregatesCrossProjectState(t *testing.T) {
	fixture := newSQLiteAgentTestFixture(t)
	t.Cleanup(func() { _ = fixture.repository.Close() })
	s := fixture.repository
	ctx := t.Context()
	userID := fixture.user.ID

	projA, err := s.CreateProject(ctx, userID, domain.Project{ComputerID: fixture.computer.ID, Name: "Project Alpha"})
	if err != nil {
		t.Fatal(err)
	}
	projB, err := s.CreateProject(ctx, userID, domain.Project{ComputerID: fixture.computer.ID, Name: "Project Beta"})
	if err != nil {
		t.Fatal(err)
	}

	issueA, err := s.CreateIssue(ctx, userID, domain.Issue{ProjectID: projA.ID, Title: "Alpha Open Issue"})
	if err != nil {
		t.Fatal(err)
	}
	issueB, err := s.CreateIssue(ctx, userID, domain.Issue{ProjectID: projB.ID, Title: "Beta Open Issue"})
	if err != nil {
		t.Fatal(err)
	}
	closedB, err := s.CreateIssue(ctx, userID, domain.Issue{ProjectID: projB.ID, Title: "Beta Closed Issue"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateIssue(ctx, userID, closedB.ID, closedB.Version, func(i *domain.Issue) {
		i.Status = domain.IssueClosed
	}); err != nil {
		t.Fatal(err)
	}

	agent, err := s.CreateConfiguredAgent(ctx, userID, domain.Agent{
		ComputerID:     fixture.computer.ID,
		AgentServiceID: fixture.service.ID,
		Model:          "gpt-5",
		Name:           "Coder",
		Status:         domain.AgentActive,
	}, "You code.", nil)
	if err != nil {
		t.Fatal(err)
	}

	runA, _, err := s.CreateRun(ctx, userID, issueA.ID, issueA.Version, "run-alpha-1", domain.Run{
		ProjectID: projA.ID,
		IssueID:   issueA.ID,
		AgentID:   agent.ID,
		Input:     []domain.ContentBlock{{Type: "text", Text: "work on alpha"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = s.CreateApproval(ctx, domain.Approval{
		ProjectID:        projA.ID,
		IssueID:          issueA.ID,
		RunID:            runA.ID,
		ActionKind:       "shell.exec",
		ActionDigest:     "sha256:abc",
		NormalizedAction: map[string]any{"tool": "bash", "summary": "run migration"},
		Risk:             "high",
		ExpiresAt:        time.Now().UTC().Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.CreateScheduledTask(ctx, userID, domain.ScheduledTask{
		ProjectID:         projB.ID,
		Name:              "Daily Digest",
		Enabled:           true,
		ScheduleKind:      "daily",
		Times:             []string{"09:00"},
		Timezone:          "UTC",
		IssueMode:         "new",
		AgentID:           agent.ID,
		Prompt:            []domain.ContentBlock{{Type: "text", Text: "summarize"}},
		ConcurrencyPolicy: "forbid",
		MisfirePolicy:     "skip",
	}); err != nil {
		t.Fatal(err)
	}

	overview, err := s.PersonalWorkspaceOverview(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}

	if len(overview.Projects) < 3 {
		t.Fatalf("expected at least 3 projects (default + Alpha + Beta), got %d", len(overview.Projects))
	}
	if len(overview.ActiveRuns) != 1 || overview.ActiveRuns[0].ID != runA.ID || overview.ActiveRuns[0].ProjectName != "Project Alpha" {
		t.Fatalf("unexpected active runs: %+v", overview.ActiveRuns)
	}
	if len(overview.PendingApprovals) != 1 || overview.PendingApprovals[0].ToolName != "bash" || overview.PendingApprovals[0].Summary != "run migration" {
		t.Fatalf("unexpected pending approvals: %+v", overview.PendingApprovals)
	}
	if len(overview.RecentOpenIssues) != 2 {
		t.Fatalf("expected 2 open issues, got %d: %+v", len(overview.RecentOpenIssues), overview.RecentOpenIssues)
	}
	foundA, foundB := false, false
	for _, iss := range overview.RecentOpenIssues {
		if iss.ID == issueA.ID {
			foundA = true
		}
		if iss.ID == issueB.ID {
			foundB = true
		}
	}
	if !foundA || !foundB {
		t.Fatalf("expected both open issues in overview: %+v", overview.RecentOpenIssues)
	}
	if overview.ConfiguredAgentsCount < 1 || overview.SchedulesCount != 1 || overview.EnabledSchedulesCount != 1 {
		t.Fatalf("unexpected agent/schedule counts: %+v", overview)
	}
}
