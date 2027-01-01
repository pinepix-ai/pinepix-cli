package cli

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func (a *App) newJobCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "job",
		Short: "Inspect, watch, cancel, and download asynchronous Pine Pix jobs",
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
			normStatus, err := normalizeJobListStatus(status)
			if err != nil {
				return err
			}
			if err := validateLimit(limit, 1, 0); err != nil {
				return err
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if normStatus != "" {
				q.Set("status", normStatus)
			}
			q.Set("limit", strconv.Itoa(limit))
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
	cmd.Flags().StringVar(&status, "status", "", "Filter by status (PENDING | SUBMITTING | RUNNING | NEEDS_RECONCILE | SUCCEEDED | FAILED | CANCELLED)")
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

type jobDownloadTarget struct {
	outPath string
	outDir  string
}

func (t jobDownloadTarget) normalized() jobDownloadTarget {
	return jobDownloadTarget{
		outPath: strings.TrimSpace(t.outPath),
		outDir:  strings.TrimSpace(t.outDir),
	}
}

func (t jobDownloadTarget) isSet() bool {
	n := t.normalized()
	return n.outPath != "" || n.outDir != ""
}

func (t jobDownloadTarget) validate(noWait bool) error {
	n := t.normalized()
	if n.outPath != "" && n.outDir != "" {
		return exitcode.InvalidArg("--out and --out-dir cannot be used together")
	}
	if noWait && (n.outPath != "" || n.outDir != "") {
		return exitcode.InvalidArg("--out and --out-dir cannot be combined with --no-wait; use `pinepix job watch <jobId> --out ...` instead")
	}
	return nil
}

func (t jobDownloadTarget) downloadHint(jobID string) string {
	n := t.normalized()
	if n.outDir != "" {
		return fmt.Sprintf("pinepix job download %s --all --out-dir %s --output json", jobID, n.outDir)
	}
	if n.outPath != "" {
		return fmt.Sprintf("pinepix job download %s --out %s --output json", jobID, n.outPath)
	}
	return fmt.Sprintf("pinepix job download %s --out <path> --output json", jobID)
}

func (t jobDownloadTarget) watchHint(jobID string) string {
	n := t.normalized()
	if n.outDir != "" {
		return fmt.Sprintf("pinepix job watch %s --out-dir %s --output json", jobID, n.outDir)
	}
	if n.outPath != "" {
		return fmt.Sprintf("pinepix job watch %s --out %s --output json", jobID, n.outPath)
	}
	return fmt.Sprintf("pinepix job watch %s --output json", jobID)
}

func (t jobDownloadTarget) onTerminal() func(context.Context, *api.Client, *api.Job) (map[string]any, error) {
	n := t.normalized()
	if !n.isSet() {
		return nil
	}
	return func(ctx context.Context, client *api.Client, job *api.Job) (map[string]any, error) {
		if job == nil || !job.Succeeded() {
			return nil, nil
		}
		extra, _, err := downloadJobOutputs(ctx, client, job, n.outPath, n.outDir)
		if err != nil {
			return nil, exitcode.AddDetails(err, map[string]any{
				"jobId":      job.JobID,
				"jobStatus":  job.Status,
				"downloaded": false,
				"nextAction": n.downloadHint(job.JobID),
			})
		}
		return extra, nil
	}
}

func downloadJobOutputs(
	ctx context.Context,
	client *api.Client,
	job *api.Job,
	outPath, outDir string,
) (map[string]any, string, error) {
	if outDir != "" {
		downloads, reqID, err := downloadAllJobOutputs(ctx, client, job, outDir)
		if err != nil {
			return nil, reqID, err
		}
		return map[string]any{
			"outDir":    outDir,
			"count":     len(downloads),
			"downloads": downloads,
		}, reqID, nil
	}
	dl, reqID, err := downloadSingleJobOutput(ctx, client, job, "", outPath)
	if err != nil {
		return nil, reqID, err
	}
	return map[string]any{
		"download": dl,
	}, reqID, nil
}

func downloadAllJobOutputs(
	ctx context.Context,
	client *api.Client,
	job *api.Job,
	outDir string,
) ([]*api.DownloadResult, string, error) {
	ids := job.AllAssetIDs()
	if len(ids) == 0 {
		return nil, "", exitcode.New(exitcode.GeneralError, "NO_DOWNLOAD_URL", "job completed without any downloadable assetIds")
	}
	var reqID string
	downloads := make([]*api.DownloadResult, 0, len(ids))
	for idx, id := range ids {
		var assetDL api.AssetDownloadResponse
		dlMeta, err := client.DoJSON(ctx, http.MethodGet, "/v1/assets/"+url.PathEscape(id)+"/download", nil, &assetDL, nil)
		if err != nil {
			return nil, reqID, err
		}
		if dlMeta != nil && dlMeta.RequestID != "" {
			reqID = dlMeta.RequestID
		}
		dlURL := strings.TrimSpace(assetDL.DownloadURL)
		if dlURL == "" {
			dlURL = strings.TrimSpace(assetDL.URL)
		}
		if dlURL == "" {
			return nil, reqID, exitcode.New(exitcode.GeneralError, "NO_DOWNLOAD_URL", "asset download endpoint returned an empty downloadUrl for "+id)
		}
		dl, err := client.DownloadToDir(ctx, dlURL, outDir, func(contentType string) string {
			return resolveDownloadFileName(job.JobID, id, idx+1, assetDL.FileName, contentType)
		}, false)
		if err != nil {
			return nil, reqID, err
		}
		dl.JobID = job.JobID
		dl.AssetID = id
		downloads = append(downloads, dl)
	}
	return downloads, reqID, nil
}

func downloadSingleJobOutput(
	ctx context.Context,
	client *api.Client,
	job *api.Job,
	explicitAssetID, outPath string,
) (*api.DownloadResult, string, error) {
	jobID := ""
	downloadURL := ""
	targetAssetID := strings.TrimSpace(explicitAssetID)
	if job != nil {
		jobID = job.JobID
		if targetAssetID == "" {
			downloadURL = strings.TrimSpace(job.DownloadURL)
			if downloadURL == "" {
				targetAssetID = job.FirstAssetID()
			}
		}
	}

	var reqID string
	fromAssetDownload := false
	if downloadURL == "" {
		if targetAssetID == "" {
			return nil, "", exitcode.New(exitcode.GeneralError, "NO_DOWNLOAD_URL", "job completed without a downloadable output URL or assetId")
		}
		var assetDL api.AssetDownloadResponse
		dlMeta, err := client.DoJSON(ctx, http.MethodGet, "/v1/assets/"+url.PathEscape(targetAssetID)+"/download", nil, &assetDL, nil)
		if err != nil {
			return nil, "", err
		}
		if dlMeta != nil && dlMeta.RequestID != "" {
			reqID = dlMeta.RequestID
		}
		downloadURL = strings.TrimSpace(assetDL.DownloadURL)
		if downloadURL == "" {
			downloadURL = strings.TrimSpace(assetDL.URL)
		}
		if downloadURL == "" {
			return nil, reqID, exitcode.New(exitcode.GeneralError, "NO_DOWNLOAD_URL", "asset download endpoint returned an empty downloadUrl")
		}
		fromAssetDownload = true
	}

	sendAuth := !fromAssetDownload && isSameOrigin(downloadURL, client.BaseURL)
	dl, err := client.DownloadToFile(ctx, downloadURL, outPath, sendAuth)
	if err != nil {
		return nil, reqID, err
	}
	dl.JobID = jobID
	dl.AssetID = targetAssetID
	return dl, reqID, nil
}

// isSameOrigin reports whether targetURL and baseURL share the exact same HTTP(S) origin
// (scheme, case-insensitive hostname, and normalized default port) with no embedded userinfo.
func isSameOrigin(targetURL, baseURL string) bool {
	target, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil || target.User != nil || target.Opaque != "" {
		return false
	}
	base, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || base.User != nil || base.Opaque != "" {
		return false
	}
	targetScheme := strings.ToLower(target.Scheme)
	baseScheme := strings.ToLower(base.Scheme)
	if (targetScheme != "http" && targetScheme != "https") || targetScheme != baseScheme {
		return false
	}
	targetHost := strings.ToLower(target.Hostname())
	baseHost := strings.ToLower(base.Hostname())
	if targetHost == "" || baseHost == "" || targetHost != baseHost {
		return false
	}
	targetPort := normalizedOriginPort(targetScheme, target.Port())
	basePort := normalizedOriginPort(baseScheme, base.Port())
	return targetPort != "" && targetPort == basePort
}

func normalizedOriginPort(scheme, port string) string {
	if port != "" {
		return port
	}
	switch scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

func setErrorDetail(err error, key string, val any) error {
	var ce *exitcode.CodedError
	if !errors.As(err, &ce) {
		return err
	}
	existing, isMap := ce.Details.(map[string]any)
	if ce.Details != nil && !isMap {
		return err
	}
	merged := make(map[string]any, len(existing)+1)
	for k, v := range existing {
		merged[k] = v
	}
	merged[key] = val
	updated := *ce
	updated.Details = merged
	return &updated
}

func (a *App) newJobWatchCmd() *cobra.Command {
	var (
		interval time.Duration
		timeout  time.Duration
		outPath  string
		outDir   string
	)
	cmd := &cobra.Command{
		Use:   "watch <jobId>",
		Short: "Poll a job until it reaches a terminal state (optionally downloading outputs on success) or exits with code 20 on timeout",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dlTarget := (jobDownloadTarget{outPath: outPath, outDir: outDir}).normalized()
			if err := dlTarget.validate(false); err != nil {
				return err
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			job, meta, err := a.watchJob(cmd.Context(), client, args[0], interval, timeout)
			if err != nil {
				if dlTarget.isSet() {
					return setErrorDetail(err, "nextAction", dlTarget.watchHint(strings.TrimSpace(args[0])))
				}
				return err
			}
			reqID := ""
			if meta != nil {
				reqID = meta.RequestID
			}
			if err := jobFailure(job, map[string]any{"job": job}, reqID); err != nil {
				return err
			}
			if !dlTarget.isSet() {
				return a.emitSuccess(cmd.CommandPath(), profile, reqID, job)
			}
			extra, dlReqID, err := downloadJobOutputs(cmd.Context(), client, job, dlTarget.outPath, dlTarget.outDir)
			if err != nil {
				return exitcode.AddDetails(err, map[string]any{
					"jobId":      job.JobID,
					"jobStatus":  job.Status,
					"downloaded": false,
					"nextAction": dlTarget.downloadHint(job.JobID),
				})
			}
			if dlReqID != "" {
				reqID = dlReqID
			}
			resp := map[string]any{
				"jobId":  job.JobID,
				"status": job.Status,
				"job":    job,
			}
			for k, v := range extra {
				resp[k] = v
			}
			return a.emitSuccess(cmd.CommandPath(), profile, reqID, resp)
		},
	}
	cmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "Maximum wait duration before exiting with code 20")
	cmd.Flags().StringVar(&outPath, "out", "", "Download the completed job's primary output to this local file path upon success")
	cmd.Flags().StringVar(&outDir, "out-dir", "", "Download all completed job outputs into this local directory upon success")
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
			idemKey := strings.TrimSpace(a.flags.IdempotencyKey)
			if idemKey == "" {
				idemKey = "idem-" + uuid.NewString()
			}
			if a.flags.DryRun {
				return a.emitSuccess(cmd.CommandPath(), profile, "", map[string]any{
					"dryRun":         true,
					"endpoint":       "/v1/jobs/" + url.PathEscape(jobID) + "/cancel",
					"jobId":          jobID,
					"idempotencyKey": idemKey,
				})
			}
			var job api.Job
			meta, err := client.DoJSON(cmd.Context(), http.MethodPost, "/v1/jobs/"+url.PathEscape(jobID)+"/cancel", nil, &job, &api.RequestOptions{
				IdempotencyKey: idemKey,
			})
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
		outDir  string
		assetID string
		all     bool
	)
	cmd := &cobra.Command{
		Use:   "download <jobId>",
		Short: "Download a completed job's output(s) atomically with non-empty SHA-256 verification",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			jobID := strings.TrimSpace(args[0])
			targetAssetID := strings.TrimSpace(assetID)
			trimmedOut := strings.TrimSpace(outPath)
			trimmedOutDir := strings.TrimSpace(outDir)

			if all && targetAssetID != "" {
				return exitcode.InvalidArg("--all and --asset-id cannot be used together")
			}
			if trimmedOut != "" && trimmedOutDir != "" {
				return exitcode.InvalidArg("--out and --out-dir cannot be used together")
			}
			if all {
				if trimmedOutDir == "" {
					trimmedOutDir = trimmedOut
				}
				if trimmedOutDir == "" {
					return exitcode.InvalidArg("--out-dir (or --out <dir>) is required when using --all")
				}
				outDir = trimmedOutDir
			} else {
				if trimmedOutDir != "" {
					return exitcode.InvalidArg("--out-dir requires --all (or use --out <file-path> for a single output)")
				}
				if trimmedOut == "" {
					return exitcode.InvalidArg("--out <file-path> is required (or use --all --out-dir <dir>)")
				}
				outPath = trimmedOut
			}

			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}

			var reqID string
			if all {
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
				if job.JobID == "" {
					job.JobID = jobID
				}
				if err := jobFailure(&job, map[string]any{"job": &job}, reqID); err != nil {
					return err
				}
				downloads, dlReqID, err := downloadAllJobOutputs(cmd.Context(), client, &job, outDir)
				if err != nil {
					return err
				}
				if dlReqID != "" {
					reqID = dlReqID
				}
				return a.emitSuccess(cmd.CommandPath(), profile, reqID, map[string]any{
					"jobId":     jobID,
					"outDir":    outDir,
					"count":     len(downloads),
					"downloads": downloads,
				})
			}

			var jobPtr *api.Job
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
				if job.JobID == "" {
					job.JobID = jobID
				}
				if err := jobFailure(&job, map[string]any{"job": &job}, reqID); err != nil {
					return err
				}
				jobPtr = &job
			}

			dl, dlReqID, err := downloadSingleJobOutput(cmd.Context(), client, jobPtr, targetAssetID, outPath)
			if err != nil {
				return err
			}
			if dlReqID != "" {
				reqID = dlReqID
			}
			if dl.JobID == "" {
				dl.JobID = jobID
			}
			return a.emitSuccess(cmd.CommandPath(), profile, reqID, dl)
		},
	}
	cmd.Flags().StringVar(&outPath, "out", "", "Destination local file path (or directory when --all is set)")
	cmd.Flags().StringVar(&outDir, "out-dir", "", "Destination directory when downloading all outputs via --all")
	cmd.Flags().StringVar(&assetID, "asset-id", "", "Explicit output asset ID to download via /v1/assets/{assetId}/download")
	cmd.Flags().BoolVar(&all, "all", false, "Download all output assets of a multi-output job (e.g. image run --count 4) into --out-dir")
	return cmd
}

