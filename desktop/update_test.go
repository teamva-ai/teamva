package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"
)

func TestDesktopUpdateCheckAndVerifiedDownload(t *testing.T) {
	assetName := desktopUpdateAssetForArch(goruntime.GOARCH)
	payload := []byte("desktop-update-zip")
	digest := sha256.Sum256(payload)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/VERSION":
			_, _ = writer.Write([]byte("1.2.0\n"))
		case "/SHA256SUMS":
			_, _ = fmt.Fprintf(writer, "%s  %s\n", hex.EncodeToString(digest[:]), assetName)
		case "/" + assetName:
			_, _ = writer.Write(payload)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	release, err := checkDesktopUpdate(t.Context(), "1.1.0", server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !release.Available || release.LatestVersion != "1.2.0" || release.Checksum != hex.EncodeToString(digest[:]) {
		t.Fatalf("release=%+v", release)
	}
	destination := filepath.Join(t.TempDir(), "Teamva update")
	archivePath, err := downloadDesktopUpdate(t.Context(), release, destination, nil)
	if err != nil {
		t.Fatal(err)
	}
	expectedPath := destination + filepath.Ext(assetName)
	if archivePath != expectedPath {
		t.Fatalf("archive path=%q want %q", archivePath, expectedPath)
	}
	actual, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, payload) {
		t.Fatalf("downloaded payload=%q", actual)
	}
}

func TestDesktopUpdateDoesNotDowngradeOrFetchManifest(t *testing.T) {
	manifestRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/VERSION":
			_, _ = writer.Write([]byte("1.1.0"))
		case "/SHA256SUMS":
			manifestRequests++
			http.Error(writer, "unexpected", http.StatusInternalServerError)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	release, err := checkDesktopUpdate(t.Context(), "1.2.0", server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if release.Available || manifestRequests != 0 {
		t.Fatalf("release=%+v manifest requests=%d", release, manifestRequests)
	}
}

func TestDesktopUpdateRejectsChecksumMismatch(t *testing.T) {
	assetName := desktopUpdateAssetForArch(goruntime.GOARCH)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/"+assetName {
			_, _ = writer.Write([]byte("tampered"))
			return
		}
		http.NotFound(writer, request)
	}))
	defer server.Close()
	destination := filepath.Join(t.TempDir(), "update.zip")
	_, err := downloadDesktopUpdate(t.Context(), desktopRelease{
		Available: true, AssetName: assetName, Checksum: fmt.Sprintf("%064d", 0), BaseURL: server.URL,
	}, destination, nil)
	if err == nil {
		t.Fatal("checksum mismatch was accepted")
	}
	if _, statErr := os.Stat(destination); !os.IsNotExist(statErr) {
		t.Fatalf("failed update was published: %v", statErr)
	}
}

func TestDesktopUpdateFailurePreservesExistingArchive(t *testing.T) {
	assetName := desktopUpdateAssetForArch(goruntime.GOARCH)
	for _, failure := range []string{"checksum", "truncated response", "HTTP error"} {
		t.Run(failure, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				switch failure {
				case "truncated response":
					writer.Header().Set("Content-Length", "100")
				case "HTTP error":
					writer.WriteHeader(http.StatusServiceUnavailable)
				}
				_, _ = writer.Write([]byte("test-only-incomplete-update"))
			}))
			defer server.Close()
			directory := t.TempDir()
			destination := filepath.Join(directory, "update.zip")
			original := []byte("existing archive must survive a failed download")
			if err := os.WriteFile(destination, original, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := downloadDesktopUpdate(t.Context(), desktopRelease{
				Available: true, AssetName: assetName, Checksum: strings.Repeat("0", 64), BaseURL: server.URL,
			}, destination, nil)
			if err == nil {
				t.Fatal("failed download was accepted")
			}
			actual, err := os.ReadFile(destination)
			if err != nil || !bytes.Equal(actual, original) {
				t.Fatal("failed download replaced the existing archive")
			}
			entries, err := os.ReadDir(directory)
			if err != nil || len(entries) != 1 || entries[0].Name() != "update.zip" {
				t.Fatal("failed download left a temporary archive")
			}
		})
	}
}

func TestDesktopUpdateURLRequiresHTTPSOutsideLoopback(t *testing.T) {
	if _, err := normalizeDesktopUpdateURL("http://updates.example.com/desktop"); err == nil {
		t.Fatal("public plaintext update URL was accepted")
	}
	if _, err := normalizeDesktopUpdateURL("https://user:password@updates.example.com/desktop"); err == nil {
		t.Fatal("credential-bearing update URL was accepted")
	}
	if _, err := normalizeDesktopUpdateURL("https://updates.example.com/desktop?sig=abc"); err == nil {
		t.Fatal("query-bearing initial update base URL was accepted")
	}
	if _, err := normalizeDesktopUpdateURL("https://updates.example.com/desktop#frag"); err == nil {
		t.Fatal("fragment-bearing initial update base URL was accepted")
	}
}

