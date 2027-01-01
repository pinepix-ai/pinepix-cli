package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zalando/go-keyring"
)

const (
	KeyringService     = "pinepix-cli"
	AuthTypeOAuth      = "oauth"
	AuthTypeAPIKey     = "api_key"
	EnvAPIKey          = "PINEPIX_API_KEY"
	EnvAccessToken     = "PINEPIX_ACCESS_TOKEN"
	EnvCredStorageMode = "PINEPIX_CREDENTIAL_STORAGE"
	KeyPrefixPrefix    = "pk_"
)

var ErrNotFound = errors.New("credentials not found")

// Credentials holds secret authentication material stored exclusively in the OS keychain.
type Credentials struct {
	AuthType     string    `json:"authType"`
	AccessToken  string    `json:"accessToken,omitempty"`
	RefreshToken string    `json:"refreshToken,omitempty"`
	ExpiresAt    time.Time `json:"expiresAt,omitempty"`
	APIKey       string    `json:"apiKey,omitempty"`
	Scopes       []string  `json:"scopes,omitempty"`
	UpdatedAt    time.Time `json:"updatedAt,omitempty"`
}

// String redacts secret material so accidental fmt logging never leaks tokens or API keys.
func (c Credentials) String() string {
	return fmt.Sprintf("Credentials{authType=%s, hasAccessToken=%t, hasRefreshToken=%t, hasAPIKey=%t}",
		c.AuthType, c.AccessToken != "", c.RefreshToken != "", c.APIKey != "")
}

func (c *Credentials) IsExpired(now time.Time, skew time.Duration) bool {
	if c == nil || c.AuthType != AuthTypeOAuth || c.ExpiresAt.IsZero() {
		return false
	}
	return !now.Add(skew).Before(c.ExpiresAt)
}

func (c *Credentials) BearerToken() string {
	if c == nil {
		return ""
	}
	if c.AuthType == AuthTypeAPIKey {
		return c.APIKey
	}
	return c.AccessToken
}

// CredentialStore abstracts OS keychain persistence for deterministic testing.
type CredentialStore interface {
	Get(profile string) (*Credentials, error)
	Set(profile string, creds *Credentials) error
	Delete(profile string) error
}

type KeyringStore struct {
	Service string
}

func NewKeyringStore() *KeyringStore {
	return &KeyringStore{Service: KeyringService}
}

func (k *KeyringStore) keyFor(profile string) string {
	return "profile:" + profile
}

func (k *KeyringStore) Get(profile string) (*Credentials, error) {
	service := k.Service
	if service == "" {
		service = KeyringService
	}
	raw, err := keyring.Get(service, k.keyFor(profile))
	if err != nil {
		if errors.Is(err, keyring.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("read keychain for profile %q: %w (hint: on headless Linux/Docker without D-Bus keychain, export PINEPIX_API_KEY or set PINEPIX_CREDENTIAL_STORAGE=file)", profile, err)
	}
	var creds Credentials
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		return nil, fmt.Errorf("decode keychain payload for profile %q: %w", profile, err)
	}
	return &creds, nil
}

func (k *KeyringStore) Set(profile string, creds *Credentials) error {
	if creds == nil {
		return errors.New("credentials must not be nil")
	}
	service := k.Service
	if service == "" {
		service = KeyringService
	}
	raw, err := json.Marshal(creds)
	if err != nil {
		return fmt.Errorf("encode credentials: %w", err)
	}
	if err := keyring.Set(service, k.keyFor(profile), string(raw)); err != nil {
		return fmt.Errorf("write keychain for profile %q: %w (hint: on headless Linux/Docker without D-Bus keychain, export PINEPIX_API_KEY or set PINEPIX_CREDENTIAL_STORAGE=file)", profile, err)
	}
	return nil
}

// FileStore persists credentials in a 0600-protected JSON file for headless Linux/Docker environments.
type FileStore struct {
	Path       string
	legacyPath string
	mu         sync.Mutex
}

func NewFileStore(path string) (*FileStore, error) {
	return newFileStoreWithConfigDir(path, os.Getenv, os.UserConfigDir)
}

