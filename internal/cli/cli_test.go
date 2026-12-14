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

	// 3. estimate merges --inputs with top-level flags and maps normal/standard -> NORMAL, slow -> SLOW
	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"estimate", "--type", "video", "--model", "seedance-2.0", "--channel", "slow",
		"--resolution", "1080p", "--inputs", `{"duration":5,"aspectRatio":"9:16","count":2}`,
	}); code != exitcode.OK {
		t.Fatalf("estimate failed: code=%d out=%s", code, out.String())
	}
	est := recorded["estimate"]
	if est["type"] != "video" || est["model"] != "seedance-2.0" || est["channel"] != "SLOW" ||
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
		"image", "run", "--prompt", "amber bottle", "--model", "seedream", "--resolution", "2K",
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

	// 5. video run exact DTO keys + channel normalization (standard/normal -> NORMAL, slow -> SLOW) + resolution
	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"video", "run", "--model", "seedance-2.0", "--prompt", "orbit shot",
		"--duration", "10", "--aspect-ratio", "16:9", "--resolution", "1080p",
		"--channel", "slow", "--first-frame", "ff-1", "--last-frame", "lf-2", "--no-wait",
	}); code != exitcode.OK {
		t.Fatalf("video run failed: code=%d out=%s", code, out.String())
	}
	vid := recorded["video_gen"]
	if vid["durationSeconds"].(float64) != 10 || vid["channel"] != "SLOW" || vid["resolution"] != "1080p" ||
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

	// 6. voice list & voice dub
	out.Reset()
	if code := app.Execute(context.Background(), []string{"voice", "list"}); code != exitcode.OK {
		t.Fatalf("voice list failed: code=%d out=%s", code, out.String())
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"voice", "dub", "--video", "vid-99", "--voice-id", "v-01", "--text", "hello", "--no-wait"}); code != exitcode.OK {
		t.Fatalf("voice dub failed: code=%d out=%s", code, out.String())
	}
	if recorded["voice_dub"]["videoAssetId"] != "vid-99" || recorded["voice_dub"]["voiceId"] != "v-01" {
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
