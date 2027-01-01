package cli

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func (a *App) submitBillableJob(
	ctx context.Context,
	cmdPath, endpoint string,
	payload map[string]any,
	noWait bool,
	pollInterval, waitTimeout time.Duration,
) error {
	return a.submitBillableJobThen(ctx, cmdPath, endpoint, payload, noWait, pollInterval, waitTimeout, nil)
}

func (a *App) submitBillableJobWithDownload(
	ctx context.Context,
	cmdPath, endpoint string,
	payload map[string]any,
	noWait bool,
	pollInterval, waitTimeout time.Duration,
	dl jobDownloadTarget,
) error {
	return a.submitBillableJobWithDownloadClient(ctx, nil, "", cmdPath, endpoint, payload, noWait, pollInterval, waitTimeout, dl)
}

func (a *App) submitBillableJobWithDownloadClient(
	ctx context.Context,
	client *api.Client,
	profile string,
	cmdPath, endpoint string,
	payload map[string]any,
	noWait bool,
	pollInterval, waitTimeout time.Duration,
	dl jobDownloadTarget,
) error {
	dl = dl.normalized()
	if err := dl.validate(noWait); err != nil {
		return err
	}
	err := a.submitBillableJobWithClientThen(ctx, client, profile, cmdPath, endpoint, payload, noWait, pollInterval, waitTimeout, dl.onTerminal())
	if err != nil && dl.isSet() && exitcode.CodeOf(err) == exitcode.Timeout {
		var ce *exitcode.CodedError
		if errors.As(err, &ce) {
			if details, ok := ce.Details.(map[string]any); ok {
				if jobID, ok := details["jobId"].(string); ok && strings.TrimSpace(jobID) != "" {
					return setErrorDetail(err, "nextAction", dl.watchHint(strings.TrimSpace(jobID)))
				}
			}
		}
	}
	return err
}

// submitBillableJobThen is submitBillableJob with an optional step that runs once the job is terminal.
// The fields it returns are added to the command output.
func (a *App) submitBillableJobThen(
	ctx context.Context,
	cmdPath, endpoint string,
	payload map[string]any,
	noWait bool,
	pollInterval, waitTimeout time.Duration,
	onTerminal func(context.Context, *api.Client, *api.Job) (map[string]any, error),
) error {
	return a.submitBillableJobWithClientThen(ctx, nil, "", cmdPath, endpoint, payload, noWait, pollInterval, waitTimeout, onTerminal)
}

func (a *App) submitBillableJobWithClientThen(
	ctx context.Context,
	client *api.Client,
	profile string,
	cmdPath, endpoint string,
	payload map[string]any,
	noWait bool,
	pollInterval, waitTimeout time.Duration,
	onTerminal func(context.Context, *api.Client, *api.Job) (map[string]any, error),
) error {
	if client == nil {
		var err error
		client, profile, err = a.newAPIClient()
		if err != nil {
			return err
		}
	}

	idemKey := a.idempotencyKey()
	if a.flags.DryRun {
		dry := map[string]any{
			"dryRun":         true,
			"endpoint":       endpoint,
			"idempotencyKey": idemKey,
			"creditCeiling":  a.creditCeilingPtr(),
			"payload":        payload,
		}
		return a.emitSuccess(cmdPath, profile, "", addTaskInfo(dry, client))
	}

	var job api.Job
	meta, err := client.DoJSON(ctx, http.MethodPost, endpoint, payload, &job, &api.RequestOptions{
		IdempotencyKey: idemKey,
		CreditCeiling:  a.creditCeilingPtr(),
	})
	if err != nil {
		return err
	}
	if job.JobID == "" && !job.IsTerminal() {
		reqID := ""
		if meta != nil {
			reqID = meta.RequestID
		}
		return exitcode.WithDetails(exitcode.GeneralError, "JOB_ID_MISSING",
			"the server accepted the job but returned no job ID; do not resubmit with a new idempotency key",
			map[string]any{"idempotencyKey": idemKey}, reqID)
	}

	finalJob := &job
	reqID := meta.RequestID
	if !noWait && !job.IsTerminal() {
		watched, watchMeta, err := a.watchJob(ctx, client, job.JobID, pollInterval, waitTimeout)
		if err != nil {
			return exitcode.AddDetails(err, map[string]any{"idempotencyKey": idemKey})
		}
		finalJob = watched
		if watchMeta != nil && watchMeta.RequestID != "" {
			reqID = watchMeta.RequestID
		}
	}
	data := map[string]any{
		"idempotencyKey": idemKey,
		"job":            finalJob,
	}
	if onTerminal != nil && !noWait && finalJob.IsTerminal() {
		extra, err := onTerminal(ctx, client, finalJob)
		if err != nil && finalJob.Succeeded() {
			return exitcode.AddDetails(err, map[string]any{"idempotencyKey": idemKey})
		}
		for k, v := range extra {
			data[k] = v
		}
	}
	data = withSubmittedModel(data, payload)
	if err := jobFailure(finalJob, data, reqID); err != nil {
		return err
	}
	return a.emitSuccess(cmdPath, profile, reqID, data)
}

