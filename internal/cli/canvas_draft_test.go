package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

type canvasBox struct {
	id         string
	x, y, w, h float64
}

func (b canvasBox) overlaps(other canvasBox) bool {
	return b.x < other.x+other.w && b.x+b.w > other.x &&
		b.y < other.y+other.h && b.y+b.h > other.y
}

func boxFromCanvasNode(node map[string]any) canvasBox {
	pos, _ := node["position"].(map[string]any)
	x, _ := floatFromAny(pos["x"])
	y, _ := floatFromAny(pos["y"])
	w, h := existingNodeDimensions(node)
	return canvasBox{id: strFromAny(node["id"]), x: x, y: y, w: w, h: h}
}

func TestCanvasDraftLayoutIdempotencyAndZeroCredits(t *testing.T) {
	var (
		mu         sync.Mutex
		version    = 2
		currentDoc = map[string]any{
			"nodes": []any{
				map[string]any{
					"id":       "existing-1",
					"type":     "kalo-generate",
					"position": map[string]any{"x": 100.0, "y": 80.0},
					"data":     map[string]any{"type": "kalo-generate", "kind": "image", "prompt": "existing hero"},
				},
			},
			"edges": []any{},
		}
		patchCalls atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/canvas-projects/cv-100" {
			t.Errorf("canvas draft must only call canvas-projects endpoint (zero credits), got %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("X-Credit-Ceiling") != "" {
			t.Errorf("canvas draft must never send billable X-Credit-Ceiling header")
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"traceId": "tr-cv-get",
				"data": map[string]any{
					"id":      "cv-100",
					"name":    "Episode 1 Board",
					"version": version,
					"doc":     currentDoc,
				},
			})
		case http.MethodPatch:
			patchCalls.Add(1)
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("invalid PATCH JSON: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			gotVer, _ := intFromJSONValue(body["version"])
			if gotVer != version {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    "CANVAS_PROJECT_VERSION_CONFLICT",
					"message": "version mismatch",
				})
				return
			}
			version++
			currentDoc, _ = body["doc"].(map[string]any)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"traceId": "tr-cv-patch",
				"data": map[string]any{
					"id":      "cv-100",
					"name":    "Episode 1 Board",
					"version": version,
					"doc":     currentDoc,
				},
			})
		default:
			t.Errorf("unexpected method: %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	app, out, errOut, credStore, clk := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType:    auth.AuthTypeOAuth,
		AccessToken: "secret-oauth-token-must-not-leak",
		ExpiresAt:   clk.Now().Add(time.Hour),
	})

	draftFile := filepath.Join(t.TempDir(), "draft.json")
	draftJSON := `{
		"groups": [
			{
				"client_id": "ep1_shots",
				"title": "第 1 集分镜草稿",
				"nodes": [
					{
						"client_id": "shot_1",
						"type": "video",
						"title": "镜头 1 · 巷口逼近",
						"prompt": "参考@图片1和@图片2，慢推近景",
						"aspect_ratio": "16:9",
						"duration_seconds": 5,
						"references": ["10001", "10002"]
					},
					{
						"client_id": "shot_2",
						"type": "image",
						"title": "镜头 2 · 关键帧",
						"prompt": "参考@Image 1，雨夜霓虹",
						"aspect_ratio": "9:16",
						"references": ["10001"]
					}
				]
			}
		],
		"nodes": [
			{
				"client_id": "director_note",
				"type": "text",
				"title": "导演备注",
				"prompt": "保持 180° 轴线不越轴"
			}
		]
	}`
	if err := os.WriteFile(draftFile, []byte(draftJSON), 0o600); err != nil {
		t.Fatalf("write draft file: %v", err)
	}

	// 1. First execution lays out groups + nodes with zero overlap and returns pure JSON on stdout.
	out.Reset()
	errOut.Reset()
	code := app.Execute(context.Background(), []string{
		"canvas", "draft", "cv-100",
		"--input", draftFile,
		"--idempotency-key", "draft-ep1-key",
		"--output", "json",
	})
	if code != exitcode.OK {
		t.Fatalf("canvas draft failed: code=%d stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
	if strings.Contains(out.String(), "secret-oauth-token") {
		t.Fatalf("stdout must never contain credentials: %s", out.String())
	}
	env := decodeEnvelope(t, out)
	if !env.OK {
		t.Fatalf("expected ok=true envelope, got %+v", env)
	}
	data := env.Data.(map[string]any)
	if data["project_id"] != "cv-100" || data["reused"] != false || data["version"].(float64) != 3 {
		t.Fatalf("unexpected draft result: %+v", data)
	}
	canvasURL, _ := data["canvas_url"].(string)
	if !strings.HasSuffix(canvasURL, "/dashboard/flow-canvas/cv-100") || strings.Contains(canvasURL, "?") || strings.Contains(canvasURL, "@") {
		t.Fatalf("canvas_url must point to FlowCanvas without credentials/query, got %q", canvasURL)
	}
	nodesOut, _ := data["nodes"].([]any)
	groupsOut, _ := data["groups"].([]any)
	if len(nodesOut) != 3 || len(groupsOut) != 1 {
		t.Fatalf("expected 3 nodes and 1 group mapping, got nodes=%v groups=%v", nodesOut, groupsOut)
	}
	if patchCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 PATCH call, got %d", patchCalls.Load())
	}

	// Verify layout geometry & native reference bindings inside persisted canvas doc.
	mu.Lock()
	persistedNodes, _ := currentDoc["nodes"].([]any)
	persistedEdges, _ := currentDoc["edges"].([]any)
	mu.Unlock()

	var existingBox canvasBox
	var newNonGroupBoxes []canvasBox
	var groupBoxes []canvasBox
	var refNodeCount int
	var shot1Data, shot2Data map[string]any

	for _, raw := range persistedNodes {
		m := raw.(map[string]any)
		id := strFromAny(m["id"])
		if id == "existing-1" {
			existingBox = boxFromCanvasNode(m)
			continue
		}
		box := boxFromCanvasNode(m)
		if box.overlaps(existingBox) {
			t.Fatalf("new node/group %+v overlaps existing node %+v", box, existingBox)
		}
		if box.x < existingBox.x+existingBox.w {
			t.Fatalf("new node/group %+v should be placed strictly right of existing node %+v", box, existingBox)
		}
		switch strFromAny(m["type"]) {
		case "group":
			groupBoxes = append(groupBoxes, box)
		case "kalo-media":
			refNodeCount++
			newNonGroupBoxes = append(newNonGroupBoxes, box)
		default:
			newNonGroupBoxes = append(newNonGroupBoxes, box)
			d, _ := m["data"].(map[string]any)
			if strFromAny(d["status"]) != "" && strFromAny(d["status"]) != "idle" {
				t.Fatalf("draft generate node must remain idle (zero billing), got %+v", d)
			}
			switch strFromAny(d["draftClientId"]) {
			case "shot_1":
				shot1Data = d
			case "shot_2":
				shot2Data = d
			}
		}
	}
	// Deduplicated shared asset 10001 + asset 10002 -> 2 reference media nodes.
	if refNodeCount != 2 {
		t.Fatalf("expected 2 deduplicated kalo-media reference nodes, got %d", refNodeCount)
	}
	// 2 refs on shot_1 + 1 ref on shot_2 = 3 edges.
	if len(persistedEdges) != 3 {
		t.Fatalf("expected 3 reference edges, got %d (%+v)", len(persistedEdges), persistedEdges)
	}
	if len(groupBoxes) != 1 {
		t.Fatalf("expected 1 group box, got %d", len(groupBoxes))
	}
	// Check pairwise non-overlap among all new non-group nodes.
	for i := 0; i < len(newNonGroupBoxes); i++ {
		for j := i + 1; j < len(newNonGroupBoxes); j++ {
			if newNonGroupBoxes[i].overlaps(newNonGroupBoxes[j]) {
				t.Fatalf("draft nodes overlap: %+v vs %+v", newNonGroupBoxes[i], newNonGroupBoxes[j])
			}
		}
	}
	// Verify promptMentions language matching (@图片1 vs @Image 1).
	shot1Mentions, _ := shot1Data["promptMentions"].([]any)
	shot2Mentions, _ := shot2Data["promptMentions"].([]any)
	if len(shot1Mentions) != 2 || shot1Mentions[0].(map[string]any)["name"] != "图片1" {
		t.Fatalf("expected zh promptMentions on shot_1, got %+v", shot1Mentions)
	}
	if len(shot2Mentions) != 1 || shot2Mentions[0].(map[string]any)["name"] != "Image 1" {
		t.Fatalf("expected en promptMentions on shot_2, got %+v", shot2Mentions)
	}

	// 2. Re-running with the same --idempotency-key must return reused=true without issuing any PATCH.
	out.Reset()
	code = app.Execute(context.Background(), []string{
		"canvas", "draft", "cv-100",
		"--input", draftFile,
		"--idempotency-key", "draft-ep1-key",
		"--output", "json",
	})
	if code != exitcode.OK {
		t.Fatalf("idempotent canvas draft failed: code=%d stdout=%s", code, out.String())
	}
	if patchCalls.Load() != 1 {
		t.Fatalf("idempotent retry must NOT call PATCH again, patchCalls=%d", patchCalls.Load())
	}
	reuseData := decodeEnvelope(t, out).Data.(map[string]any)
	if reuseData["reused"] != true || reuseData["version"].(float64) != 3 {
		t.Fatalf("expected reused=true at version 3, got %+v", reuseData)
	}
	reusedNodes, _ := reuseData["nodes"].([]any)
	reusedGroups, _ := reuseData["groups"].([]any)
	if len(reusedNodes) != 3 || len(reusedGroups) != 1 {
		t.Fatalf("reused mappings must match created mappings, got nodes=%v groups=%v", reusedNodes, reusedGroups)
	}
	if reusedNodes[0].(map[string]any)["node_id"] != nodesOut[0].(map[string]any)["node_id"] ||
		reusedGroups[0].(map[string]any)["group_id"] != groupsOut[0].(map[string]any)["group_id"] {
		t.Fatalf("reused IDs must equal originally created IDs: first=%v/%v second=%v/%v",
			nodesOut, groupsOut, reusedNodes, reusedGroups)
	}
}

