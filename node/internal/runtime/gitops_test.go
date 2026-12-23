package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teamva-ai/teamva/node/internal/localstore"
	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
)

func TestIssueWorktreeCheckpointRollbackCommitAndMerge(t *testing.T) {
	ctx := t.Context()
	store, err := localstore.Open(ctx, filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	mainRepo := t.TempDir()
	initRuntimeGitRepository(t, mainRepo)
	if err := os.WriteFile(filepath.Join(mainRepo, ".gitignore"), []byte("ignored.log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainRepo, "app.txt"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGitCmd(ctx, mainRepo, nil, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := runGitCmd(ctx, mainRepo, nil, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "init v1"); err != nil {
		t.Fatal(err)
	}

	engine := New("cmp_wt", store, nil, t.TempDir(), nil)
	defer engine.Close()
	resources := []nodeprotocol.GitResourceRequest{{ResourceID: "res_1", Name: "Repo", Path: mainRepo}}
	approveRuntimeGitResources(t, engine, resources)

	_, repos, err := engine.resolveProjectWorkspaceRepositories(ctx, nodeprotocol.GitRepositoriesRequest{
		ProjectID: "proj_1", Resources: resources,
	})
	if err != nil || len(repos) != 1 {
		t.Fatalf("resolve repos failed: len=%d err=%v", len(repos), err)
	}

	// 1. Create isolated Issue worktree
	isolated, err := engine.ensureIssueWorktrees(ctx, "proj_1", "iss_abc1234567", repos)
	if err != nil || len(isolated) != 1 {
		t.Fatalf("ensureIssueWorktrees failed: %v", err)
	}
	wtPath := isolated[0].Paths[0]
	if wtPath == mainRepo {
		t.Fatal("expected distinct worktree directory")
	}
	if isolated[0].WorktreeRepositoryID == "" || isolated[0].WorktreeResource.Path == "" {
		t.Fatalf("expected approved worktree gitread binding, got %+v", isolated[0])
	}

	// Verify ResolveIssueGitResources remaps project gitread queries to the isolated Issue worktree!
	mappedResources, err := engine.ResolveIssueGitResources(ctx, "proj_1", "iss_abc1234567", resources)
	if err != nil || len(mappedResources) != 1 || mappedResources[0].ResourceID != isolated[0].WorktreeResource.ResourceID {
		t.Fatalf("ResolveIssueGitResources failed: got=%+v err=%v", mappedResources, err)
	}

	// Verify captureRunGitSnapshots captures diffs from the isolated Issue worktree!
	snapReader, _ := engine.gitReadService()
	snapPayload := nodeprotocol.StartRunPayload{
		RunID: "run_snap_wt", ProjectID: "proj_1", GitResources: mappedResources,
	}
	wtSnapRepo := isolated[0]
	wtSnapRepo.ID = isolated[0].WorktreeRepositoryID
	engine.captureRunGitSnapshots(snapReader, ctx, snapPayload, []projectWorkspaceRepository{wtSnapRepo}, "start", 5*time.Second)
	_ = os.WriteFile(filepath.Join(wtPath, "app.txt"), []byte("wt-diff-visible\n"), 0o600)
	engine.captureRunGitSnapshots(snapReader, ctx, snapPayload, []projectWorkspaceRepository{wtSnapRepo}, "end", 5*time.Second)
	snaps, err := engine.GetRunGitSnapshots(ctx, "run_snap_wt")
	if err != nil || len(snaps) != 2 {
		t.Fatalf("expected 2 worktree snapshots, got len=%d err=%v", len(snaps), err)
	}
	foundWorktreePatch := false
	for _, area := range snaps[1].Areas {
		if strings.Contains(area.Patch, "wt-diff-visible") {
			foundWorktreePatch = true
		}
	}
	if !foundWorktreePatch {
		t.Fatalf("expected isolated worktree diff in end snapshot, got %+v", snaps[1])
	}
	// Restore app.txt to v1 before checkpoint test below
	_ = os.WriteFile(filepath.Join(wtPath, "app.txt"), []byte("v1\n"), 0o600)

	// Write an ignored file and an untracked pre-run file in worktree
	_ = os.WriteFile(filepath.Join(wtPath, "ignored.log"), []byte("keep-ignored\n"), 0o600)
	_ = os.WriteFile(filepath.Join(wtPath, "pre_untracked.txt"), []byte("before-run\n"), 0o600)

	// 2. Capture clean pre-run checkpoint
	engine.captureRunCheckpoint(ctx, "run_1", "iss_abc1234567", "proj_1", true, false, isolated)
	cp, err := engine.GetRunCheckpoint(ctx, "run_1")
	if err != nil || cp == nil || len(cp.Repos) != 1 {
		t.Fatalf("expected checkpoint record, got %+v err=%v", cp, err)
	}

	// Simulate Agent mutating tracked file and adding a bad new file inside the worktree
	_ = os.WriteFile(filepath.Join(wtPath, "app.txt"), []byte("broken-by-agent\n"), 0o600)
	_ = os.WriteFile(filepath.Join(wtPath, "bad_agent_file.txt"), []byte("oops\n"), 0o600)

	// Main repo must remain completely untouched ("v1\n")!
	mainBytes, _ := os.ReadFile(filepath.Join(mainRepo, "app.txt"))
	if string(mainBytes) != "v1\n" {
		t.Fatalf("main repo was polluted by worktree edit: %q", string(mainBytes))
	}

	// 3. Rollback to pre-run checkpoint
	rbRes, err := engine.RollbackRunCheckpoint(ctx, nodeprotocol.RollbackCheckpointRequest{RunID: "run_1"})
	if err != nil || rbRes.RestoredRepos != 1 {
		t.Fatalf("RollbackRunCheckpoint failed: %+v err=%v", rbRes, err)
	}
	wtBytes, _ := os.ReadFile(filepath.Join(wtPath, "app.txt"))
	if string(wtBytes) != "v1\n" {
		t.Fatalf("expected app.txt restored to v1, got %q", string(wtBytes))
	}
	if _, err := os.Stat(filepath.Join(wtPath, "bad_agent_file.txt")); !os.IsNotExist(err) {
		t.Fatal("expected bad_agent_file.txt created after checkpoint to be removed")
	}
	if preBytes, _ := os.ReadFile(filepath.Join(wtPath, "pre_untracked.txt")); string(preBytes) != "before-run\n" {
		t.Fatalf("expected pre-existing untracked file preserved, got %q", string(preBytes))
	}
	if ignBytes, _ := os.ReadFile(filepath.Join(wtPath, "ignored.log")); string(ignBytes) != "keep-ignored\n" {
		t.Fatalf("expected .gitignored file preserved across rollback, got %q", string(ignBytes))
	}

	// 4. Shared-dirty concurrent protection refuses unforced rollback
	engine.captureRunCheckpoint(ctx, "run_dirty", "iss_abc1234567", "proj_1", true, true, isolated)
	if _, err := engine.RollbackRunCheckpoint(ctx, nodeprotocol.RollbackCheckpointRequest{RunID: "run_dirty", Force: false}); err == nil || !strings.Contains(err.Error(), "checkpoint_shared_dirty") {
		t.Fatalf("expected shared_dirty refusal, got %v", err)
	}

	// 5. Make good edit in worktree -> Commit -> Merge back into main base branch
	_ = os.Remove(filepath.Join(wtPath, "pre_untracked.txt"))
	_ = os.WriteFile(filepath.Join(wtPath, "app.txt"), []byte("v2-clean-feature\n"), 0o600)
	_, _ = runGitCmd(ctx, wtPath, nil, "config", "user.name", "Test")
	_, _ = runGitCmd(ctx, wtPath, nil, "config", "user.email", "test@example.com")

	commitRes, err := engine.CommitGitChanges(ctx, nodeprotocol.GitCommitRequest{
		ProjectID: "proj_1", IssueID: "iss_abc1234567", WorktreeMode: true,
		RepositoryID: repos[0].ID, Message: "feat: ship v2", Resources: resources,
	})
	if err != nil || commitRes.CommitSHA == "" {
		t.Fatalf("CommitGitChanges failed: %+v err=%v", commitRes, err)
	}

	mergeRes, err := engine.MergeIssueWorktree(ctx, nodeprotocol.GitMergeWorktreeRequest{
		ProjectID: "proj_1", IssueID: "iss_abc1234567", RepositoryID: repos[0].ID,
		Cleanup: true, Resources: resources,
	})
	if err != nil || !mergeRes.CleanedUp {
		t.Fatalf("MergeIssueWorktree failed: %+v err=%v", mergeRes, err)
	}
	mergedMain, _ := os.ReadFile(filepath.Join(mainRepo, "app.txt"))
	if string(mergedMain) != "v2-clean-feature\n" {
		t.Fatalf("expected main repo updated to v2 after merge, got %q", string(mergedMain))
	}
}

func TestCheckpointPreservesStagedNewFilesUnbornHeadAndLargeSkippedFiles(t *testing.T) {
	ctx := t.Context()
	store, err := localstore.Open(ctx, filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := New("cmp_cp", store, nil, t.TempDir(), nil)
	defer engine.Close()

	// 1. Unborn HEAD repository with a staged new file
	unbornRepo := t.TempDir()
	initRuntimeGitRepository(t, unbornRepo)
	if err := os.WriteFile(filepath.Join(unbornRepo, "staged_unborn.go"), []byte("package unborn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runGitCmd(ctx, unbornRepo, nil, "add", "staged_unborn.go"); err != nil {
		t.Fatal(err)
	}
	unbornList := []projectWorkspaceRepository{{ID: "repo_unborn", Name: "Unborn", Paths: []string{unbornRepo}}}
	engine.captureRunCheckpoint(ctx, "run_unborn", "iss_u", "proj_u", false, false, unbornList)
	_ = os.WriteFile(filepath.Join(unbornRepo, "staged_unborn.go"), []byte("package corrupted\n"), 0o600)
	_ = os.WriteFile(filepath.Join(unbornRepo, "agent_junk.txt"), []byte("junk\n"), 0o600)
	if _, err := engine.RollbackRunCheckpoint(ctx, nodeprotocol.RollbackCheckpointRequest{RunID: "run_unborn"}); err != nil {
		t.Fatalf("unborn rollback failed: %v", err)
	}
	gotUnborn, err := os.ReadFile(filepath.Join(unbornRepo, "staged_unborn.go"))
	if err != nil || string(gotUnborn) != "package unborn\n" {
		t.Fatalf("unborn staged file lost or corrupted: %q err=%v", string(gotUnborn), err)
	}
	if _, err := os.Stat(filepath.Join(unbornRepo, "agent_junk.txt")); !os.IsNotExist(err) {
		t.Fatal("expected agent_junk.txt removed on unborn rollback")
	}

	// 2. Born HEAD repository with user-staged new file AND >10 MiB untracked file
	bornRepo := t.TempDir()
	initRuntimeGitRepository(t, bornRepo)
	_ = os.WriteFile(filepath.Join(bornRepo, "base.txt"), []byte("base\n"), 0o600)
	_, _ = runGitCmd(ctx, bornRepo, nil, "add", "base.txt")
	_, _ = runGitCmd(ctx, bornRepo, nil, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "base")

	_ = os.WriteFile(filepath.Join(bornRepo, "newfile.go"), []byte("package staged\n"), 0o600)
	if _, err := runGitCmd(ctx, bornRepo, nil, "add", "newfile.go"); err != nil {
		t.Fatal(err)
	}
	largePath := filepath.Join(bornRepo, "large.bin")
	largeFile, err := os.OpenFile(largePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := largeFile.Truncate(maxCheckpointUntrackedFileBytes + 4096); err != nil {
		_ = largeFile.Close()
		t.Fatal(err)
	}
	_ = largeFile.Close()

	bornList := []projectWorkspaceRepository{{ID: "repo_born", Name: "Born", Paths: []string{bornRepo}}}
	engine.captureRunCheckpoint(ctx, "run_born", "iss_b", "proj_b", false, false, bornList)
	cp, err := engine.GetRunCheckpoint(ctx, "run_born")
	if err != nil || cp == nil || len(cp.Repos) != 1 || len(cp.Repos[0].SkippedLargeFiles) != 1 {
		t.Fatalf("expected SkippedLargeFiles=[large.bin], got %+v err=%v", cp, err)
	}

	// Mutate staged newfile.go and add agent untracked file
	_ = os.WriteFile(filepath.Join(bornRepo, "newfile.go"), []byte("package overwritten\n"), 0o600)
	_ = os.WriteFile(filepath.Join(bornRepo, "agent_extra.txt"), []byte("remove-me\n"), 0o600)

	if _, err := engine.RollbackRunCheckpoint(ctx, nodeprotocol.RollbackCheckpointRequest{RunID: "run_born"}); err != nil {
		t.Fatalf("born rollback failed: %v", err)
	}
	gotNewFile, err := os.ReadFile(filepath.Join(bornRepo, "newfile.go"))
	if err != nil || string(gotNewFile) != "package staged\n" {
		t.Fatalf("user-staged newfile.go lost or corrupted: %q err=%v", string(gotNewFile), err)
	}
	if info, err := os.Stat(largePath); err != nil || info.Size() != maxCheckpointUntrackedFileBytes+4096 {
		t.Fatalf("pre-existing >10MiB untracked file was deleted or truncated: info=%+v err=%v", info, err)
	}
	if _, err := os.Stat(filepath.Join(bornRepo, "agent_extra.txt")); !os.IsNotExist(err) {
		t.Fatal("expected agent_extra.txt removed on rollback")
	}
}

func TestWorktreeSlugUniquenessRecreateMergeAbortIndexRestoreDetachedCleanupAndPRURL(t *testing.T) {
	ctx := t.Context()

	// Bug #15: ULIDs sharing same 10-char timestamp prefix & non-ASCII IDs never collide
	slugA := shortIssueSlug("iss_01J0000000AAAAAAAAAAAAAAAA")
	slugB := shortIssueSlug("iss_01J0000000BBBBBBBBBBBBBBBB")
	if slugA == slugB {
		t.Fatalf("same-millisecond ULID issue IDs collided: %q", slugA)
	}
	if shortIssueSlug("任务一") == shortIssueSlug("任务二") {
		t.Fatal("non-ASCII issue IDs collided")
	}

	// Bug #20: ssh:// remotes and URL escaping in buildComparePRURL
	gotGH := buildComparePRURL("ssh://git@github.com:22/owner/repo.git", "release/1.0", "feat/a#1?x")
	wantGH := "https://github.com/owner/repo/compare/release%2F1.0...feat%2Fa%231%3Fx?expand=1"
	if gotGH != wantGH {
		t.Fatalf("buildComparePRURL ssh GitHub = %q, want %q", gotGH, wantGH)
	}
	gotGL := buildComparePRURL("ssh://git@gitlab.example.com/team/app.git", "main", "feat/space branch#2")
	wantGL := "https://gitlab.example.com/team/app/-/merge_requests/new?merge_request[source_branch]=feat%2Fspace+branch%232&merge_request[target_branch]=main"
	if gotGL != wantGL {
		t.Fatalf("buildComparePRURL ssh GitLab = %q, want %q", gotGL, wantGL)
	}

	store, err := localstore.Open(ctx, filepath.Join(t.TempDir(), "runtime.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	engine := New("cmp_git_bugs", store, nil, t.TempDir(), nil)
	defer engine.Close()

	mainRepo := t.TempDir()
	initRuntimeGitRepository(t, mainRepo)
	_ = os.WriteFile(filepath.Join(mainRepo, "file.txt"), []byte("line1\n"), 0o600)
	_, _ = runGitCmd(ctx, mainRepo, nil, "add", "file.txt")
	_, _ = runGitCmd(ctx, mainRepo, nil, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "c1")

	resources := []nodeprotocol.GitResourceRequest{{ResourceID: "res_bugs", Name: "Repo", Path: mainRepo}}
	approveRuntimeGitResources(t, engine, resources)
	_, repos, err := engine.resolveProjectWorkspaceRepositories(ctx, nodeprotocol.GitRepositoriesRequest{
		ProjectID: "proj_bugs", Resources: resources,
	})
	if err != nil || len(repos) != 1 {
		t.Fatalf("resolve repos: %v", err)
	}

	// Bug #15 part 2: Recreating missing worktree dir preserves existing commits on branch
	issueID := "iss_01J0000000RECREATE01"
	isolated, err := engine.ensureIssueWorktrees(ctx, "proj_bugs", issueID, repos)
	if err != nil {
		t.Fatal(err)
	}
	wtPath := isolated[0].Paths[0]
	_ = os.WriteFile(filepath.Join(wtPath, "file.txt"), []byte("worktree-commit\n"), 0o600)
	_, _ = runGitCmd(ctx, wtPath, nil, "add", "file.txt")
	_, _ = runGitCmd(ctx, wtPath, nil, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "wt commit")
	wtCommitSHA, _ := runGitCmd(ctx, wtPath, nil, "rev-parse", "HEAD")

	if err := os.RemoveAll(wtPath); err != nil {
		t.Fatal(err)
	}
	reattached, err := engine.ensureIssueWorktrees(ctx, "proj_bugs", issueID, repos)
	if err != nil {
		t.Fatalf("reattach worktree failed: %v", err)
	}
	afterSHA, _ := runGitCmd(ctx, reattached[0].Paths[0], nil, "rev-parse", "HEAD")
	if strings.TrimSpace(afterSHA) != strings.TrimSpace(wtCommitSHA) {
		t.Fatalf("recreated worktree wiped existing branch commit: got %q, want %q", afterSHA, wtCommitSHA)
	}

	// Bug #16: Merge conflict aborts cleanly so mainRepo has no leftover MERGE_HEAD
	_ = os.WriteFile(filepath.Join(mainRepo, "file.txt"), []byte("conflicting-main-commit\n"), 0o600)
	_, _ = runGitCmd(ctx, mainRepo, nil, "add", "file.txt")
	_, _ = runGitCmd(ctx, mainRepo, nil, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "main conflict")

	_, mergeErr := engine.MergeIssueWorktree(ctx, nodeprotocol.GitMergeWorktreeRequest{
		ProjectID: "proj_bugs", IssueID: issueID, RepositoryID: repos[0].ID, Resources: resources,
	})
	if mergeErr == nil {
		t.Fatal("expected merge conflict error")
	}
	if _, mHeadErr := runGitCmd(ctx, mainRepo, nil, "rev-parse", "--verify", "--quiet", "MERGE_HEAD"); mHeadErr == nil {
		t.Fatal("MergeIssueWorktree left main repo in dirty MERGE_HEAD state after conflict")
	}
	mainStatus, _ := runGitCmd(ctx, mainRepo, nil, "status", "--porcelain")
	if strings.TrimSpace(mainStatus) != "" {
		t.Fatalf("expected clean main repo after aborted conflict merge, got %q", mainStatus)
	}

	// Bug #17: CreateGitPullRequest checks hasActiveWritablePath, and failed CommitGitChanges restores original index
	_, release := engine.beginWritablePaths("active_run", []string{mainRepo})
	_, prErr := engine.CreateGitPullRequest(ctx, nodeprotocol.GitCreatePRRequest{
		ProjectID: "proj_bugs", RepositoryID: repos[0].ID, Resources: resources,
	})
	release()
	if prErr == nil || !strings.Contains(prErr.Error(), "workspace_busy") {
		t.Fatalf("expected CreateGitPullRequest workspace_busy during active run, got %v", prErr)
	}

	_ = os.WriteFile(filepath.Join(mainRepo, "unstaged.txt"), []byte("keep-unstaged\n"), 0o600)
	hooksDir := filepath.Join(mainRepo, ".git", "hooks")
	_ = os.MkdirAll(hooksDir, 0o700)
	hookFile := filepath.Join(hooksDir, "pre-commit")
	_ = os.WriteFile(hookFile, []byte("#!/bin/sh\nexit 1\n"), 0o700)
	_, commitErr := engine.CommitGitChanges(ctx, nodeprotocol.GitCommitRequest{
		ProjectID: "proj_bugs", RepositoryID: repos[0].ID, Message: "must fail hook", Resources: resources,
	})
	_ = os.Remove(hookFile)
	if commitErr == nil {
		t.Fatal("expected pre-commit hook failure")
	}
	cachedAfterFail, _ := runGitCmd(ctx, mainRepo, nil, "diff", "--cached", "--name-only")
	if strings.TrimSpace(cachedAfterFail) != "" {
		t.Fatalf("failed CommitGitChanges polluted user index with staged files: %q", cachedAfterFail)
	}
	_ = os.Remove(filepath.Join(mainRepo, "unstaged.txt"))

	// Bug #19: Detached HEAD worktree with unmerged commit is NOT deleted by CleanupIssueWorktrees
	mainHeadSHA, _ := runGitCmd(ctx, mainRepo, nil, "rev-parse", "HEAD")
	_, _ = runGitCmd(ctx, mainRepo, nil, "checkout", "--detach", strings.TrimSpace(mainHeadSHA))
	detachedIssue := "iss_01J0000000DETACHED01"
	detWT, err := engine.ensureIssueWorktrees(ctx, "proj_bugs", detachedIssue, repos)
	if err != nil {
		t.Fatal(err)
	}
	detWTPath := detWT[0].Paths[0]
	_ = os.WriteFile(filepath.Join(detWTPath, "detached_work.txt"), []byte("valuable\n"), 0o600)
	_, _ = runGitCmd(ctx, detWTPath, nil, "add", "detached_work.txt")
	_, _ = runGitCmd(ctx, detWTPath, nil, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-m", "unmerged detached work")

	if err := engine.CleanupIssueWorktrees(ctx, detachedIssue); err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(detWTPath); statErr != nil {
		t.Fatalf("CleanupIssueWorktrees deleted detached-HEAD worktree with unmerged commits: %v", statErr)
	}
}
