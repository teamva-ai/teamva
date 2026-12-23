package gitread

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
)

func TestDiffAndRunSnapshotSupportTrackedPathsWithSpacesAndRejectCrossScope(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "repo")
	scoped := filepath.Join(parent, "docs")
	if err := os.MkdirAll(scoped, 0o700); err != nil {
		t.Fatal(err)
	}
	initRepository(t, parent)

	writeFile(t, filepath.Join(scoped, "Release Notes.md"), "v1 notes\n")
	writeFile(t, filepath.Join(scoped, "old name.txt"), "rename target line 1\nrename target line 2\n")
	writeFile(t, filepath.Join(scoped, "dir b", "tricky file.txt"), "tricky v1\n")
	writeFile(t, filepath.Join(parent, "outside file.txt"), "outside v1\n")
	gitCommand(t, parent, "add", "--", ".")
	gitCommand(t, parent, "commit", "-m", "initial with spaces")

	// Modify tracked file with spaces (unstaged) and rename tracked file with spaces (staged)
	writeFile(t, filepath.Join(scoped, "Release Notes.md"), "v2 release notes\n")
	writeFile(t, filepath.Join(scoped, "dir b", "tricky file.txt"), "tricky v2\n")
	gitCommand(t, parent, "mv", "--", "docs/old name.txt", "docs/new name.txt")

	service := New()
	t.Cleanup(func() { _ = service.Close() })
	resources := []nodeprotocol.GitResourceRequest{{ResourceID: "res_docs", Name: "Docs", Path: scoped}}
	req := nodeprotocol.GitRepositoriesRequest{ProjectID: "proj_spaces", Resources: resources}

	repos, err := service.ListRepositories(t.Context(), req)
	if err != nil || len(repos.Repositories) != 1 {
		t.Fatalf("ListRepositories=%+v err=%v", repos, err)
	}
	repoID := repos.Repositories[0].ID

	changes, err := service.ListChanges(t.Context(), nodeprotocol.GitChangesRequest{
		ProjectID: "proj_spaces", Resources: resources, RepositoryID: repoID, Limit: 20,
	})
	if err != nil || len(changes.Items) != 3 {
		t.Fatalf("expected 3 changes in docs scope, got %+v err=%v", changes, err)
	}

	for _, item := range changes.Items {
		diffRes, diffErr := service.Diff(t.Context(), nodeprotocol.GitDiffRequest{
			ProjectID: "proj_spaces", Resources: resources, RepositoryID: repoID,
			ChangeID: item.ID, Context: 3,
		})
		if diffErr != nil {
			t.Fatalf("Diff(%s) failed: %v", item.DisplayPath, diffErr)
		}
		if item.DisplayPath == "docs/Release Notes.md" && !strings.Contains(diffRes.Patch, "+v2 release notes") {
			t.Fatalf("unexpected Release Notes diff patch: %s", diffRes.Patch)
		}
	}

	snap, err := service.CaptureWorkspaceSnapshot(t.Context(), req, repoID, "start")
	if err != nil {
		t.Fatalf("CaptureWorkspaceSnapshot failed on tracked files with spaces: %v", err)
	}
	if !strings.Contains(snap.Areas[1].Patch, "docs/new name.txt") {
		t.Fatalf("staged rename with spaces missing from snapshot: %+v", snap.Areas[1])
	}
	if !strings.Contains(snap.Areas[2].Patch, "+v2 release notes") || !strings.Contains(snap.Areas[2].Patch, "+tricky v2") {
		t.Fatalf("unstaged diff with spaces missing from snapshot: %+v", snap.Areas[2])
	}

	// Verify header timestamps after tab and cross-scope security checks
	repoAuth := &repository{authPrefixes: []string{"docs"}}
	withTimestamp := []byte("diff --git a/docs/Release Notes.md b/docs/Release Notes.md\n" +
		"index 1111111..2222222 100644\n" +
		"--- a/docs/Release Notes.md\t2026-12-22 10:00:00 +0000\n" +
		"+++ b/docs/Release Notes.md\t2026-12-22 10:01:00 +0000\n" +
		"@@ -1 +1 @@\n-old\n+new\n")
	if err := validatePatchPaths(withTimestamp, repoAuth, map[string]struct{}{"docs/Release Notes.md": {}}); err != nil {
		t.Fatalf("valid timestamped header with spaces rejected: %v", err)
	}

	crossScope := []byte("diff --git a/outside file.txt b/docs/Release Notes.md\n" +
		"--- a/outside file.txt\n+++ b/docs/Release Notes.md\n")
	if err := validatePatchPaths(crossScope, repoAuth, nil); err == nil {
		t.Fatal("cross-scope unquoted path with spaces was accepted")
	}
}

func TestTrimTruncatedSnapshotPatchHandlesMidHeaderAndMidLineTruncation(t *testing.T) {
	completeFirst := "diff --git a/docs/Release Notes.md b/docs/Release Notes.md\n" +
		"index 1111111..2222222 100644\n" +
		"--- a/docs/Release Notes.md\n" +
		"+++ b/docs/Release Notes.md\n" +
		"@@ -1 +1 @@\n" +
		"-v1\n" +
		"+v2\n"

	// Truncated mid-path inside the second file's `diff --git` line
	midLine := []byte(completeFirst + `diff --git "a/docs/Unclosed Quote`)
	trimmed1 := trimTruncatedSnapshotPatch(midLine)
	if string(trimmed1) != completeFirst {
		t.Fatalf("mid-line truncation not trimmed cleanly:\ngot:  %q\nwant: %q", string(trimmed1), completeFirst)
	}

	// Truncated mid-header after `---` before `+++` and `@@`
	midHeader := []byte(completeFirst + "diff --git a/docs/Second File.md b/docs/Second File.md\n--- a/docs/Second File.md\n+++ b/docs/Sec")
	trimmed2 := trimTruncatedSnapshotPatch(midHeader)
	if string(trimmed2) != completeFirst {
		t.Fatalf("mid-header truncation left dangling partial header:\ngot:  %q\nwant: %q", string(trimmed2), completeFirst)
	}

	repoAuth := &repository{authPrefixes: []string{"docs"}}
	if err := validatePatchPaths(trimmed1, repoAuth, nil); err != nil {
		t.Fatalf("trimmed1 failed authorization: %v", err)
	}
	if err := validatePatchPaths(trimmed2, repoAuth, nil); err != nil {
		t.Fatalf("trimmed2 failed authorization: %v", err)
	}
}