func TestCanvasDraftCASConflictRetryPreservesConcurrentNodes(t *testing.T) {
	var (
		mu         sync.Mutex
		version    = 5
		patchCount int
		currentDoc = map[string]any{
			"nodes": []any{
				map[string]any{
					"id":       "orig-node",
					"type":     "kalo-text",
					"position": map[string]any{"x": 40.0, "y": 40.0},
					"data":     map[string]any{"type": "kalo-text", "text": "original"},
				},
			},
			"edges": []any{},
		}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"traceId": "tr-get",
				"data": map[string]any{
					"id":      "cv-cas",
					"version": version,
					"doc":     currentDoc,
				},
			})
		case http.MethodPatch:
			patchCount++
			if patchCount <= 2 {
				// Simulate another collaborator adding a node concurrently before our PATCH lands.
				version++
				nodes := currentDoc["nodes"].([]any)
				nodes = append(nodes, map[string]any{
					"id":       "teammate-node-" + string(rune('0'+patchCount)),
					"type":     "kalo-generate",
					"position": map[string]any{"x": float64(500 * patchCount), "y": 100.0},
					"data":     map[string]any{"type": "kalo-generate", "kind": "image", "prompt": "teammate work"},
				})
				currentDoc["nodes"] = nodes
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    "CANVAS_PROJECT_VERSION_CONFLICT",
					"message": "concurrent modification",
					"data":    map[string]any{"currentVersion": version},
				})
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotVer, _ := intFromJSONValue(body["version"])
			if gotVer != version {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "CANVAS_PROJECT_VERSION_CONFLICT"})
				return
			}
			version++
			currentDoc = body["doc"].(map[string]any)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"traceId": "tr-patch-ok",
				"data": map[string]any{
					"id":      "cv-cas",
					"version": version,
					"doc":     currentDoc,
				},
			})
		}
	}))
	defer srv.Close()

	app, out, _, credStore, clk := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType:    auth.AuthTypeOAuth,
		AccessToken: "tok",
		ExpiresAt:   clk.Now().Add(time.Hour),
	})

	// Feed simplified top-level nodes[] via stdin ("--input -").
	app.In = strings.NewReader(`{
		"nodes": [
			{"client_id": "s1", "type": "video", "title": "S1", "prompt": "Dolly in across rainy street", "duration_seconds": 6}
		]
	}`)

	code := app.Execute(context.Background(), []string{
		"canvas", "draft", "cv-cas",
		"--input", "-",
		"--idempotency-key", "cas-key-1",
		"--output", "json",
	})
	if code != exitcode.OK {
		t.Fatalf("CAS retry should succeed on 3rd attempt, got code=%d stdout=%s", code, out.String())
	}
	data := decodeEnvelope(t, out).Data.(map[string]any)
	if data["reused"] != false || data["version"].(float64) != 8 {
		t.Fatalf("expected version 8 after 2 conflicts + 1 success, got %+v", data)
	}

	mu.Lock()
	nodes := currentDoc["nodes"].([]any)
	mu.Unlock()

	seen := map[string]canvasBox{}
	for _, raw := range nodes {
		m := raw.(map[string]any)
		seen[strFromAny(m["id"])] = boxFromCanvasNode(m)
	}
	for _, mustKeep := range []string{"orig-node", "teammate-node-1", "teammate-node-2"} {
		if _, ok := seen[mustKeep]; !ok {
			t.Fatalf("CAS retry lost collaborator node %q; persisted=%v", mustKeep, seen)
		}
	}
	// New draft node must sit strictly right of teammate-node-2 (x=1000, w=400 -> right=1400).
	draftNodeID := data["nodes"].([]any)[0].(map[string]any)["node_id"].(string)
	draftBox := seen[draftNodeID]
	if draftBox.x < 1400+canvasDraftMarginRight {
		t.Fatalf("re-laid-out draft node %+v must avoid concurrent teammate-node-2 at right=1400", draftBox)
	}
}

func TestCanvasDraftValidationAndDryRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			t.Errorf("dry-run / invalid inputs must never send PATCH")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "OK",
			"data": map[string]any{
				"id":      "cv-val",
				"version": 1,
				"doc":     map[string]any{"nodes": []any{}, "edges": []any{}},
			},
		})
	}))
	defer srv.Close()

	app, out, _, credStore, clk := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType:    auth.AuthTypeOAuth,
		AccessToken: "tok",
		ExpiresAt:   clk.Now().Add(time.Hour),
	})

	cases := []struct {
		name  string
		stdin string
		args  []string
	}{
		{name: "missing input flag", args: []string{"canvas", "draft", "cv-val"}},
		{name: "missing file", args: []string{"canvas", "draft", "cv-val", "--input", filepath.Join(t.TempDir(), "nope.json")}},
		{name: "empty stdin", stdin: "   ", args: []string{"canvas", "draft", "cv-val", "--input", "-"}},
		{name: "array instead of object", stdin: `[]`, args: []string{"canvas", "draft", "cv-val", "--input", "-"}},
		{name: "empty object", stdin: `{}`, args: []string{"canvas", "draft", "cv-val", "--input", "-"}},
		{name: "group without nodes", stdin: `{"groups":[{"client_id":"g1","title":"G","nodes":[]}]}`, args: []string{"canvas", "draft", "cv-val", "--input", "-"}},
		{name: "duplicate node client_id", stdin: `{"nodes":[{"client_id":"n1","type":"text","prompt":"a"},{"client_id":"n1","type":"text","prompt":"b"}]}`, args: []string{"canvas", "draft", "cv-val", "--input", "-"}},
		{name: "invalid node type", stdin: `{"nodes":[{"client_id":"n1","type":"audio","prompt":"a"}]}`, args: []string{"canvas", "draft", "cv-val", "--input", "-"}},
		{name: "video missing prompt", stdin: `{"nodes":[{"client_id":"n1","type":"video"}]}`, args: []string{"canvas", "draft", "cv-val", "--input", "-"}},
		{name: "video duration above 30", stdin: `{"nodes":[{"client_id":"n1","type":"video","prompt":"x","duration_seconds":31}]}`, args: []string{"canvas", "draft", "cv-val", "--input", "-"}},
		{name: "video duration out of range", stdin: `{"nodes":[{"client_id":"n1","type":"video","prompt":"x","duration_seconds":99}]}`, args: []string{"canvas", "draft", "cv-val", "--input", "-"}},
		{name: "non-numeric reference asset id", stdin: `{"nodes":[{"client_id":"n1","type":"video","prompt":"x","references":["not-a-snowflake"]}]}`, args: []string{"canvas", "draft", "cv-val", "--input", "-"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			app.In = strings.NewReader(tc.stdin)
			code := app.Execute(context.Background(), tc.args)
			if code != exitcode.InvalidArgs {
				t.Fatalf("case %q: expected exit 2, got %d stdout=%s", tc.name, code, out.String())
			}
			env := decodeEnvelope(t, out)
			if env.OK {
				t.Fatalf("case %q: expected ok=false envelope", tc.name)
			}
		})
	}

	// Video duration 30 (upper boundary aligned with web FlowCanvas clamp) succeeds in dry-run.
	out.Reset()
	app.In = strings.NewReader(`{"nodes":[{"client_id":"n1","type":"video","prompt":"wide alley","duration_seconds":30}]}`)
	if code := app.Execute(context.Background(), []string{"canvas", "draft", "cv-val", "--input", "-", "--dry-run"}); code != exitcode.OK {
		t.Fatalf("canvas draft duration=30 --dry-run failed: code=%d stdout=%s", code, out.String())
	}

	// Dry-run previews payload without calling PATCH.
	out.Reset()
	app.In = strings.NewReader(`{"nodes":[{"client_id":"n1","type":"image","prompt":"wide alley"}]}`)
	if code := app.Execute(context.Background(), []string{"canvas", "draft", "cv-val", "--input", "-", "--dry-run"}); code != exitcode.OK {
		t.Fatalf("canvas draft --dry-run failed: code=%d stdout=%s", code, out.String())
	}
	dryData := decodeEnvelope(t, out).Data.(map[string]any)
	if dryData["dry_run"] != true || dryData["payload"] == nil {
		t.Fatalf("expected dry_run preview payload, got %+v", dryData)
	}
}

func TestResolveCanvasWebURLSanitization(t *testing.T) {
	if got := resolveCanvasWebURL("https://api.pinepixai.com", "12345", nil); got != "https://pinepixai.com/dashboard/flow-canvas/12345" {
		t.Fatalf("official api host should map to web host, got %q", got)
	}
	if got := resolveCanvasWebURL("https://user:secret@api.staging.pinepixai.com/v1?token=abc", "12345", nil); got != "https://staging.pinepixai.com/dashboard/flow-canvas/12345" {
		t.Fatalf("must strip userinfo/query from derived URL, got %q", got)
	}
	if got := resolveCanvasWebURL("https://api.pinepixai.com", "12345", map[string]any{
		"canvasUrl": "https://user:pass@app.pinepixai.com/dashboard/flow-canvas/12345?token=secret#frag",
	}); got != "https://app.pinepixai.com/dashboard/flow-canvas/12345" {
		t.Fatalf("must sanitize server-returned canvasUrl, got %q", got)
	}
}

