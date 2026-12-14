package api

import "encoding/json"

type BriefingResponse struct {
	MinCLIVersion   string            `json:"minCliVersion,omitempty"`
	RecommendedCLI  string            `json:"recommendedCliVersion,omitempty"`
	UpgradeHint     string            `json:"upgradeHint,omitempty"`
	DefaultModels   map[string]string `json:"defaultModels,omitempty"`
	SlowChannel     *SlowChannelInfo  `json:"slowChannel,omitempty"`
	Announcements   []string          `json:"announcements,omitempty"`
	ServerTimestamp string            `json:"serverTimestamp,omitempty"`
}

type SlowChannelInfo struct {
	Enabled         bool   `json:"enabled"`
	DiscountSummary string `json:"discountSummary,omitempty"`
	RecommendedFor  string `json:"recommendedFor,omitempty"`
}

type AccountInfo struct {
	UserID       string   `json:"userId"`
	DisplayName  string   `json:"displayName,omitempty"`
	AccountType  string   `json:"accountType,omitempty"` // personal | team_owner | team_member
	PlanTier     string   `json:"planTier,omitempty"`
	TeamID       string   `json:"teamId,omitempty"`
	TeamName     string   `json:"teamName,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	RechargeURL  string   `json:"rechargeUrl,omitempty"`
	AdminContact string   `json:"adminContact,omitempty"`
}

type CreditSummary struct {
	AccountType             string          `json:"accountType,omitempty"`
	CurrentAvailableCredits int64           `json:"currentAvailableCredits"`
	FrozenCredits           int64           `json:"frozenCredits,omitempty"`
	DailyLimit              *int64          `json:"dailyLimit,omitempty"`
	DailyUsed               *int64          `json:"dailyUsed,omitempty"`
	RechargeURL             string          `json:"rechargeUrl,omitempty"`
	Details                 json.RawMessage `json:"details,omitempty"`
}

type StageAssetRequest struct {
	Filename    string `json:"filename,omitempty"`
	SourceURL   string `json:"sourceUrl,omitempty"`
	ContentType string `json:"contentType,omitempty"`
	SizeBytes   int64  `json:"sizeBytes,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
}

type StageAssetTicket struct {
	StagingID   string            `json:"stagingId"`
	UploadURL   string            `json:"uploadUrl,omitempty"`
	Method      string            `json:"method,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	AssetURL    string            `json:"assetUrl,omitempty"`
	ContentType string            `json:"contentType,omitempty"`
	Metadata    map[string]any    `json:"metadata,omitempty"`
}

type StagedAssetResult struct {
	StagingID   string         `json:"stagingId"`
	Source      string         `json:"source"`
	ContentType string         `json:"contentType,omitempty"`
	SizeBytes   int64          `json:"sizeBytes,omitempty"`
	SHA256      string         `json:"sha256,omitempty"`
	AssetURL    string         `json:"assetUrl,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

type EstimateRequest struct {
	Type    string         `json:"type"`
	Model   string         `json:"model,omitempty"`
	Channel string         `json:"channel,omitempty"`
	Inputs  map[string]any `json:"inputs,omitempty"`
}

type EstimateResponse struct {
	Type                    string `json:"type"`
	Model                   string `json:"model,omitempty"`
	Channel                 string `json:"channel,omitempty"`
	EstimatedCredits        int64  `json:"estimatedCredits"`
	CurrentAvailableCredits int64  `json:"currentAvailableCredits"`
	MinimumCreditCeiling    int64  `json:"minimumCreditCeiling,omitempty"`
	SlowChannelCredits      *int64 `json:"slowChannelCredits,omitempty"`
	RechargeURL             string `json:"rechargeUrl,omitempty"`
	ConfirmationRequired    bool   `json:"confirmationRequired,omitempty"`
}

type Job struct {
	JobID       string          `json:"jobId"`
	Type        string          `json:"type,omitempty"`
	Status      string          `json:"status"` // QUEUED | RUNNING | SUCCEEDED | FAILED | CANCELLED
	Progress    int             `json:"progress,omitempty"`
	Model       string          `json:"model,omitempty"`
	Channel     string          `json:"channel,omitempty"`
	CreditsUsed int64           `json:"creditsUsed,omitempty"`
	DownloadURL string          `json:"downloadUrl,omitempty"`
	Outputs     json.RawMessage `json:"outputs,omitempty"`
	ErrorCode   string          `json:"errorCode,omitempty"`
	ErrorMsg    string          `json:"errorMessage,omitempty"`
	CreatedAt   string          `json:"createdAt,omitempty"`
	UpdatedAt   string          `json:"updatedAt,omitempty"`
}

func (j *Job) IsTerminal() bool {
	if j == nil {
		return false
	}
	switch j.Status {
	case "SUCCEEDED", "FAILED", "CANCELLED", "COMPLETED":
		return true
	default:
		return false
	}
}

type DownloadResult struct {
	JobID        string `json:"jobId,omitempty"`
	Path         string `json:"path"`
	BytesWritten int64  `json:"bytesWritten"`
	SHA256       string `json:"sha256"`
	ContentType  string `json:"contentType,omitempty"`
}