// withSubmittedModel reports the model that was sent, which may have been chosen by the CLI.
func withSubmittedModel(data, payload map[string]any) map[string]any {
	if hasModel(payload) {
		data["model"] = payload["model"]
	}
	return data
}

func (a *App) newImageCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "image",
		Short: "Generate and edit images via Pine Pix",
	}

	cmd.AddCommand(
		a.newImageRunCmd(),
		a.newImageEditCmd(),
		a.newImageOutpaintCmd(),
		a.newImageRemoveBgCmd(),
	)
	return cmd
}

func (a *App) newImageRunCmd() *cobra.Command {
	var (
		prompt      string
		model       string
		resolution  string
		aspectRatio string
		count       int
		refs        []string
		extraJSON   string
		noWait      bool
		timeout     time.Duration
		interval    time.Duration
		outPath     string
		outDir      string
	)
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Generate images from prompt and optional staged references",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(prompt) == "" {
				return exitcode.InvalidArg("--prompt is required")
			}
			if count <= 0 {
				return exitcode.InvalidArg("--count must be >= 1")
			}
			dl := jobDownloadTarget{outPath: outPath, outDir: outDir}
			if err := dl.validate(noWait); err != nil {
				return err
			}
			payload := map[string]any{
				"prompt":      prompt,
				"aspectRatio": aspectRatio,
				"n":           count,
			}
			if strings.TrimSpace(resolution) != "" {
				payload["resolution"] = strings.TrimSpace(resolution)
			}
			if model != "" {
				payload["model"] = model
			}
			if len(refs) > 0 {
				payload["referenceAssetIds"] = refs
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			if err := a.applyDefaultModel(cmd.Context(), client, payload, "image"); err != nil {
				return err
			}
			return a.submitBillableJobWithDownloadClient(cmd.Context(), client, profile, cmd.CommandPath(), "/v1/images/generations", payload, noWait, interval, timeout, dl)
		},
	}

	cmd.Flags().StringVar(&prompt, "prompt", "", "Image generation prompt")
	cmd.Flags().StringVar(&model, "model", "", "Image model key (defaults to the server's current image model)")
	cmd.Flags().StringVar(&resolution, "resolution", "1K", "Output image resolution (e.g. 1K, 2K, 4K)")
	cmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "1:1", "Aspect ratio (e.g. 1:1, 3:4, 16:9)")
	cmd.Flags().IntVar(&count, "count", 1, "Number of images to generate (maps to n)")
	cmd.Flags().StringSliceVar(&refs, "ref", nil, "Staged reference asset IDs (maps to referenceAssetIds)")
	cmd.Flags().StringVar(&extraJSON, "extra", "", "Additional model-specific JSON fields")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId without polling")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration before exiting with code 20")
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval when waiting")
	cmd.Flags().StringVar(&outPath, "out", "", "Download the generated image directly to this local file path upon completion")
	cmd.Flags().StringVar(&outDir, "out-dir", "", "Download all generated images into this local directory upon completion")
	return cmd
}

func (a *App) newImageEditCmd() *cobra.Command {
	var (
		source      string
		mask        string
		prompt      string
		model       string
		resolution  string
		aspectRatio string
		count       int
		refs        []string
		extraJSON   string
		noWait      bool
		timeout     time.Duration
		interval    time.Duration
		outPath     string
		outDir      string
	)
	cmd := &cobra.Command{
		Use:   "edit",
		Short: "Edit an existing staged image with natural-language instructions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(source) == "" || strings.TrimSpace(prompt) == "" {
				return exitcode.InvalidArg("--source and --prompt are required")
			}
			if count <= 0 {
				return exitcode.InvalidArg("--count must be >= 1")
			}
			dl := jobDownloadTarget{outPath: outPath, outDir: outDir}
			if err := dl.validate(noWait); err != nil {
				return err
			}
			payload := map[string]any{
				"sourceAssetId": source,
				"prompt":        prompt,
				"n":             count,
			}
			if strings.TrimSpace(mask) != "" {
				payload["maskAssetId"] = strings.TrimSpace(mask)
			}
			if model != "" {
				payload["model"] = model
			}
			if strings.TrimSpace(resolution) != "" {
				payload["resolution"] = strings.TrimSpace(resolution)
			}
			if strings.TrimSpace(aspectRatio) != "" {
				payload["aspectRatio"] = strings.TrimSpace(aspectRatio)
			}
			if len(refs) > 0 {
				payload["referenceAssetIds"] = refs
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			if err := a.applyDefaultEditModel(cmd.Context(), client, payload); err != nil {
				return err
			}
			return a.submitBillableJobWithDownloadClient(cmd.Context(), client, profile, cmd.CommandPath(), "/v1/images/edits", payload, noWait, interval, timeout, dl)
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "Staged source image asset ID (maps to sourceAssetId)")
	cmd.Flags().StringVar(&mask, "mask", "", "Optional staged mask image asset ID (maps to maskAssetId)")
	cmd.Flags().StringVar(&prompt, "prompt", "", "Edit instruction")
	cmd.Flags().StringVar(&model, "model", "", "Image model key (defaults to the first model that supports this edit)")
	cmd.Flags().StringVar(&resolution, "resolution", "", "Optional output resolution (e.g. 1K, 2K)")
	cmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "", "Optional output aspect ratio")
	cmd.Flags().IntVar(&count, "count", 1, "Number of edited images to generate (maps to n)")
	cmd.Flags().StringSliceVar(&refs, "ref", nil, "Additional staged reference asset IDs (maps to referenceAssetIds)")
	cmd.Flags().StringVar(&extraJSON, "extra", "", "Additional model-specific JSON fields")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration")
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")
	cmd.Flags().StringVar(&outPath, "out", "", "Download the edited image directly to this local file path upon completion")
	cmd.Flags().StringVar(&outDir, "out-dir", "", "Download all edited images into this local directory upon completion")
	return cmd
}