func TestDramaContinuityFieldsRoundTripAndImageSlots(t *testing.T) {
	var (
		mu               sync.Mutex
		projectVersion   = 4
		pushedBible      map[string]any
		pushedScript     map[string]any
		pushedStoryboard map[string]any
		submittedImages  []map[string]any
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok := func(data any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "OK", "traceId": "tr-dr", "data": data})
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/drama/projects/dr-898":
			ok(map[string]any{
				"id":      "dr-898",
				"version": projectVersion,
				"bible": map[string]any{
					"title": "Rainy Alley",
					"locations": []any{
						map[string]any{
							"id":                    "L01",
							"name":                  "Old Courtyard",
							"imageAssetId":          "5001",
							"multiViewImageAssetId": "5002",
						},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/drama/projects/dr-898/episodes":
			// Real server DramaViews.EpisodeView shape: `number` (not `episodeNumber`), no per-episode `version`.
			ok([]any{
				map[string]any{
					"id":        "ep-898-1",
					"projectId": "dr-898",
					"number":    1,
					"status":    "READY",
					"updatedAt": "2027-01-01T00:00:00Z",
					"script":    map[string]any{"title": "Ep 1"},
					"storyboard": map[string]any{
						"spatialBibles": []any{
							map[string]any{
								"sceneId":           "S01",
								"cameraSide":        "south side of courtyard table",
								"screenLeftAnchor":  "wooden doorway",
								"centerLandmark":    "stone table",
								"screenRightAnchor": "wet alley window",
								"characterPlacements": []any{
									map[string]any{"characterId": "C01", "screenSide": "left", "facing": "right", "handProps": "envelope in right hand"},
								},
							},
						},
						"shots": []any{
							map[string]any{
								"id":                 "K001",
								"sceneId":            "S01",
								"entryState":         "Standing left of stone table holding envelope",
								"exitCue":            "Slides envelope to center of table",
								"foregroundAnchor":   "blurred lantern edge on screen left",
								"audioBridge":        "raindrops carry into next shot",
								"preferredSceneView": "low_angle",
							},
						},
					},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/drama/projects/dr-898/bible":
			_ = json.NewDecoder(r.Body).Decode(&pushedBible)
			if got, _ := intFromJSONValue(pushedBible["version"]); got != projectVersion {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "VERSION_CONFLICT", "message": "version mismatch"})
				return
			}
			projectVersion++
			ok(map[string]any{"id": "dr-898", "version": projectVersion, "bible": pushedBible["bible"]})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/drama/projects/dr-898/episodes/1/script":
			_ = json.NewDecoder(r.Body).Decode(&pushedScript)
			if got, _ := intFromJSONValue(pushedScript["version"]); got != projectVersion {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "VERSION_CONFLICT", "message": "version mismatch"})
				return
			}
			projectVersion++
			// Real server returns EpisodeView without `version`.
			ok(map[string]any{"id": "ep-898-1", "projectId": "dr-898", "number": 1, "script": pushedScript["script"], "updatedAt": "2027-01-01T00:01:00Z"})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/drama/projects/dr-898/episodes/1/storyboard":
			_ = json.NewDecoder(r.Body).Decode(&pushedStoryboard)
			if got, _ := intFromJSONValue(pushedStoryboard["version"]); got != projectVersion {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "VERSION_CONFLICT", "message": "version mismatch"})
				return
			}
			projectVersion++
			// Real server returns EpisodeView without `version`.
			ok(map[string]any{"id": "ep-898-1", "projectId": "dr-898", "number": 1, "storyboard": pushedStoryboard["storyboard"], "updatedAt": "2027-01-01T00:02:00Z"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/drama/projects/dr-legacy":
			ok(map[string]any{
				"id":      "dr-legacy",
				"version": 1,
				"bible":   map[string]any{"title": "Legacy Drama", "locations": []any{map[string]any{"id": "L01", "imageAssetId": "5001"}}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/drama/projects/dr-legacy/episodes":
			ok([]any{
				map[string]any{
					"id":         "ep-legacy-1",
					"projectId":  "dr-legacy",
					"number":     1,
					"script":     map[string]any{"title": "Ep 1"},
					"storyboard": map[string]any{"shots": []any{map[string]any{"id": "K001", "shot": "wide shot"}}},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drama/projects/dr-898/jobs/image":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			submittedImages = append(submittedImages, body)
			ok(map[string]any{"id": "job-img-1", "status": "QUEUED"})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, credStore, clk := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType:    auth.AuthTypeOAuth,
		AccessToken: "tok",
		ExpiresAt:   clk.Now().Add(time.Hour),
	})

	// 1. drama diff --pull reads real EpisodeView.number, writes all 3 snapshots with project version, and reports continuitySummary.
	ws := t.TempDir()
	out.Reset()
	if code := app.Execute(context.Background(), []string{"drama", "diff", "dr-898", "--dir", ws, "--pull"}); code != exitcode.OK {
		t.Fatalf("drama diff --pull failed: code=%d stdout=%s", code, out.String())
	}
	diffData := decodeEnvelope(t, out).Data.(map[string]any)
	pulledFiles, _ := diffData["pulledFiles"].([]any)
	if len(pulledFiles) != 3 {
		t.Fatalf("expected bible + script + storyboard pulled for real EpisodeView.number, got %+v", diffData)
	}
	for _, rel := range []string{
		filepath.Join("cast", "bible.json"),
		filepath.Join("story", "episode-01.json"),
		filepath.Join("shots", "episode-01.json"),
	} {
		raw, err := os.ReadFile(filepath.Join(ws, rel))
		if err != nil {
			t.Fatalf("expected pulled snapshot %s: %v", rel, err)
		}
		var snap map[string]any
		if err := json.Unmarshal(raw, &snap); err != nil {
			t.Fatalf("invalid snapshot JSON %s: %v", rel, err)
		}
		if v, ok := intFromJSONValue(snap["version"]); !ok || v != 4 {
			t.Fatalf("snapshot %s must carry project-level version 4, got %+v", rel, snap)
		}
	}
	summary, _ := diffData["continuitySummary"].(map[string]any)
	if summary == nil ||
		summary["spatialBibleCount"].(float64) != 1 ||
		summary["cutBridgeShotCount"].(float64) != 1 ||
		summary["preferredSceneViewShots"].(float64) != 1 ||
		summary["multiViewLocationCount"].(float64) != 1 {
		t.Fatalf("unexpected continuitySummary: %+v", diffData)
	}

	// Second drama diff without changes reports inSync=true across bible, script, and storyboard.
	out.Reset()
	if code := app.Execute(context.Background(), []string{"drama", "diff", "dr-898", "--dir", ws}); code != exitcode.OK {
		t.Fatalf("second drama diff failed: code=%d stdout=%s", code, out.String())
	}
	secondDiff := decodeEnvelope(t, out).Data.(map[string]any)
	if secondDiff["inSync"] != true {
		t.Fatalf("expected inSync=true right after --pull, got %+v", secondDiff)
	}

	// 2. drama push round-trips multiViewImageAssetId, spatialBibles, and all 5 Shot continuity fields with advancing project versions (4 -> 5 -> 6).
	out.Reset()
	if code := app.Execute(context.Background(), []string{"drama", "push", "dr-898", "--dir", ws}); code != exitcode.OK {
		t.Fatalf("drama push failed: code=%d stdout=%s", code, out.String())
	}
	pushData := decodeEnvelope(t, out).Data.(map[string]any)
	if pushed, _ := pushData["pushed"].([]any); len(pushed) != 3 {
		t.Fatalf("expected 3 pushed artifacts (bible/script/storyboard), got %+v", pushData)
	}
	if skipped, _ := pushData["skipped"].([]any); len(skipped) != 0 {
		t.Fatalf("expected 0 skipped artifacts, got %+v", pushData)
	}
	if pushedScript == nil {
		t.Fatalf("expected script PUT to be called")
	}
	bibleLocs := pushedBible["bible"].(map[string]any)["locations"].([]any)
	if bibleLocs[0].(map[string]any)["multiViewImageAssetId"] != "5002" {
		t.Fatalf("multiViewImageAssetId lost on push: %+v", pushedBible)
	}
	board := pushedStoryboard["storyboard"].(map[string]any)
	if len(board["spatialBibles"].([]any)) != 1 {
		t.Fatalf("spatialBibles lost on push: %+v", board)
	}
	shot := board["shots"].([]any)[0].(map[string]any)
	for _, field := range []string{"entryState", "exitCue", "foregroundAnchor", "audioBridge", "preferredSceneView"} {
		if strFromAny(shot[field]) == "" {
			t.Fatalf("shot field %q lost on push: %+v", field, shot)
		}
	}

	// 2b. After multi-file push, all local snapshots must carry the final project version (7),
	// so an immediate `drama diff` reports inSync=true and a second `drama push` succeeds without 409.
	for _, rel := range []string{
		filepath.Join("cast", "bible.json"),
		filepath.Join("story", "episode-01.json"),
		filepath.Join("shots", "episode-01.json"),
	} {
		raw, err := os.ReadFile(filepath.Join(ws, rel))
		if err != nil {
			t.Fatalf("failed reading post-push snapshot %s: %v", rel, err)
		}
		var snap map[string]any
		if err := json.Unmarshal(raw, &snap); err != nil {
			t.Fatalf("invalid post-push snapshot JSON %s: %v", rel, err)
		}
		if v, ok := intFromJSONValue(snap["version"]); !ok || v != 7 {
			t.Fatalf("post-push snapshot %s must be synced to final project version 7, got %+v", rel, snap)
		}
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"drama", "diff", "dr-898", "--dir", ws}); code != exitcode.OK {
		t.Fatalf("post-push drama diff failed: code=%d stdout=%s", code, out.String())
	}
	postPushDiff := decodeEnvelope(t, out).Data.(map[string]any)
	if postPushDiff["inSync"] != true {
		t.Fatalf("expected inSync=true immediately after drama push, got %+v", postPushDiff)
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"drama", "push", "dr-898", "--dir", ws}); code != exitcode.OK {
		t.Fatalf("second drama push failed: code=%d stdout=%s", code, out.String())
	}
	for _, rel := range []string{
		filepath.Join("cast", "bible.json"),
		filepath.Join("story", "episode-01.json"),
		filepath.Join("shots", "episode-01.json"),
	} {
		raw, err := os.ReadFile(filepath.Join(ws, rel))
		if err != nil {
			t.Fatalf("failed reading second-push snapshot %s: %v", rel, err)
		}
		var snap map[string]any
		if err := json.Unmarshal(raw, &snap); err != nil {
			t.Fatalf("invalid second-push snapshot JSON %s: %v", rel, err)
		}
		if v, ok := intFromJSONValue(snap["version"]); !ok || v != 10 {
			t.Fatalf("second-push snapshot %s must be synced to final project version 10, got %+v", rel, snap)
		}
	}

	// 3. Legacy server without #898/#899 fields succeeds cleanly and omits continuitySummary.
	out.Reset()
	if code := app.Execute(context.Background(), []string{"drama", "diff", "dr-legacy", "--dir", t.TempDir()}); code != exitcode.OK {
		t.Fatalf("legacy drama diff failed: code=%d stdout=%s", code, out.String())
	}
	legacyData := decodeEnvelope(t, out).Data.(map[string]any)
	if _, exists := legacyData["continuitySummary"]; exists {
		t.Fatalf("legacy drama diff should omit continuitySummary when zero, got %+v", legacyData)
	}

	// 4. drama shot image supports --scene-multiview (L01 -> L01:multiview), --character-layout dual_panel_60_40, and closeup_face (C01 -> C01:face).
	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"drama", "shot", "image", "dr-898",
		"--subject", "L01",
		"--scene-multiview",
		"--prompt", "2x2 four-view courtyard reference sheet",
		"--no-wait",
	}); code != exitcode.OK {
		t.Fatalf("drama shot image --scene-multiview failed: code=%d stdout=%s", code, out.String())
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"drama", "shot", "image", "dr-898",
		"--subject", "C01",
		"--character-layout", "dual_panel_60_40",
		"--prompt", "Young detective in dark wool trench coat",
		"--no-wait",
	}); code != exitcode.OK {
		t.Fatalf("drama shot image --character-layout failed: code=%d stdout=%s", code, out.String())
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"drama", "shot", "image", "dr-898",
		"--subject", "C01",
		"--character-layout", "closeup_face",
		"--prompt", "Young detective sharp eyes",
		"--no-wait",
	}); code != exitcode.OK {
		t.Fatalf("drama shot image --character-layout closeup_face failed: code=%d stdout=%s", code, out.String())
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{
		"drama", "shot", "image", "dr-898",
		"--subject", "C01:face",
		"--character-layout", "closeup_face",
		"--prompt", "Young detective sharp eyes",
		"--no-wait",
	}); code != exitcode.OK {
		t.Fatalf("drama shot image --subject C01:face --character-layout closeup_face failed: code=%d stdout=%s", code, out.String())
	}
	if len(submittedImages) != 4 {
		t.Fatalf("expected 4 image jobs, got %d", len(submittedImages))
	}
	if submittedImages[0]["subject"] != "L01:multiview" || submittedImages[0]["episodeNumber"] != nil {
		t.Fatalf("expected L01:multiview without episodeNumber, got %+v", submittedImages[0])
	}
	if submittedImages[1]["subject"] != "C01" || !strings.Contains(strFromAny(submittedImages[1]["prompt"]), "60/40") {
		t.Fatalf("expected dual_panel_60_40 guidance appended to prompt, got %+v", submittedImages[1])
	}
	if submittedImages[2]["subject"] != "C01:face" || submittedImages[2]["episodeNumber"] != nil {
		t.Fatalf("expected closeup_face on C01 to auto-normalize to C01:face, got %+v", submittedImages[2])
	}
	if submittedImages[3]["subject"] != "C01:face" {
		t.Fatalf("expected explicit C01:face with closeup_face to stay C01:face, got %+v", submittedImages[3])
	}

	// 5. Invalid combinations exit 2.
	for _, badArgs := range [][]string{
		{"drama", "shot", "image", "dr-898", "--episode", "1", "--subject", "L01", "--scene-multiview", "--prompt", "x"},
		{"drama", "shot", "image", "dr-898", "--subject", "C01:face", "--scene-multiview", "--prompt", "x"},
		{"drama", "shot", "image", "dr-898", "--subject", "C01", "--character-layout", "bad_layout", "--prompt", "x"},
		{"drama", "shot", "image", "dr-898", "--subject", "L01", "--scene-multiview", "--character-layout", "dual_panel_60_40", "--prompt", "x"},
		{"drama", "shot", "image", "dr-898", "--episode", "1", "--subject", "C01", "--character-layout", "dual_panel_60_40", "--prompt", "x"},
		{"drama", "shot", "image", "dr-898", "--subject", "L01", "--character-layout", "dual_panel_60_40", "--prompt", "x"},
		{"drama", "shot", "image", "dr-898", "--subject", "P01", "--character-layout", "single_portrait", "--prompt", "x"},
		{"drama", "shot", "image", "dr-898", "--subject", "S01", "--character-layout", "three_view", "--prompt", "x"},
		{"drama", "shot", "image", "dr-898", "--subject", "K001", "--character-layout", "closeup_face", "--prompt", "x"},
		{"drama", "shot", "image", "dr-898", "--subject", "L01:multiview", "--character-layout", "dual_panel_60_40", "--prompt", "x"},
		{"drama", "shot", "image", "dr-898", "--subject", "C01:face", "--character-layout", "dual_panel_60_40", "--prompt", "x"},
		{"drama", "shot", "image", "dr-898", "--subject", "prop-sword", "--character-layout", "single_portrait", "--prompt", "x"},
	} {
		out.Reset()
		if code := app.Execute(context.Background(), badArgs); code != exitcode.InvalidArgs {
			t.Fatalf("args %v must exit 2, got %d stdout=%s", badArgs, code, out.String())
		}
	}
}

func TestCanvasDraftDeterministicKeyAndErrorDetailsOn5xxAndNetworkFailure(t *testing.T) {
	var (
		mu         sync.Mutex
		version    = 1
		currentDoc = map[string]any{"nodes": []any{}, "edges": []any{}}
		patchCalls atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"traceId": "tr-get",
				"data":    map[string]any{"id": "cv-5xx", "version": version, "doc": currentDoc},
			})
		case http.MethodPatch:
			n := patchCalls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			// Simulate server persisting the draft before failing with 502 on the response path.
			version++
			currentDoc, _ = body["doc"].(map[string]any)
			if n == 1 {
				w.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "UPSTREAM_502", "message": "gateway timeout"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"traceId": "tr-patch",
				"data":    map[string]any{"id": "cv-5xx", "version": version, "doc": currentDoc},
			})
		}
	}))
	defer srv.Close()

	app, out, _, credStore, clk := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeOAuth, AccessToken: "tok", ExpiresAt: clk.Now().Add(time.Hour),
	})

	// 1. First call omits --idempotency-key and receives 502 after server persisted.
	// Error must include deterministic idempotencyKey and outcomeUnknown=true.
	out.Reset()
	app.In = strings.NewReader(`{"nodes":[{"client_id":"shot_1","type":"video","prompt":"slow push in"}]}`)
	code := app.Execute(context.Background(), []string{"canvas", "draft", "cv-5xx", "--input", "-", "--output", "json"})
	if code != exitcode.GeneralError {
		t.Fatalf("expected exit 1 on PATCH 502, got %d stdout=%s", code, out.String())
	}
	env := decodeEnvelope(t, out)
	if env.OK || env.Error == nil {
		t.Fatalf("expected error envelope, got %+v", env)
	}
	details, _ := env.Error.Details.(map[string]any)
	derivedKey := strFromAny(details["idempotencyKey"])
	if !strings.HasPrefix(derivedKey, "draft-") {
		t.Fatalf("expected deterministic draft-* idempotencyKey in error details, got %+v", details)
	}
	if details["outcomeUnknown"] != true {
		t.Fatalf("expected outcomeUnknown=true on PATCH 502, got %+v", details)
	}
	if !strings.Contains(env.Error.Message, derivedKey) {
		t.Fatalf("expected retry guidance mentioning %q in error message, got %q", derivedKey, env.Error.Message)
	}

	// 2. Retrying with semantically identical input (different whitespace, still no --idempotency-key)
	// derives the exact same key and reuses the persisted draft with zero extra PATCH calls.
	out.Reset()
	app.In = strings.NewReader("{\n  \"nodes\": [ { \"client_id\": \"shot_1\", \"type\": \"video\", \"prompt\": \"  slow push in  \" } ]\n}")
	code = app.Execute(context.Background(), []string{"canvas", "draft", "cv-5xx", "--input", "-", "--output", "json"})
	if code != exitcode.OK {
		t.Fatalf("expected deterministic retry to reuse persisted draft, got code=%d stdout=%s", code, out.String())
	}
	reuseData := decodeEnvelope(t, out).Data.(map[string]any)
	if reuseData["reused"] != true || reuseData["idempotency_key"] != derivedKey {
		t.Fatalf("expected reused=true with derived key %q, got %+v", derivedKey, reuseData)
	}
	if patchCalls.Load() != 1 {
		t.Fatalf("expected zero additional PATCH calls on retry, got %d", patchCalls.Load())
	}

	// 3. Network error during PATCH also returns idempotencyKey + outcomeUnknown=true.
	netSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"id": "cv-net", "version": 1, "doc": map[string]any{"nodes": []any{}, "edges": []any{}}},
			})
			return
		}
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer netSrv.Close()

	appNet, outNet, _, credsNet, clkNet := newTestApp(t, netSrv.URL)
	_ = credsNet.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeOAuth, AccessToken: "tok", ExpiresAt: clkNet.Now().Add(time.Hour),
	})
	appNet.In = strings.NewReader(`{"nodes":[{"client_id":"n1","type":"text","prompt":"hello"}]}`)
	code = appNet.Execute(context.Background(), []string{"canvas", "draft", "cv-net", "--input", "-", "--output", "json"})
	if code != exitcode.GeneralError {
		t.Fatalf("expected exit 1 on PATCH network error, got %d stdout=%s", code, outNet.String())
	}
	netEnv := decodeEnvelope(t, outNet)
	netDetails, _ := netEnv.Error.Details.(map[string]any)
	if strFromAny(netDetails["idempotencyKey"]) == "" || netDetails["outcomeUnknown"] != true {
		t.Fatalf("expected idempotencyKey and outcomeUnknown=true on network error, got %+v", netDetails)
	}
}

