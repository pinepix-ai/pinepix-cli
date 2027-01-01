package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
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
		Use:         "init",
		Short:       "Initialize a local Markdown source-of-truth workspace for a drama project",
		Args:        cobra.NoArgs,
		Annotations: skipUpdateCheckAnnotations(),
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
			if _, err := a.writeJSONWithArchive(manifestPath, manifest); err != nil {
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
		createTitle      string
		createKind       string
		createSourceType string
		createSourceID   string
		createSourceText string
		createSourceFile string
		createSettings   string
		createExtra      string
	)
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Create a remote drama project via POST /v1/drama/projects",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(createTitle) == "" {
				return exitcode.InvalidArg("--title is required")
			}
			kind := strings.ToUpper(strings.TrimSpace(createKind))
			if kind != "STORY" && kind != "COMMERCE" {
				return exitcode.InvalidArg("--kind must be STORY or COMMERCE")
			}
			sourceType := strings.ToUpper(strings.TrimSpace(createSourceType))
			switch sourceType {
			case "IDEA", "NOVEL", "SCRIPT", "PRODUCT":
			default:
				return exitcode.InvalidArg("--source-type must be IDEA, NOVEL, SCRIPT, or PRODUCT")
			}
			payload := map[string]any{
				"title":      strings.TrimSpace(createTitle),
				"kind":       kind,
				"sourceType": sourceType,
			}
			if strings.TrimSpace(createSourceID) != "" {
				payload["sourceFileId"] = strings.TrimSpace(createSourceID)
			}
			sourceText := strings.TrimSpace(createSourceText)
			if strings.TrimSpace(createSourceFile) != "" {
				b, err := readBoundedFile(createSourceFile, defaultMaxLocalInputFileBytes, "FILE_NOT_FOUND", "--source-file")
				if err != nil {
					return err
				}
				sourceText = strings.TrimSpace(string(b))
			}
			if sourceText != "" {
				payload["sourceText"] = sourceText
			}
			if strings.TrimSpace(createSettings) != "" {
				settings, err := parseJSONMapOrDefault(createSettings, nil)
				if err != nil {
					return err
				}
				payload["settings"] = settings
			}
			if err := mergeExtraJSON(payload, createExtra); err != nil {
				return err
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost, "/v1/drama/projects", payload, false)
		},
	}
	createCmd.Flags().StringVar(&createTitle, "title", "", "Drama project title (required)")
	createCmd.Flags().StringVar(&createKind, "kind", "STORY", "Drama kind: STORY | COMMERCE")
	createCmd.Flags().StringVar(&createSourceType, "source-type", "SCRIPT", "Drama source type: IDEA | NOVEL | SCRIPT | PRODUCT")
	createCmd.Flags().StringVar(&createSourceID, "source-file-id", "", "Registered source file ID from `pinepix drama source-register`")
	createCmd.Flags().StringVar(&createSourceText, "source-text", "", "Optional inline source idea/script text")
	createCmd.Flags().StringVar(&createSourceFile, "source-file", "", "Optional local text/Markdown file read into sourceText")
	createCmd.Flags().StringVar(&createSettings, "settings", "", "Optional DramaSettings JSON object")
	createCmd.Flags().StringVar(&createExtra, "extra", "", "Additional JSON fields for CreateProjectRequest")

	var (
		listLimit  int
		listCursor string
	)
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List drama projects (GET /v1/drama/projects)",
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
			q.Set("limit", strconv.Itoa(listLimit))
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
				b, err := readBoundedFile(srcFile, defaultMaxLocalInputFileBytes, "FILE_NOT_FOUND", "--file")
				if err != nil {
					return err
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
				if _, err := a.writeJSONWithArchive(biblePath, remoteBibleSnap); err != nil {
					return err
				}
				pulledFiles = append(pulledFiles, biblePath)
			}

			// 2. Compare episodes -> story/episode-XX.json and shots/episode-XX.json
			// Server EpisodeView identifies episodes via `number` and shares the project-level optimistic-lock `version`.
			for _, ep := range episodes {
				epNum := episodeNumberFromMap(ep)
				if epNum <= 0 {
					continue
				}
				epVersion := project["version"]
				if epVersion == nil {
					epVersion = ep["version"]
				}
				scriptPath := filepath.Join(workspace, "story", fmt.Sprintf("episode-%02d.json", epNum))
				remoteScriptSnap := map[string]any{
					"projectId":     projectID,
					"episodeNumber": epNum,
					"version":       epVersion,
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
					if _, err := a.writeJSONWithArchive(scriptPath, remoteScriptSnap); err != nil {
						return err
					}
					pulledFiles = append(pulledFiles, scriptPath)
				}

				shotsPath := filepath.Join(workspace, "shots", fmt.Sprintf("episode-%02d.json", epNum))
				remoteShotsSnap := map[string]any{
					"projectId":     projectID,
					"episodeNumber": epNum,
					"version":       epVersion,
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
					if _, err := a.writeJSONWithArchive(shotsPath, remoteShotsSnap); err != nil {
						return err
					}
					pulledFiles = append(pulledFiles, shotsPath)
				}
			}

			diffResp := map[string]any{
				"projectId":    projectID,
				"dir":          workspace,
				"episodeCount": len(episodes),
				"inSync":       len(changes) == 0,
				"changes":      changes,
				"pulled":       diffPull && !a.flags.DryRun,
				"pulledFiles":  pulledFiles,
			}
			if summary := summarizeDramaContinuity(project, episodes); len(summary) > 0 {
				diffResp["continuitySummary"] = summary
			}
			return a.emitSuccess(cmd.CommandPath(), profile, reqID, diffResp)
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
			skipped := make([]map[string]any, 0)
			var lastReqID string
			var baseVersion any
			var latestProjectVersion any

			type pushedDramaSnapshot struct {
				path           string
				payload        map[string]any
				writtenVersion any
			}
			pushedSnapshots := make([]pushedDramaSnapshot, 0)
			syncPushedSnapshots := func() error {
				if latestProjectVersion == nil {
					return nil
				}
				for i := range pushedSnapshots {
					if sameDramaVersion(pushedSnapshots[i].writtenVersion, latestProjectVersion) {
						continue
					}
					pushedSnapshots[i].payload["version"] = latestProjectVersion
					if err := writeJSONAtomic(pushedSnapshots[i].path, pushedSnapshots[i].payload); err != nil {
						return exitcode.Wrap(exitcode.GeneralError, "FILE_WRITE_ERROR",
							"failed updating local snapshot version for "+pushedSnapshots[i].path, err)
					}
					pushedSnapshots[i].writtenVersion = latestProjectVersion
				}
				return nil
			}
			withPushProgress := func(cause error) error {
				_ = syncPushedSnapshots()
				if len(pushed) == 0 && latestProjectVersion == nil {
					return cause
				}
				extra := map[string]any{
					"projectId": projectID,
					"pushed":    pushed,
				}
				if latestProjectVersion != nil {
					extra["latestVersion"] = latestProjectVersion
				}
				if len(skipped) > 0 {
					extra["skipped"] = skipped
				}
				return exitcode.AddDetails(cause, extra)
			}
			resolvePushVersion := func(localVer any) any {
				if latestProjectVersion != nil && baseVersion != nil && sameDramaVersion(localVer, baseVersion) {
					return latestProjectVersion
				}
				return localVer
			}

			// 1. Push cast/bible.json if present with non-null bible and version
			biblePath := filepath.Join(workspace, "cast", "bible.json")
			if localBible, ok, err := readJSONMapIfExists(biblePath); err != nil {
				return withPushProgress(err)
			} else if ok {
				if localBible["version"] == nil || localBible["bible"] == nil {
					skipped = append(skipped, map[string]any{
						"artifact": "bible",
						"path":     biblePath,
						"reason":   "missing required version or bible field (run `pinepix drama diff <projectId> --pull` first)",
					})
				} else {
					localVer := localBible["version"]
					reqVer := resolvePushVersion(localVer)
					body := map[string]any{
						"version": reqVer,
						"bible":   localBible["bible"],
					}
					if a.flags.DryRun {
						pushed = append(pushed, map[string]any{"artifact": "bible", "path": biblePath, "dryRun": true})
					} else {
						var updated map[string]any
						meta, err := client.DoJSON(cmd.Context(), http.MethodPut,
							"/v1/drama/projects/"+url.PathEscape(projectID)+"/bible", body, &updated, nil)
						if err != nil {
							return withPushProgress(err)
						}
						if meta != nil && meta.RequestID != "" {
							lastReqID = meta.RequestID
						}
						if baseVersion == nil {
							baseVersion = localVer
						}
						nextVer := nextDramaProjectVersion(reqVer, updated["version"])
						latestProjectVersion = nextVer
						snap := map[string]any{
							"projectId": projectID,
							"version":   nextVer,
							"bible":     updated["bible"],
						}
						pushed = append(pushed, map[string]any{"artifact": "bible", "path": biblePath, "newVersion": nextVer})
						if _, err := a.writeJSONWithArchive(biblePath, snap); err != nil {
							return withPushProgress(err)
						}
						pushedSnapshots = append(pushedSnapshots, pushedDramaSnapshot{path: biblePath, payload: snap, writtenVersion: nextVer})
					}
				}
			}

			// 2. Push story/episode-XX.json scripts
			storyMatches, err := listEpisodeJSONFiles(filepath.Join(workspace, "story"))
			if err != nil {
				return withPushProgress(err)
			}
			for _, sp := range storyMatches {
				localScript, ok, err := readJSONMapIfExists(sp)
				if err != nil {
					return withPushProgress(err)
				}
				if !ok {
					continue
				}
				epNum := episodeNumberFromMap(localScript)
				if epNum <= 0 || localScript["script"] == nil || localScript["version"] == nil {
					skipped = append(skipped, map[string]any{
						"artifact": "script",
						"path":     sp,
						"reason":   "missing required episodeNumber, version, or script field",
					})
					continue
				}
				localVer := localScript["version"]
				reqVer := resolvePushVersion(localVer)
				body := map[string]any{
					"version": reqVer,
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
						return withPushProgress(err)
					}
					if meta != nil && meta.RequestID != "" {
						lastReqID = meta.RequestID
					}
					if baseVersion == nil {
						baseVersion = localVer
					}
					nextVer := nextDramaProjectVersion(reqVer, updated["version"])
					latestProjectVersion = nextVer
					snap := map[string]any{
						"projectId":     projectID,
						"episodeNumber": epNum,
						"version":       nextVer,
						"script":        updated["script"],
					}
					pushed = append(pushed, map[string]any{"artifact": "script", "episodeNumber": epNum, "path": sp, "newVersion": nextVer})
					if _, err := a.writeJSONWithArchive(sp, snap); err != nil {
						return withPushProgress(err)
					}
					pushedSnapshots = append(pushedSnapshots, pushedDramaSnapshot{path: sp, payload: snap, writtenVersion: nextVer})
				}
			}

			// 3. Push shots/episode-XX.json storyboards
			shotMatches, err := listEpisodeJSONFiles(filepath.Join(workspace, "shots"))
			if err != nil {
				return withPushProgress(err)
			}
			for _, shp := range shotMatches {
				localBoard, ok, err := readJSONMapIfExists(shp)
				if err != nil {
					return withPushProgress(err)
				}
				if !ok {
					continue
				}
				epNum := episodeNumberFromMap(localBoard)
				if epNum <= 0 || localBoard["storyboard"] == nil || localBoard["version"] == nil {
					skipped = append(skipped, map[string]any{
						"artifact": "storyboard",
						"path":     shp,
						"reason":   "missing required episodeNumber, version, or storyboard field",
					})
					continue
				}
				localVer := localBoard["version"]
				reqVer := resolvePushVersion(localVer)
				body := map[string]any{
					"version":    reqVer,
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
						return withPushProgress(err)
					}
					if meta != nil && meta.RequestID != "" {
						lastReqID = meta.RequestID
					}
					if baseVersion == nil {
						baseVersion = localVer
					}
					nextVer := nextDramaProjectVersion(reqVer, updated["version"])
					latestProjectVersion = nextVer
					snap := map[string]any{
						"projectId":     projectID,
						"episodeNumber": epNum,
						"version":       nextVer,
						"storyboard":    updated["storyboard"],
					}
					pushed = append(pushed, map[string]any{"artifact": "storyboard", "episodeNumber": epNum, "path": shp, "newVersion": nextVer})
					if _, err := a.writeJSONWithArchive(shp, snap); err != nil {
						return withPushProgress(err)
					}
					pushedSnapshots = append(pushedSnapshots, pushedDramaSnapshot{path: shp, payload: snap, writtenVersion: nextVer})
				}
			}

			if err := syncPushedSnapshots(); err != nil {
				return withPushProgress(err)
			}

			return a.emitSuccess(cmd.CommandPath(), profile, lastReqID, map[string]any{
				"projectId": projectID,
				"dir":       workspace,
				"dryRun":    a.flags.DryRun,
				"pushed":    pushed,
				"skipped":   skipped,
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
			if cmd.Flags().Changed("episode") && shotsEpisode < 1 {
				return exitcode.InvalidArg("--episode must be >= 1")
			}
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
		composeEpisode   int
		composeTitle     string
		composeRatio     string
		composeClipsRaw  string
		composeClipsFile string
		composeMusicID   string
		composeExtra     string
		composeNoWait    bool
		composeTimeout   time.Duration
		composeInterval  time.Duration
	)
	composeCmd := &cobra.Command{
		Use:   "compose <projectId>",
		Short: "Submit a drama episode export/composition job via POST /v1/drama/projects/{id}/jobs/export",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if composeEpisode <= 0 {
				return exitcode.InvalidArg("--episode must be >= 1")
			}
			clipsRaw := strings.TrimSpace(composeClipsRaw)
			if strings.TrimSpace(composeClipsFile) != "" {
				b, err := readBoundedFile(composeClipsFile, defaultMaxLocalInputFileBytes, "FILE_NOT_FOUND", "--clips-file")
				if err != nil {
					return err
				}
				clipsRaw = strings.TrimSpace(string(b))
			}
			var clips []any
			hasClips := false
			if clipsRaw != "" {
				if err := json.Unmarshal([]byte(clipsRaw), &clips); err != nil {
					return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "--clips must be a valid JSON array", err)
				}
				if clips == nil {
					return exitcode.InvalidArg("--clips must be a valid JSON array")
				}
				hasClips = true
			}
			payload := map[string]any{
				"episodeNumber": composeEpisode,
			}
			if hasClips {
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
				return exitcode.InvalidArg("--clips, --clips-file, or clips inside --extra is required")
			}
			if _, ok := payload["clips"].([]any); !ok {
				return exitcode.InvalidArg("clips must be a JSON array")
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
	composeCmd.Flags().StringVar(&composeClipsRaw, "clips", "", "JSON array of ExportClip: [{videoAssetId, audioAssetId?, durationSeconds, offsetSeconds?, dialogue?, nativeAudio?, subtitleSegments?:[{startSeconds,endSeconds,text}]}]")
	composeCmd.Flags().StringVar(&composeClipsFile, "clips-file", "", "Path to JSON file containing ExportClip array")
	composeCmd.Flags().StringVar(&composeMusicID, "music-asset", "", "Optional background music asset ID")
	composeCmd.Flags().StringVar(&composeExtra, "extra", "", "Additional JSON fields for SubmitExportJobRequest")
	composeCmd.Flags().BoolVar(&composeNoWait, "no-wait", false, "Return immediately with jobId")
	composeCmd.Flags().DurationVar(&composeTimeout, "timeout", 15*time.Minute, "Maximum wait duration")
	composeCmd.Flags().DurationVar(&composeInterval, "interval", 5*time.Second, "Polling interval")

	var (
		jyEpisode int
		jyTitle   string
		jyTarget  string
	)
	exportJianyingCmd := &cobra.Command{
		Use:   "export-jianying <projectId>",
		Short: "Export a drama episode timeline as a Jianying Pro / CapCut draft archive",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if jyEpisode <= 0 {
				return exitcode.InvalidArg("--episode must be >= 1")
			}
			payload := map[string]any{}
			if strings.TrimSpace(jyTitle) != "" {
				payload["title"] = strings.TrimSpace(jyTitle)
			}
			if strings.TrimSpace(jyTarget) != "" {
				payload["target"] = strings.TrimSpace(jyTarget)
			}
			endpoint := fmt.Sprintf("/v1/drama/projects/%s/episodes/%d/jianying-draft",
				url.PathEscape(args[0]), jyEpisode)
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost, endpoint, payload, false)
		},
	}
	exportJianyingCmd.Flags().IntVar(&jyEpisode, "episode", 1, "Target episode number")
	exportJianyingCmd.Flags().StringVar(&jyTitle, "title", "", "Optional Jianying draft title")
	exportJianyingCmd.Flags().StringVar(&jyTarget, "target", "", "Optional target client (e.g. jianying, capcut)")

	generateCmd := a.newDramaGenerateCmd()
	shotCmd := a.newDramaShotCmd()
	cmd.AddCommand(
		initCmd,
		createCmd,
		listCmd,
		getCmd,
		sourceCmd,
		diffCmd,
		pushCmd,
		shotsCmd,
		a.newDramaEpisodeCmd(),
		a.newDramaQuoteCmd(),
		generateCmd,
		shotCmd,
		composeCmd,
		exportJianyingCmd,
	)
	return cmd
}

