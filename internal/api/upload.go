package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

// StageSource stages either a remote URL or a local file via /v1/open/assets/stage.
func (c *Client) StageSource(ctx context.Context, source string, dryRun bool) (*StagedAssetResult, *ResponseMeta, error) {
	trimmed := strings.TrimSpace(source)
	if trimmed == "" {
		return nil, nil, exitcode.InvalidArg("source path or URL must not be empty")
	}

	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		if dryRun {
			return &StagedAssetResult{
				StagingID: "dry-run-staging",
				Source:    trimmed,
			}, &ResponseMeta{}, nil
		}
		var ticket StageAssetTicket
		meta, err := c.DoJSON(ctx, http.MethodPost, "/v1/open/assets/stage", StageAssetRequest{
			SourceURL: trimmed,
		}, &ticket, nil)
		if err != nil {
			return nil, meta, err
		}
		return &StagedAssetResult{
			StagingID:   ticket.StagingID,
			Source:      trimmed,
			ContentType: ticket.ContentType,
			AssetURL:    ticket.AssetURL,
			Metadata:    ticket.Metadata,
		}, meta, nil
	}

	return c.stageLocalFile(ctx, trimmed, dryRun)
}

func (c *Client) stageLocalFile(ctx context.Context, filePath string, dryRun bool) (*StagedAssetResult, *ResponseMeta, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, nil, exitcode.Wrap(exitcode.InvalidArgs, "FILE_NOT_FOUND", fmt.Sprintf("cannot access %q: %v", filePath, err), err)
	}
	if info.IsDir() {
		return nil, nil, exitcode.InvalidArg(fmt.Sprintf("%q is a directory, expected a media file", filePath))
	}
	if info.Size() == 0 {
		return nil, nil, exitcode.InvalidArg(fmt.Sprintf("%q is empty (0 bytes)", filePath))
	}

	contentType, digest, err := inspectLocalFile(filePath)
	if err != nil {
		return nil, nil, exitcode.Wrap(exitcode.GeneralError, "FILE_READ_ERROR", fmt.Sprintf("failed reading %q", filePath), err)
	}

	if dryRun {
		return &StagedAssetResult{
			StagingID:   "dry-run-staging",
			Source:      filePath,
			ContentType: contentType,
			SizeBytes:   info.Size(),
			SHA256:      digest,
		}, &ResponseMeta{}, nil
	}

	var ticket StageAssetTicket
	meta, err := c.DoJSON(ctx, http.MethodPost, "/v1/open/assets/stage", StageAssetRequest{
		Filename:    filepath.Base(filePath),
		ContentType: contentType,
		SizeBytes:   info.Size(),
		SHA256:      digest,
	}, &ticket, nil)
	if err != nil {
		return nil, meta, err
	}

	if ticket.UploadURL != "" {
		if err := c.uploadPresigned(ctx, filePath, info.Size(), contentType, ticket); err != nil {
			return nil, meta, err
		}
	}

	return &StagedAssetResult{
		StagingID:   ticket.StagingID,
		Source:      filePath,
		ContentType: contentType,
		SizeBytes:   info.Size(),
		SHA256:      digest,
		AssetURL:    ticket.AssetURL,
		Metadata:    ticket.Metadata,
	}, meta, nil
}

