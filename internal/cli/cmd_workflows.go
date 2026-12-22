package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func (a *App) newRemakeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remake",
		Short: "Pine Pix viral-video managed remake workflows (/v1/remakes/managed)",
	}

	var (
		quoteSourceAsset string
		quoteDuration    int
		quoteSegments    int
		quoteEraseSub    bool
		quoteProductID   string
		quoteNoDialogue  bool
		quoteSettingsRaw string
	)
	quoteCmd := &cobra.Command{
		Use:   "quote",
		Short: "Estimate credits for a managed remake project via POST /v1/remakes/managed/quote",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(quoteSourceAsset) == "" && quoteDuration <= 0 {
				return exitcode.InvalidArg("either --source-asset or --duration is required")
			}
			settings, err := parseJSONMapOrDefault(quoteSettingsRaw, map[string]any{})
			if err != nil {
				return err
			}
			payload := map[string]any{"settings": settings}
			if strings.TrimSpace(quoteSourceAsset) != "" {
				payload["sourceAssetId"] = strings.TrimSpace(quoteSourceAsset)
			}
			if quoteDuration > 0 {
				payload["durationSeconds"] = quoteDuration
			}
			if quoteSegments > 0 {
				payload["segmentCount"] = quoteSegments
			}
			if cmd.Flags().Changed("erase-subtitles") {
				payload["eraseSubtitles"] = quoteEraseSub
			}
			if strings.TrimSpace(quoteProductID) != "" {
				payload["productId"] = strings.TrimSpace(quoteProductID)
			}
			if cmd.Flags().Changed("no-dialogue") {
				payload["noDialogue"] = quoteNoDialogue
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodPost, "/v1/remakes/managed/quote", payload, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	quoteCmd.Flags().StringVar(&quoteSourceAsset, "source-asset", "", "Staged reference video asset ID (sourceAssetId)")
	quoteCmd.Flags().IntVar(&quoteDuration, "duration", 0, "Fallback duration in seconds when sourceAssetId is omitted")
	quoteCmd.Flags().IntVar(&quoteSegments, "segments", 0, "Optional expected segment count")
	quoteCmd.Flags().BoolVar(&quoteEraseSub, "erase-subtitles", false, "Include subtitle erasure in quote")
	quoteCmd.Flags().StringVar(&quoteProductID, "product-id", "", "Optional product library ID")
	quoteCmd.Flags().BoolVar(&quoteNoDialogue, "no-dialogue", false, "Indicate video has no spoken dialogue")
	quoteCmd.Flags().StringVar(&quoteSettingsRaw, "settings", "{}", "Remake Settings JSON object")

	var (
		sourceAsset   string
		douyinText    string
		title         string
		productID     string
		targetCountry string
		language      string
		settingsRaw   string
		optionsRaw    string
		extraJSON     string
	)
	runCmd := &cobra.Command{
		Use:   "run",
		Short: "Create a cloud-managed viral-video remake project via POST /v1/remakes/managed",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(sourceAsset) == "" && strings.TrimSpace(douyinText) == "" {
				return exitcode.InvalidArg("either --source-asset or --douyin is required")
			}
			if strings.TrimSpace(language) == "" {
				return exitcode.InvalidArg("--language is required (e.g. en, zh, es, ja)")
			}
			settings, err := parseJSONMapOrDefault(settingsRaw, map[string]any{})
			if err != nil {
				return err
			}
			payload := map[string]any{
				"language": strings.TrimSpace(language),
				"settings": settings,
			}
			if strings.TrimSpace(sourceAsset) != "" {
				payload["sourceAssetId"] = strings.TrimSpace(sourceAsset)
			}
			if strings.TrimSpace(douyinText) != "" {
				payload["douyinText"] = strings.TrimSpace(douyinText)
			}
			if strings.TrimSpace(title) != "" {
				payload["title"] = strings.TrimSpace(title)
			}
			if strings.TrimSpace(productID) != "" {
				payload["productId"] = strings.TrimSpace(productID)
			}
			if strings.TrimSpace(targetCountry) != "" {
				payload["targetCountry"] = strings.TrimSpace(targetCountry)
			}
			if strings.TrimSpace(optionsRaw) != "" {
				opts, err := parseJSONMapOrDefault(optionsRaw, nil)
				if err != nil {
					return err
				}
				payload["options"] = opts
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost, "/v1/remakes/managed", payload, true)
		},
	}
	runCmd.Flags().StringVar(&sourceAsset, "source-asset", "", "Staged reference video asset ID (maps to sourceAssetId)")
	runCmd.Flags().StringVar(&douyinText, "douyin", "", "Douyin / TikTok share text, URL, or video ID (maps to douyinText)")
	runCmd.Flags().StringVar(&title, "title", "", "Optional remake project title")
	runCmd.Flags().StringVar(&productID, "product-id", "", "Optional product library ID to promote")
	runCmd.Flags().StringVar(&targetCountry, "country", "", "Optional target market country code (e.g. US, JP)")
	runCmd.Flags().StringVar(&language, "language", "en", "Target remake language code (e.g. en, zh, es)")
	runCmd.Flags().StringVar(&settingsRaw, "settings", "{}", "Remake Settings JSON object")
	runCmd.Flags().StringVar(&optionsRaw, "options", "", "Optional ManagedOptions JSON object")
	runCmd.Flags().StringVar(&extraJSON, "extra", "", "Additional JSON fields merged into CreateManagedRemakeRequest")

	var (
		listLimit  int
		listCursor string
		listSort   string
	)
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List managed remake projects (GET /v1/remakes/managed)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if listLimit > 0 {
				q.Set("limit", strconv.Itoa(listLimit))
			}
			if strings.TrimSpace(listCursor) != "" {
				q.Set("cursor", strings.TrimSpace(listCursor))
			}
			if strings.TrimSpace(listSort) != "" {
				q.Set("sort", strings.TrimSpace(listSort))
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/remakes/managed", nil, &resp, &api.RequestOptions{Query: q})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	listCmd.Flags().IntVar(&listLimit, "limit", 20, "Maximum remake projects to return")
	listCmd.Flags().StringVar(&listCursor, "cursor", "", "Pagination cursor")
	listCmd.Flags().StringVar(&listSort, "sort", "CREATED_DESC", "Sort order")

	statusCmd := &cobra.Command{
		Use:   "status <remakeId>",
		Short: "Inspect status of a managed remake project (GET /v1/remakes/managed/{id})",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/remakes/managed/"+url.PathEscape(args[0]), nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	stopCmd := &cobra.Command{
		Use:   "stop <remakeId>",
		Short: "Gracefully stop a running managed remake project",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				"/v1/remakes/managed/"+url.PathEscape(args[0])+"/stop", nil, false)
		},
	}

	resumeCmd := &cobra.Command{
		Use:   "resume <remakeId>",
		Short: "Resume a paused or stopped managed remake project",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				"/v1/remakes/managed/"+url.PathEscape(args[0])+"/resume", nil, true)
		},
	}

	var (
		assignBindingsRaw  string
		assignBindingsFile string
	)
	assignPeopleCmd := &cobra.Command{
		Use:   "assign-people <remakeId>",
		Short: "Resolve PAUSE_PEOPLE_ASSIGNMENT by binding characters to detected source people (POST /v1/remakes/managed/{id}/assign-people)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw := strings.TrimSpace(assignBindingsRaw)
			if strings.TrimSpace(assignBindingsFile) != "" {
				b, err := os.ReadFile(strings.TrimSpace(assignBindingsFile))
				if err != nil {
					return exitcode.Wrap(exitcode.InvalidArgs, "FILE_READ_ERROR", "failed reading --bindings-file", err)
				}
				raw = strings.TrimSpace(string(b))
			}
			if raw == "" {
				return exitcode.InvalidArg("--bindings or --bindings-file is required (JSON array of {characterId, sourcePersonId?, version?}; pass [] to drop character replacements)")
			}
			var bindings []any
			if err := json.Unmarshal([]byte(raw), &bindings); err != nil {
				return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "--bindings must be a valid JSON array", err)
			}
			payload := map[string]any{
				"characterBindings": bindings,
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				"/v1/remakes/managed/"+url.PathEscape(args[0])+"/assign-people", payload, true)
		},
	}
	assignPeopleCmd.Flags().StringVar(&assignBindingsRaw, "bindings", "", "JSON array of CharacterBinding objects: [{characterId, sourcePersonId?, version?}] (use [] to drop replacements)")
	assignPeopleCmd.Flags().StringVar(&assignBindingsFile, "bindings-file", "", "Path to JSON file containing CharacterBinding array")

	var (
		jyTitle  string
		jyTarget string
	)
	exportJianyingCmd := &cobra.Command{
		Use:   "export-jianying <remakeId>",
		Short: "Export a managed remake timeline as a Jianying Pro / CapCut draft archive (POST /v1/remakes/managed/{id}/jianying-draft)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := map[string]any{}
			if strings.TrimSpace(jyTitle) != "" {
				payload["title"] = strings.TrimSpace(jyTitle)
			}
			if strings.TrimSpace(jyTarget) != "" {
				payload["target"] = strings.TrimSpace(jyTarget)
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				"/v1/remakes/managed/"+url.PathEscape(args[0])+"/jianying-draft", payload, false)
		},
	}
	exportJianyingCmd.Flags().StringVar(&jyTitle, "title", "", "Optional Jianying draft title")
	exportJianyingCmd.Flags().StringVar(&jyTarget, "target", "", "Optional target client (e.g. jianying, capcut)")

	cmd.AddCommand(quoteCmd, runCmd, listCmd, statusCmd, stopCmd, resumeCmd, assignPeopleCmd, exportJianyingCmd)
	return cmd
}

