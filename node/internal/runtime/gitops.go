package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
)

const (
	maxCheckpointUntrackedFileBytes = 10 << 20 // 10 MiB per untracked file
	maxRetainedCheckpointsPerRepo   = 30
	maxGitCmdOutputBytes            = 8 << 20 // 8 MiB per git stdout/stderr buffer
)

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			_, _ = b.buf.Write(p[:remaining])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}

type issueWorktreeMeta struct {
	IssueID              string    `json:"issue_id"`
	RepositoryID         string    `json:"repository_id"`
	WorktreeResourceID   string    `json:"worktree_resource_id,omitempty"`
	WorktreeRepositoryID string    `json:"worktree_repository_id,omitempty"`
	ValidationVersion    int64     `json:"validation_version,omitempty"`
	MainRepoPath         string    `json:"main_repo_path"`
	WorktreePath         string    `json:"worktree_path"`
	Branch               string    `json:"branch"`
	BaseBranch           string    `json:"base_branch"`
	BaseCommit           string    `json:"base_commit,omitempty"`
	CreatedAt            time.Time `json:"created_at"`
}

func (r *Runtime) beginWritablePaths(runID string, paths []string) (bool, func()) {
	canonical := make([]string, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean == "" || clean == "." || seen[clean] {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(clean); err == nil {
			clean = resolved
		}
		if !seen[clean] {
			seen[clean] = true
			canonical = append(canonical, clean)
		}
	}

	r.writablePathsMu.Lock()
	if r.writablePaths == nil {
		r.writablePaths = make(map[string]map[string]bool)
	}
	sharedDirty := false
	for _, p := range canonical {
		active := r.writablePaths[p]
		if len(active) > 0 {
			sharedDirty = true
		}
		if active == nil {
			active = make(map[string]bool)
			r.writablePaths[p] = active
		}
		active[runID] = true
	}
	r.writablePathsMu.Unlock()

	return sharedDirty, func() {
		r.writablePathsMu.Lock()
		for _, p := range canonical {
			if active := r.writablePaths[p]; active != nil {
				delete(active, runID)
				if len(active) == 0 {
					delete(r.writablePaths, p)
				}
			}
		}
		r.writablePathsMu.Unlock()
	}
}

func (r *Runtime) hasActiveWritablePath(path string) bool {
	clean := filepath.Clean(strings.TrimSpace(path))
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = resolved
	}
	r.writablePathsMu.Lock()
	defer r.writablePathsMu.Unlock()
	return len(r.writablePaths[clean]) > 0
}

func localBranchRef(branch string) string {
	trimmed := strings.TrimSpace(branch)
	if strings.HasPrefix(trimmed, "refs/") {
		return trimmed
	}
	return "refs/heads/" + trimmed
}

func validateBranchName(branch string) error {
	trimmed := strings.TrimSpace(branch)
	if trimmed == "" || strings.HasPrefix(trimmed, "-") {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	return nil
}

func runGitCmd(ctx context.Context, dir string, extraEnv []string, args ...string) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "git", args...)
	configureGitCmd(cmd)
	cmd.Dir = dir
	env := append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
	)
	if len(extraEnv) > 0 {
		env = append(env, extraEnv...)
	}
	cmd.Env = env
	stdout := &limitedBuffer{limit: maxGitCmdOutputBytes}
	stderr := &limitedBuffer{limit: maxGitCmdOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stdout.String(), nil
}

func shortIssueSlug(issueID string) string {
	raw := strings.TrimSpace(issueID)
	hasPrefix := strings.HasPrefix(raw, "iss_")
	trimmed := strings.TrimPrefix(raw, "iss_")
	if hasPrefix && len(trimmed) > 0 && len(trimmed) <= 24 {
		exact := true
		for i := 0; i < len(trimmed); i++ {
			ch := trimmed[i]
			if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')) {
				exact = false
				break
			}
		}
		if exact {
			return trimmed
		}
	}
	var b strings.Builder
	for _, ch := range strings.ToLower(trimmed) {
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') {
			b.WriteRune(ch)
		}
		if b.Len() >= 20 {
			break
		}
	}
	prefix := b.String()
	if prefix == "" {
		prefix = "task"
	}
	sum := sha256.Sum256([]byte(raw))
	return prefix + "-" + hex.EncodeToString(sum[:4])
}

func (r *Runtime) issueWorktreePaths(issueID, repoID string) (wtDir, metaPath string) {
	base := filepath.Join(r.workspaceRoot, "worktrees", keyDirectorySegment(issueID))
	seg := keyDirectorySegment(repoID)
	return filepath.Join(base, seg), filepath.Join(base, seg+".meta.json")
}

