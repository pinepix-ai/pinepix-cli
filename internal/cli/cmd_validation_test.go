package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/update"
)

func TestGlobalFlagAndUsageExitCodes(t *testing.T) {
	app, out, errOut, _, _ := newTestApp(t, "http://example.invalid")

	cases := []struct {
		name string
		args []string
		want int
	}{
		{name: "unknown command", args: []string{"not-a-command"}, want: exitcode.InvalidArgs},
		{name: "unknown flag", args: []string{"version", "--nope"}, want: exitcode.InvalidArgs},
		{name: "invalid output", args: []string{"version", "--output", "yaml"}, want: exitcode.InvalidArgs},
		{name: "negative credit ceiling", args: []string{"version", "--credit-ceiling", "-1"}, want: exitcode.InvalidArgs},
		{name: "job get missing id", args: []string{"job", "get"}, want: exitcode.InvalidArgs},
		{name: "media stage missing source", args: []string{"media", "stage"}, want: exitcode.InvalidArgs},
		{name: "auth use missing profile", args: []string{"auth", "use"}, want: exitcode.InvalidArgs},
		{name: "auth rename missing args", args: []string{"auth", "rename", "only-one"}, want: exitcode.InvalidArgs},
		{name: "schema unknown", args: []string{"schema", "nope", "cmd"}, want: exitcode.InvalidArgs},
		{name: "version extra arg", args: []string{"version", "extra"}, want: exitcode.InvalidArgs},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			errOut.Reset()
			code := app.Execute(context.Background(), tc.args)
			if code != tc.want {
				t.Fatalf("args=%v: expected exit %d, got %d stdout=%s stderr=%s", tc.args, tc.want, code, out.String(), errOut.String())
			}
			if strings.TrimSpace(out.String()) != "" {
				env := decodeEnvelope(t, out)
				if env.OK {
					t.Fatalf("error path must emit ok=false envelope, got %s", out.String())
				}
			}
		})
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"version", "--credit-ceiling", "0"}); code != exitcode.OK {
		t.Fatalf("credit-ceiling 0 must be accepted, got %d stdout=%s", code, out.String())
	}
}

func TestAuthCommandValidationAndMasking(t *testing.T) {
	app, out, _, credStore, _ := newTestApp(t, "http://example.invalid")

	out.Reset()
	if code := app.Execute(context.Background(), []string{"auth", "wait"}); code != exitcode.InvalidArgs {
		t.Fatalf("auth wait without --device-code must exit 2, got %d", code)
	}

	out.Reset()
	app.In = strings.NewReader("")
	if code := app.Execute(context.Background(), []string{"auth", "set-key"}); code != exitcode.InvalidArgs {
		t.Fatalf("empty API key must exit 2, got %d stdout=%s", code, out.String())
	}

	out.Reset()
	app.In = strings.NewReader("not-a-pinepix-key\n")
	if code := app.Execute(context.Background(), []string{"auth", "set-key"}); code != exitcode.InvalidArgs {
		t.Fatalf("API key without pk_ prefix must exit 2, got %d", code)
	}

	out.Reset()
	app.Getenv = func(k string) string {
		if k == auth.EnvAPIKey {
			return "pk_short"
		}
		return ""
	}
	if code := app.Execute(context.Background(), []string{"auth", "set-key", "--from-env"}); code != exitcode.OK {
		t.Fatalf("set-key --from-env failed: %d stdout=%s", code, out.String())
	}
	if strings.Contains(out.String(), "pk_short") && !strings.Contains(out.String(), "pk_***") {
		t.Fatalf("short API key must be masked as pk_***: %s", out.String())
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"auth", "use", "missing-profile"}); code != exitcode.InvalidArgs {
		t.Fatalf("unknown profile must exit 2, got %d", code)
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"auth", "rename", "default", "default"}); code != exitcode.InvalidArgs {
		t.Fatalf("rename to same name must exit 2, got %d", code)
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"auth", "rename", "ghost", "alive"}); code != exitcode.InvalidArgs {
		t.Fatalf("rename missing profile must exit 2, got %d", code)
	}

	cfg, err := app.ConfigStore.Load()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	cfg.Profiles["taken"] = config.Profile{Name: "taken", BaseURL: cfg.ResolveBaseURL("", "default")}
	if err := app.ConfigStore.Save(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"auth", "rename", "default", "taken"}); code != exitcode.InvalidArgs {
		t.Fatalf("rename onto existing profile must exit 2, got %d", code)
	}

	if err := credStore.Set("default", &auth.Credentials{AuthType: auth.AuthTypeAPIKey, APIKey: "pk_live_status_env_override"}); err != nil {
		t.Fatalf("seed creds: %v", err)
	}
	app.Getenv = func(k string) string {
		if k == auth.EnvAPIKey {
			return "pk_live_from_environment_key"
		}
		return ""
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"auth", "status"}); code != exitcode.OK {
		t.Fatalf("auth status with env key failed: %d", code)
	}
	env := decodeEnvelope(t, out)
	data := env.Data.(map[string]any)
	if data["source"] != "env_api_key" || data["authenticated"] != true {
		t.Fatalf("env API key must win over keychain when profile is implicit, got %+v", data)
	}
	if strings.Contains(out.String(), "pk_live_from_environment_key") {
		t.Fatalf("auth status must not print full env API key: %s", out.String())
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"auth", "status", "--profile", "default"}); code != exitcode.OK {
		t.Fatalf("explicit profile status failed: %d", code)
	}
	env = decodeEnvelope(t, out)
	data = env.Data.(map[string]any)
	if data["source"] != "keychain" {
		t.Fatalf("explicit --profile must ignore env credentials, got %+v", data)
	}
}

