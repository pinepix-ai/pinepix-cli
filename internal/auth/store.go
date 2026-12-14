package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/zalando/go-keyring"
)

const (
	KeyringService  = "pinepix-cli"
	AuthTypeOAuth   = "oauth"
	AuthTypeAPIKey  = "api_key"
	EnvAPIKey       = "PINEPIX_API_KEY"
	EnvAccessToken  = "PINEPIX_ACCESS_TOKEN"
	KeyPrefixPrefix = "pk_"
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
		return nil, fmt.Errorf("read keychain for profile %q: %w", profile, err)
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
		return fmt.Errorf("write keychain for profile %q: %w", profile, err)
	}
	return nil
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