func (a *App) newImageOutpaintCmd() *cobra.Command {
	var (
		source      string
		model       string
		resolution  string
		aspectRatio string
		prompt      string
		direction   string
		count       int
		extraJSON   string
		noWait      bool
		timeout     time.Duration
		interval    time.Duration
		outPath     string
		outDir      string
	)
	cmd := &cobra.Command{
		Use:   "outpaint",
		Short: "Expand a staged image canvas to a target aspect ratio",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(source) == "" || strings.TrimSpace(aspectRatio) == "" {
				return exitcode.InvalidArg("--source and --aspect-ratio are required")
			}
			if count <= 0 {
				return exitcode.InvalidArg("--count must be >= 1")
			}
			dl := jobDownloadTarget{outPath: outPath, outDir: outDir}
			if err := dl.validate(noWait); err != nil {
				return err
			}
			payload := map[string]any{
				"sourceAssetId": source,
				"aspectRatio":   aspectRatio,
				"n":             count,
			}
			if model != "" {
				payload["model"] = model
			}
			if strings.TrimSpace(resolution) != "" {
				payload["resolution"] = strings.TrimSpace(resolution)
			}
			if prompt != "" {
				payload["prompt"] = prompt
			}
			if strings.TrimSpace(direction) != "" {
				payload["direction"] = strings.TrimSpace(direction)
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			return a.submitBillableJobWithDownload(cmd.Context(), cmd.CommandPath(), "/v1/images/outpaint", payload, noWait, interval, timeout, dl)
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "Staged source image asset ID (maps to sourceAssetId)")
	cmd.Flags().StringVar(&model, "model", "", "Optional model key")
	cmd.Flags().StringVar(&resolution, "resolution", "", "Optional output resolution (e.g. 1K, 2K)")
	cmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "", "Target aspect ratio")
	cmd.Flags().StringVar(&prompt, "prompt", "", "Optional fill guidance")
	cmd.Flags().StringVar(&direction, "direction", "", "Optional outpaint direction")
	cmd.Flags().IntVar(&count, "count", 1, "Number of outpainted images to generate (maps to n)")
	cmd.Flags().StringVar(&extraJSON, "extra", "", "Additional model-specific JSON fields")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration")
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")
	cmd.Flags().StringVar(&outPath, "out", "", "Download the outpainted image directly to this local file path upon completion")
	cmd.Flags().StringVar(&outDir, "out-dir", "", "Download all outpainted images into this local directory upon completion")
	return cmd
}

func (a *App) newImageRemoveBgCmd() *cobra.Command {
	var (
		source   string
		noWait   bool
		timeout  time.Duration
		interval time.Duration
		outPath  string
	)
	cmd := &cobra.Command{
		Use:   "remove-bg",
		Short: "Remove background from a staged image",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(source) == "" {
				return exitcode.InvalidArg("--source is required")
			}
			dl := jobDownloadTarget{outPath: outPath}
			if err := dl.validate(noWait); err != nil {
				return err
			}
			payload := map[string]any{"assetId": source}
			return a.submitBillableJobWithDownload(cmd.Context(), cmd.CommandPath(), "/v1/images/remove-background", payload, noWait, interval, timeout, dl)
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "Staged source image asset ID (maps to assetId)")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration")
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")
	cmd.Flags().StringVar(&outPath, "out", "", "Download the output image directly to this local file path upon completion")
	return cmd
}

