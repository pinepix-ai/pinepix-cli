package exitcode

import (
	"errors"
	"fmt"
	"testing"
)

func TestCodedErrorNilSafeAndFormatting(t *testing.T) {
	var nilErr *CodedError
	if nilErr.Error() != "" {
		t.Fatalf("nil CodedError.Error() must be empty, got %q", nilErr.Error())
	}
	if nilErr.Unwrap() != nil {
		t.Fatalf("nil CodedError.Unwrap() must be nil")
	}

	withCode := New(InvalidArgs, "INVALID_ARGUMENT", "missing --prompt")
	if got := withCode.Error(); got != "INVALID_ARGUMENT: missing --prompt" {
		t.Fatalf("unexpected Error() with ErrCode: %q", got)
	}

	plain := New(GeneralError, "", "boom")
	if got := plain.Error(); got != "boom" {
		t.Fatalf("unexpected Error() without ErrCode: %q", got)
	}

	cause := errors.New("disk full")
	wrapped := Wrap(GeneralError, "FILE_WRITE_ERROR", "failed writing snapshot", cause)
	if !errors.Is(wrapped, cause) {
		t.Fatalf("Wrap must preserve cause via Unwrap")
	}
	if wrapped.Error() != "FILE_WRITE_ERROR: failed writing snapshot" {
		t.Fatalf("unexpected wrapped Error(): %q", wrapped.Error())
	}
}

func TestConstructorDefaultsAndDetails(t *testing.T) {
	if got := AuthError("", "login required"); got.Code != AuthRequired || got.ErrCode != "AUTH_REQUIRED" {
		t.Fatalf("AuthError default mismatch: %+v", got)
	}
	if got := AuthError("TOKEN_EXPIRED", "expired"); got.ErrCode != "TOKEN_EXPIRED" || got.Code != AuthRequired {
		t.Fatalf("AuthError explicit code mismatch: %+v", got)
	}

	if got := PolicyError("", "blocked", map[string]any{"reason": "quota"}, "req-p"); got.Code != PolicyBlocked || got.ErrCode != "POLICY_BLOCKED" || got.RequestID != "req-p" {
		t.Fatalf("PolicyError default mismatch: %+v", got)
	}
	if got := ConfirmationError("", "need confirm", nil, "req-c"); got.Code != ConfirmationRequired || got.ErrCode != "CONFIRMATION_REQUIRED" {
		t.Fatalf("ConfirmationError default mismatch: %+v", got)
	}
	if got := TimeoutError("", "waited too long", map[string]any{"jobId": "j1"}); got.Code != Timeout || got.ErrCode != "WAIT_TIMEOUT" {
		t.Fatalf("TimeoutError default mismatch: %+v", got)
	}

	invalid := InvalidArg("bad flag")
	if invalid.Code != InvalidArgs || invalid.ErrCode != "INVALID_ARGUMENT" || invalid.Message != "bad flag" {
		t.Fatalf("InvalidArg mismatch: %+v", invalid)
	}

	details := WithDetails(PolicyBlocked, "INSUFFICIENT_CREDITS", "no credits", map[string]any{"available": 0}, "req-d")
	if details.Details == nil || details.RequestID != "req-d" {
		t.Fatalf("WithDetails must keep details and requestId: %+v", details)
	}
}

func TestAsCodedAndCodeOf(t *testing.T) {
	if AsCoded(nil) != nil {
		t.Fatalf("AsCoded(nil) must return nil")
	}
	if CodeOf(nil) != OK {
		t.Fatalf("CodeOf(nil) must be 0, got %d", CodeOf(nil))
	}

	orig := ConfirmationError("CREDIT_APPROVAL_REQUIRED", "need approval", map[string]any{"estimatedCredits": 80}, "req-1")
	wrapped := fmt.Errorf("submit failed: %w", orig)
	got := AsCoded(wrapped)
	if got != orig {
		t.Fatalf("AsCoded must unwrap nested CodedError, got %+v", got)
	}
	if CodeOf(wrapped) != ConfirmationRequired {
		t.Fatalf("CodeOf nested CodedError: expected 10, got %d", CodeOf(wrapped))
	}

	generic := errors.New("unexpected EOF")
	mapped := AsCoded(generic)
	if mapped.Code != GeneralError || mapped.ErrCode != "INTERNAL_ERROR" || mapped.Message != "unexpected EOF" {
		t.Fatalf("generic error must map to exit 1 INTERNAL_ERROR, got %+v", mapped)
	}
	if !errors.Is(mapped, generic) {
		t.Fatalf("generic mapping must retain original cause")
	}
	if CodeOf(generic) != GeneralError {
		t.Fatalf("CodeOf generic error: expected 1, got %d", CodeOf(generic))
	}

	if CodeOf(AuthError("AUTH_REQUIRED", "login")) != AuthRequired {
		t.Fatalf("auth errors must map to exit 11")
	}
	if CodeOf(PolicyError("SCOPE_FORBIDDEN", "no scope", nil, "")) != PolicyBlocked {
		t.Fatalf("policy errors must map to exit 13")
	}
	if CodeOf(TimeoutError("JOB_WATCH_TIMEOUT", "timeout", nil)) != Timeout {
		t.Fatalf("timeout errors must map to exit 20")
	}
	if CodeOf(InvalidArg("x")) != InvalidArgs {
		t.Fatalf("invalid args must map to exit 2")
	}
}
