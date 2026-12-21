package output

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestParseFormatBoundaries(t *testing.T) {
	cases := []struct {
		raw     string
		want    Format
		wantErr bool
	}{
		{raw: "", want: FormatJSON},
		{raw: " json ", want: FormatJSON},
		{raw: "JSON", want: FormatJSON},
		{raw: "pretty", want: FormatPretty},
		{raw: "PRETTY", want: FormatPretty},
		{raw: "yaml", wantErr: true},
		{raw: "table", wantErr: true},
	}
	for _, tc := range cases {
		got, err := ParseFormat(tc.raw)
		if tc.wantErr {
			if exitcode.CodeOf(err) != exitcode.InvalidArgs {
				t.Fatalf("format %q: expected exit 2, got %v", tc.raw, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("format %q: got %q err=%v, want %q", tc.raw, got, err, tc.want)
		}
	}
}

func TestEnvelopeOmitsEmptyOptionalFields(t *testing.T) {
	raw, err := json.Marshal(Envelope{SchemaVersion: SchemaVersion, OK: true})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var probe map[string]any
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := probe["data"]; ok {
		t.Fatalf("empty data must be omitted: %s", raw)
	}
	if _, ok := probe["error"]; ok {
		t.Fatalf("empty error must be omitted: %s", raw)
	}
	if _, ok := probe["meta"]; ok {
		t.Fatalf("empty meta must be omitted: %s", raw)
	}
	if probe["schemaVersion"] != SchemaVersion || probe["ok"] != true {
		t.Fatalf("required envelope fields missing: %s", raw)
	}
}

func TestWriterPrettyJQAndErrorBoundaries(t *testing.T) {
	var stdout, stderr bytes.Buffer
	w := &Writer{Out: &stdout, ErrOut: &stderr, Format: FormatPretty}

	if err := w.WriteSuccess(map[string]any{"jobId": "job-pretty"}, &Meta{Command: "pinepix job get"}); err != nil {
		t.Fatalf("pretty WriteSuccess: %v", err)
	}
	if !strings.Contains(stdout.String(), "\n  ") {
		t.Fatalf("pretty output must be indented, got %q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	w.Format = FormatJSON
	w.JQExpr = ".data.jobId, .ok"
	if err := w.WriteSuccess(map[string]any{"jobId": "job-multi"}, nil); err != nil {
		t.Fatalf("multi-value jq: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 2 || lines[0] != `"job-multi"` || lines[1] != "true" {
		t.Fatalf("expected two jq values, got %q", stdout.String())
	}

	w.JQExpr = `error("boom")`
	stdout.Reset()
	err := w.WriteSuccess(map[string]any{"jobId": "x"}, nil)
	if exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("jq eval error must exit 2, got %d (%v)", exitcode.CodeOf(err), err)
	}

	w.JQExpr = ""
	stdout.Reset()
	stderr.Reset()
	plain := exitcode.New(exitcode.GeneralError, "INTERNAL_ERROR", "disk full")
	if err := w.WriteError(plain, nil); err != nil {
		t.Fatalf("WriteError: %v", err)
	}
	var env Envelope
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("error stdout must be JSON: %v", err)
	}
	if env.OK || env.Error == nil || env.Error.ExitCode != exitcode.GeneralError {
		t.Fatalf("unexpected error envelope: %+v", env)
	}
	if !strings.Contains(stderr.String(), "INTERNAL_ERROR") || strings.Contains(stderr.String(), "requestId=") {
		t.Fatalf("stderr without requestId mismatch: %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	coded := exitcode.ConfirmationError("CREDIT_APPROVAL_REQUIRED", "need approval", map[string]any{"estimatedCredits": 12}, "req-from-err")
	if err := w.WriteError(coded, &Meta{Command: "pinepix video run"}); err != nil {
		t.Fatalf("WriteError with requestId: %v", err)
	}
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Meta == nil || env.Meta.RequestID != "req-from-err" {
		t.Fatalf("WriteError must copy coded requestId into meta, got %+v", env.Meta)
	}

	w.ErrOut = nil
	w.Note("should be ignored")
	if err := w.WriteError(plain, &Meta{}); err != nil {
		t.Fatalf("WriteError with nil ErrOut: %v", err)
	}
}
