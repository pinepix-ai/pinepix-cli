package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/schema"
)

// The snapshot holds only the endpoints and fields this CLI uses, because the full server contract is not public.
// To refresh it: PINEPIX_OPENAPI=/path/to/openapi-browser.json go test ./internal/cli -run TestAPIContract
// To verify read-only without rewriting: PINEPIX_OPENAPI_CHECK=/path/to/openapi-browser.json go test ./internal/cli -run TestAPIContract
const (
	contractSnapshot   = "testdata/api-contract.json"
	contractRefreshEnv = "PINEPIX_OPENAPI"
	contractCheckEnv   = "PINEPIX_OPENAPI_CHECK"
)

type contractOperation struct {
	IdempotencyKey string            `json:"idempotencyKey,omitempty"` // required | optional; empty means ignored
	Query          []string          `json:"query,omitempty"`
	RequiredBody   []string          `json:"requiredBody,omitempty"`
	Body           map[string]string `json:"body,omitempty"`
	Response       []string          `json:"response,omitempty"`
}

type sentRequest struct {
	command, method, path string
	query                 []string
	hasKey                bool
	body                  any
}

// Fields the CLI makes decisions on. Everything else is passed through to the caller unchanged.
var responseFields = map[string][]string{
	"GET /v1/jobs/{id}":         {"id", "status", "result", "errorCode", "errorMessage"},
	"GET /v1/ai-tasks/{taskId}": {"taskId", "status", "result", "errorCode", "errorMessage"},
	"GET /v1/remakes/{id}": {
		"id", "status", "errorCode", "errorMessage", "finalAssetId", "currentJob.id", "importJob.id",
		"segments[].id", "segments[].seq", "segments[].status", "segments[].imageStatus", "segments[].errorCode",
		"segments[].errorMessage", "segments[].job.id", "segments[].imageJob.id",
	},
	"POST /v1/remakes/{id}/quote": {
		"segments[].segmentId", "segments[].storyboardCredits", "segments[].storyboardReady",
	},
	"POST /v1/remakes/source-people": {"status", "jobId"},
	"GET /v1/open/briefing":          {"defaultModels"},
	"GET /v1/canvas-projects/{id}":   {"version", "doc"},
}

