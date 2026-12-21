package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func (a *App) newDramaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "drama",
		Short: "Manage local Markdown/JSON drama workspaces and bidirectionally sync with /v1/drama",
	}

	var (
		initDir   string
		initTitle string
	)
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a local Markdown source-of-truth workspace for a drama project",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(initDir) == "" || strings.TrimSpace(initTitle) == "" {
				return exitcode.InvalidArg("--dir and --title are required")
			}
			subdirs := []string{"story", "cast", "shots", "out", "old"}
			if a.flags.DryRun {
				return a.emitSuccess(cmd.CommandPath(), "", "", map[string]any{
					"dryRun":      true,
					"dir":         initDir,
					"title":       initTitle,
					"directories": subdirs,
				})
			}
			for _, sub := range subdirs {
				if err := os.MkdirAll(filepath.Join(initDir, sub), 0o755); err != nil {
					return exitcode.Wrap(exitcode.GeneralError, "DIR_CREATE_ERROR", "failed creating drama workspace directory", err)
				}
			}

			readmePath := filepath.Join(initDir, "README.md")
			readmeContent := fmt.Sprintf("# %s\n\nPine Pix local drama workspace (local source of truth synced with `/v1/drama`).\n\n- `story/`: source scripts and synced `episode-XX.json` scripts\n- `cast/`: synced `bible.json` (worldview, character sheets, style anchors)\n- `shots/`: synced `episode-XX.json` storyboards and shot prompts\n- `out/`: rendered media outputs\n- `old/`: archived previous snapshots and renders (never overwritten)\n", initTitle)
			if err := os.WriteFile(readmePath, []byte(readmeContent), 0o644); err != nil {
				return exitcode.Wrap(exitcode.GeneralError, "FILE_WRITE_ERROR", "failed writing drama README.md", err)
			}
			manifestPath := filepath.Join(initDir, ".pinepix-drama.json")
			manifest := map[string]any{
				"title":     initTitle,
				"createdAt": a.clock().Now().UTC().Format(time.RFC3339),
			}
			if _, err := writeJSONWithArchive(manifestPath, manifest); err != nil {
				return err
			}

			return a.emitSuccess(cmd.CommandPath(), "", "", map[string]any{
				"initialized":  true,
				"dir":          initDir,
				"title":        initTitle,
				"directories":  subdirs,
				"readmePath":   readmePath,
				"manifestPath": manifestPath,
			})
		},
	}
	initCmd.Flags().StringVar(&initDir, "dir", "", "Target local workspace directory")
	initCmd.Flags().StringVar(&initTitle, "title", "", "Drama project title")

	var (
		listLimit  int
		listCursor string
	)
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List drama projects (GET /v1/drama/projects)",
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
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/drama/projects", nil, &resp, &api.RequestOptions{Query: q})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	listCmd.Flags().IntVar(&listLimit, "limit", 20, "Maximum drama projects to return")
	listCmd.Flags().StringVar(&listCursor, "cursor", "", "Pagination cursor")

	getCmd := &cobra.Command{
		Use:   "get <projectId>",
		Short: "Get drama project details including bible and settings (GET /v1/drama/projects/{id})",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/drama/projects/"+url.PathEscape(args[0]), nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	var (
		srcFile     string
		srcText     string
		srcFilename string
	)
	sourceCmd := &cobra.Command{
		Use:   "source-register",
		Short: "Register a local Markdown/text script as a drama source (POST /v1/drama/sources/register)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			text := strings.TrimSpace(srcText)
			filename := strings.TrimSpace(srcFilename)
			if strings.TrimSpace(srcFile) != "" {
				b, err := os.ReadFile(strings.TrimSpace(srcFile))
				if err != nil {
					return exitcode.Wrap(exitcode.InvalidArgs, "FILE_NOT_FOUND", "failed reading --file", err)
				}
				text = strings.TrimSpace(string(b))
				if filename == "" {
					filename = filepath.Base(strings.TrimSpace(srcFile))
				}
			}
			if text == "" {
				return exitcode.InvalidArg("either --file or --text is required")
			}
			if filename == "" {
				filename = "script.md"
			}
			payload := map[string]any{
				"filename": filename,
				"mimeType": "text/markdown",
				"text":     text,
				"byteSize": int64(len(text)),
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost, "/v1/drama/sources/register", payload, false)
		},
	}
	sourceCmd.Flags().StringVar(&srcFile, "file", "", "Path to local Markdown/text script file")
	sourceCmd.Flags().StringVar(&srcText, "text", "", "Inline script text")
	sourceCmd.Flags().StringVar(&srcFilename, "filename", "", "Display filename for the drama source")

	var (
		diffDir  string
		diffPull bool
	)
	diffCmd := &cobra.Command{
		Use:   "diff <projectId>",
		Short: "Diff local drama workspace against remote /v1/drama/projects/{id} (pass --pull to sync snapshots locally)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			projectID := strings.TrimSpace(args[0])
			workspace := strings.TrimSpace(diffDir)
			if workspace == "" {
				workspace = "."
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var project map[string]any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/drama/projects/"+url.PathEscape(projectID), nil, &project, nil)
			if err != nil {
				return err
			}
			var episodes []map[string]any
			epMeta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/drama/projects/"+url.PathEscape(projectID)+"/episodes", nil, &episodes, nil)
			if err != nil {
				return err
			}
			reqID := meta.RequestID
			if epMeta != nil && epMeta.RequestID != "" {
				reqID = epMeta.RequestID
			}

			changes := make([]map[string]any, 0)
			pulledFiles := make([]string, 0)

			// 1. Compare bible -> cast/bible.json
			biblePath := filepath.Join(workspace, "cast", "bible.json")
			remoteBibleSnap := map[string]any{
				"projectId": projectID,
				"version":   project["version"],
				"bible":     project["bible"],
			}
			if status := compareJSONFile(biblePath, remoteBibleSnap); status != "in_sync" {
				changes = append(changes, map[string]any{
					"artifact": "bible",
					"path":     biblePath,
					"status":   status,
				})
			}
			if diffPull && !a.flags.DryRun {
				if _, err := writeJSONWithArchive(biblePath, remoteBibleSnap); err != nil {
					return err
				}
				pulledFiles = append(pulledFiles, biblePath)
			}

			// 2. Compare episodes -> story/episode-XX.json and shots/episode-XX.json
			for _, ep := range episodes {
				epNum := intFromAny(ep["episodeNumber"])
				if epNum <= 0 {
					continue
				}
				scriptPath := filepath.Join(workspace, "story", fmt.Sprintf("episode-%02d.json", epNum))
				remoteScriptSnap := map[string]any{
					"projectId":     projectID,
					"episodeNumber": epNum,
					"version":       ep["version"],
					"script":        ep["script"],
				}
				if status := compareJSONFile(scriptPath, remoteScriptSnap); status != "in_sync" {
					changes = append(changes, map[string]any{
						"artifact":      "script",
						"episodeNumber": epNum,
						"path":          scriptPath,
						"status":        status,
					})
				}
				if diffPull && !a.flags.DryRun {
					if _, err := writeJSONWithArchive(scriptPath, remoteScriptSnap); err != nil {
						return err
					}
					pulledFiles = append(pulledFiles, scriptPath)
				}

				shotsPath := filepath.Join(workspace, "shots", fmt.Sprintf("episode-%02d.json", epNum))
				remoteShotsSnap := map[string]any{
					"projectId":     projectID,
					"episodeNumber": epNum,
					"version":       ep["version"],
					"storyboard":    ep["storyboard"],
				}
				if status := compareJSONFile(shotsPath, remoteShotsSnap); status != "in_sync" {
					changes = append(changes, map[string]any{
						"artifact":      "storyboard",
						"episodeNumber": epNum,
						"path":          shotsPath,
						"status":        status,
					})
				}
				if diffPull && !a.flags.DryRun {
					if _, err := writeJSONWithArchive(shotsPath, remoteShotsSnap); err != nil {
						return err
					}
					pulledFiles = append(pulledFiles, shotsPath)
				}
			}

			return a.emitSuccess(cmd.CommandPath(), profile, reqID, map[string]any{
				"projectId":    projectID,
				"dir":          workspace,
				"episodeCount": len(episodes),
				"inSync":       len(changes) == 0,
				"changes":      changes,
				"pulled":       diffPull && !a.flags.DryRun,
				"pulledFiles":  pulledFiles,
			})
		},
	}
	diffCmd.Flags().StringVar(&diffDir, "dir", ".", "Local drama workspace directory")
	diffCmd.Flags().BoolVar(&diffPull, "pull", false, "Write remote snapshots to local workspace (archiving previous files to old/)")

	var pushDir string
	pushCmd := &cobra.Command{
		Use:   "push <projectId>",
		Short: "Push locally modified bible/script/storyboard JSON files to /v1/drama/projects/{id}",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			projectID := strings.TrimSpace(args[0])
			workspace := strings.TrimSpace(pushDir)
			if workspace == "" {
				workspace = "."
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}

			pushed := make([]map[string]any, 0)
			var lastReqID string

			// 1. Push cast/bible.json if present with non-null bible and version
			biblePath := filepath.Join(workspace, "cast", "bible.json")
			if localBible, ok, err := readJSONMapIfExists(biblePath); err != nil {
				return err
			} else if ok && localBible["bible"] != nil && localBible["version"] != nil {
				body := map[string]any{
					"version": localBible["version"],
					"bible":   localBible["bible"],
				}
				if a.flags.DryRun {
					pushed = append(pushed, map[string]any{"artifact": "bible", "path": biblePath, "dryRun": true})
				} else {
					var updated map[string]any
					meta, err := client.DoJSON(cmd.Context(), http.MethodPut,
						"/v1/drama/projects/"+url.PathEscape(projectID)+"/bible", body, &updated, nil)
					if err != nil {
						return err
					}
					if meta != nil && meta.RequestID != "" {
						lastReqID = meta.RequestID
					}
					_, _ = writeJSONWithArchive(biblePath, map[string]any{
						"projectId": projectID,
						"version":   updated["version"],
						"bible":     updated["bible"],
					})
					pushed = append(pushed, map[string]any{"artifact": "bible", "path": biblePath, "newVersion": updated["version"]})
				}
			}

			// 2. Push story/episode-XX.json scripts
			storyMatches, _ := filepath.Glob(filepath.Join(workspace, "story", "episode-*.json"))
			for _, sp := range storyMatches {
				localScript, ok, err := readJSONMapIfExists(sp)
				if err != nil {
					return err
				}
				epNum := intFromAny(localScript["episodeNumber"])
				if !ok || epNum <= 0 || localScript["script"] == nil || localScript["version"] == nil {
					continue
				}
				body := map[string]any{
					"version": localScript["version"],
					"script":  localScript["script"],
				}
				if a.flags.DryRun {
					pushed = append(pushed, map[string]any{"artifact": "script", "episodeNumber": epNum, "path": sp, "dryRun": true})
				} else {
					var updated map[string]any
					meta, err := client.DoJSON(cmd.Context(), http.MethodPut,
						fmt.Sprintf("/v1/drama/projects/%s/episodes/%d/script", url.PathEscape(projectID), epNum),
						body, &updated, nil)
					if err != nil {
						return err
					}
					if meta != nil && meta.RequestID != "" {
						lastReqID = meta.RequestID
					}
					_, _ = writeJSONWithArchive(sp, map[string]any{
						"projectId":     projectID,
						"episodeNumber": epNum,
						"version":       updated["version"],
						"script":        updated["script"],
					})
					pushed = append(pushed, map[string]any{"artifact": "script", "episodeNumber": epNum, "path": sp, "newVersion": updated["version"]})
				}
			}

			// 3. Push shots/episode-XX.json storyboards
			shotMatches, _ := filepath.Glob(filepath.Join(workspace, "shots", "episode-*.json"))
			for _, shp := range shotMatches {
				localBoard, ok, err := readJSONMapIfExists(shp)
				if err != nil {
					return err
				}
				epNum := intFromAny(localBoard["episodeNumber"])
				if !ok || epNum <= 0 || localBoard["storyboard"] == nil || localBoard["version"] == nil {
					continue
				}
				body := map[string]any{
					"version":    localBoard["version"],
					"storyboard": localBoard["storyboard"],
				}
				if a.flags.DryRun {
					pushed = append(pushed, map[string]any{"artifact": "storyboard", "episodeNumber": epNum, "path": shp, "dryRun": true})
				} else {
					var updated map[string]any
					meta, err := client.DoJSON(cmd.Context(), http.MethodPut,
						fmt.Sprintf("/v1/drama/projects/%s/episodes/%d/storyboard", url.PathEscape(projectID), epNum),
						body, &updated, nil)
					if err != nil {
						return err
					}
					if meta != nil && meta.RequestID != "" {
						lastReqID = meta.RequestID
					}
					_, _ = writeJSONWithArchive(shp, map[string]any{
						"projectId":     projectID,
						"episodeNumber": epNum,
						"version":       updated["version"],
						"storyboard":    updated["storyboard"],
					})
					pushed = append(pushed, map[string]any{"artifact": "storyboard", "episodeNumber": epNum, "path": shp, "newVersion": updated["version"]})
				}
			}

			return a.emitSuccess(cmd.CommandPath(), profile, lastReqID, map[string]any{
				"projectId": projectID,
				"dir":       workspace,
				"dryRun":    a.flags.DryRun,
				"pushed":    pushed,
			})
		},
	}
	pushCmd.Flags().StringVar(&pushDir, "dir", ".", "Local drama workspace directory")

	var shotsEpisode int
	shotsCmd := &cobra.Command{
		Use:   "shots <projectId>",
		Short: "Fetch drama episode(s) and storyboard shots from /v1/drama/projects/{id}/episodes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			path := "/v1/drama/projects/" + url.PathEscape(args[0]) + "/episodes"
			if shotsEpisode > 0 {
				path = fmt.Sprintf("%s/%d", path, shotsEpisode)
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, path, nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	shotsCmd.Flags().IntVar(&shotsEpisode, "episode", 0, "Specific episode number (omit to list all episodes)")

	var (
		composeEpisode  int
		composeTitle    string
		composeRatio    string
		composeClipsRaw string
		composeMusicID  string
		composeExtra    string
		composeNoWait   bool
		composeTimeout  time.Duration
		composeInterval time.Duration
	)
	composeCmd := &cobra.Command{
		Use:   "compose <projectId>",
		Short: "Submit a drama episode export/composition job via POST /v1/drama/projects/{id}/jobs/export",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if composeEpisode <= 0 {
				return exitcode.InvalidArg("--episode must be >= 1")
			}
			var clips any
			if strings.TrimSpace(composeClipsRaw) != "" {
				if err := json.Unmarshal([]byte(composeClipsRaw), &clips); err != nil {
					return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "--clips must be a valid JSON array", err)
				}
			}
			payload := map[string]any{
				"episodeNumber": composeEpisode,
			}
			if clips != nil {
				payload["clips"] = clips
			}
			if strings.TrimSpace(composeTitle) != "" {
				payload["title"] = strings.TrimSpace(composeTitle)
			}
			if strings.TrimSpace(composeRatio) != "" {
				payload["aspectRatio"] = strings.TrimSpace(composeRatio)
			}
			if strings.TrimSpace(composeMusicID) != "" {
				payload["musicAssetId"] = strings.TrimSpace(composeMusicID)
			}
			if err := mergeExtraJSON(payload, composeExtra); err != nil {
				return err
			}
			if payload["clips"] == nil {
				return exitcode.InvalidArg("--clips JSON array (or clips inside --extra) is required")
			}
			return a.submitBillableJob(
				cmd.Context(),
				cmd.CommandPath(),
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/jobs/export",
				payload,
				composeNoWait,
				composeInterval,
				composeTimeout,
			)
		},
	}
	composeCmd.Flags().IntVar(&composeEpisode, "episode", 1, "Target episode number (episodeNumber)")
	composeCmd.Flags().StringVar(&composeTitle, "title", "", "Optional export title")
	composeCmd.Flags().StringVar(&composeRatio, "aspect-ratio", "", "Optional export aspect ratio")
	composeCmd.Flags().StringVar(&composeClipsRaw, "clips", "", "JSON array of ExportClip objects")
	composeCmd.Flags().StringVar(&composeMusicID, "music-asset", "", "Optional background music asset ID")
	composeCmd.Flags().StringVar(&composeExtra, "extra", "", "Additional JSON fields for SubmitExportJobRequest")
	composeCmd.Flags().BoolVar(&composeNoWait, "no-wait", false, "Return immediately with jobId")
	composeCmd.Flags().DurationVar(&composeTimeout, "timeout", 15*time.Minute, "Maximum wait duration")
	composeCmd.Flags().DurationVar(&composeInterval, "interval", 5*time.Second, "Polling interval")

	budgetCmd := a.newDramaBudgetCmd()
	cmd.AddCommand(initCmd, listCmd, getCmd, sourceCmd, diffCmd, pushCmd, shotsCmd, budgetCmd, composeCmd)
	return cmd
}

