package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Provider execution modes for AIP Logic & Evals (never silently fabricated in live mode).
const (
	ProviderModeLive   = "live"
	ProviderModeReplay = "replay"
	HeaderProviderMode = "X-AI-Provider-Mode"
)

// LogicError is a structured HTTP error returned by AIP Logic execution.
type LogicError struct {
	Status  int            `json:"-"`
	Code    string         `json:"errorCode"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

func (e *LogicError) Error() string { return e.Message }

// LogicToolTrace records one read-only tool invocation performed during an AIP Logic run.
type LogicToolTrace struct {
	Tool    string         `json:"tool"`
	Input   map[string]any `json:"input,omitempty"`
	Output  any            `json:"output,omitempty"`
	IsError bool           `json:"isError,omitempty"`
}

// LogicExecuteRequest invokes a declarative read-only AIP Logic (kind: llm) function.
type LogicExecuteRequest struct {
	Ontology               string                    `json:"ontology,omitempty"`
	FunctionName           string                    `json:"function,omitempty"`
	Parameters             map[string]any            `json:"parameters,omitempty"`
	ResolvedObjects        map[string]any            `json:"resolvedObjects,omitempty"`
	ProviderMode           string                    `json:"providerMode,omitempty"` // live (default) | replay
	Provider               string                    `json:"provider,omitempty"`
	Model                  string                    `json:"model,omitempty"`
	PromptVersion          string                    `json:"promptVersion,omitempty"`
	SystemPromptOverride   string                    `json:"systemPromptOverride,omitempty"`
	PromptTemplateOverride string                    `json:"promptTemplateOverride,omitempty"`
	Temperature            *float64                  `json:"temperature,omitempty"` // default: that of the prompt version, then the function
	ScenarioID             string                    `json:"scenarioId,omitempty"`
	ReplayFixture          *spec.LLMReplayFixture    `json:"replayFixture,omitempty"`
	MediaStubs             []spec.LLMReplayMediaStub `json:"mediaStubs,omitempty"`
	SimulateCaller         bool                      `json:"-"`
	SourceKind             UsageSourceKind           `json:"-"`
	// SkipTrace suppresses trace persistence (used during read-only trace replay comparisons).
	SkipTrace bool `json:"-"`
	// LiveProviderOverride allows unit tests to inject a mock live Provider without touching env vars.
	LiveProviderOverride Provider `json:"-"`
}

// LogicBlockTrace records one executed block in a block-based AIP Logic DAG (FT011).
type LogicBlockTrace struct {
	BlockID      string   `json:"blockId"`
	Kind         string   `json:"kind"`
	DependsOn    []string `json:"dependsOn,omitempty"`
	Status       string   `json:"status"`
	Input        any      `json:"input,omitempty"`
	Output       any      `json:"output,omitempty"`
	DurationMS   int64    `json:"durationMs"`
	InputTokens  int64    `json:"inputTokens,omitempty"`
	OutputTokens int64    `json:"outputTokens,omitempty"`
	ErrorMessage string   `json:"errorMessage,omitempty"`
}

// LogicExecuteResult returns the schema-validated structured output and observability metadata.
type LogicExecuteResult struct {
	Function        string `json:"function"`
	Ontology        string `json:"ontology"`
	OntologyVersion int64  `json:"ontologyVersion"`
	ProviderMode    string `json:"providerMode"`
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	PromptVersion   string `json:"promptVersion,omitempty"`
	// Temperature is what the function was configured with for this run. TemperatureUnused is set when the model
	// takes none, so that it had no effect.
	Temperature          *float64              `json:"temperature,omitempty"`
	TemperatureUnused    bool                  `json:"temperatureUnused,omitempty"`
	Output               any                   `json:"output"`
	CitationVerification *CitationVerification `json:"citationVerification,omitempty"`
	MediaInputs          []map[string]any      `json:"mediaInputs,omitempty"`
	ToolTrace            []LogicToolTrace      `json:"toolTrace,omitempty"`
	BlockTrace           []LogicBlockTrace     `json:"blockTrace,omitempty"`
	InputTokens          int64                 `json:"inputTokens"`
	OutputTokens         int64                 `json:"outputTokens"`
	CacheReadTokens      int64                 `json:"cacheReadTokens,omitempty"`
	CostCNY              float64               `json:"costCny"`
	LatencyMS            int                   `json:"latencyMs"`
	Attempts             int                   `json:"attempts"`
}

var reLogicTemplateVar = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.-]+)\s*\}\}`)

