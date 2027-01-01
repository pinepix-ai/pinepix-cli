package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/config"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestConcurrentProactiveOAuthRefreshDeduplicated(t *testing.T) {
	const workers = 6
	var refreshCalls atomic.Int32
	var apiCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/device/refresh":
			refreshCalls.Add(1)
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["refreshToken"] != "ref-initial" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "TOKEN_REVOKED", "message": "refresh token rotated"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": auth.DeviceTokenResponse{
					AccessToken:  "fresh-access-1",
					RefreshToken: "ref-rotated-1",
					ExpiresIn:    3600,
					Scopes:       []string{"media:write"},
				},
			})
		case "/v1/me":
			if r.Header.Get("Authorization") != "Bearer fresh-access-1" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			apiCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"id": "u-1"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, _, _, credStore, clk := newTestApp(t, srv.URL)
	if err := credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType:     auth.AuthTypeOAuth,
		AccessToken:  "expiring-access",
		RefreshToken: "ref-initial",
		ExpiresAt:    clk.Now().Add(10 * time.Second), // within 60s skew -> triggers proactive refresh
	}); err != nil {
		t.Fatalf("seed creds: %v", err)
	}

	client, _, err := app.newAPIClient()
	if err != nil {
		t.Fatalf("newAPIClient: %v", err)
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			var out map[string]any
			_, errs[idx] = client.DoJSON(context.Background(), http.MethodGet, "/v1/me", nil, &out, nil)
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d failed: %v", i, err)
		}
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 refresh call across %d concurrent workers, got %d", workers, got)
	}
	if got := apiCalls.Load(); got != workers {
		t.Fatalf("expected %d successful API calls, got %d", workers, got)
	}
	stored, err := credStore.Get(config.DefaultProfileName)
	if err != nil {
		t.Fatalf("get updated creds: %v", err)
	}
	if stored.AccessToken != "fresh-access-1" || stored.RefreshToken != "ref-rotated-1" {
		t.Fatalf("unexpected stored credentials after concurrent refresh: access=%q refresh=%q", stored.AccessToken, stored.RefreshToken)
	}
}

func TestConcurrentUnauthorizedRefreshDeduplicated(t *testing.T) {
	const workers = 6
	var refreshCalls atomic.Int32
	var sawStale atomic.Int32
	allSawStale := make(chan struct{})
	var closeOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/device/refresh":
			refreshCalls.Add(1)
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["refreshToken"] != "ref-401" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "TOKEN_REVOKED", "message": "already rotated"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": auth.DeviceTokenResponse{
					AccessToken:  "new-after-401",
					RefreshToken: "ref-401-next",
					ExpiresIn:    3600,
				},
			})
		case "/v1/me":
			if r.Header.Get("Authorization") == "Bearer stale-unexpired" {
				if sawStale.Add(1) == workers {
					closeOnce.Do(func() { close(allSawStale) })
				}
				<-allSawStale
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "TOKEN_EXPIRED", "message": "revoked early"})
				return
			}
			if r.Header.Get("Authorization") != "Bearer new-after-401" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "OK", "data": map[string]any{"id": "u-401"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	app, _, _, credStore, clk := newTestApp(t, srv.URL)
	if err := credStore.Set(config.DefaultProfileName, &auth.Credentials{
		AuthType:     auth.AuthTypeOAuth,
		AccessToken:  "stale-unexpired",
		RefreshToken: "ref-401",
		ExpiresAt:    clk.Now().Add(30 * time.Minute),
	}); err != nil {
		t.Fatalf("seed creds: %v", err)
	}

	client, _, err := app.newAPIClient()
	if err != nil {
		t.Fatalf("newAPIClient: %v", err)
	}

	var wg sync.WaitGroup
	errs := make([]error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			var out map[string]any
			_, errs[idx] = client.DoJSON(context.Background(), http.MethodGet, "/v1/me", nil, &out, nil)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d failed: %v", i, err)
		}
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 refresh call on concurrent 401s, got %d", got)
	}
}

