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
	if draft, ok := Lookup([]string{"canvas", "draft"}); !ok || !draft.Mutates || draft.Billable || !draft.SupportsDry || !hasParam(draft, "input") || hasParam(draft, "idempotency-key") {
		t.Fatalf("expected non-billable dry-runnable canvas draft schema with --input and without global --idempotency-key, got ok=%t schema=%+v", ok, draft)
	}
	for _, tc := range []struct {
		cmd   []string
		param string
	}{
		{[]string{"canvas", "get"}, "projectId"},
		{[]string{"drama", "get"}, "projectId"},
		{[]string{"pdp", "get"}, "planId"},
		{[]string{"remake", "stop"}, "remakeId"},
	} {
		sc, ok := Lookup(tc.cmd)
		if !ok || !hasParam(sc, tc.param) {
			t.Fatalf("expected %v schema to document positional param %q, got ok=%t schema=%+v", tc.cmd, tc.param, ok, sc)
		}
	}
	hasExit := func(s CommandSchema, code int) bool {
		for _, c := range s.ExitCodes {
			if c == code {
				return true
			}
		}
		return false
	}
	for _, cmdPath := range [][]string{{"job", "watch"}, {"job", "download"}} {
		sc, ok := Lookup(cmdPath)
		if !ok || !hasExit(sc, 13) {
			t.Fatalf("expected %v schema to include exit code 13, got ok=%t exits=%v", cmdPath, ok, sc.ExitCodes)
		}
	}
	if creditsSummary, ok := Lookup([]string{"credits", "summary"}); !ok || hasParam(creditsSummary, "details") {
		t.Fatalf("expected credits summary schema without unconsumed --details param, got ok=%t schema=%+v", ok, creditsSummary)
	}
	if jobList, ok := Lookup([]string{"job", "list"}); !ok {
		t.Fatalf("missing job list schema")
	} else {
		var statusParam *ParamSchema
		for i := range jobList.Params {
			if jobList.Params[i].Name == "status" {
				statusParam = &jobList.Params[i]
				break
			}
		}
		if statusParam == nil || len(statusParam.Enum) != 7 || statusParam.Enum[0] != "PENDING" {
			t.Fatalf("expected job list status enum with 7 statuses starting with PENDING, got %+v", statusParam)
		}
	}
	if scriptCmd, ok := Lookup([]string{"remake", "step", "script"}); !ok {
		t.Fatalf("missing remake step script schema")
	} else {
		for _, p := range scriptCmd.Params {
			if p.Name == "mode" && p.Default != nil {
				t.Fatalf("remake step script --mode must not advertise drifted non-empty default, got %v", p.Default)
			}
		}
	}
	if authLogin, ok := Lookup([]string{"auth", "login"}); !ok {
		t.Fatalf("missing auth login schema")
	} else {
		foundProjectRead := false
		for _, p := range authLogin.Params {
			if p.Name == "scopes" {
				if scopes, ok := p.Default.([]string); ok {
					for _, s := range scopes {
						if s == "project:read" {
							foundProjectRead = true
						}
					}
				}
			}
		}
		if !foundProjectRead {
			t.Fatalf("expected auth login default scopes to include project:read, got %+v", authLogin.Params)
		}
	}
	if shotImg, ok := Lookup([]string{"drama", "shot", "image"}); !ok || !hasParam(shotImg, "character-layout") || !hasParam(shotImg, "scene-multiview") {
		t.Fatalf("expected drama shot image schema to document --character-layout and --scene-multiview, got ok=%t schema=%+v", ok, shotImg)
	}
	if _, ok := Lookup([]string{"nonexistent"}); ok {
		t.Fatalf("expected false for unknown command schema")
	}
}
