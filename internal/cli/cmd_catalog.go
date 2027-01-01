package cli

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func (a *App) newProductCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "product",
		Short: "Manage e-commerce product library items, selling points, and facts (/v1/products)",
	}

	var (
		listKeyword string
		listCursor  string
		listLimit   int
	)
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List products in your library (GET /v1/products)",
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
			if strings.TrimSpace(listKeyword) != "" {
				q.Set("keyword", strings.TrimSpace(listKeyword))
			}
			if strings.TrimSpace(listCursor) != "" {
				q.Set("cursor", strings.TrimSpace(listCursor))
			}
			q.Set("limit", strconv.Itoa(listLimit))
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/products", nil, &resp, &api.RequestOptions{Query: q})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	listCmd.Flags().StringVar(&listKeyword, "keyword", "", "Optional search keyword")
	listCmd.Flags().StringVar(&listCursor, "cursor", "", "Pagination cursor")
	listCmd.Flags().IntVar(&listLimit, "limit", 20, "Maximum products to return")

	getCmd := &cobra.Command{
		Use:   "get <productId>",
		Short: "Fetch details of a product (GET /v1/products/{id})",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/products/"+url.PathEscape(strings.TrimSpace(args[0])), nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	var (
		createName          string
		createCategory      string
		createDescription   string
		createSellingPoints []string
		createImages        []string
		createDraft         bool
		createExtra         string
	)
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Create a product in your library (POST /v1/products)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(createName) == "" {
				return exitcode.InvalidArg("--name is required")
			}
			payload := map[string]any{
				"name": strings.TrimSpace(createName),
			}
			if strings.TrimSpace(createCategory) != "" {
				payload["category"] = strings.TrimSpace(createCategory)
			}
			if strings.TrimSpace(createDescription) != "" {
				payload["description"] = strings.TrimSpace(createDescription)
			}
			if len(createSellingPoints) > 0 {
				payload["sellingPoints"] = createSellingPoints
			}
			if len(createImages) > 0 {
				payload["imageAssetIds"] = createImages
			}
			if cmd.Flags().Changed("draft") {
				payload["draft"] = createDraft
			}
			if err := mergeExtraJSON(payload, createExtra); err != nil {
				return err
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost, "/v1/products", payload, false)
		},
	}
	createCmd.Flags().StringVar(&createName, "name", "", "Product name (required)")
	createCmd.Flags().StringVar(&createCategory, "category", "", "Optional product category")
	createCmd.Flags().StringVar(&createDescription, "description", "", "Optional product description")
	createCmd.Flags().StringSliceVar(&createSellingPoints, "selling-point", nil, "Product selling points (repeatable)")
	createCmd.Flags().StringSliceVar(&createImages, "image", nil, "Staged product image asset IDs (imageAssetIds, repeatable)")
	createCmd.Flags().BoolVar(&createDraft, "draft", false, "Save as draft")
	createCmd.Flags().StringVar(&createExtra, "extra", "", "Additional JSON fields for CreateProductRequest")

	var (
		spProductID string
		spName      string
		spImages    []string
		spNoWait    bool
		spTimeout   time.Duration
		spInterval  time.Duration
	)
	sellingPointsCmd := &cobra.Command{
		Use:   "selling-points",
		Short: "Generate AI selling points via POST /v1/products/selling-points/generate-jobs (polls /v1/ai-tasks/{id})",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(spProductID) == "" && strings.TrimSpace(spName) == "" && len(spImages) == 0 {
				return exitcode.InvalidArg("at least one of --product-id, --name, or --image is required")
			}
			payload := map[string]any{}
			if strings.TrimSpace(spProductID) != "" {
				payload["productId"] = strings.TrimSpace(spProductID)
			}
			if strings.TrimSpace(spName) != "" {
				payload["name"] = strings.TrimSpace(spName)
			}
			if len(spImages) > 0 {
				payload["imageAssetIds"] = spImages
			}
			return a.submitAsyncAiTask(cmd.Context(), cmd.CommandPath(), "/v1/products/selling-points/generate-jobs", payload, spNoWait, spInterval, spTimeout, false)
		},
	}
	sellingPointsCmd.Flags().StringVar(&spProductID, "product-id", "", "Optional existing product ID")
	sellingPointsCmd.Flags().StringVar(&spName, "name", "", "Optional product name")
	sellingPointsCmd.Flags().StringSliceVar(&spImages, "image", nil, "Staged product image asset IDs (imageAssetIds)")
	sellingPointsCmd.Flags().BoolVar(&spNoWait, "no-wait", false, "Return immediately with AsyncAiTask ID")
	sellingPointsCmd.Flags().DurationVar(&spTimeout, "timeout", 5*time.Minute, "Maximum wait duration")
	sellingPointsCmd.Flags().DurationVar(&spInterval, "interval", 3*time.Second, "Polling interval")

	var (
		bfNoWait   bool
		bfTimeout  time.Duration
		bfInterval time.Duration
	)
	buildFactsCmd := &cobra.Command{
		Use:   "build-facts <productId>",
		Short: "Extract structured product facts via POST /v1/products/{id}/build-facts-jobs (polls /v1/ai-tasks/{id})",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.submitAsyncAiTask(
				cmd.Context(),
				cmd.CommandPath(),
				"/v1/products/"+url.PathEscape(strings.TrimSpace(args[0]))+"/build-facts-jobs",
				nil,
				bfNoWait,
				bfInterval,
				bfTimeout,
				false,
			)
		},
	}
	buildFactsCmd.Flags().BoolVar(&bfNoWait, "no-wait", false, "Return immediately with AsyncAiTask ID")
	buildFactsCmd.Flags().DurationVar(&bfTimeout, "timeout", 5*time.Minute, "Maximum wait duration")
	buildFactsCmd.Flags().DurationVar(&bfInterval, "interval", 3*time.Second, "Polling interval")

	var (
		cfFactsRaw    string
		cfUnknownsRaw string
	)
	confirmFactsCmd := &cobra.Command{
		Use:   "confirm-facts <productId>",
		Short: "Confirm structured product facts via POST /v1/products/{id}/confirm-facts",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(cfFactsRaw) == "" && strings.TrimSpace(cfUnknownsRaw) == "" {
				return exitcode.InvalidArg("--facts or --unknowns JSON is required")
			}
			payload := map[string]any{}
			if strings.TrimSpace(cfFactsRaw) != "" {
				facts, err := parseJSONMapOrDefault(cfFactsRaw, nil)
				if err != nil {
					return err
				}
				payload["facts"] = facts
			}
			if strings.TrimSpace(cfUnknownsRaw) != "" {
				var unknowns []any
				if err := json.Unmarshal([]byte(cfUnknownsRaw), &unknowns); err != nil {
					return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "--unknowns must be a valid JSON array", err)
				}
				payload["unknowns"] = unknowns
			}
			return a.submitIdempotentAction(
				cmd.Context(),
				cmd.CommandPath(),
				http.MethodPost,
				"/v1/products/"+url.PathEscape(strings.TrimSpace(args[0]))+"/confirm-facts",
				payload,
				false,
			)
		},
	}
	confirmFactsCmd.Flags().StringVar(&cfFactsRaw, "facts", "", "ProductFacts JSON object")
	confirmFactsCmd.Flags().StringVar(&cfUnknownsRaw, "unknowns", "", "Optional ProductUnknown JSON array")

	cmd.AddCommand(listCmd, getCmd, createCmd, sellingPointsCmd, buildFactsCmd, confirmFactsCmd)
	return cmd
}

