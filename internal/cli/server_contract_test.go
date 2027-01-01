package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

// newContractApp serves fixed data per "METHOD path" and records request bodies.
func newContractApp(t *testing.T, routes map[string]any) (func(args ...string) (int, map[string]any), map[string]map[string]any) {
	t.Helper()
	bodies := make(map[string]map[string]any)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		data, ok := routes[key]
		if !ok {
			t.Errorf("unexpected request: %s", key)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies[key] = body
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "OK", "message": "", "traceId": "tr", "data": data})
	}))
	t.Cleanup(srv.Close)

	app, out, _, credStore, clk := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType:    auth.AuthTypeOAuth,
		AccessToken: "contract-token",
		ExpiresAt:   clk.Now().Add(24 * time.Hour),
	})
	return func(args ...string) (int, map[string]any) {
		t.Helper()
		out.Reset()
		code := app.Execute(context.Background(), args)
		var env struct {
			Data  map[string]any `json:"data"`
			Error map[string]any `json:"error"`
		}
		if err := json.Unmarshal(out.Bytes(), &env); err != nil {
			t.Fatalf("%v: invalid JSON %q: %v", args, out.String(), err)
		}
		if env.Error != nil {
			return code, env.Error
		}
		return code, env.Data
	}, bodies
}

func TestAsyncAiTaskUsesServerTaskID(t *testing.T) {
	run, _ := newContractApp(t, map[string]any{
		"POST /v1/product-plans/jobs": map[string]any{"taskId": "at_1", "status": "QUEUED"},
		"GET /v1/ai-tasks/at_1":       map[string]any{"taskId": "at_1", "status": "SUCCEEDED", "result": map[string]any{"planId": "9"}},
	})

	code, data := run("pdp", "plan", "--product-name", "x", "--product-image", "1")
	task, _ := data["task"].(map[string]any)
	if code != exitcode.OK || task["status"] != "SUCCEEDED" {
		t.Fatalf("expected plan to wait for completion, code=%d data=%v", code, data)
	}

	code, data = run("pdp", "plan", "--product-name", "x", "--product-image", "1", "--no-wait")
	task, _ = data["task"].(map[string]any)
	if code != exitcode.OK || task["taskId"] != "at_1" || task["id"] != "at_1" {
		t.Fatalf("expected resumable task ID, code=%d data=%v", code, data)
	}
}

func TestAsyncAiTaskWithoutIDFails(t *testing.T) {
	run, _ := newContractApp(t, map[string]any{
		"POST /v1/product-plans/jobs": map[string]any{"status": "QUEUED"},
	})
	code, errBody := run("pdp", "plan", "--product-name", "x", "--product-image", "1")
	if code != exitcode.GeneralError || errBody["code"] != "TASK_ID_MISSING" {
		t.Fatalf("expected TASK_ID_MISSING, code=%d error=%v", code, errBody)
	}
}

func TestBillableJobWithoutIDNonTerminalFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		resp map[string]any
		args []string
	}{
		{
			name: "queued without jobId waiting",
			resp: map[string]any{"status": "QUEUED"},
			args: []string{"image", "run", "--prompt", "p", "--model", "img-a", "--idempotency-key", "idem-missing-1"},
		},
		{
			name: "empty body with no-wait",
			resp: map[string]any{},
			args: []string{"image", "run", "--prompt", "p", "--model", "img-a", "--no-wait", "--idempotency-key", "idem-missing-2"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run, _ := newContractApp(t, map[string]any{
				"POST /v1/images/generations": tc.resp,
			})
			code, errBody := run(tc.args...)
			if code != exitcode.GeneralError || errBody["code"] != "JOB_ID_MISSING" {
				t.Fatalf("expected JOB_ID_MISSING (exit 1), got code=%d error=%v", code, errBody)
			}
			details, _ := errBody["details"].(map[string]any)
			wantKey := tc.args[len(tc.args)-1]
			if details["idempotencyKey"] != wantKey {
				t.Fatalf("expected details.idempotencyKey=%q, got %v", wantKey, details)
			}
		})
	}
}

