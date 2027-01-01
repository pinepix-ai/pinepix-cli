package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pinepix-ai/pinepix-cli/internal/api"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

const (
	maxCanvasDraftInputBytes = 4 << 20 // 4 MiB guard aligned with server CanvasProjectService
	maxCanvasDocBytes        = 4 << 20 // 4 MiB serialized doc guard aligned with server CanvasProjectService
	maxCanvasNodes           = 2000    // aligned with server CanvasProjectService.MAX_NODES
	maxCanvasEdges           = 4000    // aligned with server CanvasProjectService.MAX_EDGES
	maxCanvasAssetRefs       = 500     // aligned with server CanvasProjectService.MAX_ASSET_REFS
	maxCanvasDraftAttempts   = 4       // initial CAS attempt + up to 3 conflict retries
	canvasDraftBaseBackoff   = 100 * time.Millisecond

	canvasNodeWidthGenerate = 400.0
	canvasNodeHeightGen     = 514.0
	canvasNodeWidthText     = 260.0
	canvasNodeHeightText    = 176.0
	canvasNodeWidthMedia    = 240.0
	canvasNodeHeightMedia   = 249.0
	canvasNodeWidthDefault  = 280.0
	canvasNodeHeightDefault = 240.0
	canvasGroupDefaultW     = 520.0
	canvasGroupDefaultH     = 360.0

	canvasDraftMarginRight   = 160.0
	canvasDraftDefaultStartX = 120.0
	canvasDraftDefaultStartY = 120.0
	canvasDraftRefGapY       = 48.0
	canvasDraftRefColGapX    = 120.0
	canvasDraftGridGapX      = 60.0
	canvasDraftGridGapY      = 60.0
	canvasDraftGroupGapY     = 80.0
	canvasDraftMaxGridCols   = 3

	canvasGroupPaddingX      = 28.0
	canvasGroupPaddingTop    = 48.0
	canvasGroupPaddingBottom = 28.0
)

type canvasDraftInput struct {
	Groups []canvasDraftGroup `json:"groups,omitempty"`
	Nodes  []canvasDraftNode  `json:"nodes,omitempty"`
}

type canvasDraftGroup struct {
	ClientID string            `json:"client_id"`
	Title    string            `json:"title,omitempty"`
	Nodes    []canvasDraftNode `json:"nodes"`
}

type canvasDraftNode struct {
	ClientID        string   `json:"client_id"`
	Type            string   `json:"type"`
	Title           string   `json:"title,omitempty"`
	Prompt          string   `json:"prompt,omitempty"`
	Text            string   `json:"text,omitempty"`
	Model           string   `json:"model,omitempty"`
	AspectRatio     string   `json:"aspect_ratio,omitempty"`
	Resolution      string   `json:"resolution,omitempty"`
	DurationSeconds int      `json:"duration_seconds,omitempty"`
	References      []string `json:"references,omitempty"`
}

type canvasDraftNodeMapping struct {
	ClientID string `json:"client_id"`
	NodeID   string `json:"node_id"`
}

type canvasDraftGroupMapping struct {
	ClientID string `json:"client_id"`
	GroupID  string `json:"group_id"`
}

var (
	canvasDraftIDSanitizer = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
	enImageMentionPattern  = regexp.MustCompile(`(?i)@Image\s*\d+`)
)

