package cli

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
)

func (a *App) newSpaceCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "space",
		Short: "Inspect team workspace info, shared folders, and shared team assets",
	}

	infoCmd := &cobra.Command{
		Use:   "info",
		Short: "Fetch active team workspace info and member quota summary (GET /v1/team)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/team", nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	foldersCmd := &cobra.Command{
		Use:   "folders",
		Short: "List shared folders in the team workspace (GET /v1/team/folders)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/team/folders", nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	var (
		folderID string
		cursor   string
		limit    int
	)
	assetsCmd := &cobra.Command{
		Use:   "assets",
		Short: "List shared assets in the team workspace (GET /v1/team/assets)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := validateLimit(limit, 1, 0); err != nil {
				return err
			}
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if strings.TrimSpace(folderID) != "" {
				q.Set("folderId", strings.TrimSpace(folderID))
			}
			if strings.TrimSpace(cursor) != "" {
				q.Set("cursor", strings.TrimSpace(cursor))
			}
			q.Set("limit", strconv.Itoa(limit))
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/team/assets", nil, &resp, &api.RequestOptions{Query: q})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	assetsCmd.Flags().StringVar(&folderID, "folder-id", "", "Filter by team folder ID")
	assetsCmd.Flags().StringVar(&cursor, "cursor", "", "Pagination cursor")
	assetsCmd.Flags().IntVar(&limit, "limit", 20, "Maximum shared assets to return")

	cmd.AddCommand(infoCmd, foldersCmd, assetsCmd)
	return cmd
}
