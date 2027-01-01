package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestDoJSONHeadersQueryAndEmptySuccessBody(t *testing.T) {
	var gotAuth, gotDry, gotChannel, gotHost, gotIdem, gotCeiling, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotDry = r.Header.Get("X-Dry-Run")
		gotChannel = r.Header.Get(HeaderClientChannel)
		gotHost = r.Header.Get(HeaderHostPlatform)
		gotIdem = r.Header.Get(HeaderIdempotencyKey)
		gotCeiling = r.Header.Get(HeaderCreditCeiling)
		gotQuery = r.URL.RawQuery
		w.Header().Set(HeaderRequestID, "hdr-1")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	c := NewClient(srv.URL + "/")
	c.HostPlatform = "cursor"
	c.AuthProvider = func(_ context.Context) (string, error) { return "tok-1", nil }
	ceiling := int64(40)
	meta, err := c.DoJSON(context.Background(), http.MethodPost, "v1/ping", map[string]any{"x": 1}, nil, &RequestOptions{
		Query:          url.Values{"scope": []string{"USER"}},
		IdempotencyKey: "idem-h",
		CreditCeiling:  &ceiling,
		RequestID:      "req-fixed",
	})
	if err != nil {
		t.Fatalf("DoJSON: %v", err)
	}
	if meta.RequestID != "hdr-1" || meta.StatusCode != http.StatusNoContent {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if gotAuth != "Bearer tok-1" || gotDry != "" || gotChannel != "CLI" || gotHost != "cursor" || gotIdem != "idem-h" || gotCeiling != "40" {
		t.Fatalf("headers mismatch auth=%q dry=%q channel=%q host=%q idem=%q ceiling=%q", gotAuth, gotDry, gotChannel, gotHost, gotIdem, gotCeiling)
	}
	if gotQuery != "scope=USER" {
		t.Fatalf("query mismatch: %q", gotQuery)
	}
}

func TestDoJSONSkipAuthDecodeErrorAndRefreshFailures(t *testing.T) {
	var protectedHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/public":
			if r.Header.Get("Authorization") != "" {
				t.Errorf("SkipAuth must omit Authorization")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{"pong": true}})
		case "/v1/bad-json":
			_, _ = w.Write([]byte("{not-json"))
		case "/v1/protected":
			protectedHits.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "TOKEN_EXPIRED", "message": "expired"})
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	c.AuthProvider = func(_ context.Context) (string, error) { return "expired", nil }

	var public map[string]any
	if _, err := c.DoJSON(context.Background(), http.MethodGet, "/v1/public", nil, &public, &RequestOptions{SkipAuth: true}); err != nil {
		t.Fatalf("SkipAuth public: %v", err)
	}
	if public["pong"] != true {
		t.Fatalf("envelope data unwrap failed: %+v", public)
	}

	var decoded map[string]any
	_, err := c.DoJSON(context.Background(), http.MethodGet, "/v1/bad-json", nil, &decoded, &RequestOptions{SkipAuth: true})
	if exitcode.CodeOf(err) != exitcode.GeneralError {
		t.Fatalf("decode error must exit 1, got %v", err)
	}

	_, err = c.DoJSON(context.Background(), http.MethodGet, "/v1/protected", nil, nil, nil)
	if exitcode.CodeOf(err) != exitcode.AuthRequired {
		t.Fatalf("401 without refresher must exit 11, got %v", err)
	}

	c.OnUnauthorized = func(_ context.Context) (string, bool, error) {
		return "", false, exitcode.AuthError("TOKEN_EXPIRED", "refresh failed")
	}
	_, err = c.DoJSON(context.Background(), http.MethodGet, "/v1/protected", nil, nil, nil)
	if exitcode.CodeOf(err) != exitcode.AuthRequired {
		t.Fatalf("refresh error must surface, got %v", err)
	}

	c.OnUnauthorized = func(_ context.Context) (string, bool, error) { return "", false, nil }
	before := protectedHits.Load()
	_, err = c.DoJSON(context.Background(), http.MethodGet, "/v1/protected", nil, nil, nil)
	if exitcode.CodeOf(err) != exitcode.AuthRequired {
		t.Fatalf("unrefreshed 401 must exit 11, got %v", err)
	}
	if protectedHits.Load() != before+1 {
		t.Fatalf("must not retry when refresh returns refreshed=false")
	}
}

