package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/output"
	"github.com/pinepix-ai/pinepix-cli/internal/schema"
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
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"message": "",
				"traceId": "tr-me-42",
				"data": api.UserProfile{
					ID:          "u-42",
					DisplayName: "Aze",
					AvatarURL:   "https://cdn.pinepix.ai/u42.png",
					Locale:      "zh-CN",
					Timezone:    "Asia/Shanghai",
					Roles:       []string{"USER"},
					CreatedAt:   "2026-01-01T00:00:00Z",
				},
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
		case "/v1/open/briefing":
			_ = json.NewEncoder(w).Encode(map[string]any{"defaultModels": map[string]string{"video": "vid-default"}})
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
		"--channel", "normal",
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
		"--channel", "normal",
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

func TestPhase1ServerContractAlignment(t *testing.T) {
	recorded := make(map[string]map[string]any)
	recordedQueries := make(map[string]string)
	var storageAuthSeen string

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okResp := func(traceID string, data any) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"message": "",
				"traceId": traceID,
				"data":    data,
			})
		}

		switch r.URL.Path {
		case "/v1/credits":
			okResp("tr-credits", map[string]any{
				"personal": map[string]any{
					"accountId":   "acc-1",
					"ownerType":   "USER",
					"ownerId":     "u-42",
					"balance":     500,
					"held":        20,
					"available":   480,
					"totalEarned": 1000,
					"totalSpent":  500,
				},
				"team": map[string]any{
					"teamId":       "team-9",
					"monthlyLimit": 2000,
					"monthlyUsed":  350,
					"period":       "2026-12",
					"account": map[string]any{
						"accountId": "acc-team-9",
						"balance":   5000,
						"available": 5000,
					},
				},
			})
		case "/v1/credits/ledger":
			recordedQueries["ledger:"+r.URL.Query().Get("scope")] = r.URL.RawQuery
			okResp("tr-ledger", map[string]any{"items": []any{}, "nextCursor": ""})
		case "/v1/open/capabilities":
			recordedQueries["capabilities"] = r.URL.RawQuery
			okResp("tr-cap", map[string]any{
				"models": []map[string]any{{"code": "seedance-2.0", "type": "video"}},
			})
		case "/v1/open/estimate":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["estimate"] = body
			okResp("tr-est", map[string]any{
				"type":                    body["type"],
				"model":                   body["model"],
				"channel":                 body["channel"],
				"estimatedCredits":        40,
				"currentAvailableCredits": 480,
			})
		case "/v1/images/generations":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["image_gen"] = body
			okResp("tr-img-gen", map[string]any{"id": "job-img-1", "status": "QUEUED"})
		case "/v1/images/edits":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["image_edit"] = body
			okResp("tr-img-edit", map[string]any{"id": "job-edit-1", "status": "QUEUED"})
		case "/v1/images/outpaint":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["image_outpaint"] = body
			okResp("tr-img-out", map[string]any{"id": "job-out-1", "status": "QUEUED"})
		case "/v1/images/remove-background":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["image_rmbg"] = body
			okResp("tr-img-rmbg", map[string]any{"id": "job-rmbg-1", "status": "QUEUED"})
		case "/v1/open/briefing":
			okResp("tr-brief", map[string]any{"defaultModels": map[string]string{"video": "vid-default"}})
		case "/v1/videos/generations":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["video_gen"] = body
			okResp("tr-vid-gen", map[string]any{"id": "job-vid-1", "status": "QUEUED"})
		case "/v1/videos/dub/voices":
			okResp("tr-voices", map[string]any{"voices": []map[string]any{{"voiceId": "v-01"}}})
		case "/v1/videos/dub":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["voice_dub"] = body
			okResp("tr-dub", map[string]any{"id": "job-dub-1", "status": "QUEUED"})
		case "/v1/jobs/job-asset-res":
			okResp("tr-job-res", map[string]any{
				"id":     "job-asset-res",
				"status": "SUCCEEDED",
				"result": map[string]any{
					"videoAssetId": "asset-vid-77",
				},
			})
		case "/v1/assets/asset-vid-77/download":
			okResp("tr-dl-77", map[string]any{
				"downloadUrl": srv.URL + "/signed/asset-vid-77.mp4",
			})
		case "/v1/assets/asset-img-88/download":
			okResp("tr-dl-88", map[string]any{
				"downloadUrl": srv.URL + "/signed/asset-img-88.png",
			})
		case "/signed/asset-vid-77.mp4":
			storageAuthSeen = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("video-asset-77-bytes"))
		case "/signed/asset-img-88.png":
			storageAuthSeen = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("image-asset-88-bytes"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_phase1_contract",
	})

	// 1. credits summary
	out.Reset()
	if code := app.Execute(context.Background(), []string{"credits", "summary"}); code != exitcode.OK {
		t.Fatalf("credits summary failed: code=%d out=%s", code, out.String())
	}
	env := decodeEnvelope(t, out)
	if env.Meta.RequestID != "tr-credits" {
		t.Fatalf("expected traceId tr-credits in meta.requestId, got %+v", env.Meta)
	}
	dataMap := env.Data.(map[string]any)
	personal := dataMap["personal"].(map[string]any)
	if personal["accountId"] != "acc-1" || personal["available"].(float64) != 480 {
		t.Fatalf("unexpected personal credits: %+v", personal)
	}

	// 2. credits ledger scope mapping (self -> USER, team -> TEAM) + direction
	out.Reset()
	if code := app.Execute(context.Background(), []string{"credits", "ledger", "--scope", "self"}); code != exitcode.OK {
		t.Fatalf("credits ledger self failed: %d", code)
	}
	if !strings.Contains(recordedQueries["ledger:USER"], "scope=USER") {
		t.Fatalf("expected scope=USER, got %q", recordedQueries["ledger:USER"])
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"credits", "ledger", "--scope", "team", "--direction", "debit", "--cursor", "c1", "--limit", "10"}); code != exitcode.OK {
		t.Fatalf("credits ledger team failed: %d", code)
	}
	qTeam := recordedQueries["ledger:TEAM"]
	if !strings.Contains(qTeam, "scope=TEAM") || !strings.Contains(qTeam, "direction=DEBIT") || !strings.Contains(qTeam, "cursor=c1") || !strings.Contains(qTeam, "limit=10") {
		t.Fatalf("unexpected team ledger query: %q", qTeam)
	}

	// 3. estimate merges --inputs with top-level flags and maps normal/standard -> NORMAL
	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"estimate", "--type", "video", "--model", "seedance-2.0", "--channel", "normal",
		"--resolution", "1080p", "--inputs", `{"duration":5,"aspectRatio":"9:16","count":2}`,
	}); code != exitcode.OK {
		t.Fatalf("estimate failed: code=%d out=%s", code, out.String())
	}
	est := recorded["estimate"]
	if est["type"] != "video" || est["model"] != "seedance-2.0" || est["channel"] != "NORMAL" ||
		est["resolution"] != "1080p" || est["aspectRatio"] != "9:16" ||
		est["durationSeconds"].(float64) != 5 || est["count"].(float64) != 2 {
		t.Fatalf("unexpected estimate payload: %+v", est)
	}

	// Verify default channel ("normal") and alias ("standard") both map to "NORMAL".
	out.Reset()
	if code := app.Execute(context.Background(), []string{"estimate", "--type", "video", "--model", "seedance-2.0"}); code != exitcode.OK {
		t.Fatalf("estimate default channel failed: code=%d out=%s", code, out.String())
	}
	if recorded["estimate"]["channel"] != "NORMAL" {
		t.Fatalf("expected default estimate channel NORMAL, got %+v", recorded["estimate"]["channel"])
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"estimate", "--type", "video", "--channel", "standard"}); code != exitcode.OK {
		t.Fatalf("estimate standard alias failed: code=%d out=%s", code, out.String())
	}
	if recorded["estimate"]["channel"] != "NORMAL" {
		t.Fatalf("expected standard alias to map to NORMAL, got %+v", recorded["estimate"]["channel"])
	}

	// 4. image run / edit / outpaint / remove-bg exact DTO keys
	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"image", "run", "--prompt", "amber bottle", "--model", "gemini-nano-banana-3", "--resolution", "2K",
		"--aspect-ratio", "3:4", "--count", "2", "--ref", "a1,a2", "--no-wait",
	}); code != exitcode.OK {
		t.Fatalf("image run failed: code=%d out=%s", code, out.String())
	}
	imgGen := recorded["image_gen"]
	if imgGen["resolution"] != "2K" || imgGen["n"].(float64) != 2 || len(imgGen["referenceAssetIds"].([]any)) != 2 {
		t.Fatalf("unexpected image run payload: %+v", imgGen)
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"image", "edit", "--source", "src-1", "--mask", "mask-1", "--prompt", "warm studio",
		"--model", "edit-v1", "--resolution", "2K", "--aspect-ratio", "1:1", "--count", "3", "--ref", "ref-1", "--no-wait",
	}); code != exitcode.OK {
		t.Fatalf("image edit failed: code=%d out=%s", code, out.String())
	}
	imgEdit := recorded["image_edit"]
	if imgEdit["sourceAssetId"] != "src-1" || imgEdit["maskAssetId"] != "mask-1" || imgEdit["n"].(float64) != 3 || imgEdit["resolution"] != "2K" {
		t.Fatalf("unexpected image edit payload: %+v", imgEdit)
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"image", "outpaint", "--source", "src-2", "--aspect-ratio", "16:9", "--direction", "horizontal", "--resolution", "1K", "--no-wait",
	}); code != exitcode.OK {
		t.Fatalf("image outpaint failed: code=%d out=%s", code, out.String())
	}
	imgOut := recorded["image_outpaint"]
	if imgOut["sourceAssetId"] != "src-2" || imgOut["direction"] != "horizontal" || imgOut["n"].(float64) != 1 {
		t.Fatalf("unexpected image outpaint payload: %+v", imgOut)
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"image", "remove-bg", "--source", "src-3", "--no-wait"}); code != exitcode.OK {
		t.Fatalf("image remove-bg failed: code=%d out=%s", code, out.String())
	}
	if recorded["image_rmbg"]["assetId"] != "src-3" {
		t.Fatalf("unexpected remove-bg payload: %+v", recorded["image_rmbg"])
	}

	// 5. video run exact DTO keys + channel normalization (standard/normal -> NORMAL) + resolution
	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"video", "run", "--model", "seedance-2.0", "--prompt", "orbit shot",
		"--duration", "10", "--aspect-ratio", "16:9", "--resolution", "1080p",
		"--channel", "normal", "--first-frame", "ff-1", "--last-frame", "lf-2", "--no-wait",
	}); code != exitcode.OK {
		t.Fatalf("video run failed: code=%d out=%s", code, out.String())
	}
	vid := recorded["video_gen"]
	if vid["durationSeconds"].(float64) != 10 || vid["channel"] != "NORMAL" || vid["resolution"] != "1080p" ||
		vid["firstFrameAssetId"] != "ff-1" || vid["lastFrameAssetId"] != "lf-2" {
		t.Fatalf("unexpected video run payload: %+v", vid)
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"video", "run", "--prompt", "normal shot", "--channel", "standard", "--no-wait",
	}); code != exitcode.OK {
		t.Fatalf("video run standard alias failed: code=%d out=%s", code, out.String())
	}
	if recorded["video_gen"]["channel"] != "NORMAL" {
		t.Fatalf("expected standard channel alias to map to NORMAL, got %+v", recorded["video_gen"]["channel"])
	}

	// 6. voice list & voice dub (aligned with VoiceController.DubRequest: assetId, language, voiceId, srt)
	out.Reset()
	if code := app.Execute(context.Background(), []string{"voice", "list"}); code != exitcode.OK {
		t.Fatalf("voice list failed: code=%d out=%s", code, out.String())
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"voice", "dub", "--video", "vid-99", "--language", "en", "--voice-id", "v-01", "--text", "hello", "--no-wait"}); code != exitcode.OK {
		t.Fatalf("voice dub failed: code=%d out=%s", code, out.String())
	}
	if recorded["voice_dub"]["assetId"] != "vid-99" || recorded["voice_dub"]["language"] != "en" ||
		recorded["voice_dub"]["voiceId"] != "v-01" || !strings.Contains(recorded["voice_dub"]["srt"].(string), "hello") {
		t.Fatalf("unexpected voice dub payload: %+v", recorded["voice_dub"])
	}

	// 7. job download auto-resolves assetId from job.result -> /v1/assets/{id}/download (without leaking Auth)
	out.Reset()
	dstAuto := filepath.Join(t.TempDir(), "auto.mp4")
	if code := app.Execute(context.Background(), []string{"job", "download", "job-asset-res", "--out", dstAuto}); code != exitcode.OK {
		t.Fatalf("job download auto-resolve failed: code=%d out=%s", code, out.String())
	}
	if b, err := os.ReadFile(dstAuto); err != nil || string(b) != "video-asset-77-bytes" {
		t.Fatalf("unexpected auto-downloaded bytes: %q err=%v", string(b), err)
	}
	if storageAuthSeen != "" {
		t.Fatalf("must not forward PinePix Authorization to presigned asset download URL, got %q", storageAuthSeen)
	}
	dlEnv := decodeEnvelope(t, out)
	if dlEnv.Data.(map[string]any)["assetId"] != "asset-vid-77" {
		t.Fatalf("expected assetId=asset-vid-77 in download result, got %+v", dlEnv.Data)
	}

	// 8. job download with explicit --asset-id
	out.Reset()
	dstExplicit := filepath.Join(t.TempDir(), "explicit.png")
	if code := app.Execute(context.Background(), []string{"job", "download", "job-asset-res", "--asset-id", "asset-img-88", "--out", dstExplicit}); code != exitcode.OK {
		t.Fatalf("job download --asset-id failed: code=%d out=%s", code, out.String())
	}
	if b, err := os.ReadFile(dstExplicit); err != nil || string(b) != "image-asset-88-bytes" {
		t.Fatalf("unexpected explicit-downloaded bytes: %q err=%v", string(b), err)
	}
}

