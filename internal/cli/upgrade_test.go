package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/update"
)

func buildTestReleaseArchive(t *testing.T, ver string, binContent []byte) (string, []byte, string) {
	t.Helper()
	var (
		archiveName string
		buf         bytes.Buffer
	)
	if runtime.GOOS == "windows" {
		archiveName = fmt.Sprintf("pinepix_%s_%s_%s.zip", ver, runtime.GOOS, runtime.GOARCH)
		zw := zip.NewWriter(&buf)
		for name, content := range map[string][]byte{
			"pinepix.exe":             binContent,
			"skills/pinepix/SKILL.md": []byte("# Pine Pix " + ver + "\n"),
		} {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(content); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		archiveName = fmt.Sprintf("pinepix_%s_%s_%s.tar.gz", ver, runtime.GOOS, runtime.GOARCH)
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for name, content := range map[string][]byte{
			"pinepix":                 binContent,
			"skills/pinepix/SKILL.md": []byte("# Pine Pix " + ver + "\n"),
		} {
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
				t.Fatal(err)
			}
			if _, err := tw.Write(content); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	checksums := fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archiveName)
	return archiveName, raw, checksums
}

func TestUpgradeCommandCheckDryRunConfirmAndExecute(t *testing.T) {
	newBin := []byte("upgraded-binary-0.7.0")
	archiveName, archiveBytes, checksums := buildTestReleaseArchive(t, "0.7.0", newBin)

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

	app, out, errOut, _, clk := newTestApp(t, srv.URL)
	tmpDir := t.TempDir()
	targetBin := filepath.Join(tmpDir, "pinepix")
	if err := os.WriteFile(targetBin, []byte("old-binary-0.6.2"), 0o755); err != nil {
		t.Fatal(err)
	}
	homeDir := filepath.Join(tmpDir, "home")

	app.Updates = &update.Checker{
		Current:   "0.6.2",
		URL:       srv.URL + "/latest.txt",
		StatePath: filepath.Join(tmpDir, "update-check.json"),
		Now:       clk.Now,
	}
	app.Upgrader = &update.Upgrader{
		Current:      "0.6.2",
		Client:       srv.Client(),
		HomeDir:      homeDir,
		VerifyBinary: func(context.Context, string) error { return nil },
	}

	// 1. version --check performs live check without mutating files.
	out.Reset()
	if code := app.Execute(context.Background(), []string{"version", "--check"}); code != exitcode.OK {
		t.Fatalf("version --check failed: code=%d stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
	env := decodeEnvelope(t, out)
	data := env.Data.(map[string]any)
	if data["version"] != "0.6.2" || data["latestVersion"] != "0.7.0" || data["updateAvailable"] != true {
		t.Fatalf("unexpected version --check data: %+v", data)
	}

	// 2. upgrade --check reports update available cleanly.
	out.Reset()
	if code := app.Execute(context.Background(), []string{"upgrade", "--check", "--cdn-base-url", srv.URL}); code != exitcode.OK {
		t.Fatalf("upgrade --check failed: code=%d stdout=%s", code, out.String())
	}
	data = decodeEnvelope(t, out).Data.(map[string]any)
	if data["latestVersion"] != "0.7.0" || data["updateAvailable"] != true {
		t.Fatalf("unexpected upgrade --check data: %+v", data)
	}

	// 3. upgrade --dry-run returns full plan without requiring --yes.
	out.Reset()
	if code := app.Execute(context.Background(), []string{"upgrade", "--dry-run", "--cdn-base-url", srv.URL}); code != exitcode.OK {
		t.Fatalf("upgrade --dry-run failed: code=%d stdout=%s", code, out.String())
	}
	data = decodeEnvelope(t, out).Data.(map[string]any)
	if data["dryRun"] != true || data["targetVersion"] != "0.7.0" {
		t.Fatalf("unexpected dry-run data: %+v", data)
	}

	// 4. upgrade without --yes exits 10 (human confirmation required) and supplies nextAction.
	out.Reset()
	errOut.Reset()
	if code := app.Execute(context.Background(), []string{"upgrade", "--cdn-base-url", srv.URL}); code != exitcode.ConfirmationRequired {
		t.Fatalf("expected exit 10 without --yes, got %d stdout=%s", code, out.String())
	}
	env = decodeEnvelope(t, out)
	if env.OK || env.Error == nil || env.Error.Code != "UPGRADE_CONFIRMATION_REQUIRED" {
		t.Fatalf("unexpected confirmation envelope: %+v", env)
	}
	details := env.Error.Details.(map[string]any)
	if next, _ := details["nextAction"].(string); !strings.Contains(next, "pinepix upgrade") || !strings.Contains(next, "--yes") {
		t.Fatalf("expected runnable nextAction, got %+v", details)
	}

	// 5. upgrade --yes downloads, verifies, swaps binary, refreshes skills, and clears notice.
	app.Upgrader = &update.Upgrader{
		Current:      "0.6.2",
		Client:       srv.Client(),
		HomeDir:      homeDir,
		TargetBinary: targetBin,
		VerifyBinary: func(context.Context, string) error { return nil },
	}
	out.Reset()
	errOut.Reset()
	if code := app.Execute(context.Background(), []string{"upgrade", "--yes", "--cdn-base-url", srv.URL}); code != exitcode.OK {
		t.Fatalf("upgrade --yes failed: code=%d stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
	env = decodeEnvelope(t, out)
	if !env.OK {
		t.Fatalf("expected ok=true, got %+v", env)
	}
	if env.Meta != nil && env.Meta.Update != nil {
		t.Fatalf("upgrade command should not emit stale meta.update, got %+v", env.Meta.Update)
	}
	data = env.Data.(map[string]any)
	if data["upgraded"] != true || data["currentVersion"] != "0.7.0" || data["skillsUpdated"] != true {
		t.Fatalf("unexpected upgrade result: %+v", data)
	}
	gotBin, err := os.ReadFile(targetBin)
	if err != nil || !bytes.Equal(gotBin, newBin) {
		t.Fatalf("binary not swapped: got=%q err=%v", string(gotBin), err)
	}
	if _, err := os.Stat(filepath.Join(homeDir, ".agents", "skills", "pinepix", "SKILL.md")); err != nil {
		t.Fatalf("skills not refreshed: %v", err)
	}

	// Confirm that invalid --source / --version exits 2.
	out.Reset()
	if code := app.Execute(context.Background(), []string{"upgrade", "--source", "bogus"}); code != exitcode.InvalidArgs {
		t.Fatalf("invalid --source must exit 2, got %d", code)
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"upgrade", "--version", "../evil"}); code != exitcode.InvalidArgs {
		t.Fatalf("invalid --version must exit 2, got %d", code)
	}

	// 6. Now at target version (MarkInstalled already updated Checker), upgrade without --yes succeeds as a no-op.
	app.Upgrader.Current = "0.7.0"
	out.Reset()
	if code := app.Execute(context.Background(), []string{"upgrade", "--cdn-base-url", srv.URL}); code != exitcode.OK {
		t.Fatalf("already-latest upgrade should exit 0 without --yes, got %d stdout=%s", code, out.String())
	}
	data = decodeEnvelope(t, out).Data.(map[string]any)
	if data["alreadyLatest"] != true || data["upgraded"] != false {
		t.Fatalf("unexpected already-latest result: %+v", data)
	}
}

func TestMetaUpdateNoticeAndServerVersionHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.txt":
			_, _ = w.Write([]byte("v0.6.2\n"))
		case "/v1/open/briefing":
			w.Header().Set(api.HeaderCLILatest, "0.7.1")
			w.Header().Set(api.HeaderCLIMin, "0.4.0")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"minCliVersion":         "0.4.0",
					"recommendedCliVersion": "0.7.1",
				},
			})
		case "/v1/credits":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUpgradeRequired)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "CLI_UPGRADE_REQUIRED",
				"message": "CLI version 0.3.0 is below minimum 0.4.0",
				"data": map[string]any{
					"currentVersion":        "0.3.0",
					"minCliVersion":         "0.4.0",
					"recommendedCliVersion": "0.7.1",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	app, out, errOut, _, clk := newTestApp(t, srv.URL)
	app.Updates = &update.Checker{
		Current:   "0.6.2",
		URL:       srv.URL + "/latest.txt",
		StatePath: filepath.Join(t.TempDir(), "update-check.json"),
		Now:       clk.Now,
	}

	// Briefing receives X-Pinepix-Cli-Latest: 0.7.1 (newer than CDN 0.6.2) -> meta.update must advertise 0.7.1 immediately.
	out.Reset()
	if code := app.Execute(context.Background(), []string{"briefing"}); code != exitcode.OK {
		t.Fatalf("briefing failed: code=%d stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
	env := decodeEnvelope(t, out)
	if env.Meta == nil || env.Meta.Update == nil || env.Meta.Update.LatestVersion != "0.7.1" {
		t.Fatalf("expected meta.update for 0.7.1 from server header, got %+v", env.Meta)
	}
	if !strings.Contains(env.Meta.Update.UpgradeCommand, "pinepix upgrade --yes") {
		t.Fatalf("expected upgrade command in meta.update, got %+v", env.Meta.Update)
	}

	// Subsequent non-briefing command still carries meta.update within the 24h cache window.
	out.Reset()
	if code := app.Execute(context.Background(), []string{"version"}); code != exitcode.OK {
		t.Fatalf("version failed: code=%d stdout=%s", code, out.String())
	}
	env = decodeEnvelope(t, out)
	if env.Meta == nil || env.Meta.Update == nil || env.Meta.Update.LatestVersion != "0.7.1" {
		t.Fatalf("expected cached meta.update on non-briefing command, got %+v", env.Meta)
	}

	// HTTP 426 / CLI_UPGRADE_REQUIRED maps to exit 13 (PolicyBlocked).
	app.Getenv = func(k string) string {
		if k == "PINEPIX_API_KEY" {
			return "pk_test_key"
		}
		return ""
	}
	out.Reset()
	if code := app.Execute(context.Background(), []string{"credits", "summary"}); code != exitcode.PolicyBlocked {
		t.Fatalf("expected exit 13 for CLI_UPGRADE_REQUIRED, got %d stdout=%s", code, out.String())
	}
	env = decodeEnvelope(t, out)
	if env.Error == nil || env.Error.Code != "CLI_UPGRADE_REQUIRED" {
		t.Fatalf("unexpected error envelope: %+v", env.Error)
	}
}