// Cases the documented examples do not reach (missing endpoints + optional flags).
var contractCommands = [][]string{
	// Auth & identity endpoints (5 endpoints: device code/token/refresh/logout + /v1/me)
	{"auth", "login", "--no-browser", "--device-label", "dev", "--host", "claude-code", "--scopes", "account:read,media:read"},
	{"auth", "wait", "--device-code", "dc-1"},
	{"auth", "account"},
	{"auth", "status", "--verify"},
	{"auth", "logout"},

	// Drama workspace push (3 PUT endpoints: bible, episode script, episode storyboard)
	{"drama", "push", "1", "--dir", "drama-ws"},

	// Remaining translation download endpoints (3 GET endpoints)
	{"translate", "download", "1", "--type", "audio", "--out", "trans-audio.mp3"},
	{"translate", "download", "1", "--multi", "--type", "subtitle", "--out", "multi-sub.srt"},
	{"translate", "download", "1", "--multi", "--type", "audio", "--out", "multi-audio.mp3"},

	// Remake step endpoints (including GET /v1/remakes/source-people via RUNNING -> SUCCEEDED flow)
	{"remake", "step", "create", "--link", "x", "--title", "t", "--country", "US", "--language", "en", "--video-model", "v",
		"--resolution", "720p", "--aspect-ratio", "9:16", "--image-model", "i", "--channel", "normal", "--voice-id", "a",
		"--burn-subtitle", "--no-dialogue", "--character", "1=P1", "--environment", "2"},
	{"remake", "step", "people", "--source-asset", "1", "--language", "en", "--refresh"},
	{"remake", "step", "people", "--source-asset", "2", "--language", "en"},
	{"remake", "step", "settings", "7", "--video-model", "v", "--clear-image-model"},
	{"remake", "step", "quote", "7", "--segment", "1", "--channel", "normal"},
	{"remake", "step", "erase", "7", "--method", "auto_area", "--model", "area", "--area", `{"x":0,"y":0,"width":1,"height":1}`},
	{"remake", "step", "erase", "7", "--method", "custom", "--areas", `[{"x":0,"y":0,"width":1,"height":1}]`},
	{"remake", "step", "analyze", "7", "--use-erased", "--refresh", "--overwrite"},
	{"remake", "step", "storyboard", "7", "--segment", "1"},
	{"remake", "step", "storyboard", "7", "--segment", "1,2", "--credit-ceiling", "9"},
	{"remake", "step", "video", "7", "--segment", "1", "--model", "m", "--prompt", "p", "--duration", "5",
		"--resolution", "720p", "--channel", "normal", "--revision", "r"},

	// Optional query and body flag coverage
	{"media", "list", "--kind", "IMAGE", "--origin", "UPLOAD", "--source-biz-type", "DRAMA", "--source-job-type", "AUDIO_TTS",
		"--background", "--favorite", "--keyword", "k", "--sort", "LATEST", "--cursor", "c", "--limit", "10"},
	{"job", "list", "--status", "RUNNING", "--cursor", "c", "--limit", "10"},
	{"credits", "ledger", "--scope", "team", "--direction", "DEBIT", "--cursor", "c", "--limit", "10"},
	{"character", "list", "--status", "READY", "--cursor", "c", "--limit", "10"},
	{"character", "voices", "--lang", "en", "--gender", "female", "--tag", "warm"},
	{"product", "list", "--keyword", "k", "--cursor", "c", "--limit", "10"},
	{"drama", "list", "--cursor", "c", "--limit", "10"},
	{"pdp", "list", "--cursor", "c", "--limit", "10"},
	{"canvas", "list", "--cursor", "c", "--limit", "10"},
	{"remake", "list", "--cursor", "c", "--sort", "CREATED_DESC", "--limit", "10"},
	{"remake", "step", "list", "--cursor", "c", "--limit", "10"},
	{"space", "assets", "--folder-id", "1", "--cursor", "c", "--limit", "10"},
	{"translate", "languages", "--provider", "TENCENT_MPS"},
	{"translate", "quote", "--video", "1", "--provider", "TENCENT_MPS", "--subtitle-source", "OCR", "--erase-subtitles", "--burn-subtitle", "--lip-sync"},
	{"translate", "run", "--video", "1", "--source-lang", "zh", "--target-lang", "en", "--provider", "TENCENT_MPS",
		"--subtitle-source", "OCR", "--erase-subtitles", "--burn-subtitle", "--lip-sync", "--speakers", "2", "--no-wait"},
	{"translate", "multi", "create", "--video", "1", "--source-lang", "zh", "--target-lang", "en", "--speakers", "2",
		"--lip-sync", "--burn-subtitle", "--erase-subtitles", "--preserve-bg"},
	{"translate", "multi", "resume", "1", "--expected-credits", "10"},
}

var contractPlaceholder = regexp.MustCompile(`<[^>]+>`)

func exampleArgs(t *testing.T, example string) []string {
	t.Helper()
	example = strings.ReplaceAll(contractPlaceholder.ReplaceAllString(example, "x"), "'[...]'", `'[{"videoAssetId":"1"}]'`)
	var args []string
	for _, m := range regexp.MustCompile(`"((?:[^"\\]|\\.)*)"|'([^']*)'|(\S+)`).FindAllStringSubmatch(example, -1) {
		args = append(args, m[1]+m[2]+m[3])
	}
	if len(args) == 0 || args[0] != "pinepix" {
		t.Fatalf("unsupported example: %s", example)
	}
	return args[1:]
}