func (a *App) newCanvasDraftCmd() *cobra.Command {
	var inputPath string
	cmd := &cobra.Command{
		Use:   "draft <projectId>",
		Short: "Lay out storyboard draft nodes on a FlowCanvas at zero credits with idempotency and CAS retry",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			projectID := strings.TrimSpace(args[0])
			if projectID == "" {
				return exitcode.InvalidArg("projectId is required")
			}
			draft, err := a.readCanvasDraftInput(inputPath)
			if err != nil {
				return err
			}
			if err := normalizeAndValidateCanvasDraft(draft); err != nil {
				return err
			}
			inputHash, err := canvasDraftInputHash(draft)
			if err != nil {
				return err
			}

			client, profile, err := a.newAPIClient()
			if err != nil {
				return err
			}
			idemKey := resolveCanvasDraftIdempotencyKey(a.flags.IdempotencyKey, projectID, inputHash)
			endpoint := "/v1/canvas-projects/" + url.PathEscape(projectID)

			var lastConflictErr error
			for attempt := 0; attempt < maxCanvasDraftAttempts; attempt++ {
				var project map[string]any
				getMeta, err := client.DoJSON(cmd.Context(), http.MethodGet, endpoint, nil, &project, nil)
				if err != nil {
					return withCanvasDraftErrorDetails(err, idemKey, nil, false)
				}
				currentVersion, ok := intFromJSONValue(project["version"])
				if !ok {
					return withCanvasDraftErrorDetails(
						exitcode.New(exitcode.GeneralError, "CANVAS_VERSION_MISSING", "server returned canvas project without optimistic lock version"),
						idemKey, nil, false,
					)
				}
				doc, err := normalizeCanvasDocMap(project["doc"])
				if err != nil {
					return withCanvasDraftErrorDetails(err, idemKey, nil, false)
				}

				existingNodes, existingGroups, missingClientIDs, found, err := findExistingCanvasDraft(doc, draft, idemKey, inputHash)
				if err != nil {
					return withCanvasDraftErrorDetails(err, idemKey, nil, false)
				}
				if found {
					resp := map[string]any{
						"project_id":      projectID,
						"version":         currentVersion,
						"reused":          true,
						"idempotency_key": idemKey,
						"nodes":           existingNodes,
						"groups":          existingGroups,
						"canvas_url":      resolveCanvasWebURL(client.BaseURL, projectID, project),
					}
					if len(missingClientIDs) > 0 {
						resp["missing_client_ids"] = missingClientIDs
					}
					return a.emitSuccess(cmd.CommandPath(), profile, metaRequestID(getMeta), resp)
				}

				mergedDoc, nodeMaps, groupMaps := mergeCanvasDraftIntoDoc(doc, draft, idemKey, inputHash)
				if err := validateCanvasDocLimits(mergedDoc); err != nil {
					return withCanvasDraftErrorDetails(err, idemKey, nil, false)
				}
				patch := map[string]any{
					"version": currentVersion,
					"doc":     mergedDoc,
				}
				if a.flags.DryRun {
					return a.emitSuccess(cmd.CommandPath(), profile, metaRequestID(getMeta), map[string]any{
						"dry_run":         true,
						"project_id":      projectID,
						"version":         currentVersion,
						"reused":          false,
						"idempotency_key": idemKey,
						"nodes":           nodeMaps,
						"groups":          groupMaps,
						"canvas_url":      resolveCanvasWebURL(client.BaseURL, projectID, project),
						"payload":         patch,
					})
				}

				var updated map[string]any
				patchMeta, err := client.DoJSON(cmd.Context(), http.MethodPatch, endpoint, patch, &updated, nil)
				if err != nil {
					if isCanvasVersionConflict(err, patchMeta) {
						lastConflictErr = err
						if attempt < maxCanvasDraftAttempts-1 {
							backoff := canvasDraftBaseBackoff << attempt
							if sleepErr := a.sleeper().Sleep(cmd.Context(), backoff); sleepErr != nil {
								return withCanvasDraftErrorDetails(
									exitcode.TimeoutError("CANVAS_DRAFT_RETRY_CANCELLED", "canvas draft CAS retry interrupted", nil),
									idemKey, nil, false,
								)
							}
						}
						continue
					}
					return withCanvasDraftErrorDetails(err, idemKey, patchMeta, true)
				}

				finalVersion := currentVersion + 1
				if v, ok := intFromJSONValue(updated["version"]); ok {
					finalVersion = v
				}
				return a.emitSuccess(cmd.CommandPath(), profile, metaRequestID(patchMeta), map[string]any{
					"project_id":      projectID,
					"version":         finalVersion,
					"reused":          false,
					"idempotency_key": idemKey,
					"nodes":           nodeMaps,
					"groups":          groupMaps,
					"canvas_url":      resolveCanvasWebURL(client.BaseURL, projectID, updated),
				})
			}

			return withCanvasDraftErrorDetails(lastConflictErr, idemKey, nil, false)
		},
	}
	cmd.Flags().StringVar(&inputPath, "input", "", "Path to declarative storyboard draft JSON file, or '-' to read from stdin (required)")
	return cmd
}

func (a *App) readCanvasDraftInput(inputPath string) (*canvasDraftInput, error) {
	p := strings.TrimSpace(inputPath)
	if p == "" {
		return nil, exitcode.InvalidArg("--input <path|-> is required")
	}
	var (
		raw []byte
		err error
	)
	if p == "-" {
		reader := a.In
		if reader == nil {
			return nil, exitcode.InvalidArg("stdin is empty for --input -")
		}
		raw, err = io.ReadAll(io.LimitReader(reader, maxCanvasDraftInputBytes+1))
		if err != nil {
			return nil, exitcode.Wrap(exitcode.InvalidArgs, "INPUT_READ_ERROR", "failed reading --input from stdin", err)
		}
	} else {
		f, openErr := os.Open(p)
		if openErr != nil {
			return nil, exitcode.Wrap(exitcode.InvalidArgs, "FILE_NOT_FOUND", fmt.Sprintf("cannot read draft input file %q", p), openErr)
		}
		defer func() { _ = f.Close() }()
		raw, err = io.ReadAll(io.LimitReader(f, maxCanvasDraftInputBytes+1))
		if err != nil {
			return nil, exitcode.Wrap(exitcode.InvalidArgs, "INPUT_READ_ERROR", fmt.Sprintf("cannot read draft input file %q", p), err)
		}
	}
	if len(raw) > maxCanvasDraftInputBytes {
		return nil, exitcode.InvalidArg("draft input exceeds maximum allowed size (4 MiB)")
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, exitcode.InvalidArg("draft input JSON must not be empty")
	}
	if !strings.HasPrefix(trimmed, "{") {
		return nil, exitcode.InvalidArg("draft input must be a JSON object with `groups` and/or `nodes`")
	}
	var draft canvasDraftInput
	if err := json.Unmarshal([]byte(trimmed), &draft); err != nil {
		return nil, exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "draft input is not valid JSON", err)
	}
	return &draft, nil
}

