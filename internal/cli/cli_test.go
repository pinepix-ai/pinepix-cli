package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/output"
)

type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time { return c.now }

type testSleeper struct{ clock *testClock }

func (s *testSleeper) Sleep(_ context.Context, d time.Duration) error {
	s.clock.now = s.clock.now.Add(d)
	return nil
}

type noopBrowser struct{ opened []string }

func (b *noopBrowser) Open(u string) error {
	b.opened = append(b.opened, u)
	return nil
}

func newTestApp(t *testing.T, baseURL string) (*App, *bytes.Buffer, *bytes.Buffer, *auth.MemoryStore, *testClock) {
	t.Helper()
	dir := t.TempDir()
	cfgStore, err := config.NewStore(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	cfg := config.Default()
	cfg.Profiles[config.DefaultProfileName] = config.Profile{
		Name:    config.DefaultProfileName,
		BaseURL: baseURL,
	}
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	var out, errOut bytes.Buffer
	credStore := auth.NewMemoryStore()
	clk := &testClock{now: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)}
	app := &App{
		In:          strings.NewReader(""),
		Out:         &out,
		ErrOut:      &errOut,
		ConfigStore: cfgStore,
		CredStore:   credStore,
		Clock:       clk,
		Sleeper:     &testSleeper{clock: clk},
		Browser:     &noopBrowser{},
		Getenv:      func(string) string { return "" },
	}
	return app, &out, &errOut, credStore, clk
}

func decodeEnvelope(t *testing.T, buf *bytes.Buffer) output.Envelope {
	t.Helper()
	var env output.Envelope
	if err := json.Unmarshal(buf.Bytes(), &env); err != nil {
		t.Fatalf("failed decoding JSON stdout %q: %v", buf.String(), err)
	}
	return env
}

func TestEndToEndAuthAndProfileLifecycle(t *testing.T) {
	var tokenPolls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/device/code":
			_ = json.NewEncoder(w).Encode(auth.DeviceCodeResponse{
				DeviceCode:              "dev-code-xyz",
				UserCode:                "ABCD-1234",
				VerificationURI:         "https://pinepix.ai/auth/device",
				VerificationURIComplete: "https://pinepix.ai/auth/device?user_code=ABCD-1234",
				ExpiresIn:               600,
				Interval:                5,
			})
		case "/v1/auth/device/token":
			if tokenPolls.Add(1) == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(auth.DeviceTokenResponse{
				AccessToken:  "cli-jwt-secret-token",
				RefreshToken: "cli-refresh-secret-token",
				ExpiresIn:    3600,
				Scopes:       []string{"account:read", "media:write"},
				AccountLabel: "aze@pinepix",
			})
		case "/v1/me":
			if r.Header.Get("Authorization") != "Bearer cli-jwt-secret-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(api.AccountInfo{
				UserID:      "u-42",
				DisplayName: "Aze",
				AccountType: "team_owner",
			})
		}
	}))
	defer srv.Close()

	app, out, errOut, credStore, _ := newTestApp(t, srv.URL)

	// 1. Unauthenticated call exits 11.
	code := app.Execute(context.Background(), []string{"auth", "account"})
	if code != exitcode.AuthRequired {
		t.Fatalf("expected exit 11 when unauthenticated, got %d (stdout=%s)", code, out.String())
	}

	// 2. Device login returns deviceCode and prints link to stderr.
	out.Reset()
	errOut.Reset()
	code = app.Execute(context.Background(), []string{"auth", "login", "--no-browser"})
	if code != exitcode.OK {
		t.Fatalf("auth login failed: code=%d stdout=%s", code, out.String())
	}
	if !strings.Contains(errOut.String(), "ABCD-1234") {
		t.Fatalf("expected user code on stderr, got %q", errOut.String())
	}

	// 3. auth wait polls pending -> approved and stores secret in keychain without printing tokens.
	out.Reset()
	errOut.Reset()
	code = app.Execute(context.Background(), []string{"auth", "wait", "--device-code", "dev-code-xyz"})
	if code != exitcode.OK {
		t.Fatalf("auth wait failed: code=%d stdout=%s", code, out.String())
	}
	if strings.Contains(out.String(), "cli-jwt-secret-token") || strings.Contains(out.String(), "cli-refresh-secret-token") {
		t.Fatalf("auth wait stdout must never expose raw tokens: %s", out.String())
	}
	if _, err := credStore.Get(config.DefaultProfileName); err != nil {
		t.Fatalf("expected credentials saved in store: %v", err)
	}

	// 4. auth account now succeeds with Bearer token.
	out.Reset()
	code = app.Execute(context.Background(), []string{"auth", "account"})
	if code != exitcode.OK {
		t.Fatalf("auth account failed: code=%d stdout=%s", code, out.String())
	}

	// 5. set-key via stdin + rename + logout.
	out.Reset()
	app.In = strings.NewReader("pk_live_1234567890abcdef\n")
	code = app.Execute(context.Background(), []string{"auth", "set-key", "--profile", "ci"})
	if code != exitcode.OK {
		t.Fatalf("auth set-key failed: code=%d stdout=%s", code, out.String())
	}
	if strings.Contains(out.String(), "pk_live_1234567890abcdef") {
		t.Fatalf("auth set-key must mask full API key in stdout: %s", out.String())
	}

	out.Reset()
	code = app.Execute(context.Background(), []string{"auth", "rename", "ci", "ci-prod"})
	if code != exitcode.OK {
		t.Fatalf("auth rename failed: code=%d stdout=%s", code, out.String())
	}
	if _, err := credStore.Get("ci-prod"); err != nil {
		t.Fatalf("expected credentials migrated to ci-prod: %v", err)
	}

	out.Reset()
	code = app.Execute(context.Background(), []string{"auth", "logout", "--profile", "ci-prod"})
	if code != exitcode.OK {
		t.Fatalf("auth logout failed: code=%d", code)
	}
	if _, err := credStore.Get("ci-prod"); err == nil {
		t.Fatalf("expected ci-prod credentials deleted after logout")
	}
}