// recordCommandRequests runs every documented example against a stub server.
func recordCommandRequests(t *testing.T) []sentRequest {
	t.Helper()
	t.Chdir(t.TempDir())
	for name, content := range map[string]string{
		"product.png": "\x89PNG\r\n\x1a\n", "ref.mp4": "video", "script.srt": "1\n00:00:00,000 --> 00:00:01,000\nhi\n",
		"script.txt": "hi", "canvas.json": `{"nodes":[],"edges":[]}`, "story/ep1.md": "# 1\n",
		"storyboard-draft.json":          `{"groups":[{"client_id":"ep1","title":"Ep1","nodes":[{"client_id":"s1","type":"video","title":"Shot 1","prompt":"Push in on @Image 1","aspect_ratio":"16:9","duration_seconds":5,"references":["1001"]}]}]}`,
		"drama-ws/cast/bible.json":       `{"projectId":"1","version":1,"bible":{}}`,
		"drama-ws/story/episode-01.json": `{"projectId":"1","episodeNumber":1,"version":1,"script":{}}`,
		"drama-ws/shots/episode-01.json": `{"projectId":"1","episodeNumber":1,"version":1,"storyboard":{}}`,
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex // media stage uploads files concurrently
	var sent []sentRequest
	command := ""
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if !strings.HasPrefix(r.URL.Path, "/v1/") {
			_, _ = w.Write([]byte("file"))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		req := sentRequest{command: command, method: r.Method, path: r.URL.Path, hasKey: r.Header.Get("Idempotency-Key") != ""}
		for name := range r.URL.Query() {
			req.query = append(req.query, name)
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req.body); err != nil {
				t.Errorf("%s: %s sent invalid JSON: %v", command, r.URL.Path, err)
			}
		}
		sent = append(sent, req)
		item := map[string]any{
			"id": "1", "taskId": "1", "jobId": "1", "assetId": "1", "status": "SUCCEEDED", "version": 1,
			"doc":                     map[string]any{"nodes": []any{}, "edges": []any{}},
			"result":                  map[string]any{"assetId": "1"},
			"uploadUrl":               srv.URL + "/upload",
			"downloadUrl":             srv.URL + "/file",
			"url":                     srv.URL + "/file",
			"storageKey":              "k",
			"method":                  "PUT",
			"defaultModels":           map[string]string{"image": "m", "video": "m"},
			"models":                  []any{map[string]any{"code": "m", "limits": map[string]any{"maskEdit": true, "maxReferenceImages": 9}}},
			"segments":                []any{map[string]any{"id": "1", "segmentId": "1", "imageStatus": "GENERATING", "storyboardCredits": 1}, map[string]any{"id": "2", "segmentId": "2", "imageStatus": "GENERATING", "storyboardCredits": 1}},
			"deviceCode":              "dc-1",
			"userCode":                "ABCD-1234",
			"verificationUri":         "https://example.invalid/device",
			"verificationUriComplete": "https://example.invalid/device?user_code=ABCD-1234",
			"expiresIn":               3600,
			"interval":                1,
			"accessToken":             "new-access-token",
			"refreshToken":            "new-refresh-token",
			"tokenType":               "Bearer",
			"scopes":                  []string{"account:read"},
		}
		if r.URL.Path == "/v1/remakes/source-people" && r.Method == http.MethodPost {
			if bodyMap, ok := req.body.(map[string]any); ok && fmt.Sprint(bodyMap["sourceAssetId"]) == "2" {
				item["status"] = "RUNNING"
			}
		}
		var data any = item
		if strings.HasSuffix(r.URL.Path, "/episodes") && r.Method == http.MethodGet {
			data = []any{map[string]any{"number": 1}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "OK", "data": data})
	}))
	defer srv.Close()

	app, out, _, creds, clk := newTestApp(t, srv.URL)
	commands := slices.Clone(contractCommands)
	for _, entry := range schema.List() {
		if entry.Endpoint == "" || strings.HasPrefix(entry.Command, "auth ") {
			continue
		}
		args := exampleArgs(t, entry.Example)
		commands = append(commands, args)
		if slices.Contains(args, "--no-wait") {
			commands = append(commands, slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "--no-wait" }))
		}
	}
	for _, args := range commands {
		mu.Lock()
		command = strings.Join(args, " ")
		mu.Unlock()
		expiresAt := clk.Now().Add(24 * time.Hour)
		if len(args) >= 2 && args[0] == "auth" && args[1] == "account" {
			// Force proactive refresh so POST /v1/auth/device/refresh is exercised alongside GET /v1/me.
			expiresAt = clk.Now().Add(-1 * time.Minute)
		}
		_ = creds.Set(config.DefaultProfileName, &auth.Credentials{
			AuthType: auth.AuthTypeOAuth, AccessToken: "t", RefreshToken: "r-1", ExpiresAt: expiresAt,
		})
		out.Reset()
		if code := app.Execute(context.Background(), args); code != exitcode.OK {
			t.Errorf("%s: exit %d: %s", command, code, out.String())
		}
	}
	return sent
}

