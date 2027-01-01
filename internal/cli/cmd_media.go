package cli

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func (a *App) newMediaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "media",
		Short: "Stage local media files/URLs and manage personal library assets (/v1/assets)",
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

	var (
		listKind     string
		listOrigins  []string
		listFavorite bool
		listKeyword  string
		listSort     string
		listCursor   string
		listLimit    int
	)
	var (
		listBizTypes   []string
		listJobTypes   []string
		listBackground bool
	)
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List personal media library assets (GET /v1/assets)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := validateLimit(listLimit, 1, 0); err != nil {
				return err
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if strings.TrimSpace(listKind) != "" {
				q.Set("kind", strings.ToUpper(strings.TrimSpace(listKind)))
			}
			for _, o := range listOrigins {
				if trimmed := strings.ToUpper(strings.TrimSpace(o)); trimmed != "" {
					q.Add("origin", trimmed)
				}
			}
			for _, v := range listBizTypes {
				if trimmed := strings.TrimSpace(v); trimmed != "" {
					q.Add("sourceBizType", trimmed)
				}
			}
			for _, v := range listJobTypes {
				if trimmed := strings.ToUpper(strings.TrimSpace(v)); trimmed != "" {
					q.Add("sourceJobType", trimmed)
				}
			}
			if cmd.Flags().Changed("background") {
				q.Set("background", strconv.FormatBool(listBackground))
			}
			if cmd.Flags().Changed("favorite") {
				q.Set("favorite", strconv.FormatBool(listFavorite))
			}
			if strings.TrimSpace(listKeyword) != "" {
				q.Set("keyword", strings.TrimSpace(listKeyword))
			}
			if strings.TrimSpace(listSort) != "" {
				q.Set("sort", strings.ToUpper(strings.TrimSpace(listSort)))
			}
			if strings.TrimSpace(listCursor) != "" {
				q.Set("cursor", strings.TrimSpace(listCursor))
			}
			q.Set("limit", strconv.Itoa(listLimit))
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/assets", nil, &resp, &api.RequestOptions{Query: q})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	listCmd.Flags().StringVar(&listKind, "kind", "", "Filter by kind: IMAGE | VIDEO | AUDIO")
	listCmd.Flags().StringSliceVar(&listOrigins, "origin", nil, "Optional AssetOrigin filter (repeatable)")
	listCmd.Flags().StringSliceVar(&listBizTypes, "source-biz-type", nil, "Filter by the business that produced the asset (repeatable)")
	listCmd.Flags().StringSliceVar(&listJobTypes, "source-job-type", nil, "Filter by producing job type, e.g. AUDIO_TTS (repeatable)")
	listCmd.Flags().BoolVar(&listBackground, "background", false, "Filter images saved to the background library")
	listCmd.Flags().BoolVar(&listFavorite, "favorite", false, "Filter favorite assets")
	listCmd.Flags().StringVar(&listKeyword, "keyword", "", "Optional title keyword filter")
	listCmd.Flags().StringVar(&listSort, "sort", "LATEST", "Sort order (e.g. LATEST)")
	listCmd.Flags().StringVar(&listCursor, "cursor", "", "Pagination cursor")
	listCmd.Flags().IntVar(&listLimit, "limit", 20, "Maximum assets to return")

	getCmd := &cobra.Command{
		Use:   "get <assetId>",
		Short: "Fetch metadata for a single asset (GET /v1/assets/{id})",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/assets/"+url.PathEscape(strings.TrimSpace(args[0])), nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	promoteCmd := &cobra.Command{
		Use:   "promote <assetId>",
		Short: "Promote a temporary asset into the permanent personal asset library (POST /v1/assets/{id}/promote)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.submitIdempotentAction(
				cmd.Context(),
				cmd.CommandPath(),
				http.MethodPost,
				"/v1/assets/"+url.PathEscape(strings.TrimSpace(args[0]))+"/promote",
				nil,
				false,
			)
		},
	}

	var deleteYes bool
	deleteCmd := &cobra.Command{
		Use:   "delete <assetId>",
		Short: "Move an asset into trash via DELETE /v1/assets/{id} (requires --yes confirmation)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			assetID := strings.TrimSpace(args[0])
			if !deleteYes {
				return exitcode.ConfirmationError(
					"CONFIRMATION_REQUIRED",
					"deleting an asset requires explicit confirmation; re-run with --yes",
					map[string]any{
						"assetId":    assetID,
						"nextAction": "pinepix media delete " + assetID + " --yes --output json",
					},
					"",
				)
			}
			return a.submitIdempotentAction(
				cmd.Context(),
				cmd.CommandPath(),
				http.MethodDelete,
				"/v1/assets/"+url.PathEscape(assetID),
				nil,
				false,
			)
		},
	}
	deleteCmd.Flags().BoolVar(&deleteYes, "yes", false, "Confirm moving the asset to trash")

	cmd.AddCommand(stageCmd, listCmd, getCmd, promoteCmd, deleteCmd)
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
		Short: "Estimate exact credit cost before submitting billable jobs",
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
	cmd.Flags().StringVar(&channel, "channel", "normal", "Execution channel: normal | standard (both map to NORMAL)")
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
		return "", exitcode.InvalidArg("the slow video channel is not available in the CLI; use --channel normal")
	default:
		return "", exitcode.InvalidArg("--channel must be normal or standard")
	}
}
