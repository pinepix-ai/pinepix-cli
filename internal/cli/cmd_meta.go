package cli

import (
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/schema"
	"github.com/pinepix-ai/pinepix-cli/internal/version"
)

func (a *App) newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print CLI version and build metadata",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.emitSuccess(cmd.CommandPath(), "", "", version.Get())
		},
	}
}

func (a *App) newBriefingCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "briefing",
		Short: "Fetch live Pine Pix briefing: default models, slow-channel discounts, and CLI version hints",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp api.BriefingResponse
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/open/briefing", nil, &resp, &api.RequestOptions{
				SkipAuth: true,
			})
			if err != nil {
				return err
			}
			if r := a.updateResult(); r.Latest != "" {
				resp.RecommendedCLI = r.Latest
				resp.UpgradeHint = upgradeHint(a.Updates.Current, r.Latest)
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
}

func (a *App) newSchemaCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "schema [command...]",
		Short: "Return machine-readable JSON schema for a leaf command or list all documented commands",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return a.emitSuccess(cmd.CommandPath(), "", "", map[string]any{
					"commands": schema.List(),
				})
			}
			s, ok := schema.Lookup(args)
			if !ok {
				return exitcode.InvalidArg("unknown command schema: " + strings.Join(args, " "))
			}
			return a.emitSuccess(cmd.CommandPath(), "", "", s)
		},
	}
}
