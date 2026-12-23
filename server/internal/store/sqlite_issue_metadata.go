package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

func issueRollbackNoticeKey(issueID string) string {
	return "issue_rollback_notice:" + strings.TrimSpace(issueID)
}

func commentPlanModeKey(commentID string) string {
	return "comment_plan_mode:" + strings.TrimSpace(commentID)
}

// SetIssueRollbackNotice durably stores or clears an Issue-scoped rollback
// notice in app_metadata so subsequent Agent runs (including asynchronous
// mention-worker activations and restarts) re-read modified files from disk.
func (s *SQLite) SetIssueRollbackNotice(ctx context.Context, issueID, notice string) error {
	issueID = strings.TrimSpace(issueID)
	if issueID == "" {
		return nil
	}
	notice = strings.TrimSpace(notice)
	if notice == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM app_metadata WHERE key = ?`, issueRollbackNoticeKey(issueID))
		return err
	}
	encoded, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO app_metadata (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
	`, issueRollbackNoticeKey(issueID), string(encoded), sqliteTimeValue(time.Now()))
	return err
}

func (s *SQLite) GetIssueRollbackNotice(ctx context.Context, issueID string) (string, error) {
	issueID = strings.TrimSpace(issueID)
	if issueID == "" {
		return "", nil
	}
	var encoded string
	err := s.db.QueryRowContext(ctx, `
		SELECT value FROM app_metadata WHERE key = ?
	`, issueRollbackNoticeKey(issueID)).Scan(&encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var value string
	if err := json.Unmarshal([]byte(encoded), &value); err != nil {
		return "", nil
	}
	return strings.TrimSpace(value), nil
}

// SetCommentPlanMode marks a user Issue comment as requesting a read-only Plan
// Mode run when its structured @mention is consumed by the mention worker.
func (s *SQLite) SetCommentPlanMode(ctx context.Context, commentID string, planMode bool) error {
	return setSQLiteCommentPlanModeExec(ctx, s.db, commentID, planMode)
}

func setSQLiteCommentPlanModeExec(ctx context.Context, execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, commentID string, planMode bool) error {
	commentID = strings.TrimSpace(commentID)
	if commentID == "" {
		return nil
	}
	if !planMode {
		_, err := execer.ExecContext(ctx, `DELETE FROM app_metadata WHERE key = ?`, commentPlanModeKey(commentID))
		return err
	}
	encoded, err := json.Marshal(true)
	if err != nil {
		return err
	}
	_, err = execer.ExecContext(ctx, `
		INSERT INTO app_metadata (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
	`, commentPlanModeKey(commentID), string(encoded), sqliteTimeValue(time.Now()))
	return err
}

func (s *SQLite) GetCommentPlanMode(ctx context.Context, commentID string) (bool, error) {
	return getSQLiteCommentPlanMode(ctx, s.db, commentID)
}

func getSQLiteCommentPlanMode(ctx context.Context, queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, commentID string) (bool, error) {
	commentID = strings.TrimSpace(commentID)
	if commentID == "" {
		return false, nil
	}
	var encoded string
	err := queryer.QueryRowContext(ctx, `
		SELECT value FROM app_metadata WHERE key = ?
	`, commentPlanModeKey(commentID)).Scan(&encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var enabled bool
	if err := json.Unmarshal([]byte(encoded), &enabled); err != nil {
		return false, err
	}
	return enabled, nil
}