func (a *App) newDramaBudgetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "budget",
		Short: "Quote, list, confirm, and cancel drama production budgets (/v1/drama/projects/{id}/budgets)",
	}

	listCmd := &cobra.Command{
		Use:   "list <projectId>",
		Short: "List budgets for a drama project",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet,
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/budgets", nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	var (
		phase string
		scope []int
	)
	quoteCmd := &cobra.Command{
		Use:   "quote <projectId>",
		Short: "Create a budget quote for a drama phase",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(phase) == "" {
				return exitcode.InvalidArg("--phase is required (e.g. PILOT | PRODUCTION)")
			}
			payload := map[string]any{
				"phase": strings.ToUpper(strings.TrimSpace(phase)),
			}
			if len(scope) > 0 {
				payload["scope"] = scope
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/budgets", payload, false)
		},
	}
	quoteCmd.Flags().StringVar(&phase, "phase", "", "Drama budget phase (e.g. PILOT, PRODUCTION)")
	quoteCmd.Flags().IntSliceVar(&scope, "episodes", nil, "Episode numbers covered by this budget")

	confirmCmd := &cobra.Command{
		Use:   "confirm <projectId> <budgetId>",
		Short: "Confirm a drama budget and freeze credits (enforces X-Credit-Ceiling)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/budgets/"+url.PathEscape(args[1])+"/confirm",
				nil, true)
		},
	}

	cancelCmd := &cobra.Command{
		Use:   "cancel <projectId> <budgetId>",
		Short: "Cancel an unspent drama budget and release frozen credits",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost,
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/budgets/"+url.PathEscape(args[1])+"/cancel",
				nil, false)
		},
	}

	cmd.AddCommand(listCmd, quoteCmd, confirmCmd, cancelCmd)
	return cmd
}

func compareJSONFile(localPath string, remoteObj any) string {
	localRaw, err := os.ReadFile(localPath)
	if err != nil {
		return "missing_local"
	}
	var localNorm any
	if err := json.Unmarshal(localRaw, &localNorm); err != nil {
		return "invalid_local"
	}
	localCanon, _ := json.Marshal(localNorm)
	remoteCanon, _ := json.Marshal(remoteObj)
	if bytes.Equal(localCanon, remoteCanon) {
		return "in_sync"
	}
	return "modified"
}

func readJSONMapIfExists(path string) (map[string]any, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, exitcode.Wrap(exitcode.GeneralError, "FILE_READ_ERROR", "failed reading "+path, err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, false, exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", path+" is not valid JSON", err)
	}
	return m, true, nil
}

func intFromAny(v any) int {
	switch val := v.(type) {
	case float64:
		return int(val)
	case int:
		return val
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(val))
		return n
	default:
		return 0
	}
}