// ExecuteLogic runs a declarative read-only AIP Logic (functionTypes kind: llm) function.
func (rt *Runtime) ExecuteLogic(ctx context.Context, caller Caller, req LogicExecuteRequest) (*LogicExecuteResult, error) {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	if req.Ontology != "" {
		ctx = omsclient.WithOntology(ctx, req.Ontology)
	}
	ont, err := rt.Ontologies.Active(ctx)
	if err != nil {
		return nil, &LogicError{Status: http.StatusBadGateway, Code: "OMS_UNAVAILABLE", Message: fmt.Sprintf("load ontology %q: %v", req.Ontology, err)}
	}
	ft := ont.FunctionTypes[req.FunctionName]
	if ft == nil {
		return nil, &LogicError{Status: http.StatusNotFound, Code: "FUNCTION_TYPE_NOT_FOUND", Message: fmt.Sprintf("function type %q not found in ontology %q", req.FunctionName, ont.APIName)}
	}
	if !ft.IsLLM() || ft.LLM == nil {
		return nil, &LogicError{Status: http.StatusBadRequest, Code: "NOT_AI_LOGIC_FUNCTION", Message: fmt.Sprintf("function type %q is not an AIP Logic (kind: llm) function", ft.APIName)}
	}

	mode := strings.ToLower(strings.TrimSpace(req.ProviderMode))
	if mode == "" {
		mode = ProviderModeLive
	}
	if mode != ProviderModeLive && mode != ProviderModeReplay {
		return nil, &LogicError{Status: http.StatusBadRequest, Code: "INVALID_PROVIDER_MODE", Message: fmt.Sprintf("providerMode must be 'live' or 'replay', got %q", req.ProviderMode)}
	}

	// Enforce AI token/cost quotas BEFORE invoking any provider.
	if rt.Quotas != nil {
		if qerr := rt.Quotas.CheckQuota(ctx, caller.ID, ont.APIName, ft.APIName); qerr != nil {
			scope := "logic"
			var qe *QuotaExceededError
			if errors.As(qerr, &qe) && qe.ScopeKind != "" {
				scope = string(qe.ScopeKind)
			}
			metrics.CountAgentQuotaRejection(scope)
			return nil, qerr
		}
	}

	schemaDoc := OutputJSONSchema(ft)
	compiledSchema, err := compileJSONSchemaMap(schemaDoc)
	if err != nil {
		return nil, &LogicError{Status: http.StatusInternalServerError, Code: "INVALID_OUTPUT_SCHEMA", Message: fmt.Sprintf("compile output schema for %s: %v", ft.APIName, err)}
	}

	promptVersion := req.PromptVersion
	if promptVersion == "" {
		promptVersion = ft.LLM.PromptVersion
	}
	sourceKind := req.SourceKind
	if sourceKind == "" {
		sourceKind = UsageSourceLogic
	}

	start := time.Now()

	// Block-based AIP Logic DAG pipeline execution (FT011)
	if len(ft.LLM.Blocks) > 0 {
		return rt.executeLogicBlocks(ctx, caller, ont, ft, req, mode, promptVersion, sourceKind, compiledSchema, start)
	}

	// ---------- Explicit Replay Mode (for deterministic CI & Evals only) ----------
	if mode == ProviderModeReplay {
		fx := req.ReplayFixture
		if fx == nil {
			fx = matchReplayFixture(ft.LLM.ReplayFixtures, req.Parameters)
		}
		if fx == nil {
			return nil, &LogicError{
				Status:  http.StatusUnprocessableEntity,
				Code:    "REPLAY_FIXTURE_NOT_FOUND",
				Message: fmt.Sprintf("no replay fixture matched function %q with the provided parameters", ft.APIName),
			}
		}
		mediaPayloads, mediaTokens, merr := rt.resolveLogicMediaInputs(ctx, caller, ont, ft, req, fx, ProviderModeReplay)
		if merr != nil {
			return nil, merr
		}
		mediaSummary := SummarizeMediaPayloads(mediaPayloads)
		normOut, err := normalizeAndValidateSchema(compiledSchema, fx.Output)
		if err != nil {
			return nil, &LogicError{
				Status:  http.StatusUnprocessableEntity,
				Code:    "LOGIC_OUTPUT_SCHEMA_INVALID",
				Message: fmt.Sprintf("replay fixture output failed schema validation: %v", err),
			}
		}
		var traces []LogicToolTrace
		allowedCitations := NewAllowedCitationSet()
		if len(req.ResolvedObjects) > 0 {
			resObjs := req.ResolvedObjects
			if req.SimulateCaller {
				resObjs = trimResolvedObjectsForCaller(ont, caller, resObjs)
			}
			allowedCitations.IngestValue(resObjs)
		}
		allowedCitations.AddMediaPayloads(mediaPayloads)
		for _, tc := range fx.ToolCalls {
			if !spec.AllowedReadOnlyLogicTools[tc.Tool] {
				return nil, &LogicError{
					Status:  http.StatusForbidden,
					Code:    "LOGIC_TOOL_FORBIDDEN",
					Message: fmt.Sprintf("tool %q is forbidden in read-only AIP Logic", tc.Tool),
				}
			}
			outVal := tc.Output
			if req.SimulateCaller && outVal != nil {
				outVal = trimValueForCaller(ont, caller, outVal)
			}
			traces = append(traces, LogicToolTrace{
				Tool:   tc.Tool,
				Input:  tc.Input,
				Output: outVal,
			})
			if outVal != nil {
				allowedCitations.IngestToolOutput(tc.Tool, tc.Input, outVal)
			}
		}
		_, verifiedOut, citReport, blockedErr := VerifyAndApplyCitationPolicy(ft.LLM.CitationPolicy, "", normOut, allowedCitations)
		if len(citReport.Unverified) > 0 {
			actionTaken := SecActionAudited
			severity := SecSeverityMedium
			switch citReport.Policy {
			case spec.CitationPolicyStripUnverified:
				actionTaken = SecActionStripped
				severity = SecSeverityHigh
			case spec.CitationPolicyBlockOnUnverified:
				actionTaken = SecActionBlocked
				severity = SecSeverityHigh
			}
			rt.recordSecurityEvent(ctx, SecurityEvent{
				OrgID:           tenant.OrgFrom(ctx),
				Ontology:        ont.APIName,
				AgentType:       ft.APIName,
				ActorID:         caller.ID,
				Category:        SecCatUnverifiedCitation,
				Severity:        severity,
				ActionTaken:     actionTaken,
				DetectorRule:    "grounded_citation_verifier",
				ExcerptRedacted: fmt.Sprintf("%d unverified citation(s) in %s under %s", len(citReport.Unverified), ft.APIName, citReport.Policy),
				Details:         map[string]any{"citationVerification": citReport},
			})
		}
		normOut = verifiedOut
		inTok, outTok := fx.InputTokens, fx.OutputTokens
		if inTok == 0 {
			inTok = 240
		}
		if outTok == 0 {
			outTok = 96
		}
		inTok += mediaTokens
		modelName := firstNonEmptyStr(req.Model, ft.LLM.Model.Name, "replay-fixture")
		cost := estimateCostCNY(modelName, inTok, outTok, 0)
		latMS := int(time.Since(start).Milliseconds())
		if latMS == 0 {
			latMS = 1
		}
		if rt.Quotas != nil {
			_ = rt.Quotas.RecordUsage(ctx, UsageRecord{
				OrgID:         tenant.OrgFrom(ctx),
				ActorID:       caller.ID,
				Ontology:      ont.APIName,
				SourceKind:    sourceKind,
				LogicFunction: ft.APIName,
				Provider:      "replay",
				Model:         modelName,
				ProviderMode:  ProviderModeReplay,
				InputTokens:   inTok,
				OutputTokens:  outTok,
				CostCNY:       cost,
				LatencyMS:     latMS,
			})
		}
		if !req.SkipTrace {
			spans := []ExecutionSpan{
				{
					SpanKind:   SpanKindPromptRender,
					Name:       ft.APIName + "_prompt_render",
					InputJSON:  map[string]any{"parameters": req.Parameters, "promptVersion": promptVersion},
					OutputJSON: map[string]any{"mode": ProviderModeReplay, "mediaInputCount": len(mediaSummary)},
					DurationMS: 1,
					Status:     "SUCCEEDED",
				},
			}
			if len(mediaSummary) > 0 {
				spans = append(spans, ExecutionSpan{
					SpanKind:    SpanKindRAGRetrieve,
					Name:        "multimodal_media_inputs",
					InputJSON:   map[string]any{"bindings": ft.LLM.MediaInputs},
					OutputJSON:  map[string]any{"mediaCount": len(mediaSummary), "media": mediaSummary, "mediaTokens": mediaTokens},
					DurationMS:  1,
					InputTokens: mediaTokens,
					Status:      "SUCCEEDED",
				})
			}
			for _, tc := range traces {
				sk := SpanKindToolCall
				if strings.Contains(strings.ToLower(tc.Tool), "media") || strings.Contains(strings.ToLower(tc.Tool), "rag") {
					sk = SpanKindRAGRetrieve
				}
				spans = append(spans, ExecutionSpan{
					SpanKind:   sk,
					Name:       tc.Tool,
					InputJSON:  tc.Input,
					OutputJSON: map[string]any{"output": tc.Output},
					DurationMS: 1,
					Status:     "SUCCEEDED",
				})
			}
			citSpanStatus := "SUCCEEDED"
			traceStatus := "SUCCEEDED"
			traceErrMsg := ""
			if blockedErr != nil {
				citSpanStatus = "BLOCKED"
				traceStatus = "BLOCKED"
				traceErrMsg = blockedErr.Error()
			}
			spans = append(spans,
				ExecutionSpan{
					SpanKind:     SpanKindLLMCall,
					Name:         "replay/" + modelName,
					InputJSON:    map[string]any{"parameters": req.Parameters, "mediaCount": len(mediaSummary)},
					OutputJSON:   map[string]any{"output": normOut},
					DurationMS:   max64(1, int64(latMS)),
					InputTokens:  inTok,
					OutputTokens: outTok,
					CostCNY:      cost,
					Status:       "SUCCEEDED",
				},
				ExecutionSpan{
					SpanKind:   SpanKindGuardrail,
					Name:       "json_schema_validation",
					OutputJSON: map[string]any{"valid": true},
					DurationMS: 1,
					Status:     "SUCCEEDED",
				},
				ExecutionSpan{
					SpanKind: SpanKindGuardrail,
					Name:     "citation_verification",
					OutputJSON: map[string]any{
						"policy":          citReport.Policy,
						"totalCount":      citReport.TotalCount,
						"verifiedCount":   len(citReport.Verified),
						"unverifiedCount": len(citReport.Unverified),
						"verifiedRatio":   citReport.VerifiedRatio,
						"strippedCount":   citReport.StrippedCount,
					},
					DurationMS: 1,
					Status:     citSpanStatus,
				},
			)
			rt.recordExecutionTrace(ctx, ExecutionTrace{
				OrgID:           tenant.OrgFrom(ctx),
				Ontology:        ont.APIName,
				Kind:            TraceKindAIPLogic,
				FunctionName:    ft.APIName,
				PromptVersion:   promptVersion,
				ProviderMode:    ProviderModeReplay,
				Model:           modelName,
				ActorID:         caller.ID,
				Markings:        caller.Markings,
				InputJSON:       map[string]any{"parameters": req.Parameters, "resolvedObjects": req.ResolvedObjects},
				OutputJSON:      map[string]any{"output": normOut, "mediaInputs": mediaSummary, "citationVerification": citReport},
				Status:          traceStatus,
				ErrorMessage:    traceErrMsg,
				TotalDurationMS: max64(1, int64(latMS)),
				InputTokens:     inTok,
				OutputTokens:    outTok,
				CostCNY:         cost,
			}, spans)
		}
		if blockedErr != nil {
			return nil, &LogicError{
				Status:  http.StatusUnprocessableEntity,
				Code:    "UNVERIFIED_CITATIONS_BLOCKED",
				Message: blockedErr.Error(),
				Details: map[string]any{"citationVerification": citReport},
			}
		}
		return &LogicExecuteResult{
			Function:             ft.APIName,
			Ontology:             ont.APIName,
			OntologyVersion:      ont.Version,
			ProviderMode:         ProviderModeReplay,
			Provider:             "replay",
			Model:                modelName,
			PromptVersion:        promptVersion,
			Output:               normOut,
			CitationVerification: &citReport,
			MediaInputs:          mediaSummary,
			ToolTrace:            traces,
			InputTokens:          inTok,
			OutputTokens:         outTok,
			CostCNY:              cost,
			LatencyMS:            latMS,
			Attempts:             1,
		}, nil
	}

	// ---------- Live Mode (strictly requires real configured LLM provider) ----------
	prompt, err := rt.logicPrompt(ctx, ont.APIName, ft, req)
	if err != nil {
		return nil, err
	}
	promptVersion = prompt.VersionTag
	temperature, temperatureUnused := prompt.Temperature, false
	if t := req.Temperature; t != nil {
		if *t < 0 || *t > 2 {
			return nil, &LogicError{Status: http.StatusBadRequest, Code: "INVALID_TEMPERATURE", Message: fmt.Sprintf("temperature must be between 0 and 2, got %v", *t)}
		}
		temperature = t
	}
	if req.Model == "" {
		req.Model = prompt.Model
	}
	prov, modelName, err := rt.selectLiveLogicProvider(req, ft.LLM.Model)
	if err != nil {
		return nil, err
	}

	mediaPayloads, mediaTokens, merr := rt.resolveLogicMediaInputs(ctx, caller, ont, ft, req, nil, ProviderModeLive)
	if merr != nil {
		return nil, merr
	}
	if len(mediaPayloads) > 0 {
		hasPDF := false
		for _, mp := range mediaPayloads {
			if strings.EqualFold(mp.MimeType, "application/pdf") {
				hasPDF = true
				break
			}
		}
		if ok, reason := SupportsMultimodalVision(prov.Name(), modelName, hasPDF); !ok {
			return nil, &LogicError{
				Status:  http.StatusUnprocessableEntity,
				Code:    "MODEL_VISION_UNSUPPORTED",
				Message: fmt.Sprintf("model %q (%s) does not support multimodal vision inputs: %s", modelName, prov.Name(), reason),
			}
		}
	}
	mediaSummary := SummarizeMediaPayloads(mediaPayloads)

	// Filter allowed read-only tools strictly against spec.AllowedReadOnlyLogicTools.
	allowedSet := map[string]bool{}
	var toolDefs []ToolDef
	for _, tname := range ft.LLM.AllowedTools {
		if spec.AllowedReadOnlyLogicTools[tname] && !allowedSet[tname] {
			allowedSet[tname] = true
			if td, ok := readOnlyLogicToolDef(tname); ok {
				toolDefs = append(toolDefs, td)
			}
		}
	}

	// Render prompt & optionally enrich with caller-scoped objects_context.
	liveAllowedCitations := NewAllowedCitationSet()
	if len(req.ResolvedObjects) > 0 {
		resObjs := req.ResolvedObjects
		if req.SimulateCaller {
			resObjs = trimResolvedObjectsForCaller(ont, caller, resObjs)
		}
		liveAllowedCitations.IngestValue(resObjs)
	}
	liveAllowedCitations.AddMediaPayloads(mediaPayloads)
	renderedPrompt := renderLogicPrompt(prompt.PromptTemplate, req.Parameters, req.ResolvedObjects)
	if ft.LLM.Prompt.ContextMaxHops > 0 && rt.Config.QueryURL != "" {
		if ctxSnippet, ctxRaw := rt.fetchLogicObjectContext(ctx, caller, ont, ft, req); ctxSnippet != "" {
			renderedPrompt += "\n\n## Authorized Ontology Context\n" + ctxSnippet
			liveAllowedCitations.IngestValue(ctxRaw)
		}
	}

	schemaJSON, _ := json.MarshalIndent(schemaDoc, "", "  ")
	sysPrompt := strings.TrimSpace(prompt.SystemPrompt)
	if sysPrompt == "" {
		sysPrompt = fmt.Sprintf("You are executing the read-only AIP Logic function %q on Ontology %q.", ft.APIName, ont.APIName)
	}
	sysPrompt += "\n\nSTRICT RULES:\n1. You are strictly READ-ONLY. Never attempt to mutate objects.\n2. Your final response MUST be a single valid JSON value conforming strictly to this JSON Schema (no surrounding prose):\n```json\n" + string(schemaJSON) + "\n```"

	maxTokens := ft.LLM.Model.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 2048
	}
	maxRetries := ft.LLM.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}
	if maxRetries == 0 {
		maxRetries = 1
	}

	initialBlocks := make([]ContentBlock, 0, 1+len(mediaPayloads))
	initialBlocks = append(initialBlocks, ContentBlock{Type: "text", Text: renderedPrompt})
	for i := range mediaPayloads {
		mp := mediaPayloads[i]
		initialBlocks = append(initialBlocks, ContentBlock{Type: "media", Media: &mp})
	}
	messages := []Message{
		{Role: "user", Content: initialBlocks},
	}

	var (
		totalIn, totalOut, totalCache int64
		totalCost                     float64
		traces                        []LogicToolTrace
		attempts                      int
		lastErr                       error
	)

	var activeRedactor *PIIRedactor
	shouldRedact, redactMode := ShouldRedactExternalLLM(prov)
	if shouldRedact {
		activeRedactor = NewPIIRedactor()
		if len(req.Parameters) > 0 {
			if rawParams, merr := json.Marshal(req.Parameters); merr == nil {
				activeRedactor.RegisterSensitivePropertyValues(ont, string(rawParams))
			}
		}
		if len(req.ResolvedObjects) > 0 {
			if rawRes, merr := json.Marshal(req.ResolvedObjects); merr == nil {
				activeRedactor.RegisterSensitivePropertyValues(ont, string(rawRes))
			}
		}
	}

	const maxToolRounds = 5
	for repairAttempt := 0; repairAttempt <= maxRetries; repairAttempt++ {
		attempts++
		var finalText string
		for round := 0; round < maxToolRounds; round++ {
			llmReq := ProviderRequest{
				SystemBlocks: []SystemBlock{{Text: sysPrompt, CacheControl: true}},
				Messages:     messages,
				Tools:        toolDefs,
				Model:        modelName,
				MaxTokens:    int64(maxTokens),
			}
			if !temperatureUnused {
				llmReq.Temperature = temperature
			}
			sendReq := llmReq
			if activeRedactor != nil {
				sendReq, _ = activeRedactor.RedactProviderRequest(llmReq, ont, redactMode)
			}
			llmStart := time.Now()
			resp, serr := prov.Stream(ctx, sendReq, nil)
			metrics.ObserveAgentLLM(prov.Name(), mode, serr, time.Since(llmStart))
			if serr != nil {
				var verr *ModelVisionUnsupportedError
				if errors.As(serr, &verr) {
					return nil, &LogicError{
						Status:  http.StatusUnprocessableEntity,
						Code:    "MODEL_VISION_UNSUPPORTED",
						Message: verr.Error(),
					}
				}
				var lerr *LogicError
				if errors.As(serr, &lerr) {
					return nil, lerr
				}
				return nil, &LogicError{
					Status:  http.StatusBadGateway,
					Code:    "LLM_PROVIDER_ERROR",
					Message: fmt.Sprintf("LLM provider %s failed: %v", prov.Name(), serr),
				}
			}
			if activeRedactor != nil {
				resp.Blocks = activeRedactor.RestoreBlocks(resp.Blocks)
			}
			temperatureUnused = temperatureUnused || resp.TemperatureUnused
			totalIn += resp.Usage.InputTokens
			totalOut += resp.Usage.OutputTokens
			totalCache += resp.Usage.CacheReadTokens
			totalCost += resp.Usage.CostCNY

			messages = append(messages, Message{Role: "assistant", Content: resp.Blocks})

			var toolUses []ContentBlock
			var textParts []string
			for _, blk := range resp.Blocks {
				switch blk.Type {
				case "tool_use":
					toolUses = append(toolUses, blk)
				case "text":
					if strings.TrimSpace(blk.Text) != "" {
						textParts = append(textParts, blk.Text)
					}
				}
			}
			if len(toolUses) == 0 {
				finalText = strings.Join(textParts, "\n")
				break
			}

			// Execute authorized read-only tool calls only.
			var resultBlocks []ContentBlock
			for _, tu := range toolUses {
				if !allowedSet[tu.ToolName] || !spec.AllowedReadOnlyLogicTools[tu.ToolName] {
					msg := fmt.Sprintf("FORBIDDEN: tool %q is not in allowed read-only tools", tu.ToolName)
					traces = append(traces, LogicToolTrace{Tool: tu.ToolName, Input: tu.ToolInput, Output: msg, IsError: true})
					resultBlocks = append(resultBlocks, ContentBlock{
						Type:       "tool_result",
						ToolUseID:  tu.ToolUseID,
						ToolName:   tu.ToolName,
						ToolOutput: msg,
						IsError:    true,
					})
					continue
				}
				var toolMedia []MediaPayload
				var outVal any
				var isErr bool
				if tu.ToolName == "inspect_object_media" {
					otName, _ := tu.ToolInput["objectType"].(string)
					pkVal, _ := tu.ToolInput["pk"].(string)
					propVal, _ := tu.ToolInput["property"].(string)
					mpVal := intArgVal(tu.ToolInput, "maxPages")
					items, resolveErr := rt.resolveMultimodalFromQueryService(ctx, caller, req.SimulateCaller, ont.APIName, req.ScenarioID, otName, pkVal, propVal, mpVal, 4)
					if resolveErr != nil {
						var lerr *LogicError
						if errors.As(resolveErr, &lerr) && (lerr.Status == http.StatusForbidden || lerr.Status == http.StatusRequestEntityTooLarge || lerr.Status == http.StatusServiceUnavailable) {
							return nil, lerr
						}
						outVal, isErr = map[string]any{"error": resolveErr.Error()}, true
					} else {
						hasPDF := false
						for _, it := range items {
							mediaTokens += it.EstimatedTokens
							if strings.EqualFold(it.MimeType, "application/pdf") {
								hasPDF = true
							}
						}
						if ok, reason := SupportsMultimodalVision(prov.Name(), modelName, hasPDF); !ok {
							return nil, &LogicError{
								Status:  http.StatusUnprocessableEntity,
								Code:    "MODEL_VISION_UNSUPPORTED",
								Message: fmt.Sprintf("model %q (%s) does not support multimodal vision inputs: %s", modelName, prov.Name(), reason),
							}
						}
						toolMedia = items
						summary := SummarizeMediaPayloads(items)
						mediaSummary = append(mediaSummary, summary...)
						outVal, isErr = map[string]any{"mediaCount": len(summary), "media": summary}, false
					}
				} else {
					outVal, isErr = rt.executeReadOnlyLogicTool(ctx, caller, ont, req.ScenarioID, tu.ToolName, tu.ToolInput)
				}
				traces = append(traces, LogicToolTrace{Tool: tu.ToolName, Input: tu.ToolInput, Output: outVal, IsError: isErr})
				if !isErr {
					liveAllowedCitations.IngestToolOutput(tu.ToolName, tu.ToolInput, outVal)
					liveAllowedCitations.AddMediaPayloads(toolMedia)
				}
				outBytes, _ := json.Marshal(outVal)
				resultBlocks = append(resultBlocks, ContentBlock{
					Type:       "tool_result",
					ToolUseID:  tu.ToolUseID,
					ToolName:   tu.ToolName,
					ToolOutput: string(outBytes),
					IsError:    isErr,
					ToolMedia:  toolMedia,
				})
			}
			messages = append(messages, Message{Role: "user", Content: resultBlocks})
		}

		parsed, perr := extractJSONFromLLMText(finalText)
		if perr == nil {
			validated, verr := normalizeAndValidateSchema(compiledSchema, parsed)
			if verr == nil {
				if mediaTokens > 0 && totalIn < mediaTokens {
					totalIn += mediaTokens
					totalCost = estimateCostCNY(modelName, totalIn, totalOut, totalCache)
				}
				_, verifiedOut, citReport, blockedErr := VerifyAndApplyCitationPolicy(ft.LLM.CitationPolicy, "", validated, liveAllowedCitations)
				if len(citReport.Unverified) > 0 {
					actionTaken := SecActionAudited
					severity := SecSeverityMedium
					switch citReport.Policy {
					case spec.CitationPolicyStripUnverified:
						actionTaken = SecActionStripped
						severity = SecSeverityHigh
					case spec.CitationPolicyBlockOnUnverified:
						actionTaken = SecActionBlocked
						severity = SecSeverityHigh
					}
					rt.recordSecurityEvent(ctx, SecurityEvent{
						OrgID:           tenant.OrgFrom(ctx),
						Ontology:        ont.APIName,
						AgentType:       ft.APIName,
						ActorID:         caller.ID,
						Category:        SecCatUnverifiedCitation,
						Severity:        severity,
						ActionTaken:     actionTaken,
						DetectorRule:    "grounded_citation_verifier",
						ExcerptRedacted: fmt.Sprintf("%d unverified citation(s) in %s under %s", len(citReport.Unverified), ft.APIName, citReport.Policy),
						Details:         map[string]any{"citationVerification": citReport},
					})
				}
				validated = verifiedOut
				latMS := int(time.Since(start).Milliseconds())
				if rt.Quotas != nil {
					_ = rt.Quotas.RecordUsage(ctx, UsageRecord{
						OrgID:           tenant.OrgFrom(ctx),
						ActorID:         caller.ID,
						Ontology:        ont.APIName,
						SourceKind:      sourceKind,
						LogicFunction:   ft.APIName,
						Provider:        prov.Name(),
						Model:           modelName,
						ProviderMode:    ProviderModeLive,
						InputTokens:     totalIn,
						OutputTokens:    totalOut,
						CacheReadTokens: totalCache,
						CostCNY:         totalCost,
						LatencyMS:       latMS,
					})
				}
				outRes := &LogicExecuteResult{
					Function:             ft.APIName,
					Ontology:             ont.APIName,
					OntologyVersion:      ont.Version,
					ProviderMode:         ProviderModeLive,
					Provider:             prov.Name(),
					Model:                modelName,
					PromptVersion:        promptVersion,
					Temperature:          temperature,
					TemperatureUnused:    temperatureUnused,
					Output:               validated,
					CitationVerification: &citReport,
					MediaInputs:          mediaSummary,
					ToolTrace:            traces,
					InputTokens:          totalIn,
					OutputTokens:         totalOut,
					CacheReadTokens:      totalCache,
					CostCNY:              totalCost,
					LatencyMS:            latMS,
					Attempts:             attempts,
				}
				if sourceKind != UsageSourceEval && blockedErr == nil {
					rt.MaybeScheduleOnlineEval(ctx, caller, OnlineEvalSample{
						Ontology:      ont.APIName,
						TargetKind:    "AIP_LOGIC",
						TargetName:    ft.APIName,
						SourceID:      ft.APIName + ":" + time.Now().UTC().Format("20060102T150405Z"),
						InputPayload:  req.Parameters,
						OutputPayload: validated,
						ToolTrace:     traces,
					})
				}
				if !req.SkipTrace {
					spans := []ExecutionSpan{
						{
							SpanKind:   SpanKindPromptRender,
							Name:       ft.APIName + "_prompt_render",
							InputJSON:  map[string]any{"parameters": req.Parameters, "promptVersion": promptVersion},
							OutputJSON: map[string]any{"renderedPrompt": truncateString(renderedPrompt, 800), "mediaInputCount": len(mediaSummary)},
							DurationMS: 1,
							Status:     "SUCCEEDED",
						},
					}
					if len(mediaSummary) > 0 {
						spans = append(spans, ExecutionSpan{
							SpanKind:    SpanKindRAGRetrieve,
							Name:        "multimodal_media_inputs",
							InputJSON:   map[string]any{"bindings": ft.LLM.MediaInputs},
							OutputJSON:  map[string]any{"mediaCount": len(mediaSummary), "media": mediaSummary, "mediaTokens": mediaTokens},
							DurationMS:  1,
							InputTokens: mediaTokens,
							Status:      "SUCCEEDED",
						})
					}
					for _, tc := range traces {
						sk := SpanKindToolCall
						if strings.Contains(strings.ToLower(tc.Tool), "media") || strings.Contains(strings.ToLower(tc.Tool), "rag") {
							sk = SpanKindRAGRetrieve
						}
						st := "SUCCEEDED"
						if tc.IsError {
							st = "FAILED"
						}
						spans = append(spans, ExecutionSpan{
							SpanKind:   sk,
							Name:       tc.Tool,
							InputJSON:  tc.Input,
							OutputJSON: map[string]any{"output": tc.Output, "isError": tc.IsError},
							DurationMS: 1,
							Status:     st,
						})
					}
					citSpanStatus := "SUCCEEDED"
					traceStatus := "SUCCEEDED"
					traceErrMsg := ""
					if blockedErr != nil {
						citSpanStatus = "BLOCKED"
						traceStatus = "BLOCKED"
						traceErrMsg = blockedErr.Error()
					}
					spans = append(spans,
						ExecutionSpan{
							SpanKind:     SpanKindLLMCall,
							Name:         prov.Name() + "/" + modelName,
							InputJSON:    map[string]any{"attempts": attempts},
							OutputJSON:   map[string]any{"output": validated},
							DurationMS:   max64(1, int64(latMS)),
							InputTokens:  totalIn,
							OutputTokens: totalOut,
							CostCNY:      totalCost,
							Status:       "SUCCEEDED",
						},
						ExecutionSpan{
							SpanKind:   SpanKindGuardrail,
							Name:       "json_schema_validation",
							OutputJSON: map[string]any{"valid": true, "attempts": attempts},
							DurationMS: 1,
							Status:     "SUCCEEDED",
						},
						ExecutionSpan{
							SpanKind: SpanKindGuardrail,
							Name:     "citation_verification",
							OutputJSON: map[string]any{
								"policy":          citReport.Policy,
								"totalCount":      citReport.TotalCount,
								"verifiedCount":   len(citReport.Verified),
								"unverifiedCount": len(citReport.Unverified),
								"verifiedRatio":   citReport.VerifiedRatio,
								"strippedCount":   citReport.StrippedCount,
							},
							DurationMS: 1,
							Status:     citSpanStatus,
						},
					)
					rt.recordExecutionTrace(ctx, ExecutionTrace{
						OrgID:           tenant.OrgFrom(ctx),
						Ontology:        ont.APIName,
						Kind:            TraceKindAIPLogic,
						FunctionName:    ft.APIName,
						PromptVersion:   promptVersion,
						ProviderMode:    ProviderModeLive,
						Model:           modelName,
						ActorID:         caller.ID,
						Markings:        caller.Markings,
						InputJSON:       map[string]any{"parameters": req.Parameters, "resolvedObjects": req.ResolvedObjects},
						OutputJSON:      map[string]any{"output": validated, "mediaInputs": mediaSummary, "citationVerification": citReport},
						Status:          traceStatus,
						ErrorMessage:    traceErrMsg,
						TotalDurationMS: max64(1, int64(latMS)),
						InputTokens:     totalIn,
						OutputTokens:    totalOut,
						CostCNY:         totalCost,
					}, spans)
				}
				if blockedErr != nil {
					return nil, &LogicError{
						Status:  http.StatusUnprocessableEntity,
						Code:    "UNVERIFIED_CITATIONS_BLOCKED",
						Message: blockedErr.Error(),
						Details: map[string]any{"citationVerification": citReport},
					}
				}
				return outRes, nil
			}
			lastErr = verr
		} else {
			lastErr = perr
		}

		// Feed schema validation error back for structured repair retry.
		if repairAttempt < maxRetries {
			messages = append(messages, Message{
				Role: "user",
				Content: []ContentBlock{{
					Type: "text",
					Text: fmt.Sprintf("Your previous output failed JSON Schema validation: %v\nReturn ONLY a corrected valid JSON value conforming strictly to the schema.", lastErr),
				}},
			})
		}
	}

	if rt.Quotas != nil && (totalIn > 0 || totalOut > 0) {
		_ = rt.Quotas.RecordUsage(ctx, UsageRecord{
			OrgID:           tenant.OrgFrom(ctx),
			ActorID:         caller.ID,
			Ontology:        ont.APIName,
			SourceKind:      sourceKind,
			LogicFunction:   ft.APIName,
			Provider:        prov.Name(),
			Model:           modelName,
			ProviderMode:    ProviderModeLive,
			InputTokens:     totalIn,
			OutputTokens:    totalOut,
			CacheReadTokens: totalCache,
			CostCNY:         totalCost,
			LatencyMS:       int(time.Since(start).Milliseconds()),
		})
	}

	return nil, &LogicError{
		Status:  http.StatusUnprocessableEntity,
		Code:    "LOGIC_OUTPUT_SCHEMA_INVALID",
		Message: fmt.Sprintf("AIP Logic %q failed output schema validation after %d attempt(s): %v", ft.APIName, attempts, lastErr),
	}
}

