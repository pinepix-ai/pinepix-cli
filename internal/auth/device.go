package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

const (
	DefaultDevicePollInterval = 5 * time.Second
	SlowDownStep              = 5 * time.Second
)

// Clock abstracts wall-clock time for deterministic non-flaky tests.
type Clock interface {
	Now() time.Time
}

type RealClock struct{}

func (RealClock) Now() time.Time { return time.Now() }

// Sleeper abstracts backoff waiting so unit tests run instantaneously.
type Sleeper interface {
	Sleep(ctx context.Context, d time.Duration) error
}

type RealSleeper struct{}

func (RealSleeper) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type DeviceCodeRequest struct {
	ClientName   string   `json:"clientName"`
	HostPlatform string   `json:"hostPlatform"`
	DeviceLabel  string   `json:"deviceLabel"`
	Scopes       []string `json:"scopes"`
}

type DeviceCodeResponse struct {
	DeviceCode              string `json:"deviceCode"`
	UserCode                string `json:"userCode"`
	VerificationURI         string `json:"verificationUri"`
	VerificationURIComplete string `json:"verificationUriComplete"`
	ExpiresIn               int    `json:"expiresIn"`
	Interval                int    `json:"interval"`
}

type DeviceTokenResponse struct {
	AccessToken  string   `json:"accessToken"`
	RefreshToken string   `json:"refreshToken,omitempty"`
	TokenType    string   `json:"tokenType,omitempty"`
	ExpiresIn    int      `json:"expiresIn"`
	Scopes       []string `json:"scopes,omitempty"`
	AccountLabel string   `json:"accountLabel,omitempty"`
}

// DevicePollError represents RFC 8628 device token polling statuses.
type DevicePollError struct {
	Code    string // authorization_pending, slow_down, expired_token, access_denied
	Message string
}

func (e *DevicePollError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Code
}

type DeviceTokenPoller interface {
	PollDeviceToken(ctx context.Context, deviceCode string) (*DeviceTokenResponse, error)
}

// WaitForDeviceAuth polls the device token endpoint until approved, denied, expired, or timed out.
func WaitForDeviceAuth(
	ctx context.Context,
	poller DeviceTokenPoller,
	deviceCode string,
	initialInterval time.Duration,
	timeout time.Duration,
	clock Clock,
	sleeper Sleeper,
) (*DeviceTokenResponse, error) {
	if deviceCode == "" {
		return nil, exitcode.InvalidArg("device code is required")
	}
	if initialInterval <= 0 {
		initialInterval = DefaultDevicePollInterval
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	if clock == nil {
		clock = RealClock{}
	}
	if sleeper == nil {
		sleeper = RealSleeper{}
	}

	interval := initialInterval
	deadline := clock.Now().Add(timeout)

	for {
		tok, err := poller.PollDeviceToken(ctx, deviceCode)
		if err == nil {
			return tok, nil
		}

		var pollErr *DevicePollError
		if !errors.As(err, &pollErr) {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || ctx.Err() != nil || exitcode.CodeOf(err) == exitcode.Timeout {
				return nil, exitcode.TimeoutError(
					"DEVICE_AUTH_WAIT_TIMEOUT",
					"authorization wait interrupted before completion; continue waiting with the same device code",
					map[string]any{
						"deviceCode": deviceCode,
						"nextAction": "pinepix auth wait --device-code " + deviceCode,
					},
				)
			}
			return nil, err
		}

		switch pollErr.Code {
		case "authorization_pending":
			// keep polling at current interval
		case "slow_down":
			interval += SlowDownStep
		case "expired_token":
			return nil, exitcode.AuthError("DEVICE_CODE_EXPIRED", "device authorization expired; run `pinepix auth login` again")
		case "access_denied":
			return nil, exitcode.AuthError("DEVICE_AUTHORIZATION_DENIED", "device authorization was denied by user")
		default:
			return nil, exitcode.AuthError(pollErr.Code, pollErr.Error())
		}

		remaining := deadline.Sub(clock.Now())
		if remaining <= 0 {
			return nil, exitcode.TimeoutError(
				"DEVICE_AUTH_WAIT_TIMEOUT",
				"timed out waiting for browser authorization; continue waiting with the same device code",
				map[string]any{
					"deviceCode": deviceCode,
					"nextAction": "pinepix auth wait --device-code " + deviceCode,
				},
			)
		}

		waitDur := interval
		if waitDur > remaining {
			waitDur = remaining
		}
		if err := sleeper.Sleep(ctx, waitDur); err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return nil, exitcode.TimeoutError(
					"DEVICE_AUTH_WAIT_TIMEOUT",
					"authorization wait interrupted before completion; continue waiting with the same device code",
					map[string]any{
						"deviceCode": deviceCode,
						"nextAction": "pinepix auth wait --device-code " + deviceCode,
					},
				)
			}
			return nil, err
		}
	}
}
