package cli

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

// applyDefaultModel fills payload["model"] from the server briefing, because the generation endpoints reject
// requests without a model. An explicit model (flag or --extra) is left untouched and needs no extra request.
func (a *App) applyDefaultModel(ctx context.Context, client *api.Client, payload map[string]any, modality string) error {
	if hasModel(payload) {
		return nil
	}
	if client == nil {
		var err error
		client, _, err = a.newAPIClient()
		if err != nil {
			return err
		}
	}
	var briefing api.BriefingResponse
	if _, err := client.DoJSON(ctx, http.MethodGet, "/v1/open/briefing", nil, &briefing, &api.RequestOptions{
		SkipAuth: true,
	}); err != nil {
		return err
	}
	code := strings.TrimSpace(briefing.DefaultModels[modality])
	if code == "" {
		return noDefaultModel(modality, "the server has no default "+modality+" model")
	}
	payload["model"] = code
	return nil
}

// applyDefaultEditModel picks the first image model able to run this edit: the briefing default may lack mask
// support or accept fewer reference images than requested.
func (a *App) applyDefaultEditModel(ctx context.Context, client *api.Client, payload map[string]any) error {
	if hasModel(payload) {
		return nil
	}
	if client == nil {
		var err error
		client, _, err = a.newAPIClient()
		if err != nil {
			return err
		}
	}
	var caps api.CapabilitiesResponse
	if _, err := client.DoJSON(ctx, http.MethodGet, "/v1/open/capabilities", nil, &caps, &api.RequestOptions{
		Query:    url.Values{"type": {"image"}},
		SkipAuth: true,
	}); err != nil {
		return err
	}
	_, needsMask := payload["maskAssetId"]
	images := 1
	switch refs := payload["referenceAssetIds"].(type) {
	case []string:
		images += len(refs)
	case []any: // supplied through --extra
		images += len(refs)
	}
	for _, m := range caps.Models {
		supported := m.Limits.MaxReferenceImages >= images
		if needsMask {
			supported = supported && m.Limits.MaskEdit
		}
		if m.Code == "" || !supported {
			continue
		}
		payload["model"] = m.Code
		return nil
	}
	return noDefaultModel("image", "no available image model supports this edit")
}

func hasModel(payload map[string]any) bool {
	model, ok := payload["model"].(string)
	return ok && strings.TrimSpace(model) != ""
}

func noDefaultModel(modality, reason string) error {
	return exitcode.New(exitcode.InvalidArgs, "MODEL_REQUIRED",
		reason+"; pass --model with a key from `pinepix model list --type "+modality+"`")
}