// selectLiveLogicProvider resolves a real configured LLM provider (Anthropic or OpenAI-compatible)
// and NEVER silently degrades to a deterministic planner.
func (rt *Runtime) selectLiveLogicProvider(req LogicExecuteRequest, specModel spec.LLMModelSpec) (Provider, string, error) {
	if req.LiveProviderOverride != nil {
		m := firstNonEmptyStr(req.Model, specModel.Name, req.LiveProviderOverride.DefaultModel())
		return req.LiveProviderOverride, m, nil
	}
	reqP := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(req.Provider, specModel.Provider)))
	reqM := strings.TrimSpace(firstNonEmptyStr(req.Model, specModel.Name))
	if rt.Providers == nil {
		return nil, "", &LogicError{
			Status:  http.StatusServiceUnavailable,
			Code:    "LLM_PROVIDER_NOT_CONFIGURED",
			Message: "no live LLM provider is configured (set ONTO_OPENAI_API_KEY / ONTO_ANTHROPIC_API_KEY, or explicitly request X-AI-Provider-Mode: replay for fixture evaluation)",
		}
	}
	if (reqP == "anthropic" || strings.HasPrefix(strings.ToLower(reqM), "claude")) && rt.Providers.Anthropic != nil {
		return rt.Providers.Anthropic, firstNonEmptyStr(reqM, rt.Providers.Anthropic.DefaultModel()), nil
	}
	if (reqP == "openai" || reqP == "intranet") && rt.Providers.OpenAI != nil {
		return rt.Providers.OpenAI, firstNonEmptyStr(reqM, rt.Providers.OpenAI.DefaultModel()), nil
	}
	if reqP == "" {
		if rt.Providers.Anthropic != nil {
			return rt.Providers.Anthropic, firstNonEmptyStr(reqM, rt.Providers.Anthropic.DefaultModel()), nil
		}
		if rt.Providers.OpenAI != nil {
			return rt.Providers.OpenAI, firstNonEmptyStr(reqM, rt.Providers.OpenAI.DefaultModel()), nil
		}
	}
	return nil, "", &LogicError{
		Status:  http.StatusServiceUnavailable,
		Code:    "LLM_PROVIDER_NOT_CONFIGURED",
		Message: fmt.Sprintf("live LLM provider %q is not configured (set ONTO_OPENAI_API_KEY / ONTO_ANTHROPIC_API_KEY, or explicitly request X-AI-Provider-Mode: replay)", firstNonEmptyStr(reqP, "default")),
	}
}

