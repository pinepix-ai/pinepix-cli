package api

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

type BriefingResponse struct {
	MinCLIVersion   string            `json:"minCliVersion,omitempty"`
	RecommendedCLI  string            `json:"recommendedCliVersion,omitempty"`
	UpgradeHint     string            `json:"upgradeHint,omitempty"`
	DefaultModels   map[string]string `json:"defaultModels,omitempty"`
	Announcements   []string          `json:"announcements,omitempty"`
	ServerTimestamp string            `json:"serverTimestamp,omitempty"`
}

// CapabilitiesResponse aligns with GET /v1/open/capabilities (only the fields the CLI selects models by).
type CapabilitiesResponse struct {
	Models []ModelCapability `json:"models"`
}

type ModelCapability struct {
	Code   string `json:"code"`
	Limits struct {
		MaskEdit           bool `json:"maskEdit"`
		MaxReferenceImages int  `json:"maxReferenceImages"`
	} `json:"limits"`
}

// UserProfile aligns with GET /v1/me.
type UserProfile struct {
	ID          string   `json:"id"`
	DisplayName string   `json:"displayName,omitempty"`
	AvatarURL   string   `json:"avatarUrl,omitempty"`
	Locale      string   `json:"locale,omitempty"`
	Timezone    string   `json:"timezone,omitempty"`
	Roles       []string `json:"roles,omitempty"`
	CreatedAt   string   `json:"createdAt,omitempty"`
}

// CreditAccountView represents a personal or team credit ledger account.
type CreditAccountView struct {
	AccountID   string `json:"accountId"`
	OwnerType   string `json:"ownerType,omitempty"`
	OwnerID     string `json:"ownerId,omitempty"`
	Balance     int64  `json:"balance"`
	Held        int64  `json:"held"`
	Available   int64  `json:"available"`
	TotalEarned int64  `json:"totalEarned"`
	TotalSpent  int64  `json:"totalSpent"`
}

// TeamCreditView represents team credit quota and account details in GET /v1/credits.
type TeamCreditView struct {
	TeamID       string             `json:"teamId"`
	Account      *CreditAccountView `json:"account,omitempty"`
	MonthlyLimit *int64             `json:"monthlyLimit,omitempty"`
	MonthlyUsed  *int64             `json:"monthlyUsed,omitempty"`
	Period       string             `json:"period,omitempty"`
}

// CreditSummary aligns with GET /v1/credits.
type CreditSummary struct {
	Personal *CreditAccountView `json:"personal,omitempty"`
	Team     *TeamCreditView    `json:"team,omitempty"`
}

// StageAssetRequest aligns with POST /v1/open/assets/stage.
type StageAssetRequest struct {
	Kind      string `json:"kind,omitempty"` // IMAGE | VIDEO | AUDIO
	FileName  string `json:"fileName,omitempty"`
	MimeType  string `json:"mimeType,omitempty"`
	ByteSize  int64  `json:"byteSize,omitempty"`
	SourceURL string `json:"sourceUrl,omitempty"`
}

