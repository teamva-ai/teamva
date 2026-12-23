package store

import (
	"testing"
	"time"

	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
	"github.com/teamva-ai/teamva/server/internal/domain"
)

func TestAssistantReadToolScopeIsolationAndRunScope(t *testing.T) {
	workFix, workSession := assistantFixture(t, domain.AssistantWorkHistory)
	defer workFix.repository.Close()
	repo := workFix.repository
	ctx := t.Context()

	inspSession, err := repo.CreateAssistantSession(ctx, workFix.user.ID, "Inspire", domain.AssistantInspirations)
	if err != nil {
		t.Fatal(err)
	}
	note, err := repo.CreateInspiration(ctx, workFix.user.ID, "note-1", domain.Inspiration{
		Title: "Idea", Markdown: "Secret note body",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Inspirations session can read inspirations (including inspirations_list alias) but NOT work_records_query / work_history_read.
	if _, err := repo.ExecuteWorkReadTool(ctx, workFix.user.ID, "inspirations_list", map[string]any{}, inspSession.ID); err != nil {
		t.Fatalf("inspirations_list in inspirations scope failed: %v", err)
	}
	if _, err := repo.ExecuteWorkReadTool(ctx, workFix.user.ID, "inspiration_get", map[string]any{"id": note.ID}, inspSession.ID); err != nil {
		t.Fatalf("inspiration_get in inspirations scope failed: %v", err)
	}
	for _, forbidden := range []string{"work_records_query", "work_records_list", "work_record_get", "work_history_read"} {
		_, err := repo.ExecuteWorkReadTool(ctx, workFix.user.ID, forbidden, map[string]any{}, inspSession.ID)
		assertDomainCode(t, err, "assistant_scope_forbidden")
	}

	// Work history session can query work_records (including work_records_list alias) but NOT inspirations.
	if _, err := repo.ExecuteWorkReadTool(ctx, workFix.user.ID, "work_records_list", map[string]any{}, workSession.ID); err != nil {
		t.Fatalf("work_records_list in work_history scope failed: %v", err)
	}
	for _, forbidden := range []string{"inspiration_list", "inspirations_list", "inspiration_get"} {
		_, err := repo.ExecuteWorkReadTool(ctx, workFix.user.ID, forbidden, map[string]any{}, workSession.ID)
		assertDomainCode(t, err, "assistant_scope_forbidden")
	}

	// GetRunScope populates AssistantScope.
	run, err := repo.SendAssistantMessage(ctx, workFix.user.ID, inspSession.ID, "k1", domain.AssistantMessageRequest{Body: "list notes"})
	if err != nil {
		t.Fatal(err)
	}
	scope, err := repo.GetRunScope(ctx, run.ID)
	if err != nil || scope.AssistantScope != string(domain.AssistantInspirations) {
		t.Fatalf("expected AssistantScope=inspirations, got %+v err=%v", scope, err)
	}
}

func TestAtomicCommentPlanModeAndCorruptMetadataFailsClosed(t *testing.T) {
	f := newSQLiteExecutionFixture(t)
	defer f.repository.Close()
	ctx := t.Context()

	cmt, err := f.repository.CreateIssueComment(ctx, f.user.ID, domain.IssueComment{
		IssueID: f.issue.ID, AuthorKind: domain.IssueCommentAuthorUser,
		AuthorUserID: f.user.ID, Body: "@Agent plan this", PlanMode: true,
	}, []string{f.agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	enabled, err := f.repository.GetCommentPlanMode(ctx, cmt.ID)
	if err != nil || !enabled {
		t.Fatalf("expected atomic PlanMode=true on comment creation, got %v err=%v", enabled, err)
	}

	// Corrupting comment_plan_mode JSON type must fail closed instead of silently downgrading to writable!
	if _, err := f.repository.db.ExecContext(ctx, `UPDATE app_metadata SET value = '"not-a-boolean"' WHERE key = ?`, commentPlanModeKey(cmt.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repository.GetCommentPlanMode(ctx, cmt.ID); err == nil {
		t.Fatal("expected corrupt comment_plan_mode JSON to return error")
	}
	claim, ok, err := f.repository.ClaimNextIssueMention(ctx, time.Now().UTC().Add(time.Second), time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim failed: ok=%v err=%v", ok, err)
	}
	if _, err := f.repository.CreateRunForClaimedMention(ctx, claim, []domain.ContentBlock{{Type: "text", Text: "prompt"}}, "mention:"+claim.MentionID); err == nil {
		t.Fatal("expected CreateRunForClaimedMention to fail closed on corrupt plan_mode metadata")
	}
}

func TestWorkItemsWaitingResultBlocksDependentsRetiresPendingAndIdleZeroWrites(t *testing.T) {
	f := newSQLiteExecutionFixture(t)
	ctx := t.Context()

	comment := createWorkPlan(t, f, workPlanItem(f.agent.ID, "a"), workPlanItem(f.agent.ID, "b", "a"))
	runA := consumeWork(t, f)

	// While runA is still active (idle tick), AdvanceIssueWorkItems must NOT write to app_metadata!
	if _, err := f.repository.db.Exec(`CREATE TRIGGER forbid_idle_work_writes BEFORE UPDATE ON app_metadata BEGIN SELECT RAISE(ABORT,'unexpected idle write'); END`); err != nil {
		t.Fatal(err)
	}
	advanceWork(t, f, 0)
	if _, err := f.repository.db.Exec(`DROP TRIGGER forbid_idle_work_writes`); err != nil {
		t.Fatal(err)
	}

	// Finish runA as succeeded WITHOUT publishing a comment -> runA is waiting_result, downstream b must be blocked!
	finishWork(t, f, runA, "", "completed")
	view := workComment(t, f, comment.ID)
	if view.WorkItems[0].Status != "waiting_result" {
		t.Fatalf("expected item a status=waiting_result, got %+v", view.WorkItems[0])
	}
	if view.WorkItems[1].Status != "blocked" || view.WorkItems[1].StatusReason != "dependency_failed" {
		t.Fatalf("expected downstream item b status=blocked/dependency_failed, got %+v", view.WorkItems[1])
	}

	// Advancing must retire issue_work_pending:v1:* since all remaining unactivated items are permanently blocked!
	advanceWork(t, f, 0)
	var pendingCount int
	if err := f.repository.db.QueryRow(`SELECT count(*) FROM app_metadata WHERE key GLOB 'issue_work_pending:v1:*'`).Scan(&pendingCount); err != nil || pendingCount != 0 {
		t.Fatalf("expected pending index retired when all remaining items are blocked, got count=%d err=%v", pendingCount, err)
	}

	// Closing and reopening SQLite must pass checkSQLiteIssueWorkIndex!
	if err := f.repository.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSQLite(ctx, f.path)
	if err != nil {
		t.Fatalf("OpenSQLite failed after settling blocked work batch: %v", err)
	}
	defer reopened.Close()
}

func TestScheduledTaskResumePreservesMultiTimesRecomputesFromNowAndRejectsPastOnce(t *testing.T) {
	f := newSQLiteExecutionFixture(t)
	defer f.repository.Close()
	ctx := t.Context()

	// 1. Multi-time daily task paused while its stored NextRunAt falls in the past:
	// resuming must preserve all 3 times and recompute NextRunAt strictly after time.Now().
	pastDue := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Minute)
	daily, err := f.repository.CreateScheduledTask(ctx, f.user.ID, domain.ScheduledTask{
		ProjectID: f.project.ID, AgentID: f.agent.ID, Name: "Three times daily",
		ScheduleKind: "daily", Times: []string{"09:00", "14:00", "18:00"}, IssueMode: "new",
		Timezone: "UTC", Prompt: []domain.ContentBlock{{Type: "text", Text: "check status"}},
		ConcurrencyPolicy: "forbid", MisfirePolicy: "run_once", NextRunAt: &pastDue,
	})
	if err != nil {
		t.Fatal(err)
	}
	paused, err := f.repository.UpdateScheduledTask(ctx, f.user.ID, daily.ID, daily.Version, func(task *domain.ScheduledTask) {
		task.Enabled = false
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	resumed, err := f.repository.UpdateScheduledTask(ctx, f.user.ID, daily.ID, paused.Version, func(task *domain.ScheduledTask) {
		task.Enabled = true
	})
	if err != nil {
		t.Fatalf("resume daily multi-time failed: %v", err)
	}
	if len(resumed.Times) != 3 || resumed.Times[1] != "14:00" || resumed.Times[2] != "18:00" {
		t.Fatalf("multi-time config lost on resume: %+v", resumed.Times)
	}
	if resumed.NextRunAt == nil || !resumed.NextRunAt.After(now.Add(-time.Second)) {
		t.Fatalf("expected NextRunAt recomputed into the future on resume, got %v (now=%v)", resumed.NextRunAt, now)
	}

	// 2. "once" task whose OnceAt is in the past must reject resume with invalid_argument!
	pastOnceExpr := time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339)
	onceTask, err := f.repository.CreateScheduledTask(ctx, f.user.ID, domain.ScheduledTask{
		ProjectID: f.project.ID, AgentID: f.agent.ID, Name: "Past once",
		ScheduleKind: "once", ScheduleExpression: pastOnceExpr, IssueMode: "new",
		Timezone: "UTC", Prompt: []domain.ContentBlock{{Type: "text", Text: "once prompt"}},
		ConcurrencyPolicy: "forbid", MisfirePolicy: "skip", NextRunAt: &pastDue,
	})
	if err != nil {
		t.Fatal(err)
	}
	pausedOnce, err := f.repository.UpdateScheduledTask(ctx, f.user.ID, onceTask.ID, onceTask.Version, func(task *domain.ScheduledTask) {
		task.Enabled = false
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.repository.UpdateScheduledTask(ctx, f.user.ID, onceTask.ID, pausedOnce.Version, func(task *domain.ScheduledTask) {
		task.Enabled = true
	})
	assertDomainCode(t, err, "invalid_argument")
}

func TestDeleteIssueFencesActiveRunsAndStopRunStopsSoftDeletedParentActiveRun(t *testing.T) {
	f := newSQLiteExecutionFixture(t)
	defer f.repository.Close()
	ctx := t.Context()

	run, _, err := f.repository.CreateRun(ctx, f.user.ID, f.issue.ID, f.issue.Version, "active-del", domain.Run{
		IssueID: f.issue.ID, IssueAgentInstanceID: f.instance.ID, AgentID: f.agent.ID,
		Input: []domain.ContentBlock{{Type: "text", Text: "working"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	latest, err := f.repository.GetIssue(ctx, f.user.ID, f.issue.ID)
	if err != nil {
		t.Fatal(err)
	}
	// DeleteIssue must reject while active run exists!
	err = f.repository.DeleteIssue(ctx, f.user.ID, latest.ID, latest.Version)
	assertDomainCode(t, err, "issue_active")

	// Even if an issue was soft-deleted directly while a run is non-terminal, StopRun can still stop it!
	if _, err := f.repository.db.ExecContext(ctx, `UPDATE issues SET deleted_at = '2026-01-01T00:00:00Z' WHERE id = ?`, latest.ID); err != nil {
		t.Fatal(err)
	}
	stopped, err := f.repository.StopRun(ctx, f.user.ID, run.ID, "force")
	if err != nil || stopped.Status != domain.RunCancelling {
		t.Fatalf("expected StopRun to stop active run on soft-deleted issue, got %+v err=%v", stopped, err)
	}
}

func TestConversationGoalCancelResetsNodeStatusAndAdvanceContinuesPastFailure(t *testing.T) {
	f, firstGraph := createConversationFixture(t)
	defer f.repository.Close()
	ctx := t.Context()

	node1 := firstGraph.Nodes[0].ID
	g1, _, err := f.repository.CreateConversationGoal(ctx, f.user.ID, node1, "cg-1", "Goal 1", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Fail g1's run so node1 becomes 'failed' and g1 settles to 'blocked'.
	r1, err := f.repository.GetRun(ctx, f.user.ID, g1.CurrentRunID)
	if err != nil {
		t.Fatal(err)
	}
	applySQLiteGoalEvents(t, f.repository, r1, nodeprotocol.RunEvent{Type: "run.finished", Payload: map[string]any{"status": "failed"}})
	if _, err := f.repository.AdvanceConversationGoals(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	n1Before, err := f.repository.GetConversationNode(ctx, f.user.ID, node1)
	if err != nil || n1Before.Status != domain.ConversationNodeFailed {
		t.Fatalf("expected node1 status=failed before cancel, got %+v err=%v", n1Before, err)
	}
	g1Current, err := f.repository.GetCurrentConversationGoal(ctx, f.user.ID, node1)
	if err != nil || g1Current == nil || g1Current.Status != domain.GoalBlocked {
		t.Fatalf("expected blocked goal, got %+v err=%v", g1Current, err)
	}
	// Clear current_run_id to exercise the CurrentRunID == "" cancellation path as well.
	if _, err := f.repository.db.ExecContext(ctx, `UPDATE conversation_goals SET current_run_id = NULL WHERE id = ?`, g1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repository.ChangeConversationGoal(ctx, f.user.ID, node1, g1.ID, g1Current.Version, "cancel"); err != nil {
		t.Fatal(err)
	}
	n1After, err := f.repository.GetConversationNode(ctx, f.user.ID, node1)
	if err != nil || n1After.Status != domain.ConversationNodeIdle {
		t.Fatalf("expected node1 status reset to idle after cancelling blocked goal, got %+v err=%v", n1After, err)
	}

	// Now create two active goals; break the first goal's current_run_id reference via a temporary broken row check
	// (or corrupt inherited_messages JSON on node1 so advanceConversationGoal returns an unmarshal error)
	// and verify the second goal STILL advances!
	secondGraph, err := f.repository.CreateConversationGraph(ctx, f.user.ID,
		domain.ConversationGraph{ProjectID: f.project.ID, Title: "Second"},
		domain.ConversationNode{AgentID: f.agent.ID, Title: "Node 2", Width: 360, Height: 300},
	)
	if err != nil {
		t.Fatal(err)
	}
	node2 := secondGraph.Nodes[0].ID
	g1New, _, err := f.repository.CreateConversationGoal(ctx, f.user.ID, node1, "cg-1b", "Goal 1b", nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	g2, _, err := f.repository.CreateConversationGoal(ctx, f.user.ID, node2, "cg-2", "Goal 2", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt g1New's current_run_id input JSON array element type so scanSQLiteRun errors while passing json_valid/array CHECK!
	if _, err := f.repository.db.ExecContext(ctx, `UPDATE runs SET input = '[123]' WHERE id = ?`, g1New.CurrentRunID); err != nil {
		t.Fatal(err)
	}
	r2, err := f.repository.GetRun(ctx, f.user.ID, g2.CurrentRunID)
	if err != nil {
		t.Fatal(err)
	}
	applySQLiteGoalEvents(t, f.repository, r2, nodeprotocol.RunEvent{Type: "run.finished", Payload: map[string]any{"status": "failed"}})

	advanced, advErr := f.repository.AdvanceConversationGoals(ctx, time.Now().UTC())
	if advErr == nil || advanced != 1 {
		t.Fatalf("expected error from g1New AND 1 advancement on g2, got advanced=%d err=%v", advanced, advErr)
	}
	g2After, err := f.repository.GetCurrentConversationGoal(ctx, f.user.ID, node2)
	if err != nil || g2After.Status != domain.GoalBlocked {
		t.Fatalf("expected g2 to advance despite g1New error, got %+v err=%v", g2After, err)
	}
}

func TestDeleteProjectDisablesSchedulesAndDeleteAgentAndSubtreeCheckGoals(t *testing.T) {
	f := newSQLiteExecutionFixture(t)
	defer f.repository.Close()
	ctx := t.Context()

	// Create a secondary project + dedicated agent + enabled schedule.
	proj2, err := f.repository.CreateProject(ctx, f.user.ID, domain.Project{ComputerID: f.computer.ID, Name: "Deletable Project"})
	if err != nil {
		t.Fatal(err)
	}
	agent2, err := f.repository.CreateConfiguredAgent(ctx, f.user.ID, domain.Agent{
		ComputerID: f.computer.ID, AgentServiceID: f.service.ID, Name: "Schedule Agent", Status: domain.AgentActive,
	}, "work", nil)
	if err != nil {
		t.Fatal(err)
	}
	next := time.Now().UTC().Add(time.Hour)
	sched, err := f.repository.CreateScheduledTask(ctx, f.user.ID, domain.ScheduledTask{
		ProjectID: proj2.ID, AgentID: agent2.ID, Name: "Proj2 Schedule",
		ScheduleKind: "cron", ScheduleExpression: "0 * * * *", Timezone: "UTC",
		Prompt:            []domain.ContentBlock{{Type: "text", Text: "work"}},
		ConcurrencyPolicy: "forbid", MisfirePolicy: "skip", NextRunAt: &next,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Deleting proj2 must disable & soft-delete sched, so agent2 can then be deleted cleanly!
	if err := f.repository.DeleteProject(ctx, f.user.ID, proj2.ID, proj2.Version); err != nil {
		t.Fatal(err)
	}
	var enabled int
	var deletedAt *string
	if err := f.repository.db.QueryRowContext(ctx, `SELECT enabled, deleted_at FROM scheduled_tasks WHERE id = ?`, sched.ID).Scan(&enabled, &deletedAt); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 || deletedAt == nil {
		t.Fatalf("expected scheduled_task disabled & soft-deleted with project, got enabled=%d deleted_at=%v", enabled, deletedAt)
	}
	if err := f.repository.DeleteAgent(ctx, f.user.ID, agent2.ID, agent2.Version); err != nil {
		t.Fatalf("expected DeleteAgent to succeed after owning project was deleted: %v", err)
	}

	// DeleteAgent must reject when an active/paused ConversationGoal references the agent,
	// AND DeleteConversationNode on a non-root subtree must reject when a child node has a paused ConversationGoal!
	agent3, err := f.repository.CreateConfiguredAgent(ctx, f.user.ID, domain.Agent{
		ComputerID: f.computer.ID, AgentServiceID: f.service.ID, Name: "Goal Agent", Status: domain.AgentActive,
	}, "work", nil)
	if err != nil {
		t.Fatal(err)
	}
	graph, err := f.repository.CreateConversationGraph(ctx, f.user.ID,
		domain.ConversationGraph{ProjectID: f.project.ID, Title: "Subtree Goal Graph"},
		domain.ConversationNode{AgentID: agent3.ID, Title: "Root", Width: 360, Height: 300},
	)
	if err != nil {
		t.Fatal(err)
	}
	rootNode := graph.Nodes[0]
	msg, err := f.repository.CreateConversationMessage(ctx, f.user.ID, rootNode.ID, domain.ConversationMessage{
		AuthorKind: domain.ConversationAuthorAgent, Body: "Root reply", Status: domain.ConversationMessagePublished,
	})
	if err != nil {
		t.Fatal(err)
	}
	childNode, err := f.repository.ForkConversationNode(ctx, f.user.ID, rootNode.ID, msg.ID, domain.ConversationNode{
		AgentID: agent3.ID, Title: "Child",
	})
	if err != nil {
		t.Fatal(err)
	}
	cGoal, _, err := f.repository.CreateConversationGoal(ctx, f.user.ID, childNode.ID, "child-goal", "Keep working", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Finish cGoal's run as cancelled so no active Run exists, leaving cGoal in 'paused' state!
	cRun, err := f.repository.GetRun(ctx, f.user.ID, cGoal.CurrentRunID)
	if err != nil {
		t.Fatal(err)
	}
	applySQLiteGoalEvents(t, f.repository, cRun, nodeprotocol.RunEvent{Type: "run.finished", Payload: map[string]any{"status": "cancelled"}})
	if _, err := f.repository.AdvanceConversationGoals(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	// Zero active runs exist now, only a paused ConversationGoal on childNode:
	// 1) DeleteAgent(agent3) must reject with agent_in_use!
	assertDomainCode(t, f.repository.DeleteAgent(ctx, f.user.ID, agent3.ID, agent3.Version), "agent_in_use")
	// 2) DeleteConversationNode(childNode) must reject with goal_already_exists!
	childLatest, err := f.repository.GetConversationNode(ctx, f.user.ID, childNode.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertDomainCode(t, f.repository.DeleteConversationNode(ctx, f.user.ID, childLatest.ID, childLatest.Version), "goal_already_exists")
}

func TestWriteRunIssueCommentUpdatesRunIDOnSessionSummaryUpsert(t *testing.T) {
	f := newSQLiteExecutionFixture(t)
	defer f.repository.Close()
	ctx := t.Context()

	run1, _, err := f.repository.CreateRun(ctx, f.user.ID, f.issue.ID, f.issue.Version, "sum-r1", domain.Run{
		IssueID: f.issue.ID, IssueAgentInstanceID: f.instance.ID, AgentID: f.agent.ID,
		Input: []domain.ContentBlock{{Type: "text", Text: "turn 1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	res1, err := f.repository.WriteRunIssueComment(ctx, f.user.ID, f.computer.ID, run1.ID, RunIssueCommentWrite{
		Body: "Turn 1 summary", IdempotencyKey: "c1",
	})
	if err != nil {
		t.Fatal(err)
	}
	finishWork(t, f, run1, "", "completed")

	iss, err := f.repository.GetIssue(ctx, f.user.ID, f.issue.ID)
	if err != nil {
		t.Fatal(err)
	}
	run2, _, err := f.repository.CreateRun(ctx, f.user.ID, f.issue.ID, iss.Version, "sum-r2", domain.Run{
		IssueID: f.issue.ID, IssueAgentInstanceID: f.instance.ID, AgentID: f.agent.ID,
		Input: []domain.ContentBlock{{Type: "text", Text: "turn 2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	res2, err := f.repository.WriteRunIssueComment(ctx, f.user.ID, f.computer.ID, run2.ID, RunIssueCommentWrite{
		Body: "Turn 2 updated summary", IdempotencyKey: "c2",
	})
	if err != nil || res2.CommentID != res1.CommentID {
		t.Fatalf("expected reused summary comment %s, got %+v err=%v", res1.CommentID, res2, err)
	}
	updatedComment, err := f.repository.GetIssueComment(ctx, f.user.ID, res1.CommentID)
	if err != nil || updatedComment.RunID != run2.ID {
		t.Fatalf("expected updated summary comment run_id=%s, got %+v err=%v", run2.ID, updatedComment, err)
	}
}

func TestDeleteProjectWithUnsettledWorkItemsReopensCleanly(t *testing.T) {
	f := newSQLiteExecutionFixture(t)
	ctx := t.Context()

	createWorkPlan(t, f,
		workPlanItem(f.agent.ID, "step-a"),
		workPlanItem(f.agent.ID, "step-b", "step-a"),
	)
	project, err := f.repository.GetProject(ctx, f.user.ID, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repository.DeleteProject(ctx, f.user.ID, project.ID, project.Version); err != nil {
		t.Fatalf("DeleteProject failed: %v", err)
	}
	if err := f.repository.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSQLite(ctx, f.path)
	if err != nil {
		t.Fatalf("OpenSQLite failed after DeleteProject with unsettled work items: %v", err)
	}
	defer reopened.Close()
}

func TestApplyLocalEventsApprovalEmptyProjectAndUnknownRisk(t *testing.T) {
	ctx := t.Context()

	// Case 1: approval.requested on a global assistant run (empty project_id) must
	// not fail ApplyLocalEvents or wedge flushEvents.
	workFix, workSession := assistantFixture(t, domain.AssistantWorkHistory)
	defer workFix.repository.Close()
	assistantRun, err := workFix.repository.SendAssistantMessage(ctx, workFix.user.ID, workSession.ID, "apr-empty-proj", domain.AssistantMessageRequest{
		Body: "summarize work history",
	})
	if err != nil {
		t.Fatalf("SendAssistantMessage failed: %v", err)
	}
	cursors, err := workFix.repository.ApplyLocalEvents(ctx, []nodeprotocol.RunEvent{{
		ID:         "evt-assistant-apr-1",
		RunID:      assistantRun.ID,
		LeaseEpoch: assistantRun.LeaseEpoch,
		Sequence:   1,
		Type:       "approval.requested",
		Payload: map[string]any{
			"request_id":  "req-assistant-1",
			"action_kind": "shell.exec",
			"risk":        "high",
		},
		OccurredAt: time.Now().UTC(),
	}})
	if err != nil {
		t.Fatalf("ApplyLocalEvents on empty-project assistant run failed: %v", err)
	}
	if len(cursors) != 1 || cursors[0].Sequence != 1 {
		t.Fatalf("expected ack cursor seq=1, got %+v", cursors)
	}

	// Case 2: approval.requested with an unknown risk value must normalize to
	// "medium" instead of violating the SQLite CHECK constraint.
	f := newSQLiteExecutionFixture(t)
	defer f.repository.Close()
	run, _, err := f.repository.CreateRun(ctx, f.user.ID, f.issue.ID, f.issue.Version, "apr-unknown-risk", domain.Run{
		IssueID: f.issue.ID, IssueAgentInstanceID: f.instance.ID, AgentID: f.agent.ID,
		Input: []domain.ContentBlock{{Type: "text", Text: "run with unknown risk approval"}},
	})
	if err != nil {
		t.Fatalf("CreateRun failed: %v", err)
	}
	cursors, err = f.repository.ApplyLocalEvents(ctx, []nodeprotocol.RunEvent{{
		ID:         "evt-unknown-risk-1",
		RunID:      run.ID,
		LeaseEpoch: run.LeaseEpoch,
		Sequence:   1,
		Type:       "approval.requested",
		Payload: map[string]any{
			"request_id":  "req-unknown-risk-1",
			"action_kind": "shell.exec",
			"risk":        "extreme_unknown",
		},
		OccurredAt: time.Now().UTC(),
	}})
	if err != nil {
		t.Fatalf("ApplyLocalEvents with unknown risk failed: %v", err)
	}
	if len(cursors) != 1 || cursors[0].Sequence != 1 {
		t.Fatalf("expected ack cursor seq=1, got %+v", cursors)
	}
	approvals, err := f.repository.ListApprovals(ctx, f.user.ID, "pending")
	if err != nil {
		t.Fatalf("ListApprovals failed: %v", err)
	}
	if len(approvals) != 1 || approvals[0].Risk != "medium" {
		t.Fatalf("expected 1 pending approval with normalized risk=medium, got %+v", approvals)
	}
}
