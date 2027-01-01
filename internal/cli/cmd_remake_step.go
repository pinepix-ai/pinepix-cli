package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

const (
	remakesPath = "/v1/remakes"

	// The server applies a finished job to its project asynchronously, normally within seconds.
	remakeSettleInterval            = 2 * time.Second
	remakeSettleTimeout             = 2 * time.Minute
	remakeSettleMaxTransientRetries = 5
)

type remakeProject struct {
	ID           string          `json:"id"`
	Status       string          `json:"status"`
	ErrorCode    string          `json:"errorCode"`
	ErrorMessage string          `json:"errorMessage"`
	FinalAssetID string          `json:"finalAssetId"`
	CurrentJob   *api.Job        `json:"currentJob"`
	ImportJob    *api.Job        `json:"importJob"`
	Segments     []remakeSegment `json:"segments"`
}

type remakeSegment struct {
	ID           string   `json:"id"`
	Seq          int      `json:"seq"`
	Status       string   `json:"status"`
	ImageStatus  string   `json:"imageStatus"`
	ErrorCode    string   `json:"errorCode"`
	ErrorMessage string   `json:"errorMessage"`
	Job          *api.Job `json:"job"`
	ImageJob     *api.Job `json:"imageJob"`
}

func jobIs(job *api.Job, id string) bool { return job != nil && job.JobID == id }

func (p *remakeProject) segment(id string) *remakeSegment {
	for i := range p.Segments {
		if p.Segments[i].ID == id {
			return &p.Segments[i]
		}
	}
	return nil
}

func (p *remakeProject) summary() map[string]any {
	segments := make([]map[string]any, 0, len(p.Segments))
	for _, s := range p.Segments {
		segments = append(segments, map[string]any{
			"id": s.ID, "seq": s.Seq, "videoStatus": s.Status, "storyboardStatus": s.ImageStatus,
		})
	}
	out := map[string]any{"id": p.ID, "status": p.Status, "segments": segments}
	if p.FinalAssetID != "" {
		out["finalAssetId"] = p.FinalAssetID
	}
	if p.ErrorCode != "" {
		out["errorCode"] = p.ErrorCode
		out["errorMessage"] = p.ErrorMessage
	}
	return out
}

// projectStepPending reports whether the project still waits for the result of a project-level job.
func projectStepPending(p *remakeProject, jobID string) bool {
	if !jobIs(p.CurrentJob, jobID) {
		return false
	}
	switch p.Status {
	case "ANALYZING", "SCRIPTING", "DELIVERING":
		return true
	default:
		return false
	}
}

func remakePath(id string, parts ...string) string {
	path := remakesPath + "/" + url.PathEscape(id)
	for _, part := range parts {
		path += "/" + url.PathEscape(part)
	}
	return path
}

type waitOptions struct {
	noWait   bool
	timeout  time.Duration
	interval time.Duration
}

func (o *waitOptions) register(cmd *cobra.Command, timeout time.Duration) {
	cmd.Flags().BoolVar(&o.noWait, "no-wait", false, "Return immediately with jobId")
	cmd.Flags().DurationVar(&o.timeout, "timeout", timeout, "Maximum wait duration")
	cmd.Flags().DurationVar(&o.interval, "interval", 5*time.Second, "Polling interval")
}

// submitRemakeJob submits one step and waits until the project reflects its result, so the next step can start.
func (a *App) submitRemakeJob(
	cmd *cobra.Command,
	remakeID, endpoint string,
	payload map[string]any,
	wait waitOptions,
	pending func(*remakeProject, string) bool,
) error {
	var totalDeadline time.Time
	if wait.timeout > 0 {
		totalDeadline = a.clock().Now().Add(wait.timeout)
	}
	return a.submitBillableJobThen(cmd.Context(), cmd.CommandPath(), endpoint, payload,
		wait.noWait, wait.interval, wait.timeout,
		func(ctx context.Context, client *api.Client, job *api.Job) (map[string]any, error) {
			project, err := a.waitRemakeSettled(ctx, client, remakeID, job.JobID, totalDeadline, pending)
			if err != nil {
				return nil, err
			}
			return map[string]any{"project": project.summary()}, nil
		})
}

