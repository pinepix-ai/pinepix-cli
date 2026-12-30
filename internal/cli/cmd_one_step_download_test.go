package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestOneStepGenerateAndDownload(t *testing.T) {
	var imgPolls atomic.Int32
	var vidPolls atomic.Int32

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/images/generations":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if n, _ := body["n"].(float64); n == 2 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": "OK",
					"data": map[string]any{
						"jobId":  "job-img-multi",
						"status": "SUCCEEDED",
						"result": map[string]any{"assetIds": []string{"asset-m1", "asset-m2"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"jobId": "job-img-1", "status": "RUNNING"},
			})
		case "/v1/images/edits":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"jobId": "job-edit-1", "status": "SUCCEEDED", "result": map[string]any{"assetIds": []string{"asset-edit-1"}}},
			})
		case "/v1/images/outpaint":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"jobId": "job-outpaint-1", "status": "SUCCEEDED", "result": map[string]any{"assetIds": []string{"asset-outpaint-1"}}},
			})
		case "/v1/images/remove-background":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"jobId": "job-rmbg-1", "status": "SUCCEEDED", "result": map[string]any{"assetIds": []string{"asset-rmbg-1"}}},
			})
		case "/v1/videos/generations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"jobId": "job-vid-1", "status": "RUNNING"},
			})
		case "/v1/jobs/job-img-1":
			if imgPolls.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": "OK",
					"data": map[string]any{"id": "job-img-1", "status": "RUNNING", "progress": 50},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"id":     "job-img-1",
					"status": "SUCCEEDED",
					"result": map[string]any{"assetIds": []string{"asset-img-1"}},
				},
			})
		case "/v1/jobs/job-vid-1":
			if vidPolls.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": "OK",
					"data": map[string]any{"id": "job-vid-1", "status": "RUNNING", "progress": 30},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"id":     "job-vid-1",
					"status": "SUCCEEDED",
					"result": map[string]any{"assetIds": []string{"asset-vid-1"}},
				},
			})
		case "/v1/assets/asset-img-1/download",
			"/v1/assets/asset-edit-1/download",
			"/v1/assets/asset-outpaint-1/download",
			"/v1/assets/asset-rmbg-1/download",
			"/v1/assets/asset-m1/download",
			"/v1/assets/asset-m2/download",
			"/v1/assets/asset-vid-1/download":
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/assets/"), "/download")
			mimeType := "image/png"
			if strings.HasPrefix(id, "asset-vid-") {
				mimeType = "video/mp4"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"downloadUrl": srv.URL + "/files/" + id,
					"mimeType":    mimeType,
				},
			})
		default:
			if strings.HasPrefix(r.URL.Path, "/files/") {
				_, _ = w.Write([]byte("payload:" + strings.TrimPrefix(r.URL.Path, "/files/")))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_one_step_download",
	})

	dir := t.TempDir()

	// 1. image run --out: submit + poll + atomic download in one command.
	imgOut := filepath.Join(dir, "gift.png")
	out.Reset()
	code := app.Execute(context.Background(), []string{
		"image", "run",
		"--model", "gemini-nano-banana-3",
		"--prompt", "gift box design",
		"--resolution", "2K",
		"--out", imgOut,
	})
	if code != exitcode.OK {
		t.Fatalf("image run --out failed: exit=%d stdout=%s", code, out.String())
	}
	env := decodeEnvelope(t, out)
	dataMap, _ := env.Data.(map[string]any)
	dlMap, _ := dataMap["download"].(map[string]any)
	if dlMap["assetId"] != "asset-img-1" || dlMap["jobId"] != "job-img-1" {
		t.Fatalf("unexpected download payload: %+v", dlMap)
	}
	raw, err := os.ReadFile(imgOut)
	if err != nil || string(raw) != "payload:asset-img-1" {
		t.Fatalf("unexpected downloaded image content=%q err=%v", string(raw), err)
	}

	// 2. image run --count 2 --out-dir: multi-image one-step download.
	multiDir := filepath.Join(dir, "multi")
	out.Reset()
	code = app.Execute(context.Background(), []string{
		"image", "run",
		"--model", "gemini-nano-banana-3",
		"--prompt", "two variants",
		"--count", "2",
		"--out-dir", multiDir,
	})
	if code != exitcode.OK {
		t.Fatalf("image run --out-dir failed: exit=%d stdout=%s", code, out.String())
	}
	env = decodeEnvelope(t, out)
	dataMap, _ = env.Data.(map[string]any)
	if dataMap["count"] != float64(2) || dataMap["outDir"] != multiDir {
		t.Fatalf("unexpected multi-image download data: %+v", dataMap)
	}
	entries, err := os.ReadDir(multiDir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected 2 downloaded files in %s, got %d err=%v", multiDir, len(entries), err)
	}

	// 3. image edit / outpaint / remove-bg / video run --out.
	cases := []struct {
		args    []string
		outFile string
		want    string
	}{
		{
			args:    []string{"image", "edit", "--model", "gemini-nano-banana-3", "--source", "src-1", "--prompt", "swap plug", "--out", filepath.Join(dir, "edit.png")},
			outFile: filepath.Join(dir, "edit.png"),
			want:    "payload:asset-edit-1",
		},
		{
			args:    []string{"image", "outpaint", "--source", "src-1", "--aspect-ratio", "16:9", "--out", filepath.Join(dir, "outpaint.png")},
			outFile: filepath.Join(dir, "outpaint.png"),
			want:    "payload:asset-outpaint-1",
		},
		{
			args:    []string{"image", "remove-bg", "--source", "src-1", "--out", filepath.Join(dir, "rmbg.png")},
			outFile: filepath.Join(dir, "rmbg.png"),
			want:    "payload:asset-rmbg-1",
		},
		{
			args:    []string{"video", "run", "--model", "seedance-2.0", "--prompt", "orbit shot", "--out", filepath.Join(dir, "clip.mp4")},
			outFile: filepath.Join(dir, "clip.mp4"),
			want:    "payload:asset-vid-1",
		},
	}
	for _, tc := range cases {
		out.Reset()
		if code := app.Execute(context.Background(), tc.args); code != exitcode.OK {
			t.Fatalf("args=%v failed: exit=%d stdout=%s", tc.args, code, out.String())
		}
		got, err := os.ReadFile(tc.outFile)
		if err != nil || string(got) != tc.want {
			t.Fatalf("args=%v expected %q in %s, got %q err=%v", tc.args, tc.want, tc.outFile, string(got), err)
		}
	}
}

