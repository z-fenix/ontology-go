package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/anthropics/anthropic-sdk-go"
	aopt "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/ledongthuc/pdf"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

const (
	// VisionModeLive requires a configured live OpenAI/Anthropic Vision LLM (strictly returns 503 if unset).
	VisionModeLive = "live"
	// VisionModeReplay is an explicit opt-in deterministic multimodal extraction mode (X-AI-Provider-Mode: replay).
	VisionModeReplay = "replay"
	// HeaderAIProviderMode selects live vs replay execution explicitly per request.
	HeaderAIProviderMode = "X-AI-Provider-Mode"

	// MaxMultimodalBlocksPerCall caps inline visual media blocks per governed LLM invocation.
	MaxMultimodalBlocksPerCall = 4
	// MaxMultimodalFileBytes caps each governed multimodal image or PDF file at 10 MiB.
	MaxMultimodalFileBytes = 10 << 20
	// MinMultimodalPDFMaxPages / MaxMultimodalPDFMaxPages bound PDF page limits for vision calls.
	MinMultimodalPDFMaxPages     = 1
	MaxMultimodalPDFMaxPages     = 20
	DefaultMultimodalPDFMaxPages = 20
)

var rePDFPageObject = regexp.MustCompile(`/Type\s*/Page\b`)

// NormalizeMultimodalMIME normalizes declared MIME, filename extension, or magic bytes into the
// zero-CGO native multimodal allowlist: image/png, image/jpeg, image/webp, image/gif, application/pdf.
func NormalizeMultimodalMIME(mimeType, filename string, data []byte) (string, bool) {
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	if idx := strings.Index(mt, ";"); idx >= 0 {
		mt = strings.TrimSpace(mt[:idx])
	}
	switch mt {
	case "image/jpg":
		mt = "image/jpeg"
	case "image/png", "image/jpeg", "image/webp", "image/gif", "application/pdf":
		return mt, true
	}
	if len(data) >= 4 {
		if bytes.HasPrefix(data, []byte("%PDF-")) {
			return "application/pdf", true
		}
		if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}) {
			return "image/png", true
		}
		if data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff {
			return "image/jpeg", true
		}
		if bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a")) {
			return "image/gif", true
		}
		if len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
			return "image/webp", true
		}
	}
	ext := strings.ToLower(strings.TrimSpace(filename))
	switch {
	case strings.HasSuffix(ext, ".png"):
		return "image/png", true
	case strings.HasSuffix(ext, ".jpg"), strings.HasSuffix(ext, ".jpeg"):
		return "image/jpeg", true
	case strings.HasSuffix(ext, ".webp"):
		return "image/webp", true
	case strings.HasSuffix(ext, ".gif"):
		return "image/gif", true
	case strings.HasSuffix(ext, ".pdf"):
		return "application/pdf", true
	}
	return "", false
}

// InspectPDFPages counts the number of pages in a PDF document using pure Go (CGO_ENABLED=0).
func InspectPDFPages(data []byte) (pages int, err error) {
	if len(data) < 5 || !bytes.HasPrefix(data, []byte("%PDF-")) {
		return 0, errors.New("data does not start with %PDF- header")
	}
	defer func() {
		if rec := recover(); rec != nil {
			if n := len(rePDFPageObject.FindAll(data, -1)); n > 0 {
				pages, err = n, nil
				return
			}
			pages, err = 0, fmt.Errorf("invalid PDF structure: %v", rec)
		}
	}()
	r, rerr := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if rerr == nil && r != nil {
		if n := r.NumPage(); n > 0 {
			return n, nil
		}
	}
	if n := len(rePDFPageObject.FindAll(data, -1)); n > 0 {
		return n, nil
	}
	if rerr != nil {
		return 0, rerr
	}
	return 0, errors.New("PDF contains 0 readable pages")
}

// FieldCitation records field-level provenance (page number, source locator, excerpt, confidence, optional visual bbox).
type FieldCitation struct {
	Field         string         `json:"field"`
	Value         any            `json:"value,omitempty"`
	PageNumber    int            `json:"pageNumber,omitempty"`
	SourceLocator string         `json:"sourceLocator"`
	Quote         string         `json:"quote,omitempty"`
	Confidence    float64        `json:"confidence"`
	BoundingBox   []int          `json:"boundingBox,omitempty"` // [x, y, w, h] in 0..1000 normalized coordinates
	BBoxes        []CitationBBox `json:"bboxes,omitempty"`      // normalized [0,1] top-left coordinates per page
}

// ExtractionDraft persists a Multimodal Vision structured extraction pending human review and Action commit.
type ExtractionDraft struct {
	ID                  string                     `json:"id"`
	OrgID               string                     `json:"orgId"`
	Ontology            string                     `json:"ontology"`
	MediaSetID          string                     `json:"mediaSetId"`
	DocumentID          string                     `json:"documentId"`
	DocumentVersion     int                        `json:"documentVersion"`
	PipelineID          string                     `json:"pipelineId,omitempty"`
	TargetObjectType    string                     `json:"targetObjectType,omitempty"`
	TargetActionType    string                     `json:"targetActionType"`
	ExtractionMode      string                     `json:"extractionMode"` // SINGLE | SUBGRAPH
	ProviderMode        string                     `json:"providerMode"`
	ProviderName        string                     `json:"providerName,omitempty"`
	ModelName           string                     `json:"modelName,omitempty"`
	Instructions        string                     `json:"instructions,omitempty"`
	ExtractedFields     map[string]any             `json:"extractedFields"`
	FieldCitations      []FieldCitation            `json:"fieldCitations"`
	CitationBBoxes      map[string][]CitationBBox  `json:"citationBboxes,omitempty"`
	SubgraphPayload     *SubgraphExtractionPayload `json:"subgraphPayload,omitempty"`
	ChildCitationBBoxes []ChildCitationBBoxEntry   `json:"childCitationBboxes,omitempty"`
	MinConfidence       float64                    `json:"minConfidence"`
	Warnings            []string                   `json:"warnings"`
	Status              string                     `json:"status"` // PENDING_REVIEW | AUTO_COMMITTED | SUBMITTED | REJECTED
	BoundAttachmentID   string                     `json:"boundAttachmentId,omitempty"`
	SubmittedActionRID  string                     `json:"submittedActionRid,omitempty"`
	ActionResponse      map[string]any             `json:"actionResponse,omitempty"`
	CreatedBy           string                     `json:"createdBy,omitempty"`
	Reviewer            string                     `json:"reviewer,omitempty"`
	ReviewNotes         string                     `json:"reviewNotes,omitempty"`
	CreatedAt           time.Time                  `json:"createdAt"`
	UpdatedAt           time.Time                  `json:"updatedAt"`
	SubmittedAt         *time.Time                 `json:"submittedAt,omitempty"`
}

// ExtractDraftRequest triggers Multimodal Vision structured extraction from a Media Set document.
type ExtractDraftRequest struct {
	MediaSetID        string             `json:"mediaSetId,omitempty"`
	DocumentID        string             `json:"documentId"`
	TargetObjectType  string             `json:"targetObjectType,omitempty"`
	TargetActionType  string             `json:"targetActionType"`
	ExtractionMode    string             `json:"extractionMode,omitempty"` // SINGLE (default) | SUBGRAPH
	SubgraphBlueprint *SubgraphBlueprint `json:"subgraphBlueprint,omitempty"`
	ProviderMode      string             `json:"providerMode,omitempty"` // live (default) | replay
	Model             string             `json:"model,omitempty"`
	Instructions      string             `json:"instructions,omitempty"`
}