func (a *App) waitRemakeSettled(
	ctx context.Context,
	client *api.Client,
	remakeID, jobID string,
	totalDeadline time.Time,
	pending func(*remakeProject, string) bool,
) (*remakeProject, error) {
	clk := a.clock()
	slp := a.sleeper()
	deadline := clk.Now().Add(remakeSettleTimeout)
	if !totalDeadline.IsZero() && totalDeadline.Before(deadline) {
		deadline = totalDeadline
	}
	settleTimeoutErr := func(msg string) error {
		return exitcode.TimeoutError("REMAKE_SYNC_TIMEOUT", msg, map[string]any{
			"remakeId":   remakeID,
			"jobId":      jobID,
			"nextAction": "pinepix remake step get " + remakeID + " --output json",
		})
	}
	transientErrors := 0
	for {
		var project remakeProject
		_, err := client.DoJSON(ctx, http.MethodGet, remakePath(remakeID), nil, &project, nil)
		if err == nil {
			transientErrors = 0
			if !pending(&project, jobID) {
				return &project, nil
			}
		} else {
			if errors.Is(ctx.Err(), context.Canceled) {
				return nil, settleTimeoutErr("waiting for remake state sync was cancelled; check it with `pinepix remake step get` without resubmitting")
			}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, settleTimeoutErr("the job finished but the remake has not been updated yet; check it with `pinepix remake step get` without resubmitting")
			}
			if !api.IsRetryablePollError(err) || transientErrors >= remakeSettleMaxTransientRetries {
				if exitcode.CodeOf(err) == exitcode.Timeout {
					return nil, settleTimeoutErr("the job finished but the remake has not been updated yet; check it with `pinepix remake step get` without resubmitting")
				}
				return nil, exitcode.AddDetails(err, map[string]any{
					"remakeId":   remakeID,
					"jobId":      jobID,
					"nextAction": "pinepix remake step get " + remakeID + " --output json",
				})
			}
			transientErrors++
		}
		remaining := deadline.Sub(clk.Now())
		if remaining <= 0 {
			return nil, settleTimeoutErr("the job finished but the remake has not been updated yet; check it with `pinepix remake step get` without resubmitting")
		}
		waitDur := remakeSettleInterval
		if transientErrors > 0 {
			waitDur = remakeSettleInterval * time.Duration(transientErrors)
		}
		if waitDur > remaining {
			waitDur = remaining
		}
		if sleepErr := slp.Sleep(ctx, waitDur); sleepErr != nil {
			if errors.Is(sleepErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				return nil, settleTimeoutErr("waiting for remake state sync was cancelled; check it with `pinepix remake step get` without resubmitting")
			}
			return nil, settleTimeoutErr("the job finished but the remake has not been updated yet; check it with `pinepix remake step get` without resubmitting")
		}
	}
}

func (a *App) newRemakeStepCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "step",
		Short: "Run a viral-video remake one step at a time, with a credit ceiling on every paid step (/v1/remakes)",
	}
	cmd.AddCommand(
		a.newRemakeStepOptionsCmd(),
		a.newRemakeStepPeopleCmd(),
		a.newRemakeStepCreateCmd(),
		a.newRemakeStepListCmd(),
		a.newRemakeStepGetCmd(),
		a.newRemakeStepSettingsCmd(),
		a.newRemakeStepQuoteCmd(),
		a.newRemakeStepEraseCmd(),
		a.newRemakeStepAnalyzeCmd(),
		a.newRemakeStepScriptCmd(),
		a.newRemakeStepPromptsCmd(),
		a.newRemakeStepEditCmd(),
		a.newRemakeStepStoryboardCmd(),
		a.newRemakeStepVideoCmd(),
		a.newRemakeStepSelectVersionCmd(),
		a.newRemakeStepDeliverCmd(),
	)
	return cmd
}

func (a *App) newRemakeStepOptionsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "options",
		Short: "List remake video models and the default storyboard image model (GET /v1/remakes/options)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.fetchJSON(cmd, http.MethodGet, remakesPath+"/options", nil)
		},
	}
}

func (a *App) newRemakeStepPeopleCmd() *cobra.Command {
	var (
		sourceAsset string
		language    string
		refresh     bool
		wait        waitOptions
	)
	cmd := &cobra.Command{
		Use:   "people",
		Short: "Identify the people in a reference video, free (POST /v1/remakes/source-people)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			source := strings.TrimSpace(sourceAsset)
			if source == "" {
				return exitcode.InvalidArg("--source-asset is required")
			}
			payload := map[string]any{"sourceAssetId": source}
			query := url.Values{"sourceAssetId": {source}}
			if lang := strings.TrimSpace(language); lang != "" {
				payload["language"] = lang
				query.Set("language", lang)
			}
			if refresh {
				payload["forceRefresh"] = true
			}
			endpoint := remakesPath + "/source-people"
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			if a.flags.DryRun {
				return a.emitSuccess(cmd.CommandPath(), profile, "", map[string]any{
					"dryRun": true, "method": http.MethodPost, "endpoint": endpoint, "payload": payload,
				})
			}
			var people map[string]any
			meta, err := client.DoJSON(cmd.Context(), http.MethodPost, endpoint, payload, &people, nil)
			if err != nil {
				return err
			}
			jobID, _ := people["jobId"].(string)
			if !wait.noWait && people["status"] == "RUNNING" && jobID != "" {
				job, _, err := a.watchJob(cmd.Context(), client, jobID, wait.interval, wait.timeout)
				if err != nil {
					return err
				}
				if err := jobFailure(job, map[string]any{"job": job}, meta.RequestID); err != nil {
					return err
				}
				people = nil
				meta, err = client.DoJSON(cmd.Context(), http.MethodGet, endpoint, nil, &people, &api.RequestOptions{Query: query})
				if err != nil {
					return err
				}
			}
			if people["status"] == "FAILED" {
				return exitcode.WithDetails(exitcode.GeneralError, "JOB_FAILED",
					"identifying the people in the video failed", people, meta.RequestID)
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, people)
		},
	}
	cmd.Flags().StringVar(&sourceAsset, "source-asset", "", "Reference video asset ID (required)")
	cmd.Flags().StringVar(&language, "language", "", "Description language (use the same value as remake step create)")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Ignore the cached result and identify again")
	wait.register(cmd, 10*time.Minute)
	return cmd
}

