package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func buildTarGzArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		mode := int64(0o644)
		if name == "pinepix" {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     mode,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func buildZipArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestUpgraderTarGzInstallsBinaryAndSkills(t *testing.T) {
	newBinBytes := []byte("#!/bin/sh\necho new-binary-0.7.0\n")
	archiveName := fmt.Sprintf("pinepix_0.7.0_%s_%s.tar.gz", "linux", "amd64")
	archiveBytes := buildTarGzArchive(t, map[string][]byte{
		"pinepix":                        newBinBytes,
		"skills/pinepix/SKILL.md":        []byte("# Pine Pix v0.7.0\n"),
		"skills/pinepix/references/a.md": []byte("ref-a\n"),
	})
	checksums := fmt.Sprintf("%s  %s\n", sha256Hex(archiveBytes), archiveName)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.txt":
			_, _ = w.Write([]byte("v0.7.0\n"))
		case "/releases/v0.7.0/" + archiveName:
			_, _ = w.Write(archiveBytes)
		case "/releases/v0.7.0/checksums.txt":
			_, _ = w.Write([]byte(checksums))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	targetBin := filepath.Join(tmpDir, "bin", "pinepix")
	if err := os.MkdirAll(filepath.Dir(targetBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetBin, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	homeDir := filepath.Join(tmpDir, "home")
	if err := os.MkdirAll(filepath.Join(homeDir, ".codex"), 0o755); err != nil {
		t.Fatal(err)
	}

	var verifiedPath string
	u := &Upgrader{
		Current: "0.6.2",
		Client:  srv.Client(),
		HomeDir: homeDir,
		Getenv: func(k string) string {
			if k == "CLAUDECODE" {
				return "1"
			}
			return ""
		},
		VerifyBinary: func(_ context.Context, binPath string) error {
			verifiedPath = binPath
			return nil
		},
	}

	plan, err := u.ResolvePlan(context.Background(), UpgradeOptions{
		Version:      "latest",
		Source:       SourceCDN,
		CDNBaseURL:   srv.URL,
		TargetBinary: targetBin,
		GOOS:         "linux",
		GOARCH:       "amd64",
	})
	if err != nil {
		t.Fatalf("ResolvePlan: %v", err)
	}
	if plan.TargetVersion != "0.7.0" || plan.AlreadyLatest || !plan.SkillsWillUpdate {
		t.Fatalf("unexpected plan: %+v", plan)
	}

	res, err := u.Execute(context.Background(), plan)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !res.Upgraded || res.CurrentVersion != "0.7.0" || !res.SkillsUpdated || len(res.Skills) != 1 || res.Skills[0] != "pinepix" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if verifiedPath == "" || verifiedPath == targetBin {
		t.Fatalf("smoke check must run on staged temp binary before swap, got %q", verifiedPath)
	}

	gotBin, err := os.ReadFile(targetBin)
	if err != nil || !bytes.Equal(gotBin, newBinBytes) {
		t.Fatalf("binary not replaced: got=%q err=%v", string(gotBin), err)
	}

	for _, rel := range []string{
		filepath.Join(".agents", "skills", "pinepix", "SKILL.md"),
		filepath.Join(".codex", "skills", "pinepix", "SKILL.md"),
		filepath.Join(".claude", "skills", "pinepix", "SKILL.md"),
		filepath.Join(".agents", "skills", "pinepix", "references", "a.md"),
	} {
		if _, err := os.Stat(filepath.Join(homeDir, rel)); err != nil {
			t.Fatalf("expected installed skill file %s: %v", rel, err)
		}
	}
}

func TestUpgraderZipChecksumAndSafetyGuards(t *testing.T) {
	t.Run("checksum mismatch preserves existing binary", func(t *testing.T) {
		archiveName := "pinepix_0.7.0_windows_amd64.zip"
		archiveBytes := buildZipArchive(t, map[string][]byte{
			"pinepix.exe": []byte("new-exe"),
		})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/" + archiveName:
				_, _ = w.Write(archiveBytes)
			case "/checksums.txt":
				_, _ = w.Write([]byte(strings.Repeat("0", 64) + "  " + archiveName + "\n"))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		targetBin := filepath.Join(t.TempDir(), "pinepix.exe")
		if err := os.WriteFile(targetBin, []byte("original-exe"), 0o755); err != nil {
			t.Fatal(err)
		}
		u := &Upgrader{
			Current:      "0.6.2",
			Client:       srv.Client(),
			VerifyBinary: func(context.Context, string) error { return nil },
		}
		plan, err := u.ResolvePlan(context.Background(), UpgradeOptions{
			Version:      "v0.7.0",
			BaseURL:      srv.URL,
			TargetBinary: targetBin,
			GOOS:         "windows",
			GOARCH:       "amd64",
			NoSkills:     true,
		})
		if err != nil {
			t.Fatalf("ResolvePlan: %v", err)
		}
		if _, err := u.Execute(context.Background(), plan); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
			t.Fatalf("expected SHA-256 mismatch error, got %v", err)
		}
		got, _ := os.ReadFile(targetBin)
		if string(got) != "original-exe" {
			t.Fatalf("original binary must remain untouched, got %q", string(got))
		}
	})

	t.Run("zip extraction and path traversal rejection", func(t *testing.T) {
		badZip := buildZipArchive(t, map[string][]byte{
			"../escape.txt": []byte("nope"),
			"pinepix.exe":   []byte("exe"),
		})
		archiveName := "pinepix_0.7.0_windows_amd64.zip"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/" + archiveName:
				_, _ = w.Write(badZip)
			case "/checksums.txt":
				_, _ = w.Write([]byte(sha256Hex(badZip) + "  " + archiveName + "\n"))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		u := &Upgrader{
			Current:      "0.6.2",
			Client:       srv.Client(),
			VerifyBinary: func(context.Context, string) error { return nil },
		}
		plan, err := u.ResolvePlan(context.Background(), UpgradeOptions{
			Version:      "0.7.0",
			BaseURL:      srv.URL,
			TargetBinary: filepath.Join(t.TempDir(), "pinepix.exe"),
			GOOS:         "windows",
			GOARCH:       "amd64",
			NoSkills:     true,
		})
		if err != nil {
			t.Fatalf("ResolvePlan: %v", err)
		}
		if _, err := u.Execute(context.Background(), plan); err == nil || !strings.Contains(err.Error(), "unsafe archive entry") {
			t.Fatalf("expected traversal rejection, got %v", err)
		}
	})

	t.Run("smoke failure leaves existing binary intact", func(t *testing.T) {
		archiveName := fmt.Sprintf("pinepix_0.7.0_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
		if runtime.GOOS == "windows" {
			archiveName = fmt.Sprintf("pinepix_0.7.0_%s_%s.zip", runtime.GOOS, runtime.GOARCH)
		}
		var archiveBytes []byte
		if runtime.GOOS == "windows" {
			archiveBytes = buildZipArchive(t, map[string][]byte{"pinepix.exe": []byte("broken")})
		} else {
			archiveBytes = buildTarGzArchive(t, map[string][]byte{"pinepix": []byte("broken")})
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/" + archiveName:
				_, _ = w.Write(archiveBytes)
			case "/checksums.txt":
				_, _ = w.Write([]byte(sha256Hex(archiveBytes) + "  " + archiveName + "\n"))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		targetBin := filepath.Join(t.TempDir(), "pinepix")
		if err := os.WriteFile(targetBin, []byte("good-old-bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		u := &Upgrader{
			Current: "0.6.2",
			Client:  srv.Client(),
			VerifyBinary: func(context.Context, string) error {
				return errors.New("exit status 1")
			},
		}
		plan, err := u.ResolvePlan(context.Background(), UpgradeOptions{
			Version:      "0.7.0",
			BaseURL:      srv.URL,
			TargetBinary: targetBin,
			NoSkills:     true,
		})
		if err != nil {
			t.Fatalf("ResolvePlan: %v", err)
		}
		if _, err := u.Execute(context.Background(), plan); err == nil || !strings.Contains(err.Error(), "smoke check") {
			t.Fatalf("expected smoke check error, got %v", err)
		}
		got, _ := os.ReadFile(targetBin)
		if string(got) != "good-old-bin" {
			t.Fatalf("original binary must remain intact after smoke failure, got %q", string(got))
		}
	})

	t.Run("github source resolves latest tag", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/repos/pinepix-ai/pinepix-cli/releases/latest" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"tag_name": "v0.8.1"})
		}))
		defer srv.Close()

		u := &Upgrader{
			Current:      "0.6.2",
			Client:       srv.Client(),
			GitHubAPIURL: srv.URL,
			GitHubDLURL:  "https://github.com",
		}
		plan, err := u.ResolvePlan(context.Background(), UpgradeOptions{
			Source:       SourceGitHub,
			TargetBinary: filepath.Join(t.TempDir(), "pinepix"),
			GOOS:         "darwin",
			GOARCH:       "arm64",
		})
		if err != nil {
			t.Fatalf("ResolvePlan github: %v", err)
		}
		if plan.TargetVersion != "0.8.1" || !strings.Contains(plan.ArchiveURL, "/releases/download/v0.8.1/pinepix_0.8.1_darwin_arm64.tar.gz") {
			t.Fatalf("unexpected github plan: %+v", plan)
		}
	})
}

func TestCheckerObserveCheckNowAndMarkInstalled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("v0.6.5\n"))
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	c := &Checker{
		Current:   "0.6.2",
		URL:       srv.URL,
		StatePath: filepath.Join(t.TempDir(), "update-check.json"),
		Now:       func() time.Time { return now },
	}

	// Server advertises a newer version even before the periodic fetch.
	if got := c.ObserveLatest("0.6.4"); got != "0.6.4" {
		t.Fatalf("ObserveLatest expected 0.6.4, got %q", got)
	}
	if got := c.ObservedNewer(); got != "0.6.4" {
		t.Fatalf("ObservedNewer expected 0.6.4, got %q", got)
	}

	// CheckNow bypasses interval and picks up 0.6.5.
	latest, err := c.CheckNow(context.Background())
	if err != nil || latest != "0.6.5" {
		t.Fatalf("CheckNow got (%q, %v), want (0.6.5, nil)", latest, err)
	}

	// MarkInstalled clears update availability.
	c.MarkInstalled("0.6.5")
	if got := c.ObservedNewer(); got != "" {
		t.Fatalf("expected empty ObservedNewer after MarkInstalled, got %q", got)
	}
	if got := c.Check(context.Background()); got != (Result{}) {
		t.Fatalf("expected empty Check after MarkInstalled, got %+v", got)
	}
}

