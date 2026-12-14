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
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "u-1", "displayName": "Aze"})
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
	var acct UserProfile
	_, err = c.DoJSON(context.Background(), http.MethodGet, "/v1/protected", nil, &acct, nil)
	if err != nil {
		t.Fatalf("expected transparent 401 refresh retry to succeed, got %v", err)
	}
	if acct.ID != "u-1" || authCalls.Load() != 2 {
		t.Fatalf("unexpected acct=%+v calls=%d", acct, authCalls.Load())
	}
}

func TestEnvelopeTraceIDAndBackendErrorCodeMapping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Deliberately omit X-Request-Id header to verify traceId fallback extraction.
		switch r.URL.Path {
		case "/v1/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"message": "",
				"traceId": "trace-me-001",
				"data": map[string]any{
					"id":          "u-900",
					"displayName": "PineUser",
					"locale":      "zh-CN",
					"roles":       []string{"USER"},
				},
			})
		case "/v1/err/approval":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "CREDIT_APPROVAL_REQUIRED",
				"message": "need approval",
				"traceId": "trace-appr-002",
				"data": map[string]any{
					"estimatedCredits":        120,
					"minimumCreditCeiling":    120,
					"currentAvailableCredits": 300,
					"rechargeUrl":             "https://pinepix.ai/billing",
				},
			})
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)

	var profile UserProfile
	meta, err := c.DoJSON(context.Background(), http.MethodGet, "/v1/me", nil, &profile, nil)
	if err != nil {
		t.Fatalf("GET /v1/me failed: %v", err)
	}
	if profile.ID != "u-900" || profile.DisplayName != "PineUser" {
		t.Fatalf("unexpected profile: %+v", profile)
	}
	if meta.RequestID != "trace-me-001" {
		t.Fatalf("expected traceId fallback in meta.RequestID, got %q", meta.RequestID)
	}

	_, err = c.DoJSON(context.Background(), http.MethodPost, "/v1/err/approval", nil, nil, &RequestOptions{
		IdempotencyKey: "idem-approval-1",
	})
	if exitcode.CodeOf(err) != exitcode.ConfirmationRequired {
		t.Fatalf("expected exit 10, got %d (%v)", exitcode.CodeOf(err), err)
	}
	ce := exitcode.AsCoded(err)
	if ce.RequestID != "trace-appr-002" {
		t.Fatalf("expected error traceId fallback trace-appr-002, got %q", ce.RequestID)
	}
	details, ok := ce.Details.(map[string]any)
	if !ok || details["rechargeUrl"] != "https://pinepix.ai/billing" || details["idempotencyKey"] != "idem-approval-1" {
		t.Fatalf("unexpected approval details: %+v", ce.Details)
	}

	cases := []struct {
		code   string
		status int
		want   int
	}{
		{"CREDIT_INSUFFICIENT", http.StatusPaymentRequired, exitcode.PolicyBlocked},
		{"INSUFFICIENT_CREDITS", http.StatusPaymentRequired, exitcode.PolicyBlocked},
		{"API_KEY_DAILY_LIMIT_EXCEEDED", http.StatusForbidden, exitcode.PolicyBlocked},
		{"SCOPE_FORBIDDEN", http.StatusForbidden, exitcode.PolicyBlocked},
		{"PLAN_FEATURE_NOT_INCLUDED", http.StatusForbidden, exitcode.PolicyBlocked},
		{"ACCOUNT_DISABLED", http.StatusForbidden, exitcode.PolicyBlocked},
		{"UNAUTHORIZED", http.StatusUnauthorized, exitcode.AuthRequired},
		{"TOKEN_EXPIRED", http.StatusUnauthorized, exitcode.AuthRequired},
		{"INVALID_API_KEY", http.StatusUnauthorized, exitcode.AuthRequired},
		{"DEVICE_CODE_EXPIRED", http.StatusBadRequest, exitcode.AuthRequired},
		{"DEVICE_AUTHORIZATION_DENIED", http.StatusForbidden, exitcode.AuthRequired},
		{"VALIDATION_FAILED", http.StatusBadRequest, exitcode.InvalidArgs},
		{"BAD_REQUEST", http.StatusBadRequest, exitcode.InvalidArgs},
		{"IDEMPOTENCY_KEY_REQUIRED", http.StatusBadRequest, exitcode.InvalidArgs},
		{"INVALID_ARGUMENT", http.StatusBadRequest, exitcode.InvalidArgs},
	}
	for _, tc := range cases {
		body, _ := json.Marshal(map[string]any{
			"code":    tc.code,
			"message": "msg for " + tc.code,
			"traceId": "tr-" + tc.code,
		})
		mapped := mapHTTPError(tc.status, body, "req-local-fallback", "")
		if got := exitcode.CodeOf(mapped); got != tc.want {
			t.Errorf("code=%s: expected exit %d, got %d (%v)", tc.code, tc.want, got, mapped)
		}
		if ce := exitcode.AsCoded(mapped); ce.RequestID != "tr-"+tc.code {
			t.Errorf("code=%s: expected traceId fallback tr-%s, got %q", tc.code, tc.code, ce.RequestID)
		}
	}
}