func normalizeAndValidateCanvasDraft(draft *canvasDraftInput) error {
	if draft == nil {
		return exitcode.InvalidArg("draft input is required")
	}
	if len(draft.Groups) == 0 && len(draft.Nodes) == 0 {
		return exitcode.InvalidArg("draft input must contain at least one group or node")
	}

	seenGroupIDs := make(map[string]struct{}, len(draft.Groups))
	seenNodeIDs := make(map[string]struct{})
	seenRefAssets := make(map[string]struct{})
	totalNodes := 0
	totalEdges := 0

	for gi := range draft.Groups {
		g := &draft.Groups[gi]
		g.ClientID = strings.TrimSpace(g.ClientID)
		g.Title = strings.TrimSpace(g.Title)
		if g.ClientID == "" {
			return exitcode.InvalidArg(fmt.Sprintf("groups[%d].client_id is required", gi))
		}
		if _, dup := seenGroupIDs[g.ClientID]; dup {
			return exitcode.InvalidArg(fmt.Sprintf("duplicate group client_id %q", g.ClientID))
		}
		seenGroupIDs[g.ClientID] = struct{}{}
		if g.Title == "" {
			g.Title = g.ClientID
		}
		if len(g.Nodes) == 0 {
			return exitcode.InvalidArg(fmt.Sprintf("groups[%d] (%q) must contain at least one node", gi, g.ClientID))
		}
		for ni := range g.Nodes {
			path := fmt.Sprintf("groups[%d].nodes[%d]", gi, ni)
			if err := validateAndNormalizeDraftNode(&g.Nodes[ni], path, seenNodeIDs); err != nil {
				return err
			}
			totalNodes++
			totalEdges += len(g.Nodes[ni].References)
			for _, ref := range g.Nodes[ni].References {
				seenRefAssets[ref] = struct{}{}
			}
		}
	}

	for ni := range draft.Nodes {
		path := fmt.Sprintf("nodes[%d]", ni)
		if err := validateAndNormalizeDraftNode(&draft.Nodes[ni], path, seenNodeIDs); err != nil {
			return err
		}
		totalNodes++
		totalEdges += len(draft.Nodes[ni].References)
		for _, ref := range draft.Nodes[ni].References {
			seenRefAssets[ref] = struct{}{}
		}
	}

	if totalNodes == 0 {
		return exitcode.InvalidArg("draft input must contain at least one node")
	}
	plannedNodes := len(draft.Groups) + totalNodes + len(seenRefAssets)
	if plannedNodes > maxCanvasNodes {
		return exitcode.InvalidArg(fmt.Sprintf("canvas draft produces %d nodes, exceeding maximum allowed %d", plannedNodes, maxCanvasNodes))
	}
	if totalEdges > maxCanvasEdges {
		return exitcode.InvalidArg(fmt.Sprintf("canvas draft produces %d edges, exceeding maximum allowed %d", totalEdges, maxCanvasEdges))
	}
	if len(seenRefAssets) > maxCanvasAssetRefs {
		return exitcode.InvalidArg(fmt.Sprintf("canvas draft references %d unique assets, exceeding maximum allowed %d", len(seenRefAssets), maxCanvasAssetRefs))
	}
	return nil
}

func validateAndNormalizeDraftNode(node *canvasDraftNode, fieldPath string, seenNodeIDs map[string]struct{}) error {
	node.ClientID = strings.TrimSpace(node.ClientID)
	node.Title = strings.TrimSpace(node.Title)
	node.Prompt = strings.TrimSpace(node.Prompt)
	node.Text = strings.TrimSpace(node.Text)
	node.Model = strings.TrimSpace(node.Model)
	node.AspectRatio = strings.TrimSpace(node.AspectRatio)
	node.Resolution = strings.TrimSpace(node.Resolution)
	node.Type = strings.ToLower(strings.TrimSpace(node.Type))

	if node.ClientID == "" {
		return exitcode.InvalidArg(fieldPath + ".client_id is required")
	}
	if _, dup := seenNodeIDs[node.ClientID]; dup {
		return exitcode.InvalidArg(fmt.Sprintf("duplicate node client_id %q", node.ClientID))
	}
	seenNodeIDs[node.ClientID] = struct{}{}

	switch node.Type {
	case "video":
		if node.Prompt == "" {
			return exitcode.InvalidArg(fieldPath + ".prompt is required for video nodes")
		}
		if node.DurationSeconds == 0 {
			node.DurationSeconds = 5
		} else if node.DurationSeconds < 1 || node.DurationSeconds > 30 {
			return exitcode.InvalidArg(fieldPath + ".duration_seconds must be between 1 and 30")
		}
		if node.AspectRatio == "" {
			node.AspectRatio = "16:9"
		}
		if node.Resolution == "" {
			node.Resolution = "720p"
		}
	case "image":
		if node.Prompt == "" {
			return exitcode.InvalidArg(fieldPath + ".prompt is required for image nodes")
		}
		if node.DurationSeconds < 0 {
			return exitcode.InvalidArg(fieldPath + ".duration_seconds must be >= 0")
		}
		if node.AspectRatio == "" {
			node.AspectRatio = "1:1"
		}
		if node.Resolution == "" {
			node.Resolution = "1K"
		}
	case "text":
		if node.Text == "" {
			node.Text = node.Prompt
		}
		node.Prompt = ""
		if node.Text == "" {
			return exitcode.InvalidArg(fieldPath + ".prompt (or text) is required for text nodes")
		}
	default:
		return exitcode.InvalidArg(fmt.Sprintf("%s.type must be one of video, image, text (got %q)", fieldPath, node.Type))
	}

	cleanedRefs := make([]string, 0, len(node.References))
	for ri, rawRef := range node.References {
		ref := strings.TrimSpace(rawRef)
		if ref == "" {
			return exitcode.InvalidArg(fmt.Sprintf("%s.references[%d] must not be empty", fieldPath, ri))
		}
		id, err := strconv.ParseInt(ref, 10, 64)
		if err != nil || id <= 0 {
			return exitcode.InvalidArg(fmt.Sprintf("%s.references[%d] (%q) must be a positive numeric asset ID", fieldPath, ri, ref))
		}
		cleanedRefs = append(cleanedRefs, strconv.FormatInt(id, 10))
	}
	node.References = cleanedRefs
	return nil
}