func TestArchiveExtractTotalSizeLimitAndRootBinaryRule(t *testing.T) {
	t.Run("tar.gz rejects archive exceeding total extracted byte budget", func(t *testing.T) {
		raw := buildTarGzArchive(t, map[string][]byte{
			"skills/pinepix/a.txt": bytes.Repeat([]byte("a"), 600),
			"skills/pinepix/b.txt": bytes.Repeat([]byte("b"), 600),
		})
		archivePath := filepath.Join(t.TempDir(), "release.tar.gz")
		if err := os.WriteFile(archivePath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		err := extractTarGzWithLimit(archivePath, t.TempDir(), 1024)
		if err == nil || !strings.Contains(err.Error(), "total size limit") {
			t.Fatalf("expected total size limit error, got %v", err)
		}
	})

	t.Run("zip rejects archive exceeding total extracted byte budget", func(t *testing.T) {
		raw := buildZipArchive(t, map[string][]byte{
			"skills/pinepix/a.txt": bytes.Repeat([]byte("a"), 600),
			"skills/pinepix/b.txt": bytes.Repeat([]byte("b"), 600),
		})
		archivePath := filepath.Join(t.TempDir(), "release.zip")
		if err := os.WriteFile(archivePath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		err := extractZipWithLimit(archivePath, t.TempDir(), 1024)
		if err == nil || !strings.Contains(err.Error(), "total size limit") {
			t.Fatalf("expected total size limit error, got %v", err)
		}
	})

	t.Run("only root binary gets elevated single-file limit", func(t *testing.T) {
		dest := t.TempDir()
		if !isRootBinary(dest, filepath.Join(dest, "pinepix")) {
			t.Fatal("expected root pinepix to be recognized as root binary")
		}
		if !isRootBinary(dest, filepath.Join(dest, "pinepix.exe")) {
			t.Fatal("expected root pinepix.exe to be recognized as root binary")
		}
		if isRootBinary(dest, filepath.Join(dest, "skills", "pinepix", "pinepix")) {
			t.Fatal("nested file named pinepix must not receive elevated binary limit")
		}
		if isRootBinary(dest, filepath.Join(dest, "sub", "pinepix.exe")) {
			t.Fatal("nested file named pinepix.exe must not receive elevated binary limit")
		}
	})
}

func TestSanitizeArchivePathRejectsVolumeAbsAndColon(t *testing.T) {
	dest := t.TempDir()
	badPaths := []string{
		`C:\Windows\System32\evil.dll`,
		`C:evil.txt`,
		`D:/foo/bar`,
		`skills/pinepix/file:stream`,
		`/etc/passwd`,
		`\Windows\win.ini`,
		`../escape.txt`,
		`skills/../../escape.txt`,
		"pinepix\x00.txt",
	}
	for _, raw := range badPaths {
		if got, err := sanitizeArchivePath(dest, raw); err == nil {
			t.Errorf("sanitizeArchivePath(%q) unexpectedly succeeded with %q", raw, got)
		}
	}

	goodPaths := []string{
		"pinepix",
		"./pinepix",
		"skills/pinepix/SKILL.md",
	}
	for _, raw := range goodPaths {
		got, err := sanitizeArchivePath(dest, raw)
		if err != nil || got == "" {
			t.Errorf("sanitizeArchivePath(%q) failed: got=%q err=%v", raw, got, err)
		}
	}
}

func TestResolvePlanRejectsNonHTTPSNonLoopbackSources(t *testing.T) {
	u := &Upgrader{
		Current:      "0.6.2",
		TargetBinary: filepath.Join(t.TempDir(), "pinepix"),
	}

	cases := []struct {
		name     string
		upgrader *Upgrader
		opts     UpgradeOptions
	}{
		{
			name:     "http CDN base URL",
			upgrader: u,
			opts:     UpgradeOptions{Version: "0.7.0", CDNBaseURL: "http://cdn.example.com/cli"},
		},
		{
			name:     "http base URL",
			upgrader: u,
			opts:     UpgradeOptions{Version: "0.7.0", BaseURL: "http://files.example.com/releases/v0.7.0"},
		},
		{
			name:     "file scheme base URL",
			upgrader: u,
			opts:     UpgradeOptions{Version: "0.7.0", BaseURL: "file:///tmp/release"},
		},
		{
			name: "http GitHub download URL",
			upgrader: &Upgrader{
				Current:      "0.6.2",
				GitHubDLURL:  "http://github.example.com",
				TargetBinary: filepath.Join(t.TempDir(), "pinepix"),
			},
			opts: UpgradeOptions{Version: "0.7.0", Source: SourceGitHub},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.upgrader.ResolvePlan(context.Background(), tc.opts); !errors.Is(err, ErrInvalidOption) {
				t.Fatalf("expected ErrInvalidOption, got %v", err)
			}
		})
	}

	// Loopback HTTP and remote HTTPS remain allowed.
	for _, allowed := range []string{
		"http://127.0.0.1:8080/cli",
		"http://localhost:8080/cli",
		"http://[::1]:8080/cli",
		"https://statics.pinepixai.com/cli",
	} {
		if err := validateDownloadURL(allowed, "test"); err != nil {
			t.Errorf("validateDownloadURL(%q) unexpectedly failed: %v", allowed, err)
		}
	}
}

func TestReplaceDirCopyRollbackAndPermissions(t *testing.T) {
	t.Run("failure during second rename rolls back original directory", func(t *testing.T) {
		root := t.TempDir()
		srcDir := filepath.Join(root, "src")
		dstDir := filepath.Join(root, "dst", "pinepix")
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "SKILL.md"), []byte("new-skill"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dstDir, "SKILL.md"), []byte("old-skill"), 0o644); err != nil {
			t.Fatal(err)
		}

		calls := 0
		err := replaceDirCopyWithRename(srcDir, dstDir, func(oldpath, newpath string) error {
			calls++
			if calls == 1 {
				// Allow backing up dstDir -> bakDir.
				return os.Rename(oldpath, newpath)
			}
			// Fail moving staged tmpDir -> dstDir.
			return errors.New("simulated rename failure")
		})
		if err == nil || !strings.Contains(err.Error(), "simulated rename failure") {
			t.Fatalf("expected simulated rename failure, got %v", err)
		}

		got, readErr := os.ReadFile(filepath.Join(dstDir, "SKILL.md"))
		if readErr != nil || string(got) != "old-skill" {
			t.Fatalf("original skill directory must be restored on failure: got=%q err=%v", string(got), readErr)
		}
		entries, err := os.ReadDir(filepath.Dir(dstDir))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "pinepix" {
			t.Fatalf("expected no leftover temp/bak dirs after rollback, got %v", entries)
		}
	})

	t.Run("successful replace sets 0755 permissions and cleans backup", func(t *testing.T) {
		root := t.TempDir()
		srcDir := filepath.Join(root, "src")
		dstDir := filepath.Join(root, "dst", "pinepix")
		if err := os.MkdirAll(srcDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(srcDir, "SKILL.md"), []byte("v2"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dstDir, "SKILL.md"), []byte("v1"), 0o644); err != nil {
			t.Fatal(err)
		}

		if err := replaceDirCopy(srcDir, dstDir); err != nil {
			t.Fatalf("replaceDirCopy failed: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(dstDir, "SKILL.md"))
		if err != nil || string(got) != "v2" {
			t.Fatalf("expected v2 content, got %q err=%v", string(got), err)
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(dstDir)
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); perm != 0o755 {
				t.Fatalf("expected dstDir mode 0755, got %#o", perm)
			}
		}
	})
}

