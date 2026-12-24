package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// CopilotSourceFile represents one ontology YAML source file sent to the YAML Modeling Copilot.
type CopilotSourceFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// CopilotDiagnostic carries compiler or JSON Schema errors back to the copilot for self-repair rounds.
type CopilotDiagnostic struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Path     string `json:"path,omitempty"`
	Message  string `json:"message"`
}

// CopilotFilePatch is one proposed YAML file create/update/delete returned by the copilot.
type CopilotFilePatch struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Op      string `json:"op,omitempty"` // upsert (default) | delete
}

// CopilotGenerateRequest asks agent-service to propose candidate YAML patches for a draft ontology branch.
type CopilotGenerateRequest struct {
	Ontology             string              `json:"ontology"`
	Branch               string              `json:"branch"`
	Prompt               string              `json:"prompt"`
	Files                []CopilotSourceFile `json:"files"`
	Diagnostics          []CopilotDiagnostic `json:"diagnostics,omitempty"`
	Attempt              int                 `json:"attempt,omitempty"`
	ProviderMode         string              `json:"providerMode,omitempty"` // live (default) | replay
	Provider             string              `json:"provider,omitempty"`
	Model                string              `json:"model,omitempty"`
	LiveProviderOverride Provider            `json:"-"`
}

// CopilotGenerateResponse carries proposed YAML file patches without writing anything to storage.
type CopilotGenerateResponse struct {
	ProviderMode string             `json:"providerMode"`
	Provider     string             `json:"provider"`
	Model        string             `json:"model"`
	Summary      string             `json:"summary"`
	Files        []CopilotFilePatch `json:"files"`
	InputTokens  int64              `json:"inputTokens,omitempty"`
	OutputTokens int64              `json:"outputTokens,omitempty"`
	CostCNY      float64            `json:"costCny,omitempty"`
}