func normalizeCanvasDocMap(raw any) (map[string]any, error) {
	doc := make(map[string]any)
	if raw != nil {
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, exitcode.New(exitcode.GeneralError, "CANVAS_DOC_INVALID",
				fmt.Sprintf("refusing to overwrite unexpected canvas doc type %T", raw))
		}
		for k, v := range m {
			doc[k] = v
		}
	}
	if rawNodes, exists := doc["nodes"]; !exists || rawNodes == nil {
		doc["nodes"] = []any{}
	} else if _, ok := rawNodes.([]any); !ok {
		return nil, exitcode.New(exitcode.GeneralError, "CANVAS_DOC_INVALID",
			fmt.Sprintf("refusing to overwrite unexpected canvas doc.nodes type %T", rawNodes))
	}
	if rawEdges, exists := doc["edges"]; !exists || rawEdges == nil {
		doc["edges"] = []any{}
	} else if _, ok := rawEdges.([]any); !ok {
		return nil, exitcode.New(exitcode.GeneralError, "CANVAS_DOC_INVALID",
			fmt.Sprintf("refusing to overwrite unexpected canvas doc.edges type %T", rawEdges))
	}
	return doc, nil
}

func findExistingCanvasDraft(doc map[string]any, draft *canvasDraftInput, idemKey, inputHash string) ([]canvasDraftNodeMapping, []canvasDraftGroupMapping, []string, bool, error) {
	rawNodes, _ := doc["nodes"].([]any)
	foundNodesByClient := make(map[string]string)
	foundGroupsByClient := make(map[string]string)
	extraNodes := make([]canvasDraftNodeMapping, 0)
	extraGroups := make([]canvasDraftGroupMapping, 0)
	matchedAny := false

	for _, item := range rawNodes {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		data, _ := m["data"].(map[string]any)
		if data == nil {
			continue
		}
		if strFromAny(data["draftKey"]) != idemKey {
			continue
		}
		if existingHash := strFromAny(data["draftHash"]); existingHash != "" && inputHash != "" && existingHash != inputHash {
			return nil, nil, nil, false, exitcode.WithDetails(
				exitcode.InvalidArgs,
				"IDEMPOTENCY_KEY_REUSED",
				fmt.Sprintf("idempotency key %q was already used with a different draft input; use a new --idempotency-key or pass the original input", idemKey),
				map[string]any{
					"idempotencyKey":    idemKey,
					"existingDraftHash": existingHash,
					"inputDraftHash":    inputHash,
				},
				"",
			)
		}
		nodeID := strFromAny(m["id"])
		if nodeID == "" {
			continue
		}
		matchedAny = true
		clientID := strFromAny(data["draftClientId"])
		if clientID == "" {
			// Reference helper media nodes only store draftRefAssetId and are excluded from client_id mappings.
			continue
		}
		if strFromAny(m["type"]) == "group" {
			foundGroupsByClient[clientID] = nodeID
			extraGroups = append(extraGroups, canvasDraftGroupMapping{ClientID: clientID, GroupID: nodeID})
		} else {
			foundNodesByClient[clientID] = nodeID
			extraNodes = append(extraNodes, canvasDraftNodeMapping{ClientID: clientID, NodeID: nodeID})
		}
	}
	if !matchedAny {
		return nil, nil, nil, false, nil
	}

	// Order returned mappings according to draft input order first, then any remaining persisted entries.
	orderedGroups := make([]canvasDraftGroupMapping, 0, len(foundGroupsByClient))
	seenGroups := make(map[string]struct{}, len(foundGroupsByClient))
	missingClientIDs := make([]string, 0)
	seenMissing := make(map[string]struct{})
	appendMissing := func(clientID string) {
		if _, dup := seenMissing[clientID]; dup {
			return
		}
		seenMissing[clientID] = struct{}{}
		missingClientIDs = append(missingClientIDs, clientID)
	}
	for _, g := range draft.Groups {
		if gid, ok := foundGroupsByClient[g.ClientID]; ok {
			orderedGroups = append(orderedGroups, canvasDraftGroupMapping{ClientID: g.ClientID, GroupID: gid})
			seenGroups[g.ClientID] = struct{}{}
		} else {
			appendMissing(g.ClientID)
		}
	}
	for _, eg := range extraGroups {
		if _, ok := seenGroups[eg.ClientID]; !ok {
			orderedGroups = append(orderedGroups, eg)
			seenGroups[eg.ClientID] = struct{}{}
		}
	}

	orderedNodes := make([]canvasDraftNodeMapping, 0, len(foundNodesByClient))
	seenNodes := make(map[string]struct{}, len(foundNodesByClient))
	appendNodeIfFound := func(clientID string) {
		if nid, ok := foundNodesByClient[clientID]; ok {
			orderedNodes = append(orderedNodes, canvasDraftNodeMapping{ClientID: clientID, NodeID: nid})
			seenNodes[clientID] = struct{}{}
		} else {
			appendMissing(clientID)
		}
	}
	for _, g := range draft.Groups {
		for _, n := range g.Nodes {
			appendNodeIfFound(n.ClientID)
		}
	}
	for _, n := range draft.Nodes {
		appendNodeIfFound(n.ClientID)
	}
	for _, en := range extraNodes {
		if _, ok := seenNodes[en.ClientID]; !ok {
			orderedNodes = append(orderedNodes, en)
			seenNodes[en.ClientID] = struct{}{}
		}
	}

	return orderedNodes, orderedGroups, missingClientIDs, true, nil
}

