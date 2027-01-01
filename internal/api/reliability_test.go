package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestFetchURLToTempFileEnforcesSizeLimit(t *testing.T) {
	t.Run("content-length exceeds limit", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(bytes.Repeat([]byte("a"), 2048))
		}))
		defer srv.Close()

		c := NewClient(srv.URL)
		c.UploadClient = srv.Client()
		c.MaxRemoteFetchBytes = 512

		_, _, err := c.fetchURLToTempFile(context.Background(), srv.URL+"/big.png?X-Amz-Signature=topsecret")
		ce := exitcode.AsCoded(err)
		if ce == nil || ce.Code != exitcode.InvalidArgs || ce.ErrCode != "URL_FETCH_TOO_LARGE" {
			t.Fatalf("expected URL_FETCH_TOO_LARGE (exit 2), got %+v", ce)
		}
		if strings.Contains(ce.Message, "topsecret") {
			t.Fatalf("signed URL query leaked: %s", ce.Message)
		}
	})

	t.Run("chunked body exceeds limit without Content-Length", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			flusher, _ := w.(http.Flusher)
			for range 16 {
				_, _ = w.Write(bytes.Repeat([]byte("b"), 128))
				if flusher != nil {
					flusher.Flush()
				}
			}
		}))
		defer srv.Close()

		c := NewClient(srv.URL)
		c.UploadClient = srv.Client()
		c.MaxRemoteFetchBytes = 512

		_, _, err := c.fetchURLToTempFile(context.Background(), srv.URL+"/stream.png")
		ce := exitcode.AsCoded(err)
		if ce == nil || ce.Code != exitcode.InvalidArgs || ce.ErrCode != "URL_FETCH_TOO_LARGE" {
			t.Fatalf("expected URL_FETCH_TOO_LARGE (exit 2), got %+v", ce)
		}
	})
}

func TestStageSourcesConcurrentCancelsSiblingsOnFirstError(t *testing.T) {
	siblingCancelled := make(chan struct{}, 1)
	siblingStarted := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow.png":
			select {
			case siblingStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			select {
			case siblingCancelled <- struct{}{}:
			default:
			}
		case "/fail.png":
			<-siblingStarted
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	c.HTTPClient = srv.Client()
	c.UploadClient = srv.Client()

	_, _, err := c.StageSourcesConcurrent(context.Background(), []string{srv.URL + "/slow.png", srv.URL + "/fail.png"}, false, 2)
	if err == nil {
		t.Fatal("expected error from failing sibling")
	}
	select {
	case <-siblingCancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("expected slow sibling request context to be cancelled upon first failure")
	}
}

func TestDownloadToFileRestores0644AndRefreshes401(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if r.Header.Get("Authorization") != "Bearer fresh-token" {
			if n == 1 && r.Header.Get("Authorization") == "Bearer stale-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("png-payload-bytes"))
	}))
	defer srv.Close()

	var refreshCalled atomic.Int32
	c := NewClient(srv.URL)
	c.UploadClient = srv.Client()
	c.AuthProvider = func(context.Context) (string, error) {
		return "stale-token", nil
	}
	c.OnUnauthorized = func(ctx context.Context) (string, bool, error) {
		refreshCalled.Add(1)
		if got := FailedTokenFromContext(ctx); got != "stale-token" {
			t.Errorf("expected stale-token in refresh context, got %q", got)
		}
		return "fresh-token", true, nil
	}

	dest := filepath.Join(t.TempDir(), "out.png")
	res, err := c.DownloadToFile(context.Background(), srv.URL+"/dl/1", dest, true)
	if err != nil {
		t.Fatalf("DownloadToFile failed: %v", err)
	}
	if refreshCalled.Load() != 1 || res.BytesWritten != int64(len("png-payload-bytes")) {
		t.Fatalf("unexpected download result: refresh=%d res=%+v", refreshCalled.Load(), res)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(dest)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o644 {
			t.Fatalf("expected downloaded file mode 0644, got %o", perm)
		}
	}
}

