package store

import (
	"path/filepath"
	"testing"

	"github.com/teamva-ai/teamva/server/internal/domain"
)

func TestIssueRollbackNoticeAndCommentPlanModePersistence(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "app.db")
	repo, err := OpenSQLite(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()

	// Rollback notice round-trip + reopen durability
	if got, err := repo.GetIssueRollbackNotice(ctx, "iss_test"); err != nil || got != "" {
		t.Fatalf("expected empty notice initially, got %q err=%v", got, err)
	}
	if err := repo.SetIssueRollbackNotice(ctx, "iss_test", "[Workspace Rolled Back] re-read files"); err != nil {
		t.Fatalf("SetIssueRollbackNotice failed: %v", err)
	}
	if got, err := repo.GetIssueRollbackNotice(ctx, "iss_test"); err != nil || got != "[Workspace Rolled Back] re-read files" {
		t.Fatalf("unexpected notice: %q err=%v", got, err)
	}

	// Comment plan mode round-trip
	if enabled, err := repo.GetCommentPlanMode(ctx, "cmt_plan"); err != nil || enabled {
		t.Fatalf("expected false initially, got %v err=%v", enabled, err)
	}
	if err := repo.SetCommentPlanMode(ctx, "cmt_plan", true); err != nil {
		t.Fatalf("SetCommentPlanMode(true) failed: %v", err)
	}
	if enabled, err := repo.GetCommentPlanMode(ctx, "cmt_plan"); err != nil || !enabled {
		t.Fatalf("expected true, got %v err=%v", enabled, err)
	}

	// Close and reopen SQLite to verify full durability across restarts
	_ = repo.Close()
	reopened, err := OpenSQLite(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got, err := reopened.GetIssueRollbackNotice(ctx, "iss_test"); err != nil || got != "[Workspace Rolled Back] re-read files" {
		t.Fatalf("expected notice to survive restart, got %q err=%v", got, err)
	}
	if enabled, err := reopened.GetCommentPlanMode(ctx, "cmt_plan"); err != nil || !enabled {
		t.Fatalf("expected comment plan mode to survive restart, got %v err=%v", enabled, err)
	}
}

func TestDeleteIssueAndCommentCleansUpAppMetadata(t *testing.T) {
	f := newSQLiteExecutionFixture(t)
	defer f.repository.Close()
	ctx := t.Context()

	cmt1, err := f.repository.CreateIssueComment(ctx, f.user.ID, domain.IssueComment{
		IssueID: f.issue.ID, AuthorKind: "user", AuthorUserID: f.user.ID, Body: "first plan",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cmt2, err := f.repository.CreateIssueComment(ctx, f.user.ID, domain.IssueComment{
		IssueID: f.issue.ID, AuthorKind: "user", AuthorUserID: f.user.ID, Body: "second plan",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repository.SetCommentPlanMode(ctx, cmt1.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := f.repository.SetCommentPlanMode(ctx, cmt2.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := f.repository.SetIssueRollbackNotice(ctx, f.issue.ID, "[Workspace Rolled Back]"); err != nil {
		t.Fatal(err)
	}

	if err := f.repository.DeleteIssueComment(ctx, f.user.ID, cmt1.ID, cmt1.Version); err != nil {
		t.Fatal(err)
	}
	if enabled, err := f.repository.GetCommentPlanMode(ctx, cmt1.ID); err != nil || enabled {
		t.Fatalf("expected deleted comment plan mode to be cleaned up, got %v err=%v", enabled, err)
	}
	if enabled, err := f.repository.GetCommentPlanMode(ctx, cmt2.ID); err != nil || !enabled {
		t.Fatalf("expected remaining comment plan mode intact, got %v err=%v", enabled, err)
	}

	latestIssue, err := f.repository.GetIssue(ctx, f.user.ID, f.issue.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repository.DeleteIssue(ctx, f.user.ID, latestIssue.ID, latestIssue.Version); err != nil {
		t.Fatal(err)
	}
	if notice, err := f.repository.GetIssueRollbackNotice(ctx, f.issue.ID); err != nil || notice != "" {
		t.Fatalf("expected rollback notice cleaned up on issue delete, got %q err=%v", notice, err)
	}
	if enabled, err := f.repository.GetCommentPlanMode(ctx, cmt2.ID); err != nil || enabled {
		t.Fatalf("expected issue comments plan mode cleaned up on issue delete, got %v err=%v", enabled, err)
	}
}