func TestCreditCeilingHITLAndJobWatchDownload(t *testing.T) {
	var seenIdemKeys []string
	var jobPolls atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/videos/generations":
			seenIdemKeys = append(seenIdemKeys, r.Header.Get(api.HeaderIdempotencyKey))
			if r.Header.Get(api.HeaderCreditCeiling) != "80" {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    "CREDIT_APPROVAL_REQUIRED",
					"message": "requires credit approval for 80 credits",
					"details": map[string]any{
						"estimatedCredits":        80,
						"minimumCreditCeiling":    80,
						"currentAvailableCredits": 500,
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(api.Job{
				JobID:  "job-vid-99",
				Status: "QUEUED",
			})
		case "/v1/jobs/job-vid-99":
			n := jobPolls.Add(1)
			if n == 1 {
				_ = json.NewEncoder(w).Encode(api.Job{JobID: "job-vid-99", Status: "RUNNING", Progress: 50})
				return
			}
			_ = json.NewEncoder(w).Encode(api.Job{
				JobID:       "job-vid-99",
				Status:      "SUCCEEDED",
				Progress:    100,
				DownloadURL: srv.URL + "/files/job-vid-99.mp4",
			})
		case "/v1/jobs/job-slow-timeout":
			_ = json.NewEncoder(w).Encode(api.Job{JobID: "job-slow-timeout", Status: "RUNNING", Progress: 10})
		case "/v1/jobs/job-vid-99/cancel":
			_ = json.NewEncoder(w).Encode(api.Job{JobID: "job-vid-99", Status: "CANCELLED"})
		case "/files/job-vid-99.mp4":
			_, _ = w.Write([]byte("rendered-video-bytes"))
		}
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_test_key_123456",
	})

	// 1. Billable video run without ceiling triggers server exit 10 with preserved idempotencyKey.
	code := app.Execute(context.Background(), []string{
		"video", "run",
		"--prompt", "cinematic bottle shot",
		"--channel", "slow",
		"--no-wait",
	})
	if code != exitcode.ConfirmationRequired {
		t.Fatalf("expected exit 10, got %d (stdout=%s)", code, out.String())
	}
	env := decodeEnvelope(t, out)
	details := env.Error.Details.(map[string]any)
	idemKey, _ := details["idempotencyKey"].(string)
	if !strings.HasPrefix(idemKey, "idem-") {
		t.Fatalf("expected generated idempotencyKey in exit-10 details, got %q", idemKey)
	}

	// 2. Resubmit with approved --credit-ceiling 80 and exact same --idempotency-key.
	out.Reset()
	code = app.Execute(context.Background(), []string{
		"video", "run",
		"--prompt", "cinematic bottle shot",
		"--channel", "slow",
		"--credit-ceiling", "80",
		"--idempotency-key", idemKey,
		"--no-wait",
	})
	if code != exitcode.OK {
		t.Fatalf("expected exit 0 after approval, got %d (stdout=%s)", code, out.String())
	}
	if len(seenIdemKeys) != 2 || seenIdemKeys[0] != seenIdemKeys[1] {
		t.Fatalf("expected identical Idempotency-Key across exit-10 retry, got %v", seenIdemKeys)
	}

	// 3. job watch polls until SUCCEEDED.
	out.Reset()
	code = app.Execute(context.Background(), []string{"job", "watch", "job-vid-99", "--interval", "2s", "--timeout", "1m"})
	if code != exitcode.OK {
		t.Fatalf("job watch failed: code=%d stdout=%s", code, out.String())
	}

	// 4. job watch timeout returns exit 20 with jobId preserved.
	out.Reset()
	code = app.Execute(context.Background(), []string{"job", "watch", "job-slow-timeout", "--interval", "3s", "--timeout", "5s"})
	if code != exitcode.Timeout {
		t.Fatalf("expected exit 20 on watch timeout, got %d (stdout=%s)", code, out.String())
	}

	// 5. job cancel requires --yes (exit 10 without it).
	out.Reset()
	code = app.Execute(context.Background(), []string{"job", "cancel", "job-vid-99"})
	if code != exitcode.ConfirmationRequired {
		t.Fatalf("expected exit 10 on unconfirmed cancel, got %d", code)
	}
	out.Reset()
	code = app.Execute(context.Background(), []string{"job", "cancel", "job-vid-99", "--yes"})
	if code != exitcode.OK {
		t.Fatalf("expected exit 0 on confirmed cancel, got %d", code)
	}

	// 6. job download writes verified local artifact.
	out.Reset()
	dst := filepath.Join(t.TempDir(), "final.mp4")
	code = app.Execute(context.Background(), []string{"job", "download", "job-vid-99", "--out", dst})
	if code != exitcode.OK {
		t.Fatalf("job download failed: code=%d stdout=%s", code, out.String())
	}
	gotBytes, err := os.ReadFile(dst)
	if err != nil || string(gotBytes) != "rendered-video-bytes" {
		t.Fatalf("unexpected downloaded file content: %q err=%v", string(gotBytes), err)
	}
}

