package media

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

const (
	// ExtractionModeSingle extracts parameters for one target ActionType.
	ExtractionModeSingle = "SINGLE"
	// ExtractionModeSubgraph extracts one root ActionType plus 1..N child detail ActionTypes linked via {{$batch.<rootStepId>}}.
	ExtractionModeSubgraph = "SUBGRAPH"
	// DefaultSubgraphRootStepID is the default symbolic stepId bound to the root object action in an atomic batch.
	DefaultSubgraphRootStepID = "root"
	// MaxSubgraphChildSpecs limits declared child entity schemas per extraction blueprint.
	MaxSubgraphChildSpecs = 10
	// MaxSubgraphChildRows limits the child rows of a draft. A draft is committed as one action batch, which holds
	// 1,000 actions (action.MaxBatchRequests), and the root object takes one of them.
	MaxSubgraphChildRows = 999
)

var (
	reSubgraphStepID   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)
	reSubgraphBatchRef = regexp.MustCompile(`\{\{\s*\$batch\.([A-Za-z_][A-Za-z0-9_-]{0,63})(?:\.[A-Za-z_][A-Za-z0-9_]*)?\s*\}\}`)
)

// SubgraphChildSpec defines one child entity action in a SUBGRAPH document extraction blueprint.
type SubgraphChildSpec struct {
	StepPrefix       string            `json:"stepPrefix,omitempty"`
	RelationName     string            `json:"relationName,omitempty"`
	TargetObjectType string            `json:"targetObjectType,omitempty"`
	TargetActionType string            `json:"targetActionType"`
	ParentBindings   map[string]string `json:"parentBindings,omitempty"`
	Instructions     string            `json:"instructions,omitempty"`
}

// SubgraphBlueprint configures multi-entity master/detail extraction from one document.
type SubgraphBlueprint struct {
	RootStepID       string              `json:"rootStepId,omitempty"`
	ChildExtractions []SubgraphChildSpec `json:"childExtractions"`
}

// ExtractedChildRecord captures one extracted child row with field/row provenance and PDF bounding boxes.
type ExtractedChildRecord struct {
	RelationName     string                    `json:"relationName,omitempty"`
	StepID           string                    `json:"stepId"`
	RowIndex         int                       `json:"rowIndex"`
	TargetObjectType string                    `json:"targetObjectType,omitempty"`
	TargetActionType string                    `json:"targetActionType"`
	Fields           map[string]any            `json:"fields"`
	FieldCitations   []FieldCitation           `json:"fieldCitations,omitempty"`
	RowBBoxes        []CitationBBox            `json:"rowBboxes,omitempty"`
	CitationBBoxes   map[string][]CitationBBox `json:"citationBboxes,omitempty"`
	MinConfidence    float64                   `json:"minConfidence"`
}

// SubgraphExtractionPayload holds the root step identifier and all extracted child detail rows.
type SubgraphExtractionPayload struct {
	RootStepID string                 `json:"rootStepId"`
	Children   []ExtractedChildRecord `json:"children"`
}

// ChildCitationBBoxEntry stores compact per-child-row PDF highlight coordinates in child_citation_bboxes.
type ChildCitationBBoxEntry struct {
	StepID           string                    `json:"stepId"`
	RelationName     string                    `json:"relationName,omitempty"`
	RowIndex         int                       `json:"rowIndex"`
	TargetActionType string                    `json:"targetActionType"`
	TargetObjectType string                    `json:"targetObjectType,omitempty"`
	Page             int                       `json:"page"`
	RowBBoxes        []CitationBBox            `json:"rowBboxes,omitempty"`
	FieldBBoxes      map[string][]CitationBBox `json:"fieldBboxes,omitempty"`
	MinConfidence    float64                   `json:"minConfidence"`
}

// NormalizeExtractionMode normalizes SINGLE / SUBGRAPH (empty defaults to SINGLE).
func NormalizeExtractionMode(raw string) (string, error) {
	m := strings.ToUpper(strings.TrimSpace(raw))
	if m == "" {
		return ExtractionModeSingle, nil
	}
	if m != ExtractionModeSingle && m != ExtractionModeSubgraph {
		return "", apperr.BadRequest("INVALID_EXTRACTION_MODE",
			"extractionMode must be SINGLE or SUBGRAPH; got %q", raw)
	}
	return m, nil
}