// UpdateDraftRequest updates a PENDING_REVIEW draft during human verification or rejects it.
type UpdateDraftRequest struct {
	ExtractedFields  map[string]any             `json:"extractedFields,omitempty"`
	SubgraphPayload  *SubgraphExtractionPayload `json:"subgraphPayload,omitempty"`
	TargetActionType string                     `json:"targetActionType,omitempty"`
	ReviewNotes      string                     `json:"reviewNotes,omitempty"`
	Status           string                     `json:"status,omitempty"` // PENDING_REVIEW | REJECTED
}

// VisionExtractionOutput holds the raw output of VisionExtractor before persistence.
type VisionExtractionOutput struct {
	TargetObjectType    string
	TargetActionType    string
	ExtractionMode      string
	ProviderMode        string
	ProviderName        string
	ModelName           string
	Fields              map[string]any
	Citations           []FieldCitation
	SubgraphPayload     *SubgraphExtractionPayload
	ChildCitationBBoxes []ChildCitationBBoxEntry
	Warnings            []string
}

// VisionExtractor invokes a real OpenAI-compatible or Anthropic multimodal Vision LLM (or explicit replay mode).
// It NEVER silently degrades from live to replay: unconfigured live mode strictly returns HTTP 503.
type VisionExtractor struct {
	Provider   string // openai | anthropic
	BaseURL    string
	APIKeyRef  string
	Model      string
	SecretProv webhook.SecretProvider
	HTTP       *http.Client
}

// NewVisionExtractorFromEnv constructs a VisionExtractor from ONTO_VISION_* / ONTO_OPENAI_* / ONTO_ANTHROPIC_*.
func NewVisionExtractorFromEnv(secretProv webhook.SecretProvider) *VisionExtractor {
	provider := strings.ToLower(strings.TrimSpace(os.Getenv("ONTO_VISION_PROVIDER")))
	apiKey := strings.TrimSpace(os.Getenv("ONTO_VISION_API_KEY"))
	baseURL := strings.TrimSpace(os.Getenv("ONTO_VISION_URL"))
	model := strings.TrimSpace(os.Getenv("ONTO_VISION_MODEL"))

	if apiKey == "" {
		if k := strings.TrimSpace(os.Getenv("ONTO_OPENAI_API_KEY")); k != "" {
			apiKey = k
			if provider == "" {
				provider = "openai"
			}
			if baseURL == "" {
				baseURL = strings.TrimSpace(os.Getenv("ONTO_OPENAI_BASE_URL"))
			}
		} else if k := strings.TrimSpace(os.Getenv("ONTO_ANTHROPIC_API_KEY")); k != "" {
			apiKey = k
			if provider == "" {
				provider = "anthropic"
			}
			if baseURL == "" {
				baseURL = strings.TrimSpace(os.Getenv("ONTO_ANTHROPIC_BASE_URL"))
			}
		}
	}
	if provider == "" {
		provider = "openai"
	}
	if baseURL == "" {
		if provider == "anthropic" {
			baseURL = "https://api.anthropic.com"
		} else {
			baseURL = "https://api.openai.com"
		}
	}
	if model == "" {
		if provider == "anthropic" {
			model = "claude-sonnet-5-5"
		} else {
			model = "gpt-4o-mini"
		}
	}

	return &VisionExtractor{
		Provider:   provider,
		BaseURL:    strings.TrimRight(baseURL, "/"),
		APIKeyRef:  apiKey,
		Model:      model,
		SecretProv: secretProv,
		HTTP:       &http.Client{Timeout: visionTimeout},
	}
}

// Extract analyzes a Media Set document (image, PDF, or text chunks) against a target ActionType schema
// and returns structured field values with field-level page/region citations.
func (v *VisionExtractor) Extract(
	ctx context.Context,
	compiled *spec.CompiledOntology,
	doc *Document,
	chunks []ChunkRecord,
	rawBytes []byte,
	req ExtractDraftRequest,
) (*VisionExtractionOutput, error) {
	extMode, err := NormalizeExtractionMode(req.ExtractionMode)
	if err != nil {
		return nil, err
	}
	if extMode == ExtractionModeSubgraph {
		return v.ExtractSubgraph(ctx, compiled, doc, chunks, rawBytes, req)
	}
	if compiled == nil {
		return nil, apperr.BadRequest("ONTOLOGY_UNAVAILABLE", "compiled ontology schema is required for extraction")
	}
	actionName := strings.TrimSpace(req.TargetActionType)
	if actionName == "" {
		return nil, apperr.BadRequest("MISSING_TARGET_ACTION", "targetActionType is required")
	}
	at := compiled.ActionTypes[actionName]
	if at == nil {
		return nil, apperr.BadRequest("UNKNOWN_ACTION_TYPE", "action type %q not found in ontology %q", actionName, compiled.APIName)
	}

	targetOT := strings.TrimSpace(req.TargetObjectType)
	if targetOT == "" {
		targetOT = inferActionTargetObjectType(at)
	}
	var ot *spec.ObjectType
	if targetOT != "" {
		ot = compiled.ObjectTypes[targetOT]
	}

	mode := strings.ToLower(strings.TrimSpace(req.ProviderMode))
	if mode == "" {
		mode = VisionModeLive
	}
	switch mode {
	case VisionModeReplay:
		out := extractDeterministicReplay(at, ot, doc, chunks, req.Instructions)
		NormalizeFieldCitationBBoxes(out.Citations, chunks)
		return out, nil
	case VisionModeLive:
		if v == nil || strings.TrimSpace(v.APIKeyRef) == "" {
			return nil, apperr.New(
				http.StatusServiceUnavailable,
				"VISION_PROVIDER_NOT_CONFIGURED",
				"live Vision LLM provider is not configured (set ONTO_VISION_API_KEY / ONTO_OPENAI_API_KEY / ONTO_ANTHROPIC_API_KEY, or explicitly opt in with X-AI-Provider-Mode: replay)",
			)
		}
		out, err := v.extractLive(ctx, at, ot, doc, chunks, rawBytes, req)
		if err == nil && out != nil {
			NormalizeFieldCitationBBoxes(out.Citations, chunks)
		}
		return out, err
	default:
		return nil, apperr.BadRequest("INVALID_AI_PROVIDER_MODE", "X-AI-Provider-Mode must be 'live' or 'replay'; got %q", req.ProviderMode)
	}
}

func inferActionTargetObjectType(at *spec.ActionType) string {
	for _, r := range at.Rules {
		if r.ObjectType != "" {
			return r.ObjectType
		}
	}
	for _, pn := range at.ParamOrder {
		if p := at.Parameters[pn]; p != nil && p.Type.ObjectType != "" {
			return p.Type.ObjectType
		}
	}
	return ""
}

func (v *VisionExtractor) resolveAPIKey(ctx context.Context) (string, error) {
	key := strings.TrimSpace(v.APIKeyRef)
	if v.SecretProv != nil && (strings.HasPrefix(key, "vault://") || strings.HasPrefix(key, "env://")) {
		return v.SecretProv.Secret(ctx, key)
	}
	return key, nil
}