func (a *App) newVideoCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "video",
		Short: "Generate videos via Pine Pix multi-model video engines",
	}

	var (
		prompt      string
		model       string
		durationSec int
		aspectRatio string
		resolution  string
		channel     string
		firstFrame  string
		lastFrame   string
		refs        []string
		refVideos   []string
		refAudios   []string
		extraJSON   string
		noWait      bool
		timeout     time.Duration
		interval    time.Duration
		outPath     string
	)
	runCmd := &cobra.Command{
		Use:   "run",
		Short: "Submit a video generation job (text-to-video, first/last frames, or reference media)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(prompt) == "" {
				return exitcode.InvalidArg("--prompt is required")
			}
			normChannel, err := normalizeChannel(channel)
			if err != nil {
				return err
			}
			if durationSec <= 0 {
				return exitcode.InvalidArg("--duration must be > 0")
			}
			dl := jobDownloadTarget{outPath: outPath}
			if err := dl.validate(noWait); err != nil {
				return err
			}
			hasBoundaryFrame := strings.TrimSpace(firstFrame) != "" || strings.TrimSpace(lastFrame) != ""
			hasRefs := false
			for _, id := range refs {
				if strings.TrimSpace(id) != "" {
					hasRefs = true
					break
				}
			}
			if hasBoundaryFrame && (hasRefs || len(refVideos) > 0 || len(refAudios) > 0) {
				return exitcode.InvalidArg("--first-frame/--last-frame cannot be combined with --ref, --ref-video, or --ref-audio; to anchor a keyframe alongside character/video/audio refs, pass the keyframe as the first --ref and reference @Image 1 in --prompt")
			}

			payload := map[string]any{
				"prompt":          prompt,
				"durationSeconds": durationSec,
				"aspectRatio":     aspectRatio,
				"channel":         normChannel,
			}
			if model != "" {
				payload["model"] = model
			}
			if strings.TrimSpace(resolution) != "" {
				payload["resolution"] = strings.TrimSpace(resolution)
			}
			if firstFrame != "" {
				payload["firstFrameAssetId"] = firstFrame
			}
			if lastFrame != "" {
				payload["lastFrameAssetId"] = lastFrame
			}
			if len(refs) > 0 {
				refImgs := make([]map[string]any, 0, len(refs))
				for _, id := range refs {
					trimmed := strings.TrimSpace(id)
					if trimmed != "" {
						refImgs = append(refImgs, map[string]any{"assetId": trimmed})
					}
				}
				if len(refImgs) > 0 {
					payload["referenceImages"] = refImgs
				}
			}
			if len(refVideos) > 0 {
				payload["referenceVideoAssetIds"] = refVideos
			}
			if len(refAudios) > 0 {
				if err := addReferenceAudios(payload, refAudios); err != nil {
					return err
				}
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			if err := a.applyDefaultModel(cmd.Context(), client, payload, "video"); err != nil {
				return err
			}
			return a.submitBillableJobWithDownloadClient(cmd.Context(), client, profile, cmd.CommandPath(), "/v1/videos/generations", payload, noWait, interval, timeout, dl)
		},
	}

	runCmd.Flags().StringVar(&prompt, "prompt", "", "Video generation prompt")
	runCmd.Flags().StringVar(&model, "model", "", "Video model key from `pinepix model list --type video` (defaults to the server's current video model)")
	runCmd.Flags().IntVar(&durationSec, "duration", 5, "Video duration in seconds (maps to durationSeconds)")
	runCmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "9:16", "Aspect ratio (e.g. 9:16, 16:9)")
	runCmd.Flags().StringVar(&resolution, "resolution", "", "Optional output resolution (e.g. 720p, 1080p)")
	runCmd.Flags().StringVar(&channel, "channel", "normal", "Execution channel: normal | standard (both map to NORMAL)")
	runCmd.Flags().StringVar(&firstFrame, "first-frame", "", "Staged first-frame image asset ID (maps to firstFrameAssetId; cannot be combined with --ref/--ref-video/--ref-audio; Seedance requires pairing with --last-frame)")
	runCmd.Flags().StringVar(&lastFrame, "last-frame", "", "Staged last-frame image asset ID (maps to lastFrameAssetId; cannot be combined with --ref/--ref-video/--ref-audio)")
	runCmd.Flags().StringSliceVar(&refs, "ref", nil, "Staged reference image asset IDs (maps to referenceImages[{assetId}])")
	runCmd.Flags().StringSliceVar(&refVideos, "ref-video", nil, "Staged reference video asset IDs (maps to referenceVideoAssetIds)")
	runCmd.Flags().StringSliceVar(&refAudios, "ref-audio", nil, "Staged reference audio asset IDs, optionally with a role: <assetId>=VOICE_CLONE|VOCAL|BGM|SFX")
	runCmd.Flags().StringVar(&extraJSON, "extra", "", "Additional model-specific JSON fields")
	runCmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId without polling")
	runCmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "Maximum wait duration before exiting with code 20")
	runCmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval when waiting")
	runCmd.Flags().StringVar(&outPath, "out", "", "Download the generated video directly to this local file path upon completion")

	cmd.AddCommand(
		runCmd,
		a.newVideoEraseCmd(),
		a.newVideoEnhanceCmd(),
		a.newVideoTrimCmd(),
		a.newVideoReframeCmd(),
	)
	return cmd
}

