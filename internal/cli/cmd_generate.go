package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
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
	client, profile, err := a.newAPIClient()
	if err != nil {
		return err
	}

	idemKey := strings.TrimSpace(a.flags.IdempotencyKey)
	if idemKey == "" {
		idemKey = "idem-" + uuid.NewString()
	}

	if a.flags.DryRun {
		return a.emitSuccess(cmdPath, profile, "", map[string]any{
			"dryRun":         true,
			"endpoint":       endpoint,
			"idempotencyKey": idemKey,
			"creditCeiling":  a.creditCeilingPtr(),
			"payload":        payload,
		})
	}

	var job api.Job
	meta, err := client.DoJSON(ctx, http.MethodPost, endpoint, payload, &job, &api.RequestOptions{
		IdempotencyKey: idemKey,
		CreditCeiling:  a.creditCeilingPtr(),
	})
	if err != nil {
		return err
	}

	if noWait || job.JobID == "" || job.IsTerminal() {
		return a.emitSuccess(cmdPath, profile, meta.RequestID, map[string]any{
			"idempotencyKey": idemKey,
			"job":            job,
		})
	}

	finalJob, watchMeta, err := a.watchJob(ctx, client, job.JobID, pollInterval, waitTimeout)
	if err != nil {
		return err
	}
	reqID := meta.RequestID
	if watchMeta != nil && watchMeta.RequestID != "" {
		reqID = watchMeta.RequestID
	}
	return a.emitSuccess(cmdPath, profile, reqID, map[string]any{
		"idempotencyKey": idemKey,
		"job":            finalJob,
	})
}

func (a *App) newImageCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "image",
		Short: "Generate and edit images via PinePix",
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
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/images/generations", payload, noWait, interval, timeout)
		},
	}

	cmd.Flags().StringVar(&prompt, "prompt", "", "Image generation prompt")
	cmd.Flags().StringVar(&model, "model", "", "Image model key")
	cmd.Flags().StringVar(&resolution, "resolution", "1K", "Output image resolution (e.g. 1K, 2K, 4K)")
	cmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "1:1", "Aspect ratio (e.g. 1:1, 3:4, 16:9)")
	cmd.Flags().IntVar(&count, "count", 1, "Number of images to generate (maps to n)")
	cmd.Flags().StringSliceVar(&refs, "ref", nil, "Staged reference asset IDs (maps to referenceAssetIds)")
	cmd.Flags().StringVar(&extraJSON, "extra", "", "Additional model-specific JSON fields")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId without polling")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration before exiting with code 20")
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval when waiting")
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
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/images/edits", payload, noWait, interval, timeout)
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "Staged source image asset ID (maps to sourceAssetId)")
	cmd.Flags().StringVar(&mask, "mask", "", "Optional staged mask image asset ID (maps to maskAssetId)")
	cmd.Flags().StringVar(&prompt, "prompt", "", "Edit instruction")
	cmd.Flags().StringVar(&model, "model", "", "Optional model key")
	cmd.Flags().StringVar(&resolution, "resolution", "", "Optional output resolution (e.g. 1K, 2K)")
	cmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "", "Optional output aspect ratio")
	cmd.Flags().IntVar(&count, "count", 1, "Number of edited images to generate (maps to n)")
	cmd.Flags().StringSliceVar(&refs, "ref", nil, "Additional staged reference asset IDs (maps to referenceAssetIds)")
	cmd.Flags().StringVar(&extraJSON, "extra", "", "Additional model-specific JSON fields")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration")
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")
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
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/images/outpaint", payload, noWait, interval, timeout)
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
	return cmd
}

func (a *App) newImageRemoveBgCmd() *cobra.Command {
	var (
		source   string
		noWait   bool
		timeout  time.Duration
		interval time.Duration
	)
	cmd := &cobra.Command{
		Use:   "remove-bg",
		Short: "Remove background from a staged image",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(source) == "" {
				return exitcode.InvalidArg("--source is required")
			}
			payload := map[string]any{"assetId": source}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/images/remove-background", payload, noWait, interval, timeout)
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "Staged source image asset ID (maps to assetId)")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration")
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")
	return cmd
}