func (v *VisionExtractor) extractLive(
	ctx context.Context,
	at *spec.ActionType,
	ot *spec.ObjectType,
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
	prompt := buildVisionExtractionPrompt(at, ot, doc, chunks, req.Instructions)
	mimeType := doc.ContentType
	if mimeType == "" {
		mimeType = inferContentType(doc.FileExt)
	}
	var file *visionFile
	if mustBeSeen(doc, chunks) {
		// Documents from before files were kept yield their extracted text instead.
		if len(rawBytes) == 0 || isPDF(doc) && !bytes.Contains(rawBytes[:min(len(rawBytes), 1024)], []byte("%PDF-")) {
			return nil, apperr.New(http.StatusUnprocessableEntity, "DOCUMENT_CONTENT_MISSING",
				"document %s has pages without text and its file is not stored, so there is nothing to show the vision model; upload it again", doc.ID)
		}
		file = &visionFile{name: doc.Filename, mimeType: mimeType, data: base64.StdEncoding.EncodeToString(rawBytes)}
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
		return nil, apperr.New(http.StatusBadGateway, "VISION_LLM_FAILED", "vision extraction call failed: %v", err)
	}

	parsed, err := parseVisionJSONOutput(rawReply)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "VISION_OUTPUT_INVALID", "failed to parse structured JSON from vision model: %v", err)
	}
	fields := coerceExtractedFields(at, parsed.Fields)
	citations := parsed.Citations
	if citations == nil {
		citations = []FieldCitation{}
	}
	warnings := parsed.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	targetOT := ""
	if ot != nil {
		targetOT = ot.APIName
	}
	return &VisionExtractionOutput{
		TargetObjectType: targetOT,
		TargetActionType: at.APIName,
		ProviderMode:     VisionModeLive,
		ProviderName:     v.Provider,
		ModelName:        model,
		Fields:           fields,
		Citations:        citations,
		Warnings:         warnings,
	}, nil
}

// visionTimeout bounds one extraction call; reading a long scan takes minutes.
const visionTimeout = 5 * time.Minute

// visionFile is a document the model has to look at, with its content in base64.
type visionFile struct{ name, mimeType, data string }

func (f *visionFile) dataURI() string { return "data:" + f.mimeType + ";base64," + f.data }

func (f *visionFile) isPDF() bool { return f.mimeType == "application/pdf" }

func isPDF(doc *Document) bool { return strings.EqualFold(doc.FileExt, ".pdf") }

// mustBeSeen reports whether the text of doc is not all there is to it: an image,
// or a PDF with pages no text could be read from, such as a scan.
func mustBeSeen(doc *Document, chunks []ChunkRecord) bool {
	if IsImageExt(doc.FileExt) {
		return true
	}
	if !isPDF(doc) {
		return false
	}
	if doc.Metadata["needsVisionOCR"] == true {
		return true
	}
	withText := map[int]bool{}
	for _, c := range chunks {
		withText[c.PageNumber] = true
	}
	return len(withText) < doc.PageCount
}

const visionSystemPrompt = "You are a strict enterprise ontology document extraction engine. Return ONLY valid JSON matching the requested schema with field-level citations."

func (v *VisionExtractor) httpClient() *http.Client {
	if v.HTTP != nil {
		return v.HTTP
	}
	return &http.Client{Timeout: visionTimeout}
}

func (v *VisionExtractor) callOpenAIVision(ctx context.Context, apiKey, model, prompt string, file *visionFile) (string, error) {
	contentParts := []map[string]any{
		{"type": "text", "text": prompt},
	}
	switch {
	case file == nil:
	case file.isPDF():
		contentParts = append(contentParts, map[string]any{
			"type": "file",
			"file": map[string]any{"filename": file.name, "file_data": file.dataURI()},
		})
	default:
		contentParts = append(contentParts, map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": file.dataURI()},
		})
	}
	payload := map[string]any{
		"model":           model,
		"temperature":     0,
		"response_format": map[string]any{"type": "json_object"},
		"messages": []map[string]any{
			{"role": "system", "content": visionSystemPrompt},
			{"role": "user", "content": contentParts},
		},
	}
	body, _ := json.Marshal(payload)
	endpoint := v.BaseURL
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		if strings.HasSuffix(endpoint, "/v1") {
			endpoint += "/chat/completions"
		} else {
			endpoint += "/v1/chat/completions"
		}
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := v.httpClient().Do(httpReq)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("openai vision HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", errors.New("openai vision returned 0 choices")
	}
	return out.Choices[0].Message.Content, nil
}

func (v *VisionExtractor) callAnthropicVision(ctx context.Context, apiKey, model, prompt string, file *visionFile) (string, error) {
	base := strings.TrimRight(v.BaseURL, "/")
	base = strings.TrimSuffix(strings.TrimSuffix(base, "/messages"), "/v1")
	client := anthropic.NewClient(aopt.WithAPIKey(apiKey), aopt.WithBaseURL(base), aopt.WithHTTPClient(v.httpClient()))

	var content []anthropic.ContentBlockParamUnion
	switch {
	case file == nil:
	case file.isPDF():
		content = append(content, anthropic.NewDocumentBlock(anthropic.Base64PDFSourceParam{Data: file.data}))
	default:
		content = append(content, anthropic.NewImageBlockBase64(file.mimeType, file.data))
	}
	content = append(content, anthropic.NewTextBlock(prompt))
	msg, err := client.Messages.New(ctx, anthropic.MessageNewParams{
		Model:     model,
		MaxTokens: 16000,
		System:    []anthropic.TextBlockParam{{Text: visionSystemPrompt}},
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(content...)},
	})
	if err != nil {
		return "", err
	}
	switch msg.StopReason {
	case anthropic.StopReasonRefusal:
		return "", fmt.Errorf("model %s declined the document (category %q)", model, msg.StopDetails.Category)
	case anthropic.StopReasonMaxTokens:
		return "", fmt.Errorf("the answer of %s was cut off at %d tokens", model, msg.Usage.OutputTokens)
	}
	for _, block := range msg.Content {
		if t, ok := block.AsAny().(anthropic.TextBlock); ok && strings.TrimSpace(t.Text) != "" {
			return t.Text, nil
		}
	}
	return "", errors.New("anthropic vision returned no text block")
}

func buildVisionExtractionPrompt(at *spec.ActionType, ot *spec.ObjectType, doc *Document, chunks []ChunkRecord, instructions string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Extract structured parameters for Ontology ActionType %q (%s).\n", at.APIName, at.DisplayName)
	if ot != nil {
		fmt.Fprintf(&sb, "Target ObjectType: %q (%s, primaryKey=%s).\n", ot.APIName, ot.DisplayName, ot.PrimaryKey)
	}
	sb.WriteString("\nAction Parameter Schema:\n")
	for _, pn := range at.ParamOrder {
		p := at.Parameters[pn]
		if p == nil {
			continue
		}
		typeDesc := string(p.Type.Base)
		if p.Type.Kind == spec.KindObjectRef {
			typeDesc = "objectRef<" + p.Type.ObjectType + "> (provide object primary key string)"
		} else if p.Type.Kind == spec.KindObjectRefList {
			typeDesc = "objectRefList<" + p.Type.ObjectType + "> (array of primary key strings)"
		}
		reqStr := "optional"
		if p.Required {
			reqStr = "REQUIRED"
		}
		fmt.Fprintf(&sb, "- %s (%s, %s): %s", p.APIName, typeDesc, reqStr, p.DisplayName)
		if len(p.Constraints.Enum) > 0 {
			fmt.Fprintf(&sb, " | allowed enum: %v", p.Constraints.Enum)
		}
		if p.Constraints.Min != nil || p.Constraints.Max != nil {
			fmt.Fprintf(&sb, " | range: [%v, %v]", p.Constraints.Min, p.Constraints.Max)
		}
		sb.WriteString("\n")
	}
	if strings.TrimSpace(instructions) != "" {
		fmt.Fprintf(&sb, "\nAdditional User Instructions:\n%s\n", strings.TrimSpace(instructions))
	}
	fmt.Fprintf(&sb, "\nDocument Metadata: filename=%q, ext=%q, pages=%d\n", doc.Filename, doc.FileExt, doc.PageCount)
	if len(chunks) > 0 {
		sb.WriteString("\nDocument Chunks (cite pageNumber and sourceLocator verbatim):\n")
		for i, ch := range chunks {
			if i >= 12 {
				break
			}
			fmt.Fprintf(&sb, "--- [page=%d | locator=%s] ---\n%s\n", ch.PageNumber, ch.SourceLocator, ch.Content)
		}
	}
	sb.WriteString(`
Return ONLY valid JSON with this exact shape:
{
  "fields": { "<paramApiName>": <typedValue> },
  "citations": [
    {
      "field": "<paramApiName>",
      "value": <typedValue>,
      "pageNumber": 1,
      "sourceLocator": "第 1 页",
      "quote": "exact short excerpt from document",
      "confidence": 0.92
    }
  ],
  "warnings": ["optional review notes for low-confidence or missing fields"]
}`)
	return sb.String()
}