func mergeCanvasDraftIntoDoc(doc map[string]any, draft *canvasDraftInput, idemKey, inputHash string) (map[string]any, []canvasDraftNodeMapping, []canvasDraftGroupMapping) {
	existingNodes, _ := doc["nodes"].([]any)
	existingEdges, _ := doc["edges"].([]any)

	nextNodes := make([]any, 0, len(existingNodes)+len(draft.Groups)+len(draft.Nodes))
	nextNodes = append(nextNodes, existingNodes...)
	nextEdges := make([]any, 0, len(existingEdges))
	nextEdges = append(nextEdges, existingEdges...)

	usedNodeIDs := make(map[string]struct{}, len(existingNodes))
	usedEdgeIDs := make(map[string]struct{}, len(existingEdges))
	for _, raw := range existingNodes {
		if m, ok := raw.(map[string]any); ok {
			if id := strFromAny(m["id"]); id != "" {
				usedNodeIDs[id] = struct{}{}
			}
		}
	}
	for _, raw := range existingEdges {
		if m, ok := raw.(map[string]any); ok {
			if id := strFromAny(m["id"]); id != "" {
				usedEdgeIDs[id] = struct{}{}
			}
		}
	}

	startX, startY := computeCanvasDraftOrigin(existingNodes)
	keyPrefix := shortDraftHash(idemKey)

	// Collect unique referenced asset IDs across the draft in deterministic encounter order.
	refAssetOrder := make([]string, 0)
	refNodeByAsset := make(map[string]string)
	collectRefs := func(n canvasDraftNode) {
		for _, aid := range n.References {
			if _, exists := refNodeByAsset[aid]; !exists {
				refID := allocateUniqueID(fmt.Sprintf("draft-ref-%s-%s", keyPrefix, aid), usedNodeIDs)
				refNodeByAsset[aid] = refID
				refAssetOrder = append(refAssetOrder, aid)
			}
		}
	}
	for _, g := range draft.Groups {
		for _, n := range g.Nodes {
			collectRefs(n)
		}
	}
	for _, n := range draft.Nodes {
		collectRefs(n)
	}

	contentStartX := startX
	if len(refAssetOrder) > 0 {
		refY := startY
		for _, aid := range refAssetOrder {
			refID := refNodeByAsset[aid]
			refNode := map[string]any{
				"id":   refID,
				"type": "kalo-media",
				"position": map[string]any{
					"x": startX,
					"y": refY,
				},
				"assetId": aid,
				"data": map[string]any{
					"type":            "kalo-media",
					"assetId":         aid,
					"url":             "",
					"originalUrl":     "",
					"prompt":          "",
					"mediaType":       "image",
					"stale":           false,
					"draftKey":        idemKey,
					"draftHash":       inputHash,
					"draftRefAssetId": aid,
				},
			}
			nextNodes = append(nextNodes, refNode)
			refY += canvasNodeHeightMedia + canvasDraftRefGapY
		}
		contentStartX = startX + canvasNodeWidthMedia + canvasDraftRefColGapX
	}

	nodeMappings := make([]canvasDraftNodeMapping, 0)
	groupMappings := make([]canvasDraftGroupMapping, 0, len(draft.Groups))
	curY := startY

	buildGrid := func(nodes []canvasDraftNode, baseX, baseY float64, parentGroupID string) (float64, float64) {
		if len(nodes) == 0 {
			return 0, 0
		}
		cols := min(len(nodes), canvasDraftMaxGridCols)
		maxRight := baseX
		rowY := baseY
		for i := 0; i < len(nodes); i += cols {
			end := min(i+cols, len(nodes))
			colX := baseX
			rowH := 0.0
			for j := i; j < end; j++ {
				n := nodes[j]
				nw, nh := draftNodeDimensions(n.Type)
				nodeID := allocateUniqueID(fmt.Sprintf("draft-node-%s-%s", keyPrefix, sanitizeDraftID(n.ClientID)), usedNodeIDs)
				canvasNode, edges := buildCanvasDraftNodeObject(nodeID, n, colX, rowY, parentGroupID, idemKey, inputHash, refNodeByAsset, usedEdgeIDs, keyPrefix)
				nextNodes = append(nextNodes, canvasNode)
				nextEdges = append(nextEdges, edges...)
				nodeMappings = append(nodeMappings, canvasDraftNodeMapping{
					ClientID: n.ClientID,
					NodeID:   nodeID,
				})
				if colX+nw > maxRight {
					maxRight = colX + nw
				}
				if nh > rowH {
					rowH = nh
				}
				colX += nw + canvasDraftGridGapX
			}
			rowY += rowH + canvasDraftGridGapY
		}
		totalW := maxRight - baseX
		totalH := (rowY - canvasDraftGridGapY) - baseY
		return totalW, totalH
	}

	for _, g := range draft.Groups {
		groupID := allocateUniqueID(fmt.Sprintf("draft-grp-%s-%s", keyPrefix, sanitizeDraftID(g.ClientID)), usedNodeIDs)
		childBaseX := contentStartX + canvasGroupPaddingX
		childBaseY := curY + canvasGroupPaddingTop

		// Append group container before its children so z-order and codec decoding match FlowCanvas conventions.
		groupIdx := len(nextNodes)
		nextNodes = append(nextNodes, nil)

		innerW, innerH := buildGrid(g.Nodes, childBaseX, childBaseY, groupID)
		groupW := math.Max(innerW+canvasGroupPaddingX*2, canvasGroupDefaultW)
		groupH := math.Max(innerH+canvasGroupPaddingTop+canvasGroupPaddingBottom, canvasGroupDefaultH)

		nextNodes[groupIdx] = map[string]any{
			"id":   groupID,
			"type": "group",
			"position": map[string]any{
				"x": contentStartX,
				"y": curY,
			},
			"width":  groupW,
			"height": groupH,
			"zIndex": -1,
			"data": map[string]any{
				"type":          "group",
				"label":         g.Title,
				"title":         g.Title,
				"draftKey":      idemKey,
				"draftHash":     inputHash,
				"draftClientId": g.ClientID,
			},
		}
		groupMappings = append(groupMappings, canvasDraftGroupMapping{
			ClientID: g.ClientID,
			GroupID:  groupID,
		})
		curY += groupH + canvasDraftGroupGapY
	}

	if len(draft.Nodes) > 0 {
		buildGrid(draft.Nodes, contentStartX, curY, "")
	}

	merged := make(map[string]any, len(doc))
	for k, v := range doc {
		merged[k] = v
	}
	merged["nodes"] = nextNodes
	merged["edges"] = nextEdges
	return merged, nodeMappings, groupMappings
}