func TestInstallBinaryWindowsStagingAndStaleCleanup(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "new.exe")
	dst := filepath.Join(dir, "pinepix.exe")
	if err := os.WriteFile(src, []byte("new-win-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old-win-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	staleLegacy := dst + ".old"
	staleRand := dst + ".old.99999.deadbeef"
	if err := os.WriteFile(staleLegacy, []byte("stale1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleRand, []byte("stale2"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stagedPath string
	u := &Upgrader{
		VerifyBinary: func(_ context.Context, binPath string) error {
			stagedPath = binPath
			return nil
		},
	}
	if err := u.installBinaryForOS(context.Background(), src, dst, "windows"); err != nil {
		t.Fatalf("installBinaryForOS windows: %v", err)
	}
	if !strings.HasSuffix(stagedPath, ".exe") {
		t.Fatalf("expected staged Windows binary to have .exe suffix, got %q", stagedPath)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "new-win-bin" {
		t.Fatalf("expected replaced binary, got %q err=%v", string(got), err)
	}
	for _, stale := range []string{staleLegacy, staleRand} {
		if _, err := os.Stat(stale); !os.IsNotExist(err) {
			t.Fatalf("expected stale backup %s to be cleaned up, stat err=%v", stale, err)
		}
	}
}

func TestResolveSkillTargetParentsReusesAuthHostDetectionCaseInsensitive(t *testing.T) {
	home := t.TempDir()
	u := &Upgrader{
		Getenv: func(k string) string {
			if k == "CODEBUDDY_HOST" {
				return "WorkBuddy-Desktop"
			}
			return ""
		},
	}
	parents := u.resolveSkillTargetParents(home)
	want := filepath.Join(home, ".workbuddy", "skills")
	found := false
	for _, p := range parents {
		if p == want {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected %q in resolved skill target parents %v", want, parents)
	}
}

func TestSafeDownloadClientBlocksNonHTTPSAndExcessiveRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/downgrade":
			http.Redirect(w, r, "http://insecure.example.com/payload", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/ok-redirect":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			_, _ = w.Write([]byte("v0.8.2\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u := &Upgrader{Client: srv.Client()}

	t.Run("downloadFile rejects redirect to non-loopback http", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "archive.tar.gz")
		_, err := u.downloadFile(context.Background(), srv.URL+"/downgrade", dst, 1024, time.Second)
		if !errors.Is(err, ErrInvalidOption) || !strings.Contains(err.Error(), "must use https://") {
			t.Fatalf("expected ErrInvalidOption https error, got %v", err)
		}
	})

	t.Run("fetchGitHubLatest rejects redirect to non-loopback http", func(t *testing.T) {
		_, err := fetchGitHubLatest(context.Background(), srv.Client(), srv.URL+"/downgrade")
		if !errors.Is(err, ErrInvalidOption) || !strings.Contains(err.Error(), "must use https://") {
			t.Fatalf("expected ErrInvalidOption https error, got %v", err)
		}
	})

	t.Run("fetchLatestText rejects redirect to non-loopback http", func(t *testing.T) {
		_, err := fetchLatestText(context.Background(), srv.Client(), srv.URL+"/downgrade", time.Second)
		if !errors.Is(err, ErrInvalidOption) || !strings.Contains(err.Error(), "must use https://") {
			t.Fatalf("expected ErrInvalidOption https error, got %v", err)
		}
	})

	t.Run("excessive redirects are stopped at limit", func(t *testing.T) {
		_, err := fetchLatestText(context.Background(), srv.Client(), srv.URL+"/loop", time.Second)
		if err == nil || !strings.Contains(err.Error(), "stopped after 10 redirects") {
			t.Fatalf("expected redirect limit error, got %v", err)
		}
	})

	t.Run("valid loopback redirect succeeds", func(t *testing.T) {
		got, err := fetchLatestText(context.Background(), srv.Client(), srv.URL+"/ok-redirect", time.Second)
		if err != nil || got != "0.8.2" {
			t.Fatalf("fetchLatestText ok-redirect = (%q, %v), want (0.8.2, nil)", got, err)
		}
	})
}