type rawVisionPayload struct {
	Fields    map[string]any  `json:"fields"`
	Citations []FieldCitation `json:"citations"`
	Warnings  []string        `json:"warnings"`
}

func parseVisionJSONOutput(raw string) (*rawVisionPayload, error) {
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
	var out rawVisionPayload
	if err := json.Unmarshal([]byte(cleaned), &out); err != nil {
		return nil, err
	}
	if out.Fields == nil {
		out.Fields = map[string]any{}
	}
	return &out, nil
}

// ============================================================================
// Deterministic Replay Multimodal Extractor (Explicit X-AI-Provider-Mode: replay)
// ============================================================================

var (
	reTailNumber  = regexp.MustCompile(`\b(?:9V-[A-Z0-9]{2,5}|B-\d{4}|N\d{3,5}[A-Z]{0,2})\b`)
	reWorkOrderID = regexp.MustCompile(`\bWO-[A-Z0-9-]{4,24}\b`)
	reOrderID     = regexp.MustCompile(`\b(?:ORD|PO|SO|REQ|INC|TCK|DOC)-[A-Z0-9-]{3,24}\b`)
	reNumberVal   = regexp.MustCompile(`[-+]?\d+(?:\.\d+)?`)
)

func extractDeterministicReplay(
	at *spec.ActionType,
	ot *spec.ObjectType,
	doc *Document,
	chunks []ChunkRecord,
	instructions string,
) *VisionExtractionOutput {
	fields := map[string]any{}
	citations := []FieldCitation{}
	warnings := []string{}
	isVisualAsset := IsImageExt(doc.FileExt) || (doc.Metadata != nil && doc.Metadata["needsVisionOCR"] == true)

	// Index lines across chunks for attributed citation lookup.
	type lineRec struct {
		text       string
		pageNumber int
		locator    string
	}
	var allLines []lineRec
	for _, ch := range chunks {
		for _, ln := range strings.Split(ch.Content, "\n") {
			t := strings.TrimSpace(ln)
			if t != "" {
				allLines = append(allLines, lineRec{
					text:       t,
					pageNumber: maxInt(ch.PageNumber, 1),
					locator:    ch.SourceLocator,
				})
			}
		}
	}
	if strings.TrimSpace(instructions) != "" {
		for _, ln := range strings.Split(instructions, "\n") {
			if t := strings.TrimSpace(ln); t != "" {
				allLines = append(allLines, lineRec{text: t, pageNumber: 1, locator: "补充指令"})
			}
		}
	}

	paramOrder := at.ParamOrder
	if len(paramOrder) == 0 {
		for k := range at.Parameters {
			paramOrder = append(paramOrder, k)
		}
	}

	for _, pn := range paramOrder {
		p := at.Parameters[pn]
		if p == nil {
			continue
		}
		aliases := buildParamAliases(p)
		var matchedVal any
		var citation *FieldCitation

		// Strategy 1: Explicit "Key: Value" or "中文名：值" line match in document chunks.
		for _, lr := range allLines {
			rawVal, ok := matchKeyValueLine(lr.text, aliases)
			if !ok {
				continue
			}
			coerced, valid := coerceSingleValue(p, rawVal)
			if !valid {
				continue
			}
			matchedVal = coerced
			citation = &FieldCitation{
				Field:         p.APIName,
				Value:         coerced,
				PageNumber:    lr.pageNumber,
				SourceLocator: lr.locator,
				Quote:         truncateRune(lr.text, 140),
				Confidence:    0.94,
			}
			break
		}

		// Strategy 2: Domain pattern matching (tailNumber, workOrderId, orderId, enum tokens, headings).
		if matchedVal == nil {
			lowerName := strings.ToLower(p.APIName)
			for _, lr := range allLines {
				switch {
				case strings.Contains(lowerName, "tail") || p.Type.ObjectType == "Aircraft":
					if m := reTailNumber.FindString(lr.text); m != "" {
						matchedVal = m
						citation = &FieldCitation{
							Field: p.APIName, Value: m, PageNumber: lr.pageNumber,
							SourceLocator: lr.locator, Quote: truncateRune(lr.text, 140), Confidence: 0.91,
						}
					}
				case strings.Contains(lowerName, "workorder") || p.Type.ObjectType == "WorkOrder":
					if m := reWorkOrderID.FindString(lr.text); m != "" {
						matchedVal = m
						citation = &FieldCitation{
							Field: p.APIName, Value: m, PageNumber: lr.pageNumber,
							SourceLocator: lr.locator, Quote: truncateRune(lr.text, 140), Confidence: 0.91,
						}
					}
				case strings.Contains(lowerName, "orderid") || strings.Contains(lowerName, "ticket") || strings.Contains(lowerName, "requestid"):
					if m := reOrderID.FindString(lr.text); m != "" {
						matchedVal = m
						citation = &FieldCitation{
							Field: p.APIName, Value: m, PageNumber: lr.pageNumber,
							SourceLocator: lr.locator, Quote: truncateRune(lr.text, 140), Confidence: 0.89,
						}
					}
				case len(p.Constraints.Enum) > 0:
					for _, ev := range p.Constraints.Enum {
						if strings.Contains(strings.ToUpper(lr.text), strings.ToUpper(ev)) {
							matchedVal = ev
							citation = &FieldCitation{
								Field: p.APIName, Value: ev, PageNumber: lr.pageNumber,
								SourceLocator: lr.locator, Quote: truncateRune(lr.text, 140), Confidence: 0.86,
							}
							break
						}
					}
				case (strings.Contains(lowerName, "summary") || strings.Contains(lowerName, "title")) && strings.HasPrefix(lr.text, "#"):
					cleaned := strings.TrimSpace(strings.TrimLeft(lr.text, "#"))
					if cleaned != "" {
						matchedVal = cleaned
						citation = &FieldCitation{
							Field: p.APIName, Value: cleaned, PageNumber: lr.pageNumber,
							SourceLocator: lr.locator, Quote: truncateRune(lr.text, 140), Confidence: 0.88,
						}
					}
				}
				if matchedVal != nil {
					break
				}
			}
		}

		// Strategy 3: Bound object PK fallback for matching objectRef parameter.
		if matchedVal == nil && doc.ObjectType != "" && doc.ObjectPK != "" {
			if p.Type.Kind == spec.KindObjectRef && strings.EqualFold(p.Type.ObjectType, doc.ObjectType) {
				matchedVal = doc.ObjectPK
				citation = &FieldCitation{
					Field: p.APIName, Value: doc.ObjectPK, PageNumber: 1,
					SourceLocator: "文档对象绑定元数据", Quote: fmt.Sprintf("%s/%s", doc.ObjectType, doc.ObjectPK), Confidence: 0.97,
				}
			}
		}

		// Strategy 4: Summary/Description fallback from filename or first non-heading chunk content.
		if matchedVal == nil {
			lowerName := strings.ToLower(p.APIName)
			if strings.Contains(lowerName, "description") || strings.Contains(lowerName, "note") || strings.Contains(lowerName, "reason") || strings.Contains(lowerName, "remark") {
				if len(chunks) > 0 {
					excerpt := truncateRune(strings.TrimSpace(chunks[0].Content), 240)
					matchedVal = excerpt
					citation = &FieldCitation{
						Field: p.APIName, Value: excerpt, PageNumber: maxInt(chunks[0].PageNumber, 1),
						SourceLocator: chunks[0].SourceLocator, Quote: truncateRune(excerpt, 120), Confidence: 0.78,
					}
				}
			} else if strings.Contains(lowerName, "summary") || strings.Contains(lowerName, "title") {
				base := strings.TrimSuffix(doc.Filename, doc.FileExt)
				base = strings.NewReplacer("-", " ", "_", " ").Replace(base)
				if base != "" {
					val := fmt.Sprintf("Extracted from %s", base)
					matchedVal = val
					loc := "文档标题/文件名"
					var bbox []int
					if isVisualAsset {
						loc = "视觉页面 1 (Header Region)"
						bbox = []int{60, 40, 880, 110}
					}
					citation = &FieldCitation{
						Field: p.APIName, Value: val, PageNumber: 1,
						SourceLocator: loc, Quote: doc.Filename, Confidence: 0.76, BoundingBox: bbox,
					}
				}
			}
		}

		// Strategy 5: Default or schema-compliant placeholder for REQUIRED fields (explicitly warned for reviewer!).
		if matchedVal == nil && p.Default != nil {
			matchedVal = p.Default
			citation = &FieldCitation{
				Field: p.APIName, Value: p.Default, PageNumber: 1,
				SourceLocator: "Action Schema 默认值", Quote: fmt.Sprintf("default=%v", p.Default), Confidence: 0.70,
			}
		} else if matchedVal == nil && p.Required {
			placeholder := synthesizeRequiredDefault(p, doc)
			if placeholder != nil {
				matchedVal = placeholder
				loc := "待人工核对补全"
				var bbox []int
				if isVisualAsset {
					loc = "视觉页面 1 (待核对区域)"
					bbox = []int{100, 180, 780, 140}
				}
				citation = &FieldCitation{
					Field: p.APIName, Value: placeholder, PageNumber: 1,
					SourceLocator: loc, Quote: "未在原文显式命中，已按 Schema 预填供人工核对", Confidence: 0.52, BoundingBox: bbox,
				}
				labelPart := ""
				if strings.TrimSpace(p.DisplayName) != "" {
					labelPart = fmt.Sprintf(" (%s)", strings.TrimSpace(p.DisplayName))
				}
				warnings = append(warnings, fmt.Sprintf("字段 %q%s 置信度较低 (0.52)，请在提交 Action 前人工核对确认", p.APIName, labelPart))
			}
		}

		if matchedVal != nil {
			fields[p.APIName] = matchedVal
			if citation != nil {
				if isVisualAsset && len(citation.BoundingBox) == 0 {
					citation.BoundingBox = []int{80, 120 + len(citations)*90, 820, 80}
				}
				citations = append(citations, *citation)
			}
		}
	}

	if isVisualAsset {
		warnings = append(warnings, "当前使用显式 replay 确定性视觉抽取演练模式；配置 live Vision LLM 后可直接识别图像与扫描件像素文字")
	}

	targetOT := ""
	if ot != nil {
		targetOT = ot.APIName
	}
	return &VisionExtractionOutput{
		TargetObjectType: targetOT,
		TargetActionType: at.APIName,
		ProviderMode:     VisionModeReplay,
		ProviderName:     "deterministic-replay",
		ModelName:        "vision-replay-v1",
		Fields:           fields,
		Citations:        citations,
		Warnings:         warnings,
	}
}

