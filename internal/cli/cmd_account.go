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

func (a *App) newCreditsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "credits",
		Short: "Inspect personal or team credits balance and ledger",
	}

	var details bool
	summaryCmd := &cobra.Command{
		Use:   "summary",
		Short: "Show available credits, daily limit usage, and recharge guidance",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if details {
				q.Set("details", "true")
			}
			var resp api.CreditSummary
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/credits", nil, &resp, &api.RequestOptions{
				Query: q,
			})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	summaryCmd.Flags().BoolVar(&details, "details", false, "Include detailed credit bucket breakdown")

	var (
		scope     string
		direction string
		limit     int
		cursor    string
	)
	ledgerCmd := &cobra.Command{
		Use:   "ledger",
		Short: "List recent credit consumption and recharge records",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			apiScope, err := normalizeLedgerScope(scope)
			if err != nil {
				return err
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if apiScope != "" {
				q.Set("scope", apiScope)
			}
			if dir := strings.ToUpper(strings.TrimSpace(direction)); dir != "" {
				q.Set("direction", dir)
			}
			if limit > 0 {
				q.Set("limit", strconv.Itoa(limit))
			}
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/credits/ledger", nil, &resp, &api.RequestOptions{
				Query: q,
			})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	ledgerCmd.Flags().StringVar(&scope, "scope", "self", "Ledger scope: self | team (maps to USER | TEAM)")
	ledgerCmd.Flags().StringVar(&direction, "direction", "", "Filter by ledger direction")
	ledgerCmd.Flags().IntVar(&limit, "limit", 20, "Maximum records to return")
	ledgerCmd.Flags().StringVar(&cursor, "cursor", "", "Pagination cursor")

	cmd.AddCommand(summaryCmd, ledgerCmd)
	return cmd
}

func (a *App) newModelCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "model",
		Short: "Discover live PinePix models and machine-readable parameter schemas",
	}

	var modelType string
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List available models from /v1/open/capabilities",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if modelType != "" {
				q.Set("type", modelType)
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/open/capabilities", nil, &resp, &api.RequestOptions{
				Query:    q,
				SkipAuth: true,
			})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	listCmd.Flags().StringVar(&modelType, "type", "", "Filter by capability type: image | video | audio")

	skillCmd := &cobra.Command{
		Use:   "skill <model-key>",
		Short: "Fetch the latest schema and usage guidance for a specific model key",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			q.Set("model", args[0])
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/open/capabilities", nil, &resp, &api.RequestOptions{
				Query:    q,
				SkipAuth: true,
			})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	cmd.AddCommand(listCmd, skillCmd)
	return cmd
}

func normalizeLedgerScope(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", nil
	case "self", "user":
		return "USER", nil
	case "team":
		return "TEAM", nil
	default:
		return "", exitcode.InvalidArg("--scope must be self or team")
	}
}
