package update

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	SourceCDN    = "cdn"
	SourceGitHub = "github"

	metaTimeout          = 15 * time.Second
	downloadTimeout      = 2 * time.Minute
	verifyTimeout        = 10 * time.Second
	maxArchiveBytes      = 128 << 20 // 128 MiB
	maxTotalExtractBytes = 256 << 20 // 256 MiB
	maxChecksumBytes     = 1 << 20   // 1 MiB
	maxSkillFileSize     = 4 << 20   // 4 MiB
	maxArchiveFiles      = 256
)

// ErrInvalidOption indicates a caller-supplied upgrade option failed validation.
var ErrInvalidOption = errors.New("invalid upgrade option")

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

	if err := validateDownloadURL(plan.ArchiveURL, "archiveUrl"); err != nil {
		return nil, err
	}
	if err := validateDownloadURL(plan.ChecksumsURL, "checksumsUrl"); err != nil {
		return nil, err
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

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error since Go 1.24.
	return hex.EncodeToString(b)
}
