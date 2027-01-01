package output

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestWriterJSONSingleLineAndJQ(t *testing.T) {
	var stdout, stderr bytes.Buffer
	w := &Writer{
		Out:    &stdout,
		ErrOut: &stderr,
		Format: FormatJSON,
	}
	err := w.WriteSuccess(map[string]any{
		"jobId":  "job-abc",
		"status": "SUCCEEDED",
	}, &Meta{RequestID: "req-1", Command: "pinepix job get"})
	if err != nil {
		t.Fatalf("WriteSuccess failed: %v", err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected empty stderr on success, got %q", stderr.String())
	}

	raw := strings.TrimSpace(stdout.String())
	if strings.Contains(raw, "\n") {
		t.Fatalf("expected compact single-line JSON, got %q", raw)
	}
	var env Envelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("invalid JSON stdout: %v", err)
	}
	if env.SchemaVersion != SchemaVersion || !env.OK || env.Meta == nil || env.Meta.RequestID != "req-1" {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	// Verify --jq extraction.
	stdout.Reset()
	w.JQExpr = ".data.jobId"
	if err := w.WriteSuccess(map[string]any{"jobId": "job-abc"}, nil); err != nil {
		t.Fatalf("WriteSuccess with --jq failed: %v", err)
	}
	if got := strings.TrimSpace(stdout.String()); got != `"job-abc"` {
		t.Fatalf("expected jq result \"job-abc\", got %s", got)
	}

	// Verify invalid --jq maps to exit code 2.
	w.JQExpr = ".[invalid"
	err = w.WriteSuccess(map[string]any{"x": 1}, nil)
	if exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("expected exit code 2 for invalid jq, got %d (%v)", exitcode.CodeOf(err), err)
	}
}

func TestWriterErrorChannelSeparation(t *testing.T) {
	var stdout, stderr bytes.Buffer
	w := &Writer{
		Out:    &stdout,
		ErrOut: &stderr,
		Format: FormatJSON,
	}
	ce := exitcode.ConfirmationError(
		"CREDIT_APPROVAL_REQUIRED",
		"estimated cost exceeds threshold",
		map[string]any{"estimatedCredits": 80, "idempotencyKey": "idem-1"},
		"req-confirm-1",
	)
	if err := w.WriteError(ce, &Meta{Command: "pinepix video run"}); err != nil {
		t.Fatalf("WriteError failed: %v", err)
	}

	var env Envelope
	if err := json.Unmarshal(stdout.Bytes(), &env); err != nil {
		t.Fatalf("stdout must be valid JSON on error: %v (raw=%q)", err, stdout.String())
	}
	if env.OK || env.Error == nil || env.Error.ExitCode != exitcode.ConfirmationRequired {
		t.Fatalf("unexpected error envelope: %+v", env)
	}
	if !strings.Contains(stderr.String(), "CREDIT_APPROVAL_REQUIRED") || !strings.Contains(stderr.String(), "exit 10") {
		t.Fatalf("expected concise diagnostic on stderr, got %q", stderr.String())
	}
}

func TestWriterErrorExposesSanitizedCause(t *testing.T) {
	var stdout, stderr bytes.Buffer
	w := &Writer{
		Out:    &stdout,
		ErrOut: &stderr,
		Format: FormatJSON,
	}
	rawCause := exitcode.New(exitcode.GeneralError, "", "read keychain failed (hint: set PINEPIX_CREDENTIAL_STORAGE=file) at https://user:secret@cos.example.com/obj?X-Amz-Signature=supersecret&token=abc123456 with Bearer eyJsecret123456 and pk_live_secretvalue123456")
	err := exitcode.Wrap(exitcode.GeneralError, "KEYCHAIN_ERROR", "failed reading credentials from keychain", rawCause)
	if writeErr := w.WriteError(err, &Meta{Command: "pinepix auth status"}); writeErr != nil {
		t.Fatalf("WriteError failed: %v", writeErr)
	}

	outStr := stdout.String()
	errStr := stderr.String()
	for _, secret := range []string{"secret@", "supersecret", "abc123456", "eyJsecret123456", "pk_live_secretvalue123456"} {
		if strings.Contains(outStr, secret) || strings.Contains(errStr, secret) {
			t.Fatalf("secret %q leaked into output: stdout=%s stderr=%s", secret, outStr, errStr)
		}
	}
	if !strings.Contains(outStr, "PINEPIX_CREDENTIAL_STORAGE=file") || !strings.Contains(errStr, "PINEPIX_CREDENTIAL_STORAGE=file") {
		t.Fatalf("expected actionable cause hint in stdout and stderr: stdout=%s stderr=%s", outStr, errStr)
	}
}

func TestWriterJQBuffersBeforeWritingStdout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	w := &Writer{
		Out:    &stdout,
		ErrOut: &stderr,
		Format: FormatJSON,
		// Emits the first element ("ok"), then errors on the second element (number + string).
		JQExpr: `.data.items[] | . + "!"`,
	}
	err := w.WriteSuccess(map[string]any{"items": []any{"ok", 42}}, nil)
	if exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("expected exit 2 JQ_EVAL_ERROR, got %d (%v)", exitcode.CodeOf(err), err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout must remain completely empty when multi-value --jq stream fails mid-way, got %q", stdout.String())
	}
}