// StageAssetTicket aligns with POST /v1/open/assets/stage response data.
type StageAssetTicket struct {
	StorageKey  string            `json:"storageKey,omitempty"`
	MaxBytes    int64             `json:"maxBytes,omitempty"`
	ExpiresAt   string            `json:"expiresAt,omitempty"`
	UploadURL   string            `json:"uploadUrl,omitempty"`
	Method      string            `json:"method,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	StagingID   string            `json:"stagingId,omitempty"`
	AssetURL    string            `json:"assetUrl,omitempty"`
	ContentType string            `json:"contentType,omitempty"`
	Metadata    map[string]any    `json:"metadata,omitempty"`
}

// StageAssetConfirmRequest aligns with POST /v1/open/assets/stage/confirm.
type StageAssetConfirmRequest struct {
	Kind       string `json:"kind"`
	StorageKey string `json:"storageKey"`
	MimeType   string `json:"mimeType"`
	ByteSize   int64  `json:"byteSize"`
	SHA256     string `json:"sha256,omitempty"`
	Title      string `json:"title,omitempty"`
}

// AssetView aligns with POST /v1/open/assets/stage/confirm response data.
type AssetView struct {
	ID         string `json:"id"`
	Kind       string `json:"kind,omitempty"`
	Title      string `json:"title,omitempty"`
	URL        string `json:"url,omitempty"`
	Width      *int   `json:"width,omitempty"`
	Height     *int   `json:"height,omitempty"`
	DurationMs *int64 `json:"durationMs,omitempty"`
	MimeType   string `json:"mimeType,omitempty"`
	ByteSize   *int64 `json:"byteSize,omitempty"`
	CreatedAt  string `json:"createdAt,omitempty"`
}

// StagedAssetResult is returned by `pinepix media stage`; StagingID equals AssetID (real snowflake ID).
type StagedAssetResult struct {
	StagingID   string         `json:"stagingId"`
	AssetID     string         `json:"assetId"`
	Kind        string         `json:"kind,omitempty"`
	StorageKey  string         `json:"storageKey,omitempty"`
	Source      string         `json:"source"`
	MimeType    string         `json:"mimeType,omitempty"`
	ContentType string         `json:"contentType,omitempty"`
	SizeBytes   int64          `json:"sizeBytes,omitempty"`
	SHA256      string         `json:"sha256,omitempty"`
	AssetURL    string         `json:"assetUrl,omitempty"`
	Width       *int           `json:"width,omitempty"`
	Height      *int           `json:"height,omitempty"`
	DurationMs  *int64         `json:"durationMs,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

// AssetDownloadResponse aligns with GET /v1/assets/{assetId}/download.
type AssetDownloadResponse struct {
	DownloadURL string `json:"downloadUrl"`
	URL         string `json:"url,omitempty"`
	CDNURL      string `json:"cdnUrl,omitempty"`
	ExpiresAt   string `json:"expiresAt,omitempty"`
	FileName    string `json:"fileName,omitempty"`
}

// EstimateRequest aligns with POST /v1/open/estimate.
type EstimateRequest struct {
	Type                  string `json:"type"`
	Model                 string `json:"model,omitempty"`
	Channel               string `json:"channel,omitempty"`
	Resolution            string `json:"resolution,omitempty"`
	AspectRatio           string `json:"aspectRatio,omitempty"`
	DurationSeconds       int    `json:"durationSeconds,omitempty"`
	Count                 int    `json:"count,omitempty"`
	AssetID               string `json:"assetId,omitempty"`
	Provider              string `json:"provider,omitempty"`
	SubtitleSource        string `json:"subtitleSource,omitempty"`
	EraseOriginalSubtitle *bool  `json:"eraseOriginalSubtitle,omitempty"`
	BurnSubtitle          *bool  `json:"burnSubtitle,omitempty"`
	EnableLipsync         *bool  `json:"enableLipsync,omitempty"`
}

// AsyncAiTask aligns with GET /v1/ai-tasks/{id} used by PDP planning and other async LLM tasks.
// The server names the identifier "taskId"; ID mirrors it so existing `id` consumers keep working.
type AsyncAiTask struct {
	ID           string          `json:"id"`
	TaskID       string          `json:"taskId"`
	TaskType     string          `json:"taskType,omitempty"`
	Status       string          `json:"status"`
	Result       json.RawMessage `json:"result,omitempty"`
	ErrorCode    string          `json:"errorCode,omitempty"`
	ErrorMessage string          `json:"errorMessage,omitempty"`
	CreatedAt    string          `json:"createdAt,omitempty"`
	UpdatedAt    string          `json:"updatedAt,omitempty"`
}

func (t *AsyncAiTask) UnmarshalJSON(data []byte) error {
	type taskAlias AsyncAiTask
	var raw taskAlias
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*t = AsyncAiTask(raw)
	if t.TaskID == "" {
		t.TaskID = t.ID
	}
	t.ID = t.TaskID
	return nil
}

// Succeeded reports whether the task finished with a result.
func (t *AsyncAiTask) Succeeded() bool {
	return t != nil && isSuccessStatus(t.Status)
}

func (t *AsyncAiTask) IsTerminal() bool {
	if t == nil {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(t.Status)) {
	case "SUCCEEDED", "FAILED", "CANCELLED", "COMPLETED":
		return true
	default:
		return false
	}
}

type EstimateResponse struct {
	Type                    string `json:"type,omitempty"`
	Model                   string `json:"model,omitempty"`
	Channel                 string `json:"channel,omitempty"`
	EstimatedCredits        int64  `json:"estimatedCredits"`
	CurrentAvailableCredits int64  `json:"currentAvailableCredits"`
	MinimumCreditCeiling    int64  `json:"minimumCreditCeiling,omitempty"`
	RechargeURL             string `json:"rechargeUrl,omitempty"`
	ConfirmationRequired    bool   `json:"confirmationRequired,omitempty"`
}

func isSuccessStatus(status string) bool {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "SUCCEEDED", "COMPLETED":
		return true
	default:
		return false
	}
}