// ensureIssueWorktrees creates or reuses isolated per-Issue Git worktrees for
// every discovered repository so multi-Issue parallel Agents never collide on
// disk while sequential Agents within the same Issue seamlessly share progress.
func (r *Runtime) ensureIssueWorktrees(
	ctx context.Context,
	projectID, issueID string,
	repositories []projectWorkspaceRepository,
) ([]projectWorkspaceRepository, error) {
	if strings.TrimSpace(issueID) == "" || len(repositories) == 0 {
		return repositories, nil
	}
	r.gitOpsMu.Lock()
	defer r.gitOpsMu.Unlock()

	isolated := make([]projectWorkspaceRepository, 0, len(repositories))
	branchName := "teamva/iss-" + shortIssueSlug(issueID)

	for _, repo := range repositories {
		if len(repo.Paths) == 0 {
			isolated = append(isolated, repo)
			continue
		}
		// Never widen a partial subdirectory authorization scope into a full-repo worktree.
		if repo.Scope.Root != "" && !repo.Scope.Full {
			isolated = append(isolated, repo)
			continue
		}
		mainPath := repo.Paths[0]
		if repo.Scope.Root != "" {
			mainPath = repo.Scope.Root
		}
		wtDir, metaPath := r.issueWorktreePaths(issueID, repo.ID)

		var meta issueWorktreeMeta
		hasMeta := false
		if raw, rErr := os.ReadFile(metaPath); rErr == nil {
			if json.Unmarshal(raw, &meta) == nil {
				hasMeta = true
			}
		}

		if info, err := os.Stat(wtDir); err != nil || !info.IsDir() {
			// Linked Git worktrees require at least one commit (born HEAD). On a brand-new
			// `git init` repository with zero commits, gracefully run in the main repo
			// until an initial commit exists instead of failing the Run.
			headOut, headErr := runGitCmd(ctx, mainPath, nil, "rev-parse", "--verify", "--quiet", "HEAD")
			if headErr != nil {
				isolated = append(isolated, repo)
				continue
			}
			baseCommit := strings.TrimSpace(headOut)
			if err := os.MkdirAll(filepath.Dir(wtDir), 0o700); err != nil {
				return nil, err
			}
			// Determine current base branch in main repo
			baseBranch, _ := runGitCmd(ctx, mainPath, nil, "symbolic-ref", "--quiet", "--short", "HEAD")
			baseBranch = strings.TrimSpace(baseBranch)
			if baseBranch == "" {
				baseBranch = "HEAD"
			}
			// Prune stale worktree registrations first in case directory was removed
			_, _ = runGitCmd(ctx, mainPath, nil, "worktree", "prune")
			if _, refErr := runGitCmd(ctx, mainPath, nil, "show-ref", "--verify", "--quiet", "refs/heads/"+branchName); refErr == nil {
				if _, err := runGitCmd(ctx, mainPath, nil, "worktree", "add", wtDir, branchName); err != nil {
					return nil, fmt.Errorf("attach issue worktree for %s: %w", repo.Name, err)
				}
			} else {
				baseRef := baseBranch
				if baseRef != "HEAD" {
					baseRef = localBranchRef(baseRef)
				}
				if _, err := runGitCmd(ctx, mainPath, nil, "worktree", "add", "-b", branchName, wtDir, baseRef); err != nil {
					return nil, fmt.Errorf("create issue worktree for %s: %w", repo.Name, err)
				}
			}
			meta = issueWorktreeMeta{
				IssueID:           issueID,
				RepositoryID:      repo.ID,
				ValidationVersion: time.Now().UTC().UnixNano(),
				MainRepoPath:      mainPath,
				WorktreePath:      wtDir,
				Branch:            branchName,
				BaseBranch:        baseBranch,
				BaseCommit:        baseCommit,
				CreatedAt:         time.Now().UTC(),
			}
			hasMeta = true
			if raw, mErr := json.Marshal(meta); mErr == nil {
				_ = os.WriteFile(metaPath, raw, 0o600)
			}
		} else if !hasMeta {
			baseCommitOut, _ := runGitCmd(ctx, mainPath, nil, "rev-parse", "--verify", "--quiet", "HEAD")
			meta = issueWorktreeMeta{
				IssueID:           issueID,
				RepositoryID:      repo.ID,
				ValidationVersion: time.Now().UTC().UnixNano(),
				MainRepoPath:      mainPath,
				WorktreePath:      wtDir,
				Branch:            branchName,
				BaseCommit:        strings.TrimSpace(baseCommitOut),
				CreatedAt:         time.Now().UTC(),
			}
			hasMeta = true
		}

		wtResource, wtRepoID := r.approveAndBindIssueWorktreeLocked(ctx, projectID, &meta, metaPath, repo.Name)

		cloned := repo
		cloned.Paths = []string{wtDir}
		cloned.RootDisplay = wtDir
		cloned.MainRepoPath = mainPath
		cloned.WorktreeBranch = branchName
		cloned.WorktreeResource = wtResource
		cloned.WorktreeRepositoryID = wtRepoID
		isolated = append(isolated, cloned)
	}
	return isolated, nil
}

func worktreeResourceID(issueID, mainRepoID string) string {
	seg := keyDirectorySegment(issueID + ":" + mainRepoID)
	if len(seg) > 40 {
		seg = seg[:40]
	}
	return "wt-" + seg
}

func (r *Runtime) approveAndBindIssueWorktreeLocked(
	ctx context.Context,
	projectID string,
	meta *issueWorktreeMeta,
	metaPath, repoLabel string,
) (nodeprotocol.GitResourceRequest, string) {
	if meta == nil || strings.TrimSpace(meta.WorktreePath) == "" {
		return nodeprotocol.GitResourceRequest{}, ""
	}
	canonicalWT := meta.WorktreePath
	if resolved, err := filepath.EvalSymlinks(canonicalWT); err == nil {
		canonicalWT = resolved
	}
	changed := false
	if meta.WorktreeResourceID == "" {
		meta.WorktreeResourceID = worktreeResourceID(meta.IssueID, meta.RepositoryID)
		changed = true
	}
	if meta.ValidationVersion <= 0 {
		meta.ValidationVersion = time.Now().UTC().UnixNano()
		changed = true
	}
	label := strings.TrimSpace(repoLabel)
	if label == "" {
		label = filepath.Base(meta.MainRepoPath)
	}
	wtRes := nodeprotocol.GitResourceRequest{
		ResourceID: meta.WorktreeResourceID,
		Name:       label,
		Path:       canonicalWT,
	}
	reader, err := r.gitReadService()
	if err == nil && reader != nil {
		if appErr := reader.ApproveResource(ctx, wtRes.ResourceID, wtRes.Path, meta.ValidationVersion); appErr != nil {
			bumped := time.Now().UTC().UnixNano()
			if bumped <= meta.ValidationVersion {
				bumped = meta.ValidationVersion + 1
			}
			if retryErr := reader.ApproveResource(ctx, wtRes.ResourceID, wtRes.Path, bumped); retryErr == nil {
				meta.ValidationVersion = bumped
				changed = true
			}
		}
		if projectID != "" {
			if list, listErr := reader.ListRepositories(ctx, nodeprotocol.GitRepositoriesRequest{
				ProjectID: projectID,
				Resources: []nodeprotocol.GitResourceRequest{wtRes},
			}); listErr == nil && len(list.Repositories) > 0 {
				discoveredID := list.Repositories[0].ID
				if discoveredID != "" && discoveredID != meta.WorktreeRepositoryID {
					meta.WorktreeRepositoryID = discoveredID
					changed = true
				}
			}
		}
	}
	if changed && metaPath != "" {
		if raw, mErr := json.Marshal(meta); mErr == nil {
			_ = os.WriteFile(metaPath, raw, 0o600)
		}
	}
	return wtRes, meta.WorktreeRepositoryID
}