func newFileStoreWithConfigDir(path string, getenv func(string) string, userConfigDir func() (string, error)) (*FileStore, error) {
	var legacyPath string
	if strings.TrimSpace(path) == "" {
		legacyDir, legacyErr := resolveLegacyConfigDir(userConfigDir)
		if xdg := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); xdg != "" {
			path = filepath.Join(xdg, "pinepix", "credentials.json")
			if legacyErr == nil && legacyDir != "" {
				candidate := filepath.Join(legacyDir, "pinepix", "credentials.json")
				if filepath.Clean(candidate) != filepath.Clean(path) {
					legacyPath = candidate
				}
			}
		} else {
			if legacyErr != nil {
				return nil, legacyErr
			}
			path = filepath.Join(legacyDir, "pinepix", "credentials.json")
		}
	}
	return &FileStore{Path: path, legacyPath: legacyPath}, nil
}

func resolveLegacyConfigDir(userConfigDir func() (string, error)) (string, error) {
	dir, err := userConfigDir()
	if err != nil {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return "", fmt.Errorf("resolve config dir: %w", err)
		}
		dir = filepath.Join(home, ".config")
	}
	return dir, nil
}

func (f *FileStore) loadLocked() (map[string]Credentials, error) {
	data, err := os.ReadFile(f.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && f.legacyPath != "" {
			data, err = os.ReadFile(f.legacyPath)
		}
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return make(map[string]Credentials), nil
			}
			return nil, err
		}
	}
	var m map[string]Credentials
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m == nil {
		m = make(map[string]Credentials)
	}
	return m, nil
}

func (f *FileStore) saveLocked(m map[string]Credentials) error {
	dir := filepath.Dir(f.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, "credentials-*.tmp")
	if err != nil {
		return err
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
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, f.Path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (f *FileStore) Get(profile string) (*Credentials, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.loadLocked()
	if err != nil {
		return nil, err
	}
	c, ok := m[profile]
	if !ok {
		return nil, ErrNotFound
	}
	copyCreds := c
	if c.Scopes != nil {
		copyCreds.Scopes = append([]string(nil), c.Scopes...)
	}
	return &copyCreds, nil
}

func (f *FileStore) Set(profile string, creds *Credentials) error {
	if creds == nil {
		return errors.New("credentials must not be nil")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.loadLocked()
	if err != nil {
		return err
	}
	copyCreds := *creds
	if creds.Scopes != nil {
		copyCreds.Scopes = append([]string(nil), creds.Scopes...)
	}
	m[profile] = copyCreds
	return f.saveLocked(m)
}

func (f *FileStore) Delete(profile string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.loadLocked()
	if err != nil {
		return err
	}
	if _, ok := m[profile]; !ok {
		return nil
	}
	delete(m, profile)
	return f.saveLocked(m)
}

func (k *KeyringStore) Delete(profile string) error {
	service := k.Service
	if service == "" {
		service = KeyringService
	}
	err := keyring.Delete(service, k.keyFor(profile))
	if err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("delete keychain for profile %q: %w", profile, err)
	}
	return nil
}

// MemoryStore is an in-memory CredentialStore used in tests.
type MemoryStore struct {
	mu    sync.RWMutex
	items map[string]Credentials
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{items: make(map[string]Credentials)}
}

func (m *MemoryStore) Get(profile string) (*Credentials, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c, ok := m.items[profile]
	if !ok {
		return nil, ErrNotFound
	}
	copyCreds := c
	if c.Scopes != nil {
		copyCreds.Scopes = append([]string(nil), c.Scopes...)
	}
	return &copyCreds, nil
}

func (m *MemoryStore) Set(profile string, creds *Credentials) error {
	if creds == nil {
		return errors.New("credentials must not be nil")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	copyCreds := *creds
	if creds.Scopes != nil {
		copyCreds.Scopes = append([]string(nil), creds.Scopes...)
	}
	m.items[profile] = copyCreds
	return nil
}

func (m *MemoryStore) Delete(profile string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, profile)
	return nil
}
