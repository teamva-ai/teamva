package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
	"github.com/teamva-ai/teamva/server/internal/domain"
)

type gitWorkspaceOps interface {
	GetRunCheckpoint(context.Context, string) (*nodeprotocol.RunCheckpointRecord, error)
	RollbackRunCheckpoint(context.Context, nodeprotocol.RollbackCheckpointRequest) (nodeprotocol.RollbackCheckpointResult, error)
	GetGitWorktreeStatus(context.Context, nodeprotocol.GitWorktreeStatusRequest) (nodeprotocol.GitWorktreeStatusResult, error)
	CommitGitChanges(context.Context, nodeprotocol.GitCommitRequest) (nodeprotocol.GitCommitResult, error)
	MergeIssueWorktree(context.Context, nodeprotocol.GitMergeWorktreeRequest) (nodeprotocol.GitMergeWorktreeResult, error)
	CleanupIssueWorktrees(context.Context, string) error
	CreateGitPullRequest(context.Context, nodeprotocol.GitCreatePRRequest) (nodeprotocol.GitCreatePRResult, error)
}

type ProjectActiveWorktreeItem struct {
	IssueID     string `json:"issue_id"`
	IssueTitle  string `json:"issue_title"`
	IssueStatus string `json:"issue_status"`
	Branch      string `json:"branch"`
	BaseBranch  string `json:"base_branch,omitempty"`
	DirtyCount  int    `json:"dirty_count"`
	AheadCount  int    `json:"ahead_count"`
}

func (a *API) gitOpsRuntime(c *gin.Context) (gitWorkspaceOps, bool) {
	ops, ok := a.runtime.(gitWorkspaceOps)
	if !ok || ops == nil {
		respondError(c, &domain.Error{
			Code:       "capability_unsupported",
			Message:    "Git workspace operations are not supported in the current runtime mode",
			HTTPStatus: http.StatusNotImplemented,
		})
		return nil, false
	}
	return ops, true
}

// respondGitOpsError preserves structured runtime/git error codes and messages
// instead of collapsing them into generic invalid_argument responses.
func respondGitOpsError(c *gin.Context, err error) {
	if err == nil {
		return
	}
	var domainErr *domain.Error
	if errors.As(err, &domainErr) {
		respondError(c, domainErr)
		return
	}
	raw := strings.TrimSpace(err.Error())
	if code, msg, ok := strings.Cut(raw, ": "); ok && msg != "" {
		switch code {
		case "workspace_busy", "checkpoint_shared_dirty", "worktree_dirty", "main_repo_dirty", "nothing_to_commit":
			respondError(c, domain.Conflict(code, msg, nil))
			return
		case "checkpoint_not_found", "worktree_not_found", "repository_not_found":
			respondError(c, &domain.Error{
				Code:       code,
				Message:    msg,
				HTTPStatus: http.StatusNotFound,
			})
			return
		case "detached_head", "pr_url_unavailable", "workspace_unavailable":
			respondError(c, &domain.Error{
				Code:       code,
				Message:    msg,
				HTTPStatus: http.StatusUnprocessableEntity,
			})
			return
		case "invalid_argument":
			respondError(c, &domain.Error{
				Code:       "git_invalid_argument",
				Message:    msg,
				HTTPStatus: http.StatusBadRequest,
			})
			return
		}
	}
	respondError(c, &domain.Error{
		Code:       "git_operation_failed",
		Message:    raw,
		HTTPStatus: http.StatusUnprocessableEntity,
	})
}

func (a *API) getRunCheckpoint(c *gin.Context) {
	userID := authenticatedUser(c).ID
	runID := c.Param("run_id")
	if _, err := a.store.GetRun(c.Request.Context(), userID, runID); err != nil {
		respondError(c, err)
		return
	}
	ops, ok := a.gitOpsRuntime(c)
	if !ok {
		return
	}
	record, err := ops.GetRunCheckpoint(c.Request.Context(), runID)
	if err != nil {
		respondGitOpsError(c, err)
		return
	}
	respond(c, http.StatusOK, gin.H{"checkpoint": record}, 0)
}