// ResolveIssueGitResources remaps project Git resources to any active per-Issue
// isolated Git worktrees on disk so live Git status/changes/diff endpoints can
// inspect the Issue's isolated branch when ?issue_id= is provided.
func (r *Runtime) ResolveIssueGitResources(
	ctx context.Context,
	projectID, issueID string,
	resources []nodeprotocol.GitResourceRequest,
) ([]nodeprotocol.GitResourceRequest, error) {
	if strings.TrimSpace(issueID) == "" || len(resources) == 0 {
		return resources, nil
	}
	_, repos, err := r.resolveProjectWorkspaceRepositories(ctx, nodeprotocol.GitRepositoriesRequest{
		ProjectID: projectID,
		Resources: resources,
	})
	if err != nil || len(repos) == 0 {
		return resources, nil
	}
	r.gitOpsMu.Lock()
	defer r.gitOpsMu.Unlock()

	replacedResourceIDs := make(map[string]bool)
	var wtResources []nodeprotocol.GitResourceRequest
	for _, repo := range repos {
		meta, ok := r.loadIssueWorktreeMeta(issueID, repo.ID)
		if !ok {
			continue
		}
		_, metaPath := r.issueWorktreePaths(issueID, repo.ID)
		wtRes, _ := r.approveAndBindIssueWorktreeLocked(ctx, projectID, meta, metaPath, repo.Name)
		if wtRes.Path == "" {
			continue
		}
		wtResources = append(wtResources, wtRes)
		for _, resID := range repo.ResourceIDs {
			replacedResourceIDs[resID] = true
		}
		if len(repo.Paths) > 0 {
			mainClean := filepath.Clean(repo.Paths[0])
			if evalMain, evalErr := filepath.EvalSymlinks(mainClean); evalErr == nil {
				mainClean = evalMain
			}
			for _, orig := range resources {
				origClean := filepath.Clean(orig.Path)
				if evalOrig, evalErr := filepath.EvalSymlinks(origClean); evalErr == nil {
					origClean = evalOrig
				}
				if origClean == mainClean {
					replacedResourceIDs[orig.ResourceID] = true
				}
			}
		}
	}
	if len(wtResources) == 0 {
		return resources, nil
	}
	result := make([]nodeprotocol.GitResourceRequest, 0, len(resources)+len(wtResources))
	result = append(result, wtResources...)
	for _, orig := range resources {
		if !replacedResourceIDs[orig.ResourceID] {
			result = append(result, orig)
		}
	}
	return result, nil
}

func (r *Runtime) loadIssueWorktreeMeta(issueID, repoID string) (*issueWorktreeMeta, bool) {
	wtDir, metaPath := r.issueWorktreePaths(issueID, repoID)
	if raw, err := os.ReadFile(metaPath); err == nil {
		var meta issueWorktreeMeta
		if json.Unmarshal(raw, &meta) == nil {
			if info, statErr := os.Stat(wtDir); statErr == nil && info.IsDir() {
				return &meta, true
			}
		}
	}
	// Fallback scan if caller passed the linked-worktree RepositoryID assigned by gitread.
	if strings.TrimSpace(repoID) != "" {
		base := filepath.Join(r.workspaceRoot, "worktrees", keyDirectorySegment(issueID))
		if entries, err := os.ReadDir(base); err == nil {
			for _, entry := range entries {
				if !strings.HasSuffix(entry.Name(), ".meta.json") {
					continue
				}
				raw, rErr := os.ReadFile(filepath.Join(base, entry.Name()))
				if rErr != nil {
					continue
				}
				var meta issueWorktreeMeta
				if json.Unmarshal(raw, &meta) != nil {
					continue
				}
				if meta.WorktreeRepositoryID == repoID || meta.RepositoryID == repoID {
					if info, statErr := os.Stat(meta.WorktreePath); statErr == nil && info.IsDir() {
						return &meta, true
					}
				}
			}
		}
	}
	return nil, false
}

func (r *Runtime) checkpointFilePath(runID string) string {
	return filepath.Join(r.workspaceRoot, "checkpoints", keyDirectorySegment(runID)+".json")
}

// captureRunCheckpoint creates a zero-pollution Git tree commit under
// refs/teamva-checkpoints/<run> before a writable Run starts, respecting
// .gitignore and skipping untracked files larger than 10 MiB.
func (r *Runtime) captureRunCheckpoint(
	ctx context.Context,
	runID, issueID, projectID string,
	worktreeIsolated, sharedDirty bool,
	repositories []projectWorkspaceRepository,
) {
	if strings.TrimSpace(runID) == "" || len(repositories) == 0 {
		return
	}
	r.gitOpsMu.Lock()
	defer r.gitOpsMu.Unlock()

	captured := make([]nodeprotocol.RunCheckpointRepo, 0, len(repositories))
	for _, repo := range repositories {
		if len(repo.Paths) == 0 {
			continue
		}
		targetPath := repo.Paths[0]
		mainPath := repo.MainRepoPath
		if mainPath == "" {
			mainPath = targetPath
		}
		snap, err := snapshotRepoTree(ctx, runID, repo.ID, repo.Name, targetPath, mainPath)
		if err != nil {
			continue
		}
		captured = append(captured, snap)
	}
	if len(captured) == 0 {
		return
	}
	record := nodeprotocol.RunCheckpointRecord{
		RunID:            runID,
		IssueID:          issueID,
		ProjectID:        projectID,
		WorktreeIsolated: worktreeIsolated,
		SharedDirty:      sharedDirty,
		Repos:            captured,
		CreatedAt:        time.Now().UTC(),
	}
	cpPath := r.checkpointFilePath(runID)
	if err := os.MkdirAll(filepath.Dir(cpPath), 0o700); err == nil {
		if raw, err := json.Marshal(record); err == nil {
			_ = os.WriteFile(cpPath, raw, 0o600)
		}
	}
}

func resolveGitIndexPath(ctx context.Context, repoPath string) string {
	out, err := runGitCmd(ctx, repoPath, nil, "rev-parse", "--git-path", "index")
	if err != nil {
		return ""
	}
	idxPath := strings.TrimSpace(out)
	if idxPath == "" {
		return ""
	}
	if !filepath.IsAbs(idxPath) {
		idxPath = filepath.Join(repoPath, idxPath)
	}
	return idxPath
}

