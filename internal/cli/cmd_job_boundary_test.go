package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
