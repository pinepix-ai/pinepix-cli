package schema

import "testing"

func TestSchemaRegistryIntegrity(t *testing.T) {
	all := List()
	if len(all) == 0 {
		t.Fatalf("expected non-empty command schema registry")
	}
	for _, item := range all {
		if item.Command == "" || item.Summary == "" || len(item.ExitCodes) == 0 {
			t.Fatalf("incomplete schema entry: %+v", item)
		}
	}

	video, ok := Lookup([]string{"VIDEO", "run"})
	if !ok || video.Command != "video run" || !video.Billable {
		t.Fatalf("expected billable video run schema, got ok=%t schema=%+v", ok, video)
	}
	hasParam := func(s CommandSchema, name string) bool {
		for _, p := range s.Params {
			if p.Name == name {
				return true
			}
		}
		return false
	}
	if !hasParam(video, "resolution") || !hasParam(video, "out") {
		t.Fatalf("expected video run schema to document --resolution and --out")
	}
	img, ok := Lookup([]string{"image", "run"})
	if !ok || !hasParam(img, "resolution") || !hasParam(img, "out") || !hasParam(img, "out-dir") {
		t.Fatalf("expected image run schema to document --resolution, --out, and --out-dir")
	}
	for _, cmdPath := range [][]string{{"image", "edit"}, {"image", "outpaint"}, {"job", "watch"}} {
		sc, ok := Lookup(cmdPath)
		if !ok || !hasParam(sc, "out") || !hasParam(sc, "out-dir") {
			t.Fatalf("expected %v schema to document --out and --out-dir", cmdPath)
		}
	}
	if rmBg, ok := Lookup([]string{"image", "remove-bg"}); !ok || !hasParam(rmBg, "out") {
		t.Fatalf("expected image remove-bg schema to document --out")
	}
	dl, ok := Lookup([]string{"job", "download"})
	if !ok || !hasParam(dl, "asset-id") {
		t.Fatalf("expected job download schema to document --asset-id")
	}
	if dub, ok := Lookup([]string{"voice", "dub"}); !ok || dub.Endpoint != "POST /v1/videos/dub" {
		t.Fatalf("expected voice dub schema targeting POST /v1/videos/dub, got ok=%t schema=%+v", ok, dub)
	}
	pdpGen, ok := Lookup([]string{"pdp", "generate"})
	if !ok || pdpGen.Endpoint != "POST /v1/product-plans/{planId}/generate-batch-jobs" {
		t.Fatalf("expected pdp generate schema targeting generate-batch-jobs, got ok=%t schema=%+v", ok, pdpGen)
	}
	if !hasParam(pdpGen, "clean-base") || !hasParam(pdpGen, "no-wait") || !hasParam(pdpGen, "timeout") || !hasParam(pdpGen, "interval") {
		t.Fatalf("expected pdp generate schema to document clean-base/no-wait/timeout/interval")
	}
	hasExit20 := false
	for _, code := range pdpGen.ExitCodes {
		if code == 20 {
			hasExit20 = true
			break
		}
	}
	if !hasExit20 {
		t.Fatalf("expected pdp generate schema to include exit code 20")
	}
	if taskList, ok := Lookup([]string{"task", "list"}); !ok || taskList.Endpoint != "GET /v1/open/tasks" || taskList.Mutates || taskList.Billable {
		t.Fatalf("expected read-only task list schema, got ok=%t schema=%+v", ok, taskList)
	}
	if taskBilling, ok := Lookup([]string{"task", "billing"}); !ok || taskBilling.Endpoint != "GET /v1/open/tasks/billing" || taskBilling.Mutates || taskBilling.Billable {
		t.Fatalf("expected read-only task billing schema, got ok=%t schema=%+v", ok, taskBilling)
	}
	if upg, ok := Lookup([]string{"upgrade"}); !ok || !upg.Mutates || !upg.SupportsDry || !hasParam(upg, "yes") || !hasParam(upg, "check") {
		t.Fatalf("expected mutating dry-runnable upgrade schema with --yes and --check, got ok=%t schema=%+v", ok, upg)
	}
	if ver, ok := Lookup([]string{"version"}); !ok || !hasParam(ver, "check") {
		t.Fatalf("expected version schema to document --check, got ok=%t schema=%+v", ok, ver)
	}
	if draft, ok := Lookup([]string{"canvas", "draft"}); !ok || !draft.Mutates || draft.Billable || !draft.SupportsDry || !hasParam(draft, "input") || !hasParam(draft, "idempotency-key") {
		t.Fatalf("expected non-billable dry-runnable canvas draft schema with --input and --idempotency-key, got ok=%t schema=%+v", ok, draft)
	}
	if shotImg, ok := Lookup([]string{"drama", "shot", "image"}); !ok || !hasParam(shotImg, "character-layout") || !hasParam(shotImg, "scene-multiview") {
		t.Fatalf("expected drama shot image schema to document --character-layout and --scene-multiview, got ok=%t schema=%+v", ok, shotImg)
	}
	if _, ok := Lookup([]string{"nonexistent"}); ok {
		t.Fatalf("expected false for unknown command schema")
	}
}
