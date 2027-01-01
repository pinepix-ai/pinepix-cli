package update

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	SourceCDN    = "cdn"
	SourceGitHub = "github"

	metaTimeout      = 15 * time.Second
	downloadTimeout  = 2 * time.Minute
	verifyTimeout    = 10 * time.Second
	maxArchiveBytes  = 128 << 20 // 128 MiB
	maxChecksumBytes = 1 << 20   // 1 MiB
	maxSkillFileSize = 4 << 20   // 4 MiB
	maxArchiveFiles  = 256
)

// UpgradeOptions controls how a self-upgrade resolves, downloads, verifies, and installs a release.
type UpgradeOptions struct {
	Version      string // "latest" or "vX.Y.Z" / "X.Y.Z"
	Source       string // "cdn" (default) or "github"
	CDNBaseURL   string
	Repo         string
	BaseURL      string // overrides release directory URL directly (archives + checksums.txt)
	NoSkills     bool
	TargetBinary string
	GOOS         string
	GOARCH       string
}

// UpgradePlan describes the resolved release coordinates before any mutation occurs.
type UpgradePlan struct {
	CurrentVersion   string `json:"currentVersion"`
	TargetVersion    string `json:"targetVersion"`
	Tag              string `json:"tag"`
	AlreadyLatest    bool   `json:"alreadyLatest"`
	Source           string `json:"source"`
	ArchiveName      string `json:"archiveName"`
	ArchiveURL       string `json:"archiveUrl"`
	ChecksumsURL     string `json:"checksumsUrl"`
	BinaryPath       string `json:"binaryPath"`
	SkillsWillUpdate bool   `json:"skillsWillUpdate"`
}

// UpgradeResult is emitted as structured JSON after a self-upgrade completes.
type UpgradeResult struct {
	PreviousVersion string   `json:"previousVersion"`
	CurrentVersion  string   `json:"currentVersion"`
	TargetVersion   string   `json:"targetVersion"`
	Tag             string   `json:"tag"`
	Upgraded        bool     `json:"upgraded"`
	AlreadyLatest   bool     `json:"alreadyLatest"`
	Source          string   `json:"source"`
	ArchiveName     string   `json:"archiveName,omitempty"`
	SHA256          string   `json:"sha256,omitempty"`
	BinaryPath      string   `json:"binaryPath"`
	SkillsUpdated   bool     `json:"skillsUpdated"`
	Skills          []string `json:"skills,omitempty"`
	SkillsStoreDir  string   `json:"skillsStoreDir,omitempty"`
}

// Upgrader downloads, SHA-256 verifies, atomically swaps the CLI binary, and refreshes bundled skills.
type Upgrader struct {
	Current      string
	Client       *http.Client
	GitHubAPIURL string // defaults to https://api.github.com
	GitHubDLURL  string // defaults to https://github.com
	HomeDir      string
	TargetBinary string // optional override (used by tests instead of os.Executable)
	Getenv       func(string) string
	VerifyBinary func(ctx context.Context, binaryPath string) error
	Note         func(format string, args ...any)
}

func (u *Upgrader) getenv(key string) string {
	if u.Getenv != nil {
		return u.Getenv(key)
	}
	return os.Getenv(key)
}

func (u *Upgrader) note(format string, args ...any) {
	if u.Note != nil {
		u.Note(format, args...)
	}
}

var defaultUpgradeHTTPClient = &http.Client{Timeout: 5 * time.Minute}

func (u *Upgrader) httpClient() *http.Client {
	if u.Client != nil {
		return u.Client
	}
	return defaultUpgradeHTTPClient
}