func TestDesktopUpdateRejectsUnsafeRedirect(t *testing.T) {
	for _, target := range []string{
		"http://updates.example.test/desktop/VERSION",
		"https://user:password@updates.example.test/desktop/VERSION",
		"https://updates.example.test/desktop/VERSION#fragment",
	} {
		t.Run(target, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				http.Redirect(writer, request, target, http.StatusFound)
			}))
			defer server.Close()
			if _, err := checkDesktopUpdate(t.Context(), "1.0.0", server.URL, nil); err == nil || !strings.Contains(err.Error(), "桌面更新地址") {
				t.Fatalf("unsafe redirected update URL %q was accepted: %v", target, err)
			}
		})
	}
}

func TestDesktopUpdateAllowsSignedHTTPSRedirectAndForbidsHTTPSDowngrade(t *testing.T) {
	assetName := desktopUpdateAssetForArch(goruntime.GOARCH)
	payload := []byte("signed-cdn-desktop-archive")
	digest := sha256.Sum256(payload)

	var tlsServer *httptest.Server
	tlsServer = httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/VERSION":
			_, _ = writer.Write([]byte("1.3.0\n"))
		case "/SHA256SUMS":
			_, _ = fmt.Fprintf(writer, "%s  %s\n", hex.EncodeToString(digest[:]), assetName)
		case "/" + assetName:
			signedURL := tlsServer.URL + "/cdn/" + assetName + "?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=test-sig"
			http.Redirect(writer, request, signedURL, http.StatusFound)
		case "/cdn/" + assetName:
			if request.URL.Query().Get("X-Amz-Signature") != "test-sig" {
				http.Error(writer, "missing signature query", http.StatusForbidden)
				return
			}
			_, _ = writer.Write(payload)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer tlsServer.Close()

	release, err := checkDesktopUpdate(t.Context(), "1.2.0", tlsServer.URL, tlsServer.Client())
	if err != nil {
		t.Fatalf("checkDesktopUpdate over HTTPS failed: %v", err)
	}
	destination := filepath.Join(t.TempDir(), "signed-update.zip")
	archivePath, err := downloadDesktopUpdate(t.Context(), release, destination, tlsServer.Client())
	if err != nil {
		t.Fatalf("downloadDesktopUpdate via signed HTTPS redirect failed: %v", err)
	}
	actual, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, payload) {
		t.Fatalf("downloaded payload=%q", actual)
	}

	// Verify HTTPS -> HTTP downgrade is rejected even when redirecting to loopback.
	plainLoopback := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write([]byte("1.4.0\n"))
	}))
	defer plainLoopback.Close()

	downgradingTLS := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, plainLoopback.URL+"/VERSION", http.StatusFound)
	}))
	defer downgradingTLS.Close()

	if _, err := checkDesktopUpdate(t.Context(), "1.2.0", downgradingTLS.URL, downgradingTLS.Client()); err == nil || !strings.Contains(err.Error(), "桌面更新地址必须使用 HTTPS") {
		t.Fatalf("HTTPS -> HTTP protocol downgrade was not rejected: %v", err)
	}
}

func TestDesktopUpdateClientUsesHeaderTimeoutWithoutWallClockClientTimeout(t *testing.T) {
	client := desktopUpdateClient(nil)
	if client.Timeout != 0 {
		t.Fatalf("expected zero client.Timeout so context controls download duration, got %v", client.Timeout)
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", client.Transport)
	}
	if transport == http.DefaultTransport {
		t.Fatal("desktopUpdateClient mutated http.DefaultTransport instead of cloning it")
	}
	if transport.ResponseHeaderTimeout != 30*time.Second {
		t.Fatalf("ResponseHeaderTimeout=%v, want 30s", transport.ResponseHeaderTimeout)
	}
}

func TestDesktopUpdateRejectsWebsiteFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = writer.Write([]byte("<!doctype html><title>Teamva</title>"))
	}))
	defer server.Close()

	_, err := checkDesktopUpdate(t.Context(), "dev", server.URL, nil)
	if err == nil || !strings.Contains(err.Error(), "桌面更新制品尚未发布") {
		t.Fatalf("website fallback error=%v", err)
	}
}

func TestDesktopVersionComparisonUsesSemanticPrereleaseOrder(t *testing.T) {
	tests := []struct {
		candidate string
		current   string
		newer     bool
	}{
		{candidate: "1.2.0", current: "1.1.9", newer: true},
		{candidate: "1.2.0", current: "1.2.0", newer: false},
		{candidate: "1.2.0-rc.10", current: "1.2.0-rc.2", newer: true},
		{candidate: "1.2.0-rc.2", current: "1.2.0", newer: false},
		{candidate: "1.2.0", current: "dev", newer: true},
	}
	for _, test := range tests {
		if actual := isNewerDesktopVersion(test.candidate, test.current); actual != test.newer {
			t.Fatalf("isNewerDesktopVersion(%q, %q)=%t want %t", test.candidate, test.current, actual, test.newer)
		}
	}
}

