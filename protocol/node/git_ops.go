package nodeprotocol

import "time"

type RunCheckpointRepo struct {
	RepositoryID      string   `json:"repository_id"`
	RepositoryName    string   `json:"repository_name"`
	TargetPath        string   `json:"target_path"`
	MainRepoPath      string   `json:"main_repo_path"`
	CommitSHA         string   `json:"commit_sha"`
	HeadSHA           string   `json:"head_sha,omitempty"`
	Branch            string   `json:"branch,omitempty"`
	SkippedLargeFiles []string `json:"skipped_large_files,omitempty"`
}

type RunCheckpointRecord struct {
	RunID            string              `json:"run_id"`
	IssueID          string              `json:"issue_id,omitempty"`
	ProjectID        string              `json:"project_id"`
	WorktreeIsolated bool                `json:"worktree_isolated"`
	SharedDirty      bool                `json:"shared_dirty"`
	Repos            []RunCheckpointRepo `json:"repos"`
	CreatedAt        time.Time           `json:"created_at"`
}

type RollbackCheckpointRequest struct {
	RunID string `json:"run_id"`
	Force bool   `json:"force"`
}

type RollbackCheckpointResult struct {
	RunID          string    `json:"run_id"`
	BackupRunID    string    `json:"backup_run_id"`
	RestoredRepos  int       `json:"restored_repos"`
	RolledBackAt   time.Time `json:"rolled_back_at"`
}

type GitWorktreeStatusRequest struct {
	ProjectID    string               `json:"project_id"`
	IssueID      string               `json:"issue_id,omitempty"`
	WorktreeMode bool                 `json:"worktree_mode"`
	Resources    []GitResourceRequest `json:"resources"`
}

type GitWorktreeRepoStatus struct {
	RepositoryID     string `json:"repository_id"`
	RepositoryName   string `json:"repository_name"`
	ActivePath       string `json:"active_path"`
	MainRepoPath     string `json:"main_repo_path"`
	WorktreeIsolated bool   `json:"worktree_isolated"`
	WorktreePending  bool   `json:"worktree_pending,omitempty"`
	Branch           string `json:"branch"`
	BaseBranch       string `json:"base_branch,omitempty"`
	DirtyCount       int    `json:"dirty_count"`
	AheadCount       int    `json:"ahead_count"`
	HasRemote        bool   `json:"has_remote"`
	GHAvailable      bool   `json:"gh_available"`
}

type GitWorktreeStatusResult struct {
	Repositories []GitWorktreeRepoStatus `json:"repositories"`
}

type IssueWorktreeSummary struct {
	IssueID    string `json:"issue_id"`
	Branch     string `json:"branch"`
	BaseBranch string `json:"base_branch,omitempty"`
	DirtyCount int    `json:"dirty_count"`
	AheadCount int    `json:"ahead_count"`
}

type GitCommitRequest struct {
	ProjectID    string               `json:"project_id"`
	IssueID      string               `json:"issue_id,omitempty"`
	WorktreeMode bool                 `json:"worktree_mode"`
	RepositoryID string               `json:"repository_id"`
	Message      string               `json:"message"`
	Resources    []GitResourceRequest `json:"resources"`
}

type GitCommitResult struct {
	RepositoryID string `json:"repository_id"`
	Branch       string `json:"branch"`
	CommitSHA    string `json:"commit_sha"`
}

type GitMergeWorktreeRequest struct {
	ProjectID    string               `json:"project_id"`
	IssueID      string               `json:"issue_id"`
	RepositoryID string               `json:"repository_id"`
	Cleanup      bool                 `json:"cleanup"`
	Resources    []GitResourceRequest `json:"resources"`
}

type GitMergeWorktreeResult struct {
	RepositoryID string `json:"repository_id"`
	BaseBranch   string `json:"base_branch"`
	SourceBranch string `json:"source_branch"`
	MergedSHA    string `json:"merged_sha"`
	CleanedUp    bool   `json:"cleaned_up"`
}

type GitCreatePRRequest struct {
	ProjectID    string               `json:"project_id"`
	IssueID      string               `json:"issue_id,omitempty"`
	WorktreeMode bool                 `json:"worktree_mode"`
	RepositoryID string               `json:"repository_id"`
	Title        string               `json:"title"`
	Body         string               `json:"body"`
	Resources    []GitResourceRequest `json:"resources"`
}

type GitCreatePRResult struct {
	RepositoryID string `json:"repository_id"`
	Branch       string `json:"branch"`
	BaseBranch   string `json:"base_branch,omitempty"`
	URL          string `json:"url"`
	CreatedViaGH bool   `json:"created_via_gh"`
}
