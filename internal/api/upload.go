package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

// StageSourcesConcurrent stages multiple local files or URLs concurrently while preserving input order.
// On the first failure, sibling goroutines are cancelled immediately to avoid orphan staged assets.
func (c *Client) StageSourcesConcurrent(ctx context.Context, sources []string, dryRun bool, concurrency int) ([]*StagedAssetResult, *ResponseMeta, error) {
	if len(sources) == 0 {
		return nil, &ResponseMeta{}, nil
	}
	if concurrency <= 0 {
		concurrency = 4
	}
	if concurrency > len(sources) {
		concurrency = len(sources)
	}

	stageCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make([]*StagedAssetResult, len(sources))
	metas := make([]*ResponseMeta, len(sources))
	errs := make([]error, len(sources))

	var firstErrMu sync.Mutex
	var firstErr error
	var firstMeta *ResponseMeta

	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i, src := range sources {
		wg.Add(1)
		go func(idx int, s string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-stageCtx.Done():
				errs[idx] = stageCtx.Err()
				return
			}
			defer func() { <-sem }()
			if stageCtx.Err() != nil {
				errs[idx] = stageCtx.Err()
				return
			}
			res, meta, err := c.StageSource(stageCtx, s, dryRun)
			results[idx] = res
			metas[idx] = meta
			errs[idx] = err
			if err != nil {
				firstErrMu.Lock()
				if firstErr == nil {
					firstErr = err
					firstMeta = meta
					cancel()
				}
				firstErrMu.Unlock()
			}
		}(i, src)
	}
	wg.Wait()

	if firstErr != nil {
		return nil, firstMeta, firstErr
	}

	var lastMeta *ResponseMeta
	for i := range sources {
		if errs[i] != nil {
			return nil, metas[i], errs[i]
		}
		if metas[i] != nil && metas[i].RequestID != "" {
			lastMeta = metas[i]
		}
	}
	if lastMeta == nil {
		lastMeta = &ResponseMeta{}
	}
	return results, lastMeta, nil
}

// StageSource stages either a remote HTTP(S) URL (fetched locally into a temp file then two-step uploaded)
// or a local file via the two-step staging API.
func (c *Client) StageSource(ctx context.Context, source string, dryRun bool) (*StagedAssetResult, *ResponseMeta, error) {
	trimmed := strings.TrimSpace(source)
	if trimmed == "" {
		return nil, nil, exitcode.InvalidArg("source path or URL must not be empty")
	}

	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		if dryRun {
			return &StagedAssetResult{
				StagingID: "dry-run-staging",
				AssetID:   "dry-run-staging",
				Source:    trimmed,
			}, &ResponseMeta{}, nil
		}
		tmpFile, cleanup, err := c.fetchURLToTempFile(ctx, trimmed)
		if err != nil {
			return nil, nil, err
		}
		defer cleanup()
		res, meta, err := c.stageLocalFile(ctx, tmpFile, false)
		if err != nil {
			return nil, meta, err
		}
		res.Source = trimmed
		return res, meta, nil
	}

	return c.stageLocalFile(ctx, trimmed, dryRun)
}

// sanitizeURL strips query parameters, fragments, and userinfo from rawURL so signed URLs or embedded credentials
// never leak into error messages, stdout JSON, or stderr logs.
func sanitizeURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err == nil && (u.Scheme != "" || u.Host != "") {
		clean := url.URL{
			Scheme: u.Scheme,
			Host:   u.Host,
			Path:   u.Path,
		}
		return clean.String()
	}
	// Best-effort fallback for malformed URLs: strip query/fragment and any userinfo before the host.
	s := trimmed
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	if schemeIdx := strings.Index(s, "://"); schemeIdx >= 0 {
		rest := s[schemeIdx+3:]
		slashIdx := strings.IndexByte(rest, '/')
		authority := rest
		pathPart := ""
		if slashIdx >= 0 {
			authority = rest[:slashIdx]
			pathPart = rest[slashIdx:]
		}
		if atIdx := strings.LastIndexByte(authority, '@'); atIdx >= 0 {
			s = s[:schemeIdx+3] + authority[atIdx+1:] + pathPart
		}
	}
	return s
}

