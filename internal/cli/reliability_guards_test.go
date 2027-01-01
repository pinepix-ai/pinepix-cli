package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/update"
)

type stubPoller struct {
	fn func(ctx context.Context, deviceCode string) (*auth.DeviceTokenResponse, error)
}

func (s stubPoller) PollDeviceToken(ctx context.Context, deviceCode string) (*auth.DeviceTokenResponse, error) {
	return s.fn(ctx, deviceCode)
}

func TestWaitForDeviceAuthPreservesDeviceCodeOnHTTPCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := auth.WaitForDeviceAuth(ctx, stubPoller{
		fn: func(ctx context.Context, _ string) (*auth.DeviceTokenResponse, error) {
			return nil, ctx.Err()
		},
	}, "dc-cancel-1", time.Second, time.Minute, nil, nil)

	ce := exitcode.AsCoded(err)
	if ce == nil || ce.Code != exitcode.Timeout || ce.ErrCode != "DEVICE_AUTH_WAIT_TIMEOUT" {
		t.Fatalf("expected DEVICE_AUTH_WAIT_TIMEOUT (exit 20), got %+v", ce)
	}
	details, _ := ce.Details.(map[string]any)
	if details["deviceCode"] != "dc-cancel-1" || !strings.Contains(strFromAny(details["nextAction"]), "dc-cancel-1") {
		t.Fatalf("expected deviceCode and nextAction preserved, got %v", details)
	}
}

func TestFileStoreAlignsXDGConfigHomeAndAtomicWrite(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	fs, err := auth.NewFileStore("")
	if err != nil {
		t.Fatalf("NewFileStore failed: %v", err)
	}
	wantPath := filepath.Join(xdg, "pinepix", "credentials.json")
	if fs.Path != wantPath {
		t.Fatalf("expected FileStore path %q, got %q", wantPath, fs.Path)
	}
	if err := fs.Set("default", &auth.Credentials{AuthType: auth.AuthTypeAPIKey, APIKey: "pk_live_123456789012"}); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(fs.Path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("unexpected leftover temp file: %s", e.Name())
		}
	}
}