// ResolvePlan determines the exact version, download URLs, and binary path without mutating local files.
func (u *Upgrader) ResolvePlan(ctx context.Context, opts UpgradeOptions) (*UpgradePlan, error) {
	source := strings.ToLower(strings.TrimSpace(opts.Source))
	if source == "" {
		source = SourceCDN
	}
	if source != SourceCDN && source != SourceGitHub {
		return nil, fmt.Errorf("unsupported --source %q (expected %s or %s)", source, SourceCDN, SourceGitHub)
	}

	cdnBase := strings.TrimRight(strings.TrimSpace(opts.CDNBaseURL), "/")
	if cdnBase == "" {
		cdnBase = DefaultCDNBaseURL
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
		targetVer, err = u.resolveLatest(ctx, source, cdnBase, repo, strings.TrimSpace(opts.BaseURL))
		if err != nil {
			return nil, err
		}
	} else {
		clean, ok := NormalizeVersion(verReq)
		if !ok {
			return nil, fmt.Errorf("invalid --version %q (expected latest or vX.Y.Z)", verReq)
		}
		targetVer = clean
	}

	tag := "v" + targetVer
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		if source == SourceGitHub {
			ghDL := strings.TrimRight(strings.TrimSpace(u.GitHubDLURL), "/")
			if ghDL == "" {
				ghDL = "https://github.com"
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

	currentClean, hasCurrent := NormalizeVersion(u.Current)
	alreadyLatest := hasCurrent && currentClean == targetVer

	return &UpgradePlan{
		CurrentVersion:   u.Current,
		TargetVersion:    targetVer,
		Tag:              tag,
		AlreadyLatest:    alreadyLatest,
		Source:           source,
		ArchiveName:      archiveName,
		ArchiveURL:       baseURL + "/" + archiveName,
		ChecksumsURL:     baseURL + "/checksums.txt",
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
		return fetchGitHubLatest(ctx, u.httpClient(), fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo))
	}
	latestURL := cdnBase + "/latest.txt"
	if baseURL != "" && cdnBase == DefaultCDNBaseURL {
		// Allow tests or mirrors that only override --base-url to host latest.txt beside archives.
		latestURL = strings.TrimRight(baseURL, "/") + "/latest.txt"
	}
	return fetchLatestText(ctx, u.httpClient(), latestURL, metaTimeout)
}

func fetchGitHubLatest(ctx context.Context, client *http.Client, apiURL string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, metaTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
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

// Execute downloads, verifies, installs the target release, and refreshes skills when enabled.
func (u *Upgrader) Execute(ctx context.Context, plan *UpgradePlan) (*UpgradeResult, error) {
	if plan == nil {
		return nil, errors.New("upgrade plan is required")
	}
	if plan.AlreadyLatest {
		return &UpgradeResult{
			PreviousVersion: u.Current,
			CurrentVersion:  plan.TargetVersion,
			TargetVersion:   plan.TargetVersion,
			Tag:             plan.Tag,
			Upgraded:        false,
			AlreadyLatest:   true,
			Source:          plan.Source,
			BinaryPath:      plan.BinaryPath,
			SkillsUpdated:   false,
		}, nil
	}

	workDir, err := os.MkdirTemp("", "pinepix-upgrade-*")
	if err != nil {
		return nil, fmt.Errorf("create upgrade workspace: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	u.note("Downloading %s (%s)...", plan.ArchiveName, plan.Source)
	archivePath := filepath.Join(workDir, plan.ArchiveName)
	actualSHA, err := u.downloadFile(ctx, plan.ArchiveURL, archivePath, maxArchiveBytes, downloadTimeout)
	if err != nil {
		return nil, fmt.Errorf("download release archive: %w", err)
	}

	checksumsPath := filepath.Join(workDir, "checksums.txt")
	if _, err := u.downloadFile(ctx, plan.ChecksumsURL, checksumsPath, maxChecksumBytes, metaTimeout); err != nil {
		return nil, fmt.Errorf("download checksums.txt: %w", err)
	}
	expectedSHA, err := parseChecksum(checksumsPath, plan.ArchiveName)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(actualSHA, expectedSHA) {
		return nil, fmt.Errorf("SHA-256 mismatch for %s (expected %s, got %s)", plan.ArchiveName, expectedSHA, actualSHA)
	}
	u.note("Verified SHA-256 checksum (%s).", actualSHA)

	extractDir := filepath.Join(workDir, "extract")
	if err := os.MkdirAll(extractDir, 0o700); err != nil {
		return nil, fmt.Errorf("create extract dir: %w", err)
	}
	if strings.HasSuffix(plan.ArchiveName, ".zip") {
		if err := extractZip(archivePath, extractDir); err != nil {
			return nil, fmt.Errorf("extract zip archive: %w", err)
		}
	} else {
		if err := extractTarGz(archivePath, extractDir); err != nil {
			return nil, fmt.Errorf("extract tar.gz archive: %w", err)
		}
	}

	binName := "pinepix"
	if strings.HasSuffix(plan.ArchiveName, ".zip") {
		binName = "pinepix.exe"
	}
	extractedBin := filepath.Join(extractDir, binName)
	if info, err := os.Stat(extractedBin); err != nil || info.IsDir() {
		return nil, fmt.Errorf("archive did not contain expected %s binary", binName)
	}

	if err := u.installBinary(ctx, extractedBin, plan.BinaryPath); err != nil {
		return nil, err
	}

	res := &UpgradeResult{
		PreviousVersion: u.Current,
		CurrentVersion:  plan.TargetVersion,
		TargetVersion:   plan.TargetVersion,
		Tag:             plan.Tag,
		Upgraded:        true,
		AlreadyLatest:   false,
		Source:          plan.Source,
		ArchiveName:     plan.ArchiveName,
		SHA256:          actualSHA,
		BinaryPath:      plan.BinaryPath,
	}

	if plan.SkillsWillUpdate {
		skillsSrc := filepath.Join(extractDir, "skills")
		if info, err := os.Stat(skillsSrc); err == nil && info.IsDir() {
			installedSkills, storeDir, err := u.installSkills(skillsSrc)
			if err != nil {
				return nil, fmt.Errorf("binary upgraded to %s at %s, but refreshing skills failed: %w", plan.Tag, plan.BinaryPath, err)
			}
			res.SkillsUpdated = len(installedSkills) > 0
			res.Skills = installedSkills
			res.SkillsStoreDir = storeDir
		}
	}

	u.note("Upgraded pinepix %s -> %s (%s).", u.Current, plan.TargetVersion, plan.BinaryPath)
	return res, nil
}

func (u *Upgrader) downloadFile(ctx context.Context, rawURL, dstPath string, limitBytes int64, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := u.httpClient().Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s returned HTTP %d", rawURL, resp.StatusCode)
	}

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, limitBytes+1)
	written, err := io.Copy(io.MultiWriter(f, hasher), limited)
	if err != nil {
		return "", err
	}
	if written > limitBytes {
		return "", fmt.Errorf("download from %s exceeded size limit (%d bytes)", rawURL, limitBytes)
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func parseChecksum(checksumsPath, archiveName string) (string, error) {
	f, err := os.Open(checksumsPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == archiveName {
			sum := strings.ToLower(strings.TrimSpace(fields[0]))
			if len(sum) != 64 {
				return "", fmt.Errorf("malformed SHA-256 entry for %s", archiveName)
			}
			return sum, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("missing SHA-256 entry for %s in checksums.txt", archiveName)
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

func (u *Upgrader) installBinary(ctx context.Context, srcPath, dstPath string) error {
	dstDir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("prepare binary directory %s: %w", dstDir, err)
	}

	// Stage the replacement in the same directory so os.Rename is atomic across filesystems.
	tmpFile, err := os.CreateTemp(dstDir, ".pinepix-upgrade-*")
	if err != nil {
		return fmt.Errorf("create staged binary in %s (check write permissions): %w", dstDir, err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	src, err := os.Open(srcPath)
	if err != nil {
		_ = tmpFile.Close()
		return err
	}
	_, copyErr := io.Copy(tmpFile, src)
	_ = src.Close()
	if copyErr != nil {
		_ = tmpFile.Close()
		return copyErr
	}
	if runtime.GOOS != "windows" {
		if err := tmpFile.Chmod(0o755); err != nil {
			_ = tmpFile.Close()
			return err
		}
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}

	verifyFn := u.VerifyBinary
	if verifyFn == nil {
		verifyFn = defaultVerifyBinary
	}
	if err := verifyFn(ctx, tmpPath); err != nil {
		return fmt.Errorf("staged binary failed smoke check: %w", err)
	}

	if runtime.GOOS == "windows" {
		oldPath := dstPath + ".old"
		_ = os.Remove(oldPath)
		hadOld := false
		if _, err := os.Stat(dstPath); err == nil {
			if err := os.Rename(dstPath, oldPath); err != nil {
				return fmt.Errorf("move current binary aside: %w", err)
			}
			hadOld = true
		}
		if err := os.Rename(tmpPath, dstPath); err != nil {
			if hadOld {
				_ = os.Rename(oldPath, dstPath)
			}
			return fmt.Errorf("replace binary %s: %w", dstPath, err)
		}
		cleanupTmp = false
		_ = os.Remove(oldPath)
		return nil
	}

	if err := os.Rename(tmpPath, dstPath); err != nil {
		return fmt.Errorf("atomically replace binary %s: %w", dstPath, err)
	}
	cleanupTmp = false
	return nil
}

func defaultVerifyBinary(ctx context.Context, binaryPath string) error {
	ctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binaryPath, "version", "--output", "json")
	cmd.Env = append(os.Environ(), EnvDisable+"=1")
	out, err := cmd.Output()
	if err != nil {
		return err
	}
	var env struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(out, &env); err != nil || !env.OK {
		return fmt.Errorf("unexpected version smoke output: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

func sanitizeArchivePath(destDir, rawName string) (string, error) {
	cleaned := path.Clean(strings.ReplaceAll(rawName, "\\", "/"))
	cleaned = strings.TrimPrefix(cleaned, "./")
	if cleaned == "." || cleaned == "" {
		return "", nil
	}
	if strings.HasPrefix(cleaned, "/") || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("unsafe archive entry path %q", rawName)
	}
	target := filepath.Join(destDir, filepath.FromSlash(cleaned))
	rel, err := filepath.Rel(destDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("archive entry %q escapes extraction root", rawName)
	}
	return target, nil
}

func extractTarGz(archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	count := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		count++
		if count > maxArchiveFiles {
			return fmt.Errorf("archive contains too many entries (>%d)", maxArchiveFiles)
		}
		target, err := sanitizeArchivePath(destDir, hdr.Name)
		if err != nil {
			return err
		}
		if target == "" {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			limit := int64(maxSkillFileSize)
			if filepath.Base(target) == "pinepix" || filepath.Base(target) == "pinepix.exe" {
				limit = maxArchiveBytes
			}
			if err := writeExtractedFile(target, tr, limit, hdr.FileInfo().Mode().Perm()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported tar entry type %d for %q", hdr.Typeflag, hdr.Name)
		}
	}
	return nil
}

func extractZip(archivePath, destDir string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()

	if len(zr.File) > maxArchiveFiles {
		return fmt.Errorf("archive contains too many entries (>%d)", maxArchiveFiles)
	}
	for _, zf := range zr.File {
		target, err := sanitizeArchivePath(destDir, zf.Name)
		if err != nil {
			return err
		}
		if target == "" {
			continue
		}
		if zf.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsupported symlink entry %q in zip archive", zf.Name)
		}
		if zf.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		limit := int64(maxSkillFileSize)
		if filepath.Base(target) == "pinepix" || filepath.Base(target) == "pinepix.exe" {
			limit = maxArchiveBytes
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		writeErr := writeExtractedFile(target, rc, limit, zf.Mode().Perm())
		_ = rc.Close()
		if writeErr != nil {
			return writeErr
		}
	}
	return nil
}

func writeExtractedFile(target string, r io.Reader, limitBytes int64, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if perm == 0 {
		perm = 0o644
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(out, io.LimitReader(r, limitBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n > limitBytes {
		return fmt.Errorf("extracted file %s exceeds limit (%d bytes)", filepath.Base(target), limitBytes)
	}
	return nil
}

var knownAgentHostDirs = []string{
	".codex",
	".claude",
	".workbuddy",
	".cursor",
	".trae",
	filepath.Join(".codeium", "windsurf"),
	".copilot",
	filepath.Join(".config", "opencode"),
	".gemini",
}

func (u *Upgrader) installSkills(skillsSrc string) ([]string, string, error) {
	home := strings.TrimSpace(u.HomeDir)
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return nil, "", fmt.Errorf("resolve user home dir: %w", err)
		}
	}

	entries, err := os.ReadDir(skillsSrc)
	if err != nil {
		return nil, "", err
	}

	var skillNames []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(skillsSrc, entry.Name(), "SKILL.md")); err != nil {
			continue
		}
		skillNames = append(skillNames, entry.Name())
	}
	sort.Strings(skillNames)
	if len(skillNames) == 0 {
		return nil, "", nil
	}

	targetParents := u.resolveSkillTargetParents(home)

	if runtime.GOOS == "windows" {
		for _, name := range skillNames {
			srcDir := filepath.Join(skillsSrc, name)
			for _, parent := range targetParents {
				dstDir := filepath.Join(parent, name)
				if err := replaceDirCopy(srcDir, dstDir); err != nil {
					return nil, "", err
				}
			}
		}
		return skillNames, filepath.Join(home, ".agents", "skills"), nil
	}

	storeRoot := filepath.Join(home, ".local", "share", "pinepix", "skills")
	if err := os.MkdirAll(storeRoot, 0o755); err != nil {
		return nil, "", err
	}
	for _, name := range skillNames {
		srcDir := filepath.Join(skillsSrc, name)
		dstDir := filepath.Join(storeRoot, name)
		if err := replaceDirCopy(srcDir, dstDir); err != nil {
			return nil, "", err
		}
		for _, parent := range targetParents {
			if err := linkSkill(dstDir, parent, name); err != nil {
				return nil, "", err
			}
		}
	}
	return skillNames, storeRoot, nil
}

func (u *Upgrader) resolveSkillTargetParents(home string) []string {
	seen := make(map[string]struct{})
	var parents []string
	add := func(dir string) {
		clean := filepath.Clean(dir)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		parents = append(parents, clean)
	}

	add(filepath.Join(home, ".agents", "skills"))
	for _, rel := range knownAgentHostDirs {
		hostRoot := filepath.Join(home, rel)
		if info, err := os.Stat(hostRoot); err == nil && info.IsDir() {
			add(filepath.Join(hostRoot, "skills"))
		}
	}
	if activeHostDir := u.detectActiveHostDir(); activeHostDir != "" {
		add(filepath.Join(home, activeHostDir, "skills"))
	}
	return parents
}

func (u *Upgrader) detectActiveHostDir() string {
	switch {
	case u.getenv("CODEX_THREAD_ID") != "" || u.getenv("CODEX_SANDBOX") != "":
		return ".codex"
	case u.getenv("CLAUDECODE") != "" || u.getenv("CLAUDE_CODE_ENTRYPOINT") != "":
		return ".claude"
	case u.getenv("CODEBUDDY_HOST") == "workbuddy-desktop" || u.getenv("WORKBUDDY_HOME") != "":
		return ".workbuddy"
	case u.getenv("CURSOR_AGENT") != "" || u.getenv("CURSOR_TRACE_ID") != "":
		return ".cursor"
	case u.getenv("OPENCODE") != "":
		return filepath.Join(".config", "opencode")
	case u.getenv("GEMINI_CLI") != "":
		return ".gemini"
	default:
		return ""
	}
}

func replaceDirCopy(srcDir, dstDir string) error {
	parent := filepath.Dir(dstDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(parent, ".pinepix-skill-*")
	if err != nil {
		return err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	if err := copyTree(srcDir, tmpDir); err != nil {
		return err
	}
	if err := os.RemoveAll(dstDir); err != nil {
		return err
	}
	if err := os.Rename(tmpDir, dstDir); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}

func copyTree(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer func() { _ = in.Close() }()
		return writeExtractedFile(target, in, maxSkillFileSize, info.Mode().Perm())
	})
}

func linkSkill(srcDir, targetParent, skillName string) error {
	if err := os.MkdirAll(targetParent, 0o755); err != nil {
		return err
	}
	linkPath := filepath.Join(targetParent, skillName)
	if info, err := os.Lstat(linkPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(linkPath); err != nil {
				return err
			}
		} else {
			if err := os.RemoveAll(linkPath); err != nil {
				return err
			}
		}
	}
	return os.Symlink(srcDir, linkPath)
}
