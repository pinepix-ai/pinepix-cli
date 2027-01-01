package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

const (
	// defaultMaxLocalInputFileBytes bounds local text/JSON/SRT input files passed via --*-file flags.
	defaultMaxLocalInputFileBytes int64 = 4 << 20
	// defaultMaxWorkspaceJSONBytes bounds local synced canvas/drama JSON snapshot files.
	defaultMaxWorkspaceJSONBytes int64 = 16 << 20
)

func readBoundedFile(path string, maxBytes int64, errCode, label string) ([]byte, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, exitcode.InvalidArg(label + " path must not be empty")
	}
	if maxBytes <= 0 {
		maxBytes = defaultMaxLocalInputFileBytes
	}
	f, err := os.Open(trimmed)
	if err != nil {
		return nil, exitcode.Wrap(exitcode.InvalidArgs, errCode, fmt.Sprintf("failed reading %s %q", label, trimmed), err)
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, exitcode.Wrap(exitcode.InvalidArgs, errCode, fmt.Sprintf("failed reading %s %q", label, trimmed), err)
	}
	if int64(len(data)) > maxBytes {
		return nil, exitcode.InvalidArg(fmt.Sprintf("%s exceeds maximum allowed size (%d MiB)", label, maxBytes>>20))
	}
	return data, nil
}

func validateLimit(limit, minVal, maxVal int) error {
	if maxVal > 0 && (limit < minVal || limit > maxVal) {
		return exitcode.InvalidArg(fmt.Sprintf("--limit must be between %d and %d", minVal, maxVal))
	}
	if limit < minVal {
		return exitcode.InvalidArg(fmt.Sprintf("--limit must be >= %d", minVal))
	}
	return nil
}

func writeBytesFileAtomic(targetPath string, content []byte, perm os.FileMode) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pinepix-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func writeJSONAtomic(targetPath string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeBytesFileAtomic(targetPath, append(data, '\n'), 0o644)
}

// writeJSONWithArchive atomically writes pretty JSON to targetPath, archiving any existing file into sibling old/.
func (a *App) writeJSONWithArchive(targetPath string, value any) (string, error) {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", exitcode.Wrap(exitcode.GeneralError, "DIR_CREATE_ERROR", "failed creating directory", err)
	}
	var archivedPath string
	prev, err := os.ReadFile(targetPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", exitcode.Wrap(exitcode.GeneralError, "FILE_READ_ERROR", "failed reading existing snapshot before archive", err)
	}
	if err == nil {
		oldDir := filepath.Join(dir, "old")
		if mkErr := os.MkdirAll(oldDir, 0o755); mkErr != nil {
			return "", exitcode.Wrap(exitcode.GeneralError, "ARCHIVE_DIR_ERROR", "failed creating archive directory", mkErr)
		}
		stamp := a.clock().Now().UTC().Format("20060102-150405")
		base := filepath.Base(targetPath)
		archivedPath = filepath.Join(oldDir, stamp+"-"+base)
		if archErr := writeBytesFileAtomic(archivedPath, prev, 0o644); archErr != nil {
			return "", exitcode.Wrap(exitcode.GeneralError, "ARCHIVE_WRITE_ERROR", "failed archiving previous snapshot", archErr)
		}
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return "", exitcode.Wrap(exitcode.GeneralError, "JSON_ENCODE_ERROR", "failed encoding JSON", err)
	}
	if err := writeBytesFileAtomic(targetPath, append(data, '\n'), 0o644); err != nil {
		return "", exitcode.Wrap(exitcode.GeneralError, "FILE_WRITE_ERROR", "failed writing snapshot file", err)
	}
	return archivedPath, nil
}
