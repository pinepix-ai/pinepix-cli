package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestConfigStoreRoundTripAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	store, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	cfg, err := store.Load()
	if err != nil {
		t.Fatalf("Load default failed: %v", err)
	}
	if cfg.ActiveProfile != DefaultProfileName {
		t.Fatalf("expected default active profile, got %q", cfg.ActiveProfile)
	}
	if got := cfg.ResolveBaseURL("", DefaultProfileName); got != "https://api.pinepixai.com" {
		t.Fatalf("expected default base URL https://api.pinepixai.com, got %q", got)
	}

	cfg.Profiles["staging"] = Profile{
		Name:         "staging",
		BaseURL:      "https://staging-api.pinepix.ai/",
		AccountLabel: "studio-a",
		AuthType:     "oauth",
	}
	cfg.ActiveProfile = "staging"
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat saved config failed: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected 0600 permissions, got %o", perm)
		}
	}

	reloaded, err := store.Load()
	if err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	if got := reloaded.ResolveBaseURL("", "staging"); got != "https://staging-api.pinepix.ai" {
		t.Fatalf("expected trimmed profile base URL, got %q", got)
	}
	if got := reloaded.ResolveBaseURL("https://override.local/", "staging"); got != "https://override.local" {
		t.Fatalf("expected flag base URL to win, got %q", got)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if strings.Contains(string(raw), "accessToken") || strings.Contains(string(raw), "apiKey") {
		t.Fatalf("config file must never contain secret fields: %s", string(raw))
	}
}