func TestGenerateEstimateAndJobValidation(t *testing.T) {
	app, out, _, credStore, _ := newTestApp(t, "http://example.invalid")
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_validation_only",
	})

	cases := []struct {
		name string
		args []string
	}{
		{name: "image run missing prompt", args: []string{"image", "run"}},
		{name: "image run count zero", args: []string{"image", "run", "--prompt", "x", "--count", "0"}},
		{name: "image edit missing source", args: []string{"image", "edit", "--prompt", "x"}},
		{name: "image outpaint missing ratio", args: []string{"image", "outpaint", "--source", "a1"}},
		{name: "image remove-bg missing source", args: []string{"image", "remove-bg"}},
		{name: "image extra invalid json", args: []string{"image", "run", "--prompt", "x", "--extra", "{bad", "--no-wait"}},
		{name: "video missing prompt", args: []string{"video", "run"}},
		{name: "video duration zero", args: []string{"video", "run", "--prompt", "x", "--duration", "0"}},
		{name: "video invalid channel", args: []string{"video", "run", "--prompt", "x", "--channel", "turbo"}},
		{name: "estimate missing type", args: []string{"estimate"}},
		{name: "estimate invalid channel", args: []string{"estimate", "--type", "video", "--channel", "fast"}},
		{name: "estimate duration zero", args: []string{"estimate", "--type", "video", "--duration", "0"}},
		{name: "estimate count zero", args: []string{"estimate", "--type", "image", "--count", "0"}},
		{name: "estimate invalid inputs", args: []string{"estimate", "--type", "video", "--inputs", "[]"}},
		{name: "credits invalid scope", args: []string{"credits", "ledger", "--scope", "org"}},
		{name: "job download missing out", args: []string{"job", "download", "job-1"}},
		{name: "job download all missing dir", args: []string{"job", "download", "job-1", "--all"}},
		{name: "voice dub missing flags", args: []string{"voice", "dub", "--video", "v1"}},
		{name: "voice replace missing flags", args: []string{"voice", "replace", "--video", "v1"}},
		{name: "voice dub missing srt file", args: []string{"voice", "dub", "--video", "v1", "--voice-id", "vo", "--language", "en", "--srt-file", filepath.Join(t.TempDir(), "missing.srt")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			code := app.Execute(context.Background(), tc.args)
			if code != exitcode.InvalidArgs {
				t.Fatalf("args=%v: expected exit 2, got %d stdout=%s", tc.args, code, out.String())
			}
		})
	}

	out.Reset()
	if code := app.Execute(context.Background(), []string{"video", "run", "--prompt", "dry bottle", "--model", "vid-x", "--dry-run"}); code != exitcode.OK {
		t.Fatalf("video dry-run failed: %d stdout=%s", code, out.String())
	}
	env := decodeEnvelope(t, out)
	data := env.Data.(map[string]any)
	if data["dryRun"] != true || data["endpoint"] != "/v1/videos/generations" {
		t.Fatalf("unexpected dry-run payload: %+v", data)
	}
	if env.Meta == nil || !env.Meta.DryRun {
		t.Fatalf("dry-run meta flag missing: %+v", env.Meta)
	}
}