func TestMapHTTPErrorStatusFallbacksAndIdempotency(t *testing.T) {
	cases := []struct {
		status    int
		body      string
		want      int
		code      string
		retryable bool
	}{
		{status: http.StatusUnauthorized, body: `{}`, want: exitcode.AuthRequired, code: "AUTH_REQUIRED"},
		{status: http.StatusPaymentRequired, body: `{"message":"pay"}`, want: exitcode.PolicyBlocked, code: "POLICY_BLOCKED"},
		{status: http.StatusForbidden, body: `{"error":"nope","error_description":"denied"}`, want: exitcode.PolicyBlocked, code: "NOPE"},
		{status: http.StatusBadRequest, body: `not-json`, want: exitcode.InvalidArgs, code: "INVALID_ARGUMENT"},
		{status: http.StatusUnprocessableEntity, body: `{}`, want: exitcode.InvalidArgs, code: "INVALID_ARGUMENT"},
		{status: http.StatusUnprocessableEntity, body: `{"code":"AI_CONTENT_BLOCKED","message":"content blocked"}`, want: exitcode.PolicyBlocked, code: "AI_CONTENT_BLOCKED"},
		{status: http.StatusConflict, body: `{"code":"REMAKE_OVERWRITE_CONFIRM_REQUIRED","message":"confirm overwrite"}`, want: exitcode.ConfirmationRequired, code: "REMAKE_OVERWRITE_CONFIRM_REQUIRED"},
		{status: http.StatusConflict, body: `{"code":"CHARACTER_PRICE_CHANGED","message":"price changed"}`, want: exitcode.ConfirmationRequired, code: "CHARACTER_PRICE_CHANGED"},
		{status: http.StatusTooManyRequests, body: `{"code":"RATE_LIMITED","message":"slow down"}`, want: exitcode.GeneralError, code: "RATE_LIMITED", retryable: true},
		{status: http.StatusTooManyRequests, body: `{"code":"VERIFICATION_CODE_TOO_FREQUENT","message":"too frequent"}`, want: exitcode.GeneralError, code: "VERIFICATION_CODE_TOO_FREQUENT", retryable: true},
		{status: http.StatusInternalServerError, body: `{"code":"INTERNAL_ERROR","message":"db hiccup"}`, want: exitcode.GeneralError, code: "INTERNAL_ERROR", retryable: true},
		{status: http.StatusBadGateway, body: `{}`, want: exitcode.GeneralError, code: "HTTP_502", retryable: true},
		{status: http.StatusServiceUnavailable, body: `{"code":"SERVICE_UNAVAILABLE","message":"upstream unavailable"}`, want: exitcode.GeneralError, code: "SERVICE_UNAVAILABLE", retryable: true},
	}
	for _, tc := range cases {
		err := mapHTTPError(tc.status, []byte(tc.body), "req-fallback")
		ce := exitcode.AsCoded(err)
		if ce.Code != tc.want || ce.ErrCode != tc.code || ce.HTTPStatus != tc.status {
			t.Errorf("status=%d body=%s: got exit=%d code=%s httpStatus=%d (%v)", tc.status, tc.body, ce.Code, ce.ErrCode, ce.HTTPStatus, err)
		}
		if got := IsRetryablePollError(err); got != tc.retryable {
			t.Errorf("status=%d body=%s: IsRetryablePollError=%t, want %t", tc.status, tc.body, got, tc.retryable)
		}
	}
}

