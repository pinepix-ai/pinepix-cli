package cli

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func (a *App) newMediaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "media",
		Short: "Stage local media files or URLs into temporary Pine Pix staging storage",
	}

	var concurrency int
	stageCmd := &cobra.Command{
		Use:   "stage <file-or-url> [file-or-url...]",
		Short: "Concurrently upload local files or remote URLs into temporary Pine Pix staging storage",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			results, meta, err := client.StageSourcesConcurrent(cmd.Context(), args, a.flags.DryRun, concurrency)
			if err != nil {
				return err
			}
			reqID := ""
			if meta != nil {
				reqID = meta.RequestID
			}
			return a.emitSuccess(cmd.CommandPath(), profile, reqID, map[string]any{
				"staged": results,
			})
		},
	}
	stageCmd.Flags().IntVar(&concurrency, "concurrency", 4, "Maximum concurrent staging uploads")

	cmd.AddCommand(stageCmd)
	return cmd
}

func (a *App) newEstimateCmd() *cobra.Command {
	var (
		taskType    string
		model       string
		channel     string
		resolution  string
		aspectRatio string
		durationSec int
		count       int
		assetID     string
		provider    string
		lipSync     bool
		inputsRaw   string
	)
	cmd := &cobra.Command{
		Use:   "estimate",
		Short: "Estimate exact credit cost (including --channel slow) before submitting billable jobs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			trimmedType := strings.TrimSpace(taskType)
			if trimmedType == "" {
				return exitcode.InvalidArg("--type is required (image | video | remove-background | dub | translate)")
			}
			normChannel, err := normalizeChannel(channel)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("duration") && durationSec <= 0 {
				return exitcode.InvalidArg("--duration must be > 0")
			}
			if cmd.Flags().Changed("count") && count <= 0 {
				return exitcode.InvalidArg("--count must be >= 1")
			}

			payload := make(map[string]any)
			if strings.TrimSpace(inputsRaw) != "" {
				var inputs map[string]any
				if err := json.Unmarshal([]byte(inputsRaw), &inputs); err != nil {
					return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "--inputs must be a valid JSON object", err)
				}
				for k, v := range inputs {
					payload[k] = v
				}
				// Backward compatibility: map legacy "duration" key in --inputs to "durationSeconds".
				if dur, hasDur := payload["duration"]; hasDur {
					if _, hasDurSec := payload["durationSeconds"]; !hasDurSec {
						payload["durationSeconds"] = dur
					}
					delete(payload, "duration")
				}
				if rawCh, ok := payload["channel"].(string); ok && strings.TrimSpace(rawCh) != "" {
					ch, chErr := normalizeChannel(rawCh)
					if chErr != nil {
						return chErr
					}
					payload["channel"] = ch
				}
			}

			payload["type"] = trimmedType
			if strings.TrimSpace(model) != "" {
				payload["model"] = strings.TrimSpace(model)
			}
			if cmd.Flags().Changed("channel") {
				payload["channel"] = normChannel
			} else if _, hasCh := payload["channel"]; !hasCh && normChannel != "" {
				payload["channel"] = normChannel
			}
			if strings.TrimSpace(resolution) != "" {
				payload["resolution"] = strings.TrimSpace(resolution)
			}
			if strings.TrimSpace(aspectRatio) != "" {
				payload["aspectRatio"] = strings.TrimSpace(aspectRatio)
			}
			if cmd.Flags().Changed("duration") {
				payload["durationSeconds"] = durationSec
			}
			if cmd.Flags().Changed("count") {
				payload["count"] = count
			}
			if strings.TrimSpace(assetID) != "" {
				payload["assetId"] = strings.TrimSpace(assetID)
			}
			if strings.TrimSpace(provider) != "" {
				payload["provider"] = strings.ToUpper(strings.TrimSpace(provider))
			}
			if cmd.Flags().Changed("lip-sync") {
				payload["enableLipsync"] = lipSync
			}

			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp api.EstimateResponse
			meta, err := client.DoJSON(cmd.Context(), http.MethodPost, "/v1/open/estimate", payload, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	cmd.Flags().StringVar(&taskType, "type", "", "Task type: image | video | remove-background | dub | translate")
	cmd.Flags().StringVar(&model, "model", "", "Optional target model key")
	cmd.Flags().StringVar(&channel, "channel", "normal", "Execution channel: normal | standard | slow (maps to NORMAL | SLOW)")
	cmd.Flags().StringVar(&resolution, "resolution", "", "Optional target resolution (e.g. 1K, 2K, 720p, 1080p)")
	cmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "", "Optional aspect ratio (e.g. 1:1, 9:16, 16:9)")
	cmd.Flags().IntVar(&durationSec, "duration", 0, "Optional video duration in seconds (durationSeconds)")
	cmd.Flags().IntVar(&count, "count", 0, "Optional output count")
	cmd.Flags().StringVar(&assetID, "asset-id", "", "Staged video asset ID (required for --type dub|translate)")
	cmd.Flags().StringVar(&provider, "provider", "", "Optional translate provider: TENCENT_MPS | HEYGEN")
	cmd.Flags().BoolVar(&lipSync, "lip-sync", false, "Enable lip-sync when estimating --type translate")
	cmd.Flags().StringVar(&inputsRaw, "inputs", "", "Optional JSON object merged into top-level estimate fields")
	return cmd
}

func normalizeChannel(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", nil
	case "normal", "standard":
		return "NORMAL", nil
	case "slow":
		return "SLOW", nil
	default:
		return "", exitcode.InvalidArg("--channel must be normal, standard, or slow")
	}
}