func TestWorkflowCanvasDramaValidation(t *testing.T) {
	app, out, _, credStore, _ := newTestApp(t, "http://example.invalid")
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_workflow_validation",
	})

	cases := []struct {
		name string
		args []string
	}{
		{name: "remake quote missing inputs", args: []string{"remake", "quote"}},
		{name: "remake quote invalid settings", args: []string{"remake", "quote", "--duration", "5", "--settings", "{"}},
		{name: "removed remake resume", args: []string{"remake", "resume", "rmk-1", "--credit-ceiling", "120"}},
		{name: "translate quote missing video", args: []string{"translate", "quote"}},
		{name: "translate run missing lang", args: []string{"translate", "run", "--video", "v1"}},
		{name: "translate multi missing flags", args: []string{"translate", "multi", "create", "--video", "v1"}},
		{name: "pdp plan missing identifiers", args: []string{"pdp", "plan"}},
		{name: "pdp generate missing plan", args: []string{"pdp", "generate"}},
		{name: "canvas create missing name", args: []string{"canvas", "create"}},
		{name: "canvas sync invalid mode", args: []string{"canvas", "sync", "cv-1", "--mode", "merge"}},
		{name: "canvas draft missing input", args: []string{"canvas", "draft", "cv-1"}},
		{name: "drama init missing title", args: []string{"drama", "init", "--dir", t.TempDir()}},
		{name: "drama source missing text", args: []string{"drama", "source-register"}},
		{name: "drama compose missing clips", args: []string{"drama", "compose", "dr-1", "--episode", "1"}},
		{name: "drama compose episode zero", args: []string{"drama", "compose", "dr-1", "--episode", "0", "--clips", "[]"}},
		{name: "removed drama budget list", args: []string{"drama", "budget", "list", "dr-1"}},
		{name: "removed drama budget cancel", args: []string{"drama", "budget", "cancel", "dr-1", "b-1"}},
		{name: "removed drama budget confirm", args: []string{"drama", "budget", "confirm", "dr-1", "b-1", "--credit-ceiling", "300"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			code := app.Execute(context.Background(), tc.args)
			if code != exitcode.InvalidArgs {
				t.Fatalf("args=%v: expected exit 2, got %d stdout=%s", tc.args, code, out.String())
			}
		})
	}

	dramaDir := filepath.Join(t.TempDir(), "dry-drama")
	out.Reset()
	if code := app.Execute(context.Background(), []string{"drama", "init", "--dir", dramaDir, "--title", "Dry", "--dry-run"}); code != exitcode.OK {
		t.Fatalf("drama init dry-run failed: %d stdout=%s", code, out.String())
	}
	if _, err := os.Stat(dramaDir); !os.IsNotExist(err) {
		t.Fatalf("drama init --dry-run must not create workspace, stat err=%v", err)
	}

	canvasFile := filepath.Join(t.TempDir(), "canvas.json")
	if err := os.WriteFile(canvasFile, []byte(`{"name":"x","doc":{}}`), 0o644); err != nil {
		t.Fatalf("write canvas: %v", err)
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"canvas", "sync", "cv-1", "--mode", "push", "--file", canvasFile}); code != exitcode.InvalidArgs {
		t.Fatalf("canvas push without version must exit 2, got %d stdout=%s", code, out.String())
	}
}