func TestGenerationFillsRequiredModel(t *testing.T) {
	job := map[string]any{"id": "1", "status": "PENDING"}
	model := func(code string, mask bool, refs int) map[string]any {
		return map[string]any{"code": code, "limits": map[string]any{"maskEdit": mask, "maxReferenceImages": refs}}
	}
	run, bodies := newContractApp(t, map[string]any{
		"GET /v1/open/briefing": map[string]any{"defaultModels": map[string]string{"image": "img-a", "video": "vid-a"}},
		"GET /v1/open/capabilities": map[string]any{"models": []any{
			model("img-a", false, 1), model("img-refs", false, 4), model("img-mask", true, 1),
		}},
		"POST /v1/images/generations": job,
		"POST /v1/images/edits":       job,
		"POST /v1/videos/generations": job,
	})

	cases := []struct {
		name, endpoint, want string
		args                 []string
	}{
		{"image default", "/v1/images/generations", "img-a", []string{"image", "run", "--prompt", "p"}},
		{"video default", "/v1/videos/generations", "vid-a", []string{"video", "run", "--prompt", "p"}},
		{"explicit model wins", "/v1/videos/generations", "vid-z", []string{"video", "run", "--prompt", "p", "--model", "vid-z"}},
		{"model in extra wins", "/v1/videos/generations", "vid-e", []string{"video", "run", "--prompt", "p", "--extra", `{"model":"vid-e"}`}},
		{"plain edit", "/v1/images/edits", "img-a", []string{"image", "edit", "--source", "1", "--prompt", "p"}},
		{"edit with refs", "/v1/images/edits", "img-refs", []string{"image", "edit", "--source", "1", "--prompt", "p", "--ref", "2,3"}},
		{"edit with refs in extra", "/v1/images/edits", "img-refs", []string{"image", "edit", "--source", "1", "--prompt", "p", "--extra", `{"referenceAssetIds":["2"]}`}},
		{"mask edit", "/v1/images/edits", "img-mask", []string{"image", "edit", "--source", "1", "--prompt", "p", "--mask", "9"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, data := run(append(tc.args, "--no-wait")...)
			if code != exitcode.OK || data["model"] != tc.want || bodies["POST "+tc.endpoint]["model"] != tc.want {
				t.Fatalf("want model %q, code=%d data=%v sent=%v", tc.want, code, data, bodies["POST "+tc.endpoint])
			}
		})
	}

	code, data := run("video", "run", "--prompt", "p", "--dry-run")
	payload, _ := data["payload"].(map[string]any)
	if code != exitcode.OK || payload["model"] != "vid-a" {
		t.Fatalf("dry-run must preview the resolved model, code=%d data=%v", code, data)
	}
	code, errBody := run("image", "edit", "--source", "1", "--prompt", "p", "--ref", "2,3,4,5")
	if code != exitcode.InvalidArgs || errBody["code"] != "MODEL_REQUIRED" {
		t.Fatalf("expected MODEL_REQUIRED, code=%d error=%v", code, errBody)
	}
}

func TestJobReportsServerFields(t *testing.T) {
	run, _ := newContractApp(t, map[string]any{
		"GET /v1/jobs/5": map[string]any{
			"id": "5", "status": "SUCCEEDED", "stage": "DONE", "credits": 0,
			"startedAt": "2026-12-27T00:00:00Z", "finishedAt": "2026-12-27T00:01:00Z",
		},
	})
	code, data := run("job", "get", "5")
	if code != exitcode.OK || data["credits"] != float64(0) || data["stage"] != "DONE" ||
		data["startedAt"] != "2026-12-27T00:00:00Z" || data["finishedAt"] != "2026-12-27T00:01:00Z" {
		t.Fatalf("job fields dropped, code=%d data=%v", code, data)
	}
}