func snapshotRepoTree(
	ctx context.Context,
	runID, repoID, repoName, targetPath, mainPath string,
) (nodeprotocol.RunCheckpointRepo, error) {
	headSHA, _ := runGitCmd(ctx, targetPath, nil, "rev-parse", "--verify", "HEAD")
	headSHA = strings.TrimSpace(headSHA)
	branch, _ := runGitCmd(ctx, targetPath, nil, "symbolic-ref", "--quiet", "--short", "HEAD")
	branch = strings.TrimSpace(branch)

	tmpIdx, err := os.CreateTemp("", "teamva-cp-idx-*")
	if err != nil {
		return nodeprotocol.RunCheckpointRepo{}, err
	}
	tmpIdxPath := tmpIdx.Name()
	_ = tmpIdx.Close()
	defer os.Remove(tmpIdxPath)

	idxEnv := []string{"GIT_INDEX_FILE=" + tmpIdxPath}
	copiedIndex := false
	if realIdxPath := resolveGitIndexPath(ctx, targetPath); realIdxPath != "" {
		if rawIdx, readErr := os.ReadFile(realIdxPath); readErr == nil {
			if os.WriteFile(tmpIdxPath, rawIdx, 0o600) == nil {
				copiedIndex = true
			}
		}
	}
	if !copiedIndex {
		_ = os.Remove(tmpIdxPath) // git initializes fresh index when file doesn't exist
		if headSHA != "" {
			if _, err := runGitCmd(ctx, targetPath, idxEnv, "read-tree", headSHA); err != nil {
				return nodeprotocol.RunCheckpointRepo{}, err
			}
		}
	}
	if _, err := runGitCmd(ctx, targetPath, idxEnv, "add", "-u"); err != nil {
		return nodeprotocol.RunCheckpointRepo{}, err
	}

	// Discover untracked non-ignored files against tmpIdxPath and enforce 10 MiB per-file cap
	untrackedOut, err := runGitCmd(ctx, targetPath, idxEnv, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nodeprotocol.RunCheckpointRepo{}, err
	}
	var skipped []string
	if untrackedOut != "" {
		parts := strings.Split(untrackedOut, "\x00")
		toAdd := make([]string, 0, len(parts))
		for _, rel := range parts {
			if rel == "" {
				continue
			}
			full := filepath.Join(targetPath, filepath.FromSlash(rel))
			info, statErr := os.Lstat(full)
			if statErr != nil {
				continue
			}
			if info.Size() > maxCheckpointUntrackedFileBytes {
				skipped = append(skipped, rel)
				continue
			}
			toAdd = append(toAdd, rel)
		}
		// Batch git add in chunks of 100 paths
		for start := 0; start < len(toAdd); start += 100 {
			end := start + 100
			if end > len(toAdd) {
				end = len(toAdd)
			}
			args := append([]string{"add", "--"}, toAdd[start:end]...)
			if _, err := runGitCmd(ctx, targetPath, idxEnv, args...); err != nil {
				return nodeprotocol.RunCheckpointRepo{}, err
			}
		}
	}

	treeSHA, err := runGitCmd(ctx, targetPath, idxEnv, "write-tree")
	if err != nil {
		return nodeprotocol.RunCheckpointRepo{}, err
	}
	treeSHA = strings.TrimSpace(treeSHA)

	commitArgs := []string{
		"-c", "user.name=Teamva Checkpoint",
		"-c", "user.email=checkpoint@teamva.local",
		"commit-tree", treeSHA, "-m", "teamva checkpoint " + runID,
	}
	if headSHA != "" {
		commitArgs = append(commitArgs, "-p", headSHA)
	}
	commitSHA, err := runGitCmd(ctx, targetPath, []string{
		"GIT_AUTHOR_NAME=Teamva Checkpoint",
		"GIT_AUTHOR_EMAIL=checkpoint@teamva.local",
		"GIT_COMMITTER_NAME=Teamva Checkpoint",
		"GIT_COMMITTER_EMAIL=checkpoint@teamva.local",
	}, commitArgs...)
	if err != nil {
		return nodeprotocol.RunCheckpointRepo{}, err
	}
	commitSHA = strings.TrimSpace(commitSHA)

	refName := "refs/teamva-checkpoints/" + keyDirectorySegment(runID)
	if _, err := runGitCmd(ctx, targetPath, nil, "update-ref", refName, commitSHA); err != nil {
		return nodeprotocol.RunCheckpointRepo{}, err
	}
	pruneOldCheckpointRefs(ctx, targetPath)

	return nodeprotocol.RunCheckpointRepo{
		RepositoryID:      repoID,
		RepositoryName:    repoName,
		TargetPath:        targetPath,
		MainRepoPath:      mainPath,
		CommitSHA:         commitSHA,
		HeadSHA:           headSHA,
		Branch:            branch,
		SkippedLargeFiles: skipped,
	}, nil
}

func pruneOldCheckpointRefs(ctx context.Context, repoPath string) {
	out, err := runGitCmd(ctx, repoPath, nil,
		"for-each-ref", "--sort=-creatordate", "--format=%(refname)", "refs/teamva-checkpoints/")
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) <= maxRetainedCheckpointsPerRepo {
		return
	}
	for _, ref := range lines[maxRetainedCheckpointsPerRepo:] {
		ref = strings.TrimSpace(ref)
		if strings.HasPrefix(ref, "refs/teamva-checkpoints/") {
			_, _ = runGitCmd(ctx, repoPath, nil, "update-ref", "-d", ref)
		}
	}
}