func TestCanvasDraftCASConflictExhaustedReturnsErrorWithKey(t *testing.T) {
	var patchCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"id": "cv-conflict", "version": 1, "doc": map[string]any{"nodes": []any{}, "edges": []any{}}},
			})
			return
		}
		patchCalls.Add(1)
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    "CANVAS_PROJECT_VERSION_CONFLICT",
			"message": "version conflict",
			"data":    map[string]any{"currentVersion": 2},
		})
	}))
	defer srv.Close()

	app, out, _, credStore, clk := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeOAuth, AccessToken: "tok", ExpiresAt: clk.Now().Add(time.Hour),
	})
	app.In = strings.NewReader(`{"nodes":[{"client_id":"n1","type":"text","prompt":"conflict test"}]}`)
	code := app.Execute(context.Background(), []string{"canvas", "draft", "cv-conflict", "--input", "-", "--idempotency-key", "k-conflict"})
	if code != exitcode.GeneralError {
		t.Fatalf("expected exit 1 after CAS 409 exhausted, got %d stdout=%s", code, out.String())
	}
	if patchCalls.Load() != maxCanvasDraftAttempts {
		t.Fatalf("expected %d PATCH attempts, got %d", maxCanvasDraftAttempts, patchCalls.Load())
	}
	env := decodeEnvelope(t, out)
	details, _ := env.Error.Details.(map[string]any)
	if details["idempotencyKey"] != "k-conflict" {
		t.Fatalf("expected idempotencyKey preserved on CAS exhaustion, got %+v", details)
	}
	if details["outcomeUnknown"] == true {
		t.Fatalf("CAS 409 exhaustion is a definitive rejection, outcomeUnknown must not be true: %+v", details)
	}
}

