package cli

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func (a *App) newTaskCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "task",
		Short: "List attributed multi-job tasks and reconcile credit billing",
	}
	cmd.AddCommand(a.newTaskListCmd(), a.newTaskBillingCmd())
	return cmd
}

func (a *App) newTaskListCmd() *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List recent attributed tasks (GET /v1/open/tasks)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 1 || limit > 100 {
				return exitcode.InvalidArg("--limit must be between 1 and 100")
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			q.Set("limit", strconv.Itoa(limit))
			var resp api.TaskListResponse
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/open/tasks", nil, &resp, &api.RequestOptions{
				Query: q,
			})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "Maximum tasks to return (1-100)")
	return cmd
}

func (a *App) newTaskBillingCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "billing <taskKey>",
		Short: "Reconcile credit billing for an attributed task (GET /v1/open/tasks/billing)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			taskKey := strings.TrimSpace(args[0])
			if err := validateTaskKey(taskKey); err != nil {
				return err
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp api.TaskBillingResponse
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/open/tasks/billing", nil, &resp, &api.RequestOptions{
				Query: url.Values{"task": {taskKey}},
			})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
}