func (r *Runtime) GetRunCheckpoint(_ context.Context, runID string) (*nodeprotocol.RunCheckpointRecord, error) {
	raw, err := os.ReadFile(r.checkpointFilePath(runID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var record nodeprotocol.RunCheckpointRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, err
	}
	return &record, nil
}

func (r *Runtime) RollbackRunCheckpoint(
	ctx context.Context,
	req nodeprotocol.RollbackCheckpointRequest,
) (nodeprotocol.RollbackCheckpointResult, error) {
	record, err := r.GetRunCheckpoint(ctx, req.RunID)
	if err != nil {
		return nodeprotocol.RollbackCheckpointResult{}, err
	}
	if record == nil || len(record.Repos) == 0 {
		return nodeprotocol.RollbackCheckpointResult{}, codedError("checkpoint_not_found", "No checkpoint exists for this run")
	}
	if record.SharedDirty && !req.Force {
		return nodeprotocol.RollbackCheckpointResult{}, codedError("checkpoint_shared_dirty", "This checkpoint was captured while another agent was concurrently modifying the workspace")
	}
	r.gitOpsMu.Lock()
	defer r.gitOpsMu.Unlock()

	for _, repo := range record.Repos {
		if r.hasActiveWritablePath(repo.TargetPath) {
			return nodeprotocol.RollbackCheckpointResult{}, codedError("workspace_busy", "Stop active runs in this workspace before rolling back")
		}
	}

	backupID := fmt.Sprintf("pre-rollback-%s-%d", req.RunID, time.Now().Unix())
	backupRepos := make([]nodeprotocol.RunCheckpointRepo, 0, len(record.Repos))
	for _, repo := range record.Repos {
		if info, statErr := os.Stat(repo.TargetPath); statErr != nil || !info.IsDir() {
			return nodeprotocol.RollbackCheckpointResult{}, codedError("workspace_unavailable", "Target repository directory no longer exists")
		}
		if snap, sErr := snapshotRepoTree(ctx, backupID, repo.RepositoryID, repo.RepositoryName, repo.TargetPath, repo.MainRepoPath); sErr == nil {
			backupRepos = append(backupRepos, snap)
		}
	}
	if len(backupRepos) > 0 {
		backupRec := nodeprotocol.RunCheckpointRecord{
			RunID: backupID, IssueID: record.IssueID, ProjectID: record.ProjectID,
			WorktreeIsolated: record.WorktreeIsolated, Repos: backupRepos, CreatedAt: time.Now().UTC(),
		}
		cpPath := r.checkpointFilePath(backupID)
		if raw, mErr := json.Marshal(backupRec); mErr == nil {
			_ = os.WriteFile(cpPath, raw, 0o600)
		}
	}

	restored := 0
	for _, repo := range record.Repos {
		if err := restoreRepoToCheckpoint(ctx, repo); err != nil {
			return nodeprotocol.RollbackCheckpointResult{}, fmt.Errorf("restore %s: %w", repo.RepositoryName, err)
		}
		restored++
	}
	return nodeprotocol.RollbackCheckpointResult{
		RunID:         req.RunID,
		BackupRunID:   backupID,
		RestoredRepos: restored,
		RolledBackAt:  time.Now().UTC(),
	}, nil
}

func restoreRepoToCheckpoint(ctx context.Context, repo nodeprotocol.RunCheckpointRepo) error {
	// List files present in the checkpoint tree
	treeOut, err := runGitCmd(ctx, repo.TargetPath, nil, "ls-tree", "-r", "--name-only", "-z", repo.CommitSHA)
	if err != nil {
		return err
	}
	inCheckpoint := make(map[string]bool)
	for _, p := range strings.Split(treeOut, "\x00") {
		if p != "" {
			inCheckpoint[p] = true
		}
	}

	skippedSet := make(map[string]bool, len(repo.SkippedLargeFiles))
	for _, s := range repo.SkippedLargeFiles {
		if s != "" {
			skippedSet[filepath.ToSlash(s)] = true
		}
	}

	// Remove current tracked or untracked (non-ignored!) files that did NOT exist in the checkpoint
	trackedNow, err := runGitCmd(ctx, repo.TargetPath, nil, "ls-files", "-z")
	if err != nil {
		return err
	}
	untrackedNow, err := runGitCmd(ctx, repo.TargetPath, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	for _, listOut := range []string{trackedNow, untrackedNow} {
		for _, rel := range strings.Split(listOut, "\x00") {
			norm := filepath.ToSlash(rel)
			if rel == "" || inCheckpoint[rel] || inCheckpoint[norm] || skippedSet[norm] {
				continue
			}
			_ = os.Remove(filepath.Join(repo.TargetPath, filepath.FromSlash(rel)))
		}
	}

	// Materialize exact files from the checkpoint commit into working tree, then
	// reset index back to HEAD (or repo.HeadSHA if HEAD moved) so git status is accurate.
	if len(inCheckpoint) > 0 {
		if _, err := runGitCmd(ctx, repo.TargetPath, nil, "checkout", repo.CommitSHA, "--", "."); err != nil {
			return err
		}
	}
	if repo.HeadSHA != "" {
		if _, err := runGitCmd(ctx, repo.TargetPath, nil, "reset", "--mixed", repo.HeadSHA); err != nil {
			return err
		}
	} else {
		if _, err := runGitCmd(ctx, repo.TargetPath, nil, "read-tree", "--empty"); err != nil {
			return err
		}
	}
	return nil
}

var (
	ghAuthCacheMu   sync.Mutex
	ghAuthCachedAt  time.Time
	ghAuthCachedVal bool
)

const ghAuthCacheTTL = 60 * time.Second

func ghCLIAuthenticated(ctx context.Context, dir string) bool {
	if _, err := exec.LookPath("gh"); err != nil {
		return false
	}
	ghAuthCacheMu.Lock()
	if !ghAuthCachedAt.IsZero() && time.Since(ghAuthCachedAt) < ghAuthCacheTTL {
		val := ghAuthCachedVal
		ghAuthCacheMu.Unlock()
		return val
	}
	ghAuthCacheMu.Unlock()

	cmdCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "gh", "auth", "status")
	cmd.Dir = dir
	ok := cmd.Run() == nil

	if ctx.Err() == nil {
		ghAuthCacheMu.Lock()
		ghAuthCachedVal = ok
		ghAuthCachedAt = time.Now()
		ghAuthCacheMu.Unlock()
	}
	return ok
}

// ResolveIssueWorktreePaths returns canonicalMainRepoPath -> activeWorktreePath
// purely by reading on-disk .meta.json files without spawning any Git or gh
// subprocesses, keeping keystroke-driven #file search microsecond-fast.
func (r *Runtime) ResolveIssueWorktreePaths(issueID string) map[string]string {
	out := make(map[string]string)
	issueID = strings.TrimSpace(issueID)
	if issueID == "" {
		return out
	}
	base := filepath.Join(r.workspaceRoot, "worktrees", keyDirectorySegment(issueID))
	entries, err := os.ReadDir(base)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".meta.json") {
			continue
		}
		raw, rErr := os.ReadFile(filepath.Join(base, entry.Name()))
		if rErr != nil {
			continue
		}
		var meta issueWorktreeMeta
		if json.Unmarshal(raw, &meta) != nil || meta.MainRepoPath == "" || meta.WorktreePath == "" {
			continue
		}
		info, statErr := os.Stat(meta.WorktreePath)
		if statErr != nil || !info.IsDir() {
			continue
		}
		mainClean := filepath.Clean(meta.MainRepoPath)
		if evalMain, evalErr := filepath.EvalSymlinks(mainClean); evalErr == nil {
			mainClean = evalMain
		}
		out[mainClean] = meta.WorktreePath
	}
	return out
}

// ListIssueWorktreeSummaries returns lightweight branch & dirty summaries for
// every Issue ID in issueIDs that currently has an active physical Git worktree.
func (r *Runtime) ListIssueWorktreeSummaries(ctx context.Context, issueIDs []string) ([]nodeprotocol.IssueWorktreeSummary, error) {
	items := make([]nodeprotocol.IssueWorktreeSummary, 0)
	for _, rawID := range issueIDs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		issueID := strings.TrimSpace(rawID)
		if issueID == "" {
			continue
		}
		base := filepath.Join(r.workspaceRoot, "worktrees", keyDirectorySegment(issueID))
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		var summary nodeprotocol.IssueWorktreeSummary
		found := false
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !strings.HasSuffix(entry.Name(), ".meta.json") {
				continue
			}
			raw, rErr := os.ReadFile(filepath.Join(base, entry.Name()))
			if rErr != nil {
				continue
			}
			var meta issueWorktreeMeta
			if json.Unmarshal(raw, &meta) != nil || meta.WorktreePath == "" {
				continue
			}
			info, statErr := os.Stat(meta.WorktreePath)
			if statErr != nil || !info.IsDir() {
				continue
			}
			found = true
			summary.IssueID = issueID
			if summary.Branch == "" {
				branch, _ := runGitCmd(ctx, meta.WorktreePath, nil, "symbolic-ref", "--quiet", "--short", "HEAD")
				branch = strings.TrimSpace(branch)
				if branch == "" {
					branch = meta.Branch
				}
				summary.Branch = branch
				summary.BaseBranch = meta.BaseBranch
			}
			statusOut, _ := runGitCmd(ctx, meta.WorktreePath, nil, "status", "--porcelain")
			for _, line := range strings.Split(strings.TrimRight(statusOut, "\r\n"), "\n") {
				if strings.TrimSpace(line) != "" {
					summary.DirtyCount++
				}
			}
			if meta.BaseBranch != "" && meta.BaseBranch != "HEAD" && summary.Branch != "" {
				if revOut, revErr := runGitCmd(ctx, meta.WorktreePath, nil, "rev-list", "--count", localBranchRef(meta.BaseBranch)+".."+localBranchRef(summary.Branch)); revErr == nil {
					ahead, _ := strconv.Atoi(strings.TrimSpace(revOut))
					summary.AheadCount += ahead
				}
			}
		}
		if found {
			items = append(items, summary)
		}
	}
	return items, nil
}

