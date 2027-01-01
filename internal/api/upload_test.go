package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestInferAssetKindAndDetectContentType(t *testing.T) {
	if kind, err := inferAssetKind("IMAGE/PNG"); err != nil || kind != "IMAGE" {
		t.Fatalf("image kind: %q %v", kind, err)
	}
	if kind, err := inferAssetKind(" video/mp4 "); err != nil || kind != "VIDEO" {
		t.Fatalf("video kind: %q %v", kind, err)
	}
	if kind, err := inferAssetKind("audio/wav"); err != nil || kind != "AUDIO" {
		t.Fatalf("audio kind: %q %v", kind, err)
	}
	if _, err := inferAssetKind("application/pdf"); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("unsupported mime must exit 2, got %v", err)
	}

	if got := detectContentType("clip.MP4", nil); got != "video/mp4" {
		t.Fatalf("mp4 ext: %q", got)
	}
	if got := detectContentType("photo.JPEG", nil); got != "image/jpeg" {
		t.Fatalf("jpeg ext: %q", got)
	}
	if got := detectContentType("unknown", []byte("%PDF-1.4")); got != "application/pdf" {
		t.Fatalf("magic fallback: %q", got)
	}
	if got := detectContentType("noext", nil); got != "application/octet-stream" {
		t.Fatalf("empty head fallback: %q", got)
	}
}

func TestStageSourceLocalBoundariesAndDryRun(t *testing.T) {
	c := NewClient("http://example.invalid")
	dir := t.TempDir()

	if _, _, err := c.StageSource(context.Background(), "   ", false); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("empty source must exit 2, got %v", err)
	}
	if _, _, err := c.StageSource(context.Background(), filepath.Join(dir, "missing.png"), false); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("missing file must exit 2, got %v", err)
	}
	if _, _, err := c.StageSource(context.Background(), dir, false); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("directory must exit 2, got %v", err)
	}

	empty := filepath.Join(dir, "empty.png")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatalf("write empty: %v", err)
	}
	if _, _, err := c.StageSource(context.Background(), empty, false); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("empty file must exit 2, got %v", err)
	}

	pdf := filepath.Join(dir, "notes.pdf")
	if err := os.WriteFile(pdf, []byte("%PDF-1.4 fake"), 0o644); err != nil {
		t.Fatalf("write pdf: %v", err)
	}
	if _, _, err := c.StageSource(context.Background(), pdf, true); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("unsupported local mime must exit 2, got %v", err)
	}

	png := filepath.Join(dir, "ok.png")
	content := []byte("\x89PNG\r\n\x1a\nfake-png")
	if err := os.WriteFile(png, content, 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	res, meta, err := c.StageSource(context.Background(), png, true)
	if err != nil {
		t.Fatalf("dry-run local stage: %v", err)
	}
	if res.StagingID != "dry-run-staging" || res.Kind != "IMAGE" || res.SizeBytes != int64(len(content)) || res.SHA256 == "" {
		t.Fatalf("unexpected dry-run result: %+v", res)
	}
	if meta == nil {
		t.Fatalf("dry-run must return meta")
	}

	urlRes, _, err := c.StageSource(context.Background(), "https://cdn.example.test/a.png", true)
	if err != nil {
		t.Fatalf("dry-run url stage: %v", err)
	}
	if urlRes.Source != "https://cdn.example.test/a.png" || urlRes.StagingID != "dry-run-staging" {
		t.Fatalf("unexpected dry-run url result: %+v", urlRes)
	}
}

func TestStageSourceRemoteFetchAndUploadFailures(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/media/ok.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nremote-png"))
		case "/media/empty.png":
			w.WriteHeader(http.StatusOK)
		case "/media/missing.png":
			w.WriteHeader(http.StatusNotFound)
		case "/v1/open/assets/stage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"storageKey": "staging/too-big.png",
					"maxBytes":   4,
					"uploadUrl":  srv.URL + "/storage/put",
					"method":     "PUT",
				},
			})
		case "/storage/put":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("denied"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	c.UserAgent = "pinepix-cli-test"

	if _, _, err := c.StageSource(context.Background(), srv.URL+"/media/empty.png", false); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("empty remote body must exit 2, got %v", err)
	}
	if _, _, err := c.StageSource(context.Background(), srv.URL+"/media/missing.png", false); exitcode.CodeOf(err) != exitcode.GeneralError {
		t.Fatalf("remote HTTP error must exit 1, got %v", err)
	}

	dir := t.TempDir()
	png := filepath.Join(dir, "big.png")
	if err := os.WriteFile(png, []byte("\x89PNG\r\n\x1a\n0123456789"), 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	if _, _, err := c.StageSource(context.Background(), png, false); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("file exceeding maxBytes must exit 2, got %v", err)
	}
}