func TestAllLeafCommandsHaveSchema(t *testing.T) {
	app, _, _, _, _ := newTestApp(t, "http://127.0.0.1:1")
	root := app.NewRootCmd()
	seenCommands := make(map[string]struct{})
	globalFlags := make(map[string]struct{})
	root.PersistentFlags().VisitAll(func(f *pflag.Flag) {
		globalFlags[f.Name] = struct{}{}
	})

	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		if cmd.Hidden || cmd.Name() == "help" || cmd.Name() == "completion" {
			return
		}
		if cmd != root {
			cmdPath := strings.TrimPrefix(cmd.CommandPath(), "pinepix ")
			cmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
				if f.Name == "help" {
					return
				}
				if _, shadowed := globalFlags[f.Name]; shadowed {
					t.Errorf("command %q local flag --%s shadows root persistent flag", cmdPath, f.Name)
				}
			})
		}
		if len(cmd.Commands()) == 0 && cmd.RunE != nil {
			path := strings.TrimPrefix(cmd.CommandPath(), "pinepix ")
			seenCommands[path] = struct{}{}
			s, ok := schema.Lookup(strings.Fields(path))
			if !ok {
				t.Errorf("leaf command %q is missing from internal/schema/registry.go", path)
				return
			}
			paramByName := make(map[string]schema.ParamSchema, len(s.Params))
			for _, p := range s.Params {
				if _, dup := paramByName[p.Name]; dup {
					t.Errorf("leaf command %q has duplicate schema param %q", path, p.Name)
				}
				paramByName[p.Name] = p
			}

			localFlags := make(map[string]*pflag.Flag)
			cmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
				if f.Name == "help" || f.Hidden {
					return
				}
				localFlags[f.Name] = f
				p, exists := paramByName[f.Name]
				if !exists {
					t.Errorf("leaf command %q flag --%s is missing from schema Params", path, f.Name)
					return
				}
				if p.Default != nil && !schemaDefaultMatchesFlag(p.Default, f) {
					t.Errorf("leaf command %q flag --%s default mismatch: schema=%v (%T) cobra=%q (type=%s)",
						path, f.Name, p.Default, p.Default, f.DefValue, f.Value.Type())
				}
			})

			posArgs := parseUsePositionalArgs(cmd.Use)
			posSet := make(map[string]struct{}, len(posArgs))
			for _, arg := range posArgs {
				posSet[arg.name] = struct{}{}
				if arg.required {
					if _, ok := paramByName[arg.name]; !ok && !matchesVariadicPositionalParam(path, arg.name, paramByName) {
						t.Errorf("leaf command %q required positional arg <%s> is missing from schema Params", path, arg.name)
					}
				}
			}

			for _, p := range s.Params {
				if _, isFlag := localFlags[p.Name]; isFlag {
					continue
				}
				if _, isPos := posSet[p.Name]; isPos {
					continue
				}
				if isVariadicPositionalAlias(path, p.Name, posArgs) {
					continue
				}
				if _, isGlobal := globalFlags[p.Name]; isGlobal {
					t.Errorf("leaf command %q schema Param %q is a root global flag and must not be duplicated in command Params", path, p.Name)
					continue
				}
				t.Errorf("leaf command %q schema Param %q does not match any Cobra local flag or positional arg (Use=%q)", path, p.Name, cmd.Use)
			}
			return
		}
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(root)

	for _, s := range schema.List() {
		if _, ok := seenCommands[s.Command]; !ok {
			t.Errorf("schema registry entry %q does not match any Cobra leaf command", s.Command)
		}
	}
}

