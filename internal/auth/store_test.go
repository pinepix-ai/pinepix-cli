package auth

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCredentialsExpiryAndBearerToken(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	var nilCreds *Credentials
	if nilCreds.IsExpired(now, 0) {
		t.Fatalf("nil credentials must not report expired")
	}
	if nilCreds.BearerToken() != "" {
		t.Fatalf("nil credentials BearerToken must be empty")
	}

	apiKey := &Credentials{AuthType: AuthTypeAPIKey, APIKey: "pk_live_abc", ExpiresAt: now.Add(-time.Hour)}
	if apiKey.IsExpired(now, time.Minute) {
		t.Fatalf("API key credentials must never expire via IsExpired")
	}
	if apiKey.BearerToken() != "pk_live_abc" {
		t.Fatalf("API key BearerToken mismatch: %q", apiKey.BearerToken())
	}

	oauthNoExpiry := &Credentials{AuthType: AuthTypeOAuth, AccessToken: "tok"}
	if oauthNoExpiry.IsExpired(now, time.Minute) {
		t.Fatalf("OAuth without ExpiresAt must not report expired")
	}

	oauth := &Credentials{AuthType: AuthTypeOAuth, AccessToken: "access-1", ExpiresAt: now.Add(30 * time.Second)}
	if oauth.IsExpired(now, 0) {
		t.Fatalf("token still valid at now must not be expired")
	}
	if !oauth.IsExpired(now, 30*time.Second) {
		t.Fatalf("skew that reaches ExpiresAt must count as expired")
	}
	if !oauth.IsExpired(now.Add(30*time.Second), 0) {
		t.Fatalf("exact ExpiresAt must count as expired")
	}
	if oauth.BearerToken() != "access-1" {
		t.Fatalf("OAuth BearerToken mismatch: %q", oauth.BearerToken())
	}
}

func TestCredentialsStringRedactsSecrets(t *testing.T) {
	creds := Credentials{
		AuthType:     AuthTypeOAuth,
		AccessToken:  "super-secret-access",
		RefreshToken: "super-secret-refresh",
		APIKey:       "pk_live_should_not_appear",
	}
	got := creds.String()
	for _, secret := range []string{"super-secret-access", "super-secret-refresh", "pk_live_should_not_appear"} {
		if strings.Contains(got, secret) {
			t.Fatalf("Credentials.String leaked %q in %q", secret, got)
		}
	}
	if !strings.Contains(got, "hasAccessToken=true") || !strings.Contains(got, "hasAPIKey=true") {
		t.Fatalf("redacted summary missing presence flags: %s", got)
	}
}

func TestMemoryStoreIsolationAndNilReject(t *testing.T) {
	store := NewMemoryStore()
	if _, err := store.Get("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if err := store.Set("p1", nil); err == nil {
		t.Fatalf("Set(nil) must fail")
	}

	orig := &Credentials{
		AuthType: AuthTypeOAuth,
		APIKey:   "",
		Scopes:   []string{"account:read", "media:write"},
	}
	if err := store.Set("p1", orig); err != nil {
		t.Fatalf("Set: %v", err)
	}
	orig.Scopes[0] = "mutated"

	got, err := store.Get("p1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Scopes[0] != "account:read" {
		t.Fatalf("store must copy scopes on Set, got %v", got.Scopes)
	}
	got.Scopes[0] = "also-mutated"
	again, err := store.Get("p1")
	if err != nil {
		t.Fatalf("Get again: %v", err)
	}
	if again.Scopes[0] != "account:read" {
		t.Fatalf("store must copy scopes on Get, got %v", again.Scopes)
	}

	if err := store.Delete("p1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Get("p1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if err := store.Delete("already-gone"); err != nil {
		t.Fatalf("Delete missing profile must be a no-op, got %v", err)
	}
}

func TestMemoryStoreConcurrentAccess(t *testing.T) {
	store := NewMemoryStore()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			profile := "p"
			_ = store.Set(profile, &Credentials{AuthType: AuthTypeAPIKey, APIKey: "pk_live_concurrent"})
			_, _ = store.Get(profile)
			if n%2 == 0 {
				_ = store.Delete(profile)
			}
		}(i)
	}
	wg.Wait()
}

func TestFileStoreTempDirBoundaries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "credentials.json")
	store, err := NewFileStore(path)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	if _, err := store.Get("ci"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file must yield ErrNotFound, got %v", err)
	}
	if err := store.Set("ci", nil); err == nil {
		t.Fatalf("Set(nil) must fail")
	}
	if err := store.Delete("ci"); err != nil {
		t.Fatalf("Delete on missing file must succeed, got %v", err)
	}

	creds := &Credentials{
		AuthType: AuthTypeAPIKey,
		APIKey:   "pk_live_file_store_secret",
		Scopes:   []string{"media:read"},
	}
	if err := store.Set("ci", creds); err != nil {
		t.Fatalf("Set: %v", err)
	}
	creds.Scopes[0] = "mutated"

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("credentials file must be 0600, got %o", perm)
		}
		dirInfo, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatalf("Stat dir: %v", err)
		}
		if perm := dirInfo.Mode().Perm(); perm != 0o700 {
			t.Fatalf("credentials dir must be 0700, got %o", perm)
		}
	}

	got, err := store.Get("ci")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.APIKey != "pk_live_file_store_secret" || got.Scopes[0] != "media:read" {
		t.Fatalf("unexpected stored credentials: %+v", got)
	}
	got.Scopes[0] = "also-mutated"
	again, err := store.Get("ci")
	if err != nil {
		t.Fatalf("Get again: %v", err)
	}
	if again.Scopes[0] != "media:read" {
		t.Fatalf("FileStore must copy scopes, got %v", again.Scopes)
	}

	if err := store.Set("other", &Credentials{AuthType: AuthTypeOAuth, AccessToken: "tok-2"}); err != nil {
		t.Fatalf("Set other: %v", err)
	}
	if err := store.Delete("ci"); err != nil {
		t.Fatalf("Delete ci: %v", err)
	}
	if _, err := store.Get("ci"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if leftover, err := store.Get("other"); err != nil || leftover.AccessToken != "tok-2" {
		t.Fatalf("delete must keep sibling profiles, got %+v err=%v", leftover, err)
	}
}

func TestFileStoreCorruptAndNullJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.json")
	store, err := NewFileStore(path)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	if err := os.WriteFile(path, []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}
	if _, err := store.Get("ci"); err == nil {
		t.Fatalf("corrupt JSON must fail Get")
	}
	if err := store.Set("ci", &Credentials{AuthType: AuthTypeAPIKey, APIKey: "pk_live_x"}); err == nil {
		t.Fatalf("corrupt JSON must fail Set")
	}

	if err := os.WriteFile(path, []byte("null\n"), 0o600); err != nil {
		t.Fatalf("write null: %v", err)
	}
	if _, err := store.Get("ci"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("JSON null must be treated as empty store, got %v", err)
	}
	if err := store.Set("ci", &Credentials{AuthType: AuthTypeAPIKey, APIKey: "pk_live_null_ok"}); err != nil {
		t.Fatalf("Set after null JSON: %v", err)
	}
	got, err := store.Get("ci")
	if err != nil || got.APIKey != "pk_live_null_ok" {
		t.Fatalf("expected recovered store, got %+v err=%v", got, err)
	}
}

func TestFileStoreConcurrentRoundTrip(t *testing.T) {
	store, err := NewFileStore(filepath.Join(t.TempDir(), "credentials.json"))
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			profile := "shared"
			_ = store.Set(profile, &Credentials{AuthType: AuthTypeAPIKey, APIKey: "pk_live_race"})
			_, _ = store.Get(profile)
			if n%2 == 0 {
				_ = store.Delete(profile)
			}
		}(i)
	}
	wg.Wait()
}

func TestFileStoreXDGFallbackToLegacyUserConfigDir(t *testing.T) {
	xdgDir := t.TempDir()
	legacyDir := t.TempDir()

	// Seed credentials in the legacy UserConfigDir path (pre-XDG migration location on macOS/Windows).
	legacyPath := filepath.Join(legacyDir, "pinepix", "credentials.json")
	legacyStore, err := NewFileStore(legacyPath)
	if err != nil {
		t.Fatalf("NewFileStore legacy: %v", err)
	}
	if err := legacyStore.Set("default", &Credentials{AuthType: AuthTypeAPIKey, APIKey: "pk_live_legacy_123456"}); err != nil {
		t.Fatalf("seed legacy default: %v", err)
	}
	if err := legacyStore.Set("work", &Credentials{AuthType: AuthTypeOAuth, AccessToken: "legacy-work-tok"}); err != nil {
		t.Fatalf("seed legacy work: %v", err)
	}

	store, err := newFileStoreWithConfigDir(
		"",
		func(k string) string {
			if k == "XDG_CONFIG_HOME" {
				return xdgDir
			}
			return ""
		},
		func() (string, error) { return legacyDir, nil },
	)
	if err != nil {
		t.Fatalf("newFileStoreWithConfigDir: %v", err)
	}
	wantNewPath := filepath.Join(xdgDir, "pinepix", "credentials.json")
	if store.Path != wantNewPath {
		t.Fatalf("expected XDG path %q, got %q", wantNewPath, store.Path)
	}

	// 1. New XDG path does not exist yet -> Get falls back to legacy credentials.
	got, err := store.Get("default")
	if err != nil || got.APIKey != "pk_live_legacy_123456" {
		t.Fatalf("expected fallback read from legacy path, got=%+v err=%v", got, err)
	}

	// 2. Set writes into the new XDG path while carrying over existing profiles.
	if err := store.Set("staging", &Credentials{AuthType: AuthTypeAPIKey, APIKey: "pk_live_staging_123456"}); err != nil {
		t.Fatalf("Set staging: %v", err)
	}
	if _, err := os.Stat(wantNewPath); err != nil {
		t.Fatalf("expected new XDG credentials file to be created: %v", err)
	}
	if gotDefault, err := store.Get("default"); err != nil || gotDefault.APIKey != "pk_live_legacy_123456" {
		t.Fatalf("migrated XDG store must preserve legacy default profile, got=%+v err=%v", gotDefault, err)
	}
	if gotStaging, err := store.Get("staging"); err != nil || gotStaging.APIKey != "pk_live_staging_123456" {
		t.Fatalf("expected staging profile in new XDG store, got=%+v err=%v", gotStaging, err)
	}

	// 3. Delete removes from new XDG store and does not resurrect from legacy file.
	if err := store.Delete("work"); err != nil {
		t.Fatalf("Delete work: %v", err)
	}
	if _, err := store.Get("work"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted profile must not resurrect from legacy path, got err=%v", err)
	}
}
