package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	DefaultBaseURL     = "https://api.pinepixai.com"
	DefaultProfileName = "default"
	EnvConfigPath      = "PINEPIX_CONFIG_PATH"
	EnvBaseURL         = "PINEPIX_BASE_URL"
	EnvProfile         = "PINEPIX_PROFILE"
	EnvTaskKey         = "PINEPIX_TASK"
	EnvTaskBudget      = "PINEPIX_TASK_CREDIT_BUDGET"
)

// Profile stores non-sensitive metadata for a named CLI profile.
// Secrets (tokens, refresh tokens, API keys) are NEVER stored in this file.
type Profile struct {
	Name         string `json:"name"`
	BaseURL      string `json:"baseUrl,omitempty"`
	AccountLabel string `json:"accountLabel,omitempty"`
	AuthType     string `json:"authType,omitempty"`
}

type Config struct {
	ActiveProfile string             `json:"activeProfile"`
	Profiles      map[string]Profile `json:"profiles"`
}

type Store struct {
	Path string
}

func DefaultPath() (string, error) {
	if custom := strings.TrimSpace(os.Getenv(EnvConfigPath)); custom != "" {
		return custom, nil
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "pinepix", "config.json"), nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(dir, "pinepix", "config.json"), nil
}

func NewStore(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		var err error
		path, err = DefaultPath()
		if err != nil {
			return nil, err
		}
	}
	return &Store{Path: path}, nil
}

func Default() *Config {
	return &Config{
		ActiveProfile: DefaultProfileName,
		Profiles: map[string]Profile{
			DefaultProfileName: {
				Name:    DefaultProfileName,
				BaseURL: DefaultBaseURL,
			},
		},
	}
}

func (s *Store) Load() (*Config, error) {
	data, err := os.ReadFile(s.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Default(), nil
		}
		return nil, fmt.Errorf("read config %s: %w", s.Path, err)
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", s.Path, err)
	}
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}
	if cfg.ActiveProfile == "" {
		cfg.ActiveProfile = DefaultProfileName
	}
	if _, ok := cfg.Profiles[cfg.ActiveProfile]; !ok {
		cfg.Profiles[cfg.ActiveProfile] = Profile{
			Name:    cfg.ActiveProfile,
			BaseURL: DefaultBaseURL,
		}
	}
	return &cfg, nil
}

func (s *Store) Save(cfg *Config) error {
	if cfg == nil {
		return errors.New("config must not be nil")
	}
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}
	if cfg.ActiveProfile == "" {
		cfg.ActiveProfile = DefaultProfileName
	}

	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir %s: %w", dir, err)
	}

	encoded, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	encoded = append(encoded, '\n')

	tmp, err := os.CreateTemp(dir, "config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpPath, s.Path); err != nil {
		return fmt.Errorf("rename temp config: %w", err)
	}
	cleanup = false
	return nil
}

func (c *Config) ResolveProfileName(flagProfile string) string {
	return c.ResolveProfileNameWithEnv(flagProfile, nil)
}

func (c *Config) ResolveProfileNameWithEnv(flagProfile string, getenv func(string) string) string {
	if p := strings.TrimSpace(flagProfile); p != "" {
		return p
	}
	if getenv != nil {
		if p := strings.TrimSpace(getenv(EnvProfile)); p != "" {
			return p
		}
	}
	if strings.TrimSpace(c.ActiveProfile) != "" {
		return c.ActiveProfile
	}
	return DefaultProfileName
}

func (c *Config) ResolveBaseURL(flagBaseURL, profileName string) string {
	return c.ResolveBaseURLWithEnv(flagBaseURL, profileName, nil)
}

func (c *Config) ResolveBaseURLWithEnv(flagBaseURL, profileName string, getenv func(string) string) string {
	if u := strings.TrimSpace(flagBaseURL); u != "" {
		return strings.TrimRight(u, "/")
	}
	if getenv != nil {
		if u := strings.TrimSpace(getenv(EnvBaseURL)); u != "" {
			return strings.TrimRight(u, "/")
		}
	}
	if p, ok := c.Profiles[profileName]; ok && strings.TrimSpace(p.BaseURL) != "" {
		return strings.TrimRight(p.BaseURL, "/")
	}
	return DefaultBaseURL
}

func (c *Config) EnsureProfile(name string) Profile {
	if c.Profiles == nil {
		c.Profiles = make(map[string]Profile)
	}
	p, ok := c.Profiles[name]
	if !ok {
		p = Profile{
			Name:    name,
			BaseURL: DefaultBaseURL,
		}
		c.Profiles[name] = p
	}
	return p
}

func (c *Config) SortedProfiles() []Profile {
	names := make([]string, 0, len(c.Profiles))
	for name := range c.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	res := make([]Profile, 0, len(names))
	for _, name := range names {
		res = append(res, c.Profiles[name])
	}
	return res
}