func (a *App) newVideoEraseCmd() *cobra.Command {
	var (
		videoID   string
		method    string
		model     string
		areaRaw   string
		areasRaw  string
		extraJSON string
		noWait    bool
		timeout   time.Duration
		interval  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "erase",
		Short: "Erase hardcoded subtitles or regions from a staged video (POST /v1/videos/erase)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(videoID) == "" {
				return exitcode.InvalidArg("--video is required")
			}
			payload := map[string]any{
				"assetId": strings.TrimSpace(videoID),
			}
			if strings.TrimSpace(method) != "" {
				payload["method"] = strings.ToUpper(strings.TrimSpace(method))
			}
			if strings.TrimSpace(model) != "" {
				payload["model"] = strings.ToUpper(strings.TrimSpace(model))
			}
			if strings.TrimSpace(areaRaw) != "" {
				area, err := parseJSONMapOrDefault(areaRaw, nil)
				if err != nil {
					return err
				}
				payload["area"] = area
			}
			if strings.TrimSpace(areasRaw) != "" {
				var areas []any
				if err := json.Unmarshal([]byte(areasRaw), &areas); err != nil {
					return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "--areas must be a valid JSON array", err)
				}
				payload["areas"] = areas
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/videos/erase", payload, noWait, interval, timeout)
		},
	}
	cmd.Flags().StringVar(&videoID, "video", "", "Staged source video asset ID (assetId)")
	cmd.Flags().StringVar(&method, "method", "", "Erase method: AUTO | AUTO_AREA | CUSTOM")
	cmd.Flags().StringVar(&model, "model", "", "Erase model: STANDARD | AREA")
	cmd.Flags().StringVar(&areaRaw, "area", "", "Normalized area JSON {x,y,width,height} for AUTO_AREA")
	cmd.Flags().StringVar(&areasRaw, "areas", "", "JSON array of normalized areas [{x,y,width,height}] for CUSTOM (1-10)")
	cmd.Flags().StringVar(&extraJSON, "extra", "", "Additional JSON fields for VideoEraseRequest")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "Maximum wait duration")
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")
	return cmd
}

func (a *App) newVideoEnhanceCmd() *cobra.Command {
	var (
		videoID   string
		target    string
		extraJSON string
		noWait    bool
		timeout   time.Duration
		interval  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "enhance",
		Short: "Upscale or enhance a staged video (POST /v1/videos/enhance)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(videoID) == "" {
				return exitcode.InvalidArg("--video is required")
			}
			payload := map[string]any{
				"assetId": strings.TrimSpace(videoID),
			}
			if strings.TrimSpace(target) != "" {
				payload["target"] = strings.TrimSpace(target)
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/videos/enhance", payload, noWait, interval, timeout)
		},
	}
	cmd.Flags().StringVar(&videoID, "video", "", "Staged source video asset ID (assetId)")
	cmd.Flags().StringVar(&target, "target", "1080p", "Target enhancement preset (currently 1080p)")
	cmd.Flags().StringVar(&extraJSON, "extra", "", "Additional JSON fields for VideoEnhanceRequest")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "Maximum wait duration")
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")
	return cmd
}

func (a *App) newVideoTrimCmd() *cobra.Command {
	var (
		videoID   string
		startMs   int
		endMs     int
		extraJSON string
		noWait    bool
		timeout   time.Duration
		interval  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "trim",
		Short: "Trim a staged video to [startMs, endMs] (POST /v1/videos/trim)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(videoID) == "" {
				return exitcode.InvalidArg("--video is required")
			}
			if startMs < 0 {
				return exitcode.InvalidArg("--start-ms must be >= 0")
			}
			if endMs <= startMs {
				return exitcode.InvalidArg("--end-ms must be > --start-ms")
			}
			payload := map[string]any{
				"sourceAssetId": strings.TrimSpace(videoID),
				"startMs":       startMs,
				"endMs":         endMs,
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/videos/trim", payload, noWait, interval, timeout)
		},
	}
	cmd.Flags().StringVar(&videoID, "video", "", "Staged source video asset ID (sourceAssetId)")
	cmd.Flags().IntVar(&startMs, "start-ms", 0, "Trim start offset in milliseconds (>= 0)")
	cmd.Flags().IntVar(&endMs, "end-ms", 0, "Trim end offset in milliseconds (> start-ms)")
	cmd.Flags().StringVar(&extraJSON, "extra", "", "Additional JSON fields for VideoTrimRequest")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration")
	cmd.Flags().DurationVar(&interval, "interval", 2*time.Second, "Polling interval")
	return cmd
}