func normalizeJobListStatus(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	upper := strings.ToUpper(trimmed)
	switch upper {
	case "PENDING", "SUBMITTING", "RUNNING", "NEEDS_RECONCILE", "SUCCEEDED", "FAILED", "CANCELLED":
		return upper, nil
	default:
		return "", exitcode.InvalidArg(fmt.Sprintf("invalid --status %q (expected PENDING | SUBMITTING | RUNNING | NEEDS_RECONCILE | SUCCEEDED | FAILED | CANCELLED)", raw))
	}
}

func resolveDownloadFileName(jobID, assetID string, index int, serverFileName, contentType string) string {
	if clean := sanitizeDownloadFileName(serverFileName); clean != "" {
		return fmt.Sprintf("%02d-%s", index, clean)
	}
	ext := extFromContentType(contentType)
	return fmt.Sprintf("%s-%02d-%s%s", sanitizeDownloadToken(jobID, "job"), index, sanitizeDownloadToken(assetID, "asset"), ext)
}

func sanitizeDownloadFileName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	// Normalize Windows separators before extracting basename so `..\..\evil` cannot slip through on Unix.
	normalized := strings.ReplaceAll(trimmed, `\`, "/")
	base := normalized
	if idx := strings.LastIndexByte(base, '/'); idx >= 0 {
		base = base[idx+1:]
	}
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." || strings.Contains(base, "..") || strings.ContainsAny(base, `/\:`) {
		return ""
	}
	for _, r := range base {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return filepath.Base(base)
}

func sanitizeDownloadToken(raw, fallback string) string {
	clean := sanitizeDownloadFileName(raw)
	if clean == "" {
		return fallback
	}
	return clean
}

func extFromContentType(contentType string) string {
	ct := strings.TrimSpace(contentType)
	if mediaType, _, err := mime.ParseMediaType(ct); err == nil {
		ct = mediaType
	} else {
		ct = strings.TrimSpace(strings.Split(ct, ";")[0])
	}
	ct = strings.ToLower(ct)
	if ct == "" || ct == "application/octet-stream" {
		return ".bin"
	}
	switch ct {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/avif":
		return ".avif"
	case "video/mp4":
		return ".mp4"
	case "video/quicktime":
		return ".mov"
	case "video/webm":
		return ".webm"
	case "audio/mpeg":
		return ".mp3"
	case "audio/wav", "audio/x-wav", "audio/wave":
		return ".wav"
	case "audio/mp4", "audio/x-m4a":
		return ".m4a"
	case "audio/ogg":
		return ".ogg"
	case "audio/flac":
		return ".flac"
	case "audio/aac":
		return ".aac"
	case "application/x-subrip":
		return ".srt"
	case "text/vtt":
		return ".vtt"
	case "application/json":
		return ".json"
	case "application/zip":
		return ".zip"
	default:
		if exts, _ := mime.ExtensionsByType(ct); len(exts) > 0 {
			slices.Sort(exts)
			return exts[0]
		}
		return ".bin"
	}
}

// jobFailure turns a job that ended without a result into exit 1, so scripts cannot mistake it for success.
func jobFailure(job *api.Job, details map[string]any, requestID string) error {
	if !job.IsTerminal() || job.Succeeded() {
		return nil
	}
	details["jobId"] = job.JobID
	return terminalFailure("JOB", "job "+job.JobID, job.Status, job.ErrorCode, job.ErrorMsg, details, requestID)
}

func taskFailure(task *api.AsyncAiTask, details map[string]any, requestID string) error {
	if !task.IsTerminal() || task.Succeeded() {
		return nil
	}
	details["taskId"] = task.ID
	return terminalFailure("TASK", "AI task "+task.ID, task.Status, task.ErrorCode, task.ErrorMessage, details, requestID)
}

func terminalFailure(prefix, subject, status, errorCode, errorMessage string, details map[string]any, requestID string) error {
	status = strings.ToUpper(strings.TrimSpace(status))
	message := subject + " ended as " + status
	if reason := strings.Trim(errorCode+": "+errorMessage, ": "); reason != "" {
		message += " (" + reason + ")"
	}
	return exitcode.WithDetails(exitcode.GeneralError, prefix+"_"+status, message, details, requestID)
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

	const maxTransientRetries = 5
	transientErrors := 0
	lastStatus := "UNKNOWN"

	for {
		var job api.Job
		meta, err := client.DoJSON(ctx, http.MethodGet, "/v1/jobs/"+url.PathEscape(jobID), nil, &job, nil)
		if err != nil {
			if api.IsRetryablePollError(err) && transientErrors < maxTransientRetries && clk.Now().Before(deadline) {
				transientErrors++
				backoff := interval * time.Duration(transientErrors)
				if remaining := deadline.Sub(clk.Now()); backoff > remaining {
					backoff = remaining
				}
				if sleepErr := slp.Sleep(ctx, backoff); sleepErr != nil {
					return nil, meta, exitcode.TimeoutError(
						"JOB_WATCH_TIMEOUT",
						"job watch interrupted; resume with `pinepix job watch` without resubmitting",
						map[string]any{
							"jobId":      jobID,
							"status":     lastStatus,
							"nextAction": "pinepix job watch " + jobID + " --output json",
						},
					)
				}
				continue
			}
			var ce *exitcode.CodedError
			if errors.As(err, &ce) && ce.Code == exitcode.Timeout {
				return nil, meta, exitcode.TimeoutError(
					"JOB_WATCH_TIMEOUT",
					ce.Message+"; resume with `pinepix job watch` without resubmitting",
					map[string]any{
						"jobId":      jobID,
						"status":     lastStatus,
						"nextAction": "pinepix job watch " + jobID + " --output json",
					},
				)
			}
			return nil, meta, exitcode.AddDetails(err, map[string]any{
				"jobId":      jobID,
				"nextAction": "pinepix job watch " + jobID + " --output json",
			})
		}
		transientErrors = 0
		if job.Status != "" {
			lastStatus = job.Status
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
