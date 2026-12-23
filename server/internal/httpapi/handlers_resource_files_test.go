package httpapi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveConfinedPathRejectsTraversalAndSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secretFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	insideFile := filepath.Join(root, "demo.mp4")
	if err := os.WriteFile(insideFile, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(root, "escape.txt")
	if err := os.Symlink(secretFile, escapeLink); err != nil {
		t.Fatal(err)
	}

	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}

	got, rel, err := resolveConfinedPath(canonicalRoot, "demo.mp4")
	if err != nil || rel != "demo.mp4" || got != filepath.Join(canonicalRoot, "demo.mp4") {
		t.Fatalf("expected valid inside file, got=%q rel=%q err=%v", got, rel, err)
	}

	for _, bad := range []string{"../secret.txt", "/etc/passwd", "escape.txt", "a/../../secret.txt"} {
		if _, _, err := resolveConfinedPath(canonicalRoot, bad); err == nil {
			t.Fatalf("expected path %q to be rejected", bad)
		}
	}
}

func TestClassifyResourceFileSupportsAllMediaAndCodeTypes(t *testing.T) {
	cases := map[string]struct {
		mime string
		kind string
	}{
		"shot.png":   {"image/png", "image"},
		"clip.mp4":   {"video/mp4", "video"},
		"voice.mp3":  {"audio/mpeg", "audio"},
		"spec.pdf":   {"application/pdf", "pdf"},
		"main.go":    {"text/plain; charset=utf-8", "code"},
		"notes.md":   {"text/plain; charset=utf-8", "text"},
		"icon.svg":   {"image/svg+xml", "image"},
		"blob.bin":   {"application/octet-stream", "binary"},
	}
	for name, want := range cases {
		gotMime, gotKind := classifyResourceFile(name)
		if gotMime != want.mime || gotKind != want.kind {
			t.Fatalf("classifyResourceFile(%q) = (%q, %q), want (%q, %q)", name, gotMime, gotKind, want.mime, want.kind)
		}
	}
}