func (a *App) newDramaGenerateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "generate",
		Short: "Generate drama bible, episode scripts, and storyboards via AI planning jobs",
	}

	var (
		bibleNoWait   bool
		bibleTimeout  time.Duration
		bibleInterval time.Duration
	)
	bibleCmd := &cobra.Command{
		Use:   "bible <projectId>",
		Short: "Generate season bible via POST /v1/drama/projects/{id}/bible/generate",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.submitBillableJob(
				cmd.Context(),
				cmd.CommandPath(),
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/bible/generate",
				nil,
				bibleNoWait,
				bibleInterval,
				bibleTimeout,
			)
		},
	}
	bibleCmd.Flags().BoolVar(&bibleNoWait, "no-wait", false, "Return immediately with jobId")
	bibleCmd.Flags().DurationVar(&bibleTimeout, "timeout", 10*time.Minute, "Maximum wait duration")
	bibleCmd.Flags().DurationVar(&bibleInterval, "interval", 3*time.Second, "Polling interval")

	var (
		scriptEpisode  int
		scriptNoWait   bool
		scriptTimeout  time.Duration
		scriptInterval time.Duration
	)
	scriptCmd := &cobra.Command{
		Use:   "script <projectId>",
		Short: "Generate an episode script via POST /v1/drama/projects/{id}/episodes/{n}/script/generate",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if scriptEpisode <= 0 {
				return exitcode.InvalidArg("--episode must be >= 1")
			}
			endpoint := fmt.Sprintf("/v1/drama/projects/%s/episodes/%d/script/generate",
				url.PathEscape(args[0]), scriptEpisode)
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), endpoint, nil, scriptNoWait, scriptInterval, scriptTimeout)
		},
	}
	scriptCmd.Flags().IntVar(&scriptEpisode, "episode", 1, "Target episode number")
	scriptCmd.Flags().BoolVar(&scriptNoWait, "no-wait", false, "Return immediately with jobId")
	scriptCmd.Flags().DurationVar(&scriptTimeout, "timeout", 10*time.Minute, "Maximum wait duration")
	scriptCmd.Flags().DurationVar(&scriptInterval, "interval", 3*time.Second, "Polling interval")

	var (
		boardEpisode  int
		boardNoWait   bool
		boardTimeout  time.Duration
		boardInterval time.Duration
	)
	storyboardCmd := &cobra.Command{
		Use:   "storyboard <projectId>",
		Short: "Generate an episode storyboard via POST /v1/drama/projects/{id}/episodes/{n}/storyboard/generate",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if boardEpisode <= 0 {
				return exitcode.InvalidArg("--episode must be >= 1")
			}
			endpoint := fmt.Sprintf("/v1/drama/projects/%s/episodes/%d/storyboard/generate",
				url.PathEscape(args[0]), boardEpisode)
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), endpoint, nil, boardNoWait, boardInterval, boardTimeout)
		},
	}
	storyboardCmd.Flags().IntVar(&boardEpisode, "episode", 1, "Target episode number")
	storyboardCmd.Flags().BoolVar(&boardNoWait, "no-wait", false, "Return immediately with jobId")
	storyboardCmd.Flags().DurationVar(&boardTimeout, "timeout", 10*time.Minute, "Maximum wait duration")
	storyboardCmd.Flags().DurationVar(&boardInterval, "interval", 3*time.Second, "Polling interval")

	cmd.AddCommand(bibleCmd, scriptCmd, storyboardCmd)
	return cmd
}

