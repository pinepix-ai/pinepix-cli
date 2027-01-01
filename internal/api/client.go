package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pinepix-ai/pinepix-cli/internal/auth"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/version"
)

const (
	HeaderRequestID      = "X-Request-Id"
	HeaderIdempotencyKey = "Idempotency-Key"
	HeaderCreditCeiling  = "X-Credit-Ceiling"
	HeaderClientChannel  = "X-Client-Channel"
	HeaderHostPlatform   = "X-Agent-Host"
	HeaderTaskKey        = "X-Pinepix-Task"
	HeaderTaskBudget     = "X-Task-Credit-Budget"
	HeaderCLILatest      = "X-Pinepix-Cli-Latest"
	HeaderCLIMin         = "X-Pinepix-Cli-Min"
)

type AuthProvider func(ctx context.Context) (string, error)
type UnauthorizedRefresher func(ctx context.Context) (newToken string, refreshed bool, err error)

type failedTokenContextKey struct{}

// FailedTokenFromContext returns the bearer token that received HTTP 401 when Client invokes OnUnauthorized.
func FailedTokenFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	tok, _ := ctx.Value(failedTokenContextKey{}).(string)
	return tok
}

const (
	maxResponseBodyBytes = 16 << 20
	// DefaultMaxRemoteFetchBytes caps remote URL downloads during `media stage <url>`.
	DefaultMaxRemoteFetchBytes int64 = 512 << 20
)

var (
	fallbackHTTPClient   = &http.Client{Timeout: 30 * time.Second}
	fallbackUploadClient = &http.Client{Timeout: 10 * time.Minute}
)

type Client struct {
	BaseURL             string
	HTTPClient          *http.Client
	UploadClient        *http.Client
	MaxRemoteFetchBytes int64
	UserAgent           string
	HostPlatform        string
	TaskKey             string
	TaskBudget          *int64 // caps the total credits of all jobs under TaskKey
	AuthProvider        AuthProvider
	OnUnauthorized      UnauthorizedRefresher
	OnServerVersionHint func(latest, min string)

	taskBudgetMu        sync.Mutex
	taskBudgetConfirmed bool
}

type RequestOptions struct {
	Query          url.Values
	IdempotencyKey string
	CreditCeiling  *int64
	SkipAuth       bool
	RequestID      string
	TaskKey        string
}

type ResponseMeta struct {
	StatusCode    int
	RequestID     string
	TaskBudget    string // echoed by servers that enforce X-Task-Credit-Budget
	LatestCLIVer  string // advertised by servers via X-Pinepix-Cli-Latest
	MinCLIVersion string // advertised by servers via X-Pinepix-Cli-Min
}

func NewClient(baseURL string) *Client {
	ua := fmt.Sprintf("pinepix-cli/%s (%s/%s)", version.Version, runtime.GOOS, runtime.GOARCH)
	return &Client{
		BaseURL:      strings.TrimRight(baseURL, "/"),
		HTTPClient:   &http.Client{Timeout: 30 * time.Second},
		UploadClient: &http.Client{Timeout: 10 * time.Minute},
		UserAgent:    ua,
		HostPlatform: auth.DetectHostPlatform(),
	}
}

func (c *Client) DoJSON(ctx context.Context, method, path string, reqBody any, out any, opts *RequestOptions) (*ResponseMeta, error) {
	if opts == nil {
		opts = &RequestOptions{}
	}
	if opts.IdempotencyKey != "" {
		if err := c.requireTaskBudgetSupport(ctx); err != nil {
			return nil, exitcode.AddDetails(err, map[string]any{"idempotencyKey": opts.IdempotencyKey})
		}
	}
	meta, err := c.doJSON(ctx, method, path, reqBody, out, opts)
	return meta, withRetryGuidance(err, method, path, opts.IdempotencyKey, meta)
}

