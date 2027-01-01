package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestJobWatchRetriesStructured5xxAnd429Errors(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/jobs/job-transient-5xx" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch attempts.Add(1) {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "SERVICE_UNAVAILABLE",
				"message": "temporary upstream unavailable",
				"traceId": "tr-503",
			})
		case 2:
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "INTERNAL_ERROR",
				"message": "transient db error",
				"traceId": "tr-500",
			})
		case 3:
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "VERIFICATION_CODE_TOO_FREQUENT",
				"message": "slow down",
				"traceId": "tr-429",
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"traceId": "tr-done",
				"data": map[string]any{
					"id":               "job-transient-5xx",
					"status":           "SUCCEEDED",
					"bizType":          "IMAGE",
					"bizId":            "900001",
					"estimatedSeconds": 15,
					"cancellable":      false,
				},
			})
		}
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_retry_5xx",
	})

	if code := app.Execute(context.Background(), []string{"job", "watch", "job-transient-5xx", "--interval", "1s", "--timeout", "1m"}); code != exitcode.OK {
		t.Fatalf("expected job watch to recover after structured 503/500/429, got exit=%d stdout=%s", code, out.String())
	}
	if attempts.Load() != 4 {
		t.Fatalf("expected 4 poll attempts, got %d", attempts.Load())
	}
	env := decodeEnvelope(t, out)
	data, _ := env.Data.(map[string]any)
	if data["bizType"] != "IMAGE" || data["bizId"] != "900001" || data["cancellable"] != false {
		t.Fatalf("expected extended job fields in response, got %+v", data)
	}
}

func TestHighRiskBusinessErrorExitCodes(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		errCode  string
		wantExit int
		endpoint string
		args     []string
	}{
		{
			name:     "AI_CONTENT_BLOCKED maps to PolicyBlocked 13",
			status:   http.StatusUnprocessableEntity,
			errCode:  "AI_CONTENT_BLOCKED",
			wantExit: exitcode.PolicyBlocked,
			endpoint: "/v1/images/generations",
			args:     []string{"image", "run", "--model", "m", "--prompt", "blocked", "--no-wait"},
		},
		{
			name:     "REMAKE_OVERWRITE_CONFIRM_REQUIRED maps to ConfirmationRequired 10",
			status:   http.StatusConflict,
			errCode:  "REMAKE_OVERWRITE_CONFIRM_REQUIRED",
			wantExit: exitcode.ConfirmationRequired,
			endpoint: "/v1/remakes/7/analyze",
			args:     []string{"remake", "step", "analyze", "7", "--no-wait"},
		},
		{
			name:     "CHARACTER_PRICE_CHANGED maps to ConfirmationRequired 10",
			status:   http.StatusConflict,
			errCode:  "CHARACTER_PRICE_CHANGED",
			wantExit: exitcode.ConfirmationRequired,
			endpoint: "/v1/characters",
			args:     []string{"character", "create", "--name", "Hero"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.endpoint {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    tc.errCode,
					"message": "business error",
					"traceId": "tr-err",
				})
			}))
			defer srv.Close()

			app, out, _, credStore, _ := newTestApp(t, srv.URL)
			_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
				AuthType: auth.AuthTypeAPIKey,
				APIKey:   "pk_live_exitcode_test",
			})

			code := app.Execute(context.Background(), tc.args)
			if code != tc.wantExit {
				t.Fatalf("expected exit %d, got %d stdout=%s", tc.wantExit, code, out.String())
			}
			env := decodeEnvelope(t, out)
			if env.Error == nil || env.Error.Code != tc.errCode || env.Error.ExitCode != tc.wantExit {
				t.Fatalf("unexpected error envelope: %+v", env.Error)
			}
		})
	}
}

func TestJobListStatusNormalizationAndValidation(t *testing.T) {
	var seenStatuses []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenStatuses = append(seenStatuses, r.URL.Query().Get("status"))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "OK",
			"data": map[string]any{"items": []any{}},
		})
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_job_status",
	})

	// Invalid statuses (including removed QUEUED) must exit 2 before sending HTTP requests.
	for _, bad := range []string{"QUEUED", "queued", "UNKNOWN"} {
		out.Reset()
		if code := app.Execute(context.Background(), []string{"job", "list", "--status", bad}); code != exitcode.InvalidArgs {
			t.Fatalf("status=%q expected exit 2, got %d stdout=%s", bad, code, out.String())
		}
	}
	if len(seenStatuses) != 0 {
		t.Fatalf("invalid statuses must not trigger HTTP requests, got %v", seenStatuses)
	}

	validInputs := []struct {
		raw  string
		want string
	}{
		{" pending ", "PENDING"},
		{"submitting", "SUBMITTING"},
		{"Running", "RUNNING"},
		{"needs_reconcile", "NEEDS_RECONCILE"},
		{"SUCCEEDED", "SUCCEEDED"},
		{"failed", "FAILED"},
		{"CANCELLED", "CANCELLED"},
	}
	for _, tc := range validInputs {
		out.Reset()
		if code := app.Execute(context.Background(), []string{"job", "list", "--status", tc.raw}); code != exitcode.OK {
			t.Fatalf("status=%q expected exit 0, got %d stdout=%s", tc.raw, code, out.String())
		}
	}
	wantAll := []string{"PENDING", "SUBMITTING", "RUNNING", "NEEDS_RECONCILE", "SUCCEEDED", "FAILED", "CANCELLED"}
	if !slices.Equal(seenStatuses, wantAll) {
		t.Fatalf("normalized statuses=%v, want %v", seenStatuses, wantAll)
	}
}