func TestCanvasDraftInputExceeding4MiBRejectedWithoutHTTP(t *testing.T) {
	var httpHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	app, out, _, credStore, clk := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeOAuth, AccessToken: "tok", ExpiresAt: clk.Now().Add(time.Hour),
	})

	oversized := `{"nodes":[{"client_id":"n1","type":"text","prompt":"` + strings.Repeat("a", maxCanvasDraftInputBytes) + `"}]}`

	// Stdin > 4 MiB
	out.Reset()
	app.In = strings.NewReader(oversized)
	if code := app.Execute(context.Background(), []string{"canvas", "draft", "cv-big", "--input", "-"}); code != exitcode.InvalidArgs {
		t.Fatalf("expected exit 2 for >4MiB stdin, got %d stdout=%s", code, out.String())
	}

	// File > 4 MiB
	bigFile := filepath.Join(t.TempDir(), "big.json")
	if err := os.WriteFile(bigFile, []byte(oversized), 0o600); err != nil {
		t.Fatalf("write big file: %v", err)
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"canvas", "draft", "cv-big", "--input", bigFile}); code != exitcode.InvalidArgs {
		t.Fatalf("expected exit 2 for >4MiB file, got %d stdout=%s", code, out.String())
	}

	if httpHits.Load() != 0 {
		t.Fatalf("oversized >4MiB input must fail before any HTTP call, got %d calls", httpHits.Load())
	}
}

