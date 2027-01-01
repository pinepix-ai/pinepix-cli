package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ResolvePlan determines the exact version, download URLs, and binary path without mutating local files.
func (u *Upgrader) ResolvePlan(ctx context.Context, opts UpgradeOptions) (*UpgradePlan, error) {
	source := strings.ToLower(strings.TrimSpace(opts.Source))
	if source == "" {
		source = SourceCDN
	}
	if source != SourceCDN && source != SourceGitHub {
		return nil, fmt.Errorf("%w: unsupported --source %q (expected %s or %s)", ErrInvalidOption, source, SourceCDN, SourceGitHub)
	}

	cdnBase := strings.TrimRight(strings.TrimSpace(opts.CDNBaseURL), "/")
	if cdnBase == "" {
		cdnBase = DefaultCDNBaseURL
	} else if err := validateDownloadURL(cdnBase, "--cdn-base-url"); err != nil {
		return nil, err
	}

	rawBaseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if rawBaseURL != "" {
		if err := validateDownloadURL(rawBaseURL, "--manifest-base-url"); err != nil {
			return nil, err
		}
	}

	repo := strings.TrimSpace(opts.Repo)
	if repo == "" {
		repo = DefaultRepo
	}
	goos := strings.TrimSpace(opts.GOOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.TrimSpace(opts.GOARCH)
	if goarch == "" {
		goarch = runtime.GOARCH
	}

	verReq := strings.TrimSpace(opts.Version)
	if verReq == "" {
		verReq = "latest"
	}

	var targetVer string
	if strings.EqualFold(verReq, "latest") {
		var err error
		targetVer, err = u.resolveLatest(ctx, source, cdnBase, repo, rawBaseURL)
		if err != nil {
			return nil, err
		}
	} else {
		clean, ok := NormalizeVersion(verReq)
		if !ok {
			return nil, fmt.Errorf("%w: invalid --version %q (expected latest or vX.Y.Z)", ErrInvalidOption, verReq)
		}
		targetVer = clean
	}

	tag := "v" + targetVer
	baseURL := rawBaseURL
	if baseURL == "" {
		if source == SourceGitHub {
			ghDL := strings.TrimRight(strings.TrimSpace(u.GitHubDLURL), "/")
			if ghDL == "" {
				ghDL = "https://github.com"
			}
			if err := validateDownloadURL(ghDL, "GitHub download base URL"); err != nil {
				return nil, err
			}
			baseURL = fmt.Sprintf("%s/%s/releases/download/%s", ghDL, repo, tag)
		} else {
			baseURL = fmt.Sprintf("%s/releases/%s", cdnBase, tag)
		}
	}

	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	archiveName := fmt.Sprintf("pinepix_%s_%s_%s%s", targetVer, goos, goarch, ext)

	targetBin := opts.TargetBinary
	if strings.TrimSpace(targetBin) == "" {
		targetBin = u.TargetBinary
	}
	binPath, err := resolveBinaryPath(targetBin)
	if err != nil {
		return nil, err
	}

	archiveURL := baseURL + "/" + archiveName
	checksumsURL := baseURL + "/checksums.txt"
	if err := validateDownloadURL(archiveURL, "archiveUrl"); err != nil {
		return nil, err
	}
	if err := validateDownloadURL(checksumsURL, "checksumsUrl"); err != nil {
		return nil, err
	}

	currentClean, hasCurrent := NormalizeVersion(u.Current)
	alreadyLatest := hasCurrent && currentClean == targetVer

	return &UpgradePlan{
		CurrentVersion:   u.Current,
		TargetVersion:    targetVer,
		Tag:              tag,
		AlreadyLatest:    alreadyLatest,
		Source:           source,
		ArchiveName:      archiveName,
		ArchiveURL:       archiveURL,
		ChecksumsURL:     checksumsURL,
		BinaryPath:       binPath,
		SkillsWillUpdate: !opts.NoSkills,
	}, nil
}

func (u *Upgrader) resolveLatest(ctx context.Context, source, cdnBase, repo, baseURL string) (string, error) {
	if source == SourceGitHub {
		apiBase := strings.TrimRight(strings.TrimSpace(u.GitHubAPIURL), "/")
		if apiBase == "" {
			apiBase = "https://api.github.com"
		}
		apiURL := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo)
		if err := validateDownloadURL(apiURL, "GitHub API URL"); err != nil {
			return "", err
		}
		return fetchGitHubLatest(ctx, u.httpClient(), apiURL)
	}
	latestURL := cdnBase + "/latest.txt"
	if baseURL != "" && cdnBase == DefaultCDNBaseURL {
		// Allow tests or mirrors that only override --manifest-base-url to host latest.txt beside archives.
		latestURL = strings.TrimRight(baseURL, "/") + "/latest.txt"
	}
	if err := validateDownloadURL(latestURL, "latest release URL"); err != nil {
		return "", err
	}
	return fetchLatestText(ctx, u.httpClient(), latestURL, metaTimeout)
}

func fetchGitHubLatest(ctx context.Context, client *http.Client, apiURL string) (string, error) {
	if err := validateDownloadURL(apiURL, "GitHub API URL"); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, metaTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := safeDownloadClient(client).Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github latest release lookup returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxChecksumBytes))
	if err != nil {
		return "", err
	}
	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", fmt.Errorf("failed decoding github release response: %w", err)
	}
	clean, ok := NormalizeVersion(payload.TagName)
	if !ok {
		return "", fmt.Errorf("invalid tag_name %q from github releases", payload.TagName)
	}
	return clean, nil
}

func resolveBinaryPath(explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		return filepath.Clean(explicit), nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve current executable path: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved, nil
	}
	return exe, nil
}

// validateDownloadURL enforces https:// for all non-loopback download endpoints.
func validateDownloadURL(rawURL, field string) error {
	trimmed := strings.TrimSpace(rawURL)
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("%w: invalid %s %q", ErrInvalidOption, field, rawURL)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(parsed.Hostname()) {
			return nil
		}
		return fmt.Errorf("%w: %s %q must use https:// for non-loopback hosts", ErrInvalidOption, field, rawURL)
	default:
		return fmt.Errorf("%w: %s %q uses unsupported scheme %q (expected https)", ErrInvalidOption, field, rawURL, parsed.Scheme)
	}
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

const maxDownloadRedirects = 10

// safeDownloadClient returns a shallow copy of base whose CheckRedirect validates every
// redirect hop with validateDownloadURL and enforces a bounded redirect count.
func safeDownloadClient(base *http.Client) *http.Client {
	var cp http.Client
	if base != nil {
		cp = *base
	}
	prevCheck := cp.CheckRedirect
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxDownloadRedirects {
			return fmt.Errorf("stopped after %d redirects", maxDownloadRedirects)
		}
		if err := validateDownloadURL(req.URL.String(), "redirect target URL"); err != nil {
			return err
		}
		if prevCheck != nil {
			return prevCheck(req, via)
		}
		return nil
	}
	return &cp
}
