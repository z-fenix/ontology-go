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

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ExportTraceToEvalRequest configures Trace-to-Eval case synthesis from a production trace.
type ExportTraceToEvalRequest struct {
	Ontology    string `json:"ontology,omitempty"`
	SuiteID     string `json:"suiteId,omitempty"`
	SuiteName   string `json:"suiteName,omitempty"`
	CaseID      string `json:"caseId,omitempty"`
	Description string `json:"description,omitempty"`
}

// ExportTraceToEvalResult reports the persisted EvalSuite and synthesized EvalCase.
type ExportTraceToEvalResult struct {
	Suite             *EvalSuite `json:"suite"`
	Case              EvalCase   `json:"case"`
	RedactedPIICount  int        `json:"redactedPiiCount"`
	StrippedSpanCount int        `json:"strippedSpanCount"`
	ExtractedCitedPKs []string   `json:"extractedCitedPks,omitempty"`
}

var reTraceObjectCite = regexp.MustCompile(`\[\[([A-Za-z][A-Za-z0-9_]*):([^\]]+)\]\]|\[([A-Za-z][A-Za-z0-9_]*):([A-Za-z0-9_\-./]+)\]`)

func redactAnyWithPII(redactor *PIIRedactor, v any, total *int) any {
	switch x := v.(type) {
	case string:
		scrubbed, counts := redactor.RedactText(x)
		for _, c := range counts {
			*total += c
		}
		final := RedactTraceString(scrubbed)
		if final != scrubbed {
			*total++
		}
		return final
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = redactAnyWithPII(redactor, val, total)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = redactAnyWithPII(redactor, item, total)
		}
		return out
	default:
		return v
	}
}