// ValidateSubgraphBlueprint checks a SUBGRAPH blueprint's structural invariants and (when compiled != nil)
// verifies every child TargetActionType exists in the active ontology.
func ValidateSubgraphBlueprint(compiled *spec.CompiledOntology, bp *SubgraphBlueprint) (*SubgraphBlueprint, error) {
	if bp == nil || len(bp.ChildExtractions) == 0 {
		return nil, apperr.BadRequest("INVALID_SUBGRAPH_BLUEPRINT",
			"extractionMode=SUBGRAPH requires subgraphBlueprint.childExtractions with 1..%d entries", MaxSubgraphChildSpecs)
	}
	if len(bp.ChildExtractions) > MaxSubgraphChildSpecs {
		return nil, apperr.BadRequest("INVALID_SUBGRAPH_BLUEPRINT",
			"subgraphBlueprint.childExtractions supports at most %d child types (got %d)", MaxSubgraphChildSpecs, len(bp.ChildExtractions))
	}
	norm := &SubgraphBlueprint{
		RootStepID:       strings.TrimSpace(bp.RootStepID),
		ChildExtractions: make([]SubgraphChildSpec, 0, len(bp.ChildExtractions)),
	}
	if norm.RootStepID == "" {
		norm.RootStepID = DefaultSubgraphRootStepID
	}
	if !reSubgraphStepID.MatchString(norm.RootStepID) {
		return nil, apperr.BadRequest("INVALID_SUBGRAPH_BLUEPRINT",
			"subgraphBlueprint.rootStepId %q must match %s", norm.RootStepID, reSubgraphStepID.String())
	}
	for i, rawChild := range bp.ChildExtractions {
		act := strings.TrimSpace(rawChild.TargetActionType)
		if act == "" {
			return nil, apperr.BadRequest("INVALID_SUBGRAPH_BLUEPRINT",
				"childExtractions[%d].targetActionType is required", i)
		}
		stepPrefix := strings.TrimSpace(rawChild.StepPrefix)
		if stepPrefix == "" {
			stepPrefix = fmt.Sprintf("child%d", i+1)
		}
		if !reSubgraphStepID.MatchString(stepPrefix) {
			return nil, apperr.BadRequest("INVALID_SUBGRAPH_BLUEPRINT",
				"childExtractions[%d].stepPrefix %q must match %s", i, stepPrefix, reSubgraphStepID.String())
		}
		relName := strings.TrimSpace(rawChild.RelationName)
		if relName == "" {
			relName = stepPrefix
		}
		targetOT := strings.TrimSpace(rawChild.TargetObjectType)
		var at *spec.ActionType
		if compiled != nil {
			at = compiled.ActionTypes[act]
			if at == nil {
				return nil, apperr.BadRequest("ACTION_TYPE_NOT_FOUND",
					"childExtractions[%d].targetActionType %q not found in ontology %q", i, act, compiled.APIName)
			}
			if targetOT == "" {
				targetOT = inferActionTargetObjectType(at)
			}
		}
		bindings := map[string]string{}
		for paramName, expr := range rawChild.ParentBindings {
			pn := strings.TrimSpace(paramName)
			val := strings.TrimSpace(expr)
			if pn == "" || val == "" {
				continue
			}
			if at != nil && at.Parameters[pn] == nil {
				return nil, apperr.BadRequest("INVALID_SUBGRAPH_BLUEPRINT",
					"childExtractions[%d].parentBindings references unknown parameter %q on action %q", i, pn, at.APIName)
			}
			for _, m := range reSubgraphBatchRef.FindAllStringSubmatch(val, -1) {
				if m[1] != norm.RootStepID {
					return nil, apperr.BadRequest("INVALID_SUBGRAPH_BLUEPRINT",
						"childExtractions[%d].parentBindings[%q] references unknown batch step %q (expected %q)",
						i, pn, m[1], norm.RootStepID)
				}
			}
			bindings[pn] = val
		}
		norm.ChildExtractions = append(norm.ChildExtractions, SubgraphChildSpec{
			StepPrefix:       stepPrefix,
			RelationName:     relName,
			TargetObjectType: targetOT,
			TargetActionType: act,
			ParentBindings:   bindings,
			Instructions:     strings.TrimSpace(rawChild.Instructions),
		})
	}
	return norm, nil
}