func (r *Runtime) resolveTargetReposForGitOps(
	ctx context.Context,
	projectID, issueID string,
	worktreeMode bool,
	resources []nodeprotocol.GitResourceRequest,
) ([]projectWorkspaceRepository, error) {
	_, repos, err := r.resolveProjectWorkspaceRepositories(ctx, nodeprotocol.GitRepositoriesRequest{
		ProjectID: projectID,
		Resources: resources,
	})
	if err != nil {
		return nil, err
	}
	if worktreeMode && issueID != "" {
		r.gitOpsMu.Lock()
		for i := range repos {
			if meta, ok := r.loadIssueWorktreeMeta(issueID, repos[i].ID); ok {
				_, metaPath := r.issueWorktreePaths(issueID, meta.RepositoryID)
				wtRes, wtRepoID := r.approveAndBindIssueWorktreeLocked(ctx, projectID, meta, metaPath, repos[i].Name)
				repos[i].MainRepoPath = meta.MainRepoPath
				repos[i].Paths = []string{meta.WorktreePath}
				repos[i].RootDisplay = meta.WorktreePath
				repos[i].WorktreeBranch = meta.Branch
				repos[i].WorktreeResource = wtRes
				repos[i].WorktreeRepositoryID = wtRepoID
			}
		}
		r.gitOpsMu.Unlock()
	}
	return repos, nil
}

func (r *Runtime) GetGitWorktreeStatus(
	ctx context.Context,
	req nodeprotocol.GitWorktreeStatusRequest,
) (nodeprotocol.GitWorktreeStatusResult, error) {
	repos, err := r.resolveTargetReposForGitOps(ctx, req.ProjectID, req.IssueID, req.WorktreeMode, req.Resources)
	if err != nil {
		return nodeprotocol.GitWorktreeStatusResult{}, err
	}
	out := make([]nodeprotocol.GitWorktreeRepoStatus, 0, len(repos))
	var ghChecked, ghOK bool
	for _, repo := range repos {
		if len(repo.Paths) == 0 {
			continue
		}
		activePath := repo.Paths[0]
		mainPath := repo.MainRepoPath
		isolated := mainPath != "" && mainPath != activePath
		if mainPath == "" {
			mainPath = activePath
		}
		if !ghChecked {
			ghOK = ghCLIAuthenticated(ctx, activePath)
			ghChecked = true
		}
		branch, _ := runGitCmd(ctx, activePath, nil, "symbolic-ref", "--quiet", "--short", "HEAD")
		branch = strings.TrimSpace(branch)
		baseBranch := ""
		if isolated && req.IssueID != "" {
			if meta, ok := r.loadIssueWorktreeMeta(req.IssueID, repo.ID); ok {
				baseBranch = meta.BaseBranch
			}
		}
		statusOut, _ := runGitCmd(ctx, activePath, nil, "status", "--porcelain")
		dirty := 0
		for _, line := range strings.Split(strings.TrimRight(statusOut, "\r\n"), "\n") {
			if strings.TrimSpace(line) != "" {
				dirty++
			}
		}
		ahead := 0
		if baseBranch != "" && baseBranch != "HEAD" && branch != "" {
			revOut, revErr := runGitCmd(ctx, activePath, nil, "rev-list", "--count", localBranchRef(baseBranch)+".."+localBranchRef(branch))
			if revErr == nil {
				ahead, _ = strconv.Atoi(strings.TrimSpace(revOut))
			}
		}
		remoteOut, _ := runGitCmd(ctx, activePath, nil, "remote")
		hasRemote := strings.TrimSpace(remoteOut) != ""
		effectiveRepoID := repo.ID
		if isolated && repo.WorktreeRepositoryID != "" {
			effectiveRepoID = repo.WorktreeRepositoryID
		}
		out = append(out, nodeprotocol.GitWorktreeRepoStatus{
			RepositoryID:     effectiveRepoID,
			RepositoryName:   repo.Name,
			ActivePath:       activePath,
			MainRepoPath:     mainPath,
			WorktreeIsolated: isolated,
			WorktreePending:  req.WorktreeMode && req.IssueID != "" && !isolated,
			Branch:           branch,
			BaseBranch:       baseBranch,
			DirtyCount:       dirty,
			AheadCount:       ahead,
			HasRemote:        hasRemote,
			GHAvailable:      ghOK,
		})
	}
	return nodeprotocol.GitWorktreeStatusResult{Repositories: out}, nil
}

func (r *Runtime) CommitGitChanges(
	ctx context.Context,
	req nodeprotocol.GitCommitRequest,
) (nodeprotocol.GitCommitResult, error) {
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		return nodeprotocol.GitCommitResult{}, codedError("invalid_argument", "Commit message is required")
	}
	repos, err := r.resolveTargetReposForGitOps(ctx, req.ProjectID, req.IssueID, req.WorktreeMode, req.Resources)
	if err != nil {
		return nodeprotocol.GitCommitResult{}, err
	}
	target, ok := findRepoByID(repos, req.RepositoryID)
	if !ok || len(target.Paths) == 0 {
		return nodeprotocol.GitCommitResult{}, codedError("repository_not_found", "Repository not found")
	}
	activePath := target.Paths[0]

	r.gitOpsMu.Lock()
	defer r.gitOpsMu.Unlock()

	if r.hasActiveWritablePath(activePath) {
		return nodeprotocol.GitCommitResult{}, codedError("workspace_busy", "Stop active runs before committing")
	}

	realIdxPath := resolveGitIndexPath(ctx, activePath)
	var origIndex []byte
	var hadOrigIndex bool
	if realIdxPath != "" {
		if rawIdx, readErr := os.ReadFile(realIdxPath); readErr == nil {
			origIndex = rawIdx
			hadOrigIndex = true
		}
	}
	restoreIndex := func() {
		if realIdxPath == "" {
			return
		}
		if hadOrigIndex {
			_ = os.WriteFile(realIdxPath, origIndex, 0o600)
		} else {
			_ = os.Remove(realIdxPath)
		}
	}

	if _, err := runGitCmd(ctx, activePath, nil, "add", "-A"); err != nil {
		restoreIndex()
		return nodeprotocol.GitCommitResult{}, err
	}
	statusOut, _ := runGitCmd(ctx, activePath, nil, "status", "--porcelain")
	if strings.TrimSpace(statusOut) == "" {
		restoreIndex()
		return nodeprotocol.GitCommitResult{}, codedError("nothing_to_commit", "Working tree has no changes to commit")
	}
	if _, err := runGitCmd(ctx, activePath, nil, "commit", "-m", msg); err != nil {
		restoreIndex()
		return nodeprotocol.GitCommitResult{}, err
	}
	sha, _ := runGitCmd(ctx, activePath, nil, "rev-parse", "HEAD")
	branch, _ := runGitCmd(ctx, activePath, nil, "symbolic-ref", "--quiet", "--short", "HEAD")
	return nodeprotocol.GitCommitResult{
		RepositoryID: target.ID,
		Branch:       strings.TrimSpace(branch),
		CommitSHA:    strings.TrimSpace(sha),
	}, nil
}

