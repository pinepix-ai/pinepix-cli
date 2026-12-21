package api

import (
	"encoding/json"
	"testing"
)

func TestJobAllAssetIDsDedupLegacyErrorAndNumericIDs(t *testing.T) {
	raw := `{
		"id":"job-dup",
		"status":"succeeded",
		"error":"legacy boom",
		"result":{
			"assetId": 1901,
			"assetIds":["1901","1902"],
			"outputs":[{"id":"1902"},{"assetId":"1903"}]
		},
		"outputs":{"videoAssetId":"1903","imageAssetId":"1904"}
	}`
	var job Job
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if job.Status != "SUCCEEDED" {
		t.Fatalf("status must be uppercased, got %q", job.Status)
	}
	if job.ErrorMsg != "legacy boom" {
		t.Fatalf("legacy error field must populate ErrorMsg, got %q", job.ErrorMsg)
	}
	got := job.AllAssetIDs()
	want := []string{"1901", "1902", "1903", "1904"}
	if len(got) != len(want) {
		t.Fatalf("AllAssetIDs=%v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("AllAssetIDs=%v, want %v", got, want)
		}
	}

	var nilJob *Job
	if nilJob.IsTerminal() || nilJob.FirstAssetID() != "" || nilJob.AllAssetIDs() != nil {
		t.Fatalf("nil job helpers must be safe")
	}

	var task AsyncAiTask
	if err := json.Unmarshal([]byte(`{"id":"t1","status":" completed "}`), &task); err != nil {
		t.Fatalf("task unmarshal: %v", err)
	}
	if !task.IsTerminal() {
		t.Fatalf("COMPLETED async task must be terminal")
	}
	var nilTask *AsyncAiTask
	if nilTask.IsTerminal() {
		t.Fatalf("nil async task must not be terminal")
	}
}