func TestStageSourceLegacyTicketAndPresignedHostHeader(t *testing.T) {
	var sawHost string
	var sawAuth string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/open/assets/stage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"stagingId": "legacy-stage-1",
					"assetUrl":  "https://cdn.example.test/legacy.png",
					"uploadUrl": srv.URL + "/storage/legacy",
					"method":    "put",
					"headers": map[string]string{
						"Host":            "upload.example.test",
						"x-amz-acl":       "private",
						"Content-Type":    "image/png",
						"x-custom-upload": "1",
					},
				},
			})
		case r.URL.Path == "/storage/legacy":
			sawHost = r.Host
			sawAuth = r.Header.Get("Authorization")
			body, _ := io.ReadAll(r.Body)
			if len(body) == 0 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	png := filepath.Join(dir, "legacy.png")
	if err := os.WriteFile(png, []byte("\x89PNG\r\n\x1a\nlegacy"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	c := NewClient(srv.URL)
	c.AuthProvider = func(_ context.Context) (string, error) { return "must-not-leak", nil }
	res, _, err := c.StageSource(context.Background(), png, false)
	if err != nil {
		t.Fatalf("legacy stage: %v", err)
	}
	if res.StagingID != "legacy-stage-1" || res.AssetURL != "https://cdn.example.test/legacy.png" {
		t.Fatalf("legacy ticket fallback mismatch: %+v", res)
	}
	if sawAuth != "" {
		t.Fatalf("presigned upload must not send PinePix Authorization, got %q", sawAuth)
	}
	if sawHost != "upload.example.test" {
		t.Fatalf("ticket Host header must override request Host, got %q", sawHost)
	}
}

func TestStageSourcesConcurrentOrderAndFirstError(t *testing.T) {
	c := NewClient("http://example.invalid")
	empty, meta, err := c.StageSourcesConcurrent(context.Background(), nil, true, 0)
	if err != nil || empty != nil || meta == nil {
		t.Fatalf("empty sources must return nil results, got %v %v %v", empty, meta, err)
	}

	dir := t.TempDir()
	a := filepath.Join(dir, "a.png")
	b := filepath.Join(dir, "b.mp3")
	if err := os.WriteFile(a, []byte("\x89PNG\r\n\x1a\naaa"), 0o644); err != nil {
		t.Fatalf("write a: %v", err)
	}
	if err := os.WriteFile(b, []byte("ID3fake-mp3-bytes"), 0o644); err != nil {
		t.Fatalf("write b: %v", err)
	}

	results, _, err := c.StageSourcesConcurrent(context.Background(), []string{a, b}, true, 8)
	if err != nil {
		t.Fatalf("concurrent dry-run: %v", err)
	}
	if len(results) != 2 || results[0].Source != a || results[1].Source != b {
		t.Fatalf("must preserve input order, got %+v", results)
	}
	if results[0].Kind != "IMAGE" || results[1].Kind != "AUDIO" {
		t.Fatalf("unexpected kinds: %+v", results)
	}

	_, _, err = c.StageSourcesConcurrent(context.Background(), []string{a, filepath.Join(dir, "missing.png")}, true, 2)
	if exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("first failing source must surface, got %v", err)
	}
}

func TestDownloadToFileBoundaries(t *testing.T) {
	var authHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			if r.Header.Get("Authorization") == "Bearer dl-token" {
				authHits.Add(1)
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("png-bytes"))
		case "/fail":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	c.AuthProvider = func(_ context.Context) (string, error) { return "dl-token", nil }
	dir := t.TempDir()

	if _, err := c.DownloadToFile(context.Background(), "  ", filepath.Join(dir, "x.bin"), false); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("empty download URL must exit 2, got %v", err)
	}
	if _, err := c.DownloadToFile(context.Background(), srv.URL+"/ok", "  ", false); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("empty dest must exit 2, got %v", err)
	}
	if _, err := c.DownloadToFile(context.Background(), srv.URL+"/fail", filepath.Join(dir, "fail.bin"), false); exitcode.CodeOf(err) != exitcode.GeneralError {
		t.Fatalf("HTTP download error must exit 1, got %v", err)
	}

	dst := filepath.Join(dir, "nested", "ok.png")
	got, err := c.DownloadToFile(context.Background(), srv.URL+"/ok", dst, true)
	if err != nil {
		t.Fatalf("download with auth: %v", err)
	}
	if got.BytesWritten != int64(len("png-bytes")) || got.ContentType != "image/png" {
		t.Fatalf("unexpected download result: %+v", got)
	}
	if authHits.Load() != 1 {
		t.Fatalf("sendAuth=true must attach bearer token")
	}
}