func (a *App) newDramaShotCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "shot",
		Short: "Inspect shot video-spec and dispatch shot-level image/tts/video/lipsync/transcribe jobs",
	}

	var (
		specEpisode int
		specShotID  string
	)
	videoSpecCmd := &cobra.Command{
		Use:   "video-spec <projectId>",
		Short: "Fetch assembled video generation spec for a shot (GET .../shots/{shotId}/video-spec)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if specEpisode <= 0 || strings.TrimSpace(specShotID) == "" {
				return exitcode.InvalidArg("--episode (>= 1) and --shot are required")
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			endpoint := fmt.Sprintf("/v1/drama/projects/%s/episodes/%d/shots/%s/video-spec",
				url.PathEscape(args[0]), specEpisode, url.PathEscape(strings.TrimSpace(specShotID)))
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, endpoint, nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	videoSpecCmd.Flags().IntVar(&specEpisode, "episode", 1, "Episode number")
	videoSpecCmd.Flags().StringVar(&specShotID, "shot", "", "Shot ID (required)")

	var (
		imgEpisode        int
		imgSubject        string
		imgPrompt         string
		imgRes            string
		imgRatio          string
		imgRefs           []string
		imgCacheKey       string
		imgCharLayout     string
		imgSceneMultiView bool
		imgExtra          string
		imgNoWait         bool
		imgTimeout        time.Duration
		imgInterval       time.Duration
	)
	imageCmd := &cobra.Command{
		Use:   "image <projectId>",
		Short: "Submit a drama image job (character sheet, scene empty/2x2 multiview, or shot keyframe) via POST .../jobs/image",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("episode") && imgEpisode < 1 {
				return exitcode.InvalidArg("--episode must be >= 1")
			}
			subject := strings.TrimSpace(imgSubject)
			prompt := strings.TrimSpace(imgPrompt)
			if subject == "" || prompt == "" {
				return exitcode.InvalidArg("--subject and --prompt are required")
			}
			charLayout := strings.ToLower(strings.TrimSpace(imgCharLayout))
			if charLayout != "" && imgSceneMultiView {
				return exitcode.InvalidArg("--character-layout and --scene-multiview cannot be combined")
			}
			if imgSceneMultiView {
				if imgEpisode > 0 {
					return exitcode.InvalidArg("--scene-multiview targets project-level bible locations and cannot be combined with --episode")
				}
				var err error
				subject, err = normalizeSceneMultiViewSubject(subject)
				if err != nil {
					return err
				}
			}
			if charLayout != "" {
				if imgEpisode > 0 {
					return exitcode.InvalidArg("--character-layout targets project-level bible characters and cannot be combined with --episode")
				}
				var err error
				prompt, err = applyDramaCharacterLayoutHint(prompt, charLayout)
				if err != nil {
					return err
				}
				subject, err = normalizeDramaCharacterLayoutSubject(subject, charLayout)
				if err != nil {
					return err
				}
			}
			payload := map[string]any{
				"subject": subject,
				"prompt":  prompt,
			}
			if imgEpisode > 0 {
				payload["episodeNumber"] = imgEpisode
			}
			if strings.TrimSpace(imgRes) != "" {
				payload["resolution"] = strings.TrimSpace(imgRes)
			}
			if strings.TrimSpace(imgRatio) != "" {
				payload["aspectRatio"] = strings.TrimSpace(imgRatio)
			}
			if len(imgRefs) > 0 {
				payload["referenceAssetIds"] = imgRefs
			}
			if strings.TrimSpace(imgCacheKey) != "" {
				payload["cacheKey"] = strings.TrimSpace(imgCacheKey)
			}
			if err := mergeExtraJSON(payload, imgExtra); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(),
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/jobs/image",
				payload, imgNoWait, imgInterval, imgTimeout)
		},
	}
	imageCmd.Flags().IntVar(&imgEpisode, "episode", 0, "Optional episode number (omit for project-level bible character/location/L01:multiview slots)")
	imageCmd.Flags().StringVar(&imgSubject, "subject", "", "Job subject key (e.g. C01, C01:face, L01, L01:multiview, or episode shot S01) (required)")
	imageCmd.Flags().StringVar(&imgPrompt, "prompt", "", "Image generation prompt (required)")
	imageCmd.Flags().StringVar(&imgRes, "resolution", "", "Optional image resolution (e.g. 1K, 2K)")
	imageCmd.Flags().StringVar(&imgRatio, "aspect-ratio", "", "Optional aspect ratio (e.g. 9:16, 16:9)")
	imageCmd.Flags().StringSliceVar(&imgRefs, "ref", nil, "Reference asset IDs (referenceAssetIds; omitted L01:multiview automatically reuses location main image)")
	imageCmd.Flags().StringVar(&imgCacheKey, "cache-key", "", "Optional cache key for idempotent reuse")
	imageCmd.Flags().StringVar(&imgCharLayout, "character-layout", "", "Optional character casting sheet layout hint appended to prompt (project-level character subjects only; closeup_face auto-normalizes <id> to <id>:face): dual_panel_60_40 | three_view | single_portrait | closeup_face")
	imageCmd.Flags().BoolVar(&imgSceneMultiView, "scene-multiview", false, "Target the 2x2 scene multi-view slot (<locationId>:multiview) without overwriting the main location image")
	imageCmd.Flags().StringVar(&imgExtra, "extra", "", "Additional JSON fields for SubmitImageJobRequest")
	imageCmd.Flags().BoolVar(&imgNoWait, "no-wait", false, "Return immediately with jobId")
	imageCmd.Flags().DurationVar(&imgTimeout, "timeout", 5*time.Minute, "Maximum wait duration")
	imageCmd.Flags().DurationVar(&imgInterval, "interval", 3*time.Second, "Polling interval")

	var (
		ttsEpisode  int
		ttsSubject  string
		ttsText     string
		ttsVoiceID  string
		ttsModelID  string
		ttsLanguage string
		ttsCacheKey string
		ttsExtra    string
		ttsNoWait   bool
		ttsTimeout  time.Duration
		ttsInterval time.Duration
	)
	ttsCmd := &cobra.Command{
		Use:   "tts <projectId>",
		Short: "Submit a drama shot TTS job via POST .../jobs/tts",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("episode") && ttsEpisode < 1 {
				return exitcode.InvalidArg("--episode must be >= 1")
			}
			if strings.TrimSpace(ttsSubject) == "" || strings.TrimSpace(ttsText) == "" || strings.TrimSpace(ttsVoiceID) == "" {
				return exitcode.InvalidArg("--subject, --text, and --voice-id are required")
			}
			payload := map[string]any{
				"subject": strings.TrimSpace(ttsSubject),
				"text":    ttsText,
				"voiceId": strings.TrimSpace(ttsVoiceID),
			}
			if ttsEpisode > 0 {
				payload["episodeNumber"] = ttsEpisode
			}
			if strings.TrimSpace(ttsModelID) != "" {
				payload["modelId"] = strings.TrimSpace(ttsModelID)
			}
			if strings.TrimSpace(ttsLanguage) != "" {
				payload["language"] = strings.TrimSpace(ttsLanguage)
			}
			if strings.TrimSpace(ttsCacheKey) != "" {
				payload["cacheKey"] = strings.TrimSpace(ttsCacheKey)
			}
			if err := mergeExtraJSON(payload, ttsExtra); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(),
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/jobs/tts",
				payload, ttsNoWait, ttsInterval, ttsTimeout)
		},
	}
	ttsCmd.Flags().IntVar(&ttsEpisode, "episode", 0, "Optional episode number")
	ttsCmd.Flags().StringVar(&ttsSubject, "subject", "", "Job subject key (e.g. shot-01-line-1) (required)")
	ttsCmd.Flags().StringVar(&ttsText, "text", "", "Dialogue line text (required)")
	ttsCmd.Flags().StringVar(&ttsVoiceID, "voice-id", "", "Voice ID (required)")
	ttsCmd.Flags().StringVar(&ttsModelID, "model", "", "Optional TTS modelId")
	ttsCmd.Flags().StringVar(&ttsLanguage, "language", "", "Optional language code")
	ttsCmd.Flags().StringVar(&ttsCacheKey, "cache-key", "", "Optional cache key")
	ttsCmd.Flags().StringVar(&ttsExtra, "extra", "", "Additional JSON fields for SubmitTtsJobRequest")
	ttsCmd.Flags().BoolVar(&ttsNoWait, "no-wait", false, "Return immediately with jobId")
	ttsCmd.Flags().DurationVar(&ttsTimeout, "timeout", 5*time.Minute, "Maximum wait duration")
	ttsCmd.Flags().DurationVar(&ttsInterval, "interval", 2*time.Second, "Polling interval")

	var (
		vidEpisode  int
		vidSubject  string
		vidPrompt   string
		vidDuration int
		vidRatio    string
		vidRes      string
		vidRefs     []string
		vidCharRefs []string
		vidAudios   []string
		vidCacheKey string
		vidExtra    string
		vidNoWait   bool
		vidTimeout  time.Duration
		vidInterval time.Duration
	)
	videoCmd := &cobra.Command{
		Use:   "video <projectId>",
		Short: "Submit a drama shot video job via POST .../jobs/video",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if vidEpisode <= 0 || strings.TrimSpace(vidSubject) == "" || strings.TrimSpace(vidPrompt) == "" {
				return exitcode.InvalidArg("--episode (>= 1), --subject, and --prompt are required")
			}
			if vidDuration < 1 || vidDuration > 60 {
				return exitcode.InvalidArg("--duration must be between 1 and 60 seconds")
			}
			payload := map[string]any{
				"episodeNumber":   vidEpisode,
				"subject":         strings.TrimSpace(vidSubject),
				"prompt":          vidPrompt,
				"durationSeconds": vidDuration,
			}
			if strings.TrimSpace(vidRatio) != "" {
				payload["aspectRatio"] = strings.TrimSpace(vidRatio)
			}
			if strings.TrimSpace(vidRes) != "" {
				payload["resolution"] = strings.TrimSpace(vidRes)
			}
			var refImgs []map[string]any
			for _, id := range vidRefs {
				if trimmed := strings.TrimSpace(id); trimmed != "" {
					refImgs = append(refImgs, map[string]any{"assetId": trimmed, "character": false})
				}
			}
			for _, id := range vidCharRefs {
				if trimmed := strings.TrimSpace(id); trimmed != "" {
					refImgs = append(refImgs, map[string]any{"assetId": trimmed, "character": true})
				}
			}
			if len(refImgs) > 0 {
				payload["referenceImages"] = refImgs
			}
			if len(vidAudios) > 0 {
				payload["referenceAudioAssetIds"] = vidAudios
			}
			if strings.TrimSpace(vidCacheKey) != "" {
				payload["cacheKey"] = strings.TrimSpace(vidCacheKey)
			}
			if err := mergeExtraJSON(payload, vidExtra); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(),
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/jobs/video",
				payload, vidNoWait, vidInterval, vidTimeout)
		},
	}
	videoCmd.Flags().IntVar(&vidEpisode, "episode", 1, "Episode number (>= 1)")
	videoCmd.Flags().StringVar(&vidSubject, "subject", "", "Shot subject key (required)")
	videoCmd.Flags().StringVar(&vidPrompt, "prompt", "", "Video generation prompt (required)")
	videoCmd.Flags().IntVar(&vidDuration, "duration", 5, "Clip duration in seconds (1-60)")
	videoCmd.Flags().StringVar(&vidRatio, "aspect-ratio", "", "Optional aspect ratio")
	videoCmd.Flags().StringVar(&vidRes, "resolution", "", "Optional resolution")
	videoCmd.Flags().StringSliceVar(&vidRefs, "ref", nil, "Scene/prop reference image asset IDs (character=false)")
	videoCmd.Flags().StringSliceVar(&vidCharRefs, "ref-character", nil, "Character reference image asset IDs (character=true)")
	videoCmd.Flags().StringSliceVar(&vidAudios, "ref-audio", nil, "Reference audio asset IDs (referenceAudioAssetIds)")
	videoCmd.Flags().StringVar(&vidCacheKey, "cache-key", "", "Optional cache key")
	videoCmd.Flags().StringVar(&vidExtra, "extra", "", "Additional JSON fields for SubmitVideoJobRequest")
	videoCmd.Flags().BoolVar(&vidNoWait, "no-wait", false, "Return immediately with jobId")
	videoCmd.Flags().DurationVar(&vidTimeout, "timeout", 10*time.Minute, "Maximum wait duration")
	videoCmd.Flags().DurationVar(&vidInterval, "interval", 3*time.Second, "Polling interval")

	var (
		lipEpisode  int
		lipSubject  string
		lipVideoID  string
		lipAudioID  string
		lipOffset   float64
		lipDuration float64
		lipCacheKey string
		lipExtra    string
		lipNoWait   bool
		lipTimeout  time.Duration
		lipInterval time.Duration
	)
	lipsyncCmd := &cobra.Command{
		Use:   "lipsync <projectId>",
		Short: "Submit a drama shot lipsync job via POST .../jobs/lipsync",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if lipEpisode <= 0 || strings.TrimSpace(lipSubject) == "" || strings.TrimSpace(lipVideoID) == "" || strings.TrimSpace(lipAudioID) == "" {
				return exitcode.InvalidArg("--episode (>= 1), --subject, --video, and --audio are required")
			}
			if math.IsNaN(lipOffset) || math.IsInf(lipOffset, 0) || lipOffset < 0 {
				return exitcode.InvalidArg("--offset must be >= 0")
			}
			if math.IsNaN(lipDuration) || math.IsInf(lipDuration, 0) || lipDuration <= 0 {
				return exitcode.InvalidArg("--duration must be > 0")
			}
			payload := map[string]any{
				"episodeNumber":   lipEpisode,
				"subject":         strings.TrimSpace(lipSubject),
				"videoAssetId":    strings.TrimSpace(lipVideoID),
				"audioAssetId":    strings.TrimSpace(lipAudioID),
				"offsetSeconds":   lipOffset,
				"durationSeconds": lipDuration,
			}
			if strings.TrimSpace(lipCacheKey) != "" {
				payload["cacheKey"] = strings.TrimSpace(lipCacheKey)
			}
			if err := mergeExtraJSON(payload, lipExtra); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(),
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/jobs/lipsync",
				payload, lipNoWait, lipInterval, lipTimeout)
		},
	}
	lipsyncCmd.Flags().IntVar(&lipEpisode, "episode", 1, "Episode number (>= 1)")
	lipsyncCmd.Flags().StringVar(&lipSubject, "subject", "", "Shot subject key (required)")
	lipsyncCmd.Flags().StringVar(&lipVideoID, "video", "", "Source shot video asset ID (videoAssetId)")
	lipsyncCmd.Flags().StringVar(&lipAudioID, "audio", "", "TTS audio asset ID (audioAssetId)")
	lipsyncCmd.Flags().Float64Var(&lipOffset, "offset", 0, "Audio offset in seconds")
	lipsyncCmd.Flags().Float64Var(&lipDuration, "duration", 0, "Lipsync duration in seconds (> 0)")
	lipsyncCmd.Flags().StringVar(&lipCacheKey, "cache-key", "", "Optional cache key")
	lipsyncCmd.Flags().StringVar(&lipExtra, "extra", "", "Additional JSON fields for SubmitLipsyncJobRequest")
	lipsyncCmd.Flags().BoolVar(&lipNoWait, "no-wait", false, "Return immediately with jobId")
	lipsyncCmd.Flags().DurationVar(&lipTimeout, "timeout", 10*time.Minute, "Maximum wait duration")
	lipsyncCmd.Flags().DurationVar(&lipInterval, "interval", 3*time.Second, "Polling interval")

	var (
		asrEpisode  int
		asrSubject  string
		asrVideoID  string
		asrLanguage string
		asrDuration int
		asrCacheKey string
		asrExtra    string
		asrNoWait   bool
		asrTimeout  time.Duration
		asrInterval time.Duration
	)
	transcribeCmd := &cobra.Command{
		Use:   "transcribe <projectId>",
		Short: "Submit a drama shot transcribe/subtitle alignment job via POST .../jobs/transcribe",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if asrEpisode <= 0 || strings.TrimSpace(asrSubject) == "" || strings.TrimSpace(asrVideoID) == "" {
				return exitcode.InvalidArg("--episode (>= 1), --subject, and --video are required")
			}
			if asrDuration < 1 || asrDuration > 300 {
				return exitcode.InvalidArg("--duration must be between 1 and 300 seconds")
			}
			payload := map[string]any{
				"episodeNumber":   asrEpisode,
				"subject":         strings.TrimSpace(asrSubject),
				"videoAssetId":    strings.TrimSpace(asrVideoID),
				"durationSeconds": asrDuration,
			}
			if strings.TrimSpace(asrLanguage) != "" {
				payload["language"] = strings.TrimSpace(asrLanguage)
			}
			if strings.TrimSpace(asrCacheKey) != "" {
				payload["cacheKey"] = strings.TrimSpace(asrCacheKey)
			}
			if err := mergeExtraJSON(payload, asrExtra); err != nil {
				return err
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(),
				"/v1/drama/projects/"+url.PathEscape(args[0])+"/jobs/transcribe",
				payload, asrNoWait, asrInterval, asrTimeout)
		},
	}
	transcribeCmd.Flags().IntVar(&asrEpisode, "episode", 1, "Episode number (>= 1)")
	transcribeCmd.Flags().StringVar(&asrSubject, "subject", "", "Shot subject key (required)")
	transcribeCmd.Flags().StringVar(&asrVideoID, "video", "", "Shot video asset ID (videoAssetId)")
	transcribeCmd.Flags().StringVar(&asrLanguage, "language", "", "Optional language code")
	transcribeCmd.Flags().IntVar(&asrDuration, "duration", 0, "Clip duration in seconds (1-300)")
	transcribeCmd.Flags().StringVar(&asrCacheKey, "cache-key", "", "Optional cache key")
	transcribeCmd.Flags().StringVar(&asrExtra, "extra", "", "Additional JSON fields for SubmitTranscribeJobRequest")
	transcribeCmd.Flags().BoolVar(&asrNoWait, "no-wait", false, "Return immediately with jobId")
	transcribeCmd.Flags().DurationVar(&asrTimeout, "timeout", 5*time.Minute, "Maximum wait duration")
	transcribeCmd.Flags().DurationVar(&asrInterval, "interval", 3*time.Second, "Polling interval")

	cmd.AddCommand(videoSpecCmd, imageCmd, ttsCmd, videoCmd, lipsyncCmd, transcribeCmd)
	return cmd
}

func listEpisodeJSONFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, exitcode.Wrap(exitcode.GeneralError, "DIR_READ_ERROR", "failed reading directory "+dir, err)
	}
	matches := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, "episode-") && strings.HasSuffix(name, ".json") {
			matches = append(matches, filepath.Join(dir, name))
		}
	}
	sort.Strings(matches)
	return matches, nil
}

func compareJSONFile(localPath string, remoteObj any) string {
	localRaw, err := readBoundedFile(localPath, defaultMaxWorkspaceJSONBytes, "FILE_READ_ERROR", localPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "missing_local"
		}
		return "invalid_local"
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
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, exitcode.Wrap(exitcode.GeneralError, "FILE_READ_ERROR", "failed reading "+path, err)
	}
	raw, err := readBoundedFile(path, defaultMaxWorkspaceJSONBytes, "FILE_READ_ERROR", path)
	if err != nil {
		return nil, false, err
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

func episodeNumberFromMap(m map[string]any) int {
	if n := intFromAny(m["number"]); n > 0 {
		return n
	}
	return intFromAny(m["episodeNumber"])
}

func nextDramaProjectVersion(sentVersion, returnedVersion any) any {
	if returnedVersion != nil {
		return returnedVersion
	}
	if n, ok := intFromJSONValue(sentVersion); ok {
		return n + 1
	}
	return sentVersion
}

func sameDramaVersion(a, b any) bool {
	if a == nil || b == nil {
		return a == b
	}
	ia, oka := intFromJSONValue(a)
	ib, okb := intFromJSONValue(b)
	if oka && okb {
		return ia == ib
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func normalizeSceneMultiViewSubject(subject string) (string, error) {
	trimmed := strings.TrimSpace(subject)
	if trimmed == "" {
		return "", exitcode.InvalidArg("--subject is required")
	}
	if base, suffix, hasColon := strings.Cut(trimmed, ":"); hasColon {
		if strings.TrimSpace(base) == "" || strings.ToLower(strings.TrimSpace(suffix)) != "multiview" {
			return "", exitcode.InvalidArg("--scene-multiview requires a location subject like L01 or L01:multiview")
		}
		return strings.TrimSpace(base) + ":multiview", nil
	}
	return trimmed + ":multiview", nil
}

func normalizeDramaCharacterLayoutSubject(subject, layout string) (string, error) {
	trimmed := strings.TrimSpace(subject)
	if trimmed == "" {
		return "", exitcode.InvalidArg("--subject is required")
	}
	base, suffix, hasColon := strings.Cut(trimmed, ":")
	base = strings.TrimSpace(base)
	suffix = strings.ToLower(strings.TrimSpace(suffix))
	if base == "" {
		return "", exitcode.InvalidArg("--character-layout requires a character subject like C01 or C01:face")
	}
	if isNonCharacterDramaSubject(base) {
		return "", exitcode.InvalidArg(fmt.Sprintf("--character-layout requires a character subject like C01 or C01:face (got %q)", trimmed))
	}
	if hasColon {
		if suffix != "face" {
			return "", exitcode.InvalidArg(fmt.Sprintf("--character-layout cannot be used with non-character slot %q (use a character ID like C01 or C01:face)", trimmed))
		}
		if layout != "closeup_face" {
			return "", exitcode.InvalidArg(fmt.Sprintf("--character-layout %s targets the main character sheet and cannot be combined with :face slot %q", layout, trimmed))
		}
		return base + ":face", nil
	}
	if layout == "closeup_face" {
		return base + ":face", nil
	}
	return base, nil
}

func isNonCharacterDramaSubject(base string) bool {
	lower := strings.ToLower(strings.TrimSpace(base))
	if lower == "" {
		return true
	}
	for _, prefix := range []string{"loc-", "loc_", "location-", "location_", "scene-", "scene_", "prop-", "prop_", "shot-", "shot_"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	// Standard drama IDs: L01 (location), P01 (prop), S01/K001 (scene/shot), E1 (episode).
	switch lower[0] {
	case 'l', 'p', 's', 'k', 'e':
		rest := lower[1:]
		if strings.HasPrefix(rest, "-") || strings.HasPrefix(rest, "_") {
			rest = rest[1:]
		}
		if len(rest) > 0 && isAllASCIIStaticDigits(rest) {
			return true
		}
	}
	return false
}

func isAllASCIIStaticDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func applyDramaCharacterLayoutHint(prompt, layout string) (string, error) {
	var hint string
	switch layout {
	case "dual_panel_60_40":
		hint = "60/40 seamless split studio casting sheet on clean light gray backdrop with soft diffused natural lighting: left 60% shoulders-up front portrait locking facial features and hair, right 40% front full-body standing pose locking outfit and proportions, seamless hard stitch with no divider line, matte natural skin and authentic fabric texture"
	case "three_view":
		hint = "Three-view character turnaround sheet (front, side profile, back full-body) on clean studio backdrop with consistent outfit and proportions"
	case "single_portrait":
		hint = "Single front full-body character portrait on clean studio backdrop locking facial features, hairstyle, and outfit"
	case "closeup_face":
		hint = "High-detail front facial close-up portrait locking facial structure, eyes, skin texture, and hairstyle"
	default:
		return "", exitcode.InvalidArg("--character-layout must be one of dual_panel_60_40, three_view, single_portrait, closeup_face")
	}
	if strings.Contains(strings.ToLower(prompt), strings.ToLower(layout)) || strings.Contains(prompt, hint) {
		return prompt, nil
	}
	return prompt + "\n" + hint, nil
}

// summarizeDramaContinuity counts additive #898/#899 continuity metadata across bible and storyboards.
// Returns nil when none of the newer fields are present so legacy servers produce unchanged output.
func summarizeDramaContinuity(project map[string]any, episodes []map[string]any) map[string]any {
	multiViewLocations := 0
	if bible, ok := project["bible"].(map[string]any); ok {
		if locs, ok := bible["locations"].([]any); ok {
			for _, raw := range locs {
				loc, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if hasNonEmptyID(loc["multiViewImageAssetId"]) {
					multiViewLocations++
				}
			}
		}
	}

	spatialBibleCount := 0
	cutBridgeShotCount := 0
	preferredSceneViewShots := 0
	for _, ep := range episodes {
		board, ok := ep["storyboard"].(map[string]any)
		if !ok {
			continue
		}
		if bibles, ok := board["spatialBibles"].([]any); ok {
			spatialBibleCount += len(bibles)
		}
		if shots, ok := board["shots"].([]any); ok {
			for _, raw := range shots {
				shot, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				hasCutBridge := strFromAny(shot["entryState"]) != "" ||
					strFromAny(shot["exitCue"]) != "" ||
					strFromAny(shot["foregroundAnchor"]) != "" ||
					strFromAny(shot["audioBridge"]) != ""
				if hasCutBridge {
					cutBridgeShotCount++
				}
				if strFromAny(shot["preferredSceneView"]) != "" {
					preferredSceneViewShots++
				}
			}
		}
	}

	if multiViewLocations == 0 && spatialBibleCount == 0 && cutBridgeShotCount == 0 && preferredSceneViewShots == 0 {
		return nil
	}
	return map[string]any{
		"spatialBibleCount":       spatialBibleCount,
		"cutBridgeShotCount":      cutBridgeShotCount,
		"preferredSceneViewShots": preferredSceneViewShots,
		"multiViewLocationCount":  multiViewLocations,
	}
}

func hasNonEmptyID(v any) bool {
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val) != ""
	case float64:
		return val > 0
	case int:
		return val > 0
	case int64:
		return val > 0
	default:
		return false
	}
}
