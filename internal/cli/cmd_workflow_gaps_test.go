package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestWorkflowGapCommandsContracts(t *testing.T) {
	recorded := make(map[string]map[string]any)
	recordedHeaders := make(map[string]http.Header)
	var aiTaskPolls atomic.Int32

	var srv *httptest.Server
	var assetsQuery url.Values
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okResp := func(traceID string, data any) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"message": "",
				"traceId": traceID,
				"data":    data,
			})
		}

		decodeBody := func(key string) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorded[key] = body
			recordedHeaders[key] = r.Header.Clone()
		}

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/ai-tasks/task-ai-1":
			if aiTaskPolls.Add(1) == 1 {
				okResp("tr-ai-1", map[string]any{"taskId": "task-ai-1", "status": "RUNNING"})
				return
			}
			okResp("tr-ai-2", map[string]any{"taskId": "task-ai-1", "status": "SUCCEEDED", "result": map[string]any{"planId": "p-7"}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/ai-tasks/task-ai-stuck":
			okResp("tr-ai-stuck", map[string]any{"taskId": "task-ai-stuck", "status": "RUNNING"})

		case r.Method == http.MethodGet && r.URL.Path == "/v1/products":
			okResp("tr-prod-list", map[string]any{"items": []map[string]any{{"id": "prod-1", "name": "Serum"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/products":
			decodeBody("product_create")
			okResp("tr-prod-create", map[string]any{"id": "prod-2", "name": "Cream"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/products/selling-points/generate-jobs":
			decodeBody("product_sp")
			okResp("tr-prod-sp", map[string]any{"taskId": "task-sp-1", "status": "SUCCEEDED", "result": map[string]any{"sellingPoints": []string{"Hydrating"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/products/prod-2/build-facts-jobs":
			okResp("tr-prod-bf", map[string]any{"taskId": "task-bf-1", "status": "SUCCEEDED", "result": map[string]any{"facts": map[string]any{"brand": "Pine"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/products/prod-2/confirm-facts":
			decodeBody("product_cf")
			okResp("tr-prod-cf", map[string]any{"id": "prod-2", "factsConfirmed": true})

		case r.Method == http.MethodGet && r.URL.Path == "/v1/characters":
			okResp("tr-char-list", map[string]any{"items": []map[string]any{{"id": "char-1", "name": "Luna"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/characters":
			decodeBody("char_create")
			okResp("tr-char-create", map[string]any{"id": "char-2", "name": "Nova"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/characters/voices":
			okResp("tr-char-voices", []map[string]any{{"id": "v-1", "lang": r.URL.Query().Get("lang")}})

		case r.Method == http.MethodPost && r.URL.Path == "/v1/remakes/managed/rmk-9/jianying-draft":
			decodeBody("remake_jy")
			okResp("tr-rmk-jy", map[string]any{"archiveUrl": "https://cdn.example/rmk-9.zip"})

		case r.Method == http.MethodGet && r.URL.Path == "/v1/videos/translations/job-tr-1/subtitle":
			okResp("tr-sub", map[string]any{"jobId": "job-tr-1", "url": srv.URL + "/files/en.srt", "filename": "en.srt"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/videos/translate/tasks/mt-9/audio":
			okResp("tr-aud", map[string]any{"taskId": "mt-9", "cdnUrl": srv.URL + "/files/dub.mp3", "filename": "dub.mp3"})
		case r.Method == http.MethodGet && r.URL.Path == "/files/en.srt":
			w.Header().Set("Content-Type", "application/x-subrip")
			_, _ = w.Write([]byte("1\n00:00:00,000 --> 00:00:02,000\nHello\n"))
		case r.Method == http.MethodGet && r.URL.Path == "/files/dub.mp3":
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte("fake-mp3-audio"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos/translate/tasks/mt-9/review/reopen":
			okResp("tr-mt-reopen", map[string]any{"id": "mt-9", "status": "REVIEWING"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos/translate/tasks/mt-9/review/cancel":
			okResp("tr-mt-cancel", map[string]any{"id": "mt-9", "status": "CANCELLED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos/translate/tasks/mt-9/resume":
			decodeBody("mt_resume")
			okResp("tr-mt-resume", map[string]any{"id": "mt-9", "status": "DUBBING"})

		case r.Method == http.MethodPost && r.URL.Path == "/v1/drama/projects":
			decodeBody("drama_create")
			okResp("tr-dr-create", map[string]any{"id": "dr-10", "title": "Star Echo"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drama/projects/dr-10/bible/generate":
			okResp("tr-dr-bible", map[string]any{"id": "job-dr-bible", "status": "QUEUED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drama/projects/dr-10/episodes/1/script/generate":
			okResp("tr-dr-script", map[string]any{"id": "job-dr-script", "status": "QUEUED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drama/projects/dr-10/episodes/1/storyboard/generate":
			okResp("tr-dr-board", map[string]any{"id": "job-dr-board", "status": "QUEUED"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/drama/projects/dr-10/episodes/1/shots/S01/video-spec":
			okResp("tr-dr-spec", map[string]any{"shotId": "S01", "prompt": "dolly in"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drama/projects/dr-10/jobs/image":
			decodeBody("drama_shot_image")
			okResp("tr-dr-img", map[string]any{"id": "job-dr-img", "status": "QUEUED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drama/projects/dr-10/jobs/tts":
			decodeBody("drama_shot_tts")
			okResp("tr-dr-tts", map[string]any{"id": "job-dr-tts", "status": "QUEUED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drama/projects/dr-10/jobs/video":
			decodeBody("drama_shot_video")
			okResp("tr-dr-vid", map[string]any{"id": "job-dr-vid", "status": "QUEUED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drama/projects/dr-10/jobs/lipsync":
			decodeBody("drama_shot_lip")
			okResp("tr-dr-lip", map[string]any{"id": "job-dr-lip", "status": "QUEUED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drama/projects/dr-10/jobs/transcribe":
			decodeBody("drama_shot_asr")
			okResp("tr-dr-asr", map[string]any{"id": "job-dr-asr", "status": "QUEUED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drama/projects/dr-10/jobs/export":
			decodeBody("drama_compose")
			okResp("tr-dr-exp", map[string]any{"id": "job-dr-exp", "status": "QUEUED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drama/projects/dr-10/episodes/1/jianying-draft":
			decodeBody("drama_jy")
			okResp("tr-dr-jy", map[string]any{"archiveUrl": "https://cdn.example/ep1.zip"})

		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos/erase":
			decodeBody("vid_erase")
			okResp("tr-v-erase", map[string]any{"id": "job-v-erase", "status": "QUEUED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos/enhance":
			decodeBody("vid_enhance")
			okResp("tr-v-enhance", map[string]any{"id": "job-v-enhance", "status": "QUEUED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos/trim":
			decodeBody("vid_trim")
			okResp("tr-v-trim", map[string]any{"id": "job-v-trim", "status": "QUEUED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos/reframe":
			decodeBody("vid_reframe")
			okResp("tr-v-reframe", map[string]any{"id": "job-v-reframe", "status": "QUEUED"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos/dub/preflight":
			decodeBody("voice_preflight")
			okResp("tr-v-pf", map[string]any{"ok": true})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/videos/dub/condense":
			decodeBody("voice_condense")
			okResp("tr-v-cd", map[string]any{"srt": "1\n00:00:00,000 --> 00:00:01,000\nHi\n"})

		case r.Method == http.MethodGet && r.URL.Path == "/v1/assets":
			assetsQuery = r.URL.Query()
			okResp("tr-ast-list", map[string]any{"items": []map[string]any{{"id": "ast-1"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/assets/ast-1":
			okResp("tr-ast-get", map[string]any{"id": "ast-1", "kind": "VIDEO"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/assets/ast-1/promote":
			okResp("tr-ast-promote", map[string]any{"id": "ast-1", "permanent": true})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/assets/ast-1":
			okResp("tr-ast-del", nil)

		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, errOut, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType:     auth.AuthTypeOAuth,
		AccessToken:  "cli-oauth-tok",
		RefreshToken: "cli-refresh-tok",
		ExpiresAt:    app.Clock.Now().Add(1 * time.Hour),
	})
	runOK := func(args ...string) map[string]any {
		t.Helper()
		out.Reset()
		errOut.Reset()
		if code := app.Execute(context.Background(), args); code != exitcode.OK {
			t.Fatalf("%v failed: code=%d stdout=%s stderr=%s", args, code, out.String(), errOut.String())
		}
		var env map[string]any
		if err := json.Unmarshal(out.Bytes(), &env); err != nil {
			t.Fatalf("%v invalid json: %v raw=%s", args, err, out.String())
		}
		return env
	}

	// 1. ai-task watch polls to SUCCEEDED and timeout gives actionable nextAction
	runOK("ai-task", "watch", "task-ai-1", "--interval", "1ms", "--timeout", "100ms")
	out.Reset()
	errOut.Reset()
	if code := app.Execute(context.Background(), []string{"ai-task", "watch", "task-ai-stuck", "--interval", "5ms", "--timeout", "5ms"}); code != exitcode.Timeout {
		t.Fatalf("expected timeout exit 20, got %d", code)
	}
	if !strings.Contains(out.String(), "pinepix ai-task watch task-ai-stuck") {
		t.Fatalf("expected actionable ai-task watch nextAction in stdout, got: %s", out.String())
	}

	// 2. product & character
	runOK("product", "list", "--keyword", "serum")
	runOK("product", "create", "--name", "Cream", "--image", "101", "--selling-point", "Light")
	if recorded["product_create"]["name"] != "Cream" {
		t.Fatalf("unexpected product create payload: %#v", recorded["product_create"])
	}
	runOK("product", "selling-points", "--product-id", "prod-2")
	runOK("product", "build-facts", "prod-2")
	runOK("product", "confirm-facts", "prod-2", "--facts", `{"brand":"Pine"}`)
	runOK("character", "list")
	runOK("character", "create", "--name", "Nova", "--main-asset", "301")
	runOK("character", "voices", "--lang", "en")

	// 3. remake export-jianying
	runOK("remake", "export-jianying", "rmk-9", "--target", "capcut")

	// 4. translate download (single subtitle + multi audio via cdnUrl fallback) & multi lifecycle
	subOut := filepath.Join(t.TempDir(), "en.srt")
	runOK("translate", "download", "job-tr-1", "--type", "subtitle", "--out", subOut)
	if b, err := os.ReadFile(subOut); err != nil || !strings.Contains(string(b), "Hello") {
		t.Fatalf("unexpected downloaded subtitle: %q err=%v", string(b), err)
	}
	audOut := filepath.Join(t.TempDir(), "dub.mp3")
	runOK("translate", "download", "mt-9", "--multi", "--type", "audio", "--out", audOut)
	if b, err := os.ReadFile(audOut); err != nil || string(b) != "fake-mp3-audio" {
		t.Fatalf("unexpected downloaded audio: %q err=%v", string(b), err)
	}
	runOK("translate", "multi", "reopen", "mt-9")
	runOK("translate", "multi", "cancel", "mt-9")
	runOK("translate", "multi", "resume", "mt-9", "--expected-credits", "45", "--credit-ceiling", "50")
	if recordedHeaders["mt_resume"].Get("X-Credit-Ceiling") != "50" {
		t.Fatalf("expected X-Credit-Ceiling=50 on multi resume")
	}

	// 5. drama create, generate, shot, compose --clips-file, export-jianying, and push skipped reporting
	runOK("drama", "create", "--title", "Star Echo", "--kind", "STORY", "--source-type", "SCRIPT", "--source-file-id", "src-1")
	if recorded["drama_create"]["sourceFileId"] != "src-1" {
		t.Fatalf("unexpected drama create payload: %#v", recorded["drama_create"])
	}
	runOK("drama", "generate", "bible", "dr-10", "--no-wait")
	runOK("drama", "generate", "script", "dr-10", "--episode", "1", "--no-wait")
	runOK("drama", "generate", "storyboard", "dr-10", "--episode", "1", "--no-wait")
	runOK("drama", "shot", "video-spec", "dr-10", "--episode", "1", "--shot", "S01")
	runOK("drama", "shot", "image", "dr-10", "--episode", "1", "--subject", "S01", "--prompt", "neon alley", "--no-wait")
	runOK("drama", "shot", "tts", "dr-10", "--episode", "1", "--subject", "S01-l1", "--text", "Hi", "--voice-id", "v1", "--no-wait")
	runOK("drama", "shot", "video", "dr-10", "--episode", "1", "--subject", "S01", "--prompt", "pan", "--duration", "5", "--ref", "11", "--ref-character", "22", "--no-wait")
	refs, _ := recorded["drama_shot_video"]["referenceImages"].([]any)
	if len(refs) != 2 {
		t.Fatalf("expected 2 referenceImages (scene + character), got %#v", recorded["drama_shot_video"])
	}
	runOK("drama", "shot", "lipsync", "dr-10", "--episode", "1", "--subject", "S01", "--video", "100", "--audio", "200", "--duration", "4.5", "--no-wait")
	runOK("drama", "shot", "transcribe", "dr-10", "--episode", "1", "--subject", "S01", "--video", "100", "--duration", "5", "--no-wait")

	clipsFile := filepath.Join(t.TempDir(), "clips.json")
	if err := os.WriteFile(clipsFile, []byte(`[{"videoAssetId":100,"durationSeconds":5}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	runOK("drama", "compose", "dr-10", "--episode", "1", "--clips-file", clipsFile, "--no-wait")
	runOK("drama", "export-jianying", "dr-10", "--episode", "1", "--target", "jianying")

	// drama push without version must surface in skipped instead of silently disappearing
	ws := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ws, "cast"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, "cast", "bible.json"), []byte(`{"bible":{"logline":"no version"}}`), 0o644)
	pushEnv := runOK("drama", "push", "dr-10", "--dir", ws, "--dry-run")
	dataMap := pushEnv["data"].(map[string]any)
	skipped := dataMap["skipped"].([]any)
	if len(skipped) != 1 {
		t.Fatalf("expected 1 skipped artifact when version is missing, got %#v", dataMap)
	}

	// 6. video post-processing & voice preflight/condense
	runOK("video", "erase", "--video", "501", "--method", "AUTO", "--no-wait")
	runOK("video", "enhance", "--video", "501", "--target", "1080p", "--no-wait")
	runOK("video", "trim", "--video", "501", "--start-ms", "1000", "--end-ms", "4000", "--no-wait")
	if code := app.Execute(context.Background(), []string{"video", "trim", "--video", "501", "--start-ms", "5000", "--end-ms", "4000"}); code != exitcode.InvalidArgs {
		t.Fatalf("expected exit 2 when end-ms <= start-ms, got %d", code)
	}
	runOK("video", "reframe", "--video", "501", "--aspect-ratio", "9:16", "--no-wait")
	runOK("voice", "preflight", "--video", "501", "--language", "en", "--text", "Hello world")
	runOK("voice", "condense", "--video", "501", "--language", "en", "--text", "Hello world")

	// 7. media library & delete confirmation gate
	runOK("media", "list", "--kind", "VIDEO")
	if assetsQuery.Has("background") {
		t.Fatalf("background must be sent only when set: %v", assetsQuery)
	}
	runOK("media", "list", "--source-job-type", "audio_tts,VIDEO_DUB", "--source-biz-type", "drama", "--background=false")
	if assetsQuery.Get("background") != "false" || assetsQuery.Get("sourceBizType") != "drama" ||
		strings.Join(assetsQuery["sourceJobType"], ",") != "AUDIO_TTS,VIDEO_DUB" {
		t.Fatalf("unexpected media list filters: %v", assetsQuery)
	}
	runOK("media", "get", "ast-1")
	runOK("media", "promote", "ast-1")
	if code := app.Execute(context.Background(), []string{"media", "delete", "ast-1"}); code != exitcode.ConfirmationRequired {
		t.Fatalf("expected exit 10 without --yes on media delete, got %d", code)
	}
	runOK("media", "delete", "ast-1", "--yes")
}