func TestPollDeviceTokenStatesAndRetryableErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch body["deviceCode"] {
		case "pending":
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "authorization_pending"})
		case "slow":
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "slow_down", "message": "wait"})
		case "expired":
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "expired_token"})
		case "denied":
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "access_denied"})
		case "ok":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"accessToken": "tok-ok", "expiresIn": 60},
			})
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "INTERNAL", "message": "boom"})
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	if _, err := c.PollDeviceToken(context.Background(), "pending"); err == nil {
		t.Fatalf("pending must return poll error")
	} else {
		var pe *auth.DevicePollError
		if !errors.As(err, &pe) || pe.Code != "authorization_pending" {
			t.Fatalf("pending mapping: %v", err)
		}
	}
	if _, err := c.PollDeviceToken(context.Background(), "slow"); err == nil {
		t.Fatalf("slow_down must return poll error")
	} else {
		var pe *auth.DevicePollError
		if !errors.As(err, &pe) || pe.Code != "slow_down" {
			t.Fatalf("slow_down mapping: %v", err)
		}
	}
	if _, err := c.PollDeviceToken(context.Background(), "expired"); err == nil {
		t.Fatalf("expired must return poll error")
	}
	if _, err := c.PollDeviceToken(context.Background(), "denied"); err == nil {
		t.Fatalf("denied must return poll error")
	}
	tok, err := c.PollDeviceToken(context.Background(), "ok")
	if err != nil || tok.AccessToken != "tok-ok" {
		t.Fatalf("approved token: %+v %v", tok, err)
	}
	if _, err := c.PollDeviceToken(context.Background(), "other"); exitcode.CodeOf(err) != exitcode.GeneralError {
		t.Fatalf("unknown poll failure must map HTTP error, got %v", err)
	}

	if IsRetryablePollError(nil) {
		t.Fatalf("nil is not retryable")
	}
	if !IsRetryablePollError(exitcode.Wrap(exitcode.GeneralError, "NETWORK_ERROR", "dial", errors.New("dial"))) {
		t.Fatalf("NETWORK_ERROR must be retryable")
	}
	if !IsRetryablePollError(exitcode.TimeoutError("REQUEST_TIMEOUT", "timeout", nil)) {
		t.Fatalf("REQUEST_TIMEOUT must be retryable")
	}
	if !IsRetryablePollError(exitcode.New(exitcode.GeneralError, "HTTP_503", "unavailable")) {
		t.Fatalf("HTTP_5xx must be retryable")
	}
	if !IsRetryablePollError(exitcode.New(exitcode.GeneralError, "HTTP_429", "rate")) {
		t.Fatalf("HTTP_429 must be retryable")
	}
	if IsRetryablePollError(exitcode.AuthError("AUTH_REQUIRED", "login")) {
		t.Fatalf("auth errors must not be retryable")
	}
	if IsRetryablePollError(errors.New("plain")) {
		t.Fatalf("plain errors must not be retryable")
	}
}

func TestDoJSONCanceledContextAndAuthProviderError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.DoJSON(ctx, http.MethodGet, "/v1/me", nil, nil, &RequestOptions{SkipAuth: true})
	if exitcode.CodeOf(err) != exitcode.Timeout {
		t.Fatalf("canceled context must exit 20, got %d (%v)", exitcode.CodeOf(err), err)
	}

	c.AuthProvider = func(_ context.Context) (string, error) {
		return "", exitcode.AuthError("AUTH_REQUIRED", "not logged in")
	}
	_, err = c.DoJSON(context.Background(), http.MethodGet, "/v1/me", nil, nil, nil)
	if exitcode.CodeOf(err) != exitcode.AuthRequired {
		t.Fatalf("auth provider error must surface, got %v", err)
	}
}

func TestLogoutDeviceEmptyRefreshIsNoop(t *testing.T) {
	c := NewClient("http://example.invalid")
	if err := c.LogoutDevice(context.Background(), "  "); err != nil {
		t.Fatalf("empty refresh token logout must be no-op, got %v", err)
	}
}

func TestConcurrentTaskBudgetConfirmationNoDataRace(t *testing.T) {
	const workers = 8
	var briefingHits atomic.Int32
	var writeHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/open/briefing":
			briefingHits.Add(1)
			w.Header().Set(HeaderTaskBudget, r.Header.Get(HeaderTaskBudget))
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "OK", "data": map[string]any{}})
		case "/v1/write":
			writeHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "OK", "data": map[string]any{"ok": true}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	budget := int64(100)
	c := NewClient(srv.URL)
	c.TaskKey = "task-race"
	c.TaskBudget = &budget
	c.AuthProvider = func(_ context.Context) (string, error) { return "tok-budget", nil }

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, errs[idx] = c.DoJSON(context.Background(), http.MethodPost, "/v1/write", map[string]any{"i": idx}, nil, &RequestOptions{
				IdempotencyKey: "idem-budget-" + string(rune('a'+idx)),
			})
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d failed: %v", i, err)
		}
	}
	if got := briefingHits.Load(); got != 1 {
		t.Fatalf("expected single serialized briefing confirmation, got %d", got)
	}
	if got := writeHits.Load(); got != workers {
		t.Fatalf("expected %d write requests, got %d", workers, got)
	}
}