func (a *App) newVideoCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "video",
		Short: "Generate videos via PinePix multi-model video engines",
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
		extraJSON   string
		noWait      bool
		timeout     time.Duration
		interval    time.Duration
	)
	runCmd := &cobra.Command{
		Use:   "run",
		Short: "Submit a video generation job (supports --channel slow for discounted batch work)",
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
				payload["referenceAssetIds"] = refs
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/videos/generations", payload, noWait, interval, timeout)
		},
	}

	runCmd.Flags().StringVar(&prompt, "prompt", "", "Video generation prompt")
	runCmd.Flags().StringVar(&model, "model", "", "Video model key (e.g. seedance, happywan, minimax-h3, grok)")
	runCmd.Flags().IntVar(&durationSec, "duration", 5, "Video duration in seconds (maps to durationSeconds)")
	runCmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "9:16", "Aspect ratio (e.g. 9:16, 16:9)")
	runCmd.Flags().StringVar(&resolution, "resolution", "", "Optional output resolution (e.g. 720p, 1080p)")
	runCmd.Flags().StringVar(&channel, "channel", "normal", "Execution channel: normal | standard | slow (maps to NORMAL | SLOW)")
	runCmd.Flags().StringVar(&firstFrame, "first-frame", "", "Staged first-frame image asset ID (maps to firstFrameAssetId)")
	runCmd.Flags().StringVar(&lastFrame, "last-frame", "", "Staged last-frame image asset ID (maps to lastFrameAssetId)")
	runCmd.Flags().StringSliceVar(&refs, "ref", nil, "Additional reference asset IDs (maps to referenceAssetIds)")
	runCmd.Flags().StringVar(&extraJSON, "extra", "", "Additional model-specific JSON fields")
	runCmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId without polling")
	runCmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "Maximum wait duration before exiting with code 20")
	runCmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval when waiting")

	cmd.AddCommand(runCmd)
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
		dubText         string
		dubExtraJSON    string
		dubNoWait       bool
		dubTimeout      time.Duration
		dubInterval     time.Duration
	)
	dubCmd := &cobra.Command{
		Use:   "dub",
		Short: "Submit a video dubbing / voice synthesis job via /v1/videos/dub",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(dubVoiceID) == "" || (strings.TrimSpace(dubText) == "" && strings.TrimSpace(dubVideoAssetID) == "") {
				return exitcode.InvalidArg("--voice-id and at least one of --text or --video are required")
			}
			payload := map[string]any{
				"voiceId": strings.TrimSpace(dubVoiceID),
			}
			if strings.TrimSpace(dubVideoAssetID) != "" {
				payload["videoAssetId"] = strings.TrimSpace(dubVideoAssetID)
			}
			if strings.TrimSpace(dubText) != "" {
				payload["text"] = dubText
			}
			if err := mergeExtraJSON(payload, dubExtraJSON); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/videos/dub", payload, dubNoWait, dubInterval, dubTimeout)
		},
	}
	dubCmd.Flags().StringVar(&dubVideoAssetID, "video", "", "Optional staged video asset ID to dub (maps to videoAssetId)")
	dubCmd.Flags().StringVar(&dubVoiceID, "voice-id", "", "Voice ID from `pinepix voice list`")
	dubCmd.Flags().StringVar(&dubText, "text", "", "Speech script text")
	dubCmd.Flags().StringVar(&dubExtraJSON, "extra", "", "Additional JSON fields for /v1/videos/dub")
	dubCmd.Flags().BoolVar(&dubNoWait, "no-wait", false, "Return immediately with jobId")
	dubCmd.Flags().DurationVar(&dubTimeout, "timeout", 5*time.Minute, "Maximum wait duration")
	dubCmd.Flags().DurationVar(&dubInterval, "interval", 2*time.Second, "Polling interval")

	var (
		voiceID      string
		text         string
		ttsVideoID   string
		ttsExtraJSON string
		noWait       bool
		timeout      time.Duration
		interval     time.Duration
	)
	ttsCmd := &cobra.Command{
		Use:   "tts",
		Short: "Compatibility alias for voice dubbing via /v1/videos/dub (prefer `pinepix voice dub`)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(voiceID) == "" || strings.TrimSpace(text) == "" {
				return exitcode.InvalidArg("--voice-id and --text are required")
			}
			payload := map[string]any{
				"voiceId": strings.TrimSpace(voiceID),
				"text":    text,
			}
			if strings.TrimSpace(ttsVideoID) != "" {
				payload["videoAssetId"] = strings.TrimSpace(ttsVideoID)
			}
			if err := mergeExtraJSON(payload, ttsExtraJSON); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/videos/dub", payload, noWait, interval, timeout)
		},
	}
	ttsCmd.Flags().StringVar(&voiceID, "voice-id", "", "Voice ID from `pinepix voice list`")
	ttsCmd.Flags().StringVar(&text, "text", "", "Speech script text")
	ttsCmd.Flags().StringVar(&ttsVideoID, "video", "", "Optional staged video asset ID (maps to videoAssetId)")
	ttsCmd.Flags().StringVar(&ttsExtraJSON, "extra", "", "Additional JSON fields for /v1/videos/dub")
	ttsCmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	ttsCmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration")
	ttsCmd.Flags().DurationVar(&interval, "interval", 2*time.Second, "Polling interval")

	cmd.AddCommand(listCmd, dubCmd, ttsCmd)
	return cmd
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
