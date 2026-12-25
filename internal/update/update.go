// Package update tells users when a newer CLI release is available.
package update

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// LatestURL is rewritten by the release workflow after every published version.
	LatestURL = "https://statics.pinepixai.com/cli/latest.txt"
	// EnvDisable turns the check off when set to any non-empty value.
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

// Check never returns an error: a failed lookup must not affect the user's command.
func (c *Checker) Check(ctx context.Context) Result {
	if !releasePattern.MatchString(c.Current) {
		return Result{} // development build
	}
	st := c.load()
	now := c.Now()
	fresh := false
	if age := now.Sub(st.CheckedAt); age < 0 || age >= checkInterval {
		// Record the attempt first. If the state cannot be saved, skip the lookup
		// so that read-only homes do not pay for a request on every command.
		st.CheckedAt = now
		if c.save(st) != nil {
			return Result{}
		}
		fresh = true
		if latest := c.fetch(ctx); latest != "" {
			st.Latest = latest
			_ = c.save(st)
		}
	}
	if !Newer(st.Latest, c.Current) {
		return Result{}
	}
	return Result{Latest: st.Latest, Fresh: fresh}
}

func (c *Checker) fetch(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL, nil)
	if err != nil {
		return ""
	}
	client := c.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil {
		return ""
	}
	latest := strings.TrimSpace(string(raw))
	if !releasePattern.MatchString(latest) {
		return ""
	}
	return strings.TrimPrefix(latest, "v")
}

func (c *Checker) load() state {
	var st state
	raw, err := os.ReadFile(c.StatePath)
	if err != nil || json.Unmarshal(raw, &st) != nil {
		return state{}
	}
	return st
}

func (c *Checker) save(st state) error {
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

// Newer reports whether release a is newer than release b. Anything that is not
// a plain X.Y.Z release compares as not newer.
func Newer(a, b string) bool {
	ma, mb := releasePattern.FindStringSubmatch(a), releasePattern.FindStringSubmatch(b)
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

// InstallCommand is the official installer one-liner for the current platform.
func InstallCommand() string {
	if runtime.GOOS == "windows" {
		return "irm https://www.pinepixai.com/cli/install.ps1 | iex"
	}
	return "curl -fsSL https://www.pinepixai.com/cli/install.sh | bash"
}
