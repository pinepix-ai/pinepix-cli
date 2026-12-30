package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/schema"
)

type recordedRequest struct {
	key    string
	header http.Header
	body   map[string]any
}

// newSequenceApp serves the queued responses per "METHOD path" in order and repeats the last one.
func newSequenceApp(t *testing.T, routes map[string][]any) (func(args ...string) (int, map[string]any), *[]recordedRequest) {
	t.Helper()
	var requests []recordedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		queue := routes[key]
		if len(queue) == 0 {
			t.Errorf("unexpected request: %s", key)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if len(queue) > 1 {
			routes[key] = queue[1:]
		}
		body := map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		requests = append(requests, recordedRequest{key: key, header: r.Header.Clone(), body: body})
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "OK", "traceId": "tr", "data": queue[0]})
	}))
	t.Cleanup(srv.Close)
	app, out, _, credStore, clk := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeOAuth, AccessToken: "t", ExpiresAt: clk.Now().Add(24 * time.Hour),
	})
	return func(args ...string) (int, map[string]any) {
		t.Helper()
		out.Reset()
		requests = nil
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
	}, &requests
}

func jobData(id, status string) map[string]any { return map[string]any{"id": id, "status": status} }

func TestSlowChannelIsRejectedBeforeAnyRequest(t *testing.T) {
	for _, args := range [][]string{
		{"video", "run", "--prompt", "p", "--channel", "slow", "--no-wait"},
		{"estimate", "--type", "video", "--channel", "SLOW"},
		{"estimate", "--type", "video", "--inputs", `{"channel":"slow"}`},
		{"remake", "step", "create", "--link", "x", "--language", "en", "--video-model", "v", "--channel", "slow"},
		{"remake", "step", "settings", "7", "--channel", "slow"},
		{"remake", "step", "quote", "7", "--channel", "slow"},
		{"remake", "step", "video", "7", "--segment", "1", "--channel", "slow"},
	} {
		run, requests := newSequenceApp(t, map[string][]any{})
		if code, data := run(args...); code != exitcode.InvalidArgs || len(*requests) != 0 {
			t.Fatalf("%v: code=%d requests=%d data=%v", args, code, len(*requests), data)
		}
	}
}

func TestRemakeStepCreateSendsCharactersAndWaitsForImport(t *testing.T) {
	run, requests := newSequenceApp(t, map[string][]any{
		"POST /v1/remakes": {map[string]any{"id": "7", "status": "DRAFT", "importJob": jobData("i1", "PENDING")}},
		"GET /v1/jobs/i1":  {jobData("i1", "RUNNING"), jobData("i1", "SUCCEEDED")},
	})
	code, data := run("remake", "step", "create", "--link", "https://v.douyin.com/x", "--language", "en",
		"--video-model", "vid", "--image-model", "img", "--channel", "normal", "--product-id", "3",
		"--character", "11=p1", "--character", "12", "--environment", "21,22")
	if code != exitcode.OK || data["importJob"].(map[string]any)["status"] != "SUCCEEDED" {
		t.Fatalf("code=%d data=%v", code, data)
	}
	got, _ := json.Marshal((*requests)[0].body)
	want := `{"douyinText":"https://v.douyin.com/x","language":"en","productId":"3","settings":{` +
		`"characterBindings":[{"characterId":"11","sourcePersonId":"P1"},{"characterId":"12"}],` +
		`"environmentImageIds":["21","22"],"imageModel":"img","videoChannel":"NORMAL","videoModel":"vid"}}`
	if string(got) != want {
		t.Fatalf("unexpected body\n got %s\nwant %s", got, want)
	}
	if (*requests)[0].header.Get("Idempotency-Key") == "" {
		t.Fatal("create must send an idempotency key")
	}
}

func TestRemakeStepWaitsForProjectToReflectJob(t *testing.T) {
	project := func(status string) map[string]any {
		return map[string]any{"id": "7", "status": status, "currentJob": jobData("j1", "SUCCEEDED"),
			"segments": []any{map[string]any{"id": "s1", "seq": 1, "status": "PENDING", "imageStatus": "PENDING"}}}
	}
	run, _ := newSequenceApp(t, map[string][]any{
		"POST /v1/remakes/7/script": {jobData("j1", "PENDING")},
		"GET /v1/jobs/j1":           {jobData("j1", "SUCCEEDED")},
		"GET /v1/remakes/7":         {project("SCRIPTING"), project("EDITING")},
	})
	code, data := run("remake", "step", "script", "7")
	summary, _ := data["project"].(map[string]any)
	if code != exitcode.OK || summary["status"] != "EDITING" || len(summary["segments"].([]any)) != 1 {
		t.Fatalf("code=%d data=%v", code, data)
	}
}

