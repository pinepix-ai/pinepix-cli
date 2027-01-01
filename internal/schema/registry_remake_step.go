package schema

var (
	remakeIDParam = ParamSchema{Name: "remakeId", Type: "string", Required: true, Description: "Step-by-step remake project ID."}
	segmentParam  = ParamSchema{Name: "segment", Type: "string", Required: true, Description: "Segment ID from remake step get."}
	segmentsParam = ParamSchema{Name: "segment", Type: "string[]", Description: "Segment IDs (default: all)."}
)

func remakeWaitParams(timeout string) []ParamSchema {
	return []ParamSchema{
		{Name: "no-wait", Type: "boolean", Default: false, Description: "Return immediately with jobId."},
		{Name: "timeout", Type: "duration", Default: timeout, Description: "Maximum wait duration before exiting with code 20."},
		{Name: "interval", Type: "duration", Default: "5s", Description: "Polling interval."},
	}
}

func remakeSettingParams(videoModelRequired bool) []ParamSchema {
	return []ParamSchema{
		{Name: "video-model", Type: "string", Required: videoModelRequired, Description: "Video model code from remake step options."},
		{Name: "resolution", Type: "string", Description: "Video resolution (e.g. 720p)."},
		{Name: "aspect-ratio", Type: "string", Description: "Aspect ratio (server default 9:16)."},
		{Name: "image-model", Type: "string", Description: "Storyboard image model code; storyboards are unavailable without it."},
		{Name: "channel", Type: "string", Enum: []string{"normal"}, Description: "Video channel."},
		{Name: "voice-id", Type: "string", Description: "Voice ID for the whole video; cannot be combined with no-dialogue."},
		{Name: "burn-subtitle", Type: "boolean", Default: false, Description: "Burn voiceover subtitles into the final video."},
		{Name: "no-dialogue", Type: "boolean", Default: false, Description: "Produce a video without voiceover."},
	}
}

func params(groups ...[]ParamSchema) []ParamSchema {
	var out []ParamSchema
	for _, group := range groups {
		out = append(out, group...)
	}
	return out
}

