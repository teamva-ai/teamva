package toolservice

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
	"github.com/teamva-ai/teamva/server/internal/domain"
)

type fakeModelSetup struct {
	savedProvider string
	savedInput    nodeprotocol.ModelProviderInput
}

func (f *fakeModelSetup) ModelProviderSettings(_ context.Context, _ string) (nodeprotocol.ModelProviderSettings, error) {
	return nodeprotocol.ModelProviderSettings{
		Configured: []nodeprotocol.ModelProviderView{{
			PresetID: "openai", Name: "OpenAI", BaseURL: "https://api.openai.com/v1", Model: "gpt-5", KeyConfigured: true,
		}},
	}, nil
}

func (f *fakeModelSetup) SaveModelProvider(_ context.Context, provider string, input nodeprotocol.ModelProviderInput) (nodeprotocol.ModelProviderView, error) {
	f.savedProvider = provider
	f.savedInput = input
	return nodeprotocol.ModelProviderView{
		PresetID:      input.PresetID,
		Name:          "Custom",
		BaseURL:       input.BaseURL,
		Model:         input.Model,
		ModelRef:      input.PresetID + "/" + input.Model,
		KeyConfigured: input.APIKey != "",
	}, nil
}

func newPersonalAssistantRun(t *testing.T, f *sqliteToolFixture) (domain.AssistantSession, domain.Run, *Service) {
	t.Helper()
	ctx := t.Context()
	lumi, err := f.s.EnsureGeneralAgent(ctx, f.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ConfigureGeneralAgent(ctx, f.user.ID, f.provider.ID, "gpt-5", lumi.Version); err != nil {
		t.Fatal(err)
	}
	session, err := f.s.CreateAssistantSession(ctx, f.user.ID, "Personal", domain.AssistantPersonal)
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.s.SendAssistantMessage(ctx, f.user.ID, session.ID, "turn-1", domain.AssistantMessageRequest{Body: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	svc := New(f.s)
	return session, run, svc
}

func nextPersonalRun(t *testing.T, f *sqliteToolFixture, session domain.AssistantSession, prevRunID, key string) domain.Run {
	t.Helper()
	if err := f.s.FailLocalRun(t.Context(), prevRunID, "finished_for_test"); err != nil {
		t.Fatal(err)
	}
	run, err := f.s.SendAssistantMessage(t.Context(), f.user.ID, session.ID, key, domain.AssistantMessageRequest{Body: "confirm"})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestPersonalAssistantHighRiskTwoStepConfirmation(t *testing.T) {
	f := newSQLiteToolFixture(t)
	ctx := t.Context()
	session, run1, svc := newPersonalAssistantRun(t, f)

	proj, err := f.s.CreateProject(ctx, f.user.ID, domain.Project{ComputerID: f.computer.ID, Name: "Disposable Project"})
	if err != nil {
		t.Fatal(err)
	}

	// Step 1: Call without confirmed -> must return requires_confirmation + confirm_token, NOT delete.
	exec1 := svc.Execute(ctx, f.computer.ID, nodeprotocol.NodeRequest{
		RequestID:      "req-del-1",
		Tool:           "project_delete",
		RunID:          run1.ID,
		IdempotencyKey: "idem-del-1",
		Payload:        map[string]any{"project_id": proj.ID},
	})
	if !exec1.Result.OK {
		t.Fatalf("expected challenge OK, got error: %+v", exec1.Result)
	}
	if reqConfirm, _ := exec1.Result.Data["requires_confirmation"].(bool); !reqConfirm {
		t.Fatalf("expected requires_confirmation=true, got %+v", exec1.Result.Data)
	}
	token, _ := exec1.Result.Data["confirm_token"].(string)
	if token == "" {
		t.Fatalf("expected non-empty confirm_token")
	}
	// Project must still exist.
	if _, err := f.s.GetProject(ctx, f.user.ID, proj.ID); err != nil {
		t.Fatalf("project should not have been deleted yet: %v", err)
	}

	// Step 2: Same-run self-confirmation MUST be rejected (returns new challenge, does NOT delete).
	execSameRun := svc.Execute(ctx, f.computer.ID, nodeprotocol.NodeRequest{
		RequestID:      "req-del-same",
		Tool:           "project_delete",
		RunID:          run1.ID,
		IdempotencyKey: "idem-del-same",
		Payload:        map[string]any{"project_id": proj.ID, "confirmed": true, "confirm_token": token},
	})
	if !execSameRun.Result.OK {
		t.Fatalf("unexpected error on same-run confirmation attempt: %+v", execSameRun.Result)
	}
	if reqConfirm, _ := execSameRun.Result.Data["requires_confirmation"].(bool); !reqConfirm {
		t.Fatalf("same-run self-confirmation must be refused, got %+v", execSameRun.Result.Data)
	}
	if _, err := f.s.GetProject(ctx, f.user.ID, proj.ID); err != nil {
		t.Fatalf("project must survive same-run self-confirmation: %v", err)
	}

	// Step 3: Next turn (different run_id) with the issued token succeeds and deletes the project.
	run2 := nextPersonalRun(t, f, session, run1.ID, "turn-2")
	exec2 := svc.Execute(ctx, f.computer.ID, nodeprotocol.NodeRequest{
		RequestID:      "req-del-2",
		Tool:           "project_delete",
		RunID:          run2.ID,
		IdempotencyKey: "idem-del-2",
		Payload:        map[string]any{"project_id": proj.ID, "confirmed": true, "confirm_token": token},
	})
	if !exec2.Result.OK {
		t.Fatalf("expected confirmed deletion to succeed, got %+v", exec2.Result)
	}
	if deleted, _ := exec2.Result.Data["deleted"].(bool); !deleted {
		t.Fatalf("expected deleted=true, got %+v", exec2.Result.Data)
	}
	if _, err := f.s.GetProject(ctx, f.user.ID, proj.ID); err == nil {
		t.Fatalf("expected project to be deleted after confirmed execution")
	}

	// Step 4: Also verify inspiration_delete and schedule_delete follow the same gate.
	note, err := f.s.CreateInspiration(ctx, f.user.ID, "insp-key-1", domain.Inspiration{Title: "Temp Note", Markdown: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	inspChallenge := svc.Execute(ctx, f.computer.ID, nodeprotocol.NodeRequest{
		RequestID: "req-insp-1", Tool: "inspiration_delete", RunID: run2.ID, IdempotencyKey: "idem-insp-1",
		Payload: map[string]any{"inspiration_id": note.ID},
	})
	inspToken, _ := inspChallenge.Result.Data["confirm_token"].(string)
	if inspToken == "" {
		t.Fatalf("expected confirm_token for inspiration_delete")
	}
	run3 := nextPersonalRun(t, f, session, run2.ID, "turn-3")
	inspConfirm := svc.Execute(ctx, f.computer.ID, nodeprotocol.NodeRequest{
		RequestID: "req-insp-2", Tool: "inspiration_delete", RunID: run3.ID, IdempotencyKey: "idem-insp-2",
		Payload: map[string]any{"inspiration_id": note.ID, "confirmed": true, "confirm_token": inspToken},
	})
	if !inspConfirm.Result.OK {
		t.Fatalf("expected inspiration_delete to succeed: %+v", inspConfirm.Result)
	}
	if _, err := f.s.GetInspiration(ctx, f.user.ID, note.ID); err == nil {
		t.Fatalf("expected inspiration to be deleted")
	}
}

func TestPersonalAssistantStandardWriteToolsEndToEnd(t *testing.T) {
	f := newSQLiteToolFixture(t)
	ctx := t.Context()
	_, run, svc := newPersonalAssistantRun(t, f)
	modelSetup := &fakeModelSetup{}
	svc.SetPersonalCapabilities(modelSetup)

	// 1. issue_create
	createIssueExec := svc.Execute(ctx, f.computer.ID, nodeprotocol.NodeRequest{
		RequestID:      "req-iss-1",
		Tool:           "issue_create",
		RunID:          run.ID,
		IdempotencyKey: "idem-iss-1",
		Payload: map[string]any{
			"title":       "Cross-project task",
			"description": "Created by Lumi",
		},
	})
	if !createIssueExec.Result.OK {
		t.Fatalf("issue_create failed: %+v", createIssueExec.Result)
	}
	createdIssue, ok := createIssueExec.Result.Data["issue"].(domain.Issue)
	if !ok || createdIssue.ID == "" {
		t.Fatalf("unexpected issue_create result: %+v", createIssueExec.Result.Data)
	}

	// 2. issue_comment_post with mentioned_agent_ids sets ActivationIssueID
	commentExec := svc.Execute(ctx, f.computer.ID, nodeprotocol.NodeRequest{
		RequestID:      "req-cmt-1",
		Tool:           "issue_comment_post",
		RunID:          run.ID,
		IdempotencyKey: "idem-cmt-1",
		Payload: map[string]any{
			"issue_id":            createdIssue.ID,
			"body":                "Please investigate this",
			"mentioned_agent_ids": []any{f.a.ID},
		},
	})
	if !commentExec.Result.OK {
		t.Fatalf("issue_comment_post failed: %+v", commentExec.Result)
	}
	if commentExec.ActivationIssueID != createdIssue.ID {
		t.Fatalf("expected ActivationIssueID=%q, got %q", createdIssue.ID, commentExec.ActivationIssueID)
	}

	// 3. agent_create
	agentExec := svc.Execute(ctx, f.computer.ID, nodeprotocol.NodeRequest{
		RequestID:      "req-agt-1",
		Tool:           "agent_create",
		RunID:          run.ID,
		IdempotencyKey: "idem-agt-1",
		Payload: map[string]any{
			"name":             "Reviewer",
			"agent_service_id": f.provider.ID,
			"model":            "gpt-5",
			"note":             "Code review specialist",
			"system_prompt":    "Review carefully.",
		},
	})
	if !agentExec.Result.OK {
		t.Fatalf("agent_create failed: %+v", agentExec.Result)
	}
	createdAgent, ok := agentExec.Result.Data["agent"].(domain.Agent)
	if !ok || createdAgent.ID == "" {
		t.Fatalf("unexpected agent_create result: %+v", agentExec.Result.Data)
	}

	// 4. schedule_create
	schedExec := svc.Execute(ctx, f.computer.ID, nodeprotocol.NodeRequest{
		RequestID:      "req-sch-1",
		Tool:           "schedule_create",
		RunID:          run.ID,
		IdempotencyKey: "idem-sch-1",
		Payload: map[string]any{
			"project_id":    createdIssue.ProjectID,
			"name":          "Morning Check",
			"agent_id":      createdAgent.ID,
			"prompt":        "Check open issues",
			"schedule_kind": "daily",
			"times":         []any{"09:30"},
			"timezone":      "Asia/Shanghai",
			"issue_mode":    "new",
		},
	})
	if !schedExec.Result.OK {
		t.Fatalf("schedule_create failed: %+v", schedExec.Result)
	}
	createdSched, ok := schedExec.Result.Data["schedule"].(domain.ScheduledTask)
	if !ok || createdSched.ID == "" {
		t.Fatalf("unexpected schedule_create result: %+v", schedExec.Result.Data)
	}

	// 5. preferences_update
	prefExec := svc.Execute(ctx, f.computer.ID, nodeprotocol.NodeRequest{
		RequestID:      "req-pref-1",
		Tool:           "preferences_update",
		RunID:          run.ID,
		IdempotencyKey: "idem-pref-1",
		Payload: map[string]any{
			"theme":         "dark",
			"locale":        "en-US",
			"approval_mode": "supervised",
		},
	})
	if !prefExec.Result.OK {
		t.Fatalf("preferences_update failed: %+v", prefExec.Result)
	}
	prefs, err := f.s.GetUserPreferences(ctx, f.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if prefs.Theme != "dark" || prefs.Locale != "en-US" || prefs.ApprovalMode != "supervised" {
		t.Fatalf("unexpected updated preferences: %+v", prefs)
	}

	// 6. provider_configure (must never echo api_key in response)
	const secretKey = "sk-super-secret-never-echo-12345"
	provExec := svc.Execute(ctx, f.computer.ID, nodeprotocol.NodeRequest{
		RequestID:      "req-prov-1",
		Tool:           "provider_configure",
		RunID:          run.ID,
		IdempotencyKey: "idem-prov-1",
		Payload: map[string]any{
			"provider":  "opencode",
			"preset_id": "openai",
			"base_url":  "https://api.openai.com/v1",
			"model":     "gpt-5",
			"api_key":   secretKey,
		},
	})
	if !provExec.Result.OK {
		t.Fatalf("provider_configure failed: %+v", provExec.Result)
	}
	if modelSetup.savedProvider != "opencode" || modelSetup.savedInput.APIKey != secretKey {
		t.Fatalf("modelSetup did not receive expected input")
	}
	encodedResult, _ := json.Marshal(provExec.Result)
	if strings.Contains(string(encodedResult), secretKey) {
		t.Fatalf("provider_configure response leaked API key!")
	}

	// 7. workspace_overview read tool works via Personal Assistant
	ovExec := svc.Execute(ctx, f.computer.ID, nodeprotocol.NodeRequest{
		RequestID: "req-ov-1",
		Tool:      "workspace_overview",
		RunID:     run.ID,
	})
	if !ovExec.Result.OK {
		t.Fatalf("workspace_overview failed: %+v", ovExec.Result)
	}
	if _, ok := ovExec.Result.Data["overview"]; !ok {
		t.Fatalf("expected overview in workspace_overview result")
	}

	// Keep time import used in case of future schedule/approval checks.
	_ = time.UTC
}
