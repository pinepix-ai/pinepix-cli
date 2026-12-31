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