func (rt *Runtime) executeReadOnlyLogicTool(ctx context.Context, caller Caller, ont *spec.CompiledOntology, scenarioID, toolName string, input map[string]any) (any, bool) {
	if toolName == "ontology_describe" {
		types := make([]string, 0, len(ont.ObjectTypes))
		for k := range ont.ObjectTypes {
			types = append(types, k)
		}
		return map[string]any{"ontology": ont.APIName, "version": ont.Version, "objectTypes": types}, false
	}
	if rt.Config.QueryURL == "" {
		return map[string]any{"error": "query-service URL not configured"}, true
	}
	base := strings.TrimRight(rt.Config.QueryURL, "/") + "/api/v1/ontologies/" + ont.APIName
	client := rt.Config.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	doReq := func(method, urlStr string, body any) (any, bool) {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, urlStr, rdr)
		if err != nil {
			return map[string]any{"error": err.Error()}, true
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		applyCallerForwardHeaders(req, caller, scenarioID)
		resp, err := client.Do(req)
		if err != nil {
			return map[string]any{"error": err.Error()}, true
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		var out any
		if err := json.Unmarshal(raw, &out); err != nil {
			out = string(raw)
		}
		return out, resp.StatusCode >= 400
	}

	switch toolName {
	case "objects_get":
		ot, _ := input["objectType"].(string)
		pk, _ := input["pk"].(string)
		return doReq(http.MethodGet, fmt.Sprintf("%s/objects/%s/%s", base, ot, pk), nil)
	case "objects_links":
		ot, _ := input["objectType"].(string)
		pk, _ := input["pk"].(string)
		link, _ := input["link"].(string)
		return doReq(http.MethodGet, fmt.Sprintf("%s/objects/%s/%s/links/%s", base, ot, pk, link), nil)
	case "objects_search":
		ot, _ := input["objectType"].(string)
		body := map[string]any{"pageSize": 25}
		if w, ok := input["where"]; ok {
			body["where"] = w
		}
		if ps, ok := input["pageSize"]; ok {
			body["pageSize"] = ps
		}
		return doReq(http.MethodPost, fmt.Sprintf("%s/objects/%s/search", base, ot), body)
	case "objects_aggregate":
		ot, _ := input["objectType"].(string)
		return doReq(http.MethodPost, fmt.Sprintf("%s/objects/%s/aggregate", base, ot), input)
	case "objects_context":
		return doReq(http.MethodPost, base+"/objects/context", input)
	case "timeseries_points":
		ot, _ := input["objectType"].(string)
		pk, _ := input["pk"].(string)
		prop, _ := input["property"].(string)
		u := fmt.Sprintf("%s/objects/%s/%s/timeseries/%s/points", base, ot, pk, prop)
		return doReq(http.MethodGet, u, nil)
	case "search_media_chunks":
		return doReq(http.MethodPost, base+"/media-sets/search", input)
	default:
		return map[string]any{"error": "unsupported read-only tool " + toolName}, true
	}
}

func (rt *Runtime) fetchLogicObjectContext(ctx context.Context, caller Caller, ont *spec.CompiledOntology, ft *spec.FunctionType, req LogicExecuteRequest) (string, any) {
	var seeds []map[string]any
	for _, pname := range ft.ParamOrder {
		fp := ft.Parameters[pname]
		if fp == nil || fp.Type.Kind != spec.FKindObjectRef || fp.Type.ObjectType == "" {
			continue
		}
		raw, ok := req.Parameters[pname]
		if !ok || raw == nil {
			continue
		}
		if pk, ok := raw.(string); ok && pk != "" {
			seeds = append(seeds, map[string]any{"type": fp.Type.ObjectType, "pk": pk})
		}
	}
	if len(seeds) == 0 {
		return "", nil
	}
	maxTokens := ft.LLM.Prompt.ContextMaxTokens
	if maxTokens <= 0 {
		maxTokens = 2048
	}
	out, isErr := rt.executeReadOnlyLogicTool(ctx, caller, ont, req.ScenarioID, "objects_context", map[string]any{
		"seeds":     seeds,
		"maxHops":   ft.LLM.Prompt.ContextMaxHops,
		"maxTokens": maxTokens,
	})
	if isErr {
		return "", nil
	}
	if m, ok := out.(map[string]any); ok {
		if md, ok := m["markdown"].(string); ok {
			return md, m
		}
	}
	return "", nil
}

func applyCallerForwardHeaders(req *http.Request, caller Caller, scenarioID string) {
	if caller.RawAuthHeader != "" {
		req.Header.Set("Authorization", caller.RawAuthHeader)
	} else if caller.ID != "" {
		req.Header.Set("X-Actor", caller.ID)
		if caller.Kind != "" {
			req.Header.Set("X-Actor-Kind", caller.Kind)
		}
		if len(caller.Groups) > 0 {
			req.Header.Set("X-Actor-Groups", strings.Join(caller.Groups, ","))
		}
		if len(caller.Roles) > 0 {
			req.Header.Set("X-Actor-Roles", strings.Join(caller.Roles, ","))
		}
		if caller.Clearance != "" {
			req.Header.Set("X-Actor-Clearance", caller.Clearance)
		}
		if len(caller.Markings) > 0 {
			req.Header.Set("X-Actor-Markings", strings.Join(caller.Markings, ","))
		}
	}
	if caller.OrgID != "" {
		req.Header.Set(tenant.OrgHeader, caller.OrgID)
	}
	if scenarioID != "" {
		req.Header.Set("X-Onto-Scenario", scenarioID)
	}
	if req.Header.Get("X-Onto-Client") == "" {
		req.Header.Set("X-Onto-Client", "agent/aip-logic")
	}
}

func readOnlyLogicToolDef(name string) (ToolDef, bool) {
	switch name {
	case "ontology_describe":
		return ToolDef{
			Name:        name,
			Description: "Inspect object types and links declared in the active ontology (read-only).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		}, true
	case "objects_get":
		return ToolDef{
			Name:        name,
			Description: "Fetch a single authorized object by objectType and primary key (read-only).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"objectType": map[string]any{"type": "string"},
					"pk":         map[string]any{"type": "string"},
				},
				"required": []string{"objectType", "pk"},
			},
		}, true
	case "objects_links":
		return ToolDef{
			Name:        name,
			Description: "Traverse a named link from an object (read-only).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"objectType": map[string]any{"type": "string"},
					"pk":         map[string]any{"type": "string"},
					"link":       map[string]any{"type": "string"},
				},
				"required": []string{"objectType", "pk", "link"},
			},
		}, true
	case "objects_search":
		return ToolDef{
			Name:        name,
			Description: "Search authorized objects of a given objectType with optional filter (read-only).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"objectType": map[string]any{"type": "string"},
					"where":      map[string]any{"type": "object"},
					"pageSize":   map[string]any{"type": "integer"},
				},
				"required": []string{"objectType"},
			},
		}, true
	case "objects_aggregate":
		return ToolDef{
			Name:        name,
			Description: "Run groupBy/metric aggregations on an objectType (read-only).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"objectType": map[string]any{"type": "string"},
					"groupBy":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"metrics":    map[string]any{"type": "array"},
				},
				"required": []string{"objectType"},
			},
		}, true
	case "objects_context":
		return ToolDef{
			Name:        name,
			Description: "Assemble token-budgeted authorized multi-hop graph context around seed objects (read-only).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"seeds":     map[string]any{"type": "array"},
					"maxHops":   map[string]any{"type": "integer"},
					"maxTokens": map[string]any{"type": "integer"},
				},
				"required": []string{"seeds"},
			},
		}, true
	case "timeseries_points":
		return ToolDef{
			Name:        name,
			Description: "Read federated external timeseries points for an object's timeseries property (read-only).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"objectType": map[string]any{"type": "string"},
					"pk":         map[string]any{"type": "string"},
					"property":   map[string]any{"type": "string"},
				},
				"required": []string{"objectType", "pk", "property"},
			},
		}, true
	case "search_media_chunks":
		return ToolDef{
			Name:        name,
			Description: "Search governed Media Sets documents (PDF/Excel/CSV/Markdown) with traceable [filename · locator] citations under caller permissions (read-only).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":         map[string]any{"type": "string"},
					"mediaSetId":    map[string]any{"type": "string"},
					"objectType":    map[string]any{"type": "string"},
					"objectPk":      map[string]any{"type": "string"},
					"mode":          map[string]any{"type": "string"},
					"embeddingMode": map[string]any{"type": "string"},
					"topK":          map[string]any{"type": "integer"},
				},
				"required": []string{"query"},
			},
		}, true
	case "inspect_object_media":
		return ToolDef{
			Name:        name,
			Description: "Load governed inline image (PNG/JPEG/WebP/GIF) or PDF visual blocks from an object's mediaReference or attachment property (read-only).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"objectType": map[string]any{"type": "string"},
					"pk":         map[string]any{"type": "string"},
					"property":   map[string]any{"type": "string"},
					"maxPages":   map[string]any{"type": "integer"},
				},
				"required": []string{"objectType", "pk", "property"},
			},
		}, true
	}
	return ToolDef{}, false
}