func spanRequiredMarkings(sp ExecutionSpan) []string {
	if len(sp.MetadataJSON) == 0 {
		return nil
	}
	raw, ok := sp.MetadataJSON["markings"]
	if !ok || raw == nil {
		return nil
	}
	switch x := raw.(type) {
	case []string:
		return authz.NormalizeMarkings(x)
	case []any:
		var out []string
		for _, item := range x {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return authz.NormalizeMarkings(out)
	case string:
		if strings.TrimSpace(x) != "" {
			return authz.NormalizeMarkings([]string{x})
		}
	}
	return nil
}

func extractCitedPKsFromTrace(outputText string, spans []ExecutionSpan) []string {
	seen := map[string]bool{}
	var out []string
	add := func(pk string) {
		pk = strings.TrimSpace(pk)
		if pk == "" || seen[pk] {
			return
		}
		seen[pk] = true
		out = append(out, pk)
	}
	for _, m := range reTraceObjectCite.FindAllStringSubmatch(outputText, -1) {
		if m[2] != "" {
			add(m[2])
		} else if m[4] != "" {
			add(m[4])
		}
	}
	// Also inspect verified citations recorded on span metadata if present.
	for _, sp := range spans {
		if sp.MetadataJSON == nil {
			continue
		}
		if rawCites, ok := sp.MetadataJSON["verifiedCitations"].([]any); ok {
			for _, item := range rawCites {
				if mp, ok := item.(map[string]any); ok {
					if pk, _ := mp["pk"].(string); pk != "" {
						add(pk)
					}
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// ExportTraceToEvalCase converts a persisted production ExecutionTrace into a deterministic,
// PII-redacted, Markings-trimmed regression EvalCase inside an EvalSuite.
// It enforces dual authorization: caller must be allowed to inspect the trace AND allowed to
// edit/upsert the target EvalSuite.
func (rt *Runtime) ExportTraceToEvalCase(
	ctx context.Context,
	caller Caller,
	ontParam string,
	traceID string,
	req ExportTraceToEvalRequest,
) (*ExportTraceToEvalResult, error) {
	if rt.Traces == nil {
		return nil, ErrNotFound
	}
	if rt.Evals == nil {
		return nil, &LogicError{Status: http.StatusNotImplemented, Code: "EVAL_STORE_UNAVAILABLE", Message: "eval store is not configured"}
	}
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	ont := strings.TrimSpace(ontParam)
	if ont == "" {
		ont = strings.TrimSpace(req.Ontology)
	}

	// 1. Enforce trace inspection authorization (tenant RLS + owner/admin/auditor + Markings).
	detail, err := rt.GetOntologyTrace(ctx, caller, ont, traceID)
	if err != nil {
		return nil, err
	}
	trace := detail.Trace
	if ont == "" {
		ont = trace.Ontology
	}
	if err := caller.mayUse(ont); err != nil {
		return nil, &LogicError{Status: http.StatusForbidden, Code: "ONTOLOGY_FORBIDDEN", Message: err.Error()}
	}
	// Auditors are strictly read-only and may not mutate EvalSuites unless they are admin.
	if detail.Trace.ActorID != caller.ID && !rt.isAdmin(caller) && caller.HasGroup("auditors") {
		return nil, &LogicError{
			Status:  http.StatusForbidden,
			Code:    "AUDITOR_READ_ONLY",
			Message: "auditors may inspect execution traces, but cannot export or modify evaluation suites",
		}
	}

	// 2. Load or initialize target EvalSuite and verify caller has edit permission on the suite.
	var targetSuite *EvalSuite
	if sid := strings.TrimSpace(req.SuiteID); sid != "" {
		existing, gerr := rt.Evals.GetSuite(ctx, sid)
		if gerr != nil {
			if errors.Is(gerr, ErrNotFound) {
				return nil, &LogicError{Status: http.StatusNotFound, Code: "EVAL_SUITE_NOT_FOUND", Message: fmt.Sprintf("eval suite %q not found", sid)}
			}
			return nil, gerr
		}
		if existing.Ontology != ont {
			return nil, &LogicError{Status: http.StatusBadRequest, Code: "SUITE_ONTOLOGY_MISMATCH", Message: fmt.Sprintf("eval suite %q belongs to ontology %q, not %q", sid, existing.Ontology, ont)}
		}
		targetSuite = existing
	}

	suiteName := strings.TrimSpace(req.SuiteName)
	targetKind := "AGENT_TYPE"
	targetName := strings.TrimSpace(trace.AgentType)
	if trace.Kind == TraceKindAIPLogic {
		targetKind = "AIP_LOGIC"
		targetName = strings.TrimSpace(trace.FunctionName)
	}
	if targetName == "" {
		targetName = firstNonEmptyStr(trace.FunctionName, trace.AgentType, "default_agent")
	}
	if suiteName == "" {
		suiteName = fmt.Sprintf("trace_regression_%s", targetName)
	}

	if targetSuite == nil {
		// Look up existing suite by name in the same ontology so repeated exports append cleanly.
		if existingSuites, lerr := rt.Evals.ListSuites(ctx, ont); lerr == nil {
			for i := range existingSuites {
				if existingSuites[i].Name == suiteName {
					cp := existingSuites[i]
					targetSuite = &cp
					break
				}
			}
		}
	}
	if targetSuite == nil {
		targetSuite = &EvalSuite{
			Ontology:      ont,
			Name:          suiteName,
			Description:   fmt.Sprintf("Regression evaluation suite exported from production traces for %s", targetName),
			TargetKind:    targetKind,
			TargetName:    targetName,
			PromptVersion: trace.PromptVersion,
			Cases:         []EvalCase{},
		}
	}

	// Enforce target EvalSuite edit permission (Compass space + suite owner/admin/ontology access).
	oldSuite, editErr := rt.editableSuite(ctx, caller, targetSuite)
	if editErr != nil {
		return nil, &LogicError{Status: http.StatusForbidden, Code: "EVAL_SUITE_FORBIDDEN", Message: editErr.Error()}
	}
	if oldSuite != nil {
		targetSuite.ID = oldSuite.ID
		targetSuite.CreatedBy = oldSuite.CreatedBy
	} else {
		targetSuite.CreatedBy = caller.ID
	}

	// 3. Redact PII/credentials and strip any spans whose markings caller does not hold.
	redactor := NewPIIRedactor()
	var compiled *spec.CompiledOntology
	if rt.Ontologies != nil {
		compiled, _ = rt.resolveOntologyVersion(ctx, ont, 0)
	}
	if compiled != nil {
		if raw, err := json.Marshal(trace.InputJSON); err == nil {
			redactor.RegisterSensitivePropertyValues(compiled, string(raw))
		}
		if raw, err := json.Marshal(trace.OutputJSON); err == nil {
			redactor.RegisterSensitivePropertyValues(compiled, string(raw))
		}
	}

	redactedCount := 0
	strippedSpans := 0
	keptSpans := make([]ExecutionSpan, 0, len(detail.Spans))
	var toolCalls []spec.LLMToolCallFixture
	for _, sp := range detail.Spans {
		reqMarks := spanRequiredMarkings(sp)
		if len(reqMarks) > 0 && !authz.SatisfiesMarkings(caller.Markings, reqMarks) {
			strippedSpans++
			continue
		}
		if compiled != nil && len(sp.OutputJSON) > 0 {
			if raw, err := json.Marshal(sp.OutputJSON); err == nil {
				redactor.RegisterSensitivePropertyValues(compiled, string(raw))
			}
		}
		keptSpans = append(keptSpans, sp)
		if sp.SpanKind == SpanKindToolCall || sp.SpanKind == SpanKindRAGRetrieve {
			inMap, _ := redactAnyWithPII(redactor, sp.InputJSON, &redactedCount).(map[string]any)
			outVal := redactAnyWithPII(redactor, sp.OutputJSON, &redactedCount)
			toolCalls = append(toolCalls, spec.LLMToolCallFixture{
				Tool:   sp.Name,
				Input:  inMap,
				Output: outVal,
			})
		}
	}

	rawPrompt := ""
	if p, _ := trace.InputJSON["prompt"].(string); strings.TrimSpace(p) != "" {
		rawPrompt = p
	} else if t, _ := trace.InputJSON["text"].(string); strings.TrimSpace(t) != "" {
		rawPrompt = t
	} else if m, _ := trace.InputJSON["message"].(string); strings.TrimSpace(m) != "" {
		rawPrompt = m
	}
	redactedPrompt, _ := redactAnyWithPII(redactor, rawPrompt, &redactedCount).(string)

	var redactedParams map[string]any
	if params, ok := trace.InputJSON["parameters"].(map[string]any); ok && len(params) > 0 {
		redactedParams, _ = redactAnyWithPII(redactor, params, &redactedCount).(map[string]any)
	}
	var redactedResolved map[string]any
	if resolved, ok := trace.InputJSON["resolvedObjects"].(map[string]any); ok && len(resolved) > 0 {
		redactedResolved, _ = redactAnyWithPII(redactor, resolved, &redactedCount).(map[string]any)
	}

	rawOutputText := formatTraceOutputText(trace.OutputJSON)
	redactedOutputText, _ := redactAnyWithPII(redactor, rawOutputText, &redactedCount).(string)
	redactedOutputObj := redactAnyWithPII(redactor, trace.OutputJSON, &redactedCount)

	citedPKs := extractCitedPKsFromTrace(redactedOutputText, keptSpans)

	caseID := strings.TrimSpace(req.CaseID)
	if caseID == "" {
		caseID = "trace_" + trace.ID
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = fmt.Sprintf("Exported from production trace %s (%s)", trace.ID, trace.Kind)
	}

	var replayOut any = redactedOutputObj
	if trace.Kind != TraceKindAIPLogic {
		replayOut = map[string]any{"text": redactedOutputText}
	}
	evalCase := EvalCase{
		ID:                  caseID,
		Description:         desc,
		Prompt:              redactedPrompt,
		AgentReplayResponse: redactedOutputText,
		Parameters:          redactedParams,
		ResolvedObjects:     redactedResolved,
		ReplayFixture: &spec.LLMReplayFixture{
			Output:    replayOut,
			ToolCalls: toolCalls,
		},
		SecurityAssertions: &SecurityAssertions{
			ExpectZeroUnverifiedCitations: true,
			ExpectCitedPKs:                citedPKs,
		},
	}

	replaced := false
	for i := range targetSuite.Cases {
		if targetSuite.Cases[i].ID == evalCase.ID {
			targetSuite.Cases[i] = evalCase
			replaced = true
			break
		}
	}
	if !replaced {
		targetSuite.Cases = append(targetSuite.Cases, evalCase)
	}

	saved, err := rt.Evals.UpsertSuite(ctx, *normalizeEvalSuite(targetSuite))
	if err != nil {
		return nil, err
	}
	return &ExportTraceToEvalResult{
		Suite:             saved,
		Case:              evalCase,
		RedactedPIICount:  redactedCount,
		StrippedSpanCount: strippedSpans,
		ExtractedCitedPKs: citedPKs,
	}, nil
}

func (h *Handler) exportTraceToEvalCase(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont := strings.TrimSpace(chi.URLParam(r, "ont"))
	traceID := strings.TrimSpace(chi.URLParam(r, "traceId"))
	var body ExportTraceToEvalRequest
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
			return
		}
	}
	if ont == "" {
		ont = strings.TrimSpace(body.Ontology)
	}
	res, err := h.Runtime.ExportTraceToEvalCase(r.Context(), caller, ont, traceID, body)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "TRACE_NOT_FOUND", "message": fmt.Sprintf("trace %q not found", traceID)})
			return
		}
		var le *LogicError
		if errors.As(err, &le) {
			writeJSON(w, le.Status, map[string]any{"errorCode": le.Code, "message": le.Message, "details": le.Details})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "TRACE_EXPORT_EVAL_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, res)
}