func (a *App) newTranslateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "translate",
		Short: "Fast and multi-speaker video translation workflows (/v1/videos/translate*)",
	}

	var langProvider string
	languagesCmd := &cobra.Command{
		Use:   "languages",
		Short: "List supported translation languages (GET /v1/videos/translate/languages)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if strings.TrimSpace(langProvider) != "" {
				q.Set("provider", strings.ToUpper(strings.TrimSpace(langProvider)))
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/videos/translate/languages", nil, &resp, &api.RequestOptions{Query: q})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	languagesCmd.Flags().StringVar(&langProvider, "provider", "", "Optional provider filter: TENCENT_MPS | HEYGEN")

	var (
		qAssetID        string
		qProvider       string
		qSubtitleSource string
		qEraseSub       bool
		qBurnSub        bool
		qLipSync        bool
	)
	quoteCmd := &cobra.Command{
		Use:   "quote",
		Short: "Get video translation quote (GET /v1/videos/translate/quote)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(qAssetID) == "" {
				return exitcode.InvalidArg("--video is required")
			}
			q := url.Values{}
			q.Set("assetId", strings.TrimSpace(qAssetID))
			if strings.TrimSpace(qProvider) != "" {
				q.Set("provider", strings.ToUpper(strings.TrimSpace(qProvider)))
			}
			if strings.TrimSpace(qSubtitleSource) != "" {
				q.Set("subtitleSource", strings.ToUpper(strings.TrimSpace(qSubtitleSource)))
			}
			if cmd.Flags().Changed("erase-subtitles") {
				q.Set("eraseOriginalSubtitle", strconv.FormatBool(qEraseSub))
			}
			if cmd.Flags().Changed("burn-subtitle") {
				q.Set("burnSubtitle", strconv.FormatBool(qBurnSub))
			}
			if cmd.Flags().Changed("lip-sync") {
				q.Set("enableLipsync", strconv.FormatBool(qLipSync))
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/videos/translate/quote", nil, &resp, &api.RequestOptions{Query: q})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	quoteCmd.Flags().StringVar(&qAssetID, "video", "", "Staged source video asset ID (assetId)")
	quoteCmd.Flags().StringVar(&qProvider, "provider", "", "Provider: TENCENT_MPS | HEYGEN")
	quoteCmd.Flags().StringVar(&qSubtitleSource, "subtitle-source", "", "Subtitle source: OCR | ASR")
	quoteCmd.Flags().BoolVar(&qEraseSub, "erase-subtitles", false, "Erase original subtitles")
	quoteCmd.Flags().BoolVar(&qBurnSub, "burn-subtitle", false, "Burn translated subtitles into video")
	quoteCmd.Flags().BoolVar(&qLipSync, "lip-sync", false, "Enable lip-sync alignment")

	var (
		video          string
		sourceLang     string
		targetLang     string
		provider       string
		subtitleSource string
		eraseSub       bool
		burnSub        bool
		lipSync        bool
		speakerNum     int
		extraJSON      string
		noWait         bool
		timeout        time.Duration
		interval       time.Duration
	)
	runCmd := &cobra.Command{
		Use:   "run",
		Short: "Submit a fast video translation job via POST /v1/videos/translate",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(video) == "" || strings.TrimSpace(targetLang) == "" {
				return exitcode.InvalidArg("--video and --target-lang are required")
			}
			payload := map[string]any{
				"assetId":        strings.TrimSpace(video),
				"targetLanguage": strings.TrimSpace(targetLang),
			}
			if strings.TrimSpace(sourceLang) != "" {
				payload["sourceLanguage"] = strings.TrimSpace(sourceLang)
			}
			if strings.TrimSpace(provider) != "" {
				payload["provider"] = strings.ToUpper(strings.TrimSpace(provider))
			}
			if strings.TrimSpace(subtitleSource) != "" {
				payload["subtitleSource"] = strings.ToUpper(strings.TrimSpace(subtitleSource))
			}
			if cmd.Flags().Changed("erase-subtitles") {
				payload["eraseOriginalSubtitle"] = eraseSub
			}
			if cmd.Flags().Changed("burn-subtitle") {
				payload["burnSubtitle"] = burnSub
			}
			if cmd.Flags().Changed("lip-sync") {
				payload["enableLipsync"] = lipSync
			}
			if speakerNum > 0 {
				payload["speakerNum"] = speakerNum
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/videos/translate", payload, noWait, interval, timeout)
		},
	}
	runCmd.Flags().StringVar(&video, "video", "", "Staged source video asset ID (maps to assetId)")
	runCmd.Flags().StringVar(&sourceLang, "source-lang", "", "Optional source language code (e.g. zh)")
	runCmd.Flags().StringVar(&targetLang, "target-lang", "", "Target language code (e.g. en, es, ja)")
	runCmd.Flags().StringVar(&provider, "provider", "", "Optional provider: TENCENT_MPS | HEYGEN")
	runCmd.Flags().StringVar(&subtitleSource, "subtitle-source", "", "Optional subtitle source (TENCENT_MPS): OCR | ASR")
	runCmd.Flags().BoolVar(&eraseSub, "erase-subtitles", false, "Erase original hardcoded subtitles")
	runCmd.Flags().BoolVar(&burnSub, "burn-subtitle", true, "Burn translated subtitles into output video")
	runCmd.Flags().BoolVar(&lipSync, "lip-sync", false, "Enable lip-sync alignment (HEYGEN)")
	runCmd.Flags().IntVar(&speakerNum, "speakers", 0, "Optional expected speaker count")
	runCmd.Flags().StringVar(&extraJSON, "extra", "", "Additional JSON fields for VideoTranslateRequest")
	runCmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	runCmd.Flags().DurationVar(&timeout, "timeout", 15*time.Minute, "Maximum wait duration")
	runCmd.Flags().DurationVar(&interval, "interval", 5*time.Second, "Polling interval")

	var statusMulti bool
	statusCmd := &cobra.Command{
		Use:   "status <id>",
		Short: "Inspect a fast translation job (/v1/jobs/{id}) or multi-speaker task (--multi)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			path := "/v1/jobs/" + url.PathEscape(args[0])
			if statusMulti {
				path = "/v1/videos/translate/tasks/" + url.PathEscape(args[0])
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, path, nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	statusCmd.Flags().BoolVar(&statusMulti, "multi", false, "Query multi-speaker translation task instead of job")

	var (
		dlType  string
		dlMulti bool
		dlOut   string
	)
	downloadCmd := &cobra.Command{
		Use:   "download <id>",
		Short: "Download translated subtitle (.srt) or separated audio track for a fast job or --multi task",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := strings.TrimSpace(args[0])
			kind := strings.ToLower(strings.TrimSpace(dlType))
			if kind != "subtitle" && kind != "audio" {
				return exitcode.InvalidArg("--type must be subtitle or audio")
			}
			if strings.TrimSpace(dlOut) == "" {
				return exitcode.InvalidArg("--out <file-path> is required")
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			endpoint := "/v1/videos/translations/" + url.PathEscape(id) + "/" + kind
			if dlMulti {
				endpoint = "/v1/videos/translate/tasks/" + url.PathEscape(id) + "/" + kind
			}
			var link struct {
				URL      string `json:"url"`
				CDNURL   string `json:"cdnUrl"`
				Filename string `json:"filename"`
			}
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, endpoint, nil, &link, nil)
			if err != nil {
				return err
			}
			dlURL := strings.TrimSpace(link.URL)
			if dlURL == "" {
				dlURL = strings.TrimSpace(link.CDNURL)
			}
			if dlURL == "" {
				return exitcode.New(exitcode.GeneralError, "NO_DOWNLOAD_URL", "translation "+kind+" endpoint returned an empty URL")
			}
			dl, err := client.DownloadToFile(cmd.Context(), dlURL, strings.TrimSpace(dlOut), false)
			if err != nil {
				return err
			}
			reqID := ""
			if meta != nil {
				reqID = meta.RequestID
			}
			return a.emitSuccess(cmd.CommandPath(), profile, reqID, map[string]any{
				"id":           id,
				"multi":        dlMulti,
				"type":         kind,
				"filename":     link.Filename,
				"path":         dl.Path,
				"bytesWritten": dl.BytesWritten,
				"sha256":       dl.SHA256,
				"contentType":  dl.ContentType,
			})
		},
	}
	downloadCmd.Flags().StringVar(&dlType, "type", "subtitle", "Media type to download: subtitle | audio")
	downloadCmd.Flags().BoolVar(&dlMulti, "multi", false, "Download from multi-speaker translation task (/v1/videos/translate/tasks/{taskId}/...)")
	downloadCmd.Flags().StringVar(&dlOut, "out", "", "Destination local file path")

	multiCmd := a.newTranslateMultiCmd()
	cmd.AddCommand(languagesCmd, quoteCmd, runCmd, statusCmd, downloadCmd, multiCmd)
	return cmd
}

func (a *App) newTranslateMultiCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "multi",
		Short: "Multi-speaker video translation tasks with speaker review (/v1/videos/translate/tasks)",
	}

	var (
		assetID    string
		sourceLang string
		targetLang string
		speakerNum int
		lipSync    bool
		burnSub    bool
		eraseSub   bool
		preserveBg bool
	)
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Start Phase-A multi-speaker recognition task (POST /v1/videos/translate/tasks)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(assetID) == "" || strings.TrimSpace(targetLang) == "" {
				return exitcode.InvalidArg("--video and --target-lang are required")
			}
			payload := map[string]any{
				"assetId":        strings.TrimSpace(assetID),
				"targetLanguage": strings.TrimSpace(targetLang),
			}
			if strings.TrimSpace(sourceLang) != "" {
				payload["sourceLanguage"] = strings.TrimSpace(sourceLang)
			}
			if cmd.Flags().Changed("speakers") {
				payload["speakerNum"] = speakerNum
			}
			if cmd.Flags().Changed("lip-sync") {
				payload["enableLipsync"] = lipSync
			}
			if cmd.Flags().Changed("burn-subtitle") {
				payload["burnSubtitle"] = burnSub
			}
			if cmd.Flags().Changed("erase-subtitles") {
				payload["eraseOriginalSubtitle"] = eraseSub
			}
			if cmd.Flags().Changed("preserve-bg") {
				payload["preserveBackgroundAudio"] = preserveBg
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost, "/v1/videos/translate/tasks", payload, false)
		},
	}
	createCmd.Flags().StringVar(&assetID, "video", "", "Staged video asset ID (assetId)")
	createCmd.Flags().StringVar(&sourceLang, "source-lang", "", "Optional source language code")
	createCmd.Flags().StringVar(&targetLang, "target-lang", "", "Target language code")
	createCmd.Flags().IntVar(&speakerNum, "speakers", 0, "Expected speaker count (0 for auto)")
	createCmd.Flags().BoolVar(&lipSync, "lip-sync", false, "Enable lip-sync")
	createCmd.Flags().BoolVar(&burnSub, "burn-subtitle", true, "Burn subtitles")
	createCmd.Flags().BoolVar(&eraseSub, "erase-subtitles", false, "Erase original subtitles")
	createCmd.Flags().BoolVar(&preserveBg, "preserve-bg", true, "Preserve background audio")

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List multi-speaker translation tasks",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/videos/translate/tasks", nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	var confirmBodyRaw string
	confirmCmd := &cobra.Command{
		Use:   "confirm <taskId>",
		Short: "Confirm Phase-A speaker review and trigger billable Phase-B dubbing",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload, err := parseJSONMapOrDefault(confirmBodyRaw, map[string]any{})
			if err != nil {
				return err
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				"/v1/videos/translate/tasks/"+url.PathEscape(args[0])+"/review/confirm", payload, true)
		},
	}
	confirmCmd.Flags().StringVar(&confirmBodyRaw, "patch", "{}", "Optional ConfirmReviewRequest JSON (speakers/segments/expectedCredits)")

	reopenCmd := &cobra.Command{
		Use:   "reopen <taskId>",
		Short: "Reopen a multi-speaker translation review for edits (POST /v1/videos/translate/tasks/{taskId}/review/reopen)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				"/v1/videos/translate/tasks/"+url.PathEscape(args[0])+"/review/reopen", nil, false)
		},
	}

	cancelCmd := &cobra.Command{
		Use:   "cancel <taskId>",
		Short: "Cancel a multi-speaker translation review task (POST /v1/videos/translate/tasks/{taskId}/review/cancel)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				"/v1/videos/translate/tasks/"+url.PathEscape(args[0])+"/review/cancel", nil, false)
		},
	}

	var resumeExpectedCredits int64
	resumeCmd := &cobra.Command{
		Use:   "resume <taskId>",
		Short: "Resume a paused/failed multi-speaker translation task (POST /v1/videos/translate/tasks/{taskId}/resume)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			payload := map[string]any{}
			if cmd.Flags().Changed("expected-credits") {
				if resumeExpectedCredits < 0 {
					return exitcode.InvalidArg("--expected-credits must be >= 0")
				}
				payload["expectedCredits"] = resumeExpectedCredits
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				"/v1/videos/translate/tasks/"+url.PathEscape(args[0])+"/resume", payload, true)
		},
	}
	resumeCmd.Flags().Int64Var(&resumeExpectedCredits, "expected-credits", 0, "Optional expected credits for optimistic price confirmation")

	cmd.AddCommand(createCmd, listCmd, confirmCmd, reopenCmd, cancelCmd, resumeCmd)
	return cmd
}

