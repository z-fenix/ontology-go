package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/spec"
)

const (
	headerIAMServiceToken = "X-IAM-Service-Token"
	headerSimulateCaller  = "X-Simulate-Caller"
)

// EstimateMultimodalTokens deterministically converts an inline image or PDF block into
// equivalent vision input tokens so multimodal reads are accounted in agent.usage_ledger.
func EstimateMultimodalTokens(mp MediaPayload) int64 {
	size := mp.SizeBytes
	if size <= 0 && mp.DataBase64 != "" {
		size = int64(len(mp.DataBase64) * 3 / 4)
	}
	if strings.EqualFold(mp.MimeType, "application/pdf") {
		pages := mp.PageCount
		if pages <= 0 {
			pages = 1
		}
		byPages := int64(pages) * 512
		byBytes := (size + 1023) / 1024
		return max64(byPages, byBytes)
	}
	return max64(256, (size+749)/750)
}

// SummarizeMediaPayloads returns trace-safe metadata summaries with zero raw base64 bytes.
func SummarizeMediaPayloads(items []MediaPayload) []map[string]any {
	if len(items) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		m := map[string]any{
			"sourceKind":      it.SourceKind,
			"objectType":      it.ObjectType,
			"objectPk":        it.ObjectPK,
			"property":        it.Property,
			"filename":        it.Filename,
			"mimeType":        it.MimeType,
			"sizeBytes":       it.SizeBytes,
			"estimatedTokens": it.EstimatedTokens,
		}
		if it.MediaSet != "" {
			m["mediaSet"] = it.MediaSet
		}
		if it.DocumentID != "" {
			m["documentId"] = it.DocumentID
		}
		if it.AttachmentID != "" {
			m["attachmentId"] = it.AttachmentID
		}
		if it.PageCount > 0 {
			m["pageCount"] = it.PageCount
		}
		if it.SHA256 != "" {
			m["sha256"] = it.SHA256
		}
		if len(it.Markings) > 0 {
			m["markings"] = append([]string(nil), it.Markings...)
		}
		out = append(out, m)
	}
	return out
}

func (rt *Runtime) serviceToken() string {
	if rt != nil && strings.TrimSpace(rt.Config.ServiceToken) != "" {
		return strings.TrimSpace(rt.Config.ServiceToken)
	}
	return strings.TrimSpace(os.Getenv("ONTO_IAM_SERVICE_TOKEN"))
}