func buildCanvasDraftNodeObject(
	nodeID string,
	n canvasDraftNode,
	x, y float64,
	parentGroupID, idemKey, inputHash string,
	refNodeByAsset map[string]string,
	usedEdgeIDs map[string]struct{},
	keyPrefix string,
) (map[string]any, []any) {
	pos := map[string]any{"x": x, "y": y}

	var (
		obj   map[string]any
		edges []any
	)
	if n.Type == "text" {
		textBody := n.Text
		if n.Title != "" && !strings.HasPrefix(textBody, n.Title) {
			textBody = n.Title + "\n" + textBody
		}
		data := map[string]any{
			"type":          "kalo-text",
			"text":          textBody,
			"draftKey":      idemKey,
			"draftHash":     inputHash,
			"draftClientId": n.ClientID,
		}
		if n.Title != "" {
			data["title"] = n.Title
		}
		obj = map[string]any{
			"id":       nodeID,
			"type":     "kalo-text",
			"position": pos,
			"data":     data,
		}
	} else {
		var params map[string]any
		if n.Type == "video" {
			params = map[string]any{
				"aspect_ratio": n.AspectRatio,
				"resolution":   n.Resolution,
				"duration":     n.DurationSeconds,
			}
		} else {
			params = map[string]any{
				"size_key":     n.AspectRatio,
				"aspect_ratio": n.AspectRatio,
				"quality":      n.Resolution,
				"resolution":   n.Resolution,
				"n":            1,
			}
		}

		data := map[string]any{
			"type":          "kalo-generate",
			"kind":          n.Type,
			"prompt":        n.Prompt,
			"model":         n.Model,
			"params":        params,
			"history":       []any{},
			"historyIndex":  -1,
			"status":        "idle",
			"error":         "",
			"draftKey":      idemKey,
			"draftHash":     inputHash,
			"draftClientId": n.ClientID,
		}
		if n.Title != "" {
			data["title"] = n.Title
		}
		if len(n.References) > 0 {
			useEnMentions := enImageMentionPattern.MatchString(n.Prompt)
			mentions := make([]map[string]any, 0, len(n.References))
			for idx, aid := range n.References {
				refNodeID := refNodeByAsset[aid]
				edgeID := allocateUniqueID(fmt.Sprintf("draft-edge-%s-%s-%d", keyPrefix, sanitizeDraftID(n.ClientID), idx+1), usedEdgeIDs)
				edges = append(edges, map[string]any{
					"id":           edgeID,
					"source":       refNodeID,
					"target":       nodeID,
					"sourceHandle": "media-out",
					"targetHandle": "gen-in",
					"data": map[string]any{
						"draftKey":  idemKey,
						"draftHash": inputHash,
					},
				})
				mentionName := fmt.Sprintf("图片%d", idx+1)
				if useEnMentions {
					mentionName = fmt.Sprintf("Image %d", idx+1)
				}
				mentions = append(mentions, map[string]any{
					"id":   refNodeID,
					"type": "image",
					"name": mentionName,
				})
			}
			data["promptMentions"] = mentions
		}

		obj = map[string]any{
			"id":       nodeID,
			"type":     "kalo-generate",
			"position": pos,
			"data":     data,
		}
	}

	if parentGroupID != "" {
		obj["parentId"] = parentGroupID
		obj["extent"] = "parent"
	}
	return obj, edges
}