func (a *App) newPDPCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pdp",
		Short: "E-commerce product detail page (PDP) planning and batch generation (/v1/product-plans)",
	}

	var (
		listLimit  int
		listCursor string
	)
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List PDP product plans (GET /v1/product-plans)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if listLimit > 0 {
				q.Set("limit", strconv.Itoa(listLimit))
			}
			if strings.TrimSpace(listCursor) != "" {
				q.Set("cursor", strings.TrimSpace(listCursor))
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/product-plans", nil, &resp, &api.RequestOptions{Query: q})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	listCmd.Flags().IntVar(&listLimit, "limit", 20, "Maximum plans to return")
	listCmd.Flags().StringVar(&listCursor, "cursor", "", "Pagination cursor")

	getCmd := &cobra.Command{
		Use:   "get <planId>",
		Short: "Inspect a PDP product plan and its storyboard items (GET /v1/product-plans/{id})",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/product-plans/"+url.PathEscape(args[0]), nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	var (
		productID      string
		productName    string
		productCat     string
		productCountry string
		outputLang     string
		sellingPoints  []string
		productImages  []string
		brief          string
		extraJSON      string
		noWait         bool
		timeout        time.Duration
		interval       time.Duration
	)
	planCmd := &cobra.Command{
		Use:   "plan",
		Short: "Create a structured e-commerce PDP plan via POST /v1/product-plans/jobs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(productID) == "" && strings.TrimSpace(productName) == "" && len(productImages) == 0 {
				return exitcode.InvalidArg("provide --product-id or --product-name / --product-image")
			}
			payload := map[string]any{}
			if strings.TrimSpace(productID) != "" {
				payload["productId"] = strings.TrimSpace(productID)
			}
			if strings.TrimSpace(productName) != "" {
				payload["productName"] = strings.TrimSpace(productName)
			}
			if strings.TrimSpace(productCat) != "" {
				payload["productCategory"] = strings.TrimSpace(productCat)
			}
			if strings.TrimSpace(productCountry) != "" {
				payload["productCountry"] = strings.TrimSpace(productCountry)
			}
			if strings.TrimSpace(outputLang) != "" {
				payload["outputLanguage"] = strings.TrimSpace(outputLang)
			}
			pts := append([]string(nil), sellingPoints...)
			if strings.TrimSpace(brief) != "" {
				pts = append(pts, strings.TrimSpace(brief))
			}
			if len(pts) > 0 {
				payload["sellingPoints"] = pts
			}
			if len(productImages) > 0 {
				payload["referenceAssetIds"] = productImages
			}
			if err := mergeExtraJSON(payload, extraJSON); err != nil {
				return err
			}
			return a.submitAsyncAiTask(cmd.Context(), cmd.CommandPath(), "/v1/product-plans/jobs", payload, noWait, interval, timeout, false)
		},
	}
	planCmd.Flags().StringVar(&productID, "product-id", "", "Existing product library ID")
	planCmd.Flags().StringVar(&productName, "product-name", "", "Product title/name")
	planCmd.Flags().StringVar(&productCat, "category", "", "Product category")
	planCmd.Flags().StringVar(&productCountry, "country", "", "Target market country")
	planCmd.Flags().StringVar(&outputLang, "language", "en", "Output copy language")
	planCmd.Flags().StringSliceVar(&sellingPoints, "selling-point", nil, "Product selling points (repeatable)")
	planCmd.Flags().StringSliceVar(&productImages, "product-image", nil, "Staged product reference image asset IDs (maps to referenceAssetIds)")
	planCmd.Flags().StringVar(&brief, "brief", "", "Additional brief appended to sellingPoints")
	planCmd.Flags().StringVar(&extraJSON, "extra", "", "Additional JSON fields for CreateProductPlanRequest")
	planCmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with AsyncAiTask ID without polling")
	planCmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration")
	planCmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")

	var (
		planID      string
		itemIDs     []string
		model       string
		resolution  string
		aspectRatio string
		refs        []string
		skipReady   bool
		cleanBase   bool
		genExtra    string
		genNoWait   bool
		genTimeout  time.Duration
		genInterval time.Duration
	)
	genCmd := &cobra.Command{
		Use:   "generate",
		Short: "Batch-generate PDP visual assets via POST /v1/product-plans/{planId}/generate-batch-jobs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(planID) == "" {
				return exitcode.InvalidArg("--plan-id is required")
			}
			payload := map[string]any{}
			if len(itemIDs) > 0 {
				payload["itemIds"] = itemIDs
			}
			if strings.TrimSpace(model) != "" {
				payload["model"] = strings.TrimSpace(model)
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
			if cmd.Flags().Changed("skip-ready") {
				payload["skipReady"] = skipReady
			}
			if cmd.Flags().Changed("clean-base") {
				payload["cleanBaseMode"] = cleanBase
			}
			if err := mergeExtraJSON(payload, genExtra); err != nil {
				return err
			}
			return a.submitAsyncAiTask(cmd.Context(), cmd.CommandPath(),
				"/v1/product-plans/"+url.PathEscape(strings.TrimSpace(planID))+"/generate-batch-jobs",
				payload, genNoWait, genInterval, genTimeout, true)
		},
	}
	genCmd.Flags().StringVar(&planID, "plan-id", "", "Product plan ID")
	genCmd.Flags().StringSliceVar(&itemIDs, "item-id", nil, "Specific plan item IDs to generate (omit for all)")
	genCmd.Flags().StringVar(&model, "model", "", "Image model key")
	genCmd.Flags().StringVar(&resolution, "resolution", "", "Output resolution (e.g. 1K, 2K)")
	genCmd.Flags().StringVar(&aspectRatio, "aspect-ratio", "", "Output aspect ratio")
	genCmd.Flags().StringSliceVar(&refs, "ref", nil, "Extra reference image asset IDs")
	genCmd.Flags().BoolVar(&skipReady, "skip-ready", true, "Skip items that already have generated images")
	genCmd.Flags().BoolVar(&cleanBase, "clean-base", false, "Generate clean-base images without overlaid marketing copy")
	genCmd.Flags().StringVar(&genExtra, "extra", "", "Additional JSON fields for BatchGeneratePlanItemsRequest")
	genCmd.Flags().BoolVar(&genNoWait, "no-wait", false, "Return immediately with AsyncAiTask ID without polling")
	genCmd.Flags().DurationVar(&genTimeout, "timeout", 5*time.Minute, "Maximum wait duration")
	genCmd.Flags().DurationVar(&genInterval, "interval", 3*time.Second, "Polling interval")

	cmd.AddCommand(listCmd, getCmd, planCmd, genCmd)
	return cmd
}