func TestUsageErrorsSchemaAndDramaInit(t *testing.T) {
	app, out, _, _, _ := newTestApp(t, "http://127.0.0.1:1")

	// Unknown flag returns exit code 2.
	code := app.Execute(context.Background(), []string{"video", "run", "--unknown-flag"})
	if code != exitcode.InvalidArgs {
		t.Fatalf("expected exit 2 for unknown flag, got %d", code)
	}

	// Schema lookup works offline.
	out.Reset()
	code = app.Execute(context.Background(), []string{"schema", "video", "run"})
	if code != exitcode.OK {
		t.Fatalf("schema lookup failed: code=%d stdout=%s", code, out.String())
	}

	// drama init creates local Markdown workspace.
	out.Reset()
	dramaDir := filepath.Join(t.TempDir(), "starlight")
	code = app.Execute(context.Background(), []string{"drama", "init", "--dir", dramaDir, "--title", "星海回响"})
	if code != exitcode.OK {
		t.Fatalf("drama init failed: code=%d stdout=%s", code, out.String())
	}
	for _, rel := range []string{"README.md", "story", "cast", "shots", "out", "old"} {
		if _, err := os.Stat(filepath.Join(dramaDir, rel)); err != nil {
			t.Fatalf("expected %s to exist in drama workspace: %v", rel, err)
		}
	}
}