func TestJobWatchWithInlineDownload(t *testing.T) {
	var polls atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/jobs/job-watch-1":
			if polls.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": "OK",
					"data": map[string]any{"id": "job-watch-1", "status": "RUNNING"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"id":     "job-watch-1",
					"status": "SUCCEEDED",
					"result": map[string]any{"assetIds": []string{"asset-w1", "asset-w2"}},
				},
			})
		case "/v1/assets/asset-w1/download", "/v1/assets/asset-w2/download":
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/assets/"), "/download")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"downloadUrl": srv.URL + "/files/" + id, "mimeType": "image/jpeg"},
			})
		default:
			if strings.HasPrefix(r.URL.Path, "/files/") {
				_, _ = w.Write([]byte("watch:" + strings.TrimPrefix(r.URL.Path, "/files/")))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_watch_download",
	})

	dir := t.TempDir()
	singleOut := filepath.Join(dir, "w1.jpg")
	out.Reset()
	if code := app.Execute(context.Background(), []string{"job", "watch", "job-watch-1", "--out", singleOut}); code != exitcode.OK {
		t.Fatalf("job watch --out failed: exit=%d stdout=%s", code, out.String())
	}
	env := decodeEnvelope(t, out)
	dataMap, _ := env.Data.(map[string]any)
	if dataMap["jobId"] != "job-watch-1" || dataMap["status"] != "SUCCEEDED" {
		t.Fatalf("expected jobId/status in job watch --out data, got %+v", dataMap)
	}
	if got, err := os.ReadFile(singleOut); err != nil || string(got) != "watch:asset-w1" {
		t.Fatalf("unexpected watch --out file: %q err=%v", string(got), err)
	}

	multiDir := filepath.Join(dir, "watch-multi")
	out.Reset()
	if code := app.Execute(context.Background(), []string{"job", "watch", "job-watch-1", "--out-dir", multiDir}); code != exitcode.OK {
		t.Fatalf("job watch --out-dir failed: exit=%d stdout=%s", code, out.String())
	}
	entries, err := os.ReadDir(multiDir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected 2 files from job watch --out-dir, got %d err=%v", len(entries), err)
	}
}