func TestRemakeStepReportsStaleProject(t *testing.T) {
	run, _ := newSequenceApp(t, map[string][]any{
		"POST /v1/remakes/7/analyze": {jobData("j1", "SUCCEEDED")},
		"GET /v1/remakes/7":          {map[string]any{"id": "7", "status": "ANALYZING", "currentJob": jobData("j1", "SUCCEEDED")}},
	})
	code, errBody := run("remake", "step", "analyze", "7")
	if code != exitcode.Timeout || errBody["code"] != "REMAKE_SYNC_TIMEOUT" {
		t.Fatalf("code=%d error=%v", code, errBody)
	}
}

func TestRemakeStepVideoSendsCeilingAndWaitsForSegment(t *testing.T) {
	project := func(status string) map[string]any {
		return map[string]any{"id": "7", "status": "EDITING", "segments": []any{
			map[string]any{"id": "s1", "seq": 1, "status": status, "job": jobData("j1", "SUCCEEDED")}}}
	}
	run, requests := newSequenceApp(t, map[string][]any{
		"POST /v1/remakes/7/segments/s1/video": {jobData("j1", "PENDING")},
		"GET /v1/jobs/j1":                      {jobData("j1", "SUCCEEDED")},
		"GET /v1/remakes/7":                    {project("GENERATING"), project("READY")},
	})
	code, data := run("remake", "step", "video", "7", "--segment", "s1", "--credit-ceiling", "90")
	if code != exitcode.OK || (*requests)[0].header.Get("X-Credit-Ceiling") != "90" || len((*requests)[0].body) != 0 {
		t.Fatalf("code=%d data=%v requests=%v", code, data, *requests)
	}
	segment := data["project"].(map[string]any)["segments"].([]any)[0].(map[string]any)
	if segment["videoStatus"] != "READY" {
		t.Fatalf("expected settled segment, got %v", segment)
	}
}

func TestRemakeStoryboardBatch(t *testing.T) {
	quote := map[string]any{"segments": []any{
		map[string]any{"segmentId": "s1", "storyboardCredits": 10, "storyboardReady": false},
		map[string]any{"segmentId": "s2", "storyboardCredits": 10, "storyboardReady": false},
		map[string]any{"segmentId": "s3", "storyboardCredits": 10, "storyboardReady": true},
	}}
	segment := func(id, status, errorCode string) map[string]any {
		return map[string]any{"id": id, "seq": 1, "imageStatus": status, "errorCode": errorCode, "imageJob": jobData("j-"+id, "PENDING")}
	}
	const batch = "POST /v1/remakes/7/storyboards/batch"
	newRun := func(second map[string]any) (func(...string) (int, map[string]any), *[]recordedRequest) {
		return newSequenceApp(t, map[string][]any{
			"POST /v1/remakes/7/quote": {quote},
			batch: {map[string]any{"id": "7", "status": "EDITING", "segments": []any{
				segment("s1", "GENERATING", ""), second, segment("s3", "READY", "")}}},
		})
	}

	run, requests := newRun(segment("s2", "GENERATING", ""))
	for _, args := range [][]string{{}, {"--credit-ceiling", "19"}} {
		code, errBody := run(append([]string{"remake", "step", "storyboard", "7"}, args...)...)
		details, _ := errBody["details"].(map[string]any)
		if code != exitcode.ConfirmationRequired || details["minimumCreditCeiling"] != float64(20) || len(*requests) != 1 {
			t.Fatalf("args=%v code=%d error=%v requests=%v", args, code, errBody, *requests)
		}
	}
	code, data := run("remake", "step", "storyboard", "7", "--credit-ceiling", "20")
	last := (*requests)[len(*requests)-1]
	if code != exitcode.OK || len(data["submitted"].([]any)) != 2 || last.key != batch ||
		last.header.Get("X-Credit-Ceiling") != "20" || last.body["onlyPending"] != true {
		t.Fatalf("code=%d data=%v last=%v", code, data, last)
	}

	for errorCode, want := range map[string]int{
		"CREDIT_APPROVAL_REQUIRED":     exitcode.ConfirmationRequired,
		"TASK_BUDGET_EXCEEDED":         exitcode.ConfirmationRequired,
		"CREDIT_INSUFFICIENT":          exitcode.PolicyBlocked,
		"API_KEY_DAILY_LIMIT_EXCEEDED": exitcode.PolicyBlocked,
		"VALIDATION_FAILED":            exitcode.GeneralError,
	} {
		run, _ := newRun(segment("s2", "FAILED", errorCode))
		code, errBody := run("remake", "step", "storyboard", "7", "--credit-ceiling", "20")
		details, _ := errBody["details"].(map[string]any)
		if code != want || len(details["submitted"].([]any)) != 1 || len(details["failed"].([]any)) != 1 {
			t.Fatalf("%s: code=%d want=%d error=%v", errorCode, code, want, errBody)
		}
	}
}