// GenerateCopilotPatch generates candidate YAML patches for a draft ontology branch.
// Strictly refuses to fabricate outputs in live mode when no LLM credentials are configured.
func (rt *Runtime) GenerateCopilotPatch(ctx context.Context, caller Caller, req CopilotGenerateRequest) (*CopilotGenerateResponse, error) {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	branch := strings.TrimSpace(req.Branch)
	if branch == "" || branch == "main" {
		return nil, &LogicError{
			Status:  http.StatusForbidden,
			Code:    "COPILOT_MAIN_BRANCH_FORBIDDEN",
			Message: "YAML modeling copilot is restricted to draft branches and cannot target main",
		}
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, &LogicError{
			Status:  http.StatusBadRequest,
			Code:    "PROMPT_REQUIRED",
			Message: "modeling prompt is required",
		}
	}
	mode := strings.ToLower(strings.TrimSpace(req.ProviderMode))
	if mode == "" && caller.RawHeaders != nil {
		mode = strings.ToLower(strings.TrimSpace(caller.RawHeaders.Get(HeaderProviderMode)))
	}
	if mode == "" {
		mode = ProviderModeLive
	}
	if mode != ProviderModeLive && mode != ProviderModeReplay {
		return nil, &LogicError{
			Status:  http.StatusBadRequest,
			Code:    "INVALID_PROVIDER_MODE",
			Message: fmt.Sprintf("providerMode must be 'live' or 'replay', got %q", mode),
		}
	}

	if mode == ProviderModeReplay {
		return synthesizeReplayCopilotPatch(req)
	}

	// Enforce AI quota before invoking a real LLM provider.
	if rt.Quotas != nil {
		if qerr := rt.Quotas.CheckQuota(ctx, caller.ID, req.Ontology, "modeling_copilot"); qerr != nil {
			scope := "copilot"
			var qe *QuotaExceededError
			if errors.As(qerr, &qe) && qe.ScopeKind != "" {
				scope = string(qe.ScopeKind)
			}
			metrics.CountAgentQuotaRejection(scope)
			return nil, qerr
		}
	}

	prov, modelName, err := rt.selectLiveLogicProvider(LogicExecuteRequest{
		Provider:             req.Provider,
		Model:                req.Model,
		LiveProviderOverride: req.LiveProviderOverride,
	}, spec.LLMModelSpec{Provider: req.Provider, Name: req.Model})
	if err != nil {
		return nil, err
	}

	sysPrompt := `You are an enterprise Palantir-style Ontology YAML Modeling Copilot.
You operate strictly on a draft branch and NEVER write to main directly.
Respond with ONLY a single valid JSON object matching this shape (no markdown commentary outside JSON):
{
  "summary": "concise summary of YAML changes",
  "files": [
    {"path": "object-types/example.yaml", "op": "upsert", "content": "<complete valid YAML file>"}
  ]
}
Rules:
1. Return ONLY modified or newly created files with complete valid YAML contents.
2. Preserve existing apiName, primaryKey, datasource, and bilingual i18n (zh-CN and en-US) structure.
3. Follow domain-semantic naming only.
4. When compiler diagnostics are provided, fix every reported error code, path, and line.`

	var userSB strings.Builder
	fmt.Fprintf(&userSB, "Ontology: %s\nDraft Branch: %s\nAttempt: %d\n\nModeling Intent:\n%s\n\n", req.Ontology, branch, maxInt(1, req.Attempt), strings.TrimSpace(req.Prompt))
	if len(req.Diagnostics) > 0 {
		userSB.WriteString("Previous Compiler & JSON Schema Diagnostics (MUST FIX ALL ERRORS):\n")
		for _, d := range req.Diagnostics {
			fmt.Fprintf(&userSB, "- [%s] (%s) file=%s line=%d path=%s: %s\n", d.Code, d.Severity, d.File, d.Line, d.Path, d.Message)
		}
		userSB.WriteString("\n")
	}
	userSB.WriteString("Current Draft Branch Files:\n")
	sortedFiles := append([]CopilotSourceFile(nil), req.Files...)
	sort.Slice(sortedFiles, func(i, j int) bool { return sortedFiles[i].Path < sortedFiles[j].Path })
	for _, f := range sortedFiles {
		fmt.Fprintf(&userSB, "=== %s ===\n%s\n\n", f.Path, f.Content)
	}

	llmStart := time.Now()
	resp, serr := prov.Stream(ctx, ProviderRequest{
		SystemBlocks: []SystemBlock{{Text: sysPrompt, CacheControl: true}},
		Messages:     []Message{{Role: "user", Content: []ContentBlock{{Type: "text", Text: userSB.String()}}}},
		Model:        modelName,
		MaxTokens:    4096,
	}, nil)
	metrics.ObserveAgentLLM(prov.Name(), ProviderModeLive, serr, time.Since(llmStart))
	if serr != nil {
		return nil, &LogicError{
			Status:  http.StatusBadGateway,
			Code:    "LLM_PROVIDER_ERROR",
			Message: fmt.Sprintf("modeling copilot provider %s failed: %v", prov.Name(), serr),
		}
	}
	var textParts []string
	for _, blk := range resp.Blocks {
		if blk.Type == "text" && strings.TrimSpace(blk.Text) != "" {
			textParts = append(textParts, blk.Text)
		}
	}
	parsed, perr := extractJSONFromLLMText(strings.Join(textParts, "\n"))
	if perr != nil {
		return nil, &LogicError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "COPILOT_INVALID_RESPONSE",
			Message: fmt.Sprintf("modeling copilot returned non-JSON response: %v", perr),
		}
	}
	raw, _ := json.Marshal(parsed)
	var out struct {
		Summary string             `json:"summary"`
		Files   []CopilotFilePatch `json:"files"`
	}
	if uerr := json.Unmarshal(raw, &out); uerr != nil || len(out.Files) == 0 {
		return nil, &LogicError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "COPILOT_INVALID_RESPONSE",
			Message: "modeling copilot JSON response must include at least one file patch in 'files'",
		}
	}
	for i := range out.Files {
		if strings.TrimSpace(out.Files[i].Op) == "" {
			out.Files[i].Op = "upsert"
		}
	}
	if rt.Quotas != nil {
		_ = rt.Quotas.RecordUsage(ctx, UsageRecord{
			OrgID:         tenant.OrgFrom(ctx),
			ActorID:       caller.ID,
			Ontology:      req.Ontology,
			SourceKind:    UsageSourceLogic,
			LogicFunction: "modeling_copilot",
			Provider:      prov.Name(),
			Model:         modelName,
			ProviderMode:  ProviderModeLive,
			InputTokens:   resp.Usage.InputTokens,
			OutputTokens:  resp.Usage.OutputTokens,
			CostCNY:       resp.Usage.CostCNY,
			LatencyMS:     int(time.Since(llmStart).Milliseconds()),
		})
	}
	return &CopilotGenerateResponse{
		ProviderMode: ProviderModeLive,
		Provider:     prov.Name(),
		Model:        firstNonEmptyStr(resp.Model, modelName),
		Summary:      firstNonEmptyStr(out.Summary, "Generated YAML modeling patch"),
		Files:        out.Files,
		InputTokens:  resp.Usage.InputTokens,
		OutputTokens: resp.Usage.OutputTokens,
		CostCNY:      resp.Usage.CostCNY,
	}, nil
}

var reCamelIdentifier = regexp.MustCompile(`\b([a-z][A-Za-z0-9]{2,31})\b`)