// sanitizeNetError redacts query strings and userinfo from any wrapped *url.Error.
func sanitizeNetError(err error) error {
	if err == nil {
		return nil
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		sanitized := *urlErr
		sanitized.URL = sanitizeURL(urlErr.URL)
		sanitized.Err = sanitizeNetError(urlErr.Err)
		return &sanitized
	}
	return err
}

func (c *Client) maxRemoteFetchBytes() int64 {
	if c.MaxRemoteFetchBytes > 0 {
		return c.MaxRemoteFetchBytes
	}
	return DefaultMaxRemoteFetchBytes
}

func (c *Client) fetchURLToTempFile(ctx context.Context, rawURL string) (string, func(), error) {
	safeURL := sanitizeURL(rawURL)
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", nil, exitcode.InvalidArg(fmt.Sprintf("invalid media URL %q", safeURL))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", nil, exitcode.Wrap(exitcode.InvalidArgs, "INVALID_URL", "failed creating URL fetch request", sanitizeNetError(err))
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	dlClient := c.effectiveUploadClient()
	resp, err := dlClient.Do(req)
	if err != nil {
		if isTransportTimeoutOrCancel(ctx, err) {
			return "", nil, mapTransportError(ctx, err, "URL_FETCH_FAILED", fmt.Sprintf("failed downloading %q", safeURL))
		}
		safeErr := sanitizeNetError(err)
		return "", nil, exitcode.Wrap(exitcode.GeneralError, "URL_FETCH_FAILED", fmt.Sprintf("failed downloading %q: %v", safeURL, safeErr), safeErr)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil, exitcode.New(exitcode.GeneralError, "URL_FETCH_HTTP_ERROR", fmt.Sprintf("fetching %q returned HTTP %d", safeURL, resp.StatusCode))
	}
	maxBytes := c.maxRemoteFetchBytes()
	if resp.ContentLength > maxBytes {
		return "", nil, exitcode.New(exitcode.InvalidArgs, "URL_FETCH_TOO_LARGE",
			fmt.Sprintf("remote URL %q (%d bytes) exceeds maximum allowed staging size (%d bytes)", safeURL, resp.ContentLength, maxBytes))
	}

	baseName := path.Base(u.Path)
	if baseName == "" || baseName == "/" || baseName == "." {
		baseName = "remote-media"
	}
	if filepath.Ext(baseName) == "" {
		if ct := strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]); ct != "" {
			if exts, _ := mime.ExtensionsByType(ct); len(exts) > 0 {
				baseName += exts[0]
			}
		}
	}
	tmpDir, err := os.MkdirTemp("", "pinepix-url-stage-*")
	if err != nil {
		return "", nil, exitcode.Wrap(exitcode.GeneralError, "TEMP_DIR_ERROR", "failed creating temp staging directory", err)
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	dstPath := filepath.Join(tmpDir, filepath.Base(baseName))
	f, err := os.Create(dstPath)
	if err != nil {
		cleanup()
		return "", nil, exitcode.Wrap(exitcode.GeneralError, "TEMP_FILE_ERROR", "failed creating temp staging file", err)
	}
	written, err := io.Copy(f, io.LimitReader(resp.Body, maxBytes+1))
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		cleanup()
		if err != nil && isTransportTimeoutOrCancel(ctx, err) {
			return "", nil, mapTransportError(ctx, err, "URL_FETCH_STREAM_ERROR", "failed saving fetched media URL")
		}
		if err == nil {
			err = closeErr
		}
		return "", nil, exitcode.Wrap(exitcode.GeneralError, "URL_FETCH_STREAM_ERROR", "failed saving fetched media URL", err)
	}
	if written > maxBytes {
		cleanup()
		return "", nil, exitcode.New(exitcode.InvalidArgs, "URL_FETCH_TOO_LARGE",
			fmt.Sprintf("remote URL %q exceeded maximum allowed staging size (%d bytes)", safeURL, maxBytes))
	}
	if written <= 0 {
		cleanup()
		return "", nil, exitcode.InvalidArg(fmt.Sprintf("remote URL %q returned empty body (0 bytes)", safeURL))
	}
	return dstPath, cleanup, nil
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
	kind, err := inferAssetKind(contentType)
	if err != nil {
		return nil, nil, err
	}

	if dryRun {
		return &StagedAssetResult{
			StagingID:   "dry-run-staging",
			AssetID:     "dry-run-staging",
			Kind:        kind,
			Source:      filePath,
			MimeType:    contentType,
			ContentType: contentType,
			SizeBytes:   info.Size(),
			SHA256:      digest,
		}, &ResponseMeta{}, nil
	}

	fileName := filepath.Base(filePath)
	var ticket StageAssetTicket
	stageMeta, err := c.DoJSON(ctx, http.MethodPost, "/v1/open/assets/stage", StageAssetRequest{
		Kind:     kind,
		FileName: fileName,
		MimeType: contentType,
		ByteSize: info.Size(),
	}, &ticket, nil)
	if err != nil {
		return nil, stageMeta, err
	}
	if ticket.MaxBytes > 0 && info.Size() > ticket.MaxBytes {
		return nil, stageMeta, exitcode.InvalidArg(fmt.Sprintf("file %q (%d bytes) exceeds server maxBytes limit (%d bytes)", filePath, info.Size(), ticket.MaxBytes))
	}

	if ticket.UploadURL != "" {
		if err := c.uploadPresigned(ctx, filePath, info.Size(), contentType, ticket); err != nil {
			return nil, stageMeta, err
		}
	}

	if ticket.StorageKey == "" {
		// Backward-compatible fallback when a server directly returned stagingId without confirm step.
		id := ticket.StagingID
		return &StagedAssetResult{
			StagingID:   id,
			AssetID:     id,
			Kind:        kind,
			Source:      filePath,
			MimeType:    contentType,
			ContentType: contentType,
			SizeBytes:   info.Size(),
			SHA256:      digest,
			AssetURL:    ticket.AssetURL,
			Metadata:    ticket.Metadata,
		}, stageMeta, nil
	}

	var asset AssetView
	confirmMeta, err := c.DoJSON(ctx, http.MethodPost, "/v1/open/assets/stage/confirm", StageAssetConfirmRequest{
		Kind:       kind,
		StorageKey: ticket.StorageKey,
		MimeType:   contentType,
		ByteSize:   info.Size(),
		SHA256:     digest,
		Title:      fileName,
	}, &asset, nil)
	if err != nil {
		return nil, confirmMeta, err
	}

	resMeta := confirmMeta
	if resMeta == nil || resMeta.RequestID == "" {
		resMeta = stageMeta
	}
	mimeType := asset.MimeType
	if mimeType == "" {
		mimeType = contentType
	}
	assetURL := asset.URL
	if assetURL == "" {
		assetURL = ticket.AssetURL
	}

	return &StagedAssetResult{
		StagingID:   asset.ID,
		AssetID:     asset.ID,
		Kind:        kind,
		StorageKey:  ticket.StorageKey,
		Source:      filePath,
		MimeType:    mimeType,
		ContentType: mimeType,
		SizeBytes:   info.Size(),
		SHA256:      digest,
		AssetURL:    assetURL,
		Width:       asset.Width,
		Height:      asset.Height,
		DurationMs:  asset.DurationMs,
		Metadata:    ticket.Metadata,
	}, resMeta, nil
}