func (a *App) newCharacterCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "character",
		Short: "Browse and manage digital characters and character voices (/v1/characters)",
	}

	var (
		listStatus string
		listCursor string
		listLimit  int
	)
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List characters in your library (GET /v1/characters)",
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
			if strings.TrimSpace(listStatus) != "" {
				q.Set("status", strings.ToUpper(strings.TrimSpace(listStatus)))
			}
			if strings.TrimSpace(listCursor) != "" {
				q.Set("cursor", strings.TrimSpace(listCursor))
			}
			q.Set("limit", strconv.Itoa(listLimit))
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/characters", nil, &resp, &api.RequestOptions{Query: q})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	listCmd.Flags().StringVar(&listStatus, "status", "", "Optional CharacterStatus filter")
	listCmd.Flags().StringVar(&listCursor, "cursor", "", "Pagination cursor")
	listCmd.Flags().IntVar(&listLimit, "limit", 20, "Maximum characters to return")

	getCmd := &cobra.Command{
		Use:   "get <characterId>",
		Short: "Fetch details of a character (GET /v1/characters/{id})",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/characters/"+url.PathEscape(strings.TrimSpace(args[0])), nil, &resp, nil)
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}

	var (
		createName      string
		createVoiceID   string
		createMainAsset string
		createAuxAssets []string
		createExtra     string
	)
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "Create a character in your library (POST /v1/characters)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(createName) == "" {
				return exitcode.InvalidArg("--name is required")
			}
			payload := map[string]any{
				"name": strings.TrimSpace(createName),
			}
			if strings.TrimSpace(createVoiceID) != "" {
				payload["voiceId"] = strings.TrimSpace(createVoiceID)
			}
			if strings.TrimSpace(createMainAsset) != "" {
				payload["mainAssetId"] = strings.TrimSpace(createMainAsset)
			}
			if len(createAuxAssets) > 0 {
				payload["auxiliaryAssetIds"] = createAuxAssets
			}
			if err := mergeExtraJSON(payload, createExtra); err != nil {
				return err
			}
			return a.submitIdempotentAction(cmd.Context(), cmd.CommandPath(), http.MethodPost, "/v1/characters", payload, false)
		},
	}
	createCmd.Flags().StringVar(&createName, "name", "", "Character name (required, max 30 chars)")
	createCmd.Flags().StringVar(&createVoiceID, "voice-id", "", "Optional character voice ID from `pinepix character voices`")
	createCmd.Flags().StringVar(&createMainAsset, "main-asset", "", "Optional main portrait asset ID (mainAssetId)")
	createCmd.Flags().StringSliceVar(&createAuxAssets, "aux-asset", nil, "Optional auxiliary portrait asset IDs (up to 4)")
	createCmd.Flags().StringVar(&createExtra, "extra", "", "Additional JSON fields for CreateCharacterRequest")

	var (
		voiceLang   string
		voiceGender string
		voiceTag    string
	)
	voicesCmd := &cobra.Command{
		Use:   "voices",
		Short: "List character voice catalog (GET /v1/characters/voices)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			q := url.Values{}
			if strings.TrimSpace(voiceLang) != "" {
				q.Set("lang", strings.TrimSpace(voiceLang))
			}
			if strings.TrimSpace(voiceGender) != "" {
				q.Set("gender", strings.TrimSpace(voiceGender))
			}
			if strings.TrimSpace(voiceTag) != "" {
				q.Set("tag", strings.TrimSpace(voiceTag))
			}
			var resp any
			meta, err := client.DoJSON(cmd.Context(), http.MethodGet, "/v1/characters/voices", nil, &resp, &api.RequestOptions{Query: q})
			if err != nil {
				return err
			}
			return a.emitSuccess(cmd.CommandPath(), profile, meta.RequestID, resp)
		},
	}
	voicesCmd.Flags().StringVar(&voiceLang, "lang", "", "Optional language filter")
	voicesCmd.Flags().StringVar(&voiceGender, "gender", "", "Optional gender filter")
	voicesCmd.Flags().StringVar(&voiceTag, "tag", "", "Optional voice tag filter")

	cmd.AddCommand(listCmd, getCmd, createCmd, voicesCmd)
	return cmd
}