func TestCanvasDraftIdempotencyKeyReusedDifferentInputAndPartialDeletion(t *testing.T) {
	var (
		mu         sync.Mutex
		version    = 1
		currentDoc = map[string]any{"nodes": []any{}, "edges": []any{}}
		patchCalls atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"id": "cv-hash", "version": version, "doc": currentDoc},
			})
		case http.MethodPatch:
			patchCalls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			version++
			currentDoc, _ = body["doc"].(map[string]any)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"id": "cv-hash", "version": version, "doc": currentDoc},
			})
		}
	}))
	defer srv.Close()

	app, out, _, credStore, clk := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeOAuth, AccessToken: "tok", ExpiresAt: clk.Now().Add(time.Hour),
	})

	originalInput := `{"groups":[{"client_id":"g1","title":"Ep1","nodes":[{"client_id":"s1","type":"image","prompt":"scene one"},{"client_id":"s2","type":"text","prompt":"note two"}]}]}`
	out.Reset()
	app.In = strings.NewReader(originalInput)
	if code := app.Execute(context.Background(), []string{"canvas", "draft", "cv-hash", "--input", "-", "--idempotency-key", "shared-key"}); code != exitcode.OK {
		t.Fatalf("initial canvas draft failed: code=%d stdout=%s", code, out.String())
	}

	// 1. Reusing the same key with different input exits 2 with IDEMPOTENCY_KEY_REUSED and issues no PATCH.
	out.Reset()
	app.In = strings.NewReader(`{"groups":[{"client_id":"g1","title":"Ep1","nodes":[{"client_id":"s1","type":"image","prompt":"DIFFERENT prompt"},{"client_id":"s2","type":"text","prompt":"note two"}]}]}`)
	code := app.Execute(context.Background(), []string{"canvas", "draft", "cv-hash", "--input", "-", "--idempotency-key", "shared-key"})
	if code != exitcode.InvalidArgs {
		t.Fatalf("expected exit 2 on IDEMPOTENCY_KEY_REUSED, got %d stdout=%s", code, out.String())
	}
	env := decodeEnvelope(t, out)
	if env.Error == nil || env.Error.Code != "IDEMPOTENCY_KEY_REUSED" {
		t.Fatalf("expected IDEMPOTENCY_KEY_REUSED error code, got %+v", env)
	}
	if patchCalls.Load() != 1 {
		t.Fatalf("different input with reused key must not send PATCH, patchCalls=%d", patchCalls.Load())
	}

	// 2. Delete one persisted node (s2) on the server, then re-run with the original input & same key:
	// returns reused=true and reports missing_client_ids=["s2"] with zero PATCH.
	mu.Lock()
	rawNodes := currentDoc["nodes"].([]any)
	filtered := make([]any, 0, len(rawNodes))
	for _, raw := range rawNodes {
		m := raw.(map[string]any)
		d, _ := m["data"].(map[string]any)
		if strFromAny(d["draftClientId"]) == "s2" {
			continue
		}
		filtered = append(filtered, raw)
	}
	currentDoc["nodes"] = filtered
	mu.Unlock()

	out.Reset()
	app.In = strings.NewReader(originalInput)
	code = app.Execute(context.Background(), []string{"canvas", "draft", "cv-hash", "--input", "-", "--idempotency-key", "shared-key"})
	if code != exitcode.OK {
		t.Fatalf("partial reuse should succeed with missing_client_ids, got %d stdout=%s", code, out.String())
	}
	reuseData := decodeEnvelope(t, out).Data.(map[string]any)
	if reuseData["reused"] != true {
		t.Fatalf("expected reused=true, got %+v", reuseData)
	}
	missing, _ := reuseData["missing_client_ids"].([]any)
	if len(missing) != 1 || missing[0] != "s2" {
		t.Fatalf("expected missing_client_ids=[\"s2\"], got %+v", reuseData)
	}
	if patchCalls.Load() != 1 {
		t.Fatalf("partial reuse must not send PATCH, patchCalls=%d", patchCalls.Load())
	}
}