func (c *Client) uploadPresigned(ctx context.Context, filePath string, size int64, contentType string, ticket StageAssetTicket) error {
	f, err := os.Open(filePath)
	if err != nil {
		return exitcode.Wrap(exitcode.GeneralError, "FILE_OPEN_ERROR", "failed opening file for upload", err)
	}
	defer f.Close()

	method := strings.ToUpper(strings.TrimSpace(ticket.Method))
	if method == "" {
		method = http.MethodPut
	}

	req, err := http.NewRequestWithContext(ctx, method, ticket.UploadURL, f)
	if err != nil {
		return exitcode.Wrap(exitcode.GeneralError, "UPLOAD_REQUEST_ERROR", "failed creating presigned upload request", err)
	}
	req.ContentLength = size
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	// Never forward PinePix Authorization headers to third-party object storage.
	for k, v := range ticket.Headers {
		if strings.EqualFold(k, "Authorization") && !strings.Contains(strings.ToLower(ticket.UploadURL), "cos") {
			continue
		}
		req.Header.Set(k, v)
	}

	uploadClient := c.UploadClient
	if uploadClient == nil {
		uploadClient = c.HTTPClient
	}
	if uploadClient == nil {
		uploadClient = http.DefaultClient
	}

	resp, err := uploadClient.Do(req)
	if err != nil {
		return exitcode.Wrap(exitcode.GeneralError, "UPLOAD_FAILED", fmt.Sprintf("presigned upload failed: %v", err), err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return exitcode.New(exitcode.GeneralError, "UPLOAD_HTTP_ERROR", fmt.Sprintf("presigned upload returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet))))
	}
	return nil
}

// DownloadToFile downloads a remote artifact to destPath atomically and verifies non-empty content.
func (c *Client) DownloadToFile(ctx context.Context, downloadURL, destPath string, sendAuth bool) (*DownloadResult, error) {
	if strings.TrimSpace(downloadURL) == "" {
		return nil, exitcode.InvalidArg("download URL is empty")
	}
	if strings.TrimSpace(destPath) == "" {
		return nil, exitcode.InvalidArg("destination path is required")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, exitcode.Wrap(exitcode.GeneralError, "DOWNLOAD_REQUEST_ERROR", "failed creating download request", err)
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	if sendAuth && c.AuthProvider != nil {
		token, err := c.AuthProvider(ctx)
		if err != nil {
			return nil, err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}

	dlClient := c.UploadClient
	if dlClient == nil {
		dlClient = c.HTTPClient
	}
	if dlClient == nil {
		dlClient = http.DefaultClient
	}

	resp, err := dlClient.Do(req)
	if err != nil {
		return nil, exitcode.Wrap(exitcode.GeneralError, "DOWNLOAD_FAILED", fmt.Sprintf("download failed: %v", err), err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, exitcode.New(exitcode.GeneralError, "DOWNLOAD_HTTP_ERROR", fmt.Sprintf("download returned HTTP %d", resp.StatusCode))
	}

	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, exitcode.Wrap(exitcode.GeneralError, "DIR_CREATE_ERROR", fmt.Sprintf("failed creating directory %q", dir), err)
	}

	tmp, err := os.CreateTemp(dir, ".pinepix-dl-*.tmp")
	if err != nil {
		return nil, exitcode.Wrap(exitcode.GeneralError, "TEMP_FILE_ERROR", "failed creating temp download file", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, hasher), resp.Body)
	if err != nil {
		_ = tmp.Close()
		return nil, exitcode.Wrap(exitcode.GeneralError, "DOWNLOAD_STREAM_ERROR", "failed streaming download to disk", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, exitcode.Wrap(exitcode.GeneralError, "FILE_CLOSE_ERROR", "failed closing downloaded file", err)
	}
	if written <= 0 {
		return nil, exitcode.New(exitcode.GeneralError, "EMPTY_DOWNLOAD", "downloaded artifact is empty (0 bytes)")
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return nil, exitcode.Wrap(exitcode.GeneralError, "FILE_RENAME_ERROR", "failed finalizing downloaded file", err)
	}
	cleanup = false

	return &DownloadResult{
		Path:         destPath,
		BytesWritten: written,
		SHA256:       hex.EncodeToString(hasher.Sum(nil)),
		ContentType:  resp.Header.Get("Content-Type"),
	}, nil
}

func inspectLocalFile(filePath string) (string, string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", "", err
	}
	defer f.Close()

	head := make([]byte, 512)
	n, err := f.Read(head)
	if err != nil && err != io.EOF {
		return "", "", err
	}

	hasher := sha256.New()
	if n > 0 {
		_, _ = hasher.Write(head[:n])
	}
	if _, err := io.Copy(hasher, f); err != nil {
		return "", "", err
	}

	ct := detectContentType(filePath, head[:n])
	return ct, hex.EncodeToString(hasher.Sum(nil)), nil
}

func detectContentType(filePath string, head []byte) string {
	ext := strings.ToLower(filepath.Ext(filePath))
	switch ext {
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".mov":
		return "video/quicktime"
	case ".webm":
		return "video/webm"
	case ".mp3":
		return "audio/mpeg"
	case ".wav":
		return "audio/wav"
	case ".m4a":
		return "audio/mp4"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	}
	if byExt := mime.TypeByExtension(ext); byExt != "" {
		return byExt
	}
	if len(head) > 0 {
		return http.DetectContentType(head)
	}
	return "application/octet-stream"
}
