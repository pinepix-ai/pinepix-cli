package cli

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func (a *App) newAiTaskCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ai-task",
		Short: "Inspect and watch lightweight async AI tasks (/v1/ai-tasks/{id})",
	}

	getCmd := &cobra.Command{
		Use:   "get <taskId>",
		Short: "Fetch current status and result of an async AI task (e.g. from pdp plan/generate or product AI jobs)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			taskID := strings.TrimSpace(args[0])
			if taskID == "" {
				return exitcode.InvalidArg("taskId is required")
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var task api.AsyncAiTask
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/ai-tasks/"+url.PathEscape(taskID), nil, &task, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, task)
		},
	}

	var (
		interval time.Duration
		timeout  time.Duration
	)
	watchCmd := &cobra.Command{
		Use:   "watch <taskId>",
		Short: "Poll an async AI task until terminal status or timeout (exit 20)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			taskID := strings.TrimSpace(args[0])
			if taskID == "" {
				return exitcode.InvalidArg("taskId is required")
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			task, meta, err := a.watchAsyncAiTask(cmd.Context(), client, taskID, interval, timeout)
			if err != nil {
				return err
			}
			reqID := ""
			if meta != nil {
				reqID = meta.RequestID
			}
			if err := taskFailure(task, map[string]any{"task": task}, reqID); err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, reqID, task)
		},
	}
	watchCmd.Flags().DurationVar(&interval, "interval", 3*time.Second, "Polling interval")
	watchCmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Maximum wait duration before exiting with code 20")

	cmd.AddCommand(getCmd, watchCmd)
	return cmd
}