// ComputeSubgraphMinConfidence returns the minimum confidence across root citations and all extracted child rows.
func ComputeSubgraphMinConfidence(rootCitations []FieldCitation, payload *SubgraphExtractionPayload) float64 {
	var all []FieldCitation
	all = append(all, rootCitations...)
	if payload != nil {
		for _, ch := range payload.Children {
			all = append(all, ch.FieldCitations...)
		}
	}
	return ComputeMinConfidence(all)
}

// BuildChildCitationBBoxEntries builds the compact per-row PDF bounding box index stored on extraction_draft.
func BuildChildCitationBBoxEntries(payload *SubgraphExtractionPayload) []ChildCitationBBoxEntry {
	if payload == nil || len(payload.Children) == 0 {
		return []ChildCitationBBoxEntry{}
	}
	out := make([]ChildCitationBBoxEntry, 0, len(payload.Children))
	for _, ch := range payload.Children {
		page := 1
		if len(ch.RowBBoxes) > 0 && ch.RowBBoxes[0].Page > 0 {
			page = ch.RowBBoxes[0].Page
		} else {
			for _, c := range ch.FieldCitations {
				if c.PageNumber > 0 {
					page = c.PageNumber
					break
				}
			}
		}
		out = append(out, ChildCitationBBoxEntry{
			StepID:           ch.StepID,
			RelationName:     ch.RelationName,
			RowIndex:         ch.RowIndex,
			TargetActionType: ch.TargetActionType,
			TargetObjectType: ch.TargetObjectType,
			Page:             page,
			RowBBoxes:        ch.RowBBoxes,
			FieldBBoxes:      ch.CitationBBoxes,
			MinConfidence:    ch.MinConfidence,
		})
	}
	return out
}

// ExtractSubgraph runs multi-entity master/detail extraction (root + child rows) in live or explicit replay mode.
func (v *VisionExtractor) ExtractSubgraph(
	ctx context.Context,
	compiled *spec.CompiledOntology,
	doc *Document,
	chunks []ChunkRecord,
	rawBytes []byte,
	req ExtractDraftRequest,
) (*VisionExtractionOutput, error) {
	if compiled == nil {
		return nil, apperr.BadRequest("ONTOLOGY_UNAVAILABLE", "compiled ontology schema is required for extraction")
	}
	actionName := strings.TrimSpace(req.TargetActionType)
	if actionName == "" {
		return nil, apperr.BadRequest("MISSING_TARGET_ACTION", "targetActionType is required")
	}
	rootAT := compiled.ActionTypes[actionName]
	if rootAT == nil {
		return nil, apperr.BadRequest("UNKNOWN_ACTION_TYPE", "action type %q not found in ontology %q", actionName, compiled.APIName)
	}
	bp, err := ValidateSubgraphBlueprint(compiled, req.SubgraphBlueprint)
	if err != nil {
		return nil, err
	}
	targetOT := strings.TrimSpace(req.TargetObjectType)
	if targetOT == "" {
		targetOT = inferActionTargetObjectType(rootAT)
	}
	var rootOT *spec.ObjectType
	if targetOT != "" {
		rootOT = compiled.ObjectTypes[targetOT]
	}

	mode := strings.ToLower(strings.TrimSpace(req.ProviderMode))
	if mode == "" {
		mode = VisionModeLive
	}
	switch mode {
	case VisionModeReplay:
		out := extractDeterministicReplay(rootAT, rootOT, doc, chunks, req.Instructions)
		NormalizeFieldCitationBBoxes(out.Citations, chunks)
		payload, childWarnings := extractSubgraphDeterministicReplay(compiled, rootOT, bp, doc, chunks)
		out.ExtractionMode = ExtractionModeSubgraph
		out.SubgraphPayload = payload
		out.ChildCitationBBoxes = BuildChildCitationBBoxEntries(payload)
		out.Warnings = append(out.Warnings, childWarnings...)
		return out, nil
	case VisionModeLive:
		if v == nil || strings.TrimSpace(v.APIKeyRef) == "" {
			return nil, apperr.New(
				http.StatusServiceUnavailable,
				"VISION_PROVIDER_NOT_CONFIGURED",
				"live Vision LLM provider is not configured (set ONTO_VISION_API_KEY / ONTO_OPENAI_API_KEY / ONTO_ANTHROPIC_API_KEY, or explicitly opt in with X-AI-Provider-Mode: replay)",
			)
		}
		out, err := v.extractSubgraphLive(ctx, compiled, rootAT, rootOT, bp, doc, chunks, rawBytes, req)
		if err == nil && out != nil {
			NormalizeFieldCitationBBoxes(out.Citations, chunks)
			out.ExtractionMode = ExtractionModeSubgraph
			out.ChildCitationBBoxes = BuildChildCitationBBoxEntries(out.SubgraphPayload)
		}
		return out, err
	default:
		return nil, apperr.BadRequest("INVALID_AI_PROVIDER_MODE", "X-AI-Provider-Mode must be 'live' or 'replay'; got %q", req.ProviderMode)
	}
}