// parseCharacterBindings accepts "<characterId>" or "<characterId>=<personId>".
func parseCharacterBindings(raw []string) ([]map[string]any, error) {
	bindings := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		id, person, found := strings.Cut(item, "=")
		id, person = strings.TrimSpace(id), strings.ToUpper(strings.TrimSpace(person))
		if id == "" || (found && person == "") {
			return nil, exitcode.InvalidArg("--character must be <characterId> or <characterId>=<personId>, e.g. 123=P1")
		}
		binding := map[string]any{"characterId": id}
		if found {
			binding["sourcePersonId"] = person
		}
		bindings = append(bindings, binding)
	}
	return bindings, nil
}

type remakeSettingFlags struct {
	videoModel   string
	resolution   string
	aspectRatio  string
	imageModel   string
	channel      string
	voiceID      string
	burnSubtitle bool
	noDialogue   bool
}

func (f *remakeSettingFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.videoModel, "video-model", "", "Video model code (see remake step options)")
	cmd.Flags().StringVar(&f.resolution, "resolution", "", "Video resolution (e.g. 720p)")
	cmd.Flags().StringVar(&f.aspectRatio, "aspect-ratio", "", "Aspect ratio (server default 9:16)")
	cmd.Flags().StringVar(&f.imageModel, "image-model", "", "Storyboard image model code; storyboards are unavailable without it")
	cmd.Flags().StringVar(&f.channel, "channel", "", "Video channel: normal")
	cmd.Flags().StringVar(&f.voiceID, "voice-id", "", "Voice ID for the whole video (see character voices)")
	cmd.Flags().BoolVar(&f.burnSubtitle, "burn-subtitle", false, "Burn voiceover subtitles into the final video")
	cmd.Flags().BoolVar(&f.noDialogue, "no-dialogue", false, "Produce a video without voiceover")
}

func (f *remakeSettingFlags) payload(cmd *cobra.Command) (map[string]any, error) {
	settings := map[string]any{}
	for key, value := range map[string]string{
		"videoModel": f.videoModel, "videoResolution": f.resolution, "aspectRatio": f.aspectRatio,
		"imageModel": f.imageModel, "voiceId": f.voiceID,
	} {
		if v := strings.TrimSpace(value); v != "" {
			settings[key] = v
		}
	}
	channel, err := normalizeChannel(f.channel)
	if err != nil {
		return nil, err
	}
	if channel != "" {
		settings["videoChannel"] = channel
	}
	if cmd.Flags().Changed("burn-subtitle") {
		settings["burnSubtitle"] = f.burnSubtitle
	}
	if cmd.Flags().Changed("no-dialogue") {
		settings["noDialogue"] = f.noDialogue
	}
	return settings, nil
}