func synthesizeReplayCopilotPatch(req CopilotGenerateRequest) (*CopilotGenerateResponse, error) {
	model := firstNonEmptyStr(strings.TrimSpace(req.Model), "copilot-replay-v1")
	var targetFile *CopilotSourceFile
	sorted := append([]CopilotSourceFile(nil), req.Files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })

	promptLower := strings.ToLower(req.Prompt)
	for i := range sorted {
		f := &sorted[i]
		if !strings.HasPrefix(f.Path, "object-types/") || !strings.HasSuffix(f.Path, ".yaml") {
			continue
		}
		var doc map[string]any
		if yaml.Unmarshal([]byte(f.Content), &doc) == nil {
			if ot, ok := doc["objectType"].(map[string]any); ok {
				if apiName, ok := ot["apiName"].(string); ok && apiName != "" && strings.Contains(promptLower, strings.ToLower(apiName)) {
					targetFile = f
					break
				}
			}
		}
		if targetFile == nil {
			targetFile = f
		}
	}
	if targetFile == nil {
		return nil, &LogicError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "COPILOT_NO_TARGET_FILE",
			Message: "draft branch contains no object-types/*.yaml files to extend in replay mode",
		}
	}

	var doc map[string]any
	if err := yaml.Unmarshal([]byte(targetFile.Content), &doc); err != nil {
		return nil, &LogicError{Status: http.StatusUnprocessableEntity, Code: "COPILOT_INVALID_SOURCE_YAML", Message: err.Error()}
	}
	ot, ok := doc["objectType"].(map[string]any)
	if !ok {
		return nil, &LogicError{Status: http.StatusUnprocessableEntity, Code: "COPILOT_INVALID_SOURCE_YAML", Message: "missing objectType root key"}
	}
	props, ok := ot["properties"].(map[string]any)
	if !ok {
		props = map[string]any{}
		ot["properties"] = props
	}
	propName := inferReplayPropertyName(req.Prompt, props)
	propType := "string"
	if strings.Contains(promptLower, "score") || strings.Contains(promptLower, "count") || strings.Contains(promptLower, "integer") || strings.Contains(promptLower, "整数") {
		propType = "integer"
	} else if strings.Contains(promptLower, "bool") || strings.Contains(promptLower, "flag") || strings.Contains(promptLower, "布尔") {
		propType = "boolean"
	}
	otName, _ := ot["apiName"].(string)
	props[propName] = map[string]any{
		"type":        propType,
		"displayName": propName,
		"i18n": map[string]any{
			"zh-CN": map[string]any{"displayName": propName},
			"en-US": map[string]any{"displayName": propName},
		},
	}
	encoded, err := yaml.Marshal(doc)
	if err != nil {
		return nil, &LogicError{Status: http.StatusInternalServerError, Code: "COPILOT_YAML_ENCODE_FAILED", Message: err.Error()}
	}
	return &CopilotGenerateResponse{
		ProviderMode: ProviderModeReplay,
		Provider:     "replay",
		Model:        model,
		Summary:      fmt.Sprintf("Added property %q (%s) to ObjectType %s in %s", propName, propType, otName, targetFile.Path),
		Files: []CopilotFilePatch{
			{Path: targetFile.Path, Op: "upsert", Content: string(encoded)},
		},
		InputTokens:  180,
		OutputTokens: 92,
	}, nil
}

func inferReplayPropertyName(prompt string, existing map[string]any) string {
	stop := map[string]bool{
		"add": true, "field": true, "property": true, "string": true, "integer": true, "boolean": true,
		"object": true, "type": true, "objecttype": true, "branch": true, "draft": true, "yaml": true,
		"the": true, "for": true, "with": true, "new": true, "named": true, "called": true, "into": true,
		"from": true, "that": true, "this": true, "update": true, "create": true, "shipment": true,
		"warehouse": true, "workorder": true, "aircraft": true, "replay": true, "mode": true,
	}
	matches := reCamelIdentifier.FindAllStringSubmatch(prompt, -1)
	for _, m := range matches {
		cand := m[1]
		if stop[strings.ToLower(cand)] {
			continue
		}
		if _, exists := existing[cand]; !exists {
			return cand
		}
	}
	base := "reviewNote"
	for i := 1; ; i++ {
		cand := base
		if i > 1 {
			cand = fmt.Sprintf("%s%d", base, i)
		}
		if _, exists := existing[cand]; !exists {
			return cand
		}
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (h *Handler) generateCopilotPatch(w http.ResponseWriter, r *http.Request, caller Caller) {
	var body CopilotGenerateRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	if ont := strings.TrimSpace(body.Ontology); ont != "" {
		if writeDenied(w, caller.mayUse(ont), "") {
			return
		}
	}
	res, err := h.Runtime.GenerateCopilotPatch(r.Context(), caller, body)
	if err != nil {
		var le *LogicError
		if errors.As(err, &le) {
			writeJSON(w, le.Status, map[string]any{"errorCode": le.Code, "message": le.Message, "details": le.Details})
			return
		}
		var qe *QuotaExceededError
		if errors.As(err, &qe) {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"errorCode": "AGENT_QUOTA_EXCEEDED", "message": qe.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "COPILOT_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}
