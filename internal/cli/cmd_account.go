package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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

	summaryCmd := &cobra.Command{
		Use:   "summary",
		Short: "Show available credits, daily limit usage, and recharge guidance",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp api.CreditSummary
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/credits", nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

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
		Short: "Discover live Pine Pix models and machine-readable parameter schemas",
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

	var skillOut string
	skillCmd := &cobra.Command{
		Use:   "skill <model-key>",
		Short: "Fetch the latest schema and render a dynamic Markdown skill guide for a specific model key",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			modelKey := strings.TrimSpace(args[0])
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			q.Set("model", modelKey)
			var resp map[string]any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/open/capabilities", nil, &resp, &api.RequestOptions{
				Query:    q,
				SkipAuth: true,
			})
			if err != nil {
				return err
			}
			md := renderModelSkillMarkdown(modelKey, resp)
			outPath := strings.TrimSpace(skillOut)
			if outPath != "" {
				if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
					return exitcode.Wrap(exitcode.GeneralError, "DIR_CREATE_ERROR", "failed creating directory for model skill", err)
				}
				if err := os.WriteFile(outPath, []byte(md), 0o644); err != nil {
					return exitcode.Wrap(exitcode.GeneralError, "FILE_WRITE_ERROR", "failed writing model skill file", err)
				}
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, map[string]any{
				"model":        modelKey,
				"writtenPath":  outPath,
				"markdown":     md,
				"capabilities": resp,
			})
		},
	}
	skillCmd.Flags().StringVar(&skillOut, "out", "", "Optional output path to save the rendered Markdown model skill document")

	cmd.AddCommand(listCmd, skillCmd)
	return cmd
}

func renderModelSkillMarkdown(modelKey string, resp map[string]any) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("# Pine Pix Model Guide: `%s`\n\n", modelKey))
	b.WriteString("Generated dynamically from `GET /v1/open/capabilities`.\n\n")
	if models, ok := resp["models"].([]any); ok && len(models) > 0 {
		if m, ok := models[0].(map[string]any); ok {
			if name := resolveModelDisplayName(m); name != "" {
				b.WriteString(fmt.Sprintf("- **Name**: %s\n", name))
			}
			if modality, _ := m["modality"].(string); modality != "" {
				b.WriteString(fmt.Sprintf("- **Modality**: `%s`\n", modality))
			}
			if caps, ok := m["capabilities"].([]any); ok && len(caps) > 0 {
				var capStrs []string
				for _, c := range caps {
					if s, ok := c.(string); ok {
						capStrs = append(capStrs, "`"+s+"`")
					}
				}
				if len(capStrs) > 0 {
					b.WriteString("- **Capabilities**: " + strings.Join(capStrs, ", ") + "\n")
				}
			}
			b.WriteString("\n## Example Invocation\n\n```bash\n")
			modality, _ := m["modality"].(string)
			switch strings.ToUpper(modality) {
			case "VIDEO":
				b.WriteString(fmt.Sprintf("pinepix estimate --type video --model %s --duration 5 --output json\n", modelKey))
				b.WriteString(fmt.Sprintf("pinepix video run --model %s --prompt \"...\" --duration 5 --no-wait --output json\n", modelKey))
			default:
				b.WriteString(fmt.Sprintf("pinepix estimate --type image --model %s --resolution 1K --output json\n", modelKey))
				b.WriteString(fmt.Sprintf("pinepix image run --model %s --prompt \"...\" --resolution 1K --out ./out.png --output json\n", modelKey))
			}
			b.WriteString("```\n")
		}
	}
	rawJSON, _ := json.MarshalIndent(resp, "", "  ")
	b.WriteString("\n## Live Specification\n\n```json\n")
	b.Write(rawJSON)
	b.WriteString("\n```\n")
	return b.String()
}

func resolveModelDisplayName(m map[string]any) string {
	if display, ok := m["display"].(map[string]any); ok {
		if name, _ := display["name"].(string); strings.TrimSpace(name) != "" {
			return strings.TrimSpace(name)
		}
		if label, _ := display["label"].(string); strings.TrimSpace(label) != "" {
			return strings.TrimSpace(label)
		}
	}
	if name, _ := m["name"].(string); strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	if label, _ := m["label"].(string); strings.TrimSpace(label) != "" {
		return strings.TrimSpace(label)
	}
	return ""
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