func (a *App) newRemakeStepCreateCmd() *cobra.Command {
	var (
		sourceAsset  string
		link         string
		title        string
		productID    string
		country      string
		language     string
		characters   []string
		environments []string
		settings     remakeSettingFlags
		wait         waitOptions
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a step-by-step remake from a staged video or Douyin link; spends no credits (POST /v1/remakes)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			source, link := strings.TrimSpace(sourceAsset), strings.TrimSpace(link)
			if (source == "") == (link == "") {
				return exitcode.InvalidArg("exactly one of --source-asset or --link is required")
			}
			if strings.TrimSpace(language) == "" || strings.TrimSpace(settings.videoModel) == "" {
				return exitcode.InvalidArg("--language and --video-model are required")
			}
			settingsPayload, err := settings.payload(cmd)
			if err != nil {
				return err
			}
			bindings, err := parseCharacterBindings(characters)
			if err != nil {
				return err
			}
			if len(bindings) > 0 {
				settingsPayload["characterBindings"] = bindings
			}
			if len(environments) > 0 {
				settingsPayload["environmentImageIds"] = environments
			}
			payload := map[string]any{"language": strings.TrimSpace(language), "settings": settingsPayload}
			for key, value := range map[string]string{
				"sourceAssetId": source, "douyinText": link, "title": title,
				"productId": productID, "targetCountry": country,
			} {
				if v := strings.TrimSpace(value); v != "" {
					payload[key] = v
				}
			}
			return a.createRemake(cmd, payload, wait)
		},
	}
	cmd.Flags().StringVar(&sourceAsset, "source-asset", "", "Reference video asset ID (or use --link)")
	cmd.Flags().StringVar(&link, "link", "", "Douyin share text, link, or video ID (or use --source-asset)")
	cmd.Flags().StringVar(&title, "title", "", "Optional project title")
	cmd.Flags().StringVar(&productID, "product-id", "", "Product library ID to feature")
	cmd.Flags().StringVar(&country, "country", "", "Target country code (e.g. US)")
	cmd.Flags().StringVar(&language, "language", "", "Voiceover language code, e.g. en (required)")
	cmd.Flags().StringArrayVar(&characters, "character", nil, "Replacement character as <characterId>[=<personId>], person IDs come from remake step people (repeatable, max 6)")
	cmd.Flags().StringSliceVar(&environments, "environment", nil, "Background reference image asset IDs (max 3)")
	settings.register(cmd)
	wait.register(cmd, 10*time.Minute)
	return cmd
}

func (a *App) createRemake(cmd *cobra.Command, payload map[string]any, wait waitOptions) error {
	if a.flags.DryRun {
		return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost, remakesPath, payload, false)
	}
	client, profile, err := a.newAPIClient()
	if err != nil {
		return err
	}
	idemKey := a.idempotencyKey()
	var raw json.RawMessage
	meta, err := client.DoJSON(cmd.Context(), http.MethodPost, remakesPath, payload, &raw,
		&api.RequestOptions{IdempotencyKey: idemKey})
	if err != nil {
		return err
	}
	var project remakeProject
	if err := json.Unmarshal(raw, &project); err != nil {
		return exitcode.Wrap(exitcode.GeneralError, "RESPONSE_DECODE_ERROR", "failed to decode server response", err)
	}
	data := map[string]any{"idempotencyKey": idemKey, "result": raw}
	if job := project.ImportJob; job != nil {
		if !wait.noWait && !job.IsTerminal() {
			job, _, err = a.watchJob(cmd.Context(), client, job.JobID, wait.interval, wait.timeout)
			if err != nil {
				return exitcode.AddDetails(err, map[string]any{"idempotencyKey": idemKey, "remakeId": project.ID})
			}
		}
		data["importJob"] = job
		if job.IsTerminal() && !job.Succeeded() {
			data["remakeId"] = project.ID
			return jobFailure(job, data, meta.RequestID)
		}
	}
	return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, data)
}

func (a *App) idempotencyKey() string {
	if key := strings.TrimSpace(a.flags.IdempotencyKey); key != "" {
		return key
	}
	return "idem-" + uuid.NewString()
}

func (a *App) newRemakeStepListCmd() *cobra.Command {
	var (
		limit  int
		cursor string
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all remakes, both managed and step-by-step (GET /v1/remakes)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := validateLimit(limit, 1, 0); err != nil {
				return err
			}
			query := url.Values{"limit": {strconv.Itoa(limit)}}
			if c := strings.TrimSpace(cursor); c != "" {
				query.Set("cursor", c)
			}
			return a.fetchJSON(cmd, http.MethodGet, remakesPath+"?"+query.Encode(), nil)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "Maximum remake projects to return")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Pagination cursor")
	return cmd
}

func (a *App) newRemakeStepGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "get <remakeId>",
		Short: "Fetch a remake with its analysis, script, segments, and versions (GET /v1/remakes/{id})",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.fetchJSON(cmd, http.MethodGet, remakePath(args[0]), nil)
		},
	}
}

func (a *App) newRemakeStepSettingsCmd() *cobra.Command {
	var (
		settings   remakeSettingFlags
		clearImage bool
	)
	cmd := &cobra.Command{
		Use:   "settings <remakeId>",
		Short: "Change generation settings; characters are fixed at creation (PATCH /v1/remakes/{id}/settings)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := settings.payload(cmd)
			if err != nil {
				return err
			}
			if clearImage {
				if payload["imageModel"] != nil {
					return exitcode.InvalidArg("--image-model and --clear-image-model cannot be combined")
				}
				payload["clearImageModel"] = true
			}
			if len(payload) == 0 {
				return exitcode.InvalidArg("at least one setting is required")
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPatch,
				remakePath(args[0], "settings"), payload, false)
		},
	}
	settings.register(cmd)
	cmd.Flags().BoolVar(&clearImage, "clear-image-model", false, "Stop using storyboards")
	return cmd
}