func TestDesktopUpdateAssetMatchesArchitecture(t *testing.T) {
	if got := desktopUpdateAssetForPlatform("darwin", "arm64"); got != "teamva-desktop-darwin-arm64.zip" {
		t.Fatalf("darwin arm64 asset = %q", got)
	}
	if got := desktopUpdateAssetForPlatform("darwin", "amd64"); got != "teamva-desktop-darwin-x64.zip" {
		t.Fatalf("darwin amd64 asset = %q", got)
	}
	if got := desktopUpdateAssetForPlatform("windows", "amd64"); got != "teamva-desktop-windows-x64.zip" {
		t.Fatalf("windows amd64 asset = %q", got)
	}
	if got := desktopUpdateAssetForPlatform("linux", "amd64"); got != "teamva-desktop-linux-x64.AppImage" {
		t.Fatalf("linux amd64 asset = %q", got)
	}
	if got := desktopUpdateAssetForPlatform("linux", "arm64"); got != "teamva-desktop-linux-arm64.AppImage" {
		t.Fatalf("linux arm64 asset = %q", got)
	}
}

func TestDesktopUpdateFileFilterAndAppImagePermissions(t *testing.T) {
	if got := desktopUpdateFileFilter("teamva-desktop-darwin-arm64.zip").Pattern; got != "*.zip" {
		t.Fatalf("zip filter=%q", got)
	}
	if got := desktopUpdateFileFilter("teamva-desktop-windows-x64.exe").Pattern; got != "*.exe" {
		t.Fatalf("exe filter=%q", got)
	}
	if got := desktopUpdateFileFilter("teamva-desktop-linux-x64.AppImage").Pattern; got != "*.AppImage" {
		t.Fatalf("appimage filter=%q", got)
	}

	payload := []byte("appimage-payload")
	digest := sha256.Sum256(payload)
	assetName := "teamva-desktop-linux-x64.AppImage"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/"+assetName {
			_, _ = writer.Write(payload)
			return
		}
		http.NotFound(writer, request)
	}))
	defer server.Close()

	destination := filepath.Join(t.TempDir(), assetName)
	archivePath, err := downloadDesktopUpdate(t.Context(), desktopRelease{
		Available: true, AssetName: assetName, Checksum: hex.EncodeToString(digest[:]), BaseURL: server.URL,
	}, destination, nil)
	if err != nil {
		t.Fatal(err)
	}
	if goruntime.GOOS != "windows" {
		info, err := os.Stat(archivePath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Fatalf("AppImage permissions=%o, want 0755", info.Mode().Perm())
		}
	}
}

func TestDesktopUpdateSupportsSha256TxtAndVersionedAssets(t *testing.T) {
	candidates := desktopUpdateAssetCandidates(goruntime.GOOS, goruntime.GOARCH, "v1.4.2")
	if len(candidates) < 2 {
		t.Fatalf("expected unversioned and versioned candidates, got %v", candidates)
	}
	versionedAsset := candidates[1]
	payload := []byte("versioned-desktop-update")
	digest := sha256.Sum256(payload)

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/VERSION":
			_, _ = writer.Write([]byte("1.4.2\n"))
		case "/sha256.txt":
			_, _ = fmt.Fprintf(writer, "%s  %s\n", hex.EncodeToString(digest[:]), versionedAsset)
		case "/" + versionedAsset:
			_, _ = writer.Write(payload)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	release, err := checkDesktopUpdate(t.Context(), "1.3.0", server.URL, nil)
	if err != nil {
		t.Fatalf("checkDesktopUpdate with sha256.txt failed: %v", err)
	}
	if !release.Available || release.AssetName != versionedAsset || release.Checksum != hex.EncodeToString(digest[:]) {
		t.Fatalf("release=%+v, want asset %q", release, versionedAsset)
	}

	destination := filepath.Join(t.TempDir(), versionedAsset)
	archivePath, err := downloadDesktopUpdate(t.Context(), release, destination, nil)
	if err != nil {
		t.Fatalf("downloadDesktopUpdate failed: %v", err)
	}
	actual, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, payload) {
		t.Fatalf("downloaded payload=%q, want %q", actual, payload)
	}

	// Verify Linux and Windows versioned asset naming matches release scripts.
	linuxAMD64 := desktopUpdateAssetCandidates("linux", "amd64", "1.4.2")
	if len(linuxAMD64) != 2 || linuxAMD64[1] != "Teamva-1.4.2-linux-x86_64.AppImage" {
		t.Fatalf("linux amd64 candidates=%v", linuxAMD64)
	}
	winAMD64 := desktopUpdateAssetCandidates("windows", "amd64", "1.4.2")
	if len(winAMD64) != 2 || winAMD64[1] != "Teamva-1.4.2-windows-x64.zip" {
		t.Fatalf("windows amd64 candidates=%v", winAMD64)
	}
}