// requireTaskBudgetSupport stops a write before it is sent when the server would silently ignore the task budget.
func (c *Client) requireTaskBudgetSupport(ctx context.Context) error {
	if c.TaskBudget == nil {
		return nil
	}
	c.taskBudgetMu.Lock()
	defer c.taskBudgetMu.Unlock()
	if c.taskBudgetConfirmed {
		return nil
	}
	meta, err := c.doJSON(ctx, http.MethodGet, "/v1/open/briefing", nil, nil, &RequestOptions{})
	if err != nil {
		return err
	}
	if meta.TaskBudget != strconv.FormatInt(*c.TaskBudget, 10) {
		return exitcode.New(exitcode.GeneralError, "TASK_BUDGET_UNSUPPORTED",
			"the server did not confirm that it enforces --task-credit-budget, so nothing was submitted; check the login with `pinepix auth status`, or drop the budget and use --credit-ceiling on each step")
	}
	c.taskBudgetConfirmed = true
	return nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, reqBody any, out any, opts *RequestOptions) (*ResponseMeta, error) {
	var payload []byte
	if reqBody != nil {
		var err error
		payload, err = json.Marshal(reqBody)
		if err != nil {
			return nil, exitcode.Wrap(exitcode.InvalidArgs, "REQUEST_ENCODE_ERROR", "failed to encode request payload", err)
		}
	}

	reqID := opts.RequestID
	if reqID == "" {
		reqID = "req-" + uuid.NewString()
	}

	var token string
	if !opts.SkipAuth && c.AuthProvider != nil {
		var err error
		token, err = c.AuthProvider(ctx)
		if err != nil {
			return nil, err
		}
	}

	resp, bodyBytes, err := c.sendOnce(ctx, method, path, payload, token, reqID, opts)
	if err != nil {
		return nil, err
	}

	// Retry once on HTTP 401 when a refresh handler can mint a new access token.
	if resp.StatusCode == http.StatusUnauthorized && !opts.SkipAuth && c.OnUnauthorized != nil {
		refreshCtx := ctx
		if token != "" {
			refreshCtx = context.WithValue(ctx, failedTokenContextKey{}, token)
		}
		newToken, refreshed, refreshErr := c.OnUnauthorized(refreshCtx)
		if refreshErr != nil {
			return nil, refreshErr
		}
		if refreshed && newToken != "" {
			resp, bodyBytes, err = c.sendOnce(ctx, method, path, payload, newToken, reqID, opts)
			if err != nil {
				return nil, err
			}
		}
	}

	serverReqID := resolveResponseRequestID(resp.Header.Get(HeaderRequestID), bodyBytes, reqID)
	serverLatest := strings.TrimSpace(resp.Header.Get(HeaderCLILatest))
	serverMin := strings.TrimSpace(resp.Header.Get(HeaderCLIMin))
	if c.OnServerVersionHint != nil && (serverLatest != "" || serverMin != "") {
		c.OnServerVersionHint(serverLatest, serverMin)
	}
	meta := &ResponseMeta{
		StatusCode:    resp.StatusCode,
		RequestID:     serverReqID,
		TaskBudget:    resp.Header.Get(HeaderTaskBudget),
		LatestCLIVer:  serverLatest,
		MinCLIVersion: serverMin,
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return meta, mapHTTPError(resp.StatusCode, bodyBytes, serverReqID)
	}

	if len(bytes.TrimSpace(bodyBytes)) > 0 {
		if envErr := checkSuccessEnvelopeError(bodyBytes, serverReqID); envErr != nil {
			return meta, envErr
		}
		if out != nil {
			if err := decodeSuccessPayload(bodyBytes, out); err != nil {
				return meta, exitcode.Wrap(exitcode.GeneralError, "RESPONSE_DECODE_ERROR", "failed to decode server response", err)
			}
		}
	}
	return meta, nil
}

type rawHTTPResponse struct {
	StatusCode int
	Header     http.Header
}