func (a *App) newCanvasCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "canvas",
		Short: "Inspect, create, and bidirectionally sync Pine Pix FlowCanvas projects",
	}

	var (
		listLimit  int
		listCursor string
	)
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List FlowCanvas projects (GET /v1/canvas-projects)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if listLimit > 0 {
				q.Set("limit", strconv.Itoa(listLimit))
			}
			if strings.TrimSpace(listCursor) != "" {
				q.Set("cursor", strings.TrimSpace(listCursor))
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/canvas-projects", nil, &resp, &api.RequestOptions{Query: q})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	listCmd.Flags().IntVar(&listLimit, "limit", 20, "Maximum canvas projects to return")
	listCmd.Flags().StringVar(&listCursor, "cursor", "", "Pagination cursor")

	var (
		name    string
		docFile string
	)
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new FlowCanvas project (POST /v1/canvas-projects)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(name) == "" {
				return exitcode.InvalidArg("--name is required")
			}
			payload := map[string]any{"name": strings.TrimSpace(name)}
			if strings.TrimSpace(docFile) != "" {
				raw, err := os.ReadFile(strings.TrimSpace(docFile))
				if err != nil {
					return exitcode.Wrap(exitcode.InvalidArgs, "DOC_READ_ERROR", "failed reading --doc-file", err)
				}
				var doc any
				if err := json.Unmarshal(raw, &doc); err != nil {
					return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "--doc-file must contain valid JSON", err)
				}
				payload["doc"] = doc
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost, "/v1/canvas-projects", payload, false)
		},
	}
	createCmd.Flags().StringVar(&name, "name", "", "Canvas project name")
	createCmd.Flags().StringVar(&docFile, "doc-file", "", "Optional local JSON file containing initial canvas doc")

	getCmd := &cobra.Command{
		Use:   "get <projectId>",
		Short: "Get FlowCanvas project details (GET /v1/canvas-projects/{id})",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/canvas-projects/"+url.PathEscape(args[0]), nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	var (
		syncMode string
		syncFile string
	)
	syncCmd := &cobra.Command{
		Use:   "sync <projectId>",
		Short: "Pull or push a FlowCanvas snapshot JSON with optimistic version locking and old/ backup",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			projectID := strings.TrimSpace(args[0])
			mode := strings.ToLower(strings.TrimSpace(syncMode))
			if mode == "" {
				mode = "pull"
			}
			if mode != "pull" && mode != "push" {
				return exitcode.InvalidArg("--mode must be pull or push")
			}
			targetFile := strings.TrimSpace(syncFile)
			if targetFile == "" {
				targetFile = fmt.Sprintf("canvas-%s.json", projectID)
			}

			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}

			if mode == "pull" {
				var resp map[string]any
				meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/canvas-projects/"+url.PathEscape(projectID), nil, &resp, nil)
				if err != nil {
					return err
				}
				archivedPath, err := writeJSONWithArchive(targetFile, resp)
				if err != nil {
					return err
				}
				return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, map[string]any{
					"mode":         "pull",
					"projectId":    projectID,
					"path":         targetFile,
					"archivedPath": archivedPath,
					"version":      resp["version"],
				})
			}

			// push mode: read local JSON with optimistic lock version -> PATCH /v1/canvas-projects/{id}
			raw, err := os.ReadFile(targetFile)
			if err != nil {
				return exitcode.Wrap(exitcode.InvalidArgs, "FILE_NOT_FOUND", fmt.Sprintf("cannot read canvas file %q", targetFile), err)
			}
			var local map[string]any
			if err := json.Unmarshal(raw, &local); err != nil {
				return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "local canvas file is not valid JSON", err)
			}
			if local["version"] == nil {
				return exitcode.InvalidArg("local canvas file must contain optimistic lock field `version`")
			}
			patch := map[string]any{
				"version": local["version"],
			}
			if local["name"] != nil {
				patch["name"] = local["name"]
			}
			if local["doc"] != nil {
				patch["doc"] = local["doc"]
			}
			if a.flags.DryRun {
				return a.emitSuccess(cmd.CommandPath(), profile, "", map[string]any{
					"dryRun":    true,
					"mode":      "push",
					"projectId": projectID,
					"path":      targetFile,
					"payload":   patch,
				})
			}
			var updated map[string]any
			meta, err := client.DoJSON(cmd.Context(), http.MethodPatch, "/v1/canvas-projects/"+url.PathEscape(projectID), patch, &updated, nil)
			if err != nil {
				return err
			}
			archivedPath, err := writeJSONWithArchive(targetFile, updated)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, map[string]any{
				"mode":         "push",
				"projectId":    projectID,
				"path":         targetFile,
				"archivedPath": archivedPath,
				"version":      updated["version"],
			})
		},
	}
	syncCmd.Flags().StringVar(&syncMode, "mode", "pull", "Sync direction: pull | push")
	syncCmd.Flags().StringVar(&syncFile, "file", "", "Local JSON snapshot path (default: canvas-<projectId>.json)")

	cmd.AddCommand(listCmd, createCmd, getCmd, syncCmd)
	return cmd
}

