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
		Short: "Stage local media files or URLs into temporary PinePix staging storage",
	}

	stageCmd := &cobra.Command{
		Use:   "stage <file-or-url> [file-or-url...]",
		Short: "Upload local files or register remote URLs and return stagingIds with metadata",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			results := make([]*api.StagedAssetResult, 0, len(args))
			var lastReqID string
			for _, src := range args {
				res, meta, err := client.StageSource(cmd.Context(), src, a.flags.DryRun)
				if err != nil {
					return err
				}
				if meta != nil && meta.RequestID != "" {
					lastReqID = meta.RequestID
				}
				results = append(results, res)
			}
			return a.emitSuccess(cmd.CommandPath(), profile, lastReqID, map[string]any{
				"staged": results,
			})
		},
	}

	cmd.AddCommand(stageCmd)
	return cmd
}

func (a *App) newEstimateCmd() *cobra.Command {
	var (
		taskType  string
		model     string
		channel   string
		inputsRaw string
	)
	cmd := &cobra.Command{
		Use:   "estimate",
		Short: "Estimate exact credit cost (including --channel slow) before submitting billable jobs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(taskType) == "" {
				return exitcode.InvalidArg("--type is required (image | video | voice | remake | translate | pdp | drama)")
			}
			if channel != "" && channel != "standard" && channel != "slow" {
				return exitcode.InvalidArg("--channel must be standard or slow")
			}

			var inputs map[string]any
			if strings.TrimSpace(inputsRaw) != "" {
				if err := json.Unmarshal([]byte(inputsRaw), &inputs); err != nil {
					return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "--inputs must be a valid JSON object", err)
				}
			}

			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp api.EstimateResponse
			meta, err := client.DoJSON(cmd.Context(), http.MethodPost, "/v1/open/estimate", api.EstimateRequest{
				Type:    taskType,
				Model:   model,
				Channel: channel,
				Inputs:  inputs,
			}, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	cmd.Flags().StringVar(&taskType, "type", "", "Task type: image | video | voice | remake | translate | pdp | drama")
	cmd.Flags().StringVar(&model, "model", "", "Optional target model key")
	cmd.Flags().StringVar(&channel, "channel", "standard", "Execution channel: standard | slow")
	cmd.Flags().StringVar(&inputsRaw, "inputs", "", "JSON object with task-specific parameters")
	return cmd
}
