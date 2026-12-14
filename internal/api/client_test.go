package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestClientErrorMappingAndRefreshRetry(t *testing.T) {
	var authCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(HeaderRequestID, "srv-req-123")
		switch r.URL.Path {
		case "/v1/videos/generations":
			if r.Header.Get(HeaderCreditCeiling) == "" {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":    "CREDIT_APPROVAL_REQUIRED",
					"message": "estimated 80 credits exceeds threshold",
					"details": map[string]any{
						"estimatedCredits":        80,
						"minimumCreditCeiling":    80,
						"currentAvailableCredits": 200,
					},
				})
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"jobId": "job-ok", "status": "QUEUED"})
		case "/v1/policy-block":
			w.WriteHeader(http.StatusPaymentRequired)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "INSUFFICIENT_CREDITS",
				"message": "insufficient credits",
			})
		case "/v1/protected":
			n := authCalls.Add(1)
			if n == 1 && r.Header.Get("Authorization") == "Bearer expired-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "TOKEN_EXPIRED", "message": "expired"})
				return
			}
			if r.Header.Get("Authorization") != "Bearer fresh-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"userId": "u-1"})
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	c.AuthProvider = func(_ context.Context) (string, error) { return "expired-tok", nil }
	c.OnUnauthorized = func(_ context.Context) (string, bool, error) { return "fresh-tok", true, nil }

	// Exit 10 confirmation error preserves idempotencyKey and server requestId.
	var job Job
	_, err := c.DoJSON(context.Background(), http.MethodPost, "/v1/videos/generations", map[string]any{"prompt": "hi"}, &job, &RequestOptions{
		IdempotencyKey: "idem-test-1",
	})
	if exitcode.CodeOf(err) != exitcode.ConfirmationRequired {
		t.Fatalf("expected exit 10, got %d (%v)", exitcode.CodeOf(err), err)
	}
	ce := exitcode.AsCoded(err)
	if ce.RequestID != "srv-req-123" {
		t.Fatalf("expected requestId srv-req-123, got %q", ce.RequestID)
	}
	details, ok := ce.Details.(map[string]any)
	if !ok || details["idempotencyKey"] != "idem-test-1" {
		t.Fatalf("expected preserved idempotencyKey in details, got %+v", ce.Details)
	}

	// Exit 13 policy block.
	_, err = c.DoJSON(context.Background(), http.MethodPost, "/v1/policy-block", nil, nil, nil)
	if exitcode.CodeOf(err) != exitcode.PolicyBlocked {
		t.Fatalf("expected exit 13, got %d (%v)", exitcode.CodeOf(err), err)
	}

	// Transparent 401 refresh retry.
	var acct AccountInfo
	_, err = c.DoJSON(context.Background(), http.MethodGet, "/v1/protected", nil, &acct, nil)
	if err != nil {
		t.Fatalf("expected transparent 401 refresh retry to succeed, got %v", err)
	}
	if acct.UserID != "u-1" || authCalls.Load() != 2 {
		t.Fatalf("unexpected acct=%+v calls=%d", acct, authCalls.Load())
	}
}

func TestStageLocalFileAndDownloadVerification(t *testing.T) {
	var uploadedBody []byte
	var uploadAuthHeader string

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/open/assets/stage":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(StageAssetTicket{
				StagingID: "stg-123",
				UploadURL: srv.URL + "/storage/put-here",
				Method:    http.MethodPut,
				AssetURL:  "https://cdn.pinepix.ai/stg-123.png",
			})
		case "/storage/put-here":
			uploadAuthHeader = r.Header.Get("Authorization")
			uploadedBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		case "/download/valid":
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("fake-mp4-binary-payload"))
		case "/download/empty":
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	srcFile := filepath.Join(dir, "sample.png")
	content := []byte("\x89PNG\r\n\x1a\nfake-png-content")
	if err := os.WriteFile(srcFile, content, 0o644); err != nil {
		t.Fatalf("write sample file: %v", err)
	}

	c := NewClient(srv.URL)
	c.AuthProvider = func(_ context.Context) (string, error) { return "pinepix-secret-token", nil }

	res, _, err := c.StageSource(context.Background(), srcFile, false)
	if err != nil {
		t.Fatalf("StageSource failed: %v", err)
	}
	if res.StagingID != "stg-123" || res.ContentType != "image/png" || res.SizeBytes != int64(len(content)) {
		t.Fatalf("unexpected staged result: %+v", res)
	}
	if string(uploadedBody) != string(content) {
		t.Fatalf("uploaded body mismatch")
	}
	if uploadAuthHeader != "" {
		t.Fatalf("must not leak PinePix Authorization header to object storage, got %q", uploadAuthHeader)
	}

	// Valid download verifies non-empty bytes and SHA-256.
	dstFile := filepath.Join(dir, "out", "clip.mp4")
	dl, err := c.DownloadToFile(context.Background(), srv.URL+"/download/valid", dstFile, false)
	if err != nil {
		t.Fatalf("DownloadToFile failed: %v", err)
	}
	wantSum := sha256.Sum256([]byte("fake-mp4-binary-payload"))
	if dl.BytesWritten != int64(len("fake-mp4-binary-payload")) || dl.SHA256 != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("unexpected download result: %+v", dl)
	}

	// Empty 0-byte download must fail and not create destination file.
	emptyDst := filepath.Join(dir, "out", "empty.mp4")
	if _, err := c.DownloadToFile(context.Background(), srv.URL+"/download/empty", emptyDst, false); err == nil {
		t.Fatalf("expected error on 0-byte download")
	}
	if _, statErr := os.Stat(emptyDst); !os.IsNotExist(statErr) {
		t.Fatalf("0-byte download must not leave destination file behind")
	}
}
