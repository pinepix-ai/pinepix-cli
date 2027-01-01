package exitcode

import (
	"errors"
	"fmt"
)

// Semantic exit codes defined by the PinePix Agent-First CLI protocol (Issue #460).
const (
	OK                   = 0  // Success.
	GeneralError         = 1  // Generic/unknown failure; never blindly replay writes.
	InvalidArgs          = 2  // Invalid flags, arguments, or request schema.
	ConfirmationRequired = 10 // Human-in-the-loop confirmation required (credit ceiling / destructive action).
	AuthRequired         = 11 // Login required or credentials expired/revoked.
	PolicyBlocked        = 13 // Blocked by policy, scope, plan tier, daily limit, or insufficient credits.
	Timeout              = 20 // Async wait timed out before terminal state; resume with jobId/deviceCode.
)

// CodedError carries a semantic exit code and machine-readable error payload.
type CodedError struct {
	Code       int
	ErrCode    string
	Message    string
	Details    any
	RequestID  string
	HTTPStatus int
	Cause      error
}

func (e *CodedError) Error() string {
	if e == nil {
		return ""
	}
	if e.ErrCode != "" {
		return fmt.Sprintf("%s: %s", e.ErrCode, e.Message)
	}
	return e.Message
}

func (e *CodedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func New(code int, errCode, message string) *CodedError {
	return &CodedError{
		Code:    code,
		ErrCode: errCode,
		Message: message,
	}
}

func Wrap(code int, errCode, message string, cause error) *CodedError {
	return &CodedError{
		Code:    code,
		ErrCode: errCode,
		Message: message,
		Cause:   cause,
	}
}

func WithDetails(code int, errCode, message string, details any, requestID string) *CodedError {
	return &CodedError{
		Code:      code,
		ErrCode:   errCode,
		Message:   message,
		Details:   details,
		RequestID: requestID,
	}
}

func InvalidArg(message string) *CodedError {
	return New(InvalidArgs, "INVALID_ARGUMENT", message)
}

func AuthError(errCode, message string) *CodedError {
	if errCode == "" {
		errCode = "AUTH_REQUIRED"
	}
	return New(AuthRequired, errCode, message)
}

func PolicyError(errCode, message string, details any, requestID string) *CodedError {
	if errCode == "" {
		errCode = "POLICY_BLOCKED"
	}
	return WithDetails(PolicyBlocked, errCode, message, details, requestID)
}

func ConfirmationError(errCode, message string, details any, requestID string) *CodedError {
	if errCode == "" {
		errCode = "CONFIRMATION_REQUIRED"
	}
	return WithDetails(ConfirmationRequired, errCode, message, details, requestID)
}

func TimeoutError(errCode, message string, details any) *CodedError {
	if errCode == "" {
		errCode = "WAIT_TIMEOUT"
	}
	return WithDetails(Timeout, errCode, message, details, "")
}

// AddDetails returns a copy of err with the given details added; existing details win. Uncoded errors are unchanged.
func AddDetails(err error, extra map[string]any) error {
	var ce *CodedError
	if !errors.As(err, &ce) {
		return err
	}
	existing, isMap := ce.Details.(map[string]any)
	if ce.Details != nil && !isMap {
		return err
	}
	merged := make(map[string]any, len(existing)+len(extra))
	for k, v := range extra {
		merged[k] = v
	}
	for k, v := range existing {
		merged[k] = v
	}
	updated := *ce
	if len(merged) > 0 {
		updated.Details = merged
	}
	return &updated
}

// AsCoded extracts a CodedError from err, returning a GeneralError wrapper when none is present.
func AsCoded(err error) *CodedError {
	if err == nil {
		return nil
	}
	var ce *CodedError
	if errors.As(err, &ce) {
		return ce
	}
	return Wrap(GeneralError, "INTERNAL_ERROR", err.Error(), err)
}

// CodeOf resolves the semantic process exit code for err.
func CodeOf(err error) int {
	if err == nil {
		return OK
	}
	return AsCoded(err).Code
}