func (a *App) newVideoReframeCmd() *cobra.Command {
	var (
		videoID     string
		aspectRatio string
		audioMode   string
		model       string
		extraJSON   string
		noWait      bool
		timeout     time.Duration
		interval    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "reframe",
		Short: "Reframe a staged video to a target aspect ratio (POST /v1/videos/reframe)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(videoID) == "" || strings.TrimSpace(aspectRatio) == "" {
				return exitcode.InvalidArg("--video and --aspect-ratio are required")
			}
			payload := map[string]any{
				"sourceAssetId":     strings.TrimSpace(videoID),
				"targetAspectRatio": strings.TrimSpace(aspectRatio),
			}
			if strings.TrimSpace(audioMode) != "" {
				payload["audioMode"] = strings.ToUpper(strings.TrimSpace(audioMode))
			}
			if strings.TrimSpace(model) != "" {
				payload["model"] = strings.TrimSpace(model)
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/videos/reframe", payload, noWait, interval, timeout)
		},
	}
	cmd.Flags().StringVar(&videoID, "video", "", "Staged source video asset ID (sourceAssetId)")
	cmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "", "Target aspect ratio (e.g. 9:16, 16:9, 1:1)")
	cmd.Flags().StringVar(&audioMode, "audio-mode", "", "Optional audio mode: ORIGINAL | REGENERATE")
	cmd.Flags().StringVar(&model, "model", "", "Optional reframe model key")
	cmd.Flags().StringVar(&extraJSON, "extra", "", "Additional JSON fields for VideoReframeRequest")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "Maximum wait duration")
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")
	return cmd
}