func (c *Client) sendOnce(
	ctx context.Context,
	method, path string,
	payload []byte,
	bearerToken, reqID string,
	opts *RequestOptions,
) (*rawHTTPResponse, []byte, error) {
	fullURL, err := c.buildURL(path, opts.Query)
	if err != nil {
		return nil, nil, exitcode.Wrap(exitcode.InvalidArgs, "INVALID_URL", "invalid API endpoint URL", sanitizeNetError(err))
	}

	var bodyReader io.Reader
	if payload != nil {
		bodyReader = bytes.NewReader(payload)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, nil, exitcode.Wrap(exitcode.GeneralError, "REQUEST_BUILD_ERROR", "failed to build HTTP request", sanitizeNetError(err))
	}

	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	req.Header.Set(HeaderRequestID, reqID)
	req.Header.Set(HeaderClientChannel, "CLI")
	if c.HostPlatform != "" {
		req.Header.Set(HeaderHostPlatform, c.HostPlatform)
	}
	if bearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+bearerToken)
	}
	if opts.IdempotencyKey != "" {
		req.Header.Set(HeaderIdempotencyKey, opts.IdempotencyKey)
	}
	if opts.CreditCeiling != nil {
		req.Header.Set(HeaderCreditCeiling, strconv.FormatInt(*opts.CreditCeiling, 10))
	}
	taskKey := strings.TrimSpace(c.TaskKey)
	if opts != nil && strings.TrimSpace(opts.TaskKey) != "" {
		taskKey = strings.TrimSpace(opts.TaskKey)
	}
	if taskKey != "" {
		req.Header.Set(HeaderTaskKey, taskKey)
	}
	if c.TaskBudget != nil && !opts.SkipAuth {
		req.Header.Set(HeaderTaskBudget, strconv.FormatInt(*c.TaskBudget, 10))
	}

	httpClient := c.effectiveHTTPClient()
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, nil, mapTransportError(ctx, err, "NETWORK_ERROR", "request failed")
	}
	defer func() { _ = resp.Body.Close() }()

	// Cap JSON/error response body read at 16 MiB and fail explicitly on overflow.
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes+1))
	if err != nil {
		return nil, nil, mapTransportError(ctx, err, "RESPONSE_READ_ERROR", "failed to read response body")
	}
	if len(bodyBytes) > maxResponseBodyBytes {
		return nil, nil, exitcode.New(exitcode.GeneralError, "RESPONSE_TOO_LARGE",
			fmt.Sprintf("server response body exceeded %d MiB limit", maxResponseBodyBytes>>20))
	}
	return &rawHTTPResponse{
		StatusCode: resp.StatusCode,
		Header:     resp.Header.Clone(),
	}, bodyBytes, nil
}

func (c *Client) effectiveHTTPClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return fallbackHTTPClient
}

func (c *Client) effectiveUploadClient() *http.Client {
	if c.UploadClient != nil {
		return c.UploadClient
	}
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return fallbackUploadClient
}

