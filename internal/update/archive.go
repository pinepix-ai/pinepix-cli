package update

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

func sanitizeArchivePath(destDir, rawName string) (string, error) {
	if strings.Contains(rawName, "\x00") || strings.Contains(rawName, ":") ||
		filepath.VolumeName(rawName) != "" || filepath.IsAbs(rawName) {
		return "", fmt.Errorf("unsafe archive entry path %q", rawName)
	}
	normalized := strings.ReplaceAll(rawName, "\\", "/")
	if strings.HasPrefix(normalized, "/") {
		return "", fmt.Errorf("unsafe archive entry path %q", rawName)
	}
	cleaned := path.Clean(normalized)
	cleaned = strings.TrimPrefix(cleaned, "./")
	if cleaned == "." || cleaned == "" {
		return "", nil
	}
	if filepath.VolumeName(cleaned) != "" || filepath.IsAbs(cleaned) ||
		strings.HasPrefix(cleaned, "/") || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("unsafe archive entry path %q", rawName)
	}
	target := filepath.Join(destDir, filepath.FromSlash(cleaned))
	rel, err := filepath.Rel(destDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("archive entry %q escapes extraction root", rawName)
	}
	return target, nil
}

func isRootBinary(destDir, target string) bool {
	if filepath.Dir(target) != filepath.Clean(destDir) {
		return false
	}
	base := filepath.Base(target)
	return base == "pinepix" || base == "pinepix.exe"
}

func extractTarGz(archivePath, destDir string) error {
	return extractTarGzWithLimit(archivePath, destDir, maxTotalExtractBytes)
}

func extractTarGzWithLimit(archivePath, destDir string, totalLimit int64) error {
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
	var totalWritten int64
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
			fileLimit := int64(maxSkillFileSize)
			if isRootBinary(destDir, target) {
				fileLimit = maxArchiveBytes
			}
			written, err := writeExtractedFile(target, tr, fileLimit, totalLimit-totalWritten, totalLimit, hdr.FileInfo().Mode().Perm())
			if err != nil {
				return err
			}
			totalWritten += written
		default:
			return fmt.Errorf("unsupported tar entry type %d for %q", hdr.Typeflag, hdr.Name)
		}
	}
	return nil
}

func extractZip(archivePath, destDir string) error {
	return extractZipWithLimit(archivePath, destDir, maxTotalExtractBytes)
}

func extractZipWithLimit(archivePath, destDir string, totalLimit int64) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()

	if len(zr.File) > maxArchiveFiles {
		return fmt.Errorf("archive contains too many entries (>%d)", maxArchiveFiles)
	}
	var totalWritten int64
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
		fileLimit := int64(maxSkillFileSize)
		if isRootBinary(destDir, target) {
			fileLimit = maxArchiveBytes
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		written, writeErr := writeExtractedFile(target, rc, fileLimit, totalLimit-totalWritten, totalLimit, zf.Mode().Perm())
		_ = rc.Close()
		if writeErr != nil {
			return writeErr
		}
		totalWritten += written
	}
	return nil
}

func writeExtractedFile(target string, r io.Reader, fileLimit, remainingTotal, totalLimit int64, perm os.FileMode) (int64, error) {
	if remainingTotal < 0 {
		return 0, fmt.Errorf("extracted archive exceeds total size limit (%d bytes)", totalLimit)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, err
	}
	if perm == 0 {
		perm = 0o644
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return 0, err
	}

	readLimit := fileLimit
	boundedByTotal := false
	if remainingTotal <= readLimit {
		readLimit = remainingTotal
		boundedByTotal = true
	}

	n, copyErr := io.Copy(out, io.LimitReader(r, readLimit+1))
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(target)
		return 0, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(target)
		return 0, closeErr
	}
	if n > readLimit {
		_ = os.Remove(target)
		if boundedByTotal {
			return 0, fmt.Errorf("extracted archive exceeds total size limit (%d bytes)", totalLimit)
		}
		return 0, fmt.Errorf("extracted file %s exceeds limit (%d bytes)", filepath.Base(target), fileLimit)
	}
	return n, nil
}