func (a *App) newRemakeStepQuoteCmd() *cobra.Command {
	var (
		segments []string
		channel  string
	)
	cmd := &cobra.Command{
		Use:   "quote <remakeId>",
		Short: "Quote the remaining storyboard and video credits per segment (POST /v1/remakes/{id}/quote)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := map[string]any{}
			if len(segments) > 0 {
				payload["segmentIds"] = segments
			}
			normalized, err := normalizeChannel(channel)
			if err != nil {
				return err
			}
			if normalized != "" {
				payload["videoChannel"] = normalized
			}
			return a.fetchJSON(cmd, http.MethodPost, remakePath(args[0], "quote"), payload)
		},
	}
	cmd.Flags().StringSliceVar(&segments, "segment", nil, "Segment IDs (default: all)")
	cmd.Flags().StringVar(&channel, "channel", "", "Quote for this video channel: normal")
	return cmd
}

func (a *App) newRemakeStepEraseCmd() *cobra.Command {
	var (
		method   string
		model    string
		areaRaw  string
		areasRaw string
		wait     waitOptions
	)
	cmd := &cobra.Command{
		Use:   "erase <remakeId>",
		Short: "Optional paid step: erase subtitles from the reference video before analysis (POST /v1/remakes/{id}/erase)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := map[string]any{}
			if v := strings.TrimSpace(method); v != "" {
				payload["method"] = strings.ToUpper(v)
			}
			if v := strings.TrimSpace(model); v != "" {
				payload["model"] = strings.ToUpper(v)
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
			// analyze reads the erase job result directly, so there is no project state to wait for.
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), remakePath(args[0], "erase"), payload,
				wait.noWait, wait.interval, wait.timeout)
		},
	}
	cmd.Flags().StringVar(&method, "method", "", "Erase method: AUTO | AUTO_AREA | CUSTOM")
	cmd.Flags().StringVar(&model, "model", "", "Erase model: STANDARD | AREA")
	cmd.Flags().StringVar(&areaRaw, "area", "", "Normalized area JSON {x,y,width,height} for AUTO_AREA")
	cmd.Flags().StringVar(&areasRaw, "areas", "", "JSON array of normalized areas for CUSTOM (1-10)")
	wait.register(cmd, 10*time.Minute)
	return cmd
}

func (a *App) newRemakeStepAnalyzeCmd() *cobra.Command {
	var (
		useErased bool
		refresh   bool
		overwrite bool
		wait      waitOptions
	)
	cmd := &cobra.Command{
		Use:   "analyze <remakeId>",
		Short: "Break the reference video into shots and people, free (POST /v1/remakes/{id}/analyze)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := map[string]any{}
			if cmd.Flags().Changed("use-erased") {
				payload["useErased"] = useErased
			}
			if refresh {
				payload["forceRefresh"] = true
			}
			if overwrite {
				payload["overwriteExistingVersions"] = true
			}
			return a.submitRemakeJob(cmd, args[0], remakePath(args[0], "analyze"), payload, wait, projectStepPending)
		},
	}
	cmd.Flags().BoolVar(&useErased, "use-erased", false, "Analyze the subtitle-erased video (default: used when erase was run)")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Ignore the cached analysis")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "Confirm discarding the existing script, storyboards, and segment videos")
	wait.register(cmd, 15*time.Minute)
	return cmd
}

func (a *App) newRemakeStepScriptCmd() *cobra.Command {
	var (
		mode      string
		overwrite bool
		wait      waitOptions
	)
	cmd := &cobra.Command{
		Use:   "script <remakeId>",
		Short: "Write the segment script from the analysis, free (POST /v1/remakes/{id}/script)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := map[string]any{}
			switch m := strings.ToUpper(strings.TrimSpace(mode)); m {
			case "":
			case "ALL", "SRT_ONLY", "STORYBOARD_ONLY":
				payload["mode"] = m
			default:
				return exitcode.InvalidArg("--mode must be ALL, SRT_ONLY, or STORYBOARD_ONLY")
			}
			if overwrite {
				payload["overwriteExistingVersions"] = true
			}
			return a.submitRemakeJob(cmd, args[0], remakePath(args[0], "script"), payload, wait, projectStepPending)
		},
	}
	cmd.Flags().StringVar(&mode, "mode", "", "ALL (default) | SRT_ONLY | STORYBOARD_ONLY")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "Confirm discarding existing storyboards and segment videos")
	wait.register(cmd, 15*time.Minute)
	return cmd
}