func TestPhase2WorkflowsMultiDownloadAndHeadlessFileStore(t *testing.T) {
	var logoutRevoked atomic.Bool
	var transientHits atomic.Int32
	recorded := make(map[string]map[string]any)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okResp := func(traceID string, data any) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"message": "",
				"traceId": traceID,
				"data":    data,
			})
		}

		switch r.URL.Path {
		case "/v1/open/briefing":
			okResp("tr-brief", map[string]any{"defaultModels": map[string]string{"video": "vid-default"}})
		case "/v1/videos/generations":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["video_refs"] = body
			okResp("tr-vid-refs", map[string]any{"id": "job-vid-refs", "status": "QUEUED"})
		case "/v1/remakes/managed/quote":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["remake_quote"] = body
			okResp("tr-rmk-q", map[string]any{"estimatedCredits": 120})
		case "/v1/videos/translate":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["translate_run"] = body
			okResp("tr-tr-1", map[string]any{"id": "job-tr-1", "status": "QUEUED"})
		case "/v1/product-plans/jobs":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["pdp_plan"] = body
			okResp("tr-pdp-1", map[string]any{"taskId": "task-pdp-1", "status": "RUNNING"})
		case "/v1/ai-tasks/task-pdp-1":
			okResp("tr-pdp-done", map[string]any{"taskId": "task-pdp-1", "status": "SUCCEEDED", "result": map[string]any{"planId": "plan-9"}})
		case "/v1/product-plans/plan-9/generate-batch-jobs":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["pdp_gen"] = body
			okResp("tr-pdp-gen", map[string]any{"taskId": "task-pdp-gen-1", "status": "RUNNING"})
		case "/v1/ai-tasks/task-pdp-gen-1":
			okResp("tr-pdp-gen-done", map[string]any{"taskId": "task-pdp-gen-1", "status": "SUCCEEDED", "result": map[string]any{"submitted": 4}})
		case "/v1/canvas-projects/cv-1":
			if r.Method == http.MethodGet {
				okResp("tr-cv-get", map[string]any{"id": "cv-1", "name": "Demo Canvas", "version": 3, "doc": map[string]any{"nodes": []any{}}})
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["canvas_patch"] = body
			okResp("tr-cv-patch", map[string]any{"id": "cv-1", "name": body["name"], "version": 4, "doc": body["doc"]})
		case "/v1/drama/projects/dr-1":
			okResp("tr-dr-get", map[string]any{"id": "dr-1", "version": 2, "bible": map[string]any{"world": "cyber"}})
		case "/v1/drama/projects/dr-1/episodes":
			okResp("tr-dr-eps", []map[string]any{
				{"id": "ep-1", "projectId": "dr-1", "number": 1, "script": map[string]any{"title": "Ep1"}, "storyboard": map[string]any{"shots": []any{}}, "updatedAt": "2027-01-01T00:00:00Z"},
			})
		case "/v1/drama/projects/dr-1/bible":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["drama_bible_put"] = body
			okResp("tr-dr-bible", map[string]any{"id": "dr-1", "version": 3, "bible": body["bible"]})
		case "/v1/drama/projects/dr-1/episodes/1/script":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["drama_script_put"] = body
			okResp("tr-dr-script", map[string]any{"id": "ep-1", "projectId": "dr-1", "number": 1, "script": body["script"], "updatedAt": "2027-01-01T00:01:00Z"})
		case "/v1/drama/projects/dr-1/episodes/1/storyboard":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded["drama_board_put"] = body
			okResp("tr-dr-board", map[string]any{"id": "ep-1", "projectId": "dr-1", "number": 1, "storyboard": body["storyboard"], "updatedAt": "2027-01-01T00:02:00Z"})
		case "/v1/team":
			okResp("tr-team", map[string]any{"id": "team-1", "name": "Studio"})
		case "/v1/jobs/job-multi-4":
			if transientHits.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"code":"HTTP_502","message":"upstream hiccup"}`))
				return
			}
			okResp("tr-multi", map[string]any{
				"id":     "job-multi-4",
				"status": "SUCCEEDED",
				"result": map[string]any{"imageAssetIds": []string{"img-1", "img-2"}},
			})
		case "/v1/assets/img-1/download":
			okResp("tr-dl-1", map[string]any{"downloadUrl": srv.URL + "/files/img-1.png", "mimeType": "image/png"})
		case "/v1/assets/img-2/download":
			okResp("tr-dl-2", map[string]any{"downloadUrl": srv.URL + "/files/img-2.png", "mimeType": "image/png"})
		case "/files/img-1.png":
			_, _ = w.Write([]byte("png-1"))
		case "/files/img-2.png":
			_, _ = w.Write([]byte("png-2"))
		case "/v1/auth/device/logout":
			logoutRevoked.Store(true)
			okResp("tr-logout", nil)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType:     auth.AuthTypeOAuth,
		AccessToken:  "cli-oauth-tok",
		RefreshToken: "cli-refresh-tok",
		ExpiresAt:    app.Clock.Now().Add(1 * time.Hour),
	})

	// 1. video run maps --ref -> referenceImages[{assetId}], --ref-video, --ref-audio
	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"video", "run", "--prompt", "hero", "--ref", "101,102", "--ref-video", "201", "--ref-audio", "301", "--no-wait",
	}); code != exitcode.OK {
		t.Fatalf("video run refs failed: code=%d out=%s", code, out.String())
	}
	refs, ok := recorded["video_refs"]["referenceImages"].([]any)
	if !ok || len(refs) != 2 || refs[0].(map[string]any)["assetId"] != "101" {
		t.Fatalf("expected referenceImages[{assetId}], got %+v", recorded["video_refs"])
	}

	// 2. job watch retries transient 502, then job download --all fetches both images
	out.Reset()
	if code := app.Execute(context.Background(), []string{"job", "watch", "job-multi-4", "--interval", "1s"}); code != exitcode.OK {
		t.Fatalf("job watch retry failed: code=%d out=%s", code, out.String())
	}
	out.Reset()
	multiDir := filepath.Join(t.TempDir(), "batch")
	if code := app.Execute(context.Background(), []string{"job", "download", "job-multi-4", "--all", "--out-dir", multiDir}); code != exitcode.OK {
		t.Fatalf("job download --all failed: code=%d out=%s", code, out.String())
	}
	entries, err := os.ReadDir(multiDir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected 2 downloaded files, got %d err=%v", len(entries), err)
	}

	// 3. remake quote, translate run, pdp plan + generate, space info
	out.Reset()
	if code := app.Execute(context.Background(), []string{"remake", "quote", "--source-asset", "901"}); code != exitcode.OK {
		t.Fatalf("remake quote failed: %d %s", code, out.String())
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"translate", "run", "--video", "901", "--target-lang", "es", "--no-wait"}); code != exitcode.OK {
		t.Fatalf("translate run failed: %d %s", code, out.String())
	}
	if recorded["translate_run"]["assetId"] != "901" || recorded["translate_run"]["targetLanguage"] != "es" {
		t.Fatalf("unexpected translate payload: %+v", recorded["translate_run"])
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"pdp", "plan", "--product-name", "Serum", "--product-image", "501", "--interval", "1s"}); code != exitcode.OK {
		t.Fatalf("pdp plan failed: %d %s", code, out.String())
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"pdp", "generate", "--plan-id", "plan-9", "--resolution", "2K", "--interval", "1s"}); code != exitcode.OK {
		t.Fatalf("pdp generate failed: %d %s", code, out.String())
	}
	if recorded["pdp_gen"]["resolution"] != "2K" {
		t.Fatalf("unexpected pdp generate payload: %+v", recorded["pdp_gen"])
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"space", "info"}); code != exitcode.OK {
		t.Fatalf("space info failed: %d %s", code, out.String())
	}

	// 4. canvas sync pull -> push with optimistic version lock and old/ archival
	canvasFile := filepath.Join(t.TempDir(), "canvas.json")
	out.Reset()
	if code := app.Execute(context.Background(), []string{"canvas", "sync", "cv-1", "--mode", "pull", "--file", canvasFile}); code != exitcode.OK {
		t.Fatalf("canvas sync pull failed: %d %s", code, out.String())
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"canvas", "sync", "cv-1", "--mode", "push", "--file", canvasFile}); code != exitcode.OK {
		t.Fatalf("canvas sync push failed: %d %s", code, out.String())
	}
	if recorded["canvas_patch"]["version"].(float64) != 3 {
		t.Fatalf("expected optimistic lock version 3 on canvas push, got %+v", recorded["canvas_patch"])
	}

	// 5. drama diff --pull -> drama push
	dramaDir := filepath.Join(t.TempDir(), "dr1")
	out.Reset()
	if code := app.Execute(context.Background(), []string{"drama", "diff", "dr-1", "--dir", dramaDir, "--pull"}); code != exitcode.OK {
		t.Fatalf("drama diff --pull failed: %d %s", code, out.String())
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"drama", "push", "dr-1", "--dir", dramaDir}); code != exitcode.OK {
		t.Fatalf("drama push failed: %d %s", code, out.String())
	}
	if recorded["drama_bible_put"]["version"].(float64) != 2 || recorded["drama_script_put"]["version"].(float64) != 3 || recorded["drama_board_put"]["version"].(float64) != 4 {
		t.Fatalf("expected drama push bible/script/storyboard project versions 2/3/4, got bible=%+v script=%+v board=%+v",
			recorded["drama_bible_put"], recorded["drama_script_put"], recorded["drama_board_put"])
	}

	// 6. auth logout revokes remote CLI session before clearing local credentials
	out.Reset()
	if code := app.Execute(context.Background(), []string{"auth", "logout"}); code != exitcode.OK {
		t.Fatalf("auth logout failed: %d %s", code, out.String())
	}
	if !logoutRevoked.Load() {
		t.Fatalf("expected auth logout to call POST /v1/auth/device/logout")
	}

	// 7. FileStore headless fallback round-trip with 0600 permissions
	fs, err := auth.NewFileStore(filepath.Join(t.TempDir(), "creds.json"))
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	if err := fs.Set("ci", &auth.Credentials{AuthType: auth.AuthTypeAPIKey, APIKey: "pk_live_headless_123"}); err != nil {
		t.Fatalf("FileStore.Set: %v", err)
	}
	got, err := fs.Get("ci")
	if err != nil || got.APIKey != "pk_live_headless_123" {
		t.Fatalf("FileStore.Get mismatch: got=%+v err=%v", got, err)
	}
	if err := fs.Delete("ci"); err != nil {
		t.Fatalf("FileStore.Delete: %v", err)
	}
	if _, err := fs.Get("ci"); !errors.Is(err, auth.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestRootVersionFlagAndAuthStatusAndHostOverride(t *testing.T) {
	var receivedHost string
	var receivedHostHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/device/code":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			receivedHost, _ = body["hostPlatform"].(string)
			receivedHostHeader = r.Header.Get("X-Agent-Host")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"deviceCode":              "dev-host-1",
					"userCode":                "HOST-1234",
					"verificationUri":         "https://www.pinepixai.com/auth/device",
					"verificationUriComplete": "https://www.pinepixai.com/auth/device?user_code=HOST-1234",
					"expiresIn":               600,
					"interval":                5,
				},
			})
		case "/v1/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"id":       "42",
					"nickname": "Aze",
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, _, _ := newTestApp(t, srv.URL)
	app.Getenv = func(string) string { return "" }

	// 1. Root --version flag emits valid JSON envelope.
	if code := app.Execute(context.Background(), []string{"--version"}); code != exitcode.OK {
		t.Fatalf("--version failed: code=%d out=%s", code, out.String())
	}
	var verEnv map[string]any
	if err := json.Unmarshal(out.Bytes(), &verEnv); err != nil || verEnv["ok"] != true {
		t.Fatalf("unexpected --version envelope: %s err=%v", out.String(), err)
	}

	// 2. auth status when logged out reports authenticated=false with exit 0.
	out.Reset()
	if code := app.Execute(context.Background(), []string{"auth", "status"}); code != exitcode.OK {
		t.Fatalf("auth status (logged out) failed: code=%d out=%s", code, out.String())
	}
	var statusEnv struct {
		OK   bool           `json:"ok"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &statusEnv); err != nil || !statusEnv.OK || statusEnv.Data["authenticated"] != false || statusEnv.Data["source"] != "none" {
		t.Fatalf("unexpected logged-out auth status: %s err=%v", out.String(), err)
	}

	// 3. auth login --host claude-code normalizes and overrides HostPlatform.
	out.Reset()
	if code := app.Execute(context.Background(), []string{"auth", "login", "--no-browser", "--host", "claude-code"}); code != exitcode.OK {
		t.Fatalf("auth login --host failed: code=%d out=%s", code, out.String())
	}
	if receivedHost != "claude_code" || receivedHostHeader != "claude_code" {
		t.Fatalf("expected normalized host claude_code, got body=%q header=%q", receivedHost, receivedHostHeader)
	}

	// 4. auth status --verify with stored API key validates against /v1/me.
	if err := app.CredStore.Set("default", &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_status_verify_1234",
	}); err != nil {
		t.Fatalf("CredStore.Set: %v", err)
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"auth", "status", "--verify"}); code != exitcode.OK {
		t.Fatalf("auth status --verify failed: code=%d out=%s", code, out.String())
	}
	if err := json.Unmarshal(out.Bytes(), &statusEnv); err != nil || statusEnv.Data["authenticated"] != true || statusEnv.Data["verified"] != true || statusEnv.Data["source"] != "keychain" {
		t.Fatalf("unexpected verified auth status: %s err=%v", out.String(), err)
	}
}

