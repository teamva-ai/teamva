package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/teamva-ai/teamva/server/internal/domain"
)

// PersonalWorkspaceProjectSummary describes one project's live activity counts.
type PersonalWorkspaceProjectSummary struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	IsDefault      bool   `json:"is_default"`
	OpenIssueCount int    `json:"open_issue_count"`
	ActiveRunCount int    `json:"active_run_count"`
}

// PersonalWorkspaceRunSummary describes one run across projects.
type PersonalWorkspaceRunSummary struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id"`
	ProjectName string    `json:"project_name"`
	IssueID     string    `json:"issue_id,omitempty"`
	IssueTitle  string    `json:"issue_title,omitempty"`
	AgentID     string    `json:"agent_id,omitempty"`
	AgentName   string    `json:"agent_name,omitempty"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
}

// PersonalWorkspaceApprovalSummary describes one pending approval across projects.
type PersonalWorkspaceApprovalSummary struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"project_id"`
	RunID     string    `json:"run_id"`
	ToolName  string    `json:"tool_name"`
	Risk      string    `json:"risk"`
	Summary   string    `json:"summary"`
	CreatedAt time.Time `json:"created_at"`
}

// PersonalWorkspaceIssueSummary describes one issue across projects.
type PersonalWorkspaceIssueSummary struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id"`
	ProjectName string    `json:"project_name"`
	Title       string    `json:"title"`
	Status      string    `json:"status"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// PersonalWorkspaceOverview aggregates cross-project state for the Workbench
// Personal Assistant and GET /v1/workbench/overview.
type PersonalWorkspaceOverview struct {
	Projects              []PersonalWorkspaceProjectSummary  `json:"projects"`
	ActiveRuns            []PersonalWorkspaceRunSummary      `json:"active_runs"`
	PendingApprovals      []PersonalWorkspaceApprovalSummary `json:"pending_approvals"`
	RecentOpenIssues      []PersonalWorkspaceIssueSummary    `json:"recent_open_issues"`
	AgentsCount           int                                `json:"agents_count"`
	ConfiguredAgentsCount int                                `json:"configured_agents_count"`
	SchedulesCount        int                                `json:"schedules_count"`
	EnabledSchedulesCount int                                `json:"enabled_schedules_count"`
}

func personalAssistantPromptSummaryTx(ctx context.Context, tx *sql.Tx, userID string) (personalAssistantPromptSummary, error) {
	var summary personalAssistantPromptSummary
	if err := tx.QueryRowContext(ctx, `
		SELECT
			(SELECT count(*) FROM projects p
			 JOIN computers c ON c.id = p.computer_id
			 JOIN users u ON u.id = c.user_id
			 WHERE c.user_id = ? AND p.deleted_at IS NULL AND c.deleted_at IS NULL AND u.deleted_at IS NULL),
			(SELECT count(*) FROM issues i
			 JOIN projects p ON p.id = i.project_id
			 JOIN computers c ON c.id = p.computer_id
			 JOIN users u ON u.id = c.user_id
			 WHERE c.user_id = ? AND i.status = 'open' AND i.deleted_at IS NULL
			   AND p.deleted_at IS NULL AND c.deleted_at IS NULL AND u.deleted_at IS NULL),
			(SELECT count(*) FROM runs r
			 LEFT JOIN projects p ON p.id = r.project_id
			 JOIN computers c ON c.id = COALESCE(p.computer_id, r.computer_id)
			 JOIN users u ON u.id = c.user_id
			 WHERE c.user_id = ? AND r.deleted_at IS NULL
			   AND r.status IN ('queued','starting','running','waiting_approval','cancelling')
			   AND (p.id IS NULL OR p.deleted_at IS NULL)
			   AND c.deleted_at IS NULL AND u.deleted_at IS NULL),
			(SELECT count(*) FROM approvals a
			 JOIN runs r ON r.id = a.run_id
			 JOIN projects p ON p.id = r.project_id
			 JOIN computers c ON c.id = p.computer_id
			 JOIN users u ON u.id = c.user_id
			 WHERE c.user_id = ? AND a.status = 'pending' AND a.expires_at > ?
			   AND r.deleted_at IS NULL AND p.deleted_at IS NULL
			   AND c.deleted_at IS NULL AND u.deleted_at IS NULL)
	`, userID, userID, userID, userID, sqliteTimeValue(time.Now().UTC())).Scan(
		&summary.ProjectsCount,
		&summary.OpenIssuesCount,
		&summary.ActiveRunsCount,
		&summary.PendingApprovalsCount,
	); err != nil {
		return summary, err
	}
	return summary, nil
}

// PersonalWorkspaceOverview aggregates cross-project projects, active runs,
// pending approvals, recent open issues, and agent/schedule counts.
func (s *SQLite) PersonalWorkspaceOverview(ctx context.Context, userID string) (PersonalWorkspaceOverview, error) {
	if _, err := s.ExpireLocalApprovals(ctx, time.Now().UTC()); err != nil {
		return PersonalWorkspaceOverview{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return PersonalWorkspaceOverview{}, err
	}
	defer func() { _ = tx.Rollback() }()

	overview := PersonalWorkspaceOverview{
		Projects:         []PersonalWorkspaceProjectSummary{},
		ActiveRuns:       []PersonalWorkspaceRunSummary{},
		PendingApprovals: []PersonalWorkspaceApprovalSummary{},
		RecentOpenIssues: []PersonalWorkspaceIssueSummary{},
	}

	// 1. Projects with open issue count and active run count.
	projRows, err := tx.QueryContext(ctx, `
		SELECT p.id, p.computer_id, p.name,
		       (SELECT count(*) FROM issues i
		        WHERE i.project_id = p.id AND i.status = 'open' AND i.deleted_at IS NULL),
		       (SELECT count(*) FROM runs r
		        WHERE r.project_id = p.id AND r.deleted_at IS NULL
		          AND r.status IN ('queued','starting','running','waiting_approval','cancelling'))
		FROM projects p
		JOIN computers c ON c.id = p.computer_id
		JOIN users u ON u.id = c.user_id
		WHERE c.user_id = ? AND p.deleted_at IS NULL AND c.deleted_at IS NULL AND u.deleted_at IS NULL
		ORDER BY CASE WHEN p.id = 'proj_default_' || p.computer_id THEN 0 ELSE 1 END, p.created_at, p.id
	`, userID)
	if err != nil {
		return overview, err
	}
	for projRows.Next() {
		var item PersonalWorkspaceProjectSummary
		var computerID string
		if err := projRows.Scan(&item.ID, &computerID, &item.Name, &item.OpenIssueCount, &item.ActiveRunCount); err != nil {
			_ = projRows.Close()
			return overview, err
		}
		item.IsDefault = item.ID == domain.DefaultProjectID(computerID)
		overview.Projects = append(overview.Projects, item)
	}
	if err := projRows.Err(); err != nil {
		_ = projRows.Close()
		return overview, err
	}
	_ = projRows.Close()

	// 2. Active runs across all projects.
	runRows, err := tx.QueryContext(ctx, `
		SELECT r.id, COALESCE(r.project_id, ''), COALESCE(p.name, ''),
		       COALESCE(r.issue_id, ''), COALESCE(i.title, ''),
		       COALESCE(r.agent_id, ''), COALESCE(a.name, ''),
		       r.status, r.created_at
		FROM runs r
		LEFT JOIN projects p ON p.id = r.project_id
		LEFT JOIN issues i ON i.id = r.issue_id AND i.deleted_at IS NULL
		LEFT JOIN agents a ON a.id = r.agent_id AND a.deleted_at IS NULL
		JOIN computers c ON c.id = COALESCE(p.computer_id, r.computer_id)
		JOIN users u ON u.id = c.user_id
		WHERE c.user_id = ? AND r.deleted_at IS NULL
		  AND r.status IN ('queued','starting','running','waiting_approval','cancelling')
		  AND (p.id IS NULL OR p.deleted_at IS NULL)
		  AND c.deleted_at IS NULL AND u.deleted_at IS NULL
		ORDER BY r.created_at DESC, r.id DESC
		LIMIT 50
	`, userID)
	if err != nil {
		return overview, err
	}
	for runRows.Next() {
		var item PersonalWorkspaceRunSummary
		var created string
		if err := runRows.Scan(&item.ID, &item.ProjectID, &item.ProjectName, &item.IssueID, &item.IssueTitle,
			&item.AgentID, &item.AgentName, &item.Status, &created); err != nil {
			_ = runRows.Close()
			return overview, err
		}
		item.CreatedAt, err = sqliteParseTime(created)
		if err != nil {
			_ = runRows.Close()
			return overview, err
		}
		overview.ActiveRuns = append(overview.ActiveRuns, item)
	}
	if err := runRows.Err(); err != nil {
		_ = runRows.Close()
		return overview, err
	}
	_ = runRows.Close()

	// 3. Pending approvals across all projects.
	aprRows, err := tx.QueryContext(ctx, `
		SELECT a.id, a.project_id, a.run_id, a.action_kind, a.normalized_action, a.risk, a.created_at
		FROM approvals a
		JOIN runs r ON r.id = a.run_id
		JOIN projects p ON p.id = r.project_id
		JOIN computers c ON c.id = p.computer_id
		JOIN users u ON u.id = c.user_id
		WHERE c.user_id = ? AND a.status = 'pending'
		  AND r.deleted_at IS NULL AND p.deleted_at IS NULL
		  AND c.deleted_at IS NULL AND u.deleted_at IS NULL
		ORDER BY a.created_at DESC, a.id DESC
		LIMIT 50
	`, userID)
	if err != nil {
		return overview, err
	}
	for aprRows.Next() {
		var item PersonalWorkspaceApprovalSummary
		var actionKind, actionJSON, created string
		if err := aprRows.Scan(&item.ID, &item.ProjectID, &item.RunID, &actionKind, &actionJSON, &item.Risk, &created); err != nil {
			_ = aprRows.Close()
			return overview, err
		}
		item.CreatedAt, err = sqliteParseTime(created)
		if err != nil {
			_ = aprRows.Close()
			return overview, err
		}
		item.ToolName, item.Summary = summarizeApprovalAction(actionKind, actionJSON)
		overview.PendingApprovals = append(overview.PendingApprovals, item)
	}
	if err := aprRows.Err(); err != nil {
		_ = aprRows.Close()
		return overview, err
	}
	_ = aprRows.Close()

	// 4. Up to 15 most recently updated open issues across all projects.
	issueRows, err := tx.QueryContext(ctx, `
		SELECT i.id, i.project_id, p.name, i.title, i.status, i.updated_at
		FROM issues i
		JOIN projects p ON p.id = i.project_id
		JOIN computers c ON c.id = p.computer_id
		JOIN users u ON u.id = c.user_id
		WHERE c.user_id = ? AND i.status = 'open' AND i.deleted_at IS NULL
		  AND p.deleted_at IS NULL AND c.deleted_at IS NULL AND u.deleted_at IS NULL
		ORDER BY i.updated_at DESC, i.id DESC
		LIMIT 15
	`, userID)
	if err != nil {
		return overview, err
	}
	for issueRows.Next() {
		var item PersonalWorkspaceIssueSummary
		var updated string
		if err := issueRows.Scan(&item.ID, &item.ProjectID, &item.ProjectName, &item.Title, &item.Status, &updated); err != nil {
			_ = issueRows.Close()
			return overview, err
		}
		item.UpdatedAt, err = sqliteParseTime(updated)
		if err != nil {
			_ = issueRows.Close()
			return overview, err
		}
		overview.RecentOpenIssues = append(overview.RecentOpenIssues, item)
	}
	if err := issueRows.Err(); err != nil {
		_ = issueRows.Close()
		return overview, err
	}
	_ = issueRows.Close()

	// 5. Agent and schedule counts.
	if err := tx.QueryRowContext(ctx, `
		SELECT
			count(*),
			COALESCE(sum(CASE WHEN a.agent_service_id IS NOT NULL AND a.current_revision_id IS NOT NULL THEN 1 ELSE 0 END), 0)
		FROM agents a
		JOIN computers c ON c.id = a.computer_id
		JOIN users u ON u.id = c.user_id
		WHERE c.user_id = ? AND a.deleted_at IS NULL AND c.deleted_at IS NULL AND u.deleted_at IS NULL
	`, userID).Scan(&overview.AgentsCount, &overview.ConfiguredAgentsCount); err != nil {
		return overview, err
	}
	if err := tx.QueryRowContext(ctx, `
		SELECT
			count(*),
			COALESCE(sum(CASE WHEN t.enabled = 1 THEN 1 ELSE 0 END), 0)
		FROM scheduled_tasks t
		JOIN projects p ON p.id = t.project_id
		JOIN computers c ON c.id = p.computer_id
		JOIN users u ON u.id = c.user_id
		WHERE c.user_id = ? AND t.deleted_at IS NULL AND p.deleted_at IS NULL
		  AND c.deleted_at IS NULL AND u.deleted_at IS NULL
	`, userID).Scan(&overview.SchedulesCount, &overview.EnabledSchedulesCount); err != nil {
		return overview, err
	}

	return overview, nil
}

func summarizeApprovalAction(actionKind, actionJSON string) (string, string) {
	toolName := actionKind
	summary := actionKind
	var normalized map[string]any
	if err := json.Unmarshal([]byte(actionJSON), &normalized); err != nil || normalized == nil {
		return toolName, summary
	}
	for _, key := range []string{"tool", "tool_name", "name"} {
		if value, ok := normalized[key].(string); ok && strings.TrimSpace(value) != "" {
			toolName = strings.TrimSpace(value)
			break
		}
	}
	for _, key := range []string{"summary", "command", "title", "description", "path"} {
		if value, ok := normalized[key].(string); ok && strings.TrimSpace(value) != "" {
			summary = strings.TrimSpace(value)
			break
		}
	}
	return toolName, summary
}

// ListPersonalIssues lists issues across all projects or filtered by project_id,
// status, and keyword search.
func (s *SQLite) ListPersonalIssues(ctx context.Context, userID, projectID, status, search string, limit int) ([]PersonalWorkspaceIssueSummary, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	projectID = strings.TrimSpace(projectID)
	status = strings.TrimSpace(status)
	search = strings.TrimSpace(search)
	likePattern := ""
	if search != "" {
		likePattern = "%" + strings.ToLower(search) + "%"
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT i.id, i.project_id, p.name, i.title, i.status, i.updated_at
		FROM issues i
		JOIN projects p ON p.id = i.project_id
		JOIN computers c ON c.id = p.computer_id
		JOIN users u ON u.id = c.user_id
		WHERE c.user_id = ? AND i.deleted_at IS NULL
		  AND p.deleted_at IS NULL AND c.deleted_at IS NULL AND u.deleted_at IS NULL
		  AND (? = '' OR i.project_id = ?)
		  AND (? = '' OR i.status = ?)
		  AND (? = '' OR lower(i.title) LIKE ? OR lower(i.description) LIKE ? OR i.id = ?)
		ORDER BY i.updated_at DESC, i.id DESC
		LIMIT ?
	`, userID, projectID, projectID, status, status, likePattern, likePattern, likePattern, search, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []PersonalWorkspaceIssueSummary{}
	for rows.Next() {
		var item PersonalWorkspaceIssueSummary
		var updated string
		if err := rows.Scan(&item.ID, &item.ProjectID, &item.ProjectName, &item.Title, &item.Status, &updated); err != nil {
			return nil, err
		}
		item.UpdatedAt, err = sqliteParseTime(updated)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// ListPersonalRuns lists runs across all projects or filtered by project_id,
// issue_id, and status.
func (s *SQLite) ListPersonalRuns(ctx context.Context, userID, projectID, issueID, status string, limit int) ([]PersonalWorkspaceRunSummary, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	projectID = strings.TrimSpace(projectID)
	issueID = strings.TrimSpace(issueID)
	status = strings.TrimSpace(status)
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, COALESCE(r.project_id, ''), COALESCE(p.name, ''),
		       COALESCE(r.issue_id, ''), COALESCE(i.title, ''),
		       COALESCE(r.agent_id, ''), COALESCE(a.name, ''),
		       r.status, r.created_at
		FROM runs r
		LEFT JOIN projects p ON p.id = r.project_id
		LEFT JOIN issues i ON i.id = r.issue_id AND i.deleted_at IS NULL
		LEFT JOIN agents a ON a.id = r.agent_id AND a.deleted_at IS NULL
		JOIN computers c ON c.id = COALESCE(p.computer_id, r.computer_id)
		JOIN users u ON u.id = c.user_id
		WHERE c.user_id = ? AND r.deleted_at IS NULL
		  AND (p.id IS NULL OR p.deleted_at IS NULL)
		  AND c.deleted_at IS NULL AND u.deleted_at IS NULL
		  AND (? = '' OR r.project_id = ?)
		  AND (? = '' OR r.issue_id = ?)
		  AND (? = '' OR r.status = ?)
		ORDER BY r.created_at DESC, r.id DESC
		LIMIT ?
	`, userID, projectID, projectID, issueID, issueID, status, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []PersonalWorkspaceRunSummary{}
	for rows.Next() {
		var item PersonalWorkspaceRunSummary
		var created string
		if err := rows.Scan(&item.ID, &item.ProjectID, &item.ProjectName, &item.IssueID, &item.IssueTitle,
			&item.AgentID, &item.AgentName, &item.Status, &created); err != nil {
			return nil, err
		}
		item.CreatedAt, err = sqliteParseTime(created)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// GetProjectResource fetches a single project resource by ID scoped to userID.
func (s *SQLite) GetProjectResource(ctx context.Context, userID, id string) (domain.ProjectResource, error) {
	var item domain.ProjectResource
	var created, updated string
	var deleted sql.NullString
	var gitDetected int
	err := s.db.QueryRowContext(ctx, `
		SELECT r.id, r.version, r.created_at, r.updated_at, r.deleted_at,
		       r.project_id, r.kind, r.name, COALESCE(r.path, ''), COALESCE(r.url, ''),
		       r.status, r.git_detected
		FROM project_resources r
		JOIN projects p ON p.id = r.project_id
		JOIN computers c ON c.id = p.computer_id
		JOIN users u ON u.id = c.user_id
		WHERE r.id = ? AND c.user_id = ? AND r.deleted_at IS NULL
		  AND p.deleted_at IS NULL AND c.deleted_at IS NULL AND u.deleted_at IS NULL
	`, id, userID).Scan(
		&item.ID, &item.Version, &created, &updated, &deleted,
		&item.ProjectID, &item.Kind, &item.Name, &item.Path, &item.URL,
		&item.Status, &gitDetected,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ProjectResource{}, domain.NotFound("资源", id)
	}
	if err != nil {
		return domain.ProjectResource{}, err
	}
	if err := parseSQLiteVersioned(&item.Versioned, created, updated, deleted); err != nil {
		return domain.ProjectResource{}, err
	}
	item.GitDetected = gitDetected != 0
	return item, nil
}

// DeleteScheduledTask soft-deletes a scheduled task after checking ownership and version.
func (s *SQLite) DeleteScheduledTask(ctx context.Context, userID, id string, expectedVersion int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := getSQLiteScheduledTaskInTx(ctx, tx, userID, id)
	if err != nil {
		return err
	}
	if current.Version != expectedVersion {
		return versionConflict(current.Version)
	}
	now := sqliteTimeValue(time.Now().UTC())
	result, err := tx.ExecContext(ctx, `
		UPDATE scheduled_tasks
		SET enabled = 0, next_run_at = NULL, deleted_at = ?, version = version + 1, updated_at = ?
		WHERE id = ? AND version = ? AND deleted_at IS NULL
	`, now, now, id, expectedVersion)
	if err != nil {
		return err
	}
	if rows, _ := result.RowsAffected(); rows == 0 {
		return versionConflict(current.Version)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM app_metadata WHERE key = ?`, "scheduled_task_config:"+id); err != nil {
		return err
	}
	return tx.Commit()
}
