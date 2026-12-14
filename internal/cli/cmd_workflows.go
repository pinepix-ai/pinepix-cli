package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func (a *App) newRemakeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remake",
		Short: "PinePix viral-video remake workflows (managed / manual)",
	}

	var (
		refVideo      string
		productImages []string
		mode          string
		brief         string
		noWait        bool
		timeout       time.Duration
		interval      time.Duration
	)
	runCmd := &cobra.Command{
		Use:   "run",
		Short: "Submit a viral-video remake job using staged reference video and product images",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(refVideo) == "" || len(productImages) == 0 {
				return exitcode.InvalidArg("--ref-video and at least one --product-image are required")
			}
			if mode != "managed" && mode != "manual" {
				return exitcode.InvalidArg("--mode must be managed or manual")
			}
			payload := map[string]any{
				"referenceVideo": refVideo,
				"productImages":  productImages,
				"mode":           mode,
			}
			if brief != "" {
				payload["brief"] = brief
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/remakes", payload, noWait, interval, timeout)
		},
	}
	runCmd.Flags().StringVar(&refVideo, "ref-video", "", "Staged reference video ID or URL")
	runCmd.Flags().StringSliceVar(&productImages, "product-image", nil, "Staged product image IDs or URLs")
	runCmd.Flags().StringVar(&mode, "mode", "managed", "Remake mode: managed | manual")
	runCmd.Flags().StringVar(&brief, "brief", "", "Optional creative brief")
	runCmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	runCmd.Flags().DurationVar(&timeout, "timeout", 15*time.Minute, "Maximum wait duration")
	runCmd.Flags().DurationVar(&interval, "interval", 5*time.Second, "Polling interval")

	statusCmd := &cobra.Command{
		Use:   "status <remakeId>",
		Short: "Inspect status of a remake workflow",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/remakes/"+url.PathEscape(args[0]), nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	cmd.AddCommand(runCmd, statusCmd)
	return cmd
}

func (a *App) newTranslateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "translate",
		Short: "Multi-speaker video translation and lip-sync workflows",
	}

	var (
		video      string
		targetLang string
		lipSync    bool
		noWait     bool
		timeout    time.Duration
		interval   time.Duration
	)
	runCmd := &cobra.Command{
		Use:   "run",
		Short: "Submit a multi-speaker video translation job",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(video) == "" || strings.TrimSpace(targetLang) == "" {
				return exitcode.InvalidArg("--video and --target-lang are required")
			}
			payload := map[string]any{
				"video":          video,
				"targetLanguage": targetLang,
				"lipSync":        lipSync,
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/video-translations", payload, noWait, interval, timeout)
		},
	}
	runCmd.Flags().StringVar(&video, "video", "", "Staged source video ID or URL")
	runCmd.Flags().StringVar(&targetLang, "target-lang", "", "Target language code (e.g. en, es, ja)")
	runCmd.Flags().BoolVar(&lipSync, "lip-sync", true, "Enable lip-sync alignment")
	runCmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	runCmd.Flags().DurationVar(&timeout, "timeout", 15*time.Minute, "Maximum wait duration")
	runCmd.Flags().DurationVar(&interval, "interval", 5*time.Second, "Polling interval")

	statusCmd := &cobra.Command{
		Use:   "status <translationId>",
		Short: "Inspect status of a video translation job",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/video-translations/"+url.PathEscape(args[0]), nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	cmd.AddCommand(runCmd, statusCmd)
	return cmd
}

func (a *App) newPDPCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pdp",
		Short: "E-commerce product detail page (PDP) planning and batch generation",
	}

	var (
		productImages []string
		brief         string
		noWait        bool
		timeout       time.Duration
		interval      time.Duration
	)
	planCmd := &cobra.Command{
		Use:   "plan",
		Short: "Create a structured e-commerce PDP plan",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if len(productImages) == 0 || strings.TrimSpace(brief) == "" {
				return exitcode.InvalidArg("--product-image and --brief are required")
			}
			payload := map[string]any{
				"productImages": productImages,
				"brief":         brief,
			}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/product-plans", payload, noWait, interval, timeout)
		},
	}
	planCmd.Flags().StringSliceVar(&productImages, "product-image", nil, "Staged product image IDs or URLs")
	planCmd.Flags().StringVar(&brief, "brief", "", "Product selling points and target market")
	planCmd.Flags().BoolVar(&noWait, "no-wait", false, "Return immediately with jobId")
	planCmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "Maximum wait duration")
	planCmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")

	var (
		planID      string
		genNoWait   bool
		genTimeout  time.Duration
		genInterval time.Duration
	)
	genCmd := &cobra.Command{
		Use:   "generate",
		Short: "Generate PDP visual assets from an approved product plan",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(planID) == "" {
				return exitcode.InvalidArg("--plan-id is required")
			}
			payload := map[string]any{"planId": planID}
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/product-plans/"+url.PathEscape(planID)+"/generate", payload, genNoWait, genInterval, genTimeout)
		},
	}
	genCmd.Flags().StringVar(&planID, "plan-id", "", "Product plan ID")
	genCmd.Flags().BoolVar(&genNoWait, "no-wait", false, "Return immediately with jobId")
	genCmd.Flags().DurationVar(&genTimeout, "timeout", 10*time.Minute, "Maximum wait duration")
	genCmd.Flags().DurationVar(&genInterval, "interval", 3*time.Second, "Polling interval")

	cmd.AddCommand(planCmd, genCmd)
	return cmd
}