func TestOAuthRefreshDistinguishesAuthFailureFromTransientErrors(t *testing.T) {
	t.Run("proactive 503 preserves general error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/auth/device/refresh" {
				w.WriteHeader(http.StatusServiceUnavailable)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "SERVICE_UNAVAILABLE", "message": "upstream busy"})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		app, _, _, credStore, clk := newTestApp(t, srv.URL)
		_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
			AuthType:     auth.AuthTypeOAuth,
			AccessToken:  "old-tok",
			RefreshToken: "ref-503",
			ExpiresAt:    clk.Now().Add(-5 * time.Second),
		})
		client, _, err := app.newAPIClient()
		if err != nil {
			t.Fatalf("newAPIClient: %v", err)
		}
		_, err = client.DoJSON(context.Background(), http.MethodGet, "/v1/me", nil, nil, nil)
		ce := exitcode.AsCoded(err)
		if ce == nil || ce.Code != exitcode.GeneralError || ce.ErrCode == "TOKEN_EXPIRED" {
			t.Fatalf("503 during refresh must not be misclassified as TOKEN_EXPIRED, got code=%d errCode=%q (%v)", ce.Code, ce.ErrCode, err)
		}
	})

	t.Run("proactive network failure preserves NETWORK_ERROR", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		baseURL := srv.URL
		srv.Close()

		app, _, _, credStore, clk := newTestApp(t, baseURL)
		_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
			AuthType:     auth.AuthTypeOAuth,
			AccessToken:  "old-tok",
			RefreshToken: "ref-net",
			ExpiresAt:    clk.Now().Add(-5 * time.Second),
		})
		client, _, err := app.newAPIClient()
		if err != nil {
			t.Fatalf("newAPIClient: %v", err)
		}
		_, err = client.DoJSON(context.Background(), http.MethodGet, "/v1/me", nil, nil, nil)
		ce := exitcode.AsCoded(err)
		if ce == nil || ce.Code != exitcode.GeneralError || ce.ErrCode != "NETWORK_ERROR" {
			t.Fatalf("network error during refresh must exit 1 NETWORK_ERROR, got %+v", ce)
		}
	})

	t.Run("401 refresh 503 preserves general error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/me":
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "TOKEN_EXPIRED", "message": "expired"})
			case "/v1/auth/device/refresh":
				w.WriteHeader(http.StatusBadGateway)
			}
		}))
		defer srv.Close()

		app, _, _, credStore, clk := newTestApp(t, srv.URL)
		_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
			AuthType:     auth.AuthTypeOAuth,
			AccessToken:  "live-looking-tok",
			RefreshToken: "ref-502",
			ExpiresAt:    clk.Now().Add(20 * time.Minute),
		})
		client, _, err := app.newAPIClient()
		if err != nil {
			t.Fatalf("newAPIClient: %v", err)
		}
		_, err = client.DoJSON(context.Background(), http.MethodGet, "/v1/me", nil, nil, nil)
		ce := exitcode.AsCoded(err)
		if ce == nil || ce.Code != exitcode.GeneralError || ce.ErrCode != "HTTP_502" {
			t.Fatalf("502 during 401 refresh must exit 1 HTTP_502, got %+v", ce)
		}
	})

	t.Run("refresh auth failure returns exit 11 TOKEN_EXPIRED", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/auth/device/refresh" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "TOKEN_REVOKED", "message": "revoked"})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		app, _, _, credStore, clk := newTestApp(t, srv.URL)
		_ = credStore.Set(config.DefaultProfileName, &auth.Credentials{
			AuthType:     auth.AuthTypeOAuth,
			AccessToken:  "old-tok",
			RefreshToken: "ref-revoked",
			ExpiresAt:    clk.Now().Add(-5 * time.Second),
		})
		client, _, err := app.newAPIClient()
		if err != nil {
			t.Fatalf("newAPIClient: %v", err)
		}
		_, err = client.DoJSON(context.Background(), http.MethodGet, "/v1/me", nil, nil, nil)
		ce := exitcode.AsCoded(err)
		if ce == nil || ce.Code != exitcode.AuthRequired || ce.ErrCode != "TOKEN_EXPIRED" {
			t.Fatalf("revoked refresh token must exit 11 TOKEN_EXPIRED, got %+v", ce)
		}
	})
}

func TestAuthLoginRejectsUnsafeVerificationURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/auth/device/code" {
			_ = json.NewEncoder(w).Encode(auth.DeviceCodeResponse{
				DeviceCode:              "dev-unsafe",
				UserCode:                "SAFE-0001",
				VerificationURI:         "file:///etc/passwd",
				VerificationURIComplete: "file:///etc/passwd",
				ExpiresIn:               300,
				Interval:                5,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	app, out, errOut, _, _ := newTestApp(t, srv.URL)
	browser := &noopBrowser{}
	app.Browser = browser

	code := app.Execute(context.Background(), []string{"auth", "login"})
	if code != exitcode.OK {
		t.Fatalf("auth login should succeed with fallback note, got code=%d stdout=%s", code, out.String())
	}
	if len(browser.opened) != 0 {
		t.Fatalf("unsafe verification URL must never be passed to browser opener, got %v", browser.opened)
	}
	env := decodeEnvelope(t, out)
	data, _ := env.Data.(map[string]any)
	if data["browserOpened"] != false {
		t.Fatalf("expected browserOpened=false for unsafe URL, got %v", data["browserOpened"])
	}
	if !strings.Contains(errOut.String(), "Could not open browser automatically") {
		t.Fatalf("expected stderr fallback note, got %q", errOut.String())
	}
}