func isTransportTimeoutOrCancel(ctx context.Context, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func mapTransportError(ctx context.Context, err error, errCode, action string) error {
	safeErr := sanitizeNetError(err)
	if isTransportTimeoutOrCancel(ctx, err) {
		return exitcode.TimeoutError("REQUEST_TIMEOUT", fmt.Sprintf("request timed out: %v", safeErr), nil)
	}
	return exitcode.Wrap(exitcode.GeneralError, errCode, fmt.Sprintf("%s: %v", action, safeErr), safeErr)
}

func (c *Client) buildURL(path string, query url.Values) (string, error) {
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		u, err := url.Parse(path)
		if err != nil {
			return "", err
		}
		if len(query) > 0 {
			q := u.Query()
			for k, vals := range query {
				for _, v := range vals {
					q.Add(k, v)
				}
			}
			u.RawQuery = q.Encode()
		}
		return u.String(), nil
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u, err := url.Parse(c.BaseURL + path)
	if err != nil {
		return "", err
	}
	if len(query) > 0 {
		q := u.Query()
		for k, vals := range query {
			for _, v := range vals {
				q.Add(k, v)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

type apiErrorEnvelope struct {
	Code      string         `json:"code"`
	Error     string         `json:"error"`
	Message   string         `json:"message"`
	ErrorDesc string         `json:"error_description"`
	RequestID string         `json:"requestId"`
	TraceID   string         `json:"traceId"`
	Details   map[string]any `json:"details"`
	Data      map[string]any `json:"data"`
}

func resolveResponseRequestID(headerReqID string, body []byte, fallbackReqID string) string {
	if trimmed := strings.TrimSpace(headerReqID); trimmed != "" {
		return trimmed
	}
	if bodyID := extractBodyTraceID(body); bodyID != "" {
		return bodyID
	}
	return fallbackReqID
}

func extractBodyTraceID(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var probe struct {
		RequestID string `json:"requestId"`
		TraceID   string `json:"traceId"`
	}
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return ""
	}
	if id := strings.TrimSpace(probe.RequestID); id != "" {
		return id
	}
	return strings.TrimSpace(probe.TraceID)
}

func checkSuccessEnvelopeError(body []byte, requestID string) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return nil
	}
	_, hasData := probe["data"]
	_, hasMessage := probe["message"]
	_, hasTrace := probe["traceId"]
	_, hasReqID := probe["requestId"]
	isEnvelope := hasData || hasMessage || hasTrace || hasReqID

	if rawOK, hasOK := probe["ok"]; hasOK {
		var okVal bool
		if err := json.Unmarshal(rawOK, &okVal); err == nil && !okVal {
			return mapHTTPError(http.StatusOK, trimmed, requestID)
		}
	}
	if rawCode, hasCode := probe["code"]; hasCode && isEnvelope {
		var codeStr string
		if err := json.Unmarshal(rawCode, &codeStr); err == nil {
			codeStr = strings.TrimSpace(codeStr)
			if codeStr != "" && !strings.EqualFold(codeStr, "OK") {
				return mapHTTPError(http.StatusOK, trimmed, requestID)
			}
		}
	}
	return nil
}

func decodeSuccessPayload(body []byte, out any) error {
	// Support both direct JSON objects and standard {"code":"OK","data":...,"traceId":"..."} wrappers.
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(body, &probe); err == nil {
		rawCode, hasCode := probe["code"]
		rawOK, hasOK := probe["ok"]
		if rawData, hasData := probe["data"]; hasData && (hasCode || hasOK) {
			if hasCode {
				var codeStr string
				if err := json.Unmarshal(rawCode, &codeStr); err == nil {
					if trimmedCode := strings.TrimSpace(codeStr); trimmedCode != "" && !strings.EqualFold(trimmedCode, "OK") {
						return mapHTTPError(http.StatusOK, body, "")
					}
				}
			}
			if hasOK {
				var okVal bool
				if err := json.Unmarshal(rawOK, &okVal); err == nil && !okVal {
					return mapHTTPError(http.StatusOK, body, "")
				}
			}
			trimmed := bytes.TrimSpace(rawData)
			if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
				return nil
			}
			return json.Unmarshal(trimmed, out)
		}
	}
	return json.Unmarshal(body, out)
}

func mapHTTPError(status int, body []byte, requestID string) error {
	var parsed apiErrorEnvelope
	_ = json.Unmarshal(body, &parsed)

	if strings.TrimSpace(parsed.RequestID) != "" {
		requestID = strings.TrimSpace(parsed.RequestID)
	} else if strings.TrimSpace(parsed.TraceID) != "" && (strings.TrimSpace(requestID) == "" || strings.HasPrefix(requestID, "req-")) {
		requestID = strings.TrimSpace(parsed.TraceID)
	}

	errCode := strings.ToUpper(strings.TrimSpace(parsed.Code))
	if errCode == "" {
		errCode = strings.ToUpper(strings.TrimSpace(parsed.Error))
	}
	msg := strings.TrimSpace(parsed.Message)
	if msg == "" {
		msg = strings.TrimSpace(parsed.ErrorDesc)
	}
	if msg == "" {
		if status == http.StatusOK && errCode != "" {
			msg = fmt.Sprintf("server returned error code %s", errCode)
		} else {
			msg = fmt.Sprintf("server returned HTTP %d", status)
		}
	}

	details := parsed.Details
	if details == nil && len(parsed.Data) > 0 {
		details = parsed.Data
	}
	withStatus := func(ce *exitcode.CodedError) error {
		ce.HTTPStatus = status
		return ce
	}
	switch errCode {
	case "CREDIT_APPROVAL_REQUIRED", "TASK_BUDGET_EXCEEDED", "CONFIRMATION_REQUIRED", "REMAKE_OVERWRITE_CONFIRM_REQUIRED", "CHARACTER_PRICE_CHANGED":
		return withStatus(exitcode.ConfirmationError(errCode, msg, details, requestID))
	case "CREDIT_INSUFFICIENT", "INSUFFICIENT_CREDITS", "API_KEY_DAILY_LIMIT_EXCEEDED", "SCOPE_FORBIDDEN", "PLAN_FEATURE_NOT_INCLUDED", "PLAN_UPGRADE_REQUIRED", "ACCOUNT_DISABLED", "POLICY_BLOCKED", "FORBIDDEN", "CLI_UPGRADE_REQUIRED", "AI_CONTENT_BLOCKED":
		return withStatus(exitcode.PolicyError(errCode, msg, details, requestID))
	case "AUTH_REQUIRED", "UNAUTHORIZED", "TOKEN_EXPIRED", "TOKEN_REVOKED", "INVALID_API_KEY", "DEVICE_CODE_EXPIRED", "DEVICE_AUTHORIZATION_DENIED":
		return withStatus(exitcode.WithDetails(exitcode.AuthRequired, errCode, msg, details, requestID))
	case "VALIDATION_FAILED", "VALIDATION_ERROR", "BAD_REQUEST", "IDEMPOTENCY_KEY_REQUIRED", "INVALID_ARGUMENT":
		return withStatus(exitcode.WithDetails(exitcode.InvalidArgs, errCode, msg, details, requestID))
	}

	switch status {
	case http.StatusUnauthorized:
		if errCode == "" {
			errCode = "AUTH_REQUIRED"
		}
		return withStatus(exitcode.WithDetails(exitcode.AuthRequired, errCode, msg, details, requestID))
	case http.StatusPaymentRequired, http.StatusForbidden:
		if errCode == "" {
			errCode = "POLICY_BLOCKED"
		}
		return withStatus(exitcode.PolicyError(errCode, msg, details, requestID))
	case http.StatusUpgradeRequired:
		if errCode == "" {
			errCode = "CLI_UPGRADE_REQUIRED"
		}
		return withStatus(exitcode.PolicyError(errCode, msg, details, requestID))
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		if errCode == "" {
			errCode = "INVALID_ARGUMENT"
		}
		return withStatus(exitcode.WithDetails(exitcode.InvalidArgs, errCode, msg, details, requestID))
	default:
		if errCode == "" {
			errCode = fmt.Sprintf("HTTP_%d", status)
		}
		return withStatus(exitcode.WithDetails(exitcode.GeneralError, errCode, msg, details, requestID))
	}
}

// StartDeviceAuth initiates RFC 8628 device authorization.
func (c *Client) StartDeviceAuth(ctx context.Context, req auth.DeviceCodeRequest) (*auth.DeviceCodeResponse, *ResponseMeta, error) {
	var resp auth.DeviceCodeResponse
	meta, err := c.DoJSON(ctx, http.MethodPost, "/v1/auth/device/code", req, &resp, &RequestOptions{SkipAuth: true})
	if err != nil {
		return nil, meta, err
	}
	return &resp, meta, nil
}

// PollDeviceToken polls RFC 8628 device token endpoint and preserves pending/slow_down states.
func (c *Client) PollDeviceToken(ctx context.Context, deviceCode string) (*auth.DeviceTokenResponse, error) {
	payload, err := json.Marshal(map[string]string{"deviceCode": deviceCode})
	if err != nil {
		return nil, err
	}
	reqID := "req-" + uuid.NewString()
	resp, bodyBytes, err := c.sendOnce(ctx, http.MethodPost, "/v1/auth/device/token", payload, "", reqID, &RequestOptions{SkipAuth: true})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var tok auth.DeviceTokenResponse
		if err := decodeSuccessPayload(bodyBytes, &tok); err != nil {
			return nil, exitcode.Wrap(exitcode.GeneralError, "RESPONSE_DECODE_ERROR", "failed to decode device token response", err)
		}
		return &tok, nil
	}

	var parsed apiErrorEnvelope
	_ = json.Unmarshal(bodyBytes, &parsed)
	code := strings.ToLower(strings.TrimSpace(parsed.Error))
	if code == "" {
		code = strings.ToLower(strings.TrimSpace(parsed.Code))
	}
	msg := strings.TrimSpace(parsed.Message)
	if msg == "" {
		msg = strings.TrimSpace(parsed.ErrorDesc)
	}

	switch code {
	case "authorization_pending", "device_authorization_pending":
		return nil, &auth.DevicePollError{Code: "authorization_pending", Message: msg}
	case "slow_down", "device_authorization_slow_down":
		return nil, &auth.DevicePollError{Code: "slow_down", Message: msg}
	case "expired_token", "device_code_expired":
		return nil, &auth.DevicePollError{Code: "expired_token", Message: msg}
	case "access_denied", "device_authorization_denied":
		return nil, &auth.DevicePollError{Code: "access_denied", Message: msg}
	default:
		serverReqID := resolveResponseRequestID(resp.Header.Get(HeaderRequestID), bodyBytes, reqID)
		return nil, mapHTTPError(resp.StatusCode, bodyBytes, serverReqID)
	}
}