func TestCanvasDraftPreflightLimitsExistingPlusNew(t *testing.T) {
	var (
		mu         sync.Mutex
		currentDoc map[string]any
		patchCalls atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPatch {
			patchCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"id": "cv-lim", "version": 2, "doc": currentDoc},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "OK",
			"data": map[string]any{"id": "cv-lim", "version": 1, "doc": currentDoc},
		})
	}))
	defer srv.Close()

	app, out, _, credStore, clk := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType: auth.AuthTypeOAuth, AccessToken: "tok", ExpiresAt: clk.Now().Add(time.Hour),
	})

	// 1. Existing 1998 nodes + 1 group + 2 draft nodes = 2001 > 2000 -> exit 2, no PATCH.
	existingNodes := make([]any, 1998)
	for i := range existingNodes {
		existingNodes[i] = map[string]any{
			"id":       fmt.Sprintf("ex-%d", i),
			"type":     "kalo-text",
			"position": map[string]any{"x": float64(i), "y": 0.0},
			"data":     map[string]any{"type": "kalo-text", "text": "x"},
		}
	}
	mu.Lock()
	currentDoc = map[string]any{"nodes": existingNodes, "edges": []any{}}
	mu.Unlock()

	out.Reset()
	app.In = strings.NewReader(`{"groups":[{"client_id":"g1","title":"G","nodes":[{"client_id":"n1","type":"text","prompt":"a"},{"client_id":"n2","type":"text","prompt":"b"}]}]}`)
	if code := app.Execute(context.Background(), []string{"canvas", "draft", "cv-lim", "--input", "-"}); code != exitcode.InvalidArgs {
		t.Fatalf("expected exit 2 when existing+new nodes > 2000, got %d stdout=%s", code, out.String())
	}

	// 2. Existing 3999 edges + 2 new ref edges = 4001 > 4000 -> exit 2, no PATCH.
	existingEdges := make([]any, 3999)
	for i := range existingEdges {
		existingEdges[i] = map[string]any{"id": fmt.Sprintf("e-%d", i), "source": "a", "target": "b"}
	}
	mu.Lock()
	currentDoc = map[string]any{"nodes": []any{}, "edges": existingEdges}
	mu.Unlock()

	out.Reset()
	app.In = strings.NewReader(`{"nodes":[{"client_id":"n1","type":"image","prompt":"p","references":["101","102"]}]}`)
	if code := app.Execute(context.Background(), []string{"canvas", "draft", "cv-lim", "--input", "-"}); code != exitcode.InvalidArgs {
		t.Fatalf("expected exit 2 when existing+new edges > 4000, got %d stdout=%s", code, out.String())
	}

	// 3. Existing 499 unique asset refs + 2 new unique asset refs = 501 > 500 -> exit 2, no PATCH.
	refNodes := make([]any, 499)
	for i := range refNodes {
		aid := strconv.Itoa(10000 + i)
		refNodes[i] = map[string]any{
			"id":       "m-" + aid,
			"type":     "kalo-media",
			"assetId":  aid,
			"position": map[string]any{"x": 0.0, "y": float64(i)},
			"data":     map[string]any{"type": "kalo-media", "assetId": aid},
		}
	}
	mu.Lock()
	currentDoc = map[string]any{"nodes": refNodes, "edges": []any{}}
	mu.Unlock()

	out.Reset()
	app.In = strings.NewReader(`{"nodes":[{"client_id":"n1","type":"image","prompt":"p","references":["90001","90002"]}]}`)
	if code := app.Execute(context.Background(), []string{"canvas", "draft", "cv-lim", "--input", "-"}); code != exitcode.InvalidArgs {
		t.Fatalf("expected exit 2 when existing+new unique asset refs > 500, got %d stdout=%s", code, out.String())
	}
	if patchCalls.Load() != 0 {
		t.Fatalf("preflight limit rejections must never send PATCH, got %d", patchCalls.Load())
	}

	// Referencing an already-counted asset keeps unique refs at 499 <= 500 and succeeds.
	out.Reset()
	app.In = strings.NewReader(`{"nodes":[{"client_id":"n1","type":"image","prompt":"p","references":["10000"]}]}`)
	if code := app.Execute(context.Background(), []string{"canvas", "draft", "cv-lim", "--input", "-"}); code != exitcode.OK {
		t.Fatalf("expected deduped existing asset ref to stay within 500 limit, got %d stdout=%s", code, out.String())
	}
	if patchCalls.Load() != 1 {
		t.Fatalf("expected 1 PATCH for valid within-limit draft, got %d", patchCalls.Load())
	}
}

func TestDramaPushPreservesStaleFileOptimisticLock(t *testing.T) {
	var (
		mu              sync.Mutex
		projectVersion  = 10
		sentScriptVer   int
		scriptPutCalled bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/v1/drama/projects/dr-lock/bible":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if got, _ := intFromJSONValue(body["version"]); got != projectVersion {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "DRAMA_VERSION_CONFLICT", "message": "version mismatch"})
				return
			}
			projectVersion++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"traceId": "tr-lock-1",
				"data":    map[string]any{"id": "dr-lock", "version": projectVersion, "bible": body["bible"]},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/drama/projects/dr-lock/episodes/1/script":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			scriptPutCalled = true
			sentScriptVer, _ = intFromJSONValue(body["version"])
			if sentScriptVer != projectVersion {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "DRAMA_VERSION_CONFLICT", "message": "stale script version"})
				return
			}
			projectVersion++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"traceId": "tr-lock-2",
				"data":    map[string]any{"id": "ep-1", "projectId": "dr-lock", "number": 1, "script": body["script"]},
			})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, out, _, credStore, clk := newTestApp(t, srv.URL)
	_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType:    auth.AuthTypeOAuth,
		AccessToken: "tok",
		ExpiresAt:   clk.Now().Add(time.Hour),
	})

	ws := t.TempDir()
	if err := writeJSONAtomic(filepath.Join(ws, "cast", "bible.json"), map[string]any{
		"projectId": "dr-lock",
		"version":   10,
		"bible":     map[string]any{"title": "Fresh Bible"},
	}); err != nil {
		t.Fatalf("write bible: %v", err)
	}
	if err := writeJSONAtomic(filepath.Join(ws, "story", "episode-01.json"), map[string]any{
		"projectId":     "dr-lock",
		"episodeNumber": 1,
		"version":       2,
		"script":        map[string]any{"title": "Stale Script"},
	}); err != nil {
		t.Fatalf("write script: %v", err)
	}

	out.Reset()
	code := app.Execute(context.Background(), []string{"drama", "push", "dr-lock", "--dir", ws})
	if code == exitcode.OK {
		t.Fatalf("expected stale script snapshot to trigger 409 conflict instead of silently overwriting, stdout=%s", out.String())
	}
	if !scriptPutCalled || sentScriptVer != 2 {
		t.Fatalf("stale script must send its own version 2 (not bumped 11), called=%v sentVer=%d", scriptPutCalled, sentScriptVer)
	}
	// Already-pushed bible.json must keep its updated version 11.
	rawBible, err := os.ReadFile(filepath.Join(ws, "cast", "bible.json"))
	if err != nil {
		t.Fatalf("read bible: %v", err)
	}
	var bibleSnap map[string]any
	if err := json.Unmarshal(rawBible, &bibleSnap); err != nil {
		t.Fatalf("unmarshal bible: %v", err)
	}
	if v, ok := intFromJSONValue(bibleSnap["version"]); !ok || v != 11 {
		t.Fatalf("pushed bible snapshot should retain updated version 11, got %+v", bibleSnap)
	}
}