func TestPDPGenerateAsyncContract(t *testing.T) {
	var polls atomic.Int32
	var sawGenerate atomic.Bool
	var gotIdem, gotCeiling, gotTask string
	var gotBody map[string]any

	okResp := func(w http.ResponseWriter, traceID string, data any) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    "OK",
			"traceId": traceID,
			"data":    data,
		})
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/product-plans/plan-9/generate-batch-jobs":
			sawGenerate.Store(true)
			gotIdem = r.Header.Get(api.HeaderIdempotencyKey)
			gotCeiling = r.Header.Get(api.HeaderCreditCeiling)
			gotTask = r.Header.Get(api.HeaderTaskKey)
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			okResp(w, "tr-gen", map[string]any{"taskId": "task-gen-9", "status": "RUNNING"})
		case "/v1/ai-tasks/task-gen-9":
			n := polls.Add(1)
			if n == 1 {
				okResp(w, "tr-gen-poll-1", map[string]any{"taskId": "task-gen-9", "status": "RUNNING"})
				return
			}
			okResp(w, "tr-gen-poll-2", map[string]any{"taskId": "task-gen-9", "status": "SUCCEEDED", "result": map[string]any{"submitted": 2}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_pdp_generate_async",
	})

	if code := app.Execute(context.Background(), []string{
		"pdp", "generate",
		"--plan-id", "plan-9",
		"--resolution", "2K",
		"--clean-base",
		"--credit-ceiling", "80",
		"--task", "remake:2026-12-21/u-1",
		"--interval", "1s",
	}); code != exitcode.OK {
		t.Fatalf("pdp generate poll failed: code=%d out=%s", code, out.String())
	}
	if !sawGenerate.Load() {
		t.Fatalf("expected POST /v1/product-plans/plan-9/generate-batch-jobs")
	}
	if gotIdem == "" || gotCeiling != "80" || gotTask != "remake:2026-12-21/u-1" {
		t.Fatalf("missing generate headers idem=%q ceiling=%q task=%q", gotIdem, gotCeiling, gotTask)
	}
	if gotBody["cleanBaseMode"] != true || gotBody["resolution"] != "2K" {
		t.Fatalf("unexpected generate payload: %+v", gotBody)
	}
	if polls.Load() < 2 {
		t.Fatalf("expected generate to poll /v1/ai-tasks until SUCCEEDED, polls=%d", polls.Load())
	}
	env := decodeEnvelope(t, out)
	data, _ := env.Data.(map[string]any)
	task, _ := data["task"].(map[string]any)
	if task["status"] != "SUCCEEDED" {
		t.Fatalf("expected terminal generate task, got %+v", env.Data)
	}

	// --no-wait returns immediately without polling.
	polls.Store(0)
	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"pdp", "generate", "--plan-id", "plan-9", "--no-wait",
	}); code != exitcode.OK {
		t.Fatalf("pdp generate --no-wait failed: code=%d out=%s", code, out.String())
	}
	if polls.Load() != 0 {
		t.Fatalf("--no-wait must not poll /v1/ai-tasks, polls=%d", polls.Load())
	}

	// Timeout while still RUNNING returns exit 20.
	timeoutSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/product-plans/plan-9/generate-batch-jobs":
			okResp(w, "tr-gen-to", map[string]any{"taskId": "task-gen-timeout", "status": "RUNNING"})
		case "/v1/ai-tasks/task-gen-timeout":
			okResp(w, "tr-gen-to-poll", map[string]any{"taskId": "task-gen-timeout", "status": "RUNNING"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer timeoutSrv.Close()
	timeoutApp, timeoutOut, _, timeoutCreds, _ := newTestApp(t, timeoutSrv.URL)
	_ = timeoutCreds.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_pdp_generate_timeout",
	})
	if code := timeoutApp.Execute(context.Background(), []string{
		"pdp", "generate", "--plan-id", "plan-9", "--interval", "3s", "--timeout", "5s",
	}); code != exitcode.Timeout {
		t.Fatalf("expected exit 20 on generate timeout, got %d out=%s", code, timeoutOut.String())
	}

	// --dry-run must not hit the network and must echo contract fields.
	var dryHits atomic.Int32
	drySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dryHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer drySrv.Close()
	dryApp, dryOut, _, _, _ := newTestApp(t, drySrv.URL)
	if code := dryApp.Execute(context.Background(), []string{
		"pdp", "generate",
		"--plan-id", "plan-9",
		"--resolution", "2K",
		"--clean-base",
		"--credit-ceiling", "100",
		"--task", "remake:2026-12-21/u-1",
		"--dry-run",
	}); code != exitcode.OK {
		t.Fatalf("pdp generate --dry-run failed: code=%d out=%s", code, dryOut.String())
	}
	if dryHits.Load() != 0 {
		t.Fatalf("dry-run must not send HTTP requests, hits=%d", dryHits.Load())
	}
	dryEnv := decodeEnvelope(t, dryOut)
	dryData, _ := dryEnv.Data.(map[string]any)
	if dryData["endpoint"] != "/v1/product-plans/plan-9/generate-batch-jobs" {
		t.Fatalf("unexpected dry-run endpoint: %+v", dryData)
	}
	if dryData["creditCeiling"] != float64(100) {
		t.Fatalf("expected dry-run creditCeiling 100, got %+v", dryData["creditCeiling"])
	}
	if dryData["taskKey"] != "remake:2026-12-21/u-1" {
		t.Fatalf("expected dry-run taskKey, got %+v", dryData["taskKey"])
	}
	payload, _ := dryData["payload"].(map[string]any)
	if payload["cleanBaseMode"] != true || payload["resolution"] != "2K" {
		t.Fatalf("unexpected dry-run payload: %+v", payload)
	}
}

