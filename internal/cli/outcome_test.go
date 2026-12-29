package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestUnsuccessfulOutcomeExitsNonZero(t *testing.T) {
	failedJob := map[string]any{"id": "j1", "status": "FAILED", "errorCode": "MODEL_ERROR", "errorMessage": "boom"}
	failedTask := map[string]any{"taskId": "at_1", "status": "FAILED", "errorCode": "AI_ERROR"}
	project := func(status string) map[string]any {
		return map[string]any{"id": "7", "status": status, "currentJob": jobData("j1", "FAILED")}
	}
	cases := []struct {
		args, code string
		detail     string
		routes     map[string][]any
	}{
		{"job watch j1", "JOB_FAILED", "job", map[string][]any{"GET /v1/jobs/j1": {failedJob}}},
		{"job watch j1", "JOB_CANCELLED", "job", map[string][]any{"GET /v1/jobs/j1": {jobData("j1", "CANCELLED")}}},
		{"ai-task watch at_1", "TASK_FAILED", "task", map[string][]any{"GET /v1/ai-tasks/at_1": {failedTask}}},
		{"image remove-bg --source 1", "JOB_FAILED", "idempotencyKey", map[string][]any{
			"POST /v1/images/remove-background": {jobData("j1", "PENDING")}, "GET /v1/jobs/j1": {failedJob}}},
		{"product build-facts 1", "TASK_FAILED", "idempotencyKey", map[string][]any{
			"POST /v1/products/1/build-facts-jobs": {map[string]any{"taskId": "at_1", "status": "QUEUED"}},
			"GET /v1/ai-tasks/at_1":                {failedTask}}},
		{"remake step script 7", "JOB_FAILED", "project", map[string][]any{
			"POST /v1/remakes/7/script": {jobData("j1", "PENDING")}, "GET /v1/jobs/j1": {failedJob},
			"GET /v1/remakes/7": {project("SCRIPTING"), project("FAILED")}}},
		{"remake step create --link x --language en --video-model v", "JOB_FAILED", "remakeId", map[string][]any{
			"POST /v1/remakes": {map[string]any{"id": "7", "importJob": jobData("j1", "PENDING")}}, "GET /v1/jobs/j1": {failedJob}}},
		{"remake step people --source-asset 1", "JOB_FAILED", "job", map[string][]any{
			"POST /v1/remakes/source-people": {map[string]any{"status": "RUNNING", "jobId": "j1"}}, "GET /v1/jobs/j1": {failedJob}}},
	}
	for _, tc := range cases {
		run, _ := newSequenceApp(t, tc.routes)
		code, errBody := run(strings.Fields(tc.args)...)
		details, _ := errBody["details"].(map[string]any)
		if code != exitcode.GeneralError || errBody["code"] != tc.code || details[tc.detail] == nil {
			t.Errorf("%s: code=%d error=%v", tc.args, code, errBody)
		}
	}

	// Reading a failed job is itself a successful query.
	run, _ := newSequenceApp(t, map[string][]any{"GET /v1/jobs/j1": {failedJob}, "GET /v1/ai-tasks/at_1": {failedTask}})
	for _, args := range []string{"job get j1", "ai-task get at_1"} {
		if code, data := run(strings.Fields(args)...); code != exitcode.OK || data["status"] != "FAILED" {
			t.Errorf("%s: code=%d data=%v", args, code, data)
		}
	}
}

func TestWaitTimeoutKeepsIdempotencyKey(t *testing.T) {
	run, _ := newSequenceApp(t, map[string][]any{
		"POST /v1/images/remove-background":    {jobData("j1", "PENDING")},
		"GET /v1/jobs/j1":                      {jobData("j1", "RUNNING")},
		"POST /v1/products/1/build-facts-jobs": {map[string]any{"taskId": "at_1", "status": "QUEUED"}},
		"GET /v1/ai-tasks/at_1":                {map[string]any{"taskId": "at_1", "status": "RUNNING"}},
	})
	for _, args := range []string{"image remove-bg --source 1", "product build-facts 1"} {
		code, errBody := run(append(strings.Fields(args), "--idempotency-key", "k1")...)
		details, _ := errBody["details"].(map[string]any)
		if code != exitcode.Timeout || details["idempotencyKey"] != "k1" || details["nextAction"] == nil {
			t.Errorf("%s: code=%d error=%v", args, code, errBody)
		}
	}
}

func TestTaskCreditBudget(t *testing.T) {
	enforced := true
	var posts []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if enforced {
			w.Header().Set("X-Task-Credit-Budget", r.Header.Get("X-Task-Credit-Budget"))
		}
		if r.Method == http.MethodPost {
			posts = append(posts, r.Header.Clone())
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "OK", "data": jobData("j1", "SUCCEEDED")})
	}))
	defer srv.Close()
	env := map[string]string{}
	run := func(args ...string) (int, string) {
		app, out, _, creds, clk := newTestApp(t, srv.URL)
		app.Getenv = func(key string) string { return env[key] }
		_ = creds.Set(config.DefaultProfileName, &auth.Credentials{
			AuthType: auth.AuthTypeOAuth, AccessToken: "t", ExpiresAt: clk.Now().Add(24 * time.Hour),
		})
		posts = nil
		code := app.Execute(context.Background(), append([]string{"image", "remove-bg", "--source", "1"}, args...))
		return code, out.String()
	}

	if code, out := run("--task", "t1", "--task-credit-budget", "50"); code != exitcode.OK || len(posts) != 1 ||
		posts[0].Get("X-Task-Credit-Budget") != "50" || posts[0].Get("X-Pinepix-Task") != "t1" {
		t.Fatalf("code=%d out=%s posts=%v", code, out, posts)
	}
	env = map[string]string{config.EnvTaskKey: "t1", config.EnvTaskBudget: "60"}
	if code, out := run(); code != exitcode.OK || len(posts) != 1 || posts[0].Get("X-Task-Credit-Budget") != "60" {
		t.Fatalf("code=%d out=%s posts=%v", code, out, posts)
	}
	enforced = false
	if code, out := run(); code != exitcode.GeneralError || len(posts) != 0 || !strings.Contains(out, "TASK_BUDGET_UNSUPPORTED") {
		t.Fatalf("a server ignoring the budget must stop the write: code=%d out=%s posts=%v", code, out, posts)
	}
	for _, bad := range []map[string]string{
		{config.EnvTaskBudget: "60"},
		{config.EnvTaskKey: "t1", config.EnvTaskBudget: "-1"},
		{config.EnvTaskKey: "t1", config.EnvTaskBudget: "lots"},
	} {
		env = bad
		if code, out := run(); code != exitcode.InvalidArgs || len(posts) != 0 {
			t.Errorf("env=%v: code=%d out=%s", bad, code, out)
		}
	}
}