func (r *Runtime) MergeIssueWorktree(
	ctx context.Context,
	req nodeprotocol.GitMergeWorktreeRequest,
) (nodeprotocol.GitMergeWorktreeResult, error) {
	if strings.TrimSpace(req.IssueID) == "" {
		return nodeprotocol.GitMergeWorktreeResult{}, codedError("invalid_argument", "Issue ID is required")
	}
	r.gitOpsMu.Lock()
	defer r.gitOpsMu.Unlock()

	meta, ok := r.loadIssueWorktreeMeta(req.IssueID, req.RepositoryID)
	if !ok {
		return nodeprotocol.GitMergeWorktreeResult{}, codedError("worktree_not_found", "No isolated worktree exists for this issue and repository")
	}
	if r.hasActiveWritablePath(meta.WorktreePath) || r.hasActiveWritablePath(meta.MainRepoPath) {
		return nodeprotocol.GitMergeWorktreeResult{}, codedError("workspace_busy", "Stop active runs before merging")
	}

	wtDirty, err := runGitCmd(ctx, meta.WorktreePath, nil, "status", "--porcelain")
	if err != nil {
		return nodeprotocol.GitMergeWorktreeResult{}, fmt.Errorf("check worktree status: %w", err)
	}
	if strings.TrimSpace(wtDirty) != "" {
		return nodeprotocol.GitMergeWorktreeResult{}, codedError("worktree_dirty", "Commit or discard uncommitted changes in the issue worktree before merging")
	}
	mainDirty, err := runGitCmd(ctx, meta.MainRepoPath, nil, "status", "--porcelain")
	if err != nil {
		return nodeprotocol.GitMergeWorktreeResult{}, fmt.Errorf("check main repository status: %w", err)
	}
	if strings.TrimSpace(mainDirty) != "" {
		return nodeprotocol.GitMergeWorktreeResult{}, codedError("main_repo_dirty", "Main repository has uncommitted changes; commit or stash them before merging")
	}
	if meta.BaseBranch != "" && meta.BaseBranch != "HEAD" {
		if err := validateBranchName(meta.BaseBranch); err != nil {
			return nodeprotocol.GitMergeWorktreeResult{}, codedError("invalid_argument", err.Error())
		}
		curMain, _ := runGitCmd(ctx, meta.MainRepoPath, nil, "symbolic-ref", "--quiet", "--short", "HEAD")
		if strings.TrimSpace(curMain) != meta.BaseBranch {
			if _, err := runGitCmd(ctx, meta.MainRepoPath, nil, "checkout", meta.BaseBranch); err != nil {
				return nodeprotocol.GitMergeWorktreeResult{}, err
			}
		}
	}
	if err := validateBranchName(meta.Branch); err != nil {
		return nodeprotocol.GitMergeWorktreeResult{}, codedError("invalid_argument", err.Error())
	}
	if _, err := runGitCmd(ctx, meta.MainRepoPath, nil, "merge", "--no-edit", localBranchRef(meta.Branch)); err != nil {
		abortCtx, abortCancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, _ = runGitCmd(abortCtx, meta.MainRepoPath, nil, "merge", "--abort")
		abortCancel()
		return nodeprotocol.GitMergeWorktreeResult{}, err
	}
	mergedSHA, _ := runGitCmd(ctx, meta.MainRepoPath, nil, "rev-parse", "HEAD")
	cleaned := false
	if req.Cleanup {
		if _, err := runGitCmd(ctx, meta.MainRepoPath, nil, "worktree", "remove", meta.WorktreePath); err == nil {
			_, metaPath := r.issueWorktreePaths(req.IssueID, meta.RepositoryID)
			_ = os.Remove(metaPath)
			cleaned = true
		}
	}
	return nodeprotocol.GitMergeWorktreeResult{
		RepositoryID: req.RepositoryID,
		BaseBranch:   meta.BaseBranch,
		SourceBranch: meta.Branch,
		MergedSHA:    strings.TrimSpace(mergedSHA),
		CleanedUp:    cleaned,
	}, nil
}

func (r *Runtime) CleanupIssueWorktrees(ctx context.Context, issueID string) error {
	if strings.TrimSpace(issueID) == "" {
		return nil
	}
	r.gitOpsMu.Lock()
	defer r.gitOpsMu.Unlock()

	base := filepath.Join(r.workspaceRoot, "worktrees", keyDirectorySegment(issueID))
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".meta.json") {
			continue
		}
		metaFile := filepath.Join(base, entry.Name())
		raw, rErr := os.ReadFile(metaFile)
		if rErr != nil {
			continue
		}
		var meta issueWorktreeMeta
		if json.Unmarshal(raw, &meta) != nil {
			continue
		}
		if r.hasActiveWritablePath(meta.WorktreePath) {
			continue
		}
		dirty, dErr := runGitCmd(ctx, meta.WorktreePath, nil, "status", "--porcelain")
		if dErr != nil || strings.TrimSpace(dirty) != "" {
			continue
		}
		// Only auto-remove if zero unmerged commits relative to base branch or main HEAD
		if meta.BaseBranch != "" && meta.BaseBranch != "HEAD" {
			aheadOut, aErr := runGitCmd(ctx, meta.WorktreePath, nil, "rev-list", "--count", localBranchRef(meta.BaseBranch)+".."+localBranchRef(meta.Branch))
			if aErr != nil || strings.TrimSpace(aheadOut) != "0" {
				continue
			}
		} else {
			wtHeadOut, hErr := runGitCmd(ctx, meta.WorktreePath, nil, "rev-parse", "--verify", "HEAD")
			wtHead := strings.TrimSpace(wtHeadOut)
			if hErr != nil || wtHead == "" {
				continue
			}
			if _, ancErr := runGitCmd(ctx, meta.MainRepoPath, nil, "merge-base", "--is-ancestor", wtHead, "HEAD"); ancErr != nil {
				continue
			}
		}
		if _, err := runGitCmd(ctx, meta.MainRepoPath, nil, "worktree", "remove", meta.WorktreePath); err == nil {
			_ = os.Remove(metaFile)
		}
	}
	return nil
}