func (a *App) submitIdempotentAction(
	ctx context.Context,
	cmdPath, method, endpoint string,
	payload map[string]any,
	includeCeiling bool,
) error {
	client, profile, err := a.newAPIClient()
	if err != nil {
		return err
	}
	idemKey := strings.TrimSpace(a.flags.IdempotencyKey)
	if idemKey == "" {
		idemKey = "idem-" + uuid.NewString()
	}
	var ceiling *int64
	if includeCeiling {
		ceiling = a.creditCeilingPtr()
	}
	if a.flags.DryRun {
		dry := map[string]any{
			"dryRun":         true,
			"method":         method,
			"endpoint":       endpoint,
			"idempotencyKey": idemKey,
			"creditCeiling":  ceiling,
			"payload":        payload,
		}
		if client.TaskKey != "" {
			dry["taskKey"] = client.TaskKey
		}
		return a.emitSuccess(cmdPath, profile, "", dry)
	}
	var resp any
	meta, err := client.DoJSON(ctx, method, endpoint, payload, &resp, &api.RequestOptions{
		IdempotencyKey: idemKey,
		CreditCeiling:  ceiling,
	})
	if err != nil {
		return err
	}
	reqID := ""
	if meta != nil {
		reqID = meta.RequestID
	}
	return a.emitSuccess(cmdPath, profile, reqID, map[string]any{
		"idempotencyKey": idemKey,
		"result":         resp,
	})
}