func TestTaskAttributionHeaderAndValidation(t *testing.T) {
	var hits atomic.Int32
	var lastTask string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastTask = r.Header.Get(api.HeaderTaskKey)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "OK",
			"data": map[string]any{"personal": map[string]any{"balance": 10, "available": 10}},
		})
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_task_header",
	})

	app.Getenv = func(k string) string {
		if k == config.EnvTaskKey {
			return "from-env-task"
		}
		return ""
	}
	if code := app.Execute(context.Background(), []string{"credits", "summary"}); code != exitcode.OK {
		t.Fatalf("credits summary with env task failed: code=%d out=%s", code, out.String())
	}
	if lastTask != "from-env-task" {
		t.Fatalf("expected PINEPIX_TASK header, got %q", lastTask)
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"--task", "from-flag-task", "credits", "summary",
	}); code != exitcode.OK {
		t.Fatalf("credits summary with --task failed: code=%d out=%s", code, out.String())
	}
	if lastTask != "from-flag-task" {
		t.Fatalf("expected --task to override PINEPIX_TASK, got %q", lastTask)
	}

	legal := "remake:2026-12-21/u-abc_1.0@prod"
	out.Reset()
	if code := app.Execute(context.Background(), []string{"--task", legal, "credits", "summary"}); code != exitcode.OK {
		t.Fatalf("legal complex task key rejected: code=%d out=%s", code, out.String())
	}
	if lastTask != legal {
		t.Fatalf("expected legal task key header %q, got %q", legal, lastTask)
	}

	invalids := []string{"bad key", "任务-1", strings.Repeat("a", 129)}
	for _, bad := range invalids {
		hits.Store(0)
		out.Reset()
		code := app.Execute(context.Background(), []string{"--task", bad, "credits", "summary"})
		if code != exitcode.InvalidArgs {
			t.Fatalf("invalid task %q: expected exit 2, got %d out=%s", bad, code, out.String())
		}
		if hits.Load() != 0 {
			t.Fatalf("invalid task %q must not send HTTP requests, hits=%d", bad, hits.Load())
		}
	}
}