// OutputJSONSchema returns the explicit llm.outputSchema or auto-derives a JSON Schema from FunctionOutput.
func OutputJSONSchema(ft *spec.FunctionType) map[string]any {
	if ft != nil && ft.LLM != nil && len(ft.LLM.OutputSchema) > 0 {
		return ft.LLM.OutputSchema
	}
	if ft == nil {
		return map[string]any{"type": "object"}
	}
	return functionDataTypeSchema(ft.Output.Type, ft.Output.Fields)
}

func functionDataTypeSchema(dt spec.FunctionDataType, fields map[string]*spec.StructField) map[string]any {
	switch dt.Kind {
	case spec.FKindObjectRef:
		return map[string]any{"type": "string"}
	case spec.FKindObjectRefList:
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	default:
		return typeRefJSONSchema(dt.Value, fields)
	}
}

func typeRefJSONSchema(tr spec.TypeRef, fields map[string]*spec.StructField) map[string]any {
	switch tr.Base {
	case spec.TString, spec.TUUID, spec.TDate, spec.TTimestamp, spec.TAttachment:
		return map[string]any{"type": "string"}
	case spec.TInteger, spec.TLong:
		return map[string]any{"type": "integer"}
	case spec.TDouble, spec.TDecimal:
		return map[string]any{"type": "number"}
	case spec.TBoolean:
		return map[string]any{"type": "boolean"}
	case spec.TArray:
		elem := map[string]any{}
		if tr.Elem != nil {
			elem = typeRefJSONSchema(*tr.Elem, nil)
		}
		return map[string]any{"type": "array", "items": elem}
	case spec.TStruct:
		props := map[string]any{}
		var req []string
		for name, sf := range fields {
			props[name] = typeRefJSONSchema(sf.Type, sf.Fields)
			if sf.Required {
				req = append(req, name)
			}
		}
		s := map[string]any{"type": "object", "properties": props}
		if len(fields) > 0 {
			s["additionalProperties"] = false
		}
		if len(req) > 0 {
			s["required"] = req
		}
		return s
	default:
		return map[string]any{}
	}
}

