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

func TestJobExtendedContractFieldsUnmarshalAndMarshal(t *testing.T) {
	raw := `{
		"id": "job-99",
		"type": "VIDEO_GENERATION",
		"status": "RUNNING",
		"progress": 42,
		"stage": "RENDERING",
		"bizType": "DRAMA_SHOT",
		"bizId": "900123456789012345",
		"parentJobId": "900123456789012300",
		"input": {"payloadType":"VIDEO","prompt":"city rain"},
		"estimatedSeconds": 90,
		"cancellable": false,
		"cancelRequestedAt": "2027-01-01T12:00:00Z"
	}`
	var job Job
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if job.BizType != "DRAMA_SHOT" || job.BizID != "900123456789012345" || job.ParentJobID != "900123456789012300" {
		t.Fatalf("unexpected biz/parent fields: %+v", job)
	}
	if job.EstimatedSeconds == nil || *job.EstimatedSeconds != 90 {
		t.Fatalf("expected estimatedSeconds=90, got %v", job.EstimatedSeconds)
	}
	if job.Cancellable == nil || *job.Cancellable {
		t.Fatalf("expected cancellable=false, got %v", job.Cancellable)
	}
	if job.CancelRequestedAt != "2027-01-01T12:00:00Z" || len(job.Input) == 0 {
		t.Fatalf("unexpected cancelRequestedAt/input: %+v", job)
	}

	encoded, err := json.Marshal(job)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var roundTrip map[string]any
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		t.Fatalf("roundtrip unmarshal: %v", err)
	}
	if roundTrip["cancellable"] != false || roundTrip["estimatedSeconds"].(float64) != 90 {
		t.Fatalf("cancellable=false and estimatedSeconds must survive JSON roundtrip: %+v", roundTrip)
	}
}

func TestJobAllAssetIDsPreserves64BitSnowflakePrecision(t *testing.T) {
	// 19-digit snowflake IDs exceed IEEE-754 float64 exact integer range (2^53 - 1).
	raw := `{
		"id": "1928374650192837400",
		"status": "SUCCEEDED",
		"result": {
			"assetId": 1928374650192837465,
			"assetIds": [1928374650192837466, 1928374650192837467],
			"outputs": [
				{"id": 9223372036854775807},
				{"assetId": 1928374650192837469},
				{"id": 12.34}
			]
		}
	}`
	var job Job
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := job.AllAssetIDs()
	want := []string{
		"1928374650192837465",
		"1928374650192837466",
		"1928374650192837467",
		"9223372036854775807",
		"1928374650192837469",
	}
	if len(got) != len(want) {
		t.Fatalf("AllAssetIDs=%v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("index %d: got %q, want %q (full=%v)", i, got[i], want[i], got)
		}
	}
}