func (a *App) submitAsyncAiTask(
	ctx context.Context,
	cmdPath, endpoint string,
	payload map[string]any,
	noWait bool,
	pollInterval, waitTimeout time.Duration,
	includeCeiling bool,
) error {
	client, profile, err := a.newAPIClient()
	if err != nil {
		return err
	}
	idemKey := strings.TrimSpace(a.flags.IdempotencyKey)
	if idemKey == "" {
		idemKey = "idem-" + uuid.NewString()
	}
	var ceiling *int64
	if includeCeiling {
		ceiling = a.creditCeilingPtr()
	}
	if a.flags.DryRun {
		dry := map[string]any{
			"dryRun":         true,
			"endpoint":       endpoint,
			"idempotencyKey": idemKey,
			"payload":        payload,
		}
		if includeCeiling {
			dry["creditCeiling"] = ceiling
		}
		if client.TaskKey != "" {
			dry["taskKey"] = client.TaskKey
		}
		return a.emitSuccess(cmdPath, profile, "", dry)
	}
	var task api.AsyncAiTask
	meta, err := client.DoJSON(ctx, http.MethodPost, endpoint, payload, &task, &api.RequestOptions{
		IdempotencyKey: idemKey,
		CreditCeiling:  ceiling,
	})
	if err != nil {
		return err
	}
	if noWait || task.ID == "" || task.IsTerminal() {
		return a.emitSuccess(cmdPath, profile, meta.RequestID, map[string]any{
			"idempotencyKey": idemKey,
			"task":           task,
		})
	}
	finalTask, watchMeta, err := a.watchAsyncAiTask(ctx, client, task.ID, pollInterval, waitTimeout)
	if err != nil {
		return err
	}
	reqID := meta.RequestID
	if watchMeta != nil && watchMeta.RequestID != "" {
		reqID = watchMeta.RequestID
	}
	return a.emitSuccess(cmdPath, profile, reqID, map[string]any{
		"idempotencyKey": idemKey,
		"task":           finalTask,
	})
}