func (a *App) newVoiceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "voice",
		Short: "Browse available dubbing voices and submit voice dubbing / speech jobs",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List available voices from /v1/videos/dub/voices",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/videos/dub/voices", nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	var (
		dubVideoAssetID string
		dubVoiceID      string
		dubLanguage     string
		dubModelID      string
		dubSRT          string
		dubSRTFile      string
		dubText         string
		dubPreserveBg   bool
		dubExtraJSON    string
		dubNoWait       bool
		dubTimeout      time.Duration
		dubInterval     time.Duration
	)
	dubCmd := &cobra.Command{
		Use:   "dub",
		Short: "Submit a video dubbing job via POST /v1/videos/dub",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			srtContent, err := resolveSRTInput(dubSRT, dubSRTFile, dubText)
			if err != nil {
				return err
			}
			if strings.TrimSpace(dubVideoAssetID) == "" || strings.TrimSpace(dubVoiceID) == "" || strings.TrimSpace(dubLanguage) == "" || srtContent == "" {
				return exitcode.InvalidArg("--video, --voice-id, --language, and one of --srt / --srt-file / --text are required")
			}
			payload := map[string]any{
				"assetId":                 strings.TrimSpace(dubVideoAssetID),
				"language":                strings.TrimSpace(dubLanguage),
				"voiceId":                 strings.TrimSpace(dubVoiceID),
				"srt":                     srtContent,
				"preserveBackgroundAudio": dubPreserveBg,
			}
			if strings.TrimSpace(dubModelID) != "" {
				payload["modelId"] = strings.TrimSpace(dubModelID)
			}
			if err := mergeExtraJSON(payload, dubExtraJSON); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/videos/dub", payload, dubNoWait, dubInterval, dubTimeout)
		},
	}
	dubCmd.Flags().StringVar(&dubVideoAssetID, "video", "", "Staged video asset ID to dub (maps to assetId)")
	dubCmd.Flags().StringVar(&dubLanguage, "language", "", "Target language code (e.g. zh, en, ja, es)")
	dubCmd.Flags().StringVar(&dubVoiceID, "voice-id", "", "Voice ID from `pinepix voice list`")
	dubCmd.Flags().StringVar(&dubModelID, "model", "", "Optional TTS modelId")
	dubCmd.Flags().StringVar(&dubSRT, "srt", "", "Inline SRT subtitle text")
	dubCmd.Flags().StringVar(&dubSRTFile, "srt-file", "", "Path to a local UTF-8 .srt subtitle file")
	dubCmd.Flags().StringVar(&dubText, "text", "", "Plain speech text (auto-wrapped as a single-cue SRT if --srt/--srt-file omitted)")
	dubCmd.Flags().BoolVar(&dubPreserveBg, "preserve-bg", true, "Preserve and mix original background audio")
	dubCmd.Flags().StringVar(&dubExtraJSON, "extra", "", "Additional JSON fields for /v1/videos/dub")
	dubCmd.Flags().BoolVar(&dubNoWait, "no-wait", false, "Return immediately with jobId")
	dubCmd.Flags().DurationVar(&dubTimeout, "timeout", 5*time.Minute, "Maximum wait duration")
	dubCmd.Flags().DurationVar(&dubInterval, "interval", 2*time.Second, "Polling interval")

	var replaceLang string
	replaceVoicesCmd := &cobra.Command{
		Use:   "replace-voices",
		Short: "List preset voices for video voice replacement (GET /v1/videos/voice-replace/voices)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if strings.TrimSpace(replaceLang) != "" {
				q.Set("language", strings.TrimSpace(replaceLang))
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/videos/voice-replace/voices", nil, &resp, &api.RequestOptions{
				Query: q,
			})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	replaceVoicesCmd.Flags().StringVar(&replaceLang, "language", "", "Optional language filter (e.g. zh, en)")

	var (
		vrVideoID   string
		vrVoiceID   string
		vrProvider  string
		vrSrcLang   string
		vrSRT       string
		vrSRTFile   string
		vrExtraJSON string
		vrNoWait    bool
		vrTimeout   time.Duration
		vrInterval  time.Duration
	)
	replaceCmd := &cobra.Command{
		Use:   "replace",
		Short: "Replace the speaker voice in a video (POST /v1/videos/voice-replace)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(vrVideoID) == "" || strings.TrimSpace(vrVoiceID) == "" {
				return exitcode.InvalidArg("--video and --voice-id are required")
			}
			payload := map[string]any{
				"assetId": strings.TrimSpace(vrVideoID),
				"voiceId": strings.TrimSpace(vrVoiceID),
			}
			if strings.TrimSpace(vrProvider) != "" {
				payload["provider"] = strings.ToUpper(strings.TrimSpace(vrProvider))
			}
			if strings.TrimSpace(vrSrcLang) != "" {
				payload["srcLang"] = strings.TrimSpace(vrSrcLang)
			}
			srtContent, err := resolveSRTInput(vrSRT, vrSRTFile, "")
			if err != nil {
				return err
			}
			if srtContent != "" {
				payload["srt"] = srtContent
			}
			if err := mergeExtraJSON(payload, vrExtraJSON); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/videos/voice-replace", payload, vrNoWait, vrInterval, vrTimeout)
		},
	}
	replaceCmd.Flags().StringVar(&vrVideoID, "video", "", "Staged video asset ID (maps to assetId)")
	replaceCmd.Flags().StringVar(&vrVoiceID, "voice-id", "", "Target voice ID")
	replaceCmd.Flags().StringVar(&vrProvider, "provider", "", "Voice provider: TENCENT_MPS | MINIMAX")
	replaceCmd.Flags().StringVar(&vrSrcLang, "src-lang", "", "Source video language (required for TENCENT_MPS)")
	replaceCmd.Flags().StringVar(&vrSRT, "srt", "", "Inline SRT subtitle text (required for MINIMAX)")
	replaceCmd.Flags().StringVar(&vrSRTFile, "srt-file", "", "Path to local UTF-8 .srt file")
	replaceCmd.Flags().StringVar(&vrExtraJSON, "extra", "", "Additional JSON fields")
	replaceCmd.Flags().BoolVar(&vrNoWait, "no-wait", false, "Return immediately with jobId")
	replaceCmd.Flags().DurationVar(&vrTimeout, "timeout", 5*time.Minute, "Maximum wait duration")
	replaceCmd.Flags().DurationVar(&vrInterval, "interval", 3*time.Second, "Polling interval")

	var (
		pfVideoID    string
		pfDurationMs int
		pfLanguage   string
		pfSRT        string
		pfSRTFile    string
		pfText       string
	)
	preflightCmd := &cobra.Command{
		Use:   "preflight",
		Short: "Check dubbing speech-rate/timeline fit without spending credits (POST /v1/videos/dub/preflight)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			srtContent, err := resolveSRTInput(pfSRT, pfSRTFile, pfText)
			if err != nil {
				return err
			}
			if strings.TrimSpace(pfLanguage) == "" || srtContent == "" {
				return exitcode.InvalidArg("--language and one of --srt / --srt-file / --text are required")
			}
			payload := map[string]any{
				"language": strings.TrimSpace(pfLanguage),
				"srt":      srtContent,
			}
			if strings.TrimSpace(pfVideoID) != "" {
				payload["assetId"] = strings.TrimSpace(pfVideoID)
			}
			if pfDurationMs > 0 {
				payload["durationMs"] = pfDurationMs
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodPost, "/v1/videos/dub/preflight", payload, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	preflightCmd.Flags().StringVar(&pfVideoID, "video", "", "Optional staged video asset ID (assetId)")
	preflightCmd.Flags().IntVar(&pfDurationMs, "duration-ms", 0, "Optional target duration in milliseconds")
	preflightCmd.Flags().StringVar(&pfLanguage, "language", "", "Target language code (e.g. en, zh, ja)")
	preflightCmd.Flags().StringVar(&pfSRT, "srt", "", "Inline SRT subtitle text")
	preflightCmd.Flags().StringVar(&pfSRTFile, "srt-file", "", "Path to local UTF-8 .srt file")
	preflightCmd.Flags().StringVar(&pfText, "text", "", "Plain speech text (wrapped as single-cue SRT)")

	var (
		cdVideoID    string
		cdDurationMs int
		cdLanguage   string
		cdSourceLang string
		cdSRT        string
		cdSRTFile    string
		cdText       string
	)
	condenseCmd := &cobra.Command{
		Use:   "condense",
		Short: "Condense overflowing dubbing lines to fit subtitle windows (POST /v1/videos/dub/condense)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			srtContent, err := resolveSRTInput(cdSRT, cdSRTFile, cdText)
			if err != nil {
				return err
			}
			if strings.TrimSpace(cdLanguage) == "" || srtContent == "" {
				return exitcode.InvalidArg("--language and one of --srt / --srt-file / --text are required")
			}
			payload := map[string]any{
				"language": strings.TrimSpace(cdLanguage),
				"srt":      srtContent,
			}
			if strings.TrimSpace(cdVideoID) != "" {
				payload["assetId"] = strings.TrimSpace(cdVideoID)
			}
			if cdDurationMs > 0 {
				payload["durationMs"] = cdDurationMs
			}
			if strings.TrimSpace(cdSourceLang) != "" {
				payload["sourceLanguage"] = strings.TrimSpace(cdSourceLang)
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodPost, "/v1/videos/dub/condense", payload, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	condenseCmd.Flags().StringVar(&cdVideoID, "video", "", "Optional staged video asset ID (assetId)")
	condenseCmd.Flags().IntVar(&cdDurationMs, "duration-ms", 0, "Optional target duration in milliseconds")
	condenseCmd.Flags().StringVar(&cdLanguage, "language", "", "Target language code")
	condenseCmd.Flags().StringVar(&cdSourceLang, "source-lang", "", "Optional source language code")
	condenseCmd.Flags().StringVar(&cdSRT, "srt", "", "Inline SRT subtitle text")
	condenseCmd.Flags().StringVar(&cdSRTFile, "srt-file", "", "Path to local UTF-8 .srt file")
	condenseCmd.Flags().StringVar(&cdText, "text", "", "Plain speech text (wrapped as single-cue SRT)")

	cmd.AddCommand(listCmd, dubCmd, a.newVoiceTTSCmd(), a.newVoiceTTSQuoteCmd(), a.newVoiceTTSCatalogCmd(), preflightCmd, condenseCmd, replaceVoicesCmd, replaceCmd)
	return cmd
}

// addReferenceAudios accepts "<assetId>" or "<assetId>=<ROLE>". Once any entry has a role, all entries go to
// referenceAudios, because the server numbers plain IDs first and prompts refer to audios by position.
func addReferenceAudios(payload map[string]any, refs []string) error {
	ids := make([]string, 0, len(refs))
	audios := make([]map[string]any, 0, len(refs))
	hasRole := false
	for _, ref := range refs {
		id, role, found := strings.Cut(ref, "=")
		id = strings.TrimSpace(id)
		if id == "" {
			return exitcode.InvalidArg("--ref-audio needs an asset ID")
		}
		audio := map[string]any{"assetId": id}
		if found {
			role = strings.ToUpper(strings.TrimSpace(role))
			switch role {
			case "VOICE_CLONE", "VOCAL", "BGM", "SFX":
			default:
				return exitcode.InvalidArg("--ref-audio role must be VOICE_CLONE, VOCAL, BGM, or SFX")
			}
			audio["role"] = role
			hasRole = true
		}
		ids = append(ids, id)
		audios = append(audios, audio)
	}
	if hasRole {
		payload["referenceAudios"] = audios
	} else {
		payload["referenceAudioAssetIds"] = ids
	}
	return nil
}

func resolveSRTInput(inlineSRT, srtFile, plainText string) (string, error) {
	if strings.TrimSpace(srtFile) != "" {
		b, err := readBoundedFile(srtFile, defaultMaxLocalInputFileBytes, "SRT_READ_ERROR", "--srt-file")
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	if strings.TrimSpace(inlineSRT) != "" {
		return strings.TrimSpace(inlineSRT), nil
	}
	if trimmed := strings.TrimSpace(plainText); trimmed != "" {
		return "1\n00:00:00,000 --> 00:00:10,000\n" + trimmed, nil
	}
	return "", nil
}

func mergeExtraJSON(dst map[string]any, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var extra map[string]any
	if err := json.Unmarshal([]byte(trimmed), &extra); err != nil {
		return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "--extra must be a valid JSON object", err)
	}
	for k, v := range extra {
		dst[k] = v
	}
	return nil
}