func (v *VisionExtractor) extractSubgraphLive(
	ctx context.Context,
	compiled *spec.CompiledOntology,
	rootAT *spec.ActionType,
	rootOT *spec.ObjectType,
	bp *SubgraphBlueprint,
	doc *Document,
	chunks []ChunkRecord,
	rawBytes []byte,
	req ExtractDraftRequest,
) (*VisionExtractionOutput, error) {
	apiKey, err := v.resolveAPIKey(ctx)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "VISION_SECRET_RESOLVE_FAILED", "resolve vision api key: %v", err)
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = v.Model
	}
	prompt := buildSubgraphVisionPrompt(compiled, rootAT, rootOT, bp, doc, chunks, req.Instructions)
	mimeType := doc.ContentType
	if mimeType == "" {
		mimeType = inferContentType(doc.FileExt)
	}
	var file *visionFile
	if mustBeSeen(doc, chunks) {
		if len(rawBytes) == 0 || isPDF(doc) && !bytesPrefixPDF(rawBytes) {
			return nil, apperr.New(http.StatusUnprocessableEntity, "DOCUMENT_CONTENT_MISSING",
				"document %s has pages without text and its file is not stored; upload it again", doc.ID)
		}
		file = &visionFile{name: doc.Filename, mimeType: mimeType, data: encodeBase64(rawBytes)}
		if isPDF(doc) {
			file.mimeType = "application/pdf"
		}
	}
	var rawReply string
	if strings.ToLower(v.Provider) == "anthropic" {
		rawReply, err = v.callAnthropicVision(ctx, apiKey, model, prompt, file)
	} else {
		rawReply, err = v.callOpenAIVision(ctx, apiKey, model, prompt, file)
	}
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "VISION_LLM_FAILED", "vision subgraph extraction call failed: %v", err)
	}

	parsed, err := parseSubgraphVisionJSON(rawReply)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "VISION_OUTPUT_INVALID", "failed to parse subgraph JSON from vision model: %v", err)
	}

	childSpecByAction := map[string]SubgraphChildSpec{}
	childSpecByRel := map[string]SubgraphChildSpec{}
	for _, cs := range bp.ChildExtractions {
		childSpecByAction[cs.TargetActionType] = cs
		childSpecByRel[cs.RelationName] = cs
	}

	children := make([]ExtractedChildRecord, 0, min(len(parsed.Children), MaxSubgraphChildRows))
	for i, rc := range parsed.Children {
		if len(children) >= MaxSubgraphChildRows {
			break
		}
		cs, ok := childSpecByAction[rc.TargetActionType]
		if !ok {
			cs, ok = childSpecByRel[rc.RelationName]
		}
		if !ok && len(bp.ChildExtractions) > 0 {
			cs = bp.ChildExtractions[0]
		}
		childAT := compiled.ActionTypes[cs.TargetActionType]
		fields := rc.Fields
		if fields == nil {
			fields = map[string]any{}
		}
		if childAT != nil {
			fields = coerceExtractedFields(childAT, fields)
		}
		for k, expr := range cs.ParentBindings {
			if _, exists := fields[k]; !exists || isBlankValue(fields[k]) {
				fields[k] = expr
			}
		}
		cits := rc.Citations
		if cits == nil {
			cits = []FieldCitation{}
		}
		fieldBBoxes := NormalizeFieldCitationBBoxes(cits, chunks)
		rowBBoxes := rc.RowBBoxes
		if len(rowBBoxes) == 0 && rc.RowBBox != nil {
			rowBBoxes = []CitationBBox{*rc.RowBBox}
		}
		if len(rowBBoxes) == 0 {
			rowBBoxes = deriveRowBBoxFromCitations(cits, i)
		}
		children = append(children, ExtractedChildRecord{
			RelationName:     cs.RelationName,
			StepID:           fmt.Sprintf("%s_%d", cs.StepPrefix, i+1),
			RowIndex:         i,
			TargetObjectType: cs.TargetObjectType,
			TargetActionType: cs.TargetActionType,
			Fields:           fields,
			FieldCitations:   cits,
			RowBBoxes:        rowBBoxes,
			CitationBBoxes:   fieldBBoxes,
			MinConfidence:    ComputeMinConfidence(cits),
		})
	}

	targetOT := ""
	if rootOT != nil {
		targetOT = rootOT.APIName
	}
	warnings := parsed.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	if found := len(parsed.Children); found > MaxSubgraphChildRows {
		warnings = append(warnings, droppedRowsWarning(found))
	}
	citations := parsed.Citations
	if citations == nil {
		citations = []FieldCitation{}
	}
	return &VisionExtractionOutput{
		TargetObjectType: targetOT,
		TargetActionType: rootAT.APIName,
		ProviderMode:     VisionModeLive,
		ProviderName:     v.Provider,
		ModelName:        model,
		ExtractionMode:   ExtractionModeSubgraph,
		Fields:           coerceExtractedFields(rootAT, parsed.Fields),
		Citations:        citations,
		SubgraphPayload: &SubgraphExtractionPayload{
			RootStepID: bp.RootStepID,
			Children:   children,
		},
		Warnings: warnings,
	}, nil
}

