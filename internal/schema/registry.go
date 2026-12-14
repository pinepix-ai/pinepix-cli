package schema

import (
	"sort"
	"strings"
)

type ParamSchema struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Required    bool     `json:"required,omitempty"`
	Default     any      `json:"default,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Description string   `json:"description"`
}

type CommandSchema struct {
	Command     string        `json:"command"`
	Summary     string        `json:"summary"`
	Endpoint    string        `json:"endpoint,omitempty"`
	Mutates     bool          `json:"mutates"`
	Billable    bool          `json:"billable"`
	SupportsDry bool          `json:"supportsDryRun"`
	ExitCodes   []int         `json:"exitCodes"`
	Params      []ParamSchema `json:"params,omitempty"`
	Example     string        `json:"example,omitempty"`
}

var registry = map[string]CommandSchema{
	"briefing": {
		Command:     "briefing",
		Summary:     "Fetch runtime briefing: default models, slow-channel discounts, announcements, and CLI upgrade hints.",
		Endpoint:    "GET /v1/open/briefing",
		Mutates:     false,
		Billable:    false,
		SupportsDry: false,
		ExitCodes:   []int{0, 1, 2},
		Example:     "pinepix briefing --output json",
	},
	"auth login": {
		Command:     "auth login",
		Summary:     "Start OAuth 2.0 Device Flow authorization and return deviceCode, userCode, and verificationUriComplete.",
		Endpoint:    "POST /v1/auth/device/code",
		Mutates:     false,
		Billable:    false,
		SupportsDry: false,
		ExitCodes:   []int{0, 1, 2},
		Params: []ParamSchema{
			{Name: "no-browser", Type: "boolean", Default: false, Description: "Do not auto-open the system browser."},
			{Name: "scopes", Type: "string[]", Default: []string{"account:read", "media:read", "media:write", "project:write"}, Description: "Requested minimal OAuth scopes."},
			{Name: "device-label", Type: "string", Description: "Human-readable label shown on the Web approval page."},
		},
		Example: "pinepix auth login --no-browser --output json",
	},
	"auth wait": {
		Command:     "auth wait",
		Summary:     "Block and poll RFC 8628 device token endpoint until approved, denied, expired, or timed out (exit 20).",
		Endpoint:    "POST /v1/auth/device/token",
		Mutates:     true,
		Billable:    false,
		SupportsDry: false,
		ExitCodes:   []int{0, 1, 2, 11, 20},
		Params: []ParamSchema{
			{Name: "device-code", Type: "string", Required: true, Description: "Device code returned by `pinepix auth login`."},
			{Name: "timeout", Type: "duration", Default: "5m", Description: "Maximum wait time before exiting with code 20."},
			{Name: "interval", Type: "duration", Default: "5s", Description: "Initial poll interval."},
		},
		Example: "pinepix auth wait --device-code <code_from_login> --timeout 5m --output json",
	},
	"auth set-key": {
		Command:     "auth set-key",
		Summary:     "Store a Scoped API Key into the OS keychain via stdin or PINEPIX_API_KEY (never via CLI args).",
		Mutates:     true,
		Billable:    false,
		SupportsDry: false,
		ExitCodes:   []int{0, 1, 2},
		Params: []ParamSchema{
			{Name: "from-env", Type: "boolean", Default: false, Description: "Read API key from PINEPIX_API_KEY instead of stdin."},
		},
		Example: "printf '%s' \"$PINEPIX_API_KEY\" | pinepix auth set-key --output json",
	},
	"credits summary": {
		Command:     "credits summary",
		Summary:     "Query personal and team credit accounts (balance, held, available, monthly limit/usage).",
		Endpoint:    "GET /v1/credits",
		Mutates:     false,
		Billable:    false,
		SupportsDry: false,
		ExitCodes:   []int{0, 1, 11, 13},
		Params: []ParamSchema{
			{Name: "details", Type: "boolean", Default: false, Description: "Include detailed credit bucket breakdown."},
		},
		Example: "pinepix credits summary --output json",
	},
	"credits ledger": {
		Command:     "credits ledger",
		Summary:     "List personal or team credit ledger entries with cursor pagination.",
		Endpoint:    "GET /v1/credits/ledger",
		Mutates:     false,
		Billable:    false,
		SupportsDry: false,
		ExitCodes:   []int{0, 1, 2, 11, 13},
		Params: []ParamSchema{
			{Name: "scope", Type: "string", Enum: []string{"self", "team"}, Default: "self", Description: "Ledger scope (mapped to USER | TEAM)."},
			{Name: "direction", Type: "string", Description: "Optional ledger direction filter."},
			{Name: "limit", Type: "integer", Default: 20, Description: "Maximum records to return."},
			{Name: "cursor", Type: "string", Description: "Pagination cursor."},
		},
		Example: "pinepix credits ledger --scope self --limit 20 --output json",
	},
	"model list": {
		Command:     "model list",
		Summary:     "List live model catalog and capabilities from backend.",
		Endpoint:    "GET /v1/open/capabilities",
		Mutates:     false,
		Billable:    false,
		SupportsDry: false,
		ExitCodes:   []int{0, 1, 2},
		Params: []ParamSchema{
			{Name: "type", Type: "string", Enum: []string{"image", "video", "audio"}, Description: "Filter capability type."},
		},
		Example: "pinepix model list --type video --output json",
	},
	"media stage": {
		Command:     "media stage",
		Summary:     "Two-step local media staging (POST /v1/open/assets/stage -> presigned PUT -> POST /v1/open/assets/stage/confirm) returning real assetId (equal to stagingId).",
		Endpoint:    "POST /v1/open/assets/stage + POST /v1/open/assets/stage/confirm",
		Mutates:     true,
		Billable:    false,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 11, 13},
		Params: []ParamSchema{
			{Name: "args", Type: "string[]", Required: true, Description: "One or more local media files (image/*, video/*, audio/*) or HTTP(S) URLs."},
		},
		Example: "pinepix media stage ./product.png ./ref.mp4 --output json",
	},
	"estimate": {
		Command:     "estimate",
		Summary:     "Compute exact credit estimate (including slow-channel pricing) and current balance before submitting billable work.",
		Endpoint:    "POST /v1/open/estimate",
		Mutates:     false,
		Billable:    false,
		SupportsDry: false,
		ExitCodes:   []int{0, 1, 2, 11, 13},
		Params: []ParamSchema{
			{Name: "type", Type: "string", Required: true, Enum: []string{"image", "video", "remove-background"}, Description: "Task category."},
			{Name: "model", Type: "string", Description: "Optional model key."},
			{Name: "channel", Type: "string", Enum: []string{"normal", "standard", "slow"}, Default: "normal", Description: "Execution channel (normal/standard map to NORMAL; slow maps to SLOW); use slow for discounted batch work."},
			{Name: "resolution", Type: "string", Description: "Optional target resolution (e.g. 1K, 2K, 720p, 1080p)."},
			{Name: "aspect-ratio", Type: "string", Description: "Optional aspect ratio (e.g. 1:1, 9:16, 16:9)."},
			{Name: "duration", Type: "integer", Description: "Optional video duration in seconds (mapped to durationSeconds)."},
			{Name: "count", Type: "integer", Description: "Optional output count."},
			{Name: "inputs", Type: "json", Description: "Optional JSON object merged into top-level estimate fields."},
		},
		Example: "pinepix estimate --type video --model seedance-2.0 --channel slow --duration 5 --aspect-ratio 9:16 --output json",
	},
	"image run": {
		Command:     "image run",
		Summary:     "Submit an image generation job with server-enforced credit ceiling protection.",
		Endpoint:    "POST /v1/images/generations",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13, 20},
		Params: []ParamSchema{
			{Name: "prompt", Type: "string", Required: true, Description: "Generation prompt."},
			{Name: "model", Type: "string", Description: "Target image model key."},
			{Name: "resolution", Type: "string", Default: "1K", Description: "Output image resolution (e.g. 1K, 2K, 4K)."},
			{Name: "aspect-ratio", Type: "string", Default: "1:1", Description: "Output aspect ratio (e.g. 1:1, 16:9, 9:16)."},
			{Name: "count", Type: "integer", Default: 1, Description: "Number of images to generate (mapped to n)."},
			{Name: "ref", Type: "string[]", Description: "Staged reference asset IDs (mapped to referenceAssetIds)."},
			{Name: "no-wait", Type: "boolean", Default: false, Description: "Return immediately with jobId without polling."},
			{Name: "timeout", Type: "duration", Default: "5m", Description: "Wait timeout when not using --no-wait."},
		},
		Example: "pinepix image run --prompt \"studio shot of amber glass bottle\" --resolution 2K --aspect-ratio 3:4 --credit-ceiling 50 --output json",
	},
	"image edit": {
		Command:     "image edit",
		Summary:     "Edit an existing staged image with natural-language instructions and optional mask/references.",
		Endpoint:    "POST /v1/images/edits",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13, 20},
		Params: []ParamSchema{
			{Name: "source", Type: "string", Required: true, Description: "Staged source image asset ID (mapped to sourceAssetId)."},
			{Name: "prompt", Type: "string", Required: true, Description: "Edit instruction."},
			{Name: "mask", Type: "string", Description: "Optional staged mask image asset ID (mapped to maskAssetId)."},
			{Name: "model", Type: "string", Description: "Optional image edit model key."},
			{Name: "resolution", Type: "string", Description: "Optional output resolution."},
			{Name: "aspect-ratio", Type: "string", Description: "Optional output aspect ratio."},
			{Name: "count", Type: "integer", Default: 1, Description: "Number of images to generate (mapped to n)."},
			{Name: "ref", Type: "string[]", Description: "Additional reference asset IDs (mapped to referenceAssetIds)."},
			{Name: "no-wait", Type: "boolean", Default: false, Description: "Return immediately with jobId."},
		},
		Example: "pinepix image edit --source 123456789 --prompt \"change background to warm marble\" --resolution 2K --output json",
	},
	"image outpaint": {
		Command:     "image outpaint",
		Summary:     "Expand a staged image canvas to a target aspect ratio.",
		Endpoint:    "POST /v1/images/outpaint",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13, 20},
		Params: []ParamSchema{
			{Name: "source", Type: "string", Required: true, Description: "Staged source image asset ID (mapped to sourceAssetId)."},
			{Name: "aspect-ratio", Type: "string", Required: true, Description: "Target aspect ratio."},
			{Name: "model", Type: "string", Description: "Optional model key."},
			{Name: "resolution", Type: "string", Description: "Optional output resolution."},
			{Name: "prompt", Type: "string", Description: "Optional fill guidance."},
			{Name: "direction", Type: "string", Description: "Optional outpaint direction."},
			{Name: "count", Type: "integer", Default: 1, Description: "Number of images to generate (mapped to n)."},
			{Name: "no-wait", Type: "boolean", Default: false, Description: "Return immediately with jobId."},
		},
		Example: "pinepix image outpaint --source 123456789 --aspect-ratio 16:9 --output json",
	},
	"image remove-bg": {
		Command:     "image remove-bg",
		Summary:     "Remove background from a staged image.",
		Endpoint:    "POST /v1/images/remove-background",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13, 20},
		Params: []ParamSchema{
			{Name: "source", Type: "string", Required: true, Description: "Staged source image asset ID (mapped to assetId)."},
			{Name: "no-wait", Type: "boolean", Default: false, Description: "Return immediately with jobId."},
		},
		Example: "pinepix image remove-bg --source 123456789 --output json",
	},
	"video run": {
		Command:     "video run",
		Summary:     "Submit a video generation job (supports --channel slow, --resolution, reference frames, --no-wait, and credit ceiling HITL).",
		Endpoint:    "POST /v1/videos/generations",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13, 20},
		Params: []ParamSchema{
			{Name: "prompt", Type: "string", Required: true, Description: "Video generation prompt."},
			{Name: "model", Type: "string", Description: "Target video model key (e.g. seedance, happywan, minimax-h3, grok)."},
			{Name: "duration", Type: "integer", Default: 5, Description: "Duration in seconds (mapped to durationSeconds)."},
			{Name: "aspect-ratio", Type: "string", Default: "9:16", Description: "Aspect ratio (e.g. 9:16, 16:9)."},
			{Name: "resolution", Type: "string", Description: "Optional output resolution (e.g. 720p, 1080p)."},
			{Name: "channel", Type: "string", Enum: []string{"normal", "standard", "slow"}, Default: "normal", Description: "Execution channel (normal/standard map to NORMAL; slow maps to SLOW); use slow for discounted off-peak generation."},
			{Name: "first-frame", Type: "string", Description: "Staged first-frame image asset ID (mapped to firstFrameAssetId)."},
			{Name: "last-frame", Type: "string", Description: "Staged last-frame image asset ID (mapped to lastFrameAssetId)."},
			{Name: "ref", Type: "string[]", Description: "Additional reference asset IDs (mapped to referenceAssetIds)."},
			{Name: "no-wait", Type: "boolean", Default: false, Description: "Return immediately with jobId without waiting."},
			{Name: "timeout", Type: "duration", Default: "10m", Description: "Wait timeout when not using --no-wait."},
		},
		Example: "pinepix video run --prompt \"cinematic pan\" --resolution 1080p --channel slow --first-frame 123456789 --no-wait --output json",
	},
	"voice list": {
		Command:     "voice list",
		Summary:     "List available dubbing voices.",
		Endpoint:    "GET /v1/videos/dub/voices",
		Mutates:     false,
		Billable:    false,
		SupportsDry: false,
		ExitCodes:   []int{0, 1, 11, 13},
		Example:     "pinepix voice list --output json",
	},
	"voice dub": {
		Command:     "voice dub",
		Summary:     "Submit a video dubbing or voice synthesis job via /v1/videos/dub.",
		Endpoint:    "POST /v1/videos/dub",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13, 20},
		Params: []ParamSchema{
			{Name: "voice-id", Type: "string", Required: true, Description: "Voice identifier from `pinepix voice list`."},
			{Name: "video", Type: "string", Description: "Optional staged video asset ID to dub (mapped to videoAssetId)."},
			{Name: "text", Type: "string", Description: "Speech script text."},
			{Name: "no-wait", Type: "boolean", Default: false, Description: "Return immediately with jobId."},
		},
		Example: "pinepix voice dub --video 123456789 --voice-id v_cn_01 --text \"欢迎使用 PinePix\" --output json",
	},
	"voice tts": {
		Command:     "voice tts",
		Summary:     "Compatibility alias for voice dubbing via /v1/videos/dub (prefer `pinepix voice dub`).",
		Endpoint:    "POST /v1/videos/dub",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13, 20},
		Params: []ParamSchema{
			{Name: "voice-id", Type: "string", Required: true, Description: "Voice identifier from `pinepix voice list`."},
			{Name: "text", Type: "string", Required: true, Description: "Text content to synthesize."},
			{Name: "video", Type: "string", Description: "Optional staged video asset ID (mapped to videoAssetId)."},
			{Name: "no-wait", Type: "boolean", Default: false, Description: "Return immediately with jobId."},
		},
		Example: "pinepix voice tts --voice-id v_cn_01 --text \"欢迎使用 PinePix\" --output json",
	},
	"job watch": {
		Command:     "job watch",
		Summary:     "Poll an async job until terminal status or timeout (exit 20; resume with same jobId).",
		Endpoint:    "GET /v1/jobs/{id}",
		Mutates:     false,
		Billable:    false,
		SupportsDry: false,
		ExitCodes:   []int{0, 1, 2, 11, 20},
		Params: []ParamSchema{
			{Name: "jobId", Type: "string", Required: true, Description: "Job ID to poll."},
			{Name: "interval", Type: "duration", Default: "3s", Description: "Polling interval."},
			{Name: "timeout", Type: "duration", Default: "10m", Description: "Maximum wait duration before returning exit code 20."},
		},
		Example: "pinepix job watch job_123 --timeout 10m --output json",
	},
	"job download": {
		Command:     "job download",
		Summary:     "Download a completed job output atomically to disk with non-empty SHA-256 verification (auto-resolves assetId via GET /v1/assets/{assetId}/download when downloadUrl is absent).",
		Endpoint:    "GET /v1/jobs/{id} + GET /v1/assets/{assetId}/download",
		Mutates:     true,
		Billable:    false,
		SupportsDry: false,
		ExitCodes:   []int{0, 1, 2, 11, 20},
		Params: []ParamSchema{
			{Name: "jobId", Type: "string", Required: true, Description: "Completed job ID."},
			{Name: "out", Type: "string", Required: true, Description: "Local output file path."},
			{Name: "asset-id", Type: "string", Description: "Explicit output asset ID to download via /v1/assets/{assetId}/download (for multi-asset jobs)."},
		},
		Example: "pinepix job download job_123 --out ./output.mp4 --output json",
	},
	"remake run": {
		Command:     "remake run",
		Summary:     "Run PinePix managed viral-video remake workflow from staged reference video and product images.",
		Endpoint:    "POST /v1/remakes",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13, 20},
		Params: []ParamSchema{
			{Name: "ref-video", Type: "string", Required: true, Description: "Staged reference video ID or URL."},
			{Name: "product-image", Type: "string[]", Required: true, Description: "One or more staged product image IDs or URLs."},
			{Name: "mode", Type: "string", Enum: []string{"managed", "manual"}, Default: "managed", Description: "Remake mode."},
			{Name: "no-wait", Type: "boolean", Default: false, Description: "Return immediately with jobId."},
		},
		Example: "pinepix remake run --ref-video stg_vid --product-image stg_img --credit-ceiling 120 --output json",
	},
	"translate run": {
		Command:     "translate run",
		Summary:     "Run multi-speaker video translation and lip-sync workflow.",
		Endpoint:    "POST /v1/video-translations",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13, 20},
		Params: []ParamSchema{
			{Name: "video", Type: "string", Required: true, Description: "Staged source video ID or URL."},
			{Name: "target-lang", Type: "string", Required: true, Description: "Target language code (e.g. en, es, ja)."},
			{Name: "lip-sync", Type: "boolean", Default: true, Description: "Enable lip-sync alignment."},
			{Name: "no-wait", Type: "boolean", Default: false, Description: "Return immediately with jobId."},
		},
		Example: "pinepix translate run --video stg_vid --target-lang en --lip-sync --output json",
	},
	"pdp plan": {
		Command:     "pdp plan",
		Summary:     "Generate an e-commerce PDP visual plan from product assets and selling points.",
		Endpoint:    "POST /v1/product-plans",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13},
		Params: []ParamSchema{
			{Name: "product-image", Type: "string[]", Required: true, Description: "Staged product image IDs or URLs."},
			{Name: "brief", Type: "string", Required: true, Description: "Product brief and target audience."},
		},
		Example: "pinepix pdp plan --product-image stg_img --brief \"vitamin C serum for sensitive skin\" --output json",
	},
	"drama init": {
		Command:     "drama init",
		Summary:     "Scaffold a local Markdown source-of-truth directory for a multi-episode PinePix drama project.",
		Mutates:     true,
		Billable:    false,
		SupportsDry: false,
		ExitCodes:   []int{0, 1, 2},
		Params: []ParamSchema{
			{Name: "dir", Type: "string", Required: true, Description: "Target local directory for the drama workspace."},
			{Name: "title", Type: "string", Required: true, Description: "Drama project title."},
		},
		Example: "pinepix drama init --dir ./my-drama --title \"星海回响\" --output json",
	},
}

func List() []CommandSchema {
	keys := make([]string, 0, len(registry))
	for k := range registry {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]CommandSchema, 0, len(keys))
	for _, k := range keys {
		out = append(out, registry[k])
	}
	return out
}

func Lookup(args []string) (CommandSchema, bool) {
	key := strings.ToLower(strings.TrimSpace(strings.Join(args, " ")))
	s, ok := registry[key]
	return s, ok
}