func (a *App) watchAsyncAiTask(
	ctx context.Context,
	client *api.Client,
	taskID string,
	interval, timeout time.Duration,
) (*api.AsyncAiTask, *api.ResponseMeta, error) {
	if interval <= 0 {
		interval = 3 * time.Second
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	clk := a.clock()
	slp := a.sleeper()
	deadline := clk.Now().Add(timeout)

	for {
		var task api.AsyncAiTask
		meta, err := client.DoJSON(ctx, http.MethodGet, "/v1/ai-tasks/"+url.PathEscape(taskID), nil, &task, nil)
		if err != nil {
			return nil, meta, err
		}
		if task.IsTerminal() {
			return &task, meta, nil
		}
		remaining := deadline.Sub(clk.Now())
		if remaining <= 0 {
			return nil, meta, exitcode.TimeoutError(
				"ASYNC_TASK_TIMEOUT",
				"timed out waiting for async AI task; resume with `pinepix ai-task watch` without resubmitting",
				map[string]any{
					"taskId":     taskID,
					"status":     task.Status,
					"nextAction": "pinepix ai-task watch " + taskID + " --output json",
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
					"ASYNC_TASK_TIMEOUT",
					"async AI task watch interrupted; resume with `pinepix ai-task watch` without resubmitting",
					map[string]any{
						"taskId":     taskID,
						"status":     task.Status,
						"nextAction": "pinepix ai-task watch " + taskID + " --output json",
					},
				)
			}
			return nil, meta, err
		}
	}
}

func parseJSONMapOrDefault(raw string, def map[string]any) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return def, nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return nil, exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "flag value must be a valid JSON object", err)
	}
	return m, nil
}