var remakeStepRegistry = map[string]CommandSchema{
	"remake step options": {
		Command:   "remake step options",
		Summary:   "List remake video models and the default storyboard image model.",
		Endpoint:  "GET /v1/remakes/options",
		ExitCodes: []int{0, 1, 11, 13},
		Example:   "pinepix remake step options --output json",
	},
	"remake step people": {
		Command:     "remake step people",
		Summary:     "Identify the people in a reference video (free, daily limit applies).",
		Endpoint:    "POST /v1/remakes/source-people",
		Mutates:     true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 11, 13, 20},
		Params: params([]ParamSchema{
			{Name: "source-asset", Type: "string", Required: true, Description: "Reference video asset ID."},
			{Name: "language", Type: "string", Description: "Description language; use the same value as remake step create."},
			{Name: "refresh", Type: "boolean", Default: false, Description: "Ignore the cached result."},
		}, remakeWaitParams("10m")),
		Example: "pinepix remake step people --source-asset 123456 --language en --output json",
	},
	"remake step create": {
		Command:     "remake step create",
		Summary:     "Create a step-by-step remake from a staged video or Douyin link. Spends no credits.",
		Endpoint:    "POST /v1/remakes",
		Mutates:     true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 11, 13, 20},
		Params: params([]ParamSchema{
			{Name: "source-asset", Type: "string", Description: "Reference video asset ID (exactly one of source-asset or link)."},
			{Name: "link", Type: "string", Description: "Douyin share text, link, or video ID."},
			{Name: "language", Type: "string", Required: true, Description: "Voiceover language code (e.g. en)."},
			{Name: "title", Type: "string", Description: "Optional project title."},
			{Name: "product-id", Type: "string", Description: "Product library ID to feature."},
			{Name: "country", Type: "string", Description: "Target country code."},
			{Name: "character", Type: "string[]", Description: "Replacement as <characterId>[=<personId>], e.g. 123=P1 (repeatable, max 6). Fixed after creation."},
			{Name: "environment", Type: "string[]", Description: "Background reference image asset IDs (max 3). Fixed after creation."},
		}, remakeSettingParams(true), remakeWaitParams("10m")),
		Example: "pinepix remake step create --source-asset 123456 --language en --video-model <code> --product-id 789 --character 321=P1 --output json",
	},
	"remake step list": {
		Command:   "remake step list",
		Summary:   "List all remakes, both managed and step-by-step (see the managed field).",
		Endpoint:  "GET /v1/remakes",
		ExitCodes: []int{0, 1, 2, 11, 13},
		Params: []ParamSchema{
			{Name: "limit", Type: "integer", Default: 20, Description: "Maximum remake projects."},
			{Name: "cursor", Type: "string", Description: "Pagination cursor."},
		},
		Example: "pinepix remake step list --output json",
	},
	"remake step get": {
		Command:   "remake step get",
		Summary:   "Fetch a remake with its analysis, script, segments, and versions.",
		Endpoint:  "GET /v1/remakes/{id}",
		ExitCodes: []int{0, 1, 2, 11, 13},
		Params:    []ParamSchema{remakeIDParam},
		Example:   "pinepix remake step get 123456 --output json",
	},
	"remake step settings": {
		Command:     "remake step settings",
		Summary:     "Change generation settings of a step-by-step remake.",
		Endpoint:    "PATCH /v1/remakes/{id}/settings",
		Mutates:     true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 11, 13},
		Params: params([]ParamSchema{remakeIDParam}, remakeSettingParams(false), []ParamSchema{
			{Name: "clear-image-model", Type: "boolean", Default: false, Description: "Stop using storyboards."},
		}),
		Example: "pinepix remake step settings 123456 --channel normal --output json",
	},
	"remake step quote": {
		Command:   "remake step quote",
		Summary:   "Quote the remaining storyboard and video credits per segment. Available once the script exists.",
		Endpoint:  "POST /v1/remakes/{id}/quote",
		ExitCodes: []int{0, 1, 2, 11, 13},
		Params: []ParamSchema{
			remakeIDParam, segmentsParam,
			{Name: "channel", Type: "string", Enum: []string{"normal"}, Description: "Quote for this video channel."},
		},
		Example: "pinepix remake step quote 123456 --output json",
	},
	"remake step erase": {
		Command:     "remake step erase",
		Summary:     "Optional: erase subtitles from the reference video before analysis.",
		Endpoint:    "POST /v1/remakes/{id}/erase",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13, 20},
		Params: params([]ParamSchema{
			remakeIDParam,
			{Name: "method", Type: "string", Enum: []string{"AUTO", "AUTO_AREA", "CUSTOM"}, Description: "Erase method."},
			{Name: "model", Type: "string", Enum: []string{"STANDARD", "AREA"}, Description: "Erase model."},
			{Name: "area", Type: "json", Description: "Normalized area {x,y,width,height} for AUTO_AREA."},
			{Name: "areas", Type: "json", Description: "Array of normalized areas for CUSTOM (1-10)."},
		}, remakeWaitParams("10m")),
		Example: "pinepix remake step erase 123456 --credit-ceiling 50 --output json",
	},
	"remake step analyze": {
		Command:     "remake step analyze",
		Summary:     "Break the reference video into shots and people (free).",
		Endpoint:    "POST /v1/remakes/{id}/analyze",
		Mutates:     true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 11, 13, 20},
		Params: params([]ParamSchema{
			remakeIDParam,
			{Name: "use-erased", Type: "boolean", Description: "Analyze the subtitle-erased video (default: used when erase was run)."},
			{Name: "refresh", Type: "boolean", Default: false, Description: "Ignore the cached analysis."},
			{Name: "overwrite", Type: "boolean", Default: false, Description: "Confirm discarding the existing script, storyboards, and segment videos."},
		}, remakeWaitParams("15m")),
		Example: "pinepix remake step analyze 123456 --output json",
	},
	"remake step script": {
		Command:     "remake step script",
		Summary:     "Write the segment script from the analysis (free).",
		Endpoint:    "POST /v1/remakes/{id}/script",
		Mutates:     true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 11, 13, 20},
		Params: params([]ParamSchema{
			remakeIDParam,
			{Name: "mode", Type: "string", Enum: []string{"ALL", "SRT_ONLY", "STORYBOARD_ONLY"}, Description: "What to write (defaults to ALL when omitted)."},
			{Name: "overwrite", Type: "boolean", Default: false, Description: "Confirm discarding existing storyboards and segment videos."},
		}, remakeWaitParams("15m")),
		Example: "pinepix remake step script 123456 --output json",
	},
	"remake step prompts": {
		Command:     "remake step prompts",
		Summary:     "Rewrite video prompts from the current voiceover and storyboards (free).",
		Endpoint:    "POST /v1/remakes/{id}/prompts",
		Mutates:     true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 11, 13, 20},
		Params:      params([]ParamSchema{remakeIDParam, segmentsParam}, remakeWaitParams("15m")),
		Example:     "pinepix remake step prompts 123456 --output json",
	},
	"remake step edit": {
		Command:     "remake step edit",
		Summary:     "Edit one segment's voiceover, visuals, prompts, or duration.",
		Endpoint:    "PATCH /v1/remakes/{id}/segments/{segmentId}",
		Mutates:     true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 11, 13},
		Params: []ParamSchema{
			remakeIDParam, segmentParam,
			{Name: "voiceover", Type: "string", Description: "Spoken line; run remake step prompts afterwards."},
			{Name: "visual", Type: "string", Description: "Scene description."},
			{Name: "prompt", Type: "string", Description: "Video prompt."},
			{Name: "image-prompt", Type: "string", Description: "Storyboard image prompt."},
			{Name: "duration", Type: "integer", Description: "Segment duration in seconds (1-60)."},
		},
		Example: "pinepix remake step edit 123456 --segment 789 --voiceover \"New line\" --output json",
	},
	"remake step storyboard": {
		Command:     "remake step storyboard",
		Summary:     "Draw storyboard images. One segment waits for its job; a batch is quoted, needs credit-ceiling, and returns without waiting.",
		Endpoint:    "POST /v1/remakes/{id}/segments/{segmentId}/storyboard | POST /v1/remakes/{id}/storyboards/batch",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13, 20},
		Params: params([]ParamSchema{
			remakeIDParam,
			{Name: "segment", Type: "string[]", Description: "Segment IDs; one ID redraws it, none selects every segment without a storyboard."},
			{Name: "regenerate", Type: "boolean", Default: false, Description: "In a batch, also redraw segments that already have a storyboard."},
		}, remakeWaitParams("10m")),
		Example: "pinepix remake step storyboard 123456 --credit-ceiling 80 --output json",
	},
	"remake step video": {
		Command:     "remake step video",
		Summary:     "Generate or redo one segment's video.",
		Endpoint:    "POST /v1/remakes/{id}/segments/{segmentId}/video",
		Mutates:     true,
		Billable:    true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 10, 11, 13, 20},
		Params: params([]ParamSchema{
			remakeIDParam, segmentParam,
			{Name: "model", Type: "string", Description: "Use another video model for this run."},
			{Name: "prompt", Type: "string", Description: "Custom prompt; replaces the default prompt and all default reference media."},
			{Name: "duration", Type: "integer", Description: "Duration in seconds for this run (1-60)."},
			{Name: "resolution", Type: "string", Description: "Resolution for this run."},
			{Name: "channel", Type: "string", Enum: []string{"normal"}, Description: "Video channel for this run; pass normal to override a project set to slow on the web."},
			{Name: "revision", Type: "string", Description: "What to change compared with the last version."},
			{Name: "keep-current", Type: "boolean", Default: false, Description: "Save the result as another version without selecting it."},
		}, remakeWaitParams("30m")),
		Example: "pinepix remake step video 123456 --segment 789 --credit-ceiling 120 --no-wait --output json",
	},
	"remake step select-version": {
		Command:     "remake step select-version",
		Summary:     "Switch a segment to an earlier video or storyboard version (free).",
		Endpoint:    "POST /v1/remakes/{id}/segments/{segmentId}/select-version",
		Mutates:     true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 11, 13},
		Params: []ParamSchema{
			remakeIDParam, segmentParam,
			{Name: "version-id", Type: "string", Required: true, Description: "Version ID from videoVersions or imageVersions."},
			{Name: "kind", Type: "string", Enum: []string{"VIDEO", "STORYBOARD"}, Default: "VIDEO", Description: "Version kind."},
		},
		Example: "pinepix remake step select-version 123456 --segment 789 --version-id 456 --output json",
	},
	"remake step deliver": {
		Command:     "remake step deliver",
		Summary:     "Join all segment videos into the final video (free). Every segment needs a video.",
		Endpoint:    "POST /v1/remakes/{id}/deliver",
		Mutates:     true,
		SupportsDry: true,
		ExitCodes:   []int{0, 1, 2, 11, 13, 20},
		Params: params([]ParamSchema{
			remakeIDParam,
			{Name: "burn-subtitle", Type: "boolean", Description: "Burn subtitles (default: the project setting)."},
			{Name: "srt-file", Type: "string", Description: "Burn this SRT file instead of the generated subtitles."},
		}, remakeWaitParams("15m")),
		Example: "pinepix remake step deliver 123456 --output json",
	},
}