func TestOneStepDownloadValidationAndRecoveryHints(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/v1/images/generations":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch body["prompt"] {
			case "fail-job":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": "OK",
					"data": map[string]any{"jobId": "job-failed", "status": "FAILED", "errorCode": "UPSTREAM_ERROR", "errorMessage": "boom"},
				})
			case "fail-download":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": "OK",
					"data": map[string]any{"jobId": "job-dl-fail", "status": "SUCCEEDED", "result": map[string]any{"assetIds": []string{"asset-500"}}},
				})
			case "timeout-job":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": "OK",
					"data": map[string]any{"jobId": "job-slow", "status": "RUNNING"},
				})
			}
		case "/v1/jobs/job-slow":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"id": "job-slow", "status": "RUNNING", "progress": 10},
			})
		case "/v1/assets/asset-500/download":
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "INTERNAL_ERROR", "message": "cos sign failed"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_one_step_recovery",
	})

	dir := t.TempDir()

	// Validation errors must exit 2 before sending any HTTP request.
	invalidCases := [][]string{
		{"image", "run", "--model", "m", "--prompt", "hi", "--no-wait", "--out", filepath.Join(dir, "a.png")},
		{"image", "run", "--model", "m", "--prompt", "hi", "--no-wait", "--out-dir", dir},
		{"image", "run", "--model", "m", "--prompt", "hi", "--out", filepath.Join(dir, "a.png"), "--out-dir", dir},
		{"video", "run", "--model", "m", "--prompt", "hi", "--no-wait", "--out", filepath.Join(dir, "a.mp4")},
		{"job", "watch", "job-1", "--out", filepath.Join(dir, "a.png"), "--out-dir", dir},
	}
	for _, args := range invalidCases {
		out.Reset()
		if code := app.Execute(context.Background(), args); code != exitcode.InvalidArgs {
			t.Fatalf("args=%v expected exit 2, got %d stdout=%s", args, code, out.String())
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("flag validation must not issue HTTP requests, got %d", requests.Load())
	}

	// Failed job with --out must exit 1 and not create the file.
	failPath := filepath.Join(dir, "should-not-exist.png")
	out.Reset()
	if code := app.Execute(context.Background(), []string{"image", "run", "--model", "m", "--prompt", "fail-job", "--out", failPath}); code != exitcode.GeneralError {
		t.Fatalf("failed job expected exit 1, got %d stdout=%s", code, out.String())
	}
	if _, err := os.Stat(failPath); !os.IsNotExist(err) {
		t.Fatalf("failed job must not write output file %s", failPath)
	}

	// Succeeded job whose download fails must return jobId + downloaded=false + job download nextAction.
	dlFailPath := filepath.Join(dir, "dl-fail.png")
	out.Reset()
	if code := app.Execute(context.Background(), []string{"image", "run", "--model", "m", "--prompt", "fail-download", "--out", dlFailPath}); code != exitcode.GeneralError {
		t.Fatalf("download failure expected exit 1, got %d stdout=%s", code, out.String())
	}
	env := decodeEnvelope(t, out)
	details, _ := env.Error.Details.(map[string]any)
	if env.Error == nil || details["jobId"] != "job-dl-fail" || details["downloaded"] != false {
		t.Fatalf("download failure must preserve jobId and downloaded=false, got %+v", env.Error)
	}
	nextAction, _ := details["nextAction"].(string)
	if !strings.Contains(nextAction, "pinepix job download job-dl-fail --out "+dlFailPath) {
		t.Fatalf("expected job download recovery hint, got %q", nextAction)
	}

	// Timed-out wait with --out must exit 20 and point nextAction to `job watch ... --out ...`.
	slowPath := filepath.Join(dir, "slow.png")
	out.Reset()
	if code := app.Execute(context.Background(), []string{"image", "run", "--model", "m", "--prompt", "timeout-job", "--timeout", "4s", "--interval", "2s", "--out", slowPath}); code != exitcode.Timeout {
		t.Fatalf("timeout expected exit 20, got %d stdout=%s", code, out.String())
	}
	env = decodeEnvelope(t, out)
	timeoutDetails, _ := env.Error.Details.(map[string]any)
	nextAction, _ = timeoutDetails["nextAction"].(string)
	if !strings.Contains(nextAction, "pinepix job watch job-slow --out "+slowPath) {
		t.Fatalf("expected job watch --out recovery hint, got %q", nextAction)
	}
}