func (a *API) rollbackRunCheckpoint(c *gin.Context) {
	var request struct {
		Force             bool `json:"force"`
		ConfirmCrossAgent bool `json:"confirm_cross_agent"`
	}
	if !bindJSON(c, &request) {
		return
	}
	userID := authenticatedUser(c).ID
	runID := c.Param("run_id")
	targetRun, err := a.store.GetRun(c.Request.Context(), userID, runID)
	if err != nil {
		respondError(c, err)
		return
	}
	ops, ok := a.gitOpsRuntime(c)
	if !ok {
		return
	}

	// Multi-agent safety gate: check if any run is active in this Issue or if
	// OTHER agents executed writable runs after targetRun!
	if targetRun.IssueID != "" {
		var otherAgentRuns []string
		cursor := ""
		for {
			runPage, listErr := a.store.ListRunsByIssuePage(c.Request.Context(), userID, targetRun.IssueID, cursor, 200)
			if listErr != nil {
				respondError(c, listErr)
				return
			}
			for _, r := range runPage.Items {
				if !domain.IsRunTerminal(r.Status) {
					respondError(c, domain.Conflict("workspace_busy", "请先停止当前任务中正在运行的 Agent，再执行代码回滚", nil))
					return
				}
				if r.ID != targetRun.ID && !r.ReadOnly && r.CreatedAt.After(targetRun.CreatedAt) && r.AgentID != targetRun.AgentID {
					otherAgentRuns = append(otherAgentRuns, r.ID)
				}
			}
			if runPage.NextCursor == "" || len(runPage.Items) == 0 {
				break
			}
			cursor = runPage.NextCursor
		}
		if len(otherAgentRuns) > 0 && !request.ConfirmCrossAgent {
			respondError(c, domain.Conflict(
				"cross_agent_rollback_confirm",
				fmt.Sprintf("该轮之后还有其他 Agent 的 %d 次代码运行，确认回滚将一并撤销这些后续文件改动", len(otherAgentRuns)),
				map[string]any{"affected_runs": len(otherAgentRuns)},
			))
			return
		}
	}

	res, err := ops.RollbackRunCheckpoint(c.Request.Context(), nodeprotocol.RollbackCheckpointRequest{
		RunID: runID,
		Force: request.Force,
	})
	if err != nil {
		respondGitOpsError(c, err)
		return
	}

	// Synchronize multi-agent memory: record an Issue-scoped rollback notice so
	// subsequent turns of ANY agent in this Issue re-read modified files from disk!
	if targetRun.IssueID != "" {
		notice := fmt.Sprintf(
			"[Workspace Rolled Back at %s] Files were restored to the checkpoint before Run %s. Do NOT rely on cached file contents or line numbers from memory; re-read files from disk before editing.",
			res.RolledBackAt.Format(time.RFC3339), targetRun.ID,
		)
		_ = a.store.SetIssueRollbackNotice(c.Request.Context(), targetRun.IssueID, notice)
	}

	respond(c, http.StatusOK, res, 0)
}

func (a *API) listProjectGitWorktrees(c *gin.Context) {
	userID := authenticatedUser(c).ID
	projectID := c.Param("project_id")
	if _, err := a.store.GetProject(c.Request.Context(), userID, projectID); err != nil {
		respondError(c, err)
		return
	}
	issues, err := a.store.ListIssues(c.Request.Context(), userID, projectID)
	if err != nil {
		respondError(c, err)
		return
	}
	lister, ok := a.runtime.(interface {
		ListIssueWorktreeSummaries(context.Context, []string) ([]nodeprotocol.IssueWorktreeSummary, error)
	})
	if !ok || lister == nil {
		respond(c, http.StatusOK, gin.H{"items": []ProjectActiveWorktreeItem{}}, 0)
		return
	}
	issueByID := make(map[string]domain.Issue, len(issues))
	candidateIDs := make([]string, 0, len(issues))
	for _, iss := range issues {
		if iss.WorktreeHint {
			issueByID[iss.ID] = iss
			candidateIDs = append(candidateIDs, iss.ID)
		}
	}
	if len(candidateIDs) == 0 {
		respond(c, http.StatusOK, gin.H{"items": []ProjectActiveWorktreeItem{}}, 0)
		return
	}
	summaries, err := lister.ListIssueWorktreeSummaries(c.Request.Context(), candidateIDs)
	if err != nil {
		respondGitOpsError(c, err)
		return
	}
	items := make([]ProjectActiveWorktreeItem, 0, len(summaries))
	for _, s := range summaries {
		iss, exists := issueByID[s.IssueID]
		if !exists {
			continue
		}
		items = append(items, ProjectActiveWorktreeItem{
			IssueID:     iss.ID,
			IssueTitle:  iss.Title,
			IssueStatus: iss.Status,
			Branch:      s.Branch,
			BaseBranch:  s.BaseBranch,
			DirtyCount:  s.DirtyCount,
			AheadCount:  s.AheadCount,
		})
	}
	respond(c, http.StatusOK, gin.H{"items": items}, 0)
}

func (a *API) getGitWorktreeStatus(c *gin.Context) {
	userID := authenticatedUser(c).ID
	projectID := c.Param("project_id")
	resources, err := a.projectGitResources(c.Request.Context(), userID, projectID)
	if err != nil {
		respondError(c, err)
		return
	}
	issueID := strings.TrimSpace(c.Query("issue_id"))
	worktreeMode := false
	if issueID != "" {
		iss, issErr := a.store.GetIssue(c.Request.Context(), userID, issueID)
		if issErr != nil {
			respondError(c, issErr)
			return
		}
		if iss.ProjectID != projectID {
			respondError(c, domain.Invalid("Issue does not belong to project"))
			return
		}
		worktreeMode = iss.WorktreeHint
	}
	ops, ok := a.gitOpsRuntime(c)
	if !ok {
		return
	}
	res, err := ops.GetGitWorktreeStatus(c.Request.Context(), nodeprotocol.GitWorktreeStatusRequest{
		ProjectID:    projectID,
		IssueID:      issueID,
		WorktreeMode: worktreeMode,
		Resources:    resources,
	})
	if err != nil {
		respondGitOpsError(c, err)
		return
	}
	respond(c, http.StatusOK, res, 0)
}