func TestJobCancelDryRunAndDownloadNotReady(t *testing.T) {
	app, out, _, credStore, _ := newTestApp(t, "http://example.invalid")
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeAPIKey,
		APIKey:   "pk_live_job_validation",
	})

	out.Reset()
	if code := app.Execute(context.Background(), []string{"job", "cancel", "job-dry", "--yes", "--dry-run", "--idempotency-key", "idem-cancel-1"}); code != exitcode.OK {
		t.Fatalf("job cancel dry-run failed: %d stdout=%s", code, out.String())
	}
	env := decodeEnvelope(t, out)
	data := env.Data.(map[string]any)
	if data["dryRun"] != true || data["idempotencyKey"] != "idem-cancel-1" {
		t.Fatalf("unexpected cancel dry-run: %+v", data)
	}
}

func TestNormalizeHelpers(t *testing.T) {
	if got := normalizeHostPlatform(" Claude-Code "); got != "claude_code" {
		t.Fatalf("normalizeHostPlatform: %q", got)
	}
	if got := normalizeHostPlatform("  "); got != "" {
		t.Fatalf("blank host must stay empty, got %q", got)
	}
	if got, err := normalizeChannel("STANDARD"); err != nil || got != "NORMAL" {
		t.Fatalf("standard channel: %q %v", got, err)
	}
	if _, err := normalizeChannel("burst"); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("invalid channel must exit 2, got %v", err)
	}
	if got, err := normalizeLedgerScope("USER"); err != nil || got != "USER" {
		t.Fatalf("ledger user alias: %q %v", got, err)
	}
	if _, err := normalizeLedgerScope("org"); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("invalid ledger scope must exit 2, got %v", err)
	}
	if got := maskAPIKey("pk_live_1234567890"); got != "pk_live_1234..." {
		t.Fatalf("maskAPIKey long: %q", got)
	}
	if got := maskAPIKey("pk_short"); got != "pk_***" {
		t.Fatalf("maskAPIKey short: %q", got)
	}

	payload := map[string]any{"keep": true}
	if err := mergeExtraJSON(payload, `{"keep":false,"n":2}`); err != nil {
		t.Fatalf("mergeExtraJSON: %v", err)
	}
	if payload["keep"] != false || payload["n"].(float64) != 2 {
		t.Fatalf("extra JSON must overlay keys, got %+v", payload)
	}

	srt, err := resolveSRTInput("", "", "hello")
	if err != nil || !strings.Contains(srt, "hello") || !strings.Contains(srt, "-->") {
		t.Fatalf("plain text must wrap as SRT, got %q err=%v", srt, err)
	}

	raw, _ := json.Marshal(map[string]any{"a": 1})
	parsed, err := parseJSONMapOrDefault(string(raw), map[string]any{"fallback": true})
	if err != nil || parsed["a"].(float64) != 1 {
		t.Fatalf("parseJSONMapOrDefault: %+v %v", parsed, err)
	}
	fallback, err := parseJSONMapOrDefault("  ", map[string]any{"fallback": true})
	if err != nil || fallback["fallback"] != true {
		t.Fatalf("empty JSON flag must use default, got %+v %v", fallback, err)
	}
}

func TestUpgradeNoticeStaysOffStdout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest.txt" {
			_, _ = w.Write([]byte("v0.4.0\n"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "OK", "data": map[string]any{"recommendedCliVersion": "0.1.0"}})
	}))
	defer srv.Close()

	app, out, errOut, _, clk := newTestApp(t, srv.URL)
	app.Updates = &update.Checker{
		Current:   "0.3.1",
		URL:       srv.URL + "/latest.txt",
		StatePath: filepath.Join(t.TempDir(), "update-check.json"),
		Now:       clk.Now,
	}
	for i, wantNotices := range []int{1, 1} { // the second run uses the cached result
		out.Reset()
		if code := app.Execute(context.Background(), []string{"briefing"}); code != exitcode.OK {
			t.Fatalf("run %d: exit %d stdout=%s", i, code, out.String())
		}
		data := decodeEnvelope(t, out).Data.(map[string]any)
		if hint, _ := data["upgradeHint"].(string); data["recommendedCliVersion"] != "0.4.0" || !strings.Contains(hint, "0.4.0") {
			t.Fatalf("run %d: briefing must report the new release, got %+v", i, data)
		}
		if got := strings.Count(errOut.String(), "is available"); got != wantNotices {
			t.Fatalf("run %d: expected %d stderr notices, got %d: %q", i, wantNotices, got, errOut.String())
		}
	}
}