func compileJSONSchemaMap(doc map[string]any) (*jsonschema.Schema, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	var inst any
	if err := json.Unmarshal(raw, &inst); err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("logic://output.schema.json", inst); err != nil {
		return nil, err
	}
	return c.Compile("logic://output.schema.json")
}

func normalizeAndValidateSchema(sch *jsonschema.Schema, val any) (any, error) {
	raw, err := json.Marshal(val)
	if err != nil {
		return nil, err
	}
	var norm any
	if err := json.Unmarshal(raw, &norm); err != nil {
		return nil, err
	}
	if err := sch.Validate(norm); err != nil {
		return nil, err
	}
	return norm, nil
}

func extractJSONFromLLMText(text string) (any, error) {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil, errors.New("empty LLM response")
	}
	if strings.HasPrefix(s, "```") {
		if idx := strings.Index(s, "\n"); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}
	var out any
	if err := json.Unmarshal([]byte(s), &out); err == nil {
		return out, nil
	}
	// Try extracting the outermost JSON object or array if minor prose wrapped it.
	if i := strings.IndexAny(s, "{["); i >= 0 {
		closeCh := byte('}')
		if s[i] == '[' {
			closeCh = ']'
		}
		if j := strings.LastIndexByte(s, closeCh); j > i {
			if err := json.Unmarshal([]byte(s[i:j+1]), &out); err == nil {
				return out, nil
			}
		}
	}
	return nil, fmt.Errorf("response is not valid JSON: %s", truncateStr(s, 160))
}