func buildParamAliases(p *spec.ActionParam) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(strings.ToLower(s))
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	add(p.APIName)
	add(p.DisplayName)
	for _, loc := range p.I18n {
		add(loc.DisplayName)
	}
	// Add common camelCase split & bilingual synonyms.
	lower := strings.ToLower(p.APIName)
	switch {
	case strings.Contains(lower, "tail") || p.Type.ObjectType == "Aircraft":
		add("tailnumber")
		add("tail number")
		add("aircraft")
		add("机号")
		add("注册号")
		add("飞机")
	case strings.Contains(lower, "summary") || strings.Contains(lower, "title"):
		add("summary")
		add("title")
		add("摘要")
		add("标题")
		add("故障摘要")
		add("工单摘要")
	case strings.Contains(lower, "description"):
		add("description")
		add("详情")
		add("描述")
		add("故障描述")
	case strings.Contains(lower, "priority"):
		add("priority")
		add("优先级")
		add("紧急程度")
	case strings.Contains(lower, "cost") || strings.Contains(lower, "amount"):
		add("estimated cost")
		add("cost")
		add("amount")
		add("预估费用")
		add("费用")
		add("金额")
	case strings.Contains(lower, "status"):
		add("status")
		add("状态")
	case strings.Contains(lower, "technician") || strings.Contains(lower, "assignee"):
		add("technician")
		add("assignee")
		add("技师")
		add("负责人")
	case strings.Contains(lower, "due"):
		add("dueat")
		add("due date")
		add("截止时间")
		add("计划完成时间")
	}
	return out
}

func matchKeyValueLine(line string, aliases []string) (string, bool) {
	cleaned := strings.TrimSpace(strings.TrimLeft(line, "-*• "))
	cleaned = strings.ReplaceAll(cleaned, "**", "")
	sepIdx := strings.IndexAny(cleaned, ":：=")
	if sepIdx <= 0 {
		return "", false
	}
	_, sepLen := utf8.DecodeRuneInString(cleaned[sepIdx:])
	keyPart := strings.ToLower(strings.TrimSpace(cleaned[:sepIdx]))
	valPart := strings.TrimSpace(cleaned[sepIdx+sepLen:])
	if valPart == "" {
		return "", false
	}
	for _, alias := range aliases {
		if keyPart == alias || strings.Contains(keyPart, alias) {
			return valPart, true
		}
	}
	return "", false
}

func coerceExtractedFields(at *spec.ActionType, raw map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range raw {
		p := at.Parameters[k]
		if p == nil {
			out[k] = v
			continue
		}
		if coerced, ok := coerceSingleValue(p, v); ok {
			out[k] = coerced
		} else {
			out[k] = v
		}
	}
	return out
}