func TestTaskListAndBillingCommands(t *testing.T) {
	var lastLimit string
	var lastTaskQuery string
	var lastRawQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okResp := func(data any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "OK", "data": data})
		}
		switch r.URL.Path {
		case "/v1/open/tasks":
			lastLimit = r.URL.Query().Get("limit")
			okResp(map[string]any{
				"items": []map[string]any{{
					"taskKey":    "remake:2026-12-21/u-1",
					"jobCount":   3,
					"firstJobAt": "2026-12-21T12:00:00Z",
					"lastJobAt":  "2026-12-21T12:05:00Z",
				}},
			})
		case "/v1/open/tasks/billing":
			lastTaskQuery = r.URL.Query().Get("task")
			lastRawQuery = r.URL.RawQuery
			okResp(map[string]any{
				"taskKey":             lastTaskQuery,
				"totalJobs":           3,
				"succeededJobs":       1,
				"failedJobs":          0,
				"cancelledJobs":       0,
				"activeJobs":          2,
				"activeHeldCredits":   20,
				"capturedCredits":     30,
				"releasedHoldCredits": 30,
				"reversedCredits":     10,
				"netSpentCredits":     20,
				"truncated":           false,
				"byType": []map[string]any{{
					"type":              "IMAGE_GENERATE",
					"jobCount":          3,
					"activeHeldCredits": 20,
					"capturedCredits":   30,
					"reversedCredits":   10,
					"netSpentCredits":   20,
				}},
				"jobs": []map[string]any{{
					"jobId":               "123",
					"parentJobId":         "100",
					"type":                "IMAGE_GENERATE",
					"status":              "SUCCEEDED",
					"bizType":             "PDP",
					"bizId":               "456",
					"modelCode":           "gemini-nano-banana-3",
					"holdAmount":          40,
					"activeHeldCredits":   0,
					"capturedCredits":     30,
					"releasedHoldCredits": 10,
					"reversedCredits":     10,
					"netSpentCredits":     20,
					"jobDeleted":          false,
					"createdAt":           "2026-12-21T12:00:00Z",
					"finishedAt":          "2026-12-21T12:01:00Z",
				}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_task_billing",
	})

	if code := app.Execute(context.Background(), []string{"task", "list", "--limit", "10"}); code != exitcode.OK {
		t.Fatalf("task list failed: code=%d out=%s", code, out.String())
	}
	if lastLimit != "10" {
		t.Fatalf("expected limit=10, got %q", lastLimit)
	}
	env := decodeEnvelope(t, out)
	data, _ := env.Data.(map[string]any)
	items, _ := data["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected one task list item, got %+v", env.Data)
	}
	item, _ := items[0].(map[string]any)
	if item["taskKey"] != "remake:2026-12-21/u-1" || item["jobCount"] != float64(3) {
		t.Fatalf("unexpected task list item: %+v", item)
	}

	for _, badLimit := range []string{"0", "101"} {
		out.Reset()
		if code := app.Execute(context.Background(), []string{"task", "list", "--limit", badLimit}); code != exitcode.InvalidArgs {
			t.Fatalf("task list --limit %s: expected exit 2, got %d out=%s", badLimit, code, out.String())
		}
	}

	taskKey := "remake:2026-12-21/u-1"
	out.Reset()
	if code := app.Execute(context.Background(), []string{"task", "billing", taskKey}); code != exitcode.OK {
		t.Fatalf("task billing failed: code=%d out=%s", code, out.String())
	}
	if lastTaskQuery != taskKey {
		t.Fatalf("expected decoded task query %q, got %q", taskKey, lastTaskQuery)
	}
	wantQuery := url.Values{"task": {taskKey}}.Encode()
	if lastRawQuery != wantQuery {
		t.Fatalf("expected URL-encoded billing query %q, got %q", wantQuery, lastRawQuery)
	}
	billEnv := decodeEnvelope(t, out)
	bill, _ := billEnv.Data.(map[string]any)
	if bill["netSpentCredits"] != float64(20) || bill["totalJobs"] != float64(3) {
		t.Fatalf("unexpected billing aggregates: %+v", bill)
	}
	byType, _ := bill["byType"].([]any)
	jobs, _ := bill["jobs"].([]any)
	if len(byType) != 1 || len(jobs) != 1 {
		t.Fatalf("expected byType/jobs in billing payload, got %+v", bill)
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"task", "billing", "bad key"}); code != exitcode.InvalidArgs {
		t.Fatalf("illegal billing taskKey: expected exit 2, got %d out=%s", code, out.String())
	}
}