func computeCanvasDraftOrigin(existingNodes []any) (float64, float64) {
	if len(existingNodes) == 0 {
		return canvasDraftDefaultStartX, canvasDraftDefaultStartY
	}
	maxRight := math.Inf(-1)
	minTop := math.Inf(1)
	found := false

	for _, raw := range existingNodes {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		pos, _ := m["position"].(map[string]any)
		x, hasX := floatFromAny(pos["x"])
		y, hasY := floatFromAny(pos["y"])
		if !hasX && !hasY {
			continue
		}
		w, _ := existingNodeDimensions(m)
		if x+w > maxRight {
			maxRight = x + w
		}
		if y < minTop {
			minTop = y
		}
		found = true
	}
	if !found || math.IsInf(maxRight, -1) {
		return canvasDraftDefaultStartX, canvasDraftDefaultStartY
	}
	if math.IsInf(minTop, 1) || math.IsNaN(minTop) {
		minTop = canvasDraftDefaultStartY
	}
	return maxRight + canvasDraftMarginRight, minTop
}

func existingNodeDimensions(node map[string]any) (float64, float64) {
	style, _ := node["style"].(map[string]any)
	w, hasW := floatFromAny(node["width"])
	if !hasW || w <= 0 {
		w, hasW = floatFromAny(style["width"])
	}
	h, hasH := floatFromAny(node["height"])
	if !hasH || h <= 0 {
		h, hasH = floatFromAny(style["height"])
	}

	defW, defH := canvasNodeWidthDefault, canvasNodeHeightDefault
	switch strings.ToLower(strFromAny(node["type"])) {
	case "group", "kalo-group":
		defW, defH = canvasGroupDefaultW, canvasGroupDefaultH
	case "kalo-generate", "generate":
		defW, defH = canvasNodeWidthGenerate, canvasNodeHeightGen
	case "kalo-text", "text":
		defW, defH = canvasNodeWidthText, canvasNodeHeightText
	case "kalo-media", "media":
		defW, defH = canvasNodeWidthMedia, canvasNodeHeightMedia
	}
	if !hasW || w <= 0 {
		w = defW
	}
	if !hasH || h <= 0 {
		h = defH
	}
	return w, h
}

func draftNodeDimensions(kind string) (float64, float64) {
	if kind == "text" {
		return canvasNodeWidthText, canvasNodeHeightText
	}
	return canvasNodeWidthGenerate, canvasNodeHeightGen
}

func isCanvasVersionConflict(err error, meta *api.ResponseMeta) bool {
	if meta != nil && meta.StatusCode == http.StatusConflict {
		return true
	}
	var ce *exitcode.CodedError
	if !errors.As(err, &ce) {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(ce.ErrCode)) {
	case "CANVAS_PROJECT_VERSION_CONFLICT", "VERSION_CONFLICT", "CONFLICT", "HTTP_409":
		return true
	default:
		return false
	}
}

func resolveCanvasWebURL(baseURL, projectID string, resp map[string]any) string {
	for _, key := range []string{"canvasUrl", "canvas_url", "webUrl", "web_url"} {
		if raw := strFromAny(resp[key]); raw != "" {
			if clean := sanitizeWebURL(raw); clean != "" {
				return clean
			}
		}
	}
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "https://pinepixai.com/dashboard/flow-canvas/" + url.PathEscape(projectID)
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	host := u.Hostname()
	port := u.Port()
	if strings.HasPrefix(strings.ToLower(host), "api.") && len(host) > 4 {
		host = host[4:]
	}
	if port != "" {
		u.Host = host + ":" + port
	} else {
		u.Host = host
	}
	u.Path = "/dashboard/flow-canvas/" + url.PathEscape(projectID)
	return u.String()
}

func sanitizeWebURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func shortDraftHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:4])
}