func TestStageSourceRemoteURLSuccessAndInvalidURL(t *testing.T) {
	var uploaded []byte
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cdn/remote-media":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nremote-ok"))
		case "/v1/open/assets/stage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"storageKey": "staging/remote.png",
					"uploadUrl":  srv.URL + "/storage/put",
					"method":     "PUT",
				},
			})
		case "/storage/put":
			uploaded, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		case "/v1/open/assets/stage/confirm":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{"id": "asset-remote-1", "mimeType": "image/png"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	if _, _, err := c.StageSource(context.Background(), "https://", false); exitcode.CodeOf(err) != exitcode.InvalidArgs {
		t.Fatalf("URL without host must exit 2, got %v", err)
	}

	res, _, err := c.StageSource(context.Background(), srv.URL+"/cdn/remote-media", false)
	if err != nil {
		t.Fatalf("remote URL stage: %v", err)
	}
	if res.Source != srv.URL+"/cdn/remote-media" || res.AssetID != "asset-remote-1" || res.Kind != "IMAGE" {
		t.Fatalf("unexpected remote stage result: %+v", res)
	}
	if string(uploaded) != "\x89PNG\r\n\x1a\nremote-ok" {
		t.Fatalf("uploaded remote bytes mismatch: %q", uploaded)
	}
}

func TestSanitizeURLAndErrorRedaction(t *testing.T) {
	if got := sanitizeURL("https://user:topsecret@cos.example.test/bucket/clip.mp4?q-signature=sig123&X-Amz-Credential=cred#frag"); got != "https://cos.example.test/bucket/clip.mp4" {
		t.Fatalf("sanitizeURL mismatch: got %q", got)
	}
	if got := sanitizeURL("https://user:pass@bad host/path?sig=leak#f"); strings.Contains(got, "sig=leak") || strings.Contains(got, "user:pass") {
		t.Fatalf("malformed URL must still strip query and userinfo, got %q", got)
	}

	nested := &url.Error{
		Op:  "Get",
		URL: "https://u:p@cdn.example.test/file.png?token=secret-token",
		Err: &url.Error{
			Op:  "redirect",
			URL: "https://a:b@other.example.test/next.png?X-Amz-Signature=sig-inner",
			Err: errors.New("connection reset"),
		},
	}
	safe := sanitizeNetError(nested)
	msg := safe.Error()
	for _, secret := range []string{"secret-token", "sig-inner", "u:p@", "a:b@"} {
		if strings.Contains(msg, secret) {
			t.Fatalf("sanitizeNetError leaked %q in %q", secret, msg)
		}
	}
	if !strings.Contains(msg, "https://cdn.example.test/file.png") || !strings.Contains(msg, "https://other.example.test/next.png") {
		t.Fatalf("sanitizeNetError should retain scheme://host/path, got %q", msg)
	}

	// Verify fetchURLToTempFile, uploadPresigned, and DownloadToFile never leak query signatures or userinfo.
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()

	statusSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/open/assets/stage":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "OK",
				"data": map[string]any{
					"storageKey": "staging/redacted.png",
					"uploadUrl":  closedURL + "/bucket/put.png?q-signature=upload-secret&X-Amz-Credential=cred-up",
					"method":     "PUT",
				},
			})
		case "/denied.png":
			w.WriteHeader(http.StatusForbidden)
		case "/empty.png":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer statusSrv.Close()

	c := NewClient(statusSrv.URL)
	checkRedacted := func(name string, err error, secrets ...string) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected error", name)
		}
		ce := exitcode.AsCoded(err)
		full := ce.Error()
		if cause := errors.Unwrap(ce); cause != nil {
			full += " | " + cause.Error()
		}
		for _, s := range secrets {
			if strings.Contains(full, s) {
				t.Fatalf("%s leaked %q in %q", name, s, full)
			}
		}
	}

	// 1. fetchURLToTempFile HTTP error & empty body & transport error
	_, _, err := c.StageSource(context.Background(), statusSrv.URL+"/denied.png?q-signature=fetch-http-secret", false)
	checkRedacted("fetch HTTP error", err, "fetch-http-secret")

	_, _, err = c.StageSource(context.Background(), statusSrv.URL+"/empty.png?q-signature=fetch-empty-secret", false)
	checkRedacted("fetch empty body", err, "fetch-empty-secret")

	_, _, err = c.StageSource(context.Background(), closedURL+"/img.png?q-signature=fetch-net-secret", false)
	checkRedacted("fetch transport error", err, "fetch-net-secret")

	// 2. uploadPresigned transport error
	dir := t.TempDir()
	png := filepath.Join(dir, "sample.png")
	if err := os.WriteFile(png, []byte("\x89PNG\r\n\x1a\nbytes"), 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	_, _, err = c.StageSource(context.Background(), png, false)
	checkRedacted("uploadPresigned transport error", err, "upload-secret", "cred-up")

	// 3. DownloadToFile HTTP error & transport error
	_, err = c.DownloadToFile(context.Background(), statusSrv.URL+"/denied.png?q-signature=dl-http-secret", filepath.Join(dir, "out1.png"), false)
	checkRedacted("DownloadToFile HTTP error", err, "dl-http-secret")

	_, err = c.DownloadToFile(context.Background(), closedURL+"/file.mp4?q-signature=dl-net-secret", filepath.Join(dir, "out2.mp4"), false)
	checkRedacted("DownloadToFile transport error", err, "dl-net-secret")
}
