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
				"count":       count,
			}
			if model != "" {
				payload["model"] = model
			}
			if len(refs) > 0 {
				payload["references"] = refs
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/images/generations", payload, noWait, interval, timeout)
		},
	}

	cmd.Flags().StringVar(&prompt, "prompt", "", "Image generation prompt")
	cmd.Flags().StringVar(&model, "model", "", "Image model key")
	cmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "1:1", "Aspect ratio (e.g. 1:1, 3:4, 16:9)")
	cmd.Flags().IntVar(&count, "count", 1, "Number of images to generate")
	cmd.Flags().StringSliceVar(&refs, "ref", nil, "Staged reference asset IDs or URLs")
	cmd.Flags().StringVar(&extraJSON, "extra", "", "Additional model-specific JSON fields")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId without polling")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration before exiting with code 20")
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval when waiting")
	return cmd
}

func (a *App) newImageEditCmd() *cobra.Command {
	var (
		source   string
		prompt   string
		model    string
		noWait   bool
		timeout  time.Duration
		interval time.Duration
	)
	cmd := &cobra.Command{
		Use:   "edit",
		Short: "Edit an existing staged image with natural-language instructions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(source) == "" || strings.TrimSpace(prompt) == "" {
				return exitcode.InvalidArg("--source and --prompt are required")
			}
			payload := map[string]any{
				"source": source,
				"prompt": prompt,
			}
			if model != "" {
				payload["model"] = model
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/images/edits", payload, noWait, interval, timeout)
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "Staged source image ID or URL")
	cmd.Flags().StringVar(&prompt, "prompt", "", "Edit instruction")
	cmd.Flags().StringVar(&model, "model", "", "Optional model key")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration")
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")
	return cmd
}

func (a *App) newImageOutpaintCmd() *cobra.Command {
	var (
		source      string
		aspectRatio string
		prompt      string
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
			payload := map[string]any{
				"source":      source,
				"aspectRatio": aspectRatio,
			}
			if prompt != "" {
				payload["prompt"] = prompt
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/images/outpaint", payload, noWait, interval, timeout)
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "Staged source image ID or URL")
	cmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "", "Target aspect ratio")
	cmd.Flags().StringVar(&prompt, "prompt", "", "Optional fill guidance")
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
			payload := map[string]any{"source": source}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/images/remove-background", payload, noWait, interval, timeout)
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "Staged source image ID or URL")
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
			if channel != "standard" && channel != "slow" {
				return exitcode.InvalidArg("--channel must be standard or slow")
			}
			if durationSec <= 0 {
				return exitcode.InvalidArg("--duration must be > 0")
			}

			payload := map[string]any{
				"prompt":      prompt,
				"duration":    durationSec,
				"aspectRatio": aspectRatio,
				"channel":     channel,
			}
			if model != "" {
				payload["model"] = model
			}
			if firstFrame != "" {
				payload["firstFrame"] = firstFrame
			}
			if lastFrame != "" {
				payload["lastFrame"] = lastFrame
			}
			if len(refs) > 0 {
				payload["references"] = refs
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/videos/generations", payload, noWait, interval, timeout)
		},
	}

	runCmd.Flags().StringVar(&prompt, "prompt", "", "Video generation prompt")
	runCmd.Flags().StringVar(&model, "model", "", "Video model key (e.g. seedance, happywan, minimax-h3, grok)")
	runCmd.Flags().IntVar(&durationSec, "duration", 5, "Video duration in seconds")
	runCmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "9:16", "Aspect ratio (e.g. 9:16, 16:9)")
	runCmd.Flags().StringVar(&channel, "channel", "standard", "Execution channel: standard | slow")
	runCmd.Flags().StringVar(&firstFrame, "first-frame", "", "Staged first-frame image ID or URL")
	runCmd.Flags().StringVar(&lastFrame, "last-frame", "", "Staged last-frame image ID or URL")
	runCmd.Flags().StringSliceVar(&refs, "ref", nil, "Additional reference staging IDs or URLs")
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
		Short: "Browse available voices and synthesize speech",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List available TTS voices",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/voices", nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	var (
		voiceID  string
		text     string
		noWait   bool
		timeout  time.Duration
		interval time.Duration
	)
	ttsCmd := &cobra.Command{
		Use:   "tts",
		Short: "Synthesize speech using a PinePix voice",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(voiceID) == "" || strings.TrimSpace(text) == "" {
				return exitcode.InvalidArg("--voice-id and --text are required")
			}
			payload := map[string]any{
				"voiceId": voiceID,
				"text":    text,
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/voices/tts", payload, noWait, interval, timeout)
		},
	}
	ttsCmd.Flags().StringVar(&voiceID, "voice-id", "", "Voice ID from `pinepix voice list`")
	ttsCmd.Flags().StringVar(&text, "text", "", "Speech script text")
	ttsCmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	ttsCmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration")
	ttsCmd.Flags().DurationVar(&interval, "interval", 2*time.Second, "Polling interval")

	cmd.AddCommand(listCmd, ttsCmd)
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