type rawSubgraphChildPayload struct {
	RelationName     string          `json:"relationName"`
	TargetActionType string          `json:"targetActionType"`
	Fields           map[string]any  `json:"fields"`
	Citations        []FieldCitation `json:"citations"`
	RowBBox          *CitationBBox   `json:"rowBbox,omitempty"`
	RowBBoxes        []CitationBBox  `json:"rowBboxes,omitempty"`
}

type rawSubgraphVisionPayload struct {
	Fields    map[string]any            `json:"fields"`
	Citations []FieldCitation           `json:"citations"`
	Children  []rawSubgraphChildPayload `json:"children"`
	Warnings  []string                  `json:"warnings"`
}

func parseSubgraphVisionJSON(raw string) (*rawSubgraphVisionPayload, error) {
	cleaned := strings.TrimSpace(raw)
	if strings.HasPrefix(cleaned, "```") {
		if idx := strings.Index(cleaned, "\n"); idx != -1 {
			cleaned = cleaned[idx+1:]
		}
		cleaned = strings.TrimSuffix(strings.TrimSpace(cleaned), "```")
		cleaned = strings.TrimSpace(cleaned)
	}
	start := strings.Index(cleaned, "{")
	end := strings.LastIndex(cleaned, "}")
	if start >= 0 && end > start {
		cleaned = cleaned[start : end+1]
	}
	var out rawSubgraphVisionPayload
	if err := json.Unmarshal([]byte(cleaned), &out); err != nil {
		return nil, err
	}
	if out.Fields == nil {
		out.Fields = map[string]any{}
	}
	return &out, nil
}

func buildSubgraphVisionPrompt(
	compiled *spec.CompiledOntology,
	rootAT *spec.ActionType,
	rootOT *spec.ObjectType,
	bp *SubgraphBlueprint,
	doc *Document,
	chunks []ChunkRecord,
	instructions string,
) string {
	var sb strings.Builder
	sb.WriteString(buildVisionExtractionPrompt(rootAT, rootOT, doc, chunks, instructions))
	sb.WriteString("\n\nAdditionally extract all master-detail child rows for SUBGRAPH mode.\n")
	fmt.Fprintf(&sb, "Root symbolic batch stepId: %q\nChild Entity Schemas:\n", bp.RootStepID)
	for _, cs := range bp.ChildExtractions {
		childAT := compiled.ActionTypes[cs.TargetActionType]
		if childAT == nil {
			continue
		}
		fmt.Fprintf(&sb, "\nChild relation=%q targetActionType=%q targetObjectType=%q parentBindings=%v:\n",
			cs.RelationName, cs.TargetActionType, cs.TargetObjectType, cs.ParentBindings)
		for _, pn := range childAT.ParamOrder {
			p := childAT.Parameters[pn]
			if p == nil {
				continue
			}
			fmt.Fprintf(&sb, "  - %s (%s, required=%v): %s\n", p.APIName, p.Type.Base, p.Required, p.DisplayName)
		}
		if cs.Instructions != "" {
			fmt.Fprintf(&sb, "  Instructions: %s\n", cs.Instructions)
		}
	}
	sb.WriteString(`
Return ONLY valid JSON with this exact shape:
{
  "fields": { "<rootParam>": <typedValue> },
  "citations": [ { "field": "<rootParam>", "value": <val>, "pageNumber": 1, "sourceLocator": "Page 1", "quote": "...", "confidence": 0.95, "bboxes": [{"page":1,"x":0.1,"y":0.1,"w":0.4,"h":0.04}] } ],
  "children": [
    {
      "relationName": "<relationName>",
      "targetActionType": "<childActionType>",
      "fields": { "<childParam>": <typedValue> },
      "rowBbox": { "page": 1, "x": 0.06, "y": 0.30, "w": 0.88, "h": 0.05 },
      "citations": [ { "field": "<childParam>", "value": <val>, "pageNumber": 1, "sourceLocator": "Page 1 · Row 1", "quote": "...", "confidence": 0.95 } ]
    }
  ],
  "warnings": []
}`)
	return sb.String()
}

