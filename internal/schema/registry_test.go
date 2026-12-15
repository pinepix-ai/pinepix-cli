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
	if !hasParam(video, "resolution") {
		t.Fatalf("expected video run schema to document --resolution")
	}
	img, ok := Lookup([]string{"image", "run"})
	if !ok || !hasParam(img, "resolution") {
		t.Fatalf("expected image run schema to document --resolution")
	}
	dl, ok := Lookup([]string{"job", "download"})
	if !ok || !hasParam(dl, "asset-id") {
		t.Fatalf("expected job download schema to document --asset-id")
	}
	if dub, ok := Lookup([]string{"voice", "dub"}); !ok || dub.Endpoint != "POST /v1/videos/dub" {
		t.Fatalf("expected voice dub schema targeting POST /v1/videos/dub, got ok=%t schema=%+v", ok, dub)
	}
	if _, ok := Lookup([]string{"nonexistent"}); ok {
		t.Fatalf("expected false for unknown command schema")
	}
}