func (a *App) newRemakeStepPromptsCmd() *cobra.Command {
	var (
		segments []string
		wait     waitOptions
	)
	cmd := &cobra.Command{
		Use:   "prompts <remakeId>",
		Short: "Rewrite video prompts from the current voiceover and storyboards, free (POST /v1/remakes/{id}/prompts)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := map[string]any{}
			if len(segments) > 0 {
				payload["segmentIds"] = segments
			}
			return a.submitRemakeJob(cmd, args[0], remakePath(args[0], "prompts"), payload, wait, projectStepPending)
		},
	}
	cmd.Flags().StringSliceVar(&segments, "segment", nil, "Segment IDs (default: all)")
	wait.register(cmd, 15*time.Minute)
	return cmd
}

func (a *App) newRemakeStepEditCmd() *cobra.Command {
	var (
		segment  string
		duration int
		texts    = map[string]*string{}
	)
	cmd := &cobra.Command{
		Use:   "edit <remakeId>",
		Short: "Edit one segment's voiceover, visuals, prompts, or duration (PATCH /v1/remakes/{id}/segments/{segmentId})",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(segment) == "" {
				return exitcode.InvalidArg("--segment is required")
			}
			payload := map[string]any{}
			for flag, key := range map[string]string{
				"voiceover": "voiceover", "visual": "visual", "prompt": "prompt", "image-prompt": "imagePrompt",
			} {
				if cmd.Flags().Changed(flag) {
					payload[key] = *texts[flag]
				}
			}
			if cmd.Flags().Changed("duration") {
				if duration < 1 || duration > 60 {
					return exitcode.InvalidArg("--duration must be between 1 and 60 seconds")
				}
				payload["durationSeconds"] = duration
			}
			if len(payload) == 0 {
				return exitcode.InvalidArg("at least one field to edit is required")
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPatch,
				remakePath(args[0], "segments", strings.TrimSpace(segment)), payload, false)
		},
	}
	cmd.Flags().StringVar(&segment, "segment", "", "Segment ID (required)")
	texts["voiceover"] = cmd.Flags().String("voiceover", "", "Spoken line; run remake step prompts afterwards so the video prompt matches")
	texts["visual"] = cmd.Flags().String("visual", "", "Scene description")
	texts["prompt"] = cmd.Flags().String("prompt", "", "Video prompt")
	texts["image-prompt"] = cmd.Flags().String("image-prompt", "", "Storyboard image prompt")
	cmd.Flags().IntVar(&duration, "duration", 0, "Segment duration in seconds (1-60)")
	return cmd
}

func (a *App) newRemakeStepStoryboardCmd() *cobra.Command {
	var (
		segments   []string
		regenerate bool
		wait       waitOptions
	)
	cmd := &cobra.Command{
		Use:   "storyboard <remakeId>",
		Short: "Paid step: draw storyboard images for one segment, or for all segments that lack one (POST /v1/remakes/{id}/...)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cleanedSegments := make([]string, 0, len(segments))
			for _, raw := range segments {
				seg := strings.TrimSpace(raw)
				if seg == "" {
					return exitcode.InvalidArg("--segment must not contain empty segment IDs")
				}
				cleanedSegments = append(cleanedSegments, seg)
			}
			if cmd.Flags().Changed("segment") && len(cleanedSegments) == 0 {
				return exitcode.InvalidArg("--segment must not be empty")
			}
			if len(cleanedSegments) != 1 {
				if cmd.Flags().Changed("timeout") || cmd.Flags().Changed("interval") {
					return exitcode.InvalidArg("--timeout and --interval apply only when targeting a single --segment (batch mode returns without waiting)")
				}
				return a.submitStoryboardBatch(cmd, args[0], cleanedSegments, regenerate)
			}
			segment := cleanedSegments[0]
			return a.submitRemakeJob(cmd, args[0], remakePath(args[0], "segments", segment, "storyboard"),
				map[string]any{}, wait, func(p *remakeProject, jobID string) bool {
					s := p.segment(segment)
					return s != nil && jobIs(s.ImageJob, jobID) && s.ImageStatus == "GENERATING"
				})
		},
	}
	cmd.Flags().StringSliceVar(&segments, "segment", nil, "Segment IDs; one ID redraws that segment and waits, otherwise a batch is submitted without waiting")
	cmd.Flags().BoolVar(&regenerate, "regenerate", false, "In a batch, also redraw segments that already have a storyboard")
	wait.register(cmd, 10*time.Minute)
	return cmd
}

