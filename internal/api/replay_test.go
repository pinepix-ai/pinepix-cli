package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
func (brokenBody) Close() error             { return nil }

func TestFailedWritesKeepIdempotencyKey(t *testing.T) {
	respond := func(status int, body io.ReadCloser) roundTripFunc {
		return func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: body}, nil
		}
	}
	text := func(s string) io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }
	const paid, notDeduplicated = "/v1/images/generations", "/v1/canvas-projects/1/clone"
	cases := []struct {
		name, path string
		transport  roundTripFunc
		authErr    error
		wantCode   int
		unknown    bool
	}{
		{"network", paid, func(*http.Request) (*http.Response, error) { return nil, errors.New("reset") }, nil, exitcode.GeneralError, true},
		{"timeout", paid, func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded }, nil, exitcode.Timeout, true},
		{"truncated response", paid, respond(200, brokenBody{}), nil, exitcode.GeneralError, true},
		{"undecodable response", paid, respond(200, text("<html>")), nil, exitcode.GeneralError, true},
		{"gateway error", paid, respond(504, text("")), nil, exitcode.GeneralError, true},
		{"rejected", paid, respond(409, text(`{"code":"TASK_BUDGET_EXCEEDED"}`)), nil, exitcode.ConfirmationRequired, false},
		{"not logged in", paid, nil, exitcode.AuthError("", "login"), exitcode.AuthRequired, false},
		{"not deduplicated", notDeduplicated, respond(502, text("")), nil, exitcode.GeneralError, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient("http://example.invalid")
			client.HTTPClient = &http.Client{Transport: tc.transport}
			client.AuthProvider = func(context.Context) (string, error) { return "t", tc.authErr }
			var out map[string]any
			_, err := client.DoJSON(context.Background(), http.MethodPost, tc.path, nil, &out, &RequestOptions{IdempotencyKey: "idem-1"})
			ce := exitcode.AsCoded(err)
			details, _ := ce.Details.(map[string]any)
			if ce.Code != tc.wantCode || (details["outcomeUnknown"] == true) != tc.unknown {
				t.Fatalf("code=%d details=%v err=%v", ce.Code, details, err)
			}
			if tc.path == paid && details["idempotencyKey"] != "idem-1" {
				t.Fatalf("idempotency key lost: %v", details)
			}
			if tc.path == notDeduplicated && (details["idempotencyKey"] != nil || strings.Contains(ce.Message, "idem-1")) {
				t.Fatalf("must not suggest retrying with the key: %v", err)
			}
		})
	}
}

func TestHonorsIdempotencyKeyForNonDeduplicatedWrites(t *testing.T) {
	ignored := []struct {
		method string
		path   string
	}{
		{http.MethodPatch, "/v1/canvas-projects/123"},
		{http.MethodPost, "/v1/open/assets/stage"},
		{http.MethodPost, "/v1/open/assets/stage/confirm"},
		{http.MethodPost, "/v1/remakes/source-people"},
		{http.MethodPut, "/v1/drama/projects/12/bible"},
		{http.MethodPut, "/v1/drama/projects/12/episodes/1/script"},
		{http.MethodPut, "/v1/drama/projects/12/episodes/1/storyboard"},
	}
	for _, tc := range ignored {
		if HonorsIdempotencyKey(tc.method, tc.path) {
			t.Errorf("expected HonorsIdempotencyKey(%s, %s) == false", tc.method, tc.path)
		}
	}
	if !HonorsIdempotencyKey(http.MethodPost, "/v1/images/generations") {
		t.Errorf("expected POST /v1/images/generations to honor Idempotency-Key")
	}
	if !HonorsIdempotencyKey(http.MethodPost, "/v1/videos/generations") {
		t.Errorf("expected POST /v1/videos/generations to honor Idempotency-Key")
	}
}