// ============================================================================
// Deterministic Replay Subgraph Table / Line-Item Extractor
// ============================================================================

type parsedTableRow struct {
	cells      map[string]string
	rawLine    string
	pageNumber int
	locator    string
	chunkBox   []CitationBBox
}

func extractSubgraphDeterministicReplay(
	compiled *spec.CompiledOntology,
	rootOT *spec.ObjectType,
	bp *SubgraphBlueprint,
	doc *Document,
	chunks []ChunkRecord,
) (*SubgraphExtractionPayload, []string) {
	payload := &SubgraphExtractionPayload{
		RootStepID: bp.RootStepID,
		Children:   []ExtractedChildRecord{},
	}
	var warnings []string
	parsedRows := parseDocumentTableRows(chunks)
	found := 0

	for _, cs := range bp.ChildExtractions {
		childAT := compiled.ActionTypes[cs.TargetActionType]
		if childAT == nil {
			continue
		}
		autoBindings := inferSubgraphParentBindings(childAT, rootOT, bp.RootStepID, cs.ParentBindings)
		if len(parsedRows) == 0 {
			warnings = append(warnings, fmt.Sprintf("未在文档中识别到 %s (%s) 子明细表格行，请人工补充后再提交", cs.RelationName, cs.TargetActionType))
			continue
		}
		found += len(parsedRows)
		for rowIdx, row := range parsedRows {
			if len(payload.Children) >= MaxSubgraphChildRows {
				break
			}
			fields := map[string]any{}
			cits := []FieldCitation{}
			page := maxInt(row.pageNumber, 1)
			rowY := clamp01(0.26 + float64(rowIdx%10)*0.068)
			rowBox := CitationBBox{Page: page, X: 0.06, Y: round4(rowY), W: 0.88, H: 0.055}
			if len(row.chunkBox) > 0 {
				cb := row.chunkBox[0]
				if cb.W > 0 && cb.H > 0 {
					subH := clamp01(cb.H / float64(maxInt(len(parsedRows), 1)))
					if subH < 0.035 {
						subH = 0.045
					}
					rowBox = CitationBBox{
						Page: maxInt(cb.Page, page),
						X:    round4(cb.X),
						Y:    round4(clamp01(cb.Y + float64(rowIdx)*subH)),
						W:    round4(cb.W),
						H:    round4(subH),
					}
				}
			}
			rowBoxes := []CitationBBox{rowBox}
			fieldBBoxes := map[string][]CitationBBox{}

			for _, pn := range childAT.ParamOrder {
				p := childAT.Parameters[pn]
				if p == nil {
					continue
				}
				if bindExpr, isBound := autoBindings[pn]; isBound {
					fields[pn] = bindExpr
					cits = append(cits, FieldCitation{
						Field:         pn,
						Value:         bindExpr,
						PageNumber:    page,
						SourceLocator: fmt.Sprintf("%s · Row %d (parent ref)", row.locator, rowIdx+1),
						Quote:         bindExpr,
						Confidence:    0.99,
						BBoxes:        rowBoxes,
					})
					fieldBBoxes[pn] = rowBoxes
					continue
				}
				aliases := buildParamAliases(p)
				var matched any
				matchedQuote := ""
				for colKey, colVal := range row.cells {
					if matchesAnyAlias(colKey, aliases) {
						if coerced, ok := coerceSingleValue(p, colVal); ok {
							matched = coerced
							matchedQuote = fmt.Sprintf("%s=%s", colKey, colVal)
							break
						}
					}
				}
				if matched == nil && p.Default != nil {
					matched = p.Default
					matchedQuote = fmt.Sprintf("default=%v", p.Default)
				}
				if matched == nil && p.Required {
					// Deterministic fallback for lineId / lineNo / code-like primary keys
					low := strings.ToLower(p.APIName)
					if strings.Contains(low, "id") || strings.Contains(low, "code") || strings.Contains(low, "no") || strings.Contains(low, "num") {
						if p.Type.Base == spec.TInteger || p.Type.Base == spec.TLong {
							matched = int64(rowIdx + 1)
						} else {
							matched = fmt.Sprintf("%s-%03d", strings.ToUpper(cs.StepPrefix), rowIdx+1)
						}
						matchedQuote = fmt.Sprintf("row %d auto sequence", rowIdx+1)
					} else {
						matched = synthesizeRequiredDefault(p, doc)
						matchedQuote = "未在表格列中命中，已按 Schema 预填供人工核对"
						warnings = append(warnings, fmt.Sprintf("子明细行 #%d 字段 %q 置信度较低，请核对", rowIdx+1, p.APIName))
					}
				}
				if matched != nil {
					conf := 0.94
					if strings.Contains(matchedQuote, "预填") {
						conf = 0.54
					}
					fields[pn] = matched
					cits = append(cits, FieldCitation{
						Field:         pn,
						Value:         matched,
						PageNumber:    page,
						SourceLocator: fmt.Sprintf("%s · Row %d", row.locator, rowIdx+1),
						Quote:         truncateRune(firstNonEmptyString(matchedQuote, row.rawLine), 140),
						Confidence:    conf,
						BBoxes:        rowBoxes,
					})
					fieldBBoxes[pn] = rowBoxes
				}
			}

			payload.Children = append(payload.Children, ExtractedChildRecord{
				RelationName:     cs.RelationName,
				StepID:           fmt.Sprintf("%s_%d", cs.StepPrefix, rowIdx+1),
				RowIndex:         rowIdx,
				TargetObjectType: cs.TargetObjectType,
				TargetActionType: cs.TargetActionType,
				Fields:           fields,
				FieldCitations:   cits,
				RowBBoxes:        rowBoxes,
				CitationBBoxes:   fieldBBoxes,
				MinConfidence:    ComputeMinConfidence(cits),
			})
		}
	}
	if found > MaxSubgraphChildRows {
		warnings = append(warnings, droppedRowsWarning(found))
	}
	return payload, warnings
}