// writeJSONWithArchive atomically writes pretty JSON to targetPath, archiving any existing file into sibling old/.
func writeJSONWithArchive(targetPath string, value any) (string, error) {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", exitcode.Wrap(exitcode.GeneralError, "DIR_CREATE_ERROR", "failed creating directory", err)
	}
	var archivedPath string
	if prev, err := os.ReadFile(targetPath); err == nil {
		oldDir := filepath.Join(dir, "old")
		if mkErr := os.MkdirAll(oldDir, 0o755); mkErr == nil {
			stamp := time.Now().UTC().Format("20060102-150405")
			base := filepath.Base(targetPath)
			archivedPath = filepath.Join(oldDir, stamp+"-"+base)
			_ = os.WriteFile(archivedPath, prev, 0o644)
		}
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return "", exitcode.Wrap(exitcode.GeneralError, "JSON_ENCODE_ERROR", "failed encoding JSON", err)
	}
	tmp := targetPath + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return "", exitcode.Wrap(exitcode.GeneralError, "FILE_WRITE_ERROR", "failed writing snapshot file", err)
	}
	if err := os.Rename(tmp, targetPath); err != nil {
		_ = os.Remove(tmp)
		return "", exitcode.Wrap(exitcode.GeneralError, "FILE_RENAME_ERROR", "failed finalizing snapshot file", err)
	}
	return archivedPath, nil
}
