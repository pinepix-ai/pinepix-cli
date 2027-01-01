// Package update tells users when a newer CLI release is available and upgrades the binary.
package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultCDNBaseURL hosts latest.txt and versioned release archives.
	DefaultCDNBaseURL = "https://statics.pinepixai.com/cli"
	// DefaultRepo is the official GitHub repository used with --source github.
	DefaultRepo = "pinepix-ai/pinepix-cli"
	// LatestURL is rewritten by the release workflow after every published version.
	LatestURL = DefaultCDNBaseURL + "/latest.txt"
	// EnvDisable turns the periodic check off when set to any non-empty value.
	EnvDisable = "PINEPIX_NO_UPDATE_CHECK"

	checkInterval = 24 * time.Hour
	fetchTimeout  = 2 * time.Second
)

var releasePattern = regexp.MustCompile(`^v?(\d{1,9})\.(\d{1,9})\.(\d{1,9})$`)

// Checker looks up the latest release at most once per checkInterval.
type Checker struct {
	Current   string
	URL       string
	StatePath string
	Client    *http.Client
	Now       func() time.Time

	mu       sync.Mutex
	observed string
}

// Result is empty when no newer release is known.
type Result struct {
	Latest string
	// Fresh is true only for the command that ran the periodic check.
	Fresh bool
}

type state struct {
	CheckedAt time.Time `json:"checkedAt"`
	Latest    string    `json:"latest,omitempty"`
}

// NormalizeVersion validates a plain X.Y.Z (optional leading v) version and strips the v prefix.
func NormalizeVersion(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if !releasePattern.MatchString(trimmed) {
		return "", false
	}
	return strings.TrimPrefix(trimmed, "v"), true
}

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Check never returns an error: a failed lookup must not affect the user's command.
func (c *Checker) Check(ctx context.Context) Result {
	c.mu.Lock()
	current := c.Current
	if !releasePattern.MatchString(current) {
		c.mu.Unlock()
		return Result{} // development build
	}

	st := c.load()
	now := c.now()
	needFetch := false
	if age := now.Sub(st.CheckedAt); age < 0 || age >= checkInterval {
		// Record the attempt first. If the state cannot be saved, skip the lookup
		// so that read-only homes do not pay for a request on every command.
		st.CheckedAt = now
		if c.save(st) != nil {
			c.mu.Unlock()
			return Result{}
		}
		needFetch = true
	}
	if !needFetch {
		latest := pickNewest(st.Latest, c.observed)
		c.mu.Unlock()
		if !Newer(latest, current) {
			return Result{}
		}
		return Result{Latest: latest, Fresh: false}
	}
	c.mu.Unlock()

	fetched, fetchErr := c.fetch(ctx, fetchTimeout)

	c.mu.Lock()
	defer c.mu.Unlock()
	current = c.Current
	if !releasePattern.MatchString(current) {
		return Result{}
	}
	st = c.load()
	if fetchErr == nil && fetched != "" {
		st.Latest = pickNewest(fetched, c.observed)
		_ = c.save(st)
	}
	latest := pickNewest(st.Latest, c.observed)
	if !Newer(latest, current) {
		return Result{}
	}
	return Result{Latest: latest, Fresh: true}
}

// CheckNow bypasses the 24h interval, queries the remote latest version directly, and refreshes the cache.
func (c *Checker) CheckNow(ctx context.Context) (string, error) {
	latest, err := c.fetch(ctx, 10*time.Second)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	st := c.load()
	st.CheckedAt = c.now()
	st.Latest = latest
	if c.StatePath != "" {
		_ = c.save(st)
	}
	if Newer(latest, c.observed) {
		c.observed = latest
	}
	return latest, nil
}