func inferAssetKind(mimeType string) (string, error) {
	lower := strings.ToLower(strings.TrimSpace(mimeType))
	switch {
	case strings.HasPrefix(lower, "image/"):
		return "IMAGE", nil
	case strings.HasPrefix(lower, "video/"):
		return "VIDEO", nil
	case strings.HasPrefix(lower, "audio/"):
		return "AUDIO", nil
	default:
		return "", exitcode.InvalidArg(fmt.Sprintf("unsupported media MIME type %q (expected image/*, video/*, or audio/*)", mimeType))
	}
}

func (c *Client) uploadPresigned(ctx context.Context, filePath string, size int64, contentType string, ticket StageAssetTicket) error {
	f, err := os.Open(filePath)
	if err != nil {
		return exitcode.Wrap(exitcode.GeneralError, "FILE_OPEN_ERROR", "failed opening file for upload", err)
	}
	defer func() { _ = f.Close() }()

	method := strings.ToUpper(strings.TrimSpace(ticket.Method))
	if method == "" {
		method = http.MethodPut
	}

	req, err := http.NewRequestWithContext(ctx, method, ticket.UploadURL, f)
	if err != nil {
		return exitcode.Wrap(exitcode.GeneralError, "UPLOAD_REQUEST_ERROR", "failed creating presigned upload request", sanitizeNetError(err))
	}
	req.ContentLength = size
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	// Use a clean request without PinePix Authorization; only apply presigned headers returned by ticket.
	for k, v := range ticket.Headers {
		if strings.EqualFold(k, "Host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}

	uploadClient := c.effectiveUploadClient()

	resp, err := uploadClient.Do(req)
	if err != nil {
		if isTransportTimeoutOrCancel(ctx, err) {
			return mapTransportError(ctx, err, "UPLOAD_FAILED", "presigned upload failed")
		}
		safeErr := sanitizeNetError(err)
		return exitcode.Wrap(exitcode.GeneralError, "UPLOAD_FAILED", fmt.Sprintf("presigned upload failed: %v", safeErr), safeErr)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return exitcode.New(exitcode.GeneralError, "UPLOAD_HTTP_ERROR", fmt.Sprintf("presigned upload returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet))))
	}
	return nil
}

// DownloadToFile downloads a remote artifact to destPath atomically and verifies non-empty content.
func (c *Client) DownloadToFile(ctx context.Context, downloadURL, destPath string, sendAuth bool) (*DownloadResult, error) {
	if strings.TrimSpace(destPath) == "" {
		return nil, exitcode.InvalidArg("destination path is required")
	}
	return c.downloadAtomic(ctx, downloadURL, filepath.Dir(destPath), func(string) (string, error) {
		return destPath, nil
	}, sendAuth)
}

// DownloadToDir downloads a remote artifact into outDir atomically, resolving the file name from the
// response Content-Type header before finalizing the file.
func (c *Client) DownloadToDir(
	ctx context.Context,
	downloadURL, outDir string,
	nameForContentType func(contentType string) string,
	sendAuth bool,
) (*DownloadResult, error) {
	if strings.TrimSpace(outDir) == "" {
		return nil, exitcode.InvalidArg("destination directory is required")
	}
	if nameForContentType == nil {
		return nil, exitcode.InvalidArg("download filename resolver is required")
	}
	return c.downloadAtomic(ctx, downloadURL, outDir, func(contentType string) (string, error) {
		name := strings.TrimSpace(nameForContentType(contentType))
		if name == "" {
			return "", exitcode.InvalidArg("resolved download filename is empty")
		}
		return filepath.Join(outDir, name), nil
	}, sendAuth)
}

func (c *Client) downloadAtomic(
	ctx context.Context,
	downloadURL, dir string,
	resolveDest func(contentType string) (string, error),
	sendAuth bool,
) (*DownloadResult, error) {
	if strings.TrimSpace(downloadURL) == "" {
		return nil, exitcode.InvalidArg("download URL is empty")
	}

	var token string
	if sendAuth && c.AuthProvider != nil {
		var err error
		token, err = c.AuthProvider(ctx)
		if err != nil {
			return nil, err
		}
	}

	dlClient := c.effectiveUploadClient()
	doDownload := func(bearer string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
		if err != nil {
			return nil, exitcode.Wrap(exitcode.GeneralError, "DOWNLOAD_REQUEST_ERROR", "failed creating download request", sanitizeNetError(err))
		}
		if c.UserAgent != "" {
			req.Header.Set("User-Agent", c.UserAgent)
		}
		if sendAuth && bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp, err := dlClient.Do(req)
		if err != nil {
			if isTransportTimeoutOrCancel(ctx, err) {
				return nil, mapTransportError(ctx, err, "DOWNLOAD_FAILED", "download failed")
			}
			safeErr := sanitizeNetError(err)
			return nil, exitcode.Wrap(exitcode.GeneralError, "DOWNLOAD_FAILED", fmt.Sprintf("download failed: %v", safeErr), safeErr)
		}
		return resp, nil
	}

	resp, err := doDownload(token)
	if err != nil {
		return nil, err
	}

	// Refresh OAuth token once and retry when an authenticated same-origin download receives HTTP 401.
	if resp.StatusCode == http.StatusUnauthorized && sendAuth && c.OnUnauthorized != nil {
		_ = resp.Body.Close()
		refreshCtx := ctx
		if token != "" {
			refreshCtx = context.WithValue(ctx, failedTokenContextKey{}, token)
		}
		newToken, refreshed, refreshErr := c.OnUnauthorized(refreshCtx)
		if refreshErr != nil {
			return nil, refreshErr
		}
		if !refreshed || newToken == "" {
			return nil, exitcode.AuthError("AUTH_REQUIRED", fmt.Sprintf("download %q returned HTTP %d", sanitizeURL(downloadURL), http.StatusUnauthorized))
		}
		resp, err = doDownload(newToken)
		if err != nil {
			return nil, err
		}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusUnauthorized && sendAuth {
		return nil, exitcode.AuthError("AUTH_REQUIRED", fmt.Sprintf("download %q returned HTTP %d", sanitizeURL(downloadURL), resp.StatusCode))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, exitcode.New(exitcode.GeneralError, "DOWNLOAD_HTTP_ERROR", fmt.Sprintf("download %q returned HTTP %d", sanitizeURL(downloadURL), resp.StatusCode))
	}

	contentType := resp.Header.Get("Content-Type")
	destPath, err := resolveDest(contentType)
	if err != nil {
		return nil, err
	}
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
		if isTransportTimeoutOrCancel(ctx, err) {
			return nil, mapTransportError(ctx, err, "DOWNLOAD_STREAM_ERROR", "failed streaming download to disk")
		}
		return nil, exitcode.Wrap(exitcode.GeneralError, "DOWNLOAD_STREAM_ERROR", "failed streaming download to disk", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return nil, exitcode.Wrap(exitcode.GeneralError, "FILE_CHMOD_ERROR", "failed setting permissions on downloaded file", err)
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
		ContentType:  contentType,
	}, nil
}

func inspectLocalFile(filePath string) (string, string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = f.Close() }()

	head := make([]byte, 512)
	n, err := f.Read(head)
	if err != nil && !errors.Is(err, io.EOF) {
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
	case ".mkv":
		return "video/x-matroska"
	case ".mp3":
		return "audio/mpeg"
	case ".wav":
		return "audio/wav"
	case ".m4a":
		return "audio/mp4"
	case ".aac":
		return "audio/aac"
	case ".flac":
		return "audio/flac"
	case ".ogg":
		return "audio/ogg"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".avif":
		return "image/avif"
	}
	if byExt := mime.TypeByExtension(ext); byExt != "" {
		return byExt
	}
	if len(head) > 0 {
		return http.DetectContentType(head)
	}
	return "application/octet-stream"
}