func coerceSingleValue(p *spec.ActionParam, raw any) (any, bool) {
	if raw == nil {
		return nil, false
	}
	if p.Type.Kind == spec.KindObjectRef {
		s := strings.TrimSpace(fmt.Sprint(raw))
		if s == "" {
			return nil, false
		}
		return s, true
	}
	if p.Type.Kind == spec.KindObjectRefList {
		switch tv := raw.(type) {
		case []any:
			return tv, len(tv) > 0
		case []string:
			return tv, len(tv) > 0
		default:
			parts := strings.Split(fmt.Sprint(raw), ",")
			out := []string{}
			for _, pt := range parts {
				if pt = strings.TrimSpace(pt); pt != "" {
					out = append(out, pt)
				}
			}
			return out, len(out) > 0
		}
	}
	switch p.Type.Base {
	case spec.TInteger, spec.TLong:
		switch tv := raw.(type) {
		case float64:
			return int64(tv), true
		case int:
			return int64(tv), true
		case int64:
			return tv, true
		default:
			m := reNumberVal.FindString(fmt.Sprint(raw))
			if m == "" {
				return nil, false
			}
			f, err := strconv.ParseFloat(m, 64)
			if err != nil {
				return nil, false
			}
			n := int64(f)
			if p.Constraints.Min != nil && float64(n) < *p.Constraints.Min {
				return nil, false
			}
			if p.Constraints.Max != nil && float64(n) > *p.Constraints.Max {
				return nil, false
			}
			return n, true
		}
	case spec.TDouble, spec.TDecimal:
		switch tv := raw.(type) {
		case float64:
			return tv, true
		default:
			s := strings.ReplaceAll(fmt.Sprint(raw), ",", "")
			m := reNumberVal.FindString(s)
			if m == "" {
				return nil, false
			}
			f, err := strconv.ParseFloat(m, 64)
			if err != nil {
				return nil, false
			}
			return f, true
		}
	case spec.TBoolean:
		switch tv := raw.(type) {
		case bool:
			return tv, true
		default:
			ls := strings.ToLower(strings.TrimSpace(fmt.Sprint(raw)))
			if ls == "true" || ls == "yes" || ls == "1" || ls == "是" {
				return true, true
			}
			if ls == "false" || ls == "no" || ls == "0" || ls == "否" {
				return false, true
			}
			return nil, false
		}
	default:
		s := strings.TrimSpace(fmt.Sprint(raw))
		if s == "" {
			return nil, false
		}
		if len(p.Constraints.Enum) > 0 {
			for _, ev := range p.Constraints.Enum {
				if strings.EqualFold(s, ev) {
					return ev, true
				}
			}
		}
		return s, true
	}
}

func synthesizeRequiredDefault(p *spec.ActionParam, doc *Document) any {
	if len(p.Constraints.Enum) > 0 {
		return p.Constraints.Enum[0]
	}
	if p.Type.Kind == spec.KindObjectRef {
		if doc.ObjectPK != "" && strings.EqualFold(doc.ObjectType, p.Type.ObjectType) {
			return doc.ObjectPK
		}
		if p.Type.ObjectType == "Aircraft" {
			return "9V-SKA"
		}
		return ""
	}
	switch p.Type.Base {
	case spec.TInteger, spec.TLong:
		if p.Constraints.Min != nil {
			return int64(*p.Constraints.Min)
		}
		return int64(2)
	case spec.TDouble, spec.TDecimal:
		if p.Constraints.Min != nil {
			return *p.Constraints.Min
		}
		return 0.0
	case spec.TBoolean:
		return false
	case spec.TTimestamp:
		return time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	case spec.TDate:
		return time.Now().UTC().Format("2006-01-02")
	default:
		return fmt.Sprintf("[Review] %s", doc.Filename)
	}
}