// Job aligns with GET /v1/jobs/{id} (JobView uses "id" while remaining compatible with "jobId").
type Job struct {
	ID                string          `json:"id,omitempty"`
	JobID             string          `json:"jobId"`
	Type              string          `json:"type,omitempty"`
	Status            string          `json:"status"` // PENDING | SUBMITTING | RUNNING | NEEDS_RECONCILE | SUCCEEDED | FAILED | CANCELLED
	Progress          int             `json:"progress,omitempty"`
	Stage             string          `json:"stage,omitempty"`
	BizType           string          `json:"bizType,omitempty"`
	BizID             string          `json:"bizId,omitempty"`
	ParentJobID       string          `json:"parentJobId,omitempty"`
	Input             json.RawMessage `json:"input,omitempty"`
	Model             string          `json:"model,omitempty"`
	Channel           string          `json:"channel,omitempty"`
	Credits           *int64          `json:"credits,omitempty"`
	EstimatedSeconds  *int            `json:"estimatedSeconds,omitempty"`
	Cancellable       *bool           `json:"cancellable,omitempty"`
	CancelRequestedAt string          `json:"cancelRequestedAt,omitempty"`
	DownloadURL       string          `json:"downloadUrl,omitempty"`
	Result            json.RawMessage `json:"result,omitempty"`
	Outputs           json.RawMessage `json:"outputs,omitempty"`
	ErrorCode         string          `json:"errorCode,omitempty"`
	ErrorMsg          string          `json:"errorMessage,omitempty"`
	CreatedAt         string          `json:"createdAt,omitempty"`
	StartedAt         string          `json:"startedAt,omitempty"`
	FinishedAt        string          `json:"finishedAt,omitempty"`
	UpdatedAt         string          `json:"updatedAt,omitempty"`
}