// submitStoryboardBatch checks the ceiling against a quote before submitting. The batch endpoint answers 200 even
// when the credit guard rejects some segments, so rejected segments are also turned into an error afterwards.
func (a *App) submitStoryboardBatch(cmd *cobra.Command, remakeID string, segmentIDs []string, regenerate bool) error {
	client, profile, err := a.newAPIClient()
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	quotePayload := map[string]any{}
	payload := map[string]any{"onlyPending": !regenerate}
	if len(segmentIDs) > 0 {
		quotePayload["segmentIds"] = segmentIDs
		payload["segmentIds"] = segmentIDs
	}
	var quote struct {
		Segments []struct {
			SegmentID         string `json:"segmentId"`
			StoryboardCredits int64  `json:"storyboardCredits"`
			StoryboardReady   bool   `json:"storyboardReady"`
		} `json:"segments"`
	}
	if _, err := client.DoJSON(ctx, http.MethodPost, remakePath(remakeID, "quote"), quotePayload, &quote, nil); err != nil {
		return err
	}
	var estimated int64
	quoted := map[string]bool{}
	targets := map[string]bool{}
	for _, s := range quote.Segments {
		quoted[s.SegmentID] = true
		if regenerate || !s.StoryboardReady {
			estimated += s.StoryboardCredits
			targets[s.SegmentID] = true
		}
	}
	if len(segmentIDs) > 0 {
		for _, id := range segmentIDs {
			if !quoted[id] {
				return exitcode.InvalidArg(fmt.Sprintf("unknown or invalid batch target segment %q", id))
			}
		}
	}

	idemKey := a.idempotencyKey()
	ceiling := a.creditCeilingPtr()
	endpoint := remakePath(remakeID, "storyboards", "batch")
	if a.flags.DryRun {
		return a.emitSuccess(cmd.CommandPath(), profile, "", addTaskInfo(map[string]any{
			"dryRun": true, "method": http.MethodPost, "endpoint": endpoint, "idempotencyKey": idemKey,
			"creditCeiling": ceiling, "estimatedCredits": estimated, "payload": payload,
		}, client))
	}
	if estimated > 0 && (ceiling == nil || *ceiling < estimated) {
		return exitcode.ConfirmationError("CREDIT_APPROVAL_REQUIRED",
			fmt.Sprintf("drawing %d storyboards is estimated at %d credits; confirm with the user, then retry with --credit-ceiling %d",
				len(targets), estimated, estimated),
			map[string]any{
				"estimatedCredits": estimated, "minimumCreditCeiling": estimated, "idempotencyKey": idemKey,
			}, "")
	}

	var project remakeProject
	meta, err := client.DoJSON(ctx, http.MethodPost, endpoint, payload, &project,
		&api.RequestOptions{IdempotencyKey: idemKey, CreditCeiling: ceiling})
	if err != nil {
		return err
	}
	submitted, failed := []map[string]any{}, []map[string]any{}
	codes := map[string]bool{}
	for _, s := range project.Segments {
		if !targets[s.ID] {
			continue
		}
		switch s.ImageStatus {
		case "GENERATING":
			item := map[string]any{"segmentId": s.ID, "seq": s.Seq}
			if s.ImageJob != nil {
				item["jobId"] = s.ImageJob.JobID
			}
			submitted = append(submitted, item)
		case "FAILED":
			codes[s.ErrorCode] = true
			failed = append(failed, map[string]any{
				"segmentId": s.ID, "seq": s.Seq, "errorCode": s.ErrorCode, "errorMessage": s.ErrorMessage,
			})
		}
	}
	data := map[string]any{
		"idempotencyKey": idemKey, "estimatedCredits": estimated, "submitted": submitted, "project": project.summary(),
	}
	if len(failed) == 0 {
		return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, data)
	}
	data["failed"] = failed
	message := fmt.Sprintf("%d storyboards were submitted and %d were not; submitted ones keep running", len(submitted), len(failed))
	switch {
	case codes["CREDIT_INSUFFICIENT"] || codes["API_KEY_DAILY_LIMIT_EXCEEDED"]:
		return exitcode.PolicyError("STORYBOARD_BATCH_BLOCKED", message, data, meta.RequestID)
	case codes["CREDIT_APPROVAL_REQUIRED"]:
		return exitcode.ConfirmationError("CREDIT_APPROVAL_REQUIRED", message+"; a higher --credit-ceiling is needed", data, meta.RequestID)
	case codes["TASK_BUDGET_EXCEEDED"]:
		return exitcode.ConfirmationError("TASK_BUDGET_EXCEEDED", message+"; a higher --task-credit-budget is needed", data, meta.RequestID)
	default:
		return exitcode.WithDetails(exitcode.GeneralError, "STORYBOARD_BATCH_PARTIAL", message, data, meta.RequestID)
	}
}