func TestRemakeStepPeopleWaitsForRecognition(t *testing.T) {
	run, _ := newSequenceApp(t, map[string][]any{
		"POST /v1/remakes/source-people": {map[string]any{"status": "RUNNING", "jobId": "j1"}},
		"GET /v1/jobs/j1":                {jobData("j1", "SUCCEEDED")},
		"GET /v1/remakes/source-people":  {map[string]any{"status": "READY", "people": []any{map[string]any{"id": "P1"}}}},
	})
	code, data := run("remake", "step", "people", "--source-asset", "5", "--language", "en")
	if code != exitcode.OK || data["status"] != "READY" || len(data["people"].([]any)) != 1 {
		t.Fatalf("code=%d data=%v", code, data)
	}
}

func TestRemakeStepValidation(t *testing.T) {
	run, requests := newSequenceApp(t, nil)
	for _, args := range []string{
		"people",
		"create --language en --video-model v",
		"create --source-asset 1 --link x --language en --video-model v",
		"create --source-asset 1 --video-model v",
		"create --source-asset 1 --language en --video-model v --character 1=",
		"settings 7",
		"settings 7 --image-model m --clear-image-model",
		"script 7 --mode PROMPTS_ONLY",
		"edit 7 --segment s1",
		"edit 7 --voiceover x",
		"edit 7 --segment s1 --duration 61",
		"video 7",
		"video 7 --segment s1 --channel fast",
		"select-version 7 --segment s1",
		"select-version 7 --segment s1 --version-id 1 --kind AUDIO",
		"deliver 7 --srt-file /nonexistent/x.srt",
	} {
		code, errBody := run(append([]string{"remake", "step"}, strings.Fields(args)...)...)
		if code != exitcode.InvalidArgs || len(*requests) != 0 {
			t.Errorf("%s: code=%d error=%v requests=%v", args, code, errBody, *requests)
		}
	}
}

// The schema is what agents read, so every remake step flag must be documented and nothing else.
func TestRemakeStepSchemaMatchesFlags(t *testing.T) {
	app, _, _, _, _ := newTestApp(t, "http://example.invalid")
	step, _, err := app.NewRootCmd().Find([]string{"remake", "step"})
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range step.Commands() {
		if cmd.Name() == "help" {
			continue
		}
		entry, ok := schema.Lookup([]string{"remake", "step", cmd.Name()})
		if !ok {
			t.Errorf("no schema for %s", cmd.CommandPath())
			continue
		}
		checkSchemaFlags(t, cmd, entry)
	}
}

func checkSchemaFlags(t *testing.T, cmd *cobra.Command, entry schema.CommandSchema) {
	t.Helper()
	documented := map[string]bool{}
	for _, p := range entry.Params {
		documented[p.Name] = true
		if p.Name != "remakeId" && cmd.LocalNonPersistentFlags().Lookup(p.Name) == nil {
			t.Errorf("%s documents unknown flag --%s", entry.Command, p.Name)
		}
	}
	cmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
		if f.Name != "help" && !documented[f.Name] {
			t.Errorf("%s does not document --%s", entry.Command, f.Name)
		}
	})
}
