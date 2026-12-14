package auth

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

type fakeClock struct {
	now time.Time
}

func (f *fakeClock) Now() time.Time { return f.now }

type fakeSleeper struct {
	clock  *fakeClock
	sleeps []time.Duration
}

func (f *fakeSleeper) Sleep(_ context.Context, d time.Duration) error {
	f.sleeps = append(f.sleeps, d)
	f.clock.now = f.clock.now.Add(d)
	return nil
}

type scriptedPoller struct {
	steps []func() (*DeviceTokenResponse, error)
	idx   int
}

func (p *scriptedPoller) PollDeviceToken(_ context.Context, _ string) (*DeviceTokenResponse, error) {
	if p.idx >= len(p.steps) {
		return nil, &DevicePollError{Code: "authorization_pending"}
	}
	fn := p.steps[p.idx]
	p.idx++
	return fn()
}

func TestWaitForDeviceAuthPendingSlowDownApproved(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)}
	slp := &fakeSleeper{clock: clk}
	poller := &scriptedPoller{
		steps: []func() (*DeviceTokenResponse, error){
			func() (*DeviceTokenResponse, error) { return nil, &DevicePollError{Code: "authorization_pending"} },
			func() (*DeviceTokenResponse, error) { return nil, &DevicePollError{Code: "slow_down"} },
			func() (*DeviceTokenResponse, error) {
				return &DeviceTokenResponse{
					AccessToken:  "tok-live-123",
					RefreshToken: "ref-live-456",
					ExpiresIn:    1800,
					Scopes:       []string{"account:read", "media:write"},
				}, nil
			},
		},
	}

	tok, err := WaitForDeviceAuth(context.Background(), poller, "dev-code-1", 5*time.Second, 2*time.Minute, clk, slp)
	if err != nil {
		t.Fatalf("expected approval success, got err: %v", err)
	}
	if tok.AccessToken != "tok-live-123" {
		t.Fatalf("unexpected token: %+v", tok)
	}
	if len(slp.sleeps) != 2 || slp.sleeps[0] != 5*time.Second || slp.sleeps[1] != 10*time.Second {
		t.Fatalf("expected [5s, 10s] backoff after slow_down, got %v", slp.sleeps)
	}
}

func TestWaitForDeviceAuthExpiredDeniedTimeout(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)}
	slp := &fakeSleeper{clock: clk}

	expiredPoller := &scriptedPoller{
		steps: []func() (*DeviceTokenResponse, error){
			func() (*DeviceTokenResponse, error) { return nil, &DevicePollError{Code: "expired_token"} },
		},
	}
	_, err := WaitForDeviceAuth(context.Background(), expiredPoller, "dev-exp", 5*time.Second, time.Minute, clk, slp)
	if exitcode.CodeOf(err) != exitcode.AuthRequired {
		t.Fatalf("expected exit 11 on expired_token, got %d (%v)", exitcode.CodeOf(err), err)
	}

	deniedPoller := &scriptedPoller{
		steps: []func() (*DeviceTokenResponse, error){
			func() (*DeviceTokenResponse, error) { return nil, &DevicePollError{Code: "access_denied"} },
		},
	}
	_, err = WaitForDeviceAuth(context.Background(), deniedPoller, "dev-deny", 5*time.Second, time.Minute, clk, slp)
	if exitcode.CodeOf(err) != exitcode.AuthRequired {
		t.Fatalf("expected exit 11 on access_denied, got %d (%v)", exitcode.CodeOf(err), err)
	}

	alwaysPending := &scriptedPoller{}
	_, err = WaitForDeviceAuth(context.Background(), alwaysPending, "dev-timeout", 5*time.Second, 12*time.Second, clk, slp)
	if exitcode.CodeOf(err) != exitcode.Timeout {
		t.Fatalf("expected exit 20 on timeout, got %d (%v)", exitcode.CodeOf(err), err)
	}
	ce := exitcode.AsCoded(err)
	details, ok := ce.Details.(map[string]any)
	if !ok || details["deviceCode"] != "dev-timeout" {
		t.Fatalf("expected timeout details to preserve deviceCode, got %+v", ce.Details)
	}
}

func TestHostDetectionAndCredentialRedaction(t *testing.T) {
	cases := []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"CODEX_THREAD_ID": "th-1"}, "codex"},
		{map[string]string{"CLAUDECODE": "1"}, "claude_code"},
		{map[string]string{"CODEBUDDY_HOST": "workbuddy-desktop"}, "workbuddy"},
		{map[string]string{"CURSOR_AGENT": "1"}, "cursor"},
		{map[string]string{"OPENCODE": "1"}, "opencode"},
		{map[string]string{"GEMINI_CLI": "1"}, "gemini_cli"},
		{map[string]string{}, "terminal"},
	}
	for _, tc := range cases {
		got := DetectHostPlatformFromLookup(func(k string) string { return tc.env[k] })
		if got != tc.want {
			t.Fatalf("env=%v: got %q, want %q", tc.env, got, tc.want)
		}
	}

	creds := Credentials{
		AuthType:     AuthTypeOAuth,
		AccessToken:  "super-secret-access-token",
		RefreshToken: "super-secret-refresh-token",
		APIKey:       "pk_live_secret_99999",
	}
	redacted := creds.String()
	if strings.Contains(redacted, "super-secret") || strings.Contains(redacted, "pk_live_secret") {
		t.Fatalf("Credentials.String() leaked secret material: %s", redacted)
	}
}
