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
	if _, ok := Lookup([]string{"nonexistent"}); ok {
		t.Fatalf("expected false for unknown command schema")
	}
}