func truncateRune(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ============================================================================
// Extraction Draft PostgreSQL Persistence (Strict PG 19 Tenant RLS)
// ============================================================================

func encodeBase64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

const extractionDraftSelectCols = `
id, org_id, ontology, media_set_id, document_id, document_version, pipeline_id,
target_object_type, target_action_type, extraction_mode, provider_mode, provider_name, model_name, instructions,
extracted_fields, field_citations, citation_bboxes, subgraph_payload, child_citation_bboxes, min_confidence, warnings, status, bound_attachment_id,
submitted_action_rid, action_response, created_by, reviewer, review_notes,
created_at, updated_at, submitted_at`

func scanExtractionDraft(row pgx.Row) (ExtractionDraft, error) {
	var out ExtractionDraft
	var outFieldsRaw, outCitationsRaw, outBBoxesRaw, outSubgraphRaw, outChildBBoxesRaw, outActionRespRaw []byte
	err := row.Scan(
		&out.ID, &out.OrgID, &out.Ontology, &out.MediaSetID, &out.DocumentID, &out.DocumentVersion, &out.PipelineID,
		&out.TargetObjectType, &out.TargetActionType, &out.ExtractionMode, &out.ProviderMode, &out.ProviderName, &out.ModelName,
		&out.Instructions, &outFieldsRaw, &outCitationsRaw, &outBBoxesRaw, &outSubgraphRaw, &outChildBBoxesRaw, &out.MinConfidence, &out.Warnings, &out.Status,
		&out.BoundAttachmentID, &out.SubmittedActionRID, &outActionRespRaw, &out.CreatedBy, &out.Reviewer,
		&out.ReviewNotes, &out.CreatedAt, &out.UpdatedAt, &out.SubmittedAt,
	)
	if err != nil {
		return out, err
	}
	if out.ExtractionMode == "" {
		out.ExtractionMode = ExtractionModeSingle
	}
	decodeDraftJSON(&out, outFieldsRaw, outCitationsRaw, outBBoxesRaw, outSubgraphRaw, outChildBBoxesRaw, outActionRespRaw)
	return out, nil
}

// NormalizeFieldCitationBBoxes populates normalized [0,1] BBoxes on each citation (converting legacy
// [0..1000] BoundingBox arrays or inheriting from matching PDF chunks) and returns a field-keyed map.
func NormalizeFieldCitationBBoxes(citations []FieldCitation, chunks []ChunkRecord) map[string][]CitationBBox {
	out := map[string][]CitationBBox{}
	for i := range citations {
		c := &citations[i]
		page := c.PageNumber
		if page <= 0 {
			page = 1
		}
		if len(c.BBoxes) == 0 && len(c.BoundingBox) == 4 {
			x := clamp01(float64(c.BoundingBox[0]) / 1000.0)
			y := clamp01(float64(c.BoundingBox[1]) / 1000.0)
			w := clamp01(float64(c.BoundingBox[2]) / 1000.0)
			h := clamp01(float64(c.BoundingBox[3]) / 1000.0)
			if w > 0 && h > 0 {
				c.BBoxes = []CitationBBox{{Page: page, X: round4(x), Y: round4(y), W: round4(w), H: round4(h)}}
			}
		}
		if len(c.BBoxes) == 0 && len(chunks) > 0 {
			needle := strings.ToLower(strings.TrimSpace(c.Quote))
			if needle == "" && c.Value != nil {
				needle = strings.ToLower(strings.TrimSpace(fmt.Sprint(c.Value)))
			}
			for _, ch := range chunks {
				if len(ch.BBoxes) == 0 {
					continue
				}
				if c.PageNumber > 0 && ch.PageNumber > 0 && ch.PageNumber != c.PageNumber {
					continue
				}
				if needle == "" || strings.Contains(strings.ToLower(ch.Content), needle) {
					c.BBoxes = append([]CitationBBox(nil), ch.BBoxes...)
					if c.PageNumber == 0 && ch.PageNumber > 0 {
						c.PageNumber = ch.PageNumber
					}
					break
				}
			}
		}
		if len(c.BBoxes) > 0 && c.Field != "" {
			out[c.Field] = c.BBoxes
		}
	}
	return out
}

// CreateExtractionDraft persists a newly generated Vision extraction draft.
func (s *Store) CreateExtractionDraft(ctx context.Context, draft ExtractionDraft) (*ExtractionDraft, error) {
	orgID := tenant.OrgFrom(ctx)
	if draft.ID == "" {
		draft.ID = "draft_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if draft.Status == "" {
		draft.Status = "PENDING_REVIEW"
	}
	if draft.ExtractionMode == "" {
		draft.ExtractionMode = ExtractionModeSingle
	}
	if draft.ExtractedFields == nil {
		draft.ExtractedFields = map[string]any{}
	}
	if draft.FieldCitations == nil {
		draft.FieldCitations = []FieldCitation{}
	}
	if draft.Warnings == nil {
		draft.Warnings = []string{}
	}
	if draft.MinConfidence == 0 && (len(draft.FieldCitations) > 0 || draft.SubgraphPayload != nil) {
		draft.MinConfidence = ComputeSubgraphMinConfidence(draft.FieldCitations, draft.SubgraphPayload)
	}
	if len(draft.CitationBBoxes) == 0 && len(draft.FieldCitations) > 0 {
		draft.CitationBBoxes = NormalizeFieldCitationBBoxes(draft.FieldCitations, nil)
	}
	if draft.CitationBBoxes == nil {
		draft.CitationBBoxes = map[string][]CitationBBox{}
	}
	if len(draft.ChildCitationBBoxes) == 0 && draft.SubgraphPayload != nil {
		draft.ChildCitationBBoxes = BuildChildCitationBBoxEntries(draft.SubgraphPayload)
	}
	fieldsJSON, _ := json.Marshal(draft.ExtractedFields)
	citationsJSON, _ := json.Marshal(draft.FieldCitations)
	bboxesJSON, _ := json.Marshal(draft.CitationBBoxes)
	subgraphJSON := "{}"
	if draft.SubgraphPayload != nil {
		if b, merr := json.Marshal(draft.SubgraphPayload); merr == nil {
			subgraphJSON = string(b)
		}
	}
	childBBoxesJSON := "[]"
	if len(draft.ChildCitationBBoxes) > 0 {
		if b, merr := json.Marshal(draft.ChildCitationBBoxes); merr == nil {
			childBBoxesJSON = string(b)
		}
	}

	var out ExtractionDraft
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		out, serr = scanExtractionDraft(tx.QueryRow(ctx, `
INSERT INTO media.extraction_draft
  (id, org_id, ontology, media_set_id, document_id, document_version, pipeline_id,
   target_object_type, target_action_type, extraction_mode, provider_mode, provider_name, model_name, instructions,
   extracted_fields, field_citations, citation_bboxes, subgraph_payload, child_citation_bboxes, min_confidence, warnings, status, bound_attachment_id, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15::jsonb, $16::jsonb, $17::jsonb, $18::jsonb, $19::jsonb, $20, $21, $22, $23, $24)
RETURNING `+extractionDraftSelectCols,
			draft.ID, orgID, draft.Ontology, draft.MediaSetID, draft.DocumentID, maxInt(draft.DocumentVersion, 1),
			draft.PipelineID, draft.TargetObjectType, draft.TargetActionType, draft.ExtractionMode, draft.ProviderMode, draft.ProviderName,
			draft.ModelName, draft.Instructions, string(fieldsJSON), string(citationsJSON), string(bboxesJSON), subgraphJSON, childBBoxesJSON, draft.MinConfidence,
			draft.Warnings, draft.Status, draft.BoundAttachmentID, draft.CreatedBy,
		))
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// GetExtractionDraft retrieves a single extraction draft by ID in the active tenant & ontology.
func (s *Store) GetExtractionDraft(ctx context.Context, ontology, draftID string) (*ExtractionDraft, error) {
	orgID := tenant.OrgFrom(ctx)
	var out ExtractionDraft
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		out, serr = scanExtractionDraft(tx.QueryRow(ctx, `
SELECT `+extractionDraftSelectCols+`
FROM media.extraction_draft
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, draftID))
		return serr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "EXTRACTION_DRAFT_NOT_FOUND", "extraction draft %q not found", draftID)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ListExtractionDrafts lists extraction drafts in the active tenant & ontology with optional filters.
func (s *Store) ListExtractionDrafts(ctx context.Context, ontology, mediaSetID, documentID, status string, limit int) ([]ExtractionDraft, error) {
	orgID := tenant.OrgFrom(ctx)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []ExtractionDraft{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+extractionDraftSelectCols+`
FROM media.extraction_draft
WHERE org_id = $1 AND ontology = $2
  AND ($3 = '' OR media_set_id = $3)
  AND ($4 = '' OR document_id = $4)
  AND ($5 = '' OR status = $5)
ORDER BY created_at DESC
LIMIT $6`, orgID, ontology, mediaSetID, documentID, status, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, serr := scanExtractionDraft(rows)
			if serr != nil {
				return serr
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

// UpdateExtractionDraft saves human edits / reviewer notes or marks a PENDING_REVIEW draft as REJECTED.
func (s *Store) UpdateExtractionDraft(ctx context.Context, ontology, draftID, reviewer string, req UpdateDraftRequest) (*ExtractionDraft, error) {
	orgID := tenant.OrgFrom(ctx)
	if req.Status != "" && req.Status != "PENDING_REVIEW" && req.Status != "REJECTED" {
		return nil, apperr.BadRequest("INVALID_DRAFT_STATUS", "status must be PENDING_REVIEW or REJECTED; use /commit to submit")
	}
	var out ExtractionDraft
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var curStatus, curAction, curNotes string
		var curFields, curSubgraph, curChildBBoxes []byte
		err := tx.QueryRow(ctx, `
SELECT status, target_action_type, review_notes, extracted_fields, subgraph_payload, child_citation_bboxes
FROM media.extraction_draft
WHERE org_id = $1 AND ontology = $2 AND id = $3
FOR UPDATE`, orgID, ontology, draftID).Scan(&curStatus, &curAction, &curNotes, &curFields, &curSubgraph, &curChildBBoxes)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "EXTRACTION_DRAFT_NOT_FOUND", "extraction draft %q not found", draftID)
		}
		if err != nil {
			return err
		}
		if curStatus == "SUBMITTED" || curStatus == "AUTO_COMMITTED" {
			return apperr.New(http.StatusConflict, "DRAFT_ALREADY_SUBMITTED", "extraction draft %q has already been submitted via action-service", draftID)
		}
		nextStatus := curStatus
		if req.Status != "" {
			nextStatus = req.Status
		}
		nextAction := curAction
		if strings.TrimSpace(req.TargetActionType) != "" {
			nextAction = strings.TrimSpace(req.TargetActionType)
		}
		nextNotes := curNotes
		if req.ReviewNotes != "" {
			nextNotes = req.ReviewNotes
		}
		nextFields := curFields
		if req.ExtractedFields != nil {
			b, merr := json.Marshal(req.ExtractedFields)
			if merr != nil {
				return merr
			}
			nextFields = b
		}
		nextSubgraph := curSubgraph
		nextChildBBoxes := curChildBBoxes
		if req.SubgraphPayload != nil {
			b, merr := json.Marshal(req.SubgraphPayload)
			if merr != nil {
				return merr
			}
			nextSubgraph = b
			if cb, cerr := json.Marshal(BuildChildCitationBBoxEntries(req.SubgraphPayload)); cerr == nil {
				nextChildBBoxes = cb
			}
		}
		if len(nextSubgraph) == 0 {
			nextSubgraph = []byte("{}")
		}
		if len(nextChildBBoxes) == 0 {
			nextChildBBoxes = []byte("[]")
		}
		var serr error
		out, serr = scanExtractionDraft(tx.QueryRow(ctx, `
UPDATE media.extraction_draft
SET extracted_fields = $4::jsonb,
    subgraph_payload = $5::jsonb,
    child_citation_bboxes = $6::jsonb,
    target_action_type = $7,
    review_notes = $8,
    status = $9,
    reviewer = $10,
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING `+extractionDraftSelectCols,
			orgID, ontology, draftID, string(nextFields), string(nextSubgraph), string(nextChildBBoxes), nextAction, nextNotes, nextStatus, reviewer,
		))
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// AppendDraftWarning records an additional pipeline warning on a PENDING_REVIEW draft.
func (s *Store) AppendDraftWarning(ctx context.Context, ontology, draftID, warning string) (*ExtractionDraft, error) {
	orgID := tenant.OrgFrom(ctx)
	var out ExtractionDraft
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		out, serr = scanExtractionDraft(tx.QueryRow(ctx, `
UPDATE media.extraction_draft
SET warnings = array_append(warnings, $4),
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING `+extractionDraftSelectCols, orgID, ontology, draftID, warning))
		return serr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "EXTRACTION_DRAFT_NOT_FOUND", "extraction draft %q not found", draftID)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// MarkDraftSubmitted records the Action execution RID and response once action-service accepts a human-reviewed commit.
func (s *Store) MarkDraftSubmitted(
	ctx context.Context,
	ontology, draftID, reviewer, reviewNotes, actionRID string,
	finalFields map[string]any,
	actionResp map[string]any,
) (*ExtractionDraft, error) {
	return s.MarkDraftCommitResult(ctx, ontology, draftID, "SUBMITTED", reviewer, reviewNotes, actionRID, "", finalFields, actionResp)
}

// MarkDraftCommitResult records SUBMITTED or AUTO_COMMITTED status, provenance attachment ID, and Action response.
func (s *Store) MarkDraftCommitResult(
	ctx context.Context,
	ontology, draftID, status, reviewer, reviewNotes, actionRID, boundAttachmentID string,
	finalFields map[string]any,
	actionResp map[string]any,
) (*ExtractionDraft, error) {
	if status != "SUBMITTED" && status != "AUTO_COMMITTED" {
		status = "SUBMITTED"
	}
	orgID := tenant.OrgFrom(ctx)
	fieldsJSON := ""
	if finalFields != nil {
		b, _ := json.Marshal(finalFields)
		fieldsJSON = string(b)
	}
	respJSON, _ := json.Marshal(actionResp)
	if len(respJSON) == 0 || string(respJSON) == "null" {
		respJSON = []byte("{}")
	}

	var out ExtractionDraft
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		out, serr = scanExtractionDraft(tx.QueryRow(ctx, `
UPDATE media.extraction_draft
SET status = $4,
    submitted_action_rid = $5,
    action_response = $6::jsonb,
    reviewer = $7,
    review_notes = COALESCE(NULLIF($8, ''), review_notes),
    extracted_fields = CASE WHEN $9 <> '' THEN $9::jsonb ELSE extracted_fields END,
    bound_attachment_id = COALESCE(NULLIF($10, ''), bound_attachment_id),
    submitted_at = now(),
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING `+extractionDraftSelectCols,
			orgID, ontology, draftID, status, actionRID, string(respJSON), reviewer, reviewNotes, fieldsJSON, boundAttachmentID,
		))
		return serr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "EXTRACTION_DRAFT_NOT_FOUND", "extraction draft %q not found", draftID)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// SaveDraftScenarioStaged records a CoW Scenario staging result on a PENDING_REVIEW draft without finalizing it.
func (s *Store) SaveDraftScenarioStaged(
	ctx context.Context,
	ontology, draftID, reviewer, reviewNotes, boundAttachmentID string,
	finalFields map[string]any,
	finalSubgraph *SubgraphExtractionPayload,
	actionResp map[string]any,
) (*ExtractionDraft, error) {
	orgID := tenant.OrgFrom(ctx)
	fieldsJSON := ""
	if finalFields != nil {
		b, _ := json.Marshal(finalFields)
		fieldsJSON = string(b)
	}
	subgraphJSON := ""
	childBBoxesJSON := ""
	if finalSubgraph != nil {
		b, _ := json.Marshal(finalSubgraph)
		subgraphJSON = string(b)
		cb, _ := json.Marshal(BuildChildCitationBBoxEntries(finalSubgraph))
		childBBoxesJSON = string(cb)
	}
	respJSON, _ := json.Marshal(actionResp)
	if len(respJSON) == 0 || string(respJSON) == "null" {
		respJSON = []byte("{}")
	}
	var out ExtractionDraft
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var serr error
		out, serr = scanExtractionDraft(tx.QueryRow(ctx, `
UPDATE media.extraction_draft
SET action_response = $4::jsonb,
    reviewer = $5,
    review_notes = COALESCE(NULLIF($6, ''), review_notes),
    extracted_fields = CASE WHEN $7 <> '' THEN $7::jsonb ELSE extracted_fields END,
    subgraph_payload = CASE WHEN $8 <> '' THEN $8::jsonb ELSE subgraph_payload END,
    child_citation_bboxes = CASE WHEN $9 <> '' THEN $9::jsonb ELSE child_citation_bboxes END,
    bound_attachment_id = COALESCE(NULLIF($10, ''), bound_attachment_id),
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING `+extractionDraftSelectCols,
			orgID, ontology, draftID, string(respJSON), reviewer, reviewNotes, fieldsJSON, subgraphJSON, childBBoxesJSON, boundAttachmentID,
		))
		return serr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.New(http.StatusNotFound, "EXTRACTION_DRAFT_NOT_FOUND", "extraction draft %q not found", draftID)
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func decodeDraftJSON(d *ExtractionDraft, fieldsRaw, citationsRaw, bboxesRaw, subgraphRaw, childBBoxesRaw, actionRespRaw []byte) {
	d.ExtractedFields = map[string]any{}
	if len(fieldsRaw) > 0 {
		_ = json.Unmarshal(fieldsRaw, &d.ExtractedFields)
	}
	d.FieldCitations = []FieldCitation{}
	if len(citationsRaw) > 0 {
		_ = json.Unmarshal(citationsRaw, &d.FieldCitations)
	}
	d.CitationBBoxes = map[string][]CitationBBox{}
	if len(bboxesRaw) > 0 {
		_ = json.Unmarshal(bboxesRaw, &d.CitationBBoxes)
	}
	if len(d.CitationBBoxes) == 0 && len(d.FieldCitations) > 0 {
		d.CitationBBoxes = NormalizeFieldCitationBBoxes(d.FieldCitations, nil)
	}
	if len(subgraphRaw) > 0 && string(subgraphRaw) != "{}" && string(subgraphRaw) != "null" {
		var sp SubgraphExtractionPayload
		if json.Unmarshal(subgraphRaw, &sp) == nil && (sp.RootStepID != "" || len(sp.Children) > 0) {
			d.SubgraphPayload = &sp
		}
	}
	if len(childBBoxesRaw) > 0 && string(childBBoxesRaw) != "[]" && string(childBBoxesRaw) != "null" {
		_ = json.Unmarshal(childBBoxesRaw, &d.ChildCitationBBoxes)
	}
	if len(d.ChildCitationBBoxes) == 0 && d.SubgraphPayload != nil {
		d.ChildCitationBBoxes = BuildChildCitationBBoxEntries(d.SubgraphPayload)
	}
	if len(actionRespRaw) > 0 && string(actionRespRaw) != "{}" {
		_ = json.Unmarshal(actionRespRaw, &d.ActionResponse)
	}
	if d.Warnings == nil {
		d.Warnings = []string{}
	}
}
