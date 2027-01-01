package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func (u *Upgrader) installBinary(ctx context.Context, srcPath, dstPath string) error {
	return u.installBinaryForOS(ctx, srcPath, dstPath, runtime.GOOS)
}

func (u *Upgrader) installBinaryForOS(ctx context.Context, srcPath, dstPath, goos string) error {
	dstDir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("prepare binary directory %s: %w", dstDir, err)
	}

	// Stage the replacement in the same directory so os.Rename is atomic across filesystems.
	// On Windows the staged binary keeps the .exe suffix so CreateProcess can run the smoke check.
	tmpPattern := ".pinepix-upgrade-*"
	if goos == "windows" {
		tmpPattern = ".pinepix-upgrade-*.exe"
	}
	tmpFile, err := os.CreateTemp(dstDir, tmpPattern)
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
	if goos != "windows" {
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

	if goos == "windows" {
		cleanupStaleWindowsBackups(dstPath)
		oldPath := fmt.Sprintf("%s.old.%d.%s", dstPath, os.Getpid(), randomHex(4))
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
		// Removing a currently executing binary fails on Windows; stale .old.* files are swept next upgrade.
		_ = os.Remove(oldPath)
		return nil
	}

	if err := os.Rename(tmpPath, dstPath); err != nil {
		return fmt.Errorf("atomically replace binary %s: %w", dstPath, err)
	}
	cleanupTmp = false
	return nil
}

func cleanupStaleWindowsBackups(dstPath string) {
	_ = os.Remove(dstPath + ".old")
	dir := filepath.Dir(dstPath)
	prefix := filepath.Base(dstPath) + ".old."
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), prefix) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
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