func TestDoJSONRejectsNonOKSuccessEnvelopeAndPreservesRawObjects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/non-ok":
			_, _ = w.Write([]byte(`{"code":"CREDIT_INSUFFICIENT","message":"not enough credits","data":{"available":0},"traceId":"tr-1"}`))
		case "/v1/ok-false":
			_, _ = w.Write([]byte(`{"ok":false,"code":"FORBIDDEN","message":"denied"}`))
		case "/v1/raw-model":
			_, _ = w.Write([]byte(`{"code":"seedance-2.0","modality":"VIDEO"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL)
	c.HTTPClient = srv.Client()

	var out map[string]any
	_, err := c.DoJSON(context.Background(), http.MethodGet, "/v1/non-ok", nil, &out, &RequestOptions{SkipAuth: true})
	ce := exitcode.AsCoded(err)
	if ce == nil || ce.Code != exitcode.PolicyBlocked || ce.ErrCode != "CREDIT_INSUFFICIENT" {
		t.Fatalf("expected PolicyBlocked CREDIT_INSUFFICIENT on HTTP 200 non-OK envelope, got %+v", ce)
	}

	_, err = c.DoJSON(context.Background(), http.MethodGet, "/v1/ok-false", nil, nil, &RequestOptions{SkipAuth: true})
	ce = exitcode.AsCoded(err)
	if ce == nil || ce.Code != exitcode.PolicyBlocked || ce.ErrCode != "FORBIDDEN" {
		t.Fatalf("expected PolicyBlocked FORBIDDEN on ok=false envelope, got %+v", ce)
	}

	var model map[string]any
	if _, err := c.DoJSON(context.Background(), http.MethodGet, "/v1/raw-model", nil, &model, &RequestOptions{SkipAuth: true}); err != nil {
		t.Fatalf("raw object with business code field must decode cleanly: %v", err)
	}
	if model["code"] != "seedance-2.0" {
		t.Fatalf("unexpected decoded raw object: %v", model)
	}
}

type deadlineBody struct{}

func (deadlineBody) Read([]byte) (int, error) { return 0, context.DeadlineExceeded }
func (deadlineBody) Close() error             { return nil }

func TestSendOnceBodyTimeoutAndOverflow(t *testing.T) {
	t.Run("body read timeout maps to exit 20", func(t *testing.T) {
		c := NewClient("http://example.invalid")
		c.HTTPClient = &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: deadlineBody{}}, nil
			}),
		}
		_, err := c.DoJSON(context.Background(), http.MethodGet, "/v1/slow", nil, nil, &RequestOptions{SkipAuth: true})
		ce := exitcode.AsCoded(err)
		if ce == nil || ce.Code != exitcode.Timeout || ce.ErrCode != "REQUEST_TIMEOUT" {
			t.Fatalf("expected exit 20 REQUEST_TIMEOUT on body deadline exceeded, got %+v", ce)
		}
	})

	t.Run("response over 16 MiB fails explicitly", func(t *testing.T) {
		c := NewClient("http://example.invalid")
		oversized := io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("x"), maxResponseBodyBytes+1)))
		c.HTTPClient = &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: oversized}, nil
			}),
		}
		_, err := c.DoJSON(context.Background(), http.MethodGet, "/v1/huge", nil, nil, &RequestOptions{SkipAuth: true})
		ce := exitcode.AsCoded(err)
		if ce == nil || ce.ErrCode != "RESPONSE_TOO_LARGE" {
			t.Fatalf("expected RESPONSE_TOO_LARGE, got %+v", ce)
		}
	})
}

func TestReplayDoesNotMutateOriginalErrorAndIncludes408(t *testing.T) {
	orig := exitcode.New(exitcode.GeneralError, "HTTP_408", "request timeout")
	origMsg := orig.Message
	wrapped := withRetryGuidance(orig, http.MethodPost, "/v1/images/generations", "idem-408", &ResponseMeta{StatusCode: http.StatusRequestTimeout})

	if orig.Message != origMsg {
		t.Fatalf("withRetryGuidance mutated original CodedError message: got %q want %q", orig.Message, origMsg)
	}
	ce := exitcode.AsCoded(wrapped)
	details, _ := ce.Details.(map[string]any)
	if details["outcomeUnknown"] != true || details["idempotencyKey"] != "idem-408" {
		t.Fatalf("expected HTTP 408 to mark outcomeUnknown with idempotencyKey, got details=%v", details)
	}
	if !strings.Contains(ce.Message, "--idempotency-key idem-408") {
		t.Fatalf("expected retry hint in wrapped message, got %q", ce.Message)
	}
	if ce == orig {
		t.Fatal("expected wrapped error to be a distinct copy")
	}
}