func TestStageLocalFileAndDownloadVerification(t *testing.T) {
	var stageReq StageAssetRequest
	var confirmReq StageAssetConfirmRequest
	var uploadedBody []byte
	var uploadAuthHeader string
	var uploadCustomHeader string

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/open/assets/stage":
			_ = json.NewDecoder(r.Body).Decode(&stageReq)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"message": "",
				"traceId": "tr-stage-1",
				"data": map[string]any{
					"storageKey": "staging/u1/sample.png",
					"maxBytes":   10485760,
					"expiresAt":  "2026-12-14T16:30:00Z",
					"uploadUrl":  srv.URL + "/storage/put-here",
					"method":     http.MethodPut,
					"headers": map[string]string{
						"x-cos-meta-source": "cli-test",
					},
				},
			})
		case "/storage/put-here":
			uploadAuthHeader = r.Header.Get("Authorization")
			uploadCustomHeader = r.Header.Get("x-cos-meta-source")
			uploadedBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		case "/v1/open/assets/stage/confirm":
			_ = json.NewDecoder(r.Body).Decode(&confirmReq)
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":    "OK",
				"message": "",
				"traceId": "tr-confirm-2",
				"data": map[string]any{
					"id":       "190000000000000123",
					"url":      "https://cdn.pinepix.ai/190000000000000123.png",
					"width":    1024,
					"height":   768,
					"mimeType": "image/png",
				},
			})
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

	res, meta, err := c.StageSource(context.Background(), srcFile, false)
	if err != nil {
		t.Fatalf("StageSource failed: %v", err)
	}
	if stageReq.Kind != "IMAGE" || stageReq.FileName != "sample.png" || stageReq.MimeType != "image/png" || stageReq.ByteSize != int64(len(content)) {
		t.Fatalf("unexpected stage request: %+v", stageReq)
	}
	if confirmReq.Kind != "IMAGE" || confirmReq.StorageKey != "staging/u1/sample.png" || confirmReq.MimeType != "image/png" || confirmReq.ByteSize != int64(len(content)) || confirmReq.Title != "sample.png" || confirmReq.SHA256 == "" {
		t.Fatalf("unexpected confirm request: %+v", confirmReq)
	}
	if res.StagingID != "190000000000000123" || res.AssetID != "190000000000000123" || res.MimeType != "image/png" || res.SizeBytes != int64(len(content)) {
		t.Fatalf("unexpected staged result: %+v", res)
	}
	if res.Width == nil || *res.Width != 1024 || res.Height == nil || *res.Height != 768 {
		t.Fatalf("expected dimensions from AssetView, got %+v", res)
	}
	if meta == nil || meta.RequestID != "tr-confirm-2" {
		t.Fatalf("expected confirm traceId tr-confirm-2, got %+v", meta)
	}
	if string(uploadedBody) != string(content) {
		t.Fatalf("uploaded body mismatch")
	}
	if uploadCustomHeader != "cli-test" {
		t.Fatalf("expected ticket header x-cos-meta-source=cli-test, got %q", uploadCustomHeader)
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

func TestJobUnmarshalAndFirstAssetID(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		wantID    string
		wantAsset string
		terminal  bool
	}{
		{
			name:      "id field with videoAssetId",
			raw:       `{"id":"job-101","status":"SUCCEEDED","result":{"videoAssetId":"asset-v1"}}`,
			wantID:    "job-101",
			wantAsset: "asset-v1",
			terminal:  true,
		},
		{
			name:      "jobId field with assetId",
			raw:       `{"jobId":"job-102","status":"COMPLETED","result":{"assetId":"asset-a2"}}`,
			wantID:    "job-102",
			wantAsset: "asset-a2",
			terminal:  true,
		},
		{
			name:      "outputAssetId",
			raw:       `{"id":"job-103","status":"SUCCEEDED","result":{"outputAssetId":"asset-out-3"}}`,
			wantID:    "job-103",
			wantAsset: "asset-out-3",
			terminal:  true,
		},
		{
			name:      "assetIds list",
			raw:       `{"id":"job-104","status":"SUCCEEDED","result":{"assetIds":["asset-list-1","asset-list-2"]}}`,
			wantID:    "job-104",
			wantAsset: "asset-list-1",
			terminal:  true,
		},
		{
			name:      "imageAssetIds list",
			raw:       `{"id":"job-105","status":"SUCCEEDED","result":{"imageAssetIds":["asset-img-1"]}}`,
			wantID:    "job-105",
			wantAsset: "asset-img-1",
			terminal:  true,
		},
		{
			name:      "assets object list",
			raw:       `{"id":"job-106","status":"RUNNING","result":{"assets":[{"id":"asset-obj-1"}]}}`,
			wantID:    "job-106",
			wantAsset: "asset-obj-1",
			terminal:  false,
		},
	}
	for _, tc := range cases {
		var job Job
		if err := json.Unmarshal([]byte(tc.raw), &job); err != nil {
			t.Fatalf("%s: unmarshal failed: %v", tc.name, err)
		}
		if job.ID != tc.wantID || job.JobID != tc.wantID {
			t.Errorf("%s: expected id/jobId=%q, got id=%q jobId=%q", tc.name, tc.wantID, job.ID, job.JobID)
		}
		if job.IsTerminal() != tc.terminal {
			t.Errorf("%s: expected terminal=%v, got %v", tc.name, tc.terminal, job.IsTerminal())
		}
		if got := job.FirstAssetID(); got != tc.wantAsset {
			t.Errorf("%s: expected FirstAssetID=%q, got %q", tc.name, tc.wantAsset, got)
		}
	}
}
