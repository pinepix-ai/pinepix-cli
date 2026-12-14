package cli

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func (a *App) newJobCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "job",
		Short: "Inspect, watch, cancel, and download asynchronous PinePix jobs",
	}

	cmd.AddCommand(
		a.newJobListCmd(),
		a.newJobGetCmd(),
		a.newJobWatchCmd(),
		a.newJobCancelCmd(),
		a.newJobDownloadCmd(),
	)
	return cmd
}

func (a *App) newJobListCmd() *cobra.Command {
	var (
		status string
		limit  int
		cursor string
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List recent asynchronous jobs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if status != "" {
				q.Set("status", status)
			}
			if limit > 0 {
				q.Set("limit", strconv.Itoa(limit))
			}
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/jobs", nil, &resp, &api.RequestOptions{
				Query: q,
			})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "Filter by status (QUEUED | RUNNING | SUCCEEDED | FAILED | CANCELLED)")
	cmd.Flags().IntVar(&limit, "limit", 20, "Maximum number of jobs to return")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Pagination cursor")
	return cmd
}

func (a *App) newJobGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <jobId>",
		Short: "Fetch current status and outputs of a single job",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var job api.Job
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/jobs/"+url.PathEscape(args[0]), nil, &job, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, job)
		},
	}
}

func (a *App) newJobWatchCmd() *cobra.Command {
	var (
		interval time.Duration
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "watch <jobId>",
		Short: "Poll a job until it reaches a terminal state or exits with code 20 on timeout",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			job, meta, err := a.watchJob(cmd.Context(), client, args[0], interval, timeout)
			if err != nil {
				return err
			}
			reqID := ""
			if meta != nil {
				reqID = meta.RequestID
			}
			return a.emitSuccess(cmd.CommandPath(), profile, reqID, job)
		},
	}
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "Maximum wait duration before exiting with code 20")
	return cmd
}

func (a *App) newJobCancelCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "cancel <jobId>",
		Short: "Cancel an in-flight job (requires --yes confirmation)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			jobID := strings.TrimSpace(args[0])
			if !yes {
				return exitcode.ConfirmationError(
					"CONFIRMATION_REQUIRED",
					"cancelling a job requires explicit confirmation; re-run with --yes",
					map[string]any{
						"jobId":      jobID,
						"nextAction": "pinepix job cancel " + jobID + " --yes --output json",
					},
					"",
				)
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var job api.Job
			meta, err := client.DoJSON(cmd.Context(), http.MethodPost, "/v1/jobs/"+url.PathEscape(jobID)+"/cancel", nil, &job, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, job)
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "Confirm cancellation")
	return cmd
}

func (a *App) newJobDownloadCmd() *cobra.Command {
	var (
		outPath string
		assetID string
	)
	cmd := &cobra.Command{
		Use:   "download <jobId>",
		Short: "Download a completed job's output atomically with non-empty SHA-256 verification",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(outPath) == "" {
				return exitcode.InvalidArg("--out <file-path> is required")
			}
			jobID := strings.TrimSpace(args[0])
			targetAssetID := strings.TrimSpace(assetID)
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}

			var reqID string
			var downloadURL string
			fromAssetDownload := false

			if targetAssetID == "" {
				var job api.Job
				meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/jobs/"+url.PathEscape(jobID), nil, &job, nil)
				if err != nil {
					return err
				}
				if meta != nil {
					reqID = meta.RequestID
				}
				if !job.IsTerminal() {
					return exitcode.TimeoutError(
						"JOB_NOT_READY",
						"job has not reached terminal state yet; watch before downloading",
						map[string]any{
							"jobId":      jobID,
							"status":     job.Status,
							"nextAction": "pinepix job watch " + jobID + " --output json",
						},
					)
				}
				downloadURL = strings.TrimSpace(job.DownloadURL)
				if downloadURL == "" {
					targetAssetID = job.FirstAssetID()
				}
			}

			if downloadURL == "" {
				if targetAssetID == "" {
					return exitcode.New(exitcode.GeneralError, "NO_DOWNLOAD_URL", "job completed without a downloadable output URL or assetId")
				}
				var assetDL api.AssetDownloadResponse
				dlMeta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/assets/"+url.PathEscape(targetAssetID)+"/download", nil, &assetDL, nil)
				if err != nil {
					return err
				}
				if dlMeta != nil && dlMeta.RequestID != "" {
					reqID = dlMeta.RequestID
				}
				downloadURL = strings.TrimSpace(assetDL.DownloadURL)
				if downloadURL == "" {
					downloadURL = strings.TrimSpace(assetDL.URL)
				}
				if downloadURL == "" {
					return exitcode.New(exitcode.GeneralError, "NO_DOWNLOAD_URL", "asset download endpoint returned an empty downloadUrl")
				}
				fromAssetDownload = true
			}

			sendAuth := !fromAssetDownload && strings.HasPrefix(downloadURL, client.BaseURL)
			dl, err := client.DownloadToFile(cmd.Context(), downloadURL, outPath, sendAuth)
			if err != nil {
				return err
			}
			dl.JobID = jobID
			dl.AssetID = targetAssetID
			return a.emitSuccess(cmd.CommandPath(), profile, reqID, dl)
		},
	}
	cmd.Flags().StringVar(&outPath, "out", "", "Destination local file path")
	cmd.Flags().StringVar(&assetID, "asset-id", "", "Explicit output asset ID to download via /v1/assets/{assetId}/download")
	return cmd
}

func (a *App) watchJob(
	ctx context.Context,
	client *api.Client,
	jobID string,
	interval, timeout time.Duration,
) (*api.Job, *api.ResponseMeta, error) {
	if interval <= 0 {
		interval = 3 * time.Second
	}
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	clk := a.clock()
	slp := a.sleeper()
	deadline := clk.Now().Add(timeout)

	for {
		var job api.Job
		meta, err := client.DoJSON(ctx, http.MethodGet, "/v1/jobs/"+url.PathEscape(jobID), nil, &job, nil)
		if err != nil {
			return nil, meta, err
		}
		if job.IsTerminal() {
			return &job, meta, nil
		}

		remaining := deadline.Sub(clk.Now())
		if remaining <= 0 {
			return nil, meta, exitcode.TimeoutError(
				"JOB_WATCH_TIMEOUT",
				"timed out waiting for job completion; resume with `pinepix job watch` without resubmitting",
				map[string]any{
					"jobId":      jobID,
					"status":     job.Status,
					"progress":   job.Progress,
					"nextAction": "pinepix job watch " + jobID + " --output json",
				},
			)
		}

		waitDur := interval
		if waitDur > remaining {
			waitDur = remaining
		}
		if err := slp.Sleep(ctx, waitDur); err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return nil, meta, exitcode.TimeoutError(
					"JOB_WATCH_TIMEOUT",
					"job watch interrupted; resume with `pinepix job watch` without resubmitting",
					map[string]any{
						"jobId":      jobID,
						"status":     job.Status,
						"nextAction": "pinepix job watch " + jobID + " --output json",
					},
				)
			}
			return nil, meta, err
		}
	}
}