// droppedRowsWarning tells the reviewer that a draft lacks rows of the document. A draft with a warning is not
// committed automatically.
func droppedRowsWarning(found int) string {
	return fmt.Sprintf("文档中识别到 %d 行子明细，一份草案最多保留 %d 行，其余 %d 行未写入草案，请另行录入", found, MaxSubgraphChildRows, found-MaxSubgraphChildRows)
}

func inferSubgraphParentBindings(childAT *spec.ActionType, rootOT *spec.ObjectType, rootStepID string, explicit map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range explicit {
		out[k] = v
	}
	if len(out) > 0 || childAT == nil || rootOT == nil {
		return out
	}
	refToken := fmt.Sprintf("{{$batch.%s}}", rootStepID)
	for _, pn := range childAT.ParamOrder {
		p := childAT.Parameters[pn]
		if p != nil && p.Type.Kind == spec.KindObjectRef && strings.EqualFold(p.Type.ObjectType, rootOT.APIName) {
			out[pn] = refToken
			break
		}
	}
	return out
}

func parseDocumentTableRows(chunks []ChunkRecord) []parsedTableRow {
	var out []parsedTableRow
	for _, ch := range chunks {
		page := maxInt(ch.PageNumber, 1)
		loc := ch.SourceLocator
		if strings.TrimSpace(loc) == "" {
			loc = fmt.Sprintf("Page %d", page)
		}
		lines := strings.Split(ch.Content, "\n")
		var headers []string
		for i := 0; i < len(lines); i++ {
			ln := strings.TrimSpace(lines[i])
			if ln == "" {
				headers = nil
				continue
			}
			// Strategy A: Markdown pipe table `| colA | colB | ... |`
			if strings.Contains(ln, "|") {
				parts := splitPipeRow(ln)
				if len(parts) < 2 {
					continue
				}
				if isMarkdownSeparatorRow(parts) {
					continue
				}
				if len(headers) == 0 {
					// Peek ahead: if next line is separator OR line looks like header labels, treat as header.
					if i+1 < len(lines) && isMarkdownSeparatorRow(splitPipeRow(strings.TrimSpace(lines[i+1]))) {
						headers = parts
						continue
					}
					if looksLikeHeaderRow(parts) {
						headers = parts
						continue
					}
				}
				if len(headers) > 0 {
					cells := map[string]string{}
					for ci := 0; ci < len(headers) && ci < len(parts); ci++ {
						cells[strings.TrimSpace(headers[ci])] = strings.TrimSpace(parts[ci])
					}
					out = append(out, parsedTableRow{
						cells:      cells,
						rawLine:    ln,
						pageNumber: page,
						locator:    loc,
						chunkBox:   ch.BBoxes,
					})
					continue
				}
			}
			// Strategy B: Inline key=value / key: value comma/semicolon bullet line items (e.g. "- lineId: L1, item: Bolt, qty: 2, amount: 100")
			trimmedBullet := strings.TrimSpace(strings.TrimLeft(ln, "-*•0123456789.) "))
			if strings.ContainsAny(trimmedBullet, ",;，；") && strings.ContainsAny(trimmedBullet, ":：=") {
				segs := splitItemSegments(trimmedBullet)
				if len(segs) >= 2 {
					cells := map[string]string{}
					for _, seg := range segs {
						idx := strings.IndexAny(seg, ":：=")
						if idx <= 0 {
							continue
						}
						k := strings.TrimSpace(seg[:idx])
						v := strings.TrimSpace(seg[idx+1:])
						if strings.HasPrefix(seg[idx:], "：") {
							v = strings.TrimSpace(seg[idx+len("："):])
						}
						if k != "" && v != "" {
							cells[k] = v
						}
					}
					if len(cells) >= 2 {
						out = append(out, parsedTableRow{
							cells:      cells,
							rawLine:    ln,
							pageNumber: page,
							locator:    loc,
							chunkBox:   ch.BBoxes,
						})
					}
				}
			}
		}
	}
	return out
}

func splitPipeRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	raw := strings.Split(s, "|")
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

func isMarkdownSeparatorRow(parts []string) bool {
	if len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		trimmed := strings.Trim(p, "-: ")
		if trimmed != "" || !strings.Contains(p, "-") {
			return false
		}
	}
	return true
}

func looksLikeHeaderRow(parts []string) bool {
	numCount := 0
	for _, p := range parts {
		if _, err := strconv.ParseFloat(strings.ReplaceAll(p, ",", ""), 64); err == nil {
			numCount++
		}
	}
	return numCount == 0
}

func splitItemSegments(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == '，' || r == '；'
	})
}

func matchesAnyAlias(colHeader string, aliases []string) bool {
	normCol := normalizeHeaderToken(colHeader)
	if normCol == "" {
		return false
	}
	for _, al := range aliases {
		normAl := normalizeHeaderToken(al)
		if normAl == "" {
			continue
		}
		if normCol == normAl || strings.Contains(normCol, normAl) || strings.Contains(normAl, normCol) {
			return true
		}
	}
	return false
}

func normalizeHeaderToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	repl := strings.NewReplacer("_", "", "-", "", " ", "", "（", "", "）", "", "(", "", ")", "")
	return repl.Replace(s)
}

func deriveRowBBoxFromCitations(cits []FieldCitation, rowIdx int) []CitationBBox {
	for _, c := range cits {
		if len(c.BBoxes) > 0 {
			return append([]CitationBBox(nil), c.BBoxes...)
		}
	}
	page := 1
	for _, c := range cits {
		if c.PageNumber > 0 {
			page = c.PageNumber
			break
		}
	}
	y := clamp01(0.26 + float64(rowIdx%10)*0.068)
	return []CitationBBox{{Page: page, X: 0.06, Y: round4(y), W: 0.88, H: 0.055}}
}

func isBlankValue(v any) bool {
	if v == nil {
		return true
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s) == ""
	}
	return false
}

func firstNonEmptyString(vals ...string) string {
	for _, s := range vals {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func bytesPrefixPDF(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	limit := len(data)
	if limit > 1024 {
		limit = 1024
	}
	return strings.Contains(string(data[:limit]), "%PDF-")
}