func renderLogicPrompt(tmpl string, params, resolved map[string]any) string {
	return reLogicTemplateVar.ReplaceAllStringFunc(tmpl, func(match string) string {
		m := reLogicTemplateVar.FindStringSubmatch(match)
		if len(m) < 2 {
			return match
		}
		path := strings.Split(m[1], ".")
		if len(path) == 1 {
			if v, ok := resolved[path[0]]; ok {
				return formatTemplateVal(v)
			}
			if v, ok := params[path[0]]; ok {
				return formatTemplateVal(v)
			}
			return ""
		}
		cur, ok := resolved[path[0]]
		if !ok {
			cur = params[path[0]]
		}
		for _, seg := range path[1:] {
			mp, ok := cur.(map[string]any)
			if !ok {
				return ""
			}
			// Support both direct props map and wrapped {"properties": {...}} object shapes.
			if next, exists := mp[seg]; exists {
				cur = next
			} else if props, hasProps := mp["properties"].(map[string]any); hasProps {
				cur = props[seg]
			} else {
				return ""
			}
		}
		return formatTemplateVal(cur)
	})
}

func formatTemplateVal(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case float64, int, int64, bool:
		return fmt.Sprint(x)
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

func matchReplayFixture(fixtures []spec.LLMReplayFixture, params map[string]any) *spec.LLMReplayFixture {
	var fallback *spec.LLMReplayFixture
	for i := range fixtures {
		fx := &fixtures[i]
		if len(fx.Match) == 0 {
			if fallback == nil {
				fallback = fx
			}
			continue
		}
		matched := true
		for k, want := range fx.Match {
			got, ok := params[k]
			if !ok || fmt.Sprint(got) != fmt.Sprint(want) {
				matched = false
				break
			}
		}
		if matched {
			return fx
		}
	}
	return fallback
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