func TestJobDownloadInfersExtensionFromContentTypeHeader(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/jobs/job-ct":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"id":     "job-ct",
					"status": "SUCCEEDED",
					"result": map[string]any{"assetIds": []string{"a1", "a2", "a3", "a4", "a5"}},
				},
			})
		case "/v1/assets/a1/download", "/v1/assets/a2/download", "/v1/assets/a3/download", "/v1/assets/a4/download":
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/assets/"), "/download")
			// Server omits fileName and has no mimeType field.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"downloadUrl": srv.URL + "/blob/" + id,
				},
			})
		case "/v1/assets/a5/download":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"downloadUrl": srv.URL + "/blob/a5",
					"fileName":    "custom-shot.png",
				},
			})
		case "/blob/a1":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("png-data"))
		case "/blob/a2":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("mp4-data"))
		case "/blob/a3":
			w.Header().Set("Content-Type", "image/webp; charset=binary")
			_, _ = w.Write([]byte("webp-data"))
		case "/blob/a4":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("bin-data"))
		case "/blob/a5":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("named-data"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_dl_ct",
	})

	outDir := filepath.Join(t.TempDir(), "outputs")
	if code := app.Execute(context.Background(), []string{"job", "download", "job-ct", "--all", "--out-dir", outDir}); code != exitcode.OK {
		t.Fatalf("job download --all failed: exit=%d stdout=%s", code, out.String())
	}
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	want := []string{
		"05-custom-shot.png",
		"job-ct-01-a1.png",
		"job-ct-02-a2.mp4",
		"job-ct-03-a3.webp",
		"job-ct-04-a4.bin",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("downloaded filenames=%v, want %v", names, want)
	}
}

func TestModelSkillMarkdownDisplayNameResolution(t *testing.T) {
	mdDisplayName := renderModelSkillMarkdown("seedance-2.0", map[string]any{
		"models": []any{
			map[string]any{
				"code":     "seedance-2.0",
				"modality": "VIDEO",
				"display": map[string]any{
					"name":  "Seedance 2.0",
					"label": "Seedance Label",
				},
			},
		},
	})
	if !strings.Contains(mdDisplayName, "- **Name**: Seedance 2.0\n") {
		t.Fatalf("expected display.name to be rendered, got:\n%s", mdDisplayName)
	}

	mdDisplayLabel := renderModelSkillMarkdown("nano-banana", map[string]any{
		"models": []any{
			map[string]any{
				"code":     "nano-banana",
				"modality": "IMAGE",
				"display": map[string]any{
					"label": "Nano Banana Pro",
				},
			},
		},
	})
	if !strings.Contains(mdDisplayLabel, "- **Name**: Nano Banana Pro\n") {
		t.Fatalf("expected display.label fallback to be rendered, got:\n%s", mdDisplayLabel)
	}

	mdTopLabel := renderModelSkillMarkdown("legacy-model", map[string]any{
		"models": []any{
			map[string]any{
				"code":  "legacy-model",
				"label": "Legacy Label",
			},
		},
	})
	if !strings.Contains(mdTopLabel, "- **Name**: Legacy Label\n") {
		t.Fatalf("expected top-level label fallback to be rendered, got:\n%s", mdTopLabel)
	}
}

func TestCreditsSummaryNoDetailsFlagAndAuthLoginDefaultScopes(t *testing.T) {
	var requestedScopes []string
	var creditsRawQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/credits":
			creditsRawQuery = r.URL.RawQuery
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{},
			})
		case "/v1/auth/device/code":
			var body struct {
				Scopes []string `json:"scopes"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			requestedScopes = body.Scopes
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"deviceCode":              "dev-1",
					"userCode":                "ABCD-1234",
					"verificationUri":         "https://www.pinepixai.com/cli/auth",
					"verificationUriComplete": "https://www.pinepixai.com/cli/auth?code=ABCD-1234",
					"expiresIn":               300,
					"interval":                5,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, credStore, _ := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_credits_scopes",
	})

	if code := app.Execute(context.Background(), []string{"credits", "summary", "--details"}); code != exitcode.InvalidArgs {
		t.Fatalf("removed --details flag must exit 2, got %d stdout=%s", code, out.String())
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"credits", "summary"}); code != exitcode.OK {
		t.Fatalf("credits summary failed: exit=%d stdout=%s", code, out.String())
	}
	if creditsRawQuery != "" {
		t.Fatalf("credits summary must not send query params, got %q", creditsRawQuery)
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"auth", "login", "--no-browser"}); code != exitcode.OK {
		t.Fatalf("auth login failed: exit=%d stdout=%s", code, out.String())
	}
	if !slices.Contains(requestedScopes, "project:read") {
		t.Fatalf("default OAuth scopes must include project:read, got %v", requestedScopes)
	}
}
