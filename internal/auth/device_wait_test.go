package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestWaitForDeviceAuthRejectsEmptyCodeAndUnknownPoll(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)}
	slp := &fakeSleeper{clock: clk}

	_, err := WaitForDeviceAuth(context.Background(), &scriptedPoller{}, "", 5*time.Second, time.Minute, clk, slp)
	if exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("empty device code must exit 2, got %d (%v)", exitcode.CodeOf(err), err)
	}

	unknown := &scriptedPoller{
		steps: []func() (*DeviceTokenResponse, error){
			func() (*DeviceTokenResponse, error) {
				return nil, &DevicePollError{Code: "invalid_grant", Message: "nope"}
			},
		},
	}
	_, err = WaitForDeviceAuth(context.Background(), unknown, "dev-unknown", 5*time.Second, time.Minute, clk, slp)
	if exitcode.CodeOf(err) != exitcode.AuthRequired {
		t.Fatalf("unknown poll code must exit 11, got %d (%v)", exitcode.CodeOf(err), err)
	}

	hardFail := &scriptedPoller{
		steps: []func() (*DeviceTokenResponse, error){
			func() (*DeviceTokenResponse, error) { return nil, errors.New("network down") },
		},
	}
	_, err = WaitForDeviceAuth(context.Background(), hardFail, "dev-net", 5*time.Second, time.Minute, clk, slp)
	if err == nil || err.Error() != "network down" {
		t.Fatalf("non-poll errors must surface unchanged, got %v", err)
	}
}

func TestWaitForDeviceAuthDefaultsAndCancel(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)}
	slp := &fakeSleeper{clock: clk}
	poller := &scriptedPoller{
		steps: []func() (*DeviceTokenResponse, error){
			func() (*DeviceTokenResponse, error) { return nil, &DevicePollError{Code: "authorization_pending"} },
			func() (*DeviceTokenResponse, error) {
				return &DeviceTokenResponse{AccessToken: "tok-default"}, nil
			},
		},
	}
	tok, err := WaitForDeviceAuth(context.Background(), poller, "dev-default", 0, 0, clk, slp)
	if err != nil {
		t.Fatalf("defaults should still approve: %v", err)
	}
	if tok.AccessToken != "tok-default" {
		t.Fatalf("unexpected token: %+v", tok)
	}
	if len(slp.sleeps) != 1 || slp.sleeps[0] != DefaultDevicePollInterval {
		t.Fatalf("expected default interval sleep, got %v", slp.sleeps)
	}

	cancelSleeper := sleeperFunc(func(ctx context.Context, _ time.Duration) error {
		return context.Canceled
	})
	pending := &scriptedPoller{}
	_, err = WaitForDeviceAuth(context.Background(), pending, "dev-cancel", time.Second, time.Minute, clk, cancelSleeper)
	if exitcode.CodeOf(err) != exitcode.Timeout {
		t.Fatalf("canceled wait must exit 20, got %d (%v)", exitcode.CodeOf(err), err)
	}
}

func TestDevicePollErrorFormatting(t *testing.T) {
	if got := (&DevicePollError{Code: "slow_down"}).Error(); got != "slow_down" {
		t.Fatalf("code-only poll error: %q", got)
	}
	if got := (&DevicePollError{Code: "slow_down", Message: "retry later"}).Error(); got != "slow_down: retry later" {
		t.Fatalf("code+message poll error: %q", got)
	}
}

type sleeperFunc func(context.Context, time.Duration) error

func (f sleeperFunc) Sleep(ctx context.Context, d time.Duration) error { return f(ctx, d) }