// ObserveLatest records a newer version advertised by the backend (e.g. X-Pinepix-Cli-Latest)
// so users learn about fresh releases immediately without waiting for the 24h cache window.
func (c *Checker) ObserveLatest(raw string) string {
	latest, ok := NormalizeVersion(raw)
	if !ok {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if Newer(latest, c.observed) || c.observed == "" {
		c.observed = latest
	}
	if c.StatePath != "" {
		st := c.load()
		if Newer(latest, st.Latest) {
			st.Latest = latest
			if st.CheckedAt.IsZero() {
				st.CheckedAt = c.now()
			}
			_ = c.save(st)
		}
	}
	if !Newer(latest, c.Current) {
		return ""
	}
	return latest
}

// ObservedNewer returns the newest observed release that is newer than Current, if any.
func (c *Checker) ObservedNewer() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !Newer(c.observed, c.Current) {
		return ""
	}
	return c.observed
}

// CachedNewer returns the newest release known from in-memory observations or the local cache file
// without performing any network I/O.
func (c *Checker) CachedNewer() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.load()
	latest := pickNewest(st.Latest, c.observed)
	if !Newer(latest, c.Current) {
		return ""
	}
	return latest
}

// MarkInstalled updates the local cache after a successful self-upgrade.
func (c *Checker) MarkInstalled(ver string) {
	clean, ok := NormalizeVersion(ver)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Current = clean
	if Newer(clean, c.observed) || c.observed == "" {
		c.observed = clean
	}
	if c.StatePath != "" {
		st := c.load()
		st.CheckedAt = c.now()
		if Newer(clean, st.Latest) || st.Latest == "" {
			st.Latest = clean
		}
		_ = c.save(st)
	}
}

func (c *Checker) fetch(ctx context.Context, timeout time.Duration) (string, error) {
	targetURL := strings.TrimSpace(c.URL)
	if targetURL == "" {
		targetURL = LatestURL
	}
	return fetchLatestText(ctx, c.Client, targetURL, timeout)
}

var defaultUpdateHTTPClient = &http.Client{Timeout: 10 * time.Second}

func fetchLatestText(ctx context.Context, client *http.Client, targetURL string, timeout time.Duration) (string, error) {
	if err := validateDownloadURL(targetURL, "latest release URL"); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return "", err
	}
	if client == nil {
		client = defaultUpdateHTTPClient
	}
	resp, err := safeDownloadClient(client).Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("latest version lookup returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil {
		return "", err
	}
	latest, ok := NormalizeVersion(string(raw))
	if !ok {
		return "", fmt.Errorf("invalid release version %q from %s", strings.TrimSpace(string(raw)), targetURL)
	}
	return latest, nil
}

func (c *Checker) load() state {
	if c.StatePath == "" {
		return state{}
	}
	var st state
	raw, err := os.ReadFile(c.StatePath)
	if err != nil || json.Unmarshal(raw, &st) != nil {
		return state{}
	}
	return st
}

func (c *Checker) save(st state) error {
	if c.StatePath == "" {
		return nil
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	dir := filepath.Dir(c.StatePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "update-check-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), c.StatePath)
}

func pickNewest(a, b string) string {
	if Newer(b, a) {
		return strings.TrimPrefix(strings.TrimSpace(b), "v")
	}
	if clean, ok := NormalizeVersion(a); ok {
		return clean
	}
	if clean, ok := NormalizeVersion(b); ok {
		return clean
	}
	return ""
}

// Newer reports whether release a is newer than release b. Anything that is not
// a plain X.Y.Z release compares as not newer.
func Newer(a, b string) bool {
	ma, mb := releasePattern.FindStringSubmatch(strings.TrimSpace(a)), releasePattern.FindStringSubmatch(strings.TrimSpace(b))
	if ma == nil || mb == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		na, _ := strconv.Atoi(ma[i])
		nb, _ := strconv.Atoi(mb[i])
		if na != nb {
			return na > nb
		}
	}
	return false
}

// UpgradeCommand is the built-in CLI self-upgrade command for users and AI agents.
func UpgradeCommand() string {
	return "pinepix upgrade --yes --output json"
}

// InstallCommand is the official installer one-liner for the current platform.
func InstallCommand() string {
	if runtime.GOOS == "windows" {
		return "irm https://www.pinepixai.com/cli/install.ps1 | iex"
	}
	return "curl -fsSL https://www.pinepixai.com/cli/install.sh | bash"
}