func (j *Job) UnmarshalJSON(data []byte) error {
	type jobAlias Job
	var raw struct {
		jobAlias
		LegacyError string `json:"error"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*j = Job(raw.jobAlias)
	if j.JobID == "" && j.ID != "" {
		j.JobID = j.ID
	}
	if j.ID == "" && j.JobID != "" {
		j.ID = j.JobID
	}
	if j.ErrorMsg == "" && raw.LegacyError != "" {
		j.ErrorMsg = raw.LegacyError
	}
	if j.Status != "" {
		j.Status = strings.ToUpper(strings.TrimSpace(j.Status))
	}
	return nil
}

// Succeeded reports whether the job finished with a result.
func (j *Job) Succeeded() bool {
	return j != nil && isSuccessStatus(j.Status)
}

func (j *Job) IsTerminal() bool {
	if j == nil {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(j.Status)) {
	case "SUCCEEDED", "FAILED", "CANCELLED", "COMPLETED":
		return true
	default:
		return false
	}
}

// FirstAssetID extracts the primary output asset ID from Job.Result (or fallback Job.Outputs).
func (j *Job) FirstAssetID() string {
	ids := j.AllAssetIDs()
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

// AllAssetIDs extracts all unique output asset IDs from Job.Result and Job.Outputs in deterministic order.
func (j *Job) AllAssetIDs() []string {
	if j == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	add := func(id string) {
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	for _, id := range extractAllAssetIDs(j.Result) {
		add(id)
	}
	for _, id := range extractAllAssetIDs(j.Outputs) {
		add(id)
	}
	return out
}

func extractAllAssetIDs(raw json.RawMessage) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil || len(obj) == 0 {
		return nil
	}
	var out []string
	singleKeys := []string{
		"assetId",
		"videoAssetId",
		"outputAssetId",
		"imageAssetId",
		"audioAssetId",
	}
	for _, k := range singleKeys {
		if id := anyToNonEmptyString(obj[k]); id != "" {
			out = append(out, id)
		}
	}
	listKeys := []string{
		"assetIds",
		"imageAssetIds",
		"videoAssetIds",
		"outputAssetIds",
	}
	for _, k := range listKeys {
		if items, ok := obj[k].([]any); ok {
			for _, item := range items {
				if id := anyToNonEmptyString(item); id != "" {
					out = append(out, id)
				}
			}
		}
	}
	objectListKeys := []string{"assets", "outputs", "items"}
	for _, k := range objectListKeys {
		if items, ok := obj[k].([]any); ok {
			for _, item := range items {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if id := anyToNonEmptyString(m["id"]); id != "" {
					out = append(out, id)
				} else if id := anyToNonEmptyString(m["assetId"]); id != "" {
					out = append(out, id)
				}
			}
		}
	}
	return out
}

func anyToNonEmptyString(v any) string {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	case json.Number:
		s := strings.TrimSpace(val.String())
		if s == "" {
			return ""
		}
		if _, err := strconv.ParseInt(s, 10, 64); err == nil {
			return s
		}
		if _, err := strconv.ParseUint(s, 10, 64); err == nil {
			return s
		}
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
	}
	return ""
}

type DownloadResult struct {
	JobID        string `json:"jobId,omitempty"`
	AssetID      string `json:"assetId,omitempty"`
	Path         string `json:"path"`
	BytesWritten int64  `json:"bytesWritten"`
	SHA256       string `json:"sha256"`
	ContentType  string `json:"contentType,omitempty"`
}

// TaskListResponse aligns with GET /v1/open/tasks.
type TaskListResponse struct {
	Items []TaskListItem `json:"items"`
}

// TaskListItem is one attributed multi-job task summary.
type TaskListItem struct {
	TaskKey    string `json:"taskKey"`
	JobCount   int    `json:"jobCount"`
	FirstJobAt string `json:"firstJobAt,omitempty"`
	LastJobAt  string `json:"lastJobAt,omitempty"`
}

// TaskBillingResponse aligns with GET /v1/open/tasks/billing.
type TaskBillingResponse struct {
	TaskKey             string              `json:"taskKey"`
	TotalJobs           int                 `json:"totalJobs"`
	SucceededJobs       int                 `json:"succeededJobs"`
	FailedJobs          int                 `json:"failedJobs"`
	CancelledJobs       int                 `json:"cancelledJobs"`
	ActiveJobs          int                 `json:"activeJobs"`
	ActiveHeldCredits   int64               `json:"activeHeldCredits"`
	CapturedCredits     int64               `json:"capturedCredits"`
	ReleasedHoldCredits int64               `json:"releasedHoldCredits"`
	ReversedCredits     int64               `json:"reversedCredits"`
	NetSpentCredits     int64               `json:"netSpentCredits"`
	Truncated           bool                `json:"truncated"`
	ByType              []TaskBillingByType `json:"byType"`
	Jobs                []TaskBillingJob    `json:"jobs"`
}

// TaskBillingByType aggregates billing for one job type under a task key.
type TaskBillingByType struct {
	Type              string `json:"type"`
	JobCount          int    `json:"jobCount"`
	ActiveHeldCredits int64  `json:"activeHeldCredits"`
	CapturedCredits   int64  `json:"capturedCredits"`
	ReversedCredits   int64  `json:"reversedCredits"`
	NetSpentCredits   int64  `json:"netSpentCredits"`
}

// TaskBillingJob is one job row in a task billing reconciliation.
type TaskBillingJob struct {
	JobID               string `json:"jobId"`
	ParentJobID         string `json:"parentJobId,omitempty"`
	Type                string `json:"type,omitempty"`
	Status              string `json:"status,omitempty"`
	BizType             string `json:"bizType,omitempty"`
	BizID               string `json:"bizId,omitempty"`
	ModelCode           string `json:"modelCode,omitempty"`
	HoldAmount          int64  `json:"holdAmount"`
	ActiveHeldCredits   int64  `json:"activeHeldCredits"`
	CapturedCredits     int64  `json:"capturedCredits"`
	ReleasedHoldCredits int64  `json:"releasedHoldCredits"`
	ReversedCredits     int64  `json:"reversedCredits"`
	NetSpentCredits     int64  `json:"netSpentCredits"`
	JobDeleted          bool   `json:"jobDeleted"`
	CreatedAt           string `json:"createdAt,omitempty"`
	FinishedAt          string `json:"finishedAt,omitempty"`
}