func (a *App) newCanvasCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "canvas",
		Short: "Inspect and sync PinePix FlowCanvas projects",
	}

	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List FlowCanvas projects",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/canvas-projects", nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	var name string
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new FlowCanvas project",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(name) == "" {
				return exitcode.InvalidArg("--name is required")
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodPost, "/v1/canvas-projects", map[string]any{"name": name}, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	createCmd.Flags().StringVar(&name, "name", "", "Canvas project name")

	getCmd := &cobra.Command{
		Use:   "get <projectId>",
		Short: "Get FlowCanvas project details",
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

	syncCmd := &cobra.Command{
		Use:   "sync <projectId>",
		Short: "Fetch latest canvas snapshot for local inspection",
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

	cmd.AddCommand(listCmd, createCmd, getCmd, syncCmd)
	return cmd
}

func (a *App) newDramaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "drama",
		Short: "Manage local Markdown drama workspaces and sync with PinePix drama projects",
	}

	var (
		dir   string
		title string
	)
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a local Markdown source-of-truth directory for a drama project",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(dir) == "" || strings.TrimSpace(title) == "" {
				return exitcode.InvalidArg("--dir and --title are required")
			}
			subdirs := []string{"story", "cast", "shots", "out", "old"}
			for _, sub := range subdirs {
				if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
					return exitcode.Wrap(exitcode.GeneralError, "DIR_CREATE_ERROR", "failed creating drama workspace directory", err)
				}
			}

			readmePath := filepath.Join(dir, "README.md")
			readmeContent := fmt.Sprintf("# %s\n\nPinePix local drama workspace (Markdown source of truth).\n\n- `story/`: episodes and scripts\n- `cast/`: character sheets and visual consistency notes\n- `shots/`: per-episode shot lists and prompts\n- `out/`: rendered media outputs\n- `old/`: archived previous renders (never overwritten)\n", title)
			if err := os.WriteFile(readmePath, []byte(readmeContent), 0o644); err != nil {
				return exitcode.Wrap(exitcode.GeneralError, "FILE_WRITE_ERROR", "failed writing drama README.md", err)
			}

			return a.emitSuccess(cmd.CommandPath(), "", "", map[string]any{
				"initialized": true,
				"dir":         dir,
				"title":       title,
				"directories": subdirs,
				"readmePath":  readmePath,
			})
		},
	}
	initCmd.Flags().StringVar(&dir, "dir", "", "Target local workspace directory")
	initCmd.Flags().StringVar(&title, "title", "", "Drama project title")

	pushCmd := &cobra.Command{
		Use:   "push <projectId>",
		Short: "Push local Markdown drama updates to PinePix (Phase 2 backend endpoint)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return exitcode.New(exitcode.GeneralError, "PHASE2_PENDING", "drama push sync requires Phase 2 backend endpoint for project "+args[0])
		},
	}
	diffCmd := &cobra.Command{
		Use:   "diff <projectId>",
		Short: "Diff local Markdown drama files against remote PinePix project (Phase 2)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return exitcode.New(exitcode.GeneralError, "PHASE2_PENDING", "drama diff requires Phase 2 backend endpoint for project "+args[0])
		},
	}
	shotsCmd := &cobra.Command{
		Use:   "shots <projectId>",
		Short: "Fetch drama shot manifest from PinePix",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/drama/"+url.PathEscape(args[0])+"/shots", nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	composeCmd := &cobra.Command{
		Use:   "compose <projectId>",
		Short: "Trigger drama episode composition on PinePix",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.submitBillableJob(cmd.Context(), cmd.CommandPath(), "/v1/drama/"+url.PathEscape(args[0])+"/compose", map[string]any{}, true, 5*time.Second, 15*time.Minute)
		},
	}

	cmd.AddCommand(initCmd, pushCmd, diffCmd, shotsCmd, composeCmd)
	return cmd
}