func (a *App) newRemakeStepVideoCmd() *cobra.Command {
	var (
		segment    string
		model      string
		prompt     string
		duration   int
		resolution string
		channel    string
		revision   string
		keep       bool
		wait       waitOptions
	)
	cmd := &cobra.Command{
		Use:   "video <remakeId>",
		Short: "Paid step: generate or redo one segment's video (POST /v1/remakes/{id}/segments/{segmentId}/video)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			segmentID := strings.TrimSpace(segment)
			if segmentID == "" {
				return exitcode.InvalidArg("--segment is required")
			}
			payload := map[string]any{}
			for key, value := range map[string]string{
				"model": model, "prompt": prompt, "resolution": resolution, "revisionInstruction": revision,
			} {
				if v := strings.TrimSpace(value); v != "" {
					payload[key] = v
				}
			}
			normalized, err := normalizeChannel(channel)
			if err != nil {
				return err
			}
			if normalized != "" {
				payload["channel"] = normalized
			}
			if cmd.Flags().Changed("duration") {
				if duration < 1 || duration > 60 {
					return exitcode.InvalidArg("--duration must be between 1 and 60 seconds")
				}
				payload["durationSeconds"] = duration
			}
			if keep {
				payload["autoAttach"] = false
			}
			return a.submitRemakeJob(cmd, args[0], remakePath(args[0], "segments", segmentID, "video"), payload, wait,
				func(p *remakeProject, jobID string) bool {
					s := p.segment(segmentID)
					return s != nil && jobIs(s.Job, jobID) && s.Status == "GENERATING"
				})
		},
	}
	cmd.Flags().StringVar(&segment, "segment", "", "Segment ID (required)")
	cmd.Flags().StringVar(&model, "model", "", "Use another video model for this run")
	cmd.Flags().StringVar(&prompt, "prompt", "", "Custom prompt; replaces the default prompt and all default reference media")
	cmd.Flags().IntVar(&duration, "duration", 0, "Duration in seconds for this run (1-60)")
	cmd.Flags().StringVar(&resolution, "resolution", "", "Resolution for this run")
	cmd.Flags().StringVar(&channel, "channel", "", "Video channel for this run: normal (overrides a project set to slow on the web)")
	cmd.Flags().StringVar(&revision, "revision", "", "What to change compared with the last version")
	cmd.Flags().BoolVar(&keep, "keep-current", false, "Save the result as another version without selecting it")
	wait.register(cmd, 30*time.Minute)
	return cmd
}

func (a *App) newRemakeStepSelectVersionCmd() *cobra.Command {
	var segment, version, kind string
	cmd := &cobra.Command{
		Use:   "select-version <remakeId>",
		Short: "Switch a segment to an earlier video or storyboard, free (POST /v1/remakes/{id}/segments/{segmentId}/select-version)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(segment) == "" || strings.TrimSpace(version) == "" {
				return exitcode.InvalidArg("--segment and --version-id are required")
			}
			k := strings.ToUpper(strings.TrimSpace(kind))
			if k != "VIDEO" && k != "STORYBOARD" {
				return exitcode.InvalidArg("--kind must be VIDEO or STORYBOARD")
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				remakePath(args[0], "segments", strings.TrimSpace(segment), "select-version"),
				map[string]any{"kind": k, "versionId": strings.TrimSpace(version)}, false)
		},
	}
	cmd.Flags().StringVar(&segment, "segment", "", "Segment ID (required)")
	cmd.Flags().StringVar(&version, "version-id", "", "Version ID from videoVersions or imageVersions (required)")
	cmd.Flags().StringVar(&kind, "kind", "VIDEO", "VIDEO | STORYBOARD")
	return cmd
}

func (a *App) newRemakeStepDeliverCmd() *cobra.Command {
	var (
		burnSubtitle bool
		srtFile      string
		wait         waitOptions
	)
	cmd := &cobra.Command{
		Use:   "deliver <remakeId>",
		Short: "Join all segment videos into the final video, free (POST /v1/remakes/{id}/deliver)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := map[string]any{}
			if cmd.Flags().Changed("burn-subtitle") {
				payload["burnSubtitle"] = burnSubtitle
			}
			if path := strings.TrimSpace(srtFile); path != "" {
				srt, err := readBoundedFile(path, defaultMaxLocalInputFileBytes, "SRT_READ_ERROR", "--srt-file")
				if err != nil {
					return err
				}
				payload["subtitleSrt"] = string(srt)
			}
			return a.submitRemakeJob(cmd, args[0], remakePath(args[0], "deliver"), payload, wait, projectStepPending)
		},
	}
	cmd.Flags().BoolVar(&burnSubtitle, "burn-subtitle", false, "Burn subtitles (default: the project setting)")
	cmd.Flags().StringVar(&srtFile, "srt-file", "", "Burn this SRT file instead of the generated subtitles")
	wait.register(cmd, 15*time.Minute)
	return cmd
}