func extractObjectRefPK(paramVal any, resolvedVal any) string {
	extract := func(v any) string {
		switch x := v.(type) {
		case string:
			return strings.TrimSpace(x)
		case map[string]any:
			for _, k := range []string{"pk", "primaryKey", "id"} {
				if s, ok := x[k].(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		return ""
	}
	if pk := extract(paramVal); pk != "" {
		return pk
	}
	return extract(resolvedVal)
}

func (rt *Runtime) resolveMultimodalFromQueryService(
	ctx context.Context,
	caller Caller,
	simulateCaller bool,
	ontology, scenarioID, objectType, pk, property string,
	maxPages, maxBlocks int,
) ([]MediaPayload, error) {
	if strings.TrimSpace(rt.Config.QueryURL) == "" {
		return nil, &LogicError{
			Status:  http.StatusServiceUnavailable,
			Code:    "QUERY_SERVICE_UNAVAILABLE",
			Message: "query-service URL is not configured for governed multimodal media resolution",
		}
	}
	if maxPages <= 0 {
		maxPages = media.DefaultMultimodalPDFMaxPages
	}
	if maxBlocks <= 0 {
		maxBlocks = media.MaxMultimodalBlocksPerCall
	}
	endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/objects/%s/%s/multimodal/%s",
		strings.TrimRight(rt.Config.QueryURL, "/"),
		url.PathEscape(ontology),
		url.PathEscape(objectType),
		url.PathEscape(pk),
		url.PathEscape(property),
	)
	bodyBytes, err := json.Marshal(map[string]any{
		"maxPages":  maxPages,
		"maxBlocks": maxBlocks,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	applyCallerForwardHeaders(req, caller, scenarioID)
	if simulateCaller || (caller.RawAuthHeader == "" && rt.serviceToken() != "") {
		if tok := rt.serviceToken(); tok != "" {
			req.Header.Set(headerIAMServiceToken, tok)
			req.Header.Set(headerSimulateCaller, "true")
		}
	}
	client := rt.Config.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, &LogicError{
			Status:  http.StatusBadGateway,
			Code:    "MULTIMODAL_RESOLVE_FAILED",
			Message: fmt.Sprintf("resolve multimodal media %s/%s.%s: %v", objectType, pk, property, err),
		}
	}
	defer resp.Body.Close()
	// Allow up to 4 * 10 MiB base64 payload (~56 MiB) + JSON envelope.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, &LogicError{
			Status:  http.StatusBadGateway,
			Code:    "MULTIMODAL_RESOLVE_FAILED",
			Message: fmt.Sprintf("read multimodal media response: %v", err),
		}
	}
	if resp.StatusCode >= 400 {
		var apiErr struct {
			ErrorCode string `json:"errorCode"`
			Code      string `json:"code"`
			Message   string `json:"message"`
		}
		_ = json.Unmarshal(raw, &apiErr)
		code := firstNonEmptyStr(apiErr.ErrorCode, apiErr.Code)
		if code == "" {
			switch resp.StatusCode {
			case http.StatusForbidden:
				code = "MEDIA_REFERENCE_ACCESS_DENIED"
			case http.StatusRequestEntityTooLarge:
				code = "MEDIA_INPUT_TOO_LARGE"
			default:
				code = "MULTIMODAL_RESOLVE_FAILED"
			}
		}
		msg := strings.TrimSpace(apiErr.Message)
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return nil, &LogicError{Status: resp.StatusCode, Code: code, Message: msg}
	}

	var parsed struct {
		Items []struct {
			SourceKind   string   `json:"sourceKind"`
			Property     string   `json:"property"`
			MediaSet     string   `json:"mediaSet"`
			DocumentID   string   `json:"documentId"`
			AttachmentID string   `json:"attachmentId"`
			Filename     string   `json:"filename"`
			MimeType     string   `json:"mimeType"`
			SizeBytes    int64    `json:"sizeBytes"`
			PageCount    int      `json:"pageCount"`
			SHA256       string   `json:"sha256"`
			Markings     []string `json:"markings"`
			DataBase64   string   `json:"dataBase64"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, &LogicError{
			Status:  http.StatusBadGateway,
			Code:    "MULTIMODAL_RESOLVE_FAILED",
			Message: fmt.Sprintf("decode multimodal media response: %v", err),
		}
	}
	out := make([]MediaPayload, 0, len(parsed.Items))
	for _, it := range parsed.Items {
		mp := MediaPayload{
			SourceKind:   it.SourceKind,
			ObjectType:   objectType,
			ObjectPK:     pk,
			Property:     firstNonEmptyStr(it.Property, property),
			MediaSet:     it.MediaSet,
			DocumentID:   it.DocumentID,
			AttachmentID: it.AttachmentID,
			Filename:     it.Filename,
			MimeType:     it.MimeType,
			SizeBytes:    it.SizeBytes,
			PageCount:    it.PageCount,
			SHA256:       it.SHA256,
			Markings:     append([]string(nil), it.Markings...),
			DataBase64:   it.DataBase64,
		}
		mp.EstimatedTokens = EstimateMultimodalTokens(mp)
		out = append(out, mp)
	}
	return out, nil
}

func checkOntologyPropertyAccessForMedia(ont *spec.CompiledOntology, caller Caller, objectType, property string, resolvedObj any) error {
	if ont == nil {
		return nil
	}
	ot := ont.ObjectTypes[objectType]
	if ot == nil {
		return nil
	}
	if len(ot.Markings) > 0 && !authz.SatisfiesMarkings(caller.Markings, ot.Markings) {
		return &LogicError{
			Status:  http.StatusForbidden,
			Code:    "MEDIA_REFERENCE_ACCESS_DENIED",
			Message: fmt.Sprintf("caller lacks required markings for objectType %q", objectType),
		}
	}
	if pd := ot.Properties[property]; pd != nil {
		if len(pd.Markings) > 0 && !authz.SatisfiesMarkings(caller.Markings, pd.Markings) {
			return &LogicError{
				Status:  http.StatusForbidden,
				Code:    "MEDIA_REFERENCE_ACCESS_DENIED",
				Message: fmt.Sprintf("caller lacks required markings for property %s.%s", objectType, property),
			}
		}
		if caller.Clearance != "" && !clearanceAllows(caller.Clearance, pd.Sensitivity) {
			return &LogicError{
				Status:  http.StatusForbidden,
				Code:    "MEDIA_REFERENCE_ACCESS_DENIED",
				Message: fmt.Sprintf("property %s.%s exceeds caller clearance %q", objectType, property, caller.Clearance),
			}
		}
	}
	if m, ok := resolvedObj.(map[string]any); ok {
		if red, ok := m["__redacted"].([]string); ok {
			for _, r := range red {
				if r == property {
					return &LogicError{
						Status:  http.StatusForbidden,
						Code:    "MEDIA_REFERENCE_ACCESS_DENIED",
						Message: fmt.Sprintf("property %s.%s is redacted for caller", objectType, property),
					}
				}
			}
		} else if redAny, ok := m["__redacted"].([]any); ok {
			for _, x := range redAny {
				if s, ok := x.(string); ok && s == property {
					return &LogicError{
						Status:  http.StatusForbidden,
						Code:    "MEDIA_REFERENCE_ACCESS_DENIED",
						Message: fmt.Sprintf("property %s.%s is redacted for caller", objectType, property),
					}
				}
			}
		}
		// Verify object-level instance markings on resolvedObj if present.
		var instMarks []string
		for _, mkKey := range []string{"markings", "_markings"} {
			if arr, ok := m[mkKey].([]string); ok {
				instMarks = append(instMarks, arr...)
			} else if arr, ok := m[mkKey].([]any); ok {
				for _, elem := range arr {
					if s, ok := elem.(string); ok && s != "" {
						instMarks = append(instMarks, s)
					}
				}
			}
		}
		if len(instMarks) > 0 && !authz.SatisfiesMarkings(caller.Markings, instMarks) {
			return &LogicError{
				Status:  http.StatusForbidden,
				Code:    "MEDIA_REFERENCE_ACCESS_DENIED",
				Message: fmt.Sprintf("caller lacks required markings for host object %s", objectType),
			}
		}
	}
	return nil
}

func resolveStubMediaPayloads(
	ont *spec.CompiledOntology,
	caller Caller,
	paramName, objectType, pk, property string,
	maxPages int,
	resolvedObj any,
	stubs []spec.LLMReplayMediaStub,
) ([]MediaPayload, bool, error) {
	if maxPages <= 0 {
		maxPages = media.DefaultMultimodalPDFMaxPages
	}
	var matched []spec.LLMReplayMediaStub
	for _, st := range stubs {
		if st.Property != property {
			continue
		}
		if st.Param != "" && paramName != "" && st.Param != paramName {
			continue
		}
		if st.ObjectType != "" && objectType != "" && st.ObjectType != objectType {
			continue
		}
		if st.PK != "" && pk != "" && st.PK != pk {
			continue
		}
		matched = append(matched, st)
	}
	if len(matched) == 0 {
		return nil, false, nil
	}
	if err := checkOntologyPropertyAccessForMedia(ont, caller, objectType, property, resolvedObj); err != nil {
		return nil, true, err
	}
	if len(matched) > media.MaxMultimodalBlocksPerCall {
		return nil, true, &LogicError{
			Status:  http.StatusRequestEntityTooLarge,
			Code:    "MEDIA_INPUT_TOO_LARGE",
			Message: fmt.Sprintf("media stubs for %s.%s have %d blocks, exceeding limit %d", objectType, property, len(matched), media.MaxMultimodalBlocksPerCall),
		}
	}
	out := make([]MediaPayload, 0, len(matched))
	for _, st := range matched {
		if len(st.Markings) > 0 && !authz.SatisfiesMarkings(caller.Markings, st.Markings) {
			return nil, true, &LogicError{
				Status:  http.StatusForbidden,
				Code:    "MEDIA_REFERENCE_ACCESS_DENIED",
				Message: fmt.Sprintf("caller lacks required markings %v for media %q", authz.MissingMarkings(caller.Markings, st.Markings), firstNonEmptyStr(st.DocumentID, st.AttachmentID, st.Filename, property)),
			}
		}
		var rawBytes []byte
		if st.DataBase64 != "" {
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(st.DataBase64)), "http://") ||
				strings.HasPrefix(strings.ToLower(strings.TrimSpace(st.DataBase64)), "https://") {
				return nil, true, &LogicError{
					Status:  http.StatusBadRequest,
					Code:    "PRESIGNED_URL_FORBIDDEN",
					Message: "external URLs are forbidden in multimodal media blocks; inline base64 bytes are required",
				}
			}
			dec, err := base64.StdEncoding.DecodeString(st.DataBase64)
			if err == nil {
				rawBytes = dec
			}
		}
		normMIME, ok := media.NormalizeMultimodalMIME(st.MimeType, st.Filename, rawBytes)
		if !ok {
			return nil, true, &LogicError{
				Status:  http.StatusUnprocessableEntity,
				Code:    "UNSUPPORTED_MULTIMODAL_MIME",
				Message: fmt.Sprintf("unsupported multimodal MIME type %q", st.MimeType),
			}
		}
		sizeBytes := st.SizeBytes
		if sizeBytes <= 0 && len(rawBytes) > 0 {
			sizeBytes = int64(len(rawBytes))
		}
		if sizeBytes > media.MaxMultimodalFileBytes {
			return nil, true, &LogicError{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    "MEDIA_INPUT_TOO_LARGE",
				Message: fmt.Sprintf("media %q size %d bytes exceeds limit %d bytes", firstNonEmptyStr(st.Filename, st.DocumentID), sizeBytes, media.MaxMultimodalFileBytes),
			}
		}
		pageCount := st.PageCount
		if normMIME == "application/pdf" {
			if pageCount <= 0 && len(rawBytes) > 0 {
				if p, perr := media.InspectPDFPages(rawBytes); perr == nil {
					pageCount = p
				}
			}
			if pageCount > maxPages {
				return nil, true, &LogicError{
					Status:  http.StatusRequestEntityTooLarge,
					Code:    "MEDIA_INPUT_TOO_LARGE",
					Message: fmt.Sprintf("PDF %q has %d pages, exceeding maxPages limit %d", firstNonEmptyStr(st.Filename, st.DocumentID), pageCount, maxPages),
				}
			}
		}
		srcKind := "mediaReference"
		if st.AttachmentID != "" {
			srcKind = "attachment"
		}
		sha := ""
		if len(rawBytes) > 0 {
			sum := sha256.Sum256(rawBytes)
			sha = hex.EncodeToString(sum[:])
		}
		mp := MediaPayload{
			SourceKind:   srcKind,
			ObjectType:   objectType,
			ObjectPK:     pk,
			Property:     property,
			MediaSet:     st.MediaSet,
			DocumentID:   st.DocumentID,
			AttachmentID: st.AttachmentID,
			Filename:     firstNonEmptyStr(st.Filename, property),
			MimeType:     normMIME,
			SizeBytes:    sizeBytes,
			PageCount:    pageCount,
			SHA256:       sha,
			Markings:     append([]string(nil), st.Markings...),
			DataBase64:   st.DataBase64,
		}
		mp.EstimatedTokens = EstimateMultimodalTokens(mp)
		out = append(out, mp)
	}
	return out, true, nil
}

// resolveLogicMediaInputs loads all declarative llm.mediaInputs for an AIP Logic invocation.
// Enforces dual-gate authorization, <= 4 total blocks, <= 10 MiB per file, and <= maxPages per PDF
// across both live and replay modes.
func (rt *Runtime) resolveLogicMediaInputs(
	ctx context.Context,
	caller Caller,
	ont *spec.CompiledOntology,
	ft *spec.FunctionType,
	req LogicExecuteRequest,
	fx *spec.LLMReplayFixture,
	mode string,
) ([]MediaPayload, int64, error) {
	if ft == nil || ft.LLM == nil || len(ft.LLM.MediaInputs) == 0 {
		return nil, 0, nil
	}
	var allStubs []spec.LLMReplayMediaStub
	allStubs = append(allStubs, req.MediaStubs...)
	if fx != nil && len(fx.MediaStubs) > 0 {
		allStubs = append(allStubs, fx.MediaStubs...)
	}

	var allItems []MediaPayload
	var totalTokens int64
	for _, mi := range ft.LLM.MediaInputs {
		fp := ft.Parameters[mi.Param]
		if fp == nil || fp.Type.Kind != spec.FKindObjectRef || fp.Type.ObjectType == "" {
			return nil, 0, &LogicError{
				Status:  http.StatusBadRequest,
				Code:    "INVALID_MEDIA_INPUT_BINDING",
				Message: fmt.Sprintf("mediaInput param %q is not a valid objectRef parameter", mi.Param),
			}
		}
		objType := fp.Type.ObjectType
		var resolvedObj any
		if req.ResolvedObjects != nil {
			resolvedObj = req.ResolvedObjects[mi.Param]
		}
		pk := extractObjectRefPK(req.Parameters[mi.Param], resolvedObj)
		maxPages := mi.MaxPages
		if maxPages <= 0 {
			maxPages = media.DefaultMultimodalPDFMaxPages
		}
		remaining := media.MaxMultimodalBlocksPerCall - len(allItems)
		if remaining <= 0 {
			return nil, 0, &LogicError{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    "MEDIA_INPUT_TOO_LARGE",
				Message: fmt.Sprintf("total multimodal media blocks exceed maximum %d per call", media.MaxMultimodalBlocksPerCall),
			}
		}

		if mode == ProviderModeReplay {
			// Check whether caller was stripped of host object visibility in ResolvedObjects.
			if req.SimulateCaller && req.ResolvedObjects != nil {
				if val, existed := req.ResolvedObjects[mi.Param]; existed && val == nil {
					return nil, 0, &LogicError{
						Status:  http.StatusForbidden,
						Code:    "MEDIA_REFERENCE_ACCESS_DENIED",
						Message: fmt.Sprintf("host object %s for param %q is not visible to simulated caller", objType, mi.Param),
					}
				}
			}
			if items, found, err := resolveStubMediaPayloads(ont, caller, mi.Param, objType, pk, mi.Property, maxPages, resolvedObj, allStubs); found {
				if err != nil {
					return nil, 0, err
				}
				if len(allItems)+len(items) > media.MaxMultimodalBlocksPerCall {
					return nil, 0, &LogicError{
						Status:  http.StatusRequestEntityTooLarge,
						Code:    "MEDIA_INPUT_TOO_LARGE",
						Message: fmt.Sprintf("total multimodal media blocks (%d) exceed maximum %d per call", len(allItems)+len(items), media.MaxMultimodalBlocksPerCall),
					}
				}
				for _, it := range items {
					totalTokens += it.EstimatedTokens
					allItems = append(allItems, it)
				}
				continue
			}
			// No local replay stub matched: if QueryURL & pk are available, run real governed query-service resolution
			// so dual-gate auth (including simulateCaller without MediaSet markings) and audit.read_log are exercised!
			if rt.Config.QueryURL != "" && pk != "" {
				items, err := rt.resolveMultimodalFromQueryService(ctx, caller, req.SimulateCaller, ont.APIName, req.ScenarioID, objType, pk, mi.Property, maxPages, remaining)
				if err != nil {
					return nil, 0, err
				}
				for _, it := range items {
					totalTokens += it.EstimatedTokens
					allItems = append(allItems, it)
				}
				continue
			}
			// Offline replay with no stub and no query-service: still enforce ontology schema markings & clearance.
			if err := checkOntologyPropertyAccessForMedia(ont, caller, objType, mi.Property, resolvedObj); err != nil {
				return nil, 0, err
			}
			continue
		}

		// Live mode strictly fetches governed bytes from query-service internal channel.
		if pk == "" {
			return nil, 0, &LogicError{
				Status:  http.StatusBadRequest,
				Code:    "MISSING_MEDIA_OBJECT_PK",
				Message: fmt.Sprintf("parameter %q primary key is required to load mediaInput %s.%s", mi.Param, objType, mi.Property),
			}
		}
		items, err := rt.resolveMultimodalFromQueryService(ctx, caller, req.SimulateCaller, ont.APIName, req.ScenarioID, objType, pk, mi.Property, maxPages, remaining)
		if err != nil {
			return nil, 0, err
		}
		if len(allItems)+len(items) > media.MaxMultimodalBlocksPerCall {
			return nil, 0, &LogicError{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    "MEDIA_INPUT_TOO_LARGE",
				Message: fmt.Sprintf("total multimodal media blocks (%d) exceed maximum %d per call", len(allItems)+len(items), media.MaxMultimodalBlocksPerCall),
			}
		}
		for _, it := range items {
			totalTokens += it.EstimatedTokens
			allItems = append(allItems, it)
		}
	}

	// Verify model vision capability whenever multimodal items are present (never silently drop media!).
	hasPDF := false
	for _, it := range allItems {
		if strings.EqualFold(it.MimeType, "application/pdf") {
			hasPDF = true
			break
		}
	}
	checkModel := strings.TrimSpace(firstNonEmptyStr(req.Model, ft.LLM.Model.Name))
	if len(allItems) > 0 && checkModel != "" {
		checkProv := strings.TrimSpace(firstNonEmptyStr(req.Provider, ft.LLM.Model.Provider))
		if mode == ProviderModeReplay && checkProv == "" {
			checkProv = "replay"
		}
		if ok, reason := SupportsMultimodalVision(checkProv, checkModel, hasPDF); !ok {
			return nil, 0, &LogicError{
				Status:  http.StatusUnprocessableEntity,
				Code:    "MODEL_VISION_UNSUPPORTED",
				Message: fmt.Sprintf("model %q does not support multimodal vision inputs: %s", checkModel, reason),
			}
		}
	}

	return allItems, totalTokens, nil
}