func TestAPIContract(t *testing.T) {
	snapshotPath, err := filepath.Abs(contractSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	sent := recordCommandRequests(t)

	operations := map[string]contractOperation{}
	if openAPI := os.Getenv(contractRefreshEnv); openAPI != "" {
		operations = extractContract(t, openAPI, sent)
		data, err := json.MarshalIndent(operations, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if t.Failed() {
			return
		}
		if err := os.WriteFile(snapshotPath, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		data, err := os.ReadFile(snapshotPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &operations); err != nil {
			t.Fatal(err)
		}
		if checkOpenAPI := os.Getenv(contractCheckEnv); checkOpenAPI != "" {
			live := extractContract(t, checkOpenAPI, sent)
			diffContractOperations(t, operations, live)
		}
	}

	exercised := map[string]bool{}
	for _, req := range sent {
		key, ok := matchOperation(operations, req.method, req.path)
		if !ok {
			t.Errorf("%s: %s %s is not in the contract", req.command, req.method, req.path)
			continue
		}
		exercised[key] = true
		op := operations[key]
		if req.hasKey && api.HonorsIdempotencyKey(req.method, req.path) != (op.IdempotencyKey != "") {
			t.Errorf("%s: ignoresIdempotencyKey is out of date for %s (contract: %q)", req.command, key, op.IdempotencyKey)
		}
		if op.IdempotencyKey == "required" && !req.hasKey {
			t.Errorf("%s: %s requires an idempotency key", req.command, key)
		}
		for _, name := range req.query {
			if !slices.Contains(op.Query, name) {
				t.Errorf("%s: %s has no query parameter %q", req.command, key, name)
			}
		}
		fields := map[string]any{}
		flattenBody(req.body, "", fields)
		for _, name := range op.RequiredBody {
			if _, ok := fields[name]; !ok {
				t.Errorf("%s: %s requires body field %q", req.command, key, name)
			}
		}
		for name, value := range fields {
			if want, ok := op.Body[name]; !ok {
				t.Errorf("%s: %s has no body field %q", req.command, key, name)
			} else if !matchesType(want, value) {
				t.Errorf("%s: %s body field %q must be %s, sent %v", req.command, key, name, want, value)
			}
		}
	}
	for key, want := range responseFields {
		if !reflect.DeepEqual(operations[key].Response, want) {
			t.Errorf("%s: response fields changed, refresh the contract snapshot", key)
		}
	}
	for _, entry := range schema.List() {
		if !entry.Billable {
			continue
		}
		for _, m := range regexp.MustCompile(`(POST) (/v1/\S+)`).FindAllStringSubmatch(entry.Endpoint, -1) {
			key, ok := matchOperation(operations, m[1], m[2])
			if !ok || !exercised[key] || operations[key].IdempotencyKey != "required" {
				t.Errorf("%s: paid endpoint %s is not covered by the contract test", entry.Command, m[2])
			}
		}
	}
}

func matchOperation(operations map[string]contractOperation, method, path string) (string, bool) {
	got := strings.Split(method+" "+path, "/")
	best, bestLiterals := "", -1
	for key := range operations {
		want := strings.Split(key, "/")
		if len(want) != len(got) {
			continue
		}
		literals, ok := 0, true
		for i := range want {
			switch {
			case want[i] == got[i]:
				literals++
			case !strings.HasPrefix(want[i], "{"):
				ok = false
			}
		}
		if ok && literals > bestLiterals {
			best, bestLiterals = key, literals
		}
	}
	return best, bestLiterals >= 0
}

func flattenBody(value any, path string, out map[string]any) {
	if path != "" {
		out[path] = value
	}
	switch v := value.(type) {
	case map[string]any:
		for name, child := range v {
			flattenBody(child, strings.TrimPrefix(path+"."+name, "."), out)
		}
	case []any:
		for _, child := range v {
			flattenBody(child, path+"[]", out)
		}
	}
}

// matchesType checks a sent value against "string", "string:A|B", "integer", "int64", "number", "boolean", "object", "array", or "any".
func matchesType(want string, value any) bool {
	kind, enum, hasEnum := strings.Cut(want, ":")
	switch v := value.(type) {
	case string:
		if kind == "int64" { // IDs exceed the exact range of JSON numbers in many clients, so they travel as strings
			_, err := strconv.ParseInt(v, 10, 64)
			return err == nil
		}
		return kind == "any" || kind == "string" && (!hasEnum || slices.Contains(strings.Split(enum, "|"), v))
	case float64:
		return kind == "any" || kind == "number" || (kind == "integer" || kind == "int64") && v == float64(int64(v))
	case bool:
		return kind == "any" || kind == "boolean"
	case []any:
		return kind == "any" || kind == "array"
	case map[string]any:
		return kind == "any" || kind == "object"
	default:
		return kind == "any"
	}
}

type openAPIDoc map[string]any

func (d openAPIDoc) object(value any) map[string]any {
	node, _ := value.(map[string]any)
	if ref, ok := node["$ref"].(string); ok {
		components, _ := d["components"].(map[string]any)
		schemas, _ := components["schemas"].(map[string]any)
		return d.object(schemas[strings.TrimPrefix(ref, "#/components/schemas/")])
	}
	return node
}

func (d openAPIDoc) bodySchema(value any) map[string]any {
	node, _ := value.(map[string]any)
	content, _ := node["content"].(map[string]any)
	for _, media := range content {
		m, _ := media.(map[string]any)
		return d.object(m["schema"])
	}
	return nil
}

// field resolves a flattened path such as "segments[].job.id"; free-form objects accept any path below them.
func (d openAPIDoc) field(node map[string]any, path string) (map[string]any, bool) {
	for _, part := range strings.Split(strings.ReplaceAll(path, "[]", ".[]"), ".") {
		if len(node) == 0 {
			return map[string]any{}, true
		}
		if part == "[]" {
			node = d.object(node["items"])
			continue
		}
		properties, _ := node["properties"].(map[string]any)
		if child, ok := properties[part]; ok {
			node = d.object(child)
		} else if extra, ok := node["additionalProperties"]; ok && extra != false {
			node = d.object(extra)
		} else if len(properties) == 0 {
			node = nil
		} else {
			return nil, false
		}
	}
	return node, true
}

func typeName(node map[string]any) string {
	kind, _ := node["type"].(string)
	if kind == "" {
		return "any"
	}
	if node["format"] == "int64" {
		return "int64"
	}
	if values, ok := node["enum"].([]any); ok {
		names := make([]string, 0, len(values))
		for _, v := range values {
			names = append(names, fmt.Sprint(v))
		}
		return kind + ":" + strings.Join(names, "|")
	}
	return kind
}

func extractContract(t *testing.T, path string, sent []sentRequest) map[string]contractOperation {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc openAPIDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	paths, _ := doc["paths"].(map[string]any)
	known := map[string]contractOperation{}
	nodes := map[string]map[string]any{}
	for p, methods := range paths {
		for method, node := range methods.(map[string]any) {
			key := strings.ToUpper(method) + " " + p
			known[key] = contractOperation{}
			nodes[key], _ = node.(map[string]any)
		}
	}

	out := map[string]contractOperation{}
	for _, req := range sent {
		key, ok := matchOperation(known, req.method, req.path)
		if !ok {
			t.Errorf("%s: the server has no %s %s", req.command, req.method, req.path)
			continue
		}
		op := out[key]
		parameters, _ := nodes[key]["parameters"].([]any)
		for _, raw := range parameters {
			p := raw.(map[string]any)
			name, _ := p["name"].(string)
			switch {
			case p["in"] == "header" && name == "Idempotency-Key":
				op.IdempotencyKey = map[bool]string{true: "required", false: "optional"}[p["required"] == true]
			case p["in"] == "query" && slices.Contains(req.query, name) && !slices.Contains(op.Query, name):
				op.Query = append(op.Query, name)
				sort.Strings(op.Query)
			}
		}
		body := doc.bodySchema(nodes[key]["requestBody"])
		if required, ok := body["required"].([]any); ok {
			op.RequiredBody = nil
			for _, name := range required {
				op.RequiredBody = append(op.RequiredBody, name.(string))
			}
			sort.Strings(op.RequiredBody)
		}
		fields := map[string]any{}
		flattenBody(req.body, "", fields)
		for name := range fields {
			node, ok := doc.field(body, name)
			if body == nil || !ok {
				t.Errorf("%s: %s has no body field %q", req.command, key, name)
				continue
			}
			if op.Body == nil {
				op.Body = map[string]string{}
			}
			op.Body[name] = typeName(node)
		}
		out[key] = op
	}

	for key, fields := range responseFields {
		responses, _ := nodes[key]["responses"].(map[string]any)
		envelope := doc.bodySchema(responses["200"])
		for _, name := range fields {
			if node, ok := doc.field(envelope, "data."+name); envelope == nil || !ok || node == nil {
				t.Errorf("%s does not return %q", key, name)
			}
		}
		op := out[key]
		op.Response = fields
		out[key] = op
	}
	return out
}

func diffContractOperations(t *testing.T, snapshot, live map[string]contractOperation) {
	t.Helper()
	keys := make(map[string]struct{}, len(snapshot)+len(live))
	for k := range snapshot {
		keys[k] = struct{}{}
	}
	for k := range live {
		keys[k] = struct{}{}
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	for _, k := range sorted {
		sOp, inSnap := snapshot[k]
		lOp, inLive := live[k]
		if !inSnap {
			t.Errorf("contract snapshot is missing operation %q (refresh with %s)", k, contractRefreshEnv)
			continue
		}
		if !inLive {
			t.Errorf("contract snapshot has stale operation %q not exercised against OpenAPI (refresh with %s)", k, contractRefreshEnv)
			continue
		}
		if !reflect.DeepEqual(sOp, lOp) {
			sJSON, _ := json.Marshal(sOp)
			lJSON, _ := json.Marshal(lOp)
			t.Errorf("contract snapshot drift for %q:\nsnapshot: %s\nopenapi:  %s", k, sJSON, lJSON)
		}
	}
}
