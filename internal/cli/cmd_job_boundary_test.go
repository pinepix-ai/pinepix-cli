package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestJobDownloadNotReadyAndMissingOutputs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/jobs/job-running":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"id": "job-running", "status": "RUNNING", "progress": 20},
			})
		case "/v1/jobs/job-empty":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"id": "job-empty", "status": "SUCCEEDED"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_job_download_boundary",
	})

	dst := filepath.Join(t.TempDir(), "out.mp4")
	out.Reset()
	if code := app.Execute(context.Background(), []string{"job", "download", "job-running", "--out", dst}); code != exitcode.Timeout {
		t.Fatalf("running job download must exit 20, got %d stdout=%s", code, out.String())
	}
	env := decodeEnvelope(t, out)
	if env.Error == nil || env.Error.Code != "JOB_NOT_READY" {
		t.Fatalf("expected JOB_NOT_READY, got %+v", env.Error)
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"job", "download", "job-empty", "--out", dst}); code != exitcode.GeneralError {
		t.Fatalf("succeeded job without outputs must exit 1, got %d stdout=%s", code, out.String())
	}
	env = decodeEnvelope(t, out)
	if env.Error == nil || env.Error.Code != "NO_DOWNLOAD_URL" {
		t.Fatalf("expected NO_DOWNLOAD_URL, got %+v", env.Error)
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"job", "download", "job-running", "--all", "--out-dir", t.TempDir()}); code != exitcode.Timeout {
		t.Fatalf("running job download --all must exit 20, got %d stdout=%s", code, out.String())
	}
}

func TestIsSameOriginStrictChecks(t *testing.T) {
	cases := []struct {
		target string
		base   string
		want   bool
	}{
		{"https://api.pinepix.ai/files/a.mp4", "https://api.pinepix.ai", true},
		{"HTTPS://API.PINEPIX.AI:443/files/a.mp4", "https://api.pinepix.ai", true},
		{"http://127.0.0.1:80/files/a.mp4", "http://127.0.0.1", true},
		{"http://[::1]:8080/a.mp4", "http://[::1]:8080", true},
		{"https://api.pinepix.ai.evil.example/files/a.mp4", "https://api.pinepix.ai", false},
		{"https://api.pinepix.ai@evil.example/files/a.mp4", "https://api.pinepix.ai", false},
		{"https://user:pass@api.pinepix.ai/files/a.mp4", "https://api.pinepix.ai", false},
		{"https://api.pinepix.ai:8443/files/a.mp4", "https://api.pinepix.ai", false},
		{"http://api.pinepix.ai/files/a.mp4", "https://api.pinepix.ai", false},
		{"file:///etc/passwd", "https://api.pinepix.ai", false},
		{"/files/a.mp4", "https://api.pinepix.ai", false},
	}
	for _, tc := range cases {
		if got := isSameOrigin(tc.target, tc.base); got != tc.want {
			t.Errorf("isSameOrigin(%q, %q) = %v, want %v", tc.target, tc.base, got, tc.want)
		}
	}
}

func TestJobDownloadAuthHeaderRespectsSameOrigin(t *testing.T) {
	var sameOriginAuth atomic.Value
	var foreignAuth atomic.Value

	foreignSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreignAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write([]byte("foreign-mp4-bytes"))
	}))
	defer foreignSrv.Close()

	var apiSrv *httptest.Server
	apiSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/jobs/job-same":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"id":          "job-same",
					"status":      "SUCCEEDED",
					"downloadUrl": apiSrv.URL + "/files/same.mp4",
				},
			})
		case "/v1/jobs/job-foreign":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"id":          "job-foreign",
					"status":      "SUCCEEDED",
					"downloadUrl": foreignSrv.URL + "/files/foreign.mp4",
				},
			})
		case "/files/same.mp4":
			sameOriginAuth.Store(r.Header.Get("Authorization"))
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("same-mp4-bytes"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer apiSrv.Close()

	app, out, _, credStore, _ := newTestApp(t, apiSrv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_same_origin_secret",
	})

	dir := t.TempDir()
	out.Reset()
	if code := app.Execute(context.Background(), []string{"job", "download", "job-same", "--out", filepath.Join(dir, "same.mp4")}); code != exitcode.OK {
		t.Fatalf("same-origin download failed: code=%d stdout=%s", code, out.String())
	}
	if got, _ := sameOriginAuth.Load().(string); got != "Bearer pk_live_same_origin_secret" {
		t.Fatalf("same-origin download must attach Authorization header, got %q", got)
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"job", "download", "job-foreign", "--out", filepath.Join(dir, "foreign.mp4")}); code != exitcode.OK {
		t.Fatalf("foreign-origin download failed: code=%d stdout=%s", code, out.String())
	}
	if got, _ := foreignAuth.Load().(string); got != "" {
		t.Fatalf("non-same-origin download must NOT send Authorization header, got %q", got)
	}
}