func (a *API) commitGitChanges(c *gin.Context) {
	var request struct {
		IssueID      string `json:"issue_id"`
		RepositoryID string `json:"repository_id"`
		Message      string `json:"message" binding:"required"`
	}
	if !bindJSON(c, &request) {
		return
	}
	userID := authenticatedUser(c).ID
	projectID := c.Param("project_id")
	resources, err := a.projectGitResources(c.Request.Context(), userID, projectID)
	if err != nil {
		respondError(c, err)
		return
	}
	worktreeMode := false
	if strings.TrimSpace(request.IssueID) != "" {
		iss, issErr := a.store.GetIssue(c.Request.Context(), userID, request.IssueID)
		if issErr != nil {
			respondError(c, issErr)
			return
		}
		if iss.ProjectID != projectID {
			respondError(c, domain.Invalid("Issue does not belong to project"))
			return
		}
		worktreeMode = iss.WorktreeHint
	}
	ops, ok := a.gitOpsRuntime(c)
	if !ok {
		return
	}
	res, err := ops.CommitGitChanges(c.Request.Context(), nodeprotocol.GitCommitRequest{
		ProjectID:    projectID,
		IssueID:      strings.TrimSpace(request.IssueID),
		WorktreeMode: worktreeMode,
		RepositoryID: strings.TrimSpace(request.RepositoryID),
		Message:      request.Message,
		Resources:    resources,
	})
	if err != nil {
		respondGitOpsError(c, err)
		return
	}
	respond(c, http.StatusOK, res, 0)
}

func (a *API) mergeIssueWorktree(c *gin.Context) {
	var request struct {
		IssueID      string `json:"issue_id" binding:"required"`
		RepositoryID string `json:"repository_id"`
		Cleanup      bool   `json:"cleanup"`
	}
	if !bindJSON(c, &request) {
		return
	}
	userID := authenticatedUser(c).ID
	projectID := c.Param("project_id")
	iss, err := a.store.GetIssue(c.Request.Context(), userID, request.IssueID)
	if err != nil {
		respondError(c, err)
		return
	}
	if iss.ProjectID != projectID {
		respondError(c, domain.Invalid("Issue does not belong to project"))
		return
	}
	resources, err := a.projectGitResources(c.Request.Context(), userID, projectID)
	if err != nil {
		respondError(c, err)
		return
	}
	ops, ok := a.gitOpsRuntime(c)
	if !ok {
		return
	}
	repoID := strings.TrimSpace(request.RepositoryID)
	if repoID == "" {
		st, stErr := ops.GetGitWorktreeStatus(c.Request.Context(), nodeprotocol.GitWorktreeStatusRequest{
			ProjectID: projectID, IssueID: iss.ID, WorktreeMode: true, Resources: resources,
		})
		if stErr == nil && len(st.Repositories) > 0 {
			repoID = st.Repositories[0].RepositoryID
		}
	}
	res, err := ops.MergeIssueWorktree(c.Request.Context(), nodeprotocol.GitMergeWorktreeRequest{
		ProjectID:    projectID,
		IssueID:      iss.ID,
		RepositoryID: repoID,
		Cleanup:      request.Cleanup,
		Resources:    resources,
	})
	if err != nil {
		respondGitOpsError(c, err)
		return
	}
	respond(c, http.StatusOK, res, 0)
}

func (a *API) createGitPullRequest(c *gin.Context) {
	var request struct {
		IssueID      string `json:"issue_id"`
		RepositoryID string `json:"repository_id"`
		Title        string `json:"title"`
		Body         string `json:"body"`
	}
	if !bindJSON(c, &request) {
		return
	}
	userID := authenticatedUser(c).ID
	projectID := c.Param("project_id")
	resources, err := a.projectGitResources(c.Request.Context(), userID, projectID)
	if err != nil {
		respondError(c, err)
		return
	}
	worktreeMode := false
	if strings.TrimSpace(request.IssueID) != "" {
		iss, issErr := a.store.GetIssue(c.Request.Context(), userID, request.IssueID)
		if issErr != nil {
			respondError(c, issErr)
			return
		}
		if iss.ProjectID != projectID {
			respondError(c, domain.Invalid("Issue does not belong to project"))
			return
		}
		worktreeMode = iss.WorktreeHint
		if strings.TrimSpace(request.Title) == "" {
			request.Title = iss.Title
		}
	}
	ops, ok := a.gitOpsRuntime(c)
	if !ok {
		return
	}
	res, err := ops.CreateGitPullRequest(c.Request.Context(), nodeprotocol.GitCreatePRRequest{
		ProjectID:    projectID,
		IssueID:      strings.TrimSpace(request.IssueID),
		WorktreeMode: worktreeMode,
		RepositoryID: strings.TrimSpace(request.RepositoryID),
		Title:        request.Title,
		Body:         request.Body,
		Resources:    resources,
	})
	if err != nil {
		respondGitOpsError(c, err)
		return
	}
	respond(c, http.StatusOK, res, 0)
}