func TestAuthReliabilityFixes(t *testing.T) {
	t.Run("nil CredStore returns error without panic", func(t *testing.T) {
		app, out, _, _, _ := newTestApp(t, "http://127.0.0.1:1")
		app.CredStore = nil
		app.In = strings.NewReader("pk_live_validkey12345\n")

		if code := app.Execute(context.Background(), []string{"auth", "set-key"}); code != exitcode.GeneralError {
			t.Fatalf("expected exit 1 for nil CredStore on set-key, got %d out=%s", code, out.String())
		}
		out.Reset()
		if code := app.Execute(context.Background(), []string{"auth", "wait", "--device-code", "dc-1"}); code != exitcode.GeneralError {
			t.Fatalf("expected exit 1 for nil CredStore on wait, got %d out=%s", code, out.String())
		}
	})

	t.Run("set-key does not silently fall back to PINEPIX_API_KEY without --from-env", func(t *testing.T) {
		app, out, _, _, _ := newTestApp(t, "http://127.0.0.1:1")
		app.In = strings.NewReader("")
		app.Getenv = func(k string) string {
			if k == auth.EnvAPIKey {
				return "pk_live_should_not_be_used"
			}
			return ""
		}
		if code := app.Execute(context.Background(), []string{"auth", "set-key"}); code != exitcode.InvalidArgs {
			t.Fatalf("expected exit 2 when stdin is empty and --from-env not set, got %d out=%s", code, out.String())
		}
	})

	t.Run("rename rolls back new credentials and preserves old when config save fails", func(t *testing.T) {
		app, out, _, creds, _ := newTestApp(t, "http://127.0.0.1:1")
		_ = creds.Set("default", &auth.Credentials{AuthType: auth.AuthTypeAPIKey, APIKey: "pk_live_keepme123456"})
		// Point ConfigStore.Path at an existing directory so Save fails on os.Rename.
		badPath := filepath.Join(t.TempDir(), "not-a-file")
		if err := os.MkdirAll(badPath, 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := config.Default()
		_ = app.ConfigStore.Save(cfg)
		origCfgPath := app.ConfigStore.Path
		_ = origCfgPath
		// Load succeeds from a real config first; instead make the target path unwritable via a file-as-parent.
		blocker := filepath.Join(t.TempDir(), "blocker")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		app.ConfigStore = &config.Store{Path: filepath.Join(blocker, "config.json")}
		// Because parent is a regular file, Load fails unless config exists; use dir-as-target trick after Load:
		// Easier: set Path to existing non-empty dir? Load will fail reading dir. Instead create file then replace?
		// Test the ordering directly via read-only directory on Unix if non-root, or target dir check.
		// Here create a valid config in a dir, then make dir read-only? Skip on root/windows; better: put config at dir/cfg.json where Load succeeds, wait — let's test happy path + verify rename order with a temp file.
		// Instead verify rename succeeds and migrates cleanly, plus check rollback when Save fails using a read-only parent dir.
		cfgDir := filepath.Join(t.TempDir(), "ro-dir")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(cfgDir, "config.json")
		app.ConfigStore = &config.Store{Path: cfgPath}
		if err := app.ConfigStore.Save(config.Default()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(cfgDir, 0o500); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(cfgDir, 0o755) }()

		code := app.Execute(context.Background(), []string{"auth", "rename", "default", "prod"})
		if os.Geteuid() != 0 {
			if code != exitcode.GeneralError {
				t.Fatalf("expected CONFIG_SAVE_ERROR when config dir is read-only, got %d out=%s", code, out.String())
			}
			if _, err := creds.Get("default"); err != nil {
				t.Fatalf("old profile credentials must remain intact on config save failure: %v", err)
			}
			if _, err := creds.Get("prod"); !errors.Is(err, auth.ErrNotFound) {
				t.Fatalf("new profile credentials must be rolled back on config save failure, got err=%v", err)
			}
		}
	})

	t.Run("logout writes stderr diagnostic when remote revocation fails", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"INTERNAL_ERROR","message":"backend down"}`))
		}))
		defer srv.Close()

		app, out, errOut, creds, clk := newTestApp(t, srv.URL)
		_ = creds.Set("default", &auth.Credentials{
			AuthType:     auth.AuthTypeOAuth,
			AccessToken:  "tok-1",
			RefreshToken: "ref-secret-xyz987",
			ExpiresAt:    clk.Now().Add(time.Hour),
		})
		code := app.Execute(context.Background(), []string{"auth", "logout"})
		if code != exitcode.OK {
			t.Fatalf("logout should still succeed locally, got code=%d out=%s", code, out.String())
		}
		if !strings.Contains(errOut.String(), "remote session revocation failed") {
			t.Fatalf("expected remote revocation diagnostic on stderr, got %q", errOut.String())
		}
		if strings.Contains(errOut.String(), "ref-secret-xyz987") {
			t.Fatalf("refresh token leaked into stderr: %q", errOut.String())
		}
	})
}

func TestJobDownloadReliabilityAndFilenameSanitization(t *testing.T) {
	t.Run("failed job returns JOB_FAILED instead of NO_DOWNLOAD_URL", func(t *testing.T) {
		run, _ := newContractApp(t, map[string]any{
			"GET /v1/jobs/j-fail": map[string]any{
				"id":           "j-fail",
				"status":       "FAILED",
				"errorCode":    "UPSTREAM_ERROR",
				"errorMessage": "provider failed",
			},
		})
		code, errBody := run("job", "download", "j-fail", "--out", filepath.Join(t.TempDir(), "out.mp4"))
		if code != exitcode.GeneralError || errBody["code"] != "JOB_FAILED" {
			t.Fatalf("expected JOB_FAILED (exit 1), got code=%d err=%v", code, errBody)
		}
		code, errBody = run("job", "download", "j-fail", "--all", "--out-dir", t.TempDir())
		if code != exitcode.GeneralError || errBody["code"] != "JOB_FAILED" {
			t.Fatalf("expected JOB_FAILED for --all, got code=%d err=%v", code, errBody)
		}
	})

	t.Run("flag mutual exclusion", func(t *testing.T) {
		app, _, _, _, _ := newTestApp(t, "http://127.0.0.1:1")
		for _, args := range [][]string{
			{"job", "download", "j1", "--all", "--asset-id", "a1", "--out-dir", "/tmp"},
			{"job", "download", "j1", "--all", "--out", "/tmp/a", "--out-dir", "/tmp/b"},
			{"job", "download", "j1", "--out-dir", "/tmp/b"},
		} {
			if code := app.Execute(context.Background(), args); code != exitcode.InvalidArgs {
				t.Fatalf("expected exit 2 for %v, got %d", args, code)
			}
		}
	})

	t.Run("filename sanitization blocks traversal and backslashes", func(t *testing.T) {
		for _, bad := range []string{`..\..\evil.exe`, `../secret`, `foo..bar`, `a/b/../c`, "bad\x00name"} {
			got := resolveDownloadFileName("job1", "asset1", 1, bad, "image/png")
			if strings.Contains(got, "..") || strings.Contains(got, `\`) || strings.Contains(got, "/") {
				t.Fatalf("unsafe filename %q for input %q", got, bad)
			}
		}
	})
}

func TestUpgradeManifestBaseURLDoesNotShadowGlobalBaseURL(t *testing.T) {
	archiveName, archiveBytes, checksums := buildTestReleaseArchive(t, "0.9.0", []byte("bin"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.txt":
			_, _ = w.Write([]byte("v0.9.0\n"))
		case "/" + archiveName:
			_, _ = w.Write(archiveBytes)
		case "/checksums.txt":
			_, _ = w.Write([]byte(checksums))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	app, out, _, _, _ := newTestApp(t, "http://127.0.0.1:1")
	app.Upgrader = &update.Upgrader{
		Current:      "0.8.0",
		Client:       srv.Client(),
		HomeDir:      t.TempDir(),
		VerifyBinary: func(context.Context, string) error { return nil },
	}
	code := app.Execute(context.Background(), []string{"upgrade", "--manifest-base-url", srv.URL, "--cdn-base-url", srv.URL})
	if code != exitcode.ConfirmationRequired {
		t.Fatalf("expected exit 10 confirmation, got %d out=%s", code, out.String())
	}
	env := decodeEnvelope(t, out)
	details, _ := env.Error.Details.(map[string]any)
	nextAction, _ := details["nextAction"].(string)
	if !strings.Contains(nextAction, "--manifest-base-url "+srv.URL) || !strings.Contains(nextAction, "--cdn-base-url "+srv.URL) {
		t.Fatalf("expected confirmation nextAction to preserve --manifest-base-url and --cdn-base-url, got %q", nextAction)
	}
}

func TestDefaultEditModelMaskWithRefsChecksReferenceLimit(t *testing.T) {
	model := func(code string, mask bool, refs int) map[string]any {
		return map[string]any{"code": code, "limits": map[string]any{"maskEdit": mask, "maxReferenceImages": refs}}
	}
	run, bodies := newContractApp(t, map[string]any{
		"GET /v1/open/capabilities": map[string]any{"models": []any{
			model("img-mask-1", true, 1),
			model("img-mask-4", true, 4),
		}},
		"POST /v1/images/edits": map[string]any{"id": "j1", "status": "PENDING"},
	})

	// source + 2 refs = 3 images, plus --mask => must skip img-mask-1 (maxReferenceImages=1) and pick img-mask-4.
	code, data := run("image", "edit", "--source", "1", "--mask", "9", "--ref", "2,3", "--prompt", "p", "--no-wait")
	if code != exitcode.OK || data["model"] != "img-mask-4" || bodies["POST /v1/images/edits"]["model"] != "img-mask-4" {
		t.Fatalf("expected img-mask-4 for mask+refs, got code=%d data=%v body=%v", code, data, bodies["POST /v1/images/edits"])
	}
}

func TestCanvasSyncPullDryRunAndClockArchive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "OK",
			"data": map[string]any{"id": "c1", "version": 3, "doc": map[string]any{"nodes": []any{}, "edges": []any{}}},
		})
	}))
	defer srv.Close()

	app, out, _, creds, clk := newTestApp(t, srv.URL)
	_ = creds.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeOAuth, AccessToken: "t", ExpiresAt: clk.Now().Add(time.Hour),
	})

	target := filepath.Join(t.TempDir(), "canvas.json")
	if code := app.Execute(context.Background(), []string{"canvas", "sync", "c1", "--mode", "pull", "--file", target, "--dry-run"}); code != exitcode.OK {
		t.Fatalf("canvas sync pull --dry-run failed: code=%d out=%s", code, out.String())
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canvas sync pull --dry-run must not write local file, stat err=%v", err)
	}

	// Non-dry-run pull twice: second pull archives using injected clock timestamp.
	out.Reset()
	if code := app.Execute(context.Background(), []string{"canvas", "sync", "c1", "--mode", "pull", "--file", target}); code != exitcode.OK {
		t.Fatalf("first pull failed: %d out=%s", code, out.String())
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"canvas", "sync", "c1", "--mode", "pull", "--file", target}); code != exitcode.OK {
		t.Fatalf("second pull failed: %d out=%s", code, out.String())
	}
	data := decodeEnvelope(t, out).Data.(map[string]any)
	wantStamp := clk.Now().UTC().Format("20060102-150405")
	if archived, _ := data["archivedPath"].(string); !strings.Contains(archived, wantStamp) {
		t.Fatalf("expected archive path with injected clock stamp %q, got %q", wantStamp, archived)
	}
}

func TestDramaPushBracketPathAndPartialFailureDetails(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "drama[season-1]")
	if err := os.MkdirAll(filepath.Join(ws, "cast"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "story"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(ws, "cast", "bible.json"), map[string]any{
		"projectId": "p1", "version": 1, "bible": map[string]any{"title": "t"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(ws, "story", "episode-01.json"), map[string]any{
		"projectId": "p1", "episodeNumber": 1, "version": 1, "script": map[string]any{"text": "hi"},
	}); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/drama/projects/p1/bible":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"version": 2, "bible": map[string]any{"title": "t"}},
			})
		case "/v1/drama/projects/p1/episodes/1/script":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "VERSION_CONFLICT", "message": "conflict on script"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	app, out, _, creds, clk := newTestApp(t, srv.URL)
	_ = creds.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeOAuth, AccessToken: "t", ExpiresAt: clk.Now().Add(time.Hour),
	})

	code := app.Execute(context.Background(), []string{"drama", "push", "p1", "--dir", ws})
	if code != exitcode.GeneralError {
		t.Fatalf("expected failure on script push, got code=%d out=%s", code, out.String())
	}
	env := decodeEnvelope(t, out)
	details, _ := env.Error.Details.(map[string]any)
	pushed, _ := details["pushed"].([]any)
	if len(pushed) != 1 || details["latestVersion"] != float64(2) {
		t.Fatalf("expected partial pushed list and latestVersion=2 in error details, got %v", details)
	}
}

func TestRemakeStepValidationAndSettleGuards(t *testing.T) {
	t.Run("blank segment, batch wait flags, and unknown batch target rejected", func(t *testing.T) {
		run, _ := newSequenceApp(t, map[string][]any{
			"POST /v1/remakes/7/quote": {map[string]any{
				"segments": []any{map[string]any{"segmentId": "s1", "storyboardCredits": 5, "storyboardReady": false}},
			}},
		})
		for _, args := range [][]string{
			{"remake", "step", "storyboard", "7", "--segment", " "},
			{"remake", "step", "storyboard", "7", "--segment", "s1, "},
			{"remake", "step", "storyboard", "7", "--timeout", "1m"},
			{"remake", "step", "storyboard", "7", "--interval", "2s"},
			{"remake", "step", "storyboard", "7", "--segment", "s1,unknown-seg"},
		} {
			if code, errBody := run(args...); code != exitcode.InvalidArgs {
				t.Fatalf("%v: expected exit 2, got code=%d err=%v", args, code, errBody)
			}
		}
	})

	t.Run("waitRemakeSettled caps transient retries", func(t *testing.T) {
		var getCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/remakes/7/analyze":
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "OK", "data": map[string]any{"id": "j1", "status": "SUCCEEDED"}})
			case "/v1/remakes/7":
				getCalls.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "SERVICE_UNAVAILABLE", "message": "temporary outage"})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		app, out, _, creds, clk := newTestApp(t, srv.URL)
		_ = creds.Set(config.DefaultProfileName, &auth.Credentials{
			AuthType: auth.AuthTypeOAuth, AccessToken: "t", ExpiresAt: clk.Now().Add(time.Hour),
		})
		code := app.Execute(context.Background(), []string{"remake", "step", "analyze", "7"})
		if code != exitcode.GeneralError {
			t.Fatalf("expected GeneralError after transient retry exhaustion, got %d out=%s", code, out.String())
		}
		if got := getCalls.Load(); got != remakeSettleMaxTransientRetries+1 {
			t.Fatalf("expected %d GET calls (1 initial + %d retries), got %d", remakeSettleMaxTransientRetries+1, remakeSettleMaxTransientRetries, got)
		}
	})
}

func TestCanvasDraftInvalidDocTypeAnd408AndBackoff(t *testing.T) {
	draftJSON := `{"nodes":[{"client_id":"n1","type":"text","text":"hello"}]}`

	t.Run("rejects unexpected doc type instead of wiping canvas", func(t *testing.T) {
		var patchCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPatch {
				patchCalls.Add(1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"id": "c1", "version": 1, "doc": "corrupted-string"},
			})
		}))
		defer srv.Close()

		app, out, _, creds, clk := newTestApp(t, srv.URL)
		_ = creds.Set(config.DefaultProfileName, &auth.Credentials{
			AuthType: auth.AuthTypeOAuth, AccessToken: "t", ExpiresAt: clk.Now().Add(time.Hour),
		})
		app.In = strings.NewReader(draftJSON)
		code := app.Execute(context.Background(), []string{"canvas", "draft", "c1", "--input", "-"})
		if code != exitcode.GeneralError || patchCalls.Load() != 0 {
			t.Fatalf("expected refusal with 0 PATCH calls, got code=%d patchCalls=%d out=%s", code, patchCalls.Load(), out.String())
		}
		env := decodeEnvelope(t, out)
		if env.Error == nil || env.Error.Code != "CANVAS_DOC_INVALID" {
			t.Fatalf("expected CANVAS_DOC_INVALID, got %+v", env.Error)
		}
	})

	t.Run("HTTP 408 marks outcomeUnknown", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": "OK",
					"data": map[string]any{"id": "c1", "version": 1, "doc": map[string]any{"nodes": []any{}, "edges": []any{}}},
				})
				return
			}
			w.WriteHeader(http.StatusRequestTimeout)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "REQUEST_TIMEOUT", "message": "408"})
		}))
		defer srv.Close()

		app, out, _, creds, clk := newTestApp(t, srv.URL)
		_ = creds.Set(config.DefaultProfileName, &auth.Credentials{
			AuthType: auth.AuthTypeOAuth, AccessToken: "t", ExpiresAt: clk.Now().Add(time.Hour),
		})
		app.In = strings.NewReader(draftJSON)
		code := app.Execute(context.Background(), []string{"canvas", "draft", "c1", "--input", "-"})
		if code == exitcode.OK {
			t.Fatalf("expected error on 408, out=%s", out.String())
		}
		env := decodeEnvelope(t, out)
		details, _ := env.Error.Details.(map[string]any)
		if details["outcomeUnknown"] != true {
			t.Fatalf("expected outcomeUnknown=true on HTTP 408, got %v", details)
		}
	})
}

func TestInputValidationConvergenceAndBoundedFileReads(t *testing.T) {
	app, _, _, _, _ := newTestApp(t, "http://127.0.0.1:1")

	for _, args := range [][]string{
		{"job", "list", "--limit", "0"},
		{"job", "list", "--limit", "-5"},
		{"media", "list", "--limit", "-1"},
		{"drama", "list", "--limit", "0"},
		{"drama", "shots", "p1", "--episode", "0"},
		{"drama", "shot", "image", "p1", "--episode", "-1", "--subject", "S01", "--prompt", "hi"},
		{"drama", "shot", "video", "p1", "--episode", "1", "--subject", "S01", "--prompt", "hi", "--duration", "61"},
		{"drama", "shot", "transcribe", "p1", "--episode", "1", "--subject", "S01", "--video", "v1", "--duration", "301"},
		{"drama", "compose", "p1", "--episode", "1", "--clips", `{"not":"array"}`},
		{"remake", "quote", "--source-asset", "1", "--duration", "-2"},
	} {
		if code := app.Execute(context.Background(), args); code != exitcode.InvalidArgs {
			t.Fatalf("%v: expected exit 2, got %d", args, code)
		}
	}

	// Verify readBoundedFile rejects oversized input cleanly.
	hugeFile := filepath.Join(t.TempDir(), "huge.txt")
	if err := os.WriteFile(hugeFile, bytes.Repeat([]byte("a"), int(defaultMaxLocalInputFileBytes)+16), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := app.Execute(context.Background(), []string{"voice", "tts", "--voice-id", "v1", "--text-file", hugeFile}); code != exitcode.InvalidArgs {
		t.Fatalf("expected exit 2 for oversized --text-file, got %d", code)
	}
}