// RefreshToken exchanges a refresh token for a fresh CLI access token.
func (c *Client) RefreshToken(ctx context.Context, refreshToken string) (*auth.DeviceTokenResponse, error) {
	var resp auth.DeviceTokenResponse
	_, err := c.DoJSON(ctx, http.MethodPost, "/v1/auth/device/refresh", map[string]string{
		"refreshToken": refreshToken,
	}, &resp, &RequestOptions{SkipAuth: true})
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// LogoutDevice revokes the remote CLI refresh session.
func (c *Client) LogoutDevice(ctx context.Context, refreshToken string) error {
	if strings.TrimSpace(refreshToken) == "" {
		return nil
	}
	_, err := c.DoJSON(ctx, http.MethodPost, "/v1/auth/device/logout", map[string]string{
		"refreshToken": refreshToken,
	}, nil, &RequestOptions{SkipAuth: true})
	return err
}

// IsRetryablePollError reports whether a polling error is transient (network glitch or HTTP 5xx/429).
func IsRetryablePollError(err error) bool {
	if err == nil {
		return false
	}
	var ce *exitcode.CodedError
	if !errors.As(err, &ce) {
		return false
	}
	if ce.HTTPStatus == http.StatusTooManyRequests || (ce.HTTPStatus >= 500 && ce.HTTPStatus < 600) {
		return true
	}
	switch ce.ErrCode {
	case "NETWORK_ERROR", "RESPONSE_READ_ERROR", "REQUEST_TIMEOUT", "RATE_LIMITED":
		return true
	}
	if strings.HasPrefix(ce.ErrCode, "HTTP_5") || ce.ErrCode == "HTTP_429" {
		return true
	}
	return false
}
