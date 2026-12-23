package toolservice

import (
	"context"
	"testing"

	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
	"github.com/teamva-ai/teamva/server/internal/domain"
	"github.com/teamva-ai/teamva/server/internal/store"
)

type assistantScopeRepo struct {
	*fakeRepository
	calledTool string
}

func (a *assistantScopeRepo) ExecuteWorkReadTool(_ context.Context, _ string, tool string, _ map[string]any, sessionID ...string) (map[string]any, error) {
	a.calledTool = tool
	if len(sessionID) > 0 && a.scope.AssistantScope != "" {
		if err := store.ValidateAssistantToolScope(a.scope.AssistantScope, tool); err != nil {
			return nil, err
		}
	}
	return map[string]any{"ok": true}, nil
}

func TestToolServiceEnforcesAssistantSessionScopeIsolation(t *testing.T) {
	base := newToolRepository()
	base.scope.AssistantSessionID = "was_insp"
	base.scope.AssistantScope = string(domain.AssistantInspirations)
	base.runs = []domain.Run{{
		Versioned: domain.Versioned{ID: "run-assistant"},
		ReadOnly:  true,
		Purpose:   "work_assistant",
		Status:    domain.RunRunning,
	}}
	repo := &assistantScopeRepo{fakeRepository: base}
	svc := New(repo)

	allowed := svc.Execute(t.Context(), "computer-1", nodeprotocol.NodeRequest{
		RequestID: "req-1", RunID: "run-assistant", Tool: "inspiration_list", Payload: map[string]any{},
	})
	if !allowed.Result.OK || repo.calledTool != "inspiration_list" {
		t.Fatalf("expected inspiration_list allowed in inspirations scope, got %+v", allowed.Result)
	}

	denied := svc.Execute(t.Context(), "computer-1", nodeprotocol.NodeRequest{
		RequestID: "req-2", RunID: "run-assistant", Tool: "work_records_query", Payload: map[string]any{},
	})
	if denied.Result.OK || denied.Result.ErrorCode != "assistant_scope_forbidden" {
		t.Fatalf("expected work_records_query blocked in inspirations scope, got %+v", denied.Result)
	}
}

func TestIssueAgentsListPrefersActiveInstanceAndIssueCommentCreateValidatesArgs(t *testing.T) {
	repo := newToolRepository()
	repo.agents = []domain.Agent{
		{Versioned: domain.Versioned{ID: "agent-1"}, Name: "Agent A", Status: domain.AgentActive},
		{Versioned: domain.Versioned{ID: "agent-2"}, Name: "Agent B", Status: domain.AgentActive},
	}
	// Earlier running instance followed by newer idle instance for agent-2.
	repo.instances = []domain.IssueAgentInstance{
		{Versioned: domain.Versioned{ID: "inst-running"}, AgentID: "agent-2", Status: domain.AgentInstanceRunning, PendingMentionCount: 1},
		{Versioned: domain.Versioned{ID: "inst-idle"}, AgentID: "agent-2", Status: domain.AgentInstanceIdle, PendingMentionCount: 0},
	}
	svc := New(repo)

	listRes := svc.Execute(t.Context(), "computer-1", nodeprotocol.NodeRequest{
		RunID: "run-1", Tool: "issue_agents_list",
	}).Result
	if !listRes.OK {
		t.Fatalf("issue_agents_list failed: %+v", listRes)
	}
	agents := listRes.Data["agents"].([]map[string]any)
	if agents[1]["instance_id"] != "inst-running" || agents[1]["instance_status"] != domain.AgentInstanceRunning {
		t.Fatalf("newer idle instance overwrote active running instance: %+v", agents[1])
	}
	allInstances, ok := agents[1]["instances"].([]map[string]any)
	if !ok || len(allInstances) != 2 {
		t.Fatalf("expected 2 instances exposed on participating agent, got %+v", agents[1]["instances"])
	}

	// issue_comment_create: nil work_items and nil append_new must succeed as omitted!
	okExec := svc.Execute(t.Context(), "computer-1", nodeprotocol.NodeRequest{
		RequestID: "req-nil-args", RunID: "run-1", Tool: "issue_comment_create",
		Payload: map[string]any{
			"body":                "Summary with nil optional fields",
			"work_items":          nil,
			"append_new":          nil,
			"mentioned_agent_ids": nil,
		},
	})
	if !okExec.Result.OK {
		t.Fatalf("expected nil work_items and nil append_new to succeed, got %+v", okExec.Result)
	}

	// Non-slice or non-string mentioned_agent_ids must fail with invalid_argument!
	for _, badMentioned := range []any{"agent-2", 42, []any{"agent-2", 123}} {
		badExec := svc.Execute(t.Context(), "computer-1", nodeprotocol.NodeRequest{
			RequestID: "req-bad-mention", RunID: "run-1", Tool: "issue_comment_create",
			Payload: map[string]any{
				"body":                "Bad mention payload",
				"mentioned_agent_ids": badMentioned,
			},
		})
		if badExec.Result.OK || badExec.Result.ErrorCode != "invalid_argument" {
			t.Fatalf("expected invalid_argument for mentioned_agent_ids=%#v, got %+v", badMentioned, badExec.Result)
		}
	}
}