func (r *Runtime) CreateGitPullRequest(
	ctx context.Context,
	req nodeprotocol.GitCreatePRRequest,
) (nodeprotocol.GitCreatePRResult, error) {
	repos, err := r.resolveTargetReposForGitOps(ctx, req.ProjectID, req.IssueID, req.WorktreeMode, req.Resources)
	if err != nil {
		return nodeprotocol.GitCreatePRResult{}, err
	}
	target, ok := findRepoByID(repos, req.RepositoryID)
	if !ok || len(target.Paths) == 0 {
		return nodeprotocol.GitCreatePRResult{}, codedError("repository_not_found", "Repository not found")
	}
	activePath := target.Paths[0]

	// Hold gitOpsMu only while inspecting local git/worktree state; release it
	// before network git push and gh pr create calls so local ops are not blocked.
	r.gitOpsMu.Lock()
	if r.hasActiveWritablePath(activePath) {
		r.gitOpsMu.Unlock()
		return nodeprotocol.GitCreatePRResult{}, codedError("workspace_busy", "Stop active runs before creating a pull request")
	}

	branch, _ := runGitCmd(ctx, activePath, nil, "symbolic-ref", "--quiet", "--short", "HEAD")
	branch = strings.TrimSpace(branch)
	if branch == "" {
		r.gitOpsMu.Unlock()
		return nodeprotocol.GitCreatePRResult{}, codedError("detached_head", "Cannot push or open a PR from a detached HEAD")
	}
	baseBranch := ""
	if req.WorktreeMode && req.IssueID != "" {
		if meta, mOK := r.loadIssueWorktreeMeta(req.IssueID, target.ID); mOK && meta.BaseBranch != "HEAD" {
			baseBranch = meta.BaseBranch
		}
	}
	r.gitOpsMu.Unlock()

	if err := validateBranchName(branch); err != nil {
		return nodeprotocol.GitCreatePRResult{}, codedError("invalid_argument", err.Error())
	}
	if _, err := runGitCmd(ctx, activePath, nil, "push", "-u", "origin", localBranchRef(branch)); err != nil {
		return nodeprotocol.GitCreatePRResult{}, err
	}

	if ghCLIAuthenticated(ctx, activePath) {
		args := []string{"pr", "create", "--head", branch}
		if baseBranch != "" {
			args = append(args, "--base", baseBranch)
		}
		title := strings.TrimSpace(req.Title)
		if title == "" {
			title = branch
		}
		args = append(args, "--title", title, "--body", req.Body)
		cmdCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cmdCtx, "gh", args...)
		cmd.Dir = activePath
		out, ghErr := cmd.CombinedOutput()
		if ghErr == nil {
			urlStr := extractFirstURL(string(out))
			if urlStr != "" {
				return nodeprotocol.GitCreatePRResult{
					RepositoryID: target.ID,
					Branch:       branch,
					BaseBranch:   baseBranch,
					URL:          urlStr,
					CreatedViaGH: true,
				}, nil
			}
		}
	}

	remoteURL, _ := runGitCmd(ctx, activePath, nil, "remote", "get-url", "origin")
	compareURL := buildComparePRURL(strings.TrimSpace(remoteURL), baseBranch, branch)
	if compareURL == "" {
		return nodeprotocol.GitCreatePRResult{}, codedError("pr_url_unavailable", "Branch pushed to origin, but unable to determine a web PR URL automatically")
	}
	return nodeprotocol.GitCreatePRResult{
		RepositoryID: target.ID,
		Branch:       branch,
		BaseBranch:   baseBranch,
		URL:          compareURL,
		CreatedViaGH: false,
	}, nil
}

func findRepoByID(repos []projectWorkspaceRepository, repoID string) (projectWorkspaceRepository, bool) {
	if len(repos) == 0 {
		return projectWorkspaceRepository{}, false
	}
	if strings.TrimSpace(repoID) == "" {
		return repos[0], true
	}
	sorted := append([]projectWorkspaceRepository(nil), repos...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	for _, r := range sorted {
		if r.ID == repoID || (r.WorktreeRepositoryID != "" && r.WorktreeRepositoryID == repoID) {
			return r, true
		}
	}
	return projectWorkspaceRepository{}, false
}

func extractFirstURL(text string) string {
	for _, field := range strings.Fields(text) {
		if strings.HasPrefix(field, "https://") || strings.HasPrefix(field, "http://") {
			return field
		}
	}
	return ""
}

func buildComparePRURL(remoteURL, baseBranch, headBranch string) string {
	raw := strings.TrimSpace(remoteURL)
	if raw == "" || strings.TrimSpace(headBranch) == "" {
		return ""
	}
	var baseWebURL string
	switch {
	case strings.HasPrefix(raw, "ssh://"):
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Hostname() == "" {
			return ""
		}
		repoPath := strings.TrimSuffix(strings.Trim(parsed.Path, "/"), ".git")
		if repoPath == "" {
			return ""
		}
		baseWebURL = "https://" + parsed.Hostname() + "/" + repoPath
	case strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://"):
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Host == "" {
			return ""
		}
		repoPath := strings.TrimSuffix(strings.Trim(parsed.Path, "/"), ".git")
		if repoPath == "" {
			return ""
		}
		baseWebURL = parsed.Scheme + "://" + parsed.Host + "/" + repoPath
	case !strings.Contains(raw, "://") && strings.Contains(raw, ":"):
		// SCP-like SSH syntax: [user@]host:owner/repo[.git]
		hostAndPath := raw
		if at := strings.IndexByte(hostAndPath, '@'); at >= 0 {
			hostAndPath = hostAndPath[at+1:]
		}
		host, repoPath, ok := strings.Cut(hostAndPath, ":")
		repoPath = strings.TrimSuffix(strings.Trim(repoPath, "/"), ".git")
		if !ok || host == "" || strings.Contains(host, "/") || repoPath == "" {
			return ""
		}
		baseWebURL = "https://" + host + "/" + repoPath
	default:
		return ""
	}

	if strings.Contains(strings.ToLower(baseWebURL), "gitlab") {
		target := baseWebURL + "/-/merge_requests/new?merge_request[source_branch]=" + url.QueryEscape(headBranch)
		if baseBranch != "" {
			target += "&merge_request[target_branch]=" + url.QueryEscape(baseBranch)
		}
		return target
	}
	if baseBranch != "" {
		return baseWebURL + "/compare/" + url.PathEscape(baseBranch) + "..." + url.PathEscape(headBranch) + "?expand=1"
	}
	return baseWebURL + "/compare/" + url.PathEscape(headBranch) + "?expand=1"
}
