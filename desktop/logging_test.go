package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wailsapp/wails/v2/pkg/logger"
)

func TestDesktopLoggerRedactsSensitiveValues(t *testing.T) {
	message := `nonce=bootstrap-value token:device-value Authorization=Basic-value ` +
		`Bearer bearer-value {"password":"password-value","secret":"secret-value"}`
	redacted := redactLogText(message)
	for _, secret := range []string{"bootstrap-value", "device-value", "Basic-value", "bearer-value", "password-value", "secret-value"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("redacted log still contains %q: %s", secret, redacted)
		}
	}
	if strings.Count(redacted, "[REDACTED]") != 6 {
		t.Fatalf("redacted log=%s", redacted)
	}
}

func TestDesktopLoggerRedactsEscapedAndQuotedCredentials(t *testing.T) {
	for _, test := range []struct {
		name    string
		message string
		want    string
	}{
		{"escaped JSON", `{"password":"test-only-prefix\"test-only-tail","status":"ok"}`, `{"password":"[REDACTED]","status":"ok"}`},
		{"JSON backslash", `{"secret":"test-only-prefix\\test-only-tail"}`, `{"secret":"[REDACTED]"}`},
		{"Basic header", "Authorization: Basic test-only-credential", "Authorization: [REDACTED]"},
		{"Bearer header", "Authorization: Bearer test-only-credential", "Authorization: [REDACTED]"},
		{"Bearer field", "Authorization=Bearer test-only-credential status=ok", "Authorization=[REDACTED] status=ok"},
		{"multiple cookies", "Cookie: am_session=test-only-session; am_remote_41720=test-only-remote", "Cookie: [REDACTED]"},
		{"Digest header", `Authorization: Digest username="test-only-user", response="test-only-proof"`, "Authorization: [REDACTED]"},
		{"quoted field", `password="test only with spaces" status=ok`, `password=[REDACTED] status=ok`},
		{"single quoted field", `secret='test only with spaces' status=ok`, `secret=[REDACTED] status=ok`},
		{"prefixed JSON keys", `{"api_key":"sk-1","OPENAI_API_KEY":"sk-2","host_token":"ht-3","access_token":"at-4","refresh_token":"rt-5","client_secret":"cs-6","passphrase":"pp-7","status":"ok"}`, `{"api_key":"[REDACTED]","OPENAI_API_KEY":"[REDACTED]","host_token":"[REDACTED]","access_token":"[REDACTED]","refresh_token":"[REDACTED]","client_secret":"[REDACTED]","passphrase":"[REDACTED]","status":"ok"}`},
		{"prefixed kv fields", `OPENAI_API_KEY=sk-123 host_token=ht-456 access_token=at-789 refresh_token=rt-012 client_secret=cs-345 passphrase=pp-678 status=ok`, `OPENAI_API_KEY=[REDACTED] host_token=[REDACTED] access_token=[REDACTED] refresh_token=[REDACTED] client_secret=[REDACTED] passphrase=[REDACTED] status=ok`},
		{"X-API-Key header", "X-API-Key: secret-api-key-val", "X-API-Key: [REDACTED]"},
		{"X-Teamva-Relay-Internal header", "X-Teamva-Relay-Internal: secret-relay-internal", "X-Teamva-Relay-Internal: [REDACTED]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if redactLogText(test.message) != test.want {
				t.Fatal("credential value was not completely redacted")
			}
		})
	}
}

func TestRotatingWriterKeepsBoundedPrivateLogs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "app.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writer, err := newRotatingWriter(path, 24, 2)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range []string{"first-message\n", "second-message\n", "token=private-value\n", "fourth-message\n"} {
		if _, err := writer.Write([]byte(message)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app.log", "app.log.1", "app.log.2"} {
		info, err := os.Stat(filepath.Join(filepath.Dir(path), name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s permissions=%o", name, info.Mode().Perm())
		}
		content, err := os.ReadFile(filepath.Join(filepath.Dir(path), name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(content), "private-value") {
			t.Fatalf("%s contains unredacted secret: %s", name, content)
		}
	}
}

var _ logger.Logger = (*desktopLogger)(nil)

func TestRotatingWriterRecoversAfterTransientRotationFailure(t *testing.T) {
	logDir := filepath.Join(t.TempDir(), "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(logDir, "app.log")
	writer, err := newRotatingWriter(path, 16, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("0123456789abcdef\n")); err != nil {
		t.Fatal(err)
	}

	// Simulate a transient error where rotation fails and cannot immediately reopen.
	if err := os.Chmod(logDir, 0o500); err != nil {
		t.Fatal(err)
	}
	_, rotErr := writer.Write([]byte("triggers-rotation\n"))
	if err := os.Chmod(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if rotErr == nil && os.Geteuid() != 0 {
		t.Fatal("expected rotation to fail when log directory is read-only")
	}

	// Subsequent writes must recover by reopening the log file instead of returning os.ErrClosed.
	if _, err := writer.Write([]byte("recovered-entry\n")); err != nil {
		t.Fatalf("Write after transient rotation failure did not recover: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "recovered-entry") {
		t.Fatalf("log content missing recovered entry: %q", content)
	}
}