func canvasDraftInputHash(draft *canvasDraftInput) (string, error) {
	canonical, err := json.Marshal(draft)
	if err != nil {
		return "", exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "failed canonicalizing draft input", err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

func resolveCanvasDraftIdempotencyKey(explicitKey, projectID, inputHash string) string {
	if key := strings.TrimSpace(explicitKey); key != "" {
		return key
	}
	sum := sha256.Sum256([]byte("canvas-draft:" + projectID + ":" + inputHash))
	return "draft-" + hex.EncodeToString(sum[:16])
}

func withCanvasDraftErrorDetails(err error, idemKey string, patchMeta *api.ResponseMeta, attemptedPatch bool) error {
	if err == nil || idemKey == "" {
		return err
	}
	details := map[string]any{
		"idempotencyKey": idemKey,
	}
	unknown := attemptedPatch && isCanvasDraftOutcomeUnknown(err, patchMeta)
	if unknown {
		details["outcomeUnknown"] = true
	}
	err = exitcode.AddDetails(err, details)
	if unknown {
		var ce *exitcode.CodedError
		if errors.As(err, &ce) {
			ce.Message += "; the server may have saved this draft, so retry with --idempotency-key " + idemKey
		}
	}
	return err
}

func isCanvasDraftOutcomeUnknown(err error, meta *api.ResponseMeta) bool {
	if meta != nil {
		return meta.StatusCode == http.StatusRequestTimeout || meta.StatusCode >= http.StatusInternalServerError || meta.StatusCode < http.StatusMultipleChoices
	}
	switch exitcode.AsCoded(err).ErrCode {
	case "NETWORK_ERROR", "REQUEST_TIMEOUT", "RESPONSE_READ_ERROR":
		return true
	default:
		return false
	}
}

func validateCanvasDocLimits(doc map[string]any) error {
	nodes, _ := doc["nodes"].([]any)
	edges, _ := doc["edges"].([]any)
	if len(nodes) > maxCanvasNodes {
		return exitcode.InvalidArg(fmt.Sprintf("merged canvas has %d nodes, exceeding maximum allowed %d", len(nodes), maxCanvasNodes))
	}
	if len(edges) > maxCanvasEdges {
		return exitcode.InvalidArg(fmt.Sprintf("merged canvas has %d edges, exceeding maximum allowed %d", len(edges), maxCanvasEdges))
	}
	assetRefs := countCanvasDocAssetRefs(nodes)
	if assetRefs > maxCanvasAssetRefs {
		return exitcode.InvalidArg(fmt.Sprintf("merged canvas references %d unique assets, exceeding maximum allowed %d", assetRefs, maxCanvasAssetRefs))
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JSON", "failed encoding merged canvas document", err)
	}
	if len(encoded) > maxCanvasDocBytes {
		return exitcode.InvalidArg("merged canvas document exceeds maximum allowed size (4 MiB)")
	}
	return nil
}

func countCanvasDocAssetRefs(nodes []any) int {
	ids := make(map[string]struct{})
	addSingle := func(raw any) {
		switch v := raw.(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				ids[s] = struct{}{}
			}
		case float64:
			if !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 && v == math.Trunc(v) {
				ids[strconv.FormatInt(int64(v), 10)] = struct{}{}
			}
		case int:
			if v > 0 {
				ids[strconv.Itoa(v)] = struct{}{}
			}
		case int64:
			if v > 0 {
				ids[strconv.FormatInt(v, 10)] = struct{}{}
			}
		case json.Number:
			if n, err := v.Int64(); err == nil && n > 0 {
				ids[strconv.FormatInt(n, 10)] = struct{}{}
			}
		}
	}
	addMulti := func(raw any) {
		switch list := raw.(type) {
		case []any:
			for _, item := range list {
				addSingle(item)
			}
		case []string:
			for _, item := range list {
				addSingle(item)
			}
		}
	}
	extractMap := func(m map[string]any) {
		addSingle(m["assetId"])
		addSingle(m["asset_id"])
		addMulti(m["assetIds"])
		addMulti(m["asset_ids"])
	}
	for _, raw := range nodes {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		extractMap(m)
		data, _ := m["data"].(map[string]any)
		if data == nil {
			continue
		}
		extractMap(data)
		if history, ok := data["history"].([]any); ok {
			for _, entry := range history {
				if em, ok := entry.(map[string]any); ok {
					extractMap(em)
				}
			}
		}
	}
	return len(ids)
}

func sanitizeDraftID(raw string) string {
	s := canvasDraftIDSanitizer.ReplaceAllString(strings.TrimSpace(raw), "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "item"
	}
	if len(s) > 36 {
		s = s[:36]
	}
	return s
}

func allocateUniqueID(base string, used map[string]struct{}) string {
	if _, exists := used[base]; !exists {
		used[base] = struct{}{}
		return base
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s-%d", base, suffix)
		if _, exists := used[candidate]; !exists {
			used[candidate] = struct{}{}
			return candidate
		}
	}
}

func intFromJSONValue(v any) (int, bool) {
	switch val := v.(type) {
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) || val != math.Trunc(val) {
			return 0, false
		}
		return int(val), true
	case int:
		return val, true
	case int64:
		return int(val), true
	case json.Number:
		n, err := val.Int64()
		if err != nil {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

func floatFromAny(v any) (float64, bool) {
	switch val := v.(type) {
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return 0, false
		}
		return val, true
	case int:
		return float64(val), true
	case int64:
		return float64(val), true
	case json.Number:
		f, err := val.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func strFromAny(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func metaRequestID(meta *api.ResponseMeta) string {
	if meta == nil {
		return ""
	}
	return meta.RequestID
}
