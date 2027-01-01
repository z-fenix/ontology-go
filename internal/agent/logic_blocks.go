package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

var reWholeBlockPlaceholder = regexp.MustCompile(`^\{\{\s*([A-Za-z0-9_.-]+)\s*\}\}$`)

// executeLogicBlocks runs a block-based AIP Logic DAG (llm.blocks[]) in deterministic topological order,
// recording an independent LOGIC_BLOCK execution span for every block in agent.execution_span.
func (rt *Runtime) executeLogicBlocks(
	ctx context.Context,
	caller Caller,
	ont *spec.CompiledOntology,
	ft *spec.FunctionType,
	req LogicExecuteRequest,
	mode, promptVersion string,
	sourceKind UsageSourceKind,
	compiledSchema *jsonschema.Schema,
	start time.Time,
) (*LogicExecuteResult, error) {
	ordered, err := spec.TopologicalOrderLogicBlocks(ft.LLM.Blocks)
	if err != nil {
		return nil, &LogicError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "LOGIC_BLOCK_CYCLE",
			Message: err.Error(),
		}
	}
	resultBlockID := ft.LLM.EffectiveResultBlockID()

	var replayFx *spec.LLMReplayFixture
	if mode == ProviderModeReplay {
		replayFx = req.ReplayFixture
		if replayFx == nil {
			replayFx = matchReplayFixture(ft.LLM.ReplayFixtures, req.Parameters)
		}
	}

	paramsCtx := make(map[string]any, len(req.Parameters)+len(req.ResolvedObjects))
	for k, v := range req.Parameters {
		paramsCtx[k] = v
	}
	for k, v := range req.ResolvedObjects {
		if req.SimulateCaller {
			v = trimValueForCaller(ont, caller, v)
		}
		paramsCtx[k] = v
	}

	allowedCitations := NewAllowedCitationSet()
	if len(req.ResolvedObjects) > 0 {
		resObjs := req.ResolvedObjects
		if req.SimulateCaller {
			resObjs = trimResolvedObjectsForCaller(ont, caller, resObjs)
		}
		allowedCitations.IngestValue(resObjs)
	}

	blockOutputs := make(map[string]any, len(ordered))
	blockTraces := make([]LogicBlockTrace, 0, len(ordered))
	spans := make([]ExecutionSpan, 0, len(ordered)+2)
	var toolTraces []LogicToolTrace
	var totalInTok, totalOutTok int64
	var totalCost float64
	var liveProviderName, lastModelName string
	if mode == ProviderModeReplay {
		liveProviderName = "replay"
		lastModelName = firstNonEmptyStr(req.Model, ft.LLM.Model.Name, "replay-fixture")
	}

	for _, blk := range ordered {
		bStart := time.Now()
		var (
			bIn       any
			bOut      any
			bInTok    int64
			bOutTok   int64
			bCost     float64
			bErr      error
			bLogicErr *LogicError
		)

		// Explicit replay block override if supplied in fixture.BlockOutputs.
		if mode == ProviderModeReplay && replayFx != nil && replayFx.BlockOutputs != nil {
			if override, ok := replayFx.BlockOutputs[blk.ID]; ok {
				bOut = override
				if blk.Kind == spec.LogicBlockLLMStructured {
					bInTok, bOutTok = 120, 48
					bCost = estimateCostCNY(lastModelName, bInTok, bOutTok, 0)
				}
				goto recordBlock
			}
		}

		switch blk.Kind {
		case spec.LogicBlockQueryObjects:
			targetType := blk.ObjectType
			if targetType == "" {
				targetType = blk.InterfaceType
			}
			limit := blk.Limit
			if limit <= 0 {
				limit = 50
			}
			resolvedWhere := resolveLogicValue(blk.Where, paramsCtx, blockOutputs)
			queryInput := map[string]any{
				"objectType": targetType,
				"pageSize":   limit,
			}
			if wm, ok := resolvedWhere.(map[string]any); ok && len(wm) > 0 {
				queryInput["where"] = wm
			}
			if blk.OrderBy != "" {
				queryInput["orderBy"] = blk.OrderBy
			}
			bIn = queryInput
			if rt.Config.QueryURL != "" {
				out, isErr := rt.executeReadOnlyLogicTool(ctx, caller, ont, req.ScenarioID, "objects_search", queryInput)
				if isErr {
					bLogicErr = &LogicError{
						Status:  http.StatusBadGateway,
						Code:    "LOGIC_BLOCK_QUERY_FAILED",
						Message: fmt.Sprintf("query_objects block %q failed: %v", blk.ID, out),
					}
					bErr = bLogicErr
				} else {
					bOut = normalizeQueryObjectsOutput(out)
					allowedCitations.IngestToolOutput("objects_search", queryInput, out)
					toolTraces = append(toolTraces, LogicToolTrace{Tool: "objects_search", Input: queryInput, Output: out})
				}
			} else if mode == ProviderModeReplay {
				// No live query-service configured in offline unit test: return matching resolvedObjects slice if present.
				if rows, ok := req.ResolvedObjects[targetType]; ok {
					bOut = rows
				} else {
					bOut = []any{}
				}
			} else {
				bLogicErr = &LogicError{
					Status:  http.StatusServiceUnavailable,
					Code:    "QUERY_SERVICE_UNAVAILABLE",
					Message: fmt.Sprintf("query_objects block %q requires ONTO_QUERY_URL", blk.ID),
				}
				bErr = bLogicErr
			}

		case spec.LogicBlockCallFunction:
			resolvedArgs, _ := resolveLogicValue(blk.Arguments, paramsCtx, blockOutputs).(map[string]any)
			if resolvedArgs == nil {
				resolvedArgs = map[string]any{}
			}
			bIn = map[string]any{"functionType": blk.FunctionType, "arguments": resolvedArgs}
			targetFT := ont.FunctionTypes[blk.FunctionType]
			if targetFT == nil {
				bLogicErr = &LogicError{
					Status:  http.StatusNotFound,
					Code:    "FUNCTION_TYPE_NOT_FOUND",
					Message: fmt.Sprintf("call_function block %q references unknown functionType %q", blk.ID, blk.FunctionType),
				}
				bErr = bLogicErr
			} else if targetFT.IsLLM() {
				subRes, err := rt.ExecuteLogic(ctx, caller, LogicExecuteRequest{
					Ontology:             ont.APIName,
					FunctionName:         targetFT.APIName,
					Parameters:           resolvedArgs,
					ProviderMode:         mode,
					Provider:             req.Provider,
					Model:                req.Model,
					ScenarioID:           req.ScenarioID,
					SimulateCaller:       req.SimulateCaller,
					SourceKind:           sourceKind,
					SkipTrace:            true,
					LiveProviderOverride: req.LiveProviderOverride,
				})
				if err != nil {
					if le, ok := err.(*LogicError); ok {
						bLogicErr = le
					}
					bErr = err
				} else {
					bOut = subRes.Output
					bInTok += subRes.InputTokens
					bOutTok += subRes.OutputTokens
					bCost += subRes.CostCNY
				}
			} else if rt.Config.QueryURL != "" {
				out, err := rt.callQueryFunctionForLogicBlock(ctx, caller, ont.APIName, req.ScenarioID, targetFT.APIName, resolvedArgs)
				if err != nil {
					bLogicErr = &LogicError{
						Status:  http.StatusBadGateway,
						Code:    "LOGIC_BLOCK_FUNCTION_FAILED",
						Message: fmt.Sprintf("call_function block %q (%s) failed: %v", blk.ID, targetFT.APIName, err),
					}
					bErr = bLogicErr
				} else {
					bOut = out
				}
			} else {
				bLogicErr = &LogicError{
					Status:  http.StatusServiceUnavailable,
					Code:    "QUERY_SERVICE_UNAVAILABLE",
					Message: fmt.Sprintf("call_function block %q requires ONTO_QUERY_URL or replay blockOutputs[%q]", blk.ID, blk.ID),
				}
				bErr = bLogicErr
			}

		case spec.LogicBlockCELCompute:
			bIn = map[string]any{"expression": blk.Expression}
			val, err := expr.EvalLogicBlockExpr(blk.Expression, paramsCtx, blockOutputs)
			if err != nil {
				bLogicErr = &LogicError{
					Status:  http.StatusUnprocessableEntity,
					Code:    "LOGIC_BLOCK_CEL_ERROR",
					Message: fmt.Sprintf("cel_compute block %q failed: %v", blk.ID, err),
				}
				bErr = bLogicErr
			} else {
				bOut = val
			}

		case spec.LogicBlockConditional:
			bIn = map[string]any{"condition": blk.Condition}
			condVal, err := expr.EvalLogicBlockBool(blk.Condition, paramsCtx, blockOutputs)
			if err != nil {
				bLogicErr = &LogicError{
					Status:  http.StatusUnprocessableEntity,
					Code:    "LOGIC_BLOCK_CONDITION_ERROR",
					Message: fmt.Sprintf("conditional block %q failed: %v", blk.ID, err),
				}
				bErr = bLogicErr
			} else if condVal {
				bOut = resolveLogicValue(blk.Then, paramsCtx, blockOutputs)
			} else {
				bOut = resolveLogicValue(blk.Else, paramsCtx, blockOutputs)
			}

		case spec.LogicBlockLLMStructured:
			sysPrompt := ""
			tmpl := ""
			if blk.Prompt != nil {
				sysPrompt = blk.Prompt.System
				tmpl = blk.Prompt.Template
			}
			renderedPrompt := renderLogicBlockTemplate(tmpl, paramsCtx, blockOutputs)
			bIn = map[string]any{"system": sysPrompt, "prompt": renderedPrompt}
			if mode == ProviderModeReplay {
				if replayFx != nil && blk.ID == resultBlockID && replayFx.Output != nil {
					bOut = replayFx.Output
					bInTok = replayFx.InputTokens
					bOutTok = replayFx.OutputTokens
					if bInTok == 0 {
						bInTok = 160
					}
					if bOutTok == 0 {
						bOutTok = 64
					}
					bCost = estimateCostCNY(lastModelName, bInTok, bOutTok, 0)
				} else {
					bLogicErr = &LogicError{
						Status:  http.StatusUnprocessableEntity,
						Code:    "REPLAY_FIXTURE_NOT_FOUND",
						Message: fmt.Sprintf("replay fixture missing blockOutputs[%q] for llm_structured block", blk.ID),
					}
					bErr = bLogicErr
				}
			} else {
				modelSpec := ft.LLM.Model
				if blk.Model != nil {
					if blk.Model.Provider != "" {
						modelSpec.Provider = blk.Model.Provider
					}
					if blk.Model.Name != "" {
						modelSpec.Name = blk.Model.Name
					}
					if blk.Model.Temperature != nil {
						modelSpec.Temperature = blk.Model.Temperature
					}
					if blk.Model.MaxTokens > 0 {
						modelSpec.MaxTokens = blk.Model.MaxTokens
					}
				}
				prov, mName, perr := rt.selectLiveLogicProvider(req, modelSpec)
				if perr != nil {
					if le, ok := perr.(*LogicError); ok {
						bLogicErr = le
					}
					bErr = perr
				} else {
					liveProviderName = prov.Name()
					lastModelName = mName
					blkSchema := blk.OutputSchema
					if len(blkSchema) == 0 && blk.ID == resultBlockID {
						blkSchema = OutputJSONSchema(ft)
					}
					var blkCompiled *jsonschema.Schema
					if len(blkSchema) > 0 {
						blkCompiled, _ = compileJSONSchemaMap(blkSchema)
					}
					sysFinal := strings.TrimSpace(sysPrompt)
					if len(blkSchema) > 0 {
						rawSchema, _ := json.Marshal(blkSchema)
						sysFinal = strings.TrimSpace(sysFinal + "\nReturn ONLY valid JSON matching schema: " + string(rawSchema))
					}
					maxTok := int64(modelSpec.MaxTokens)
					if maxTok <= 0 {
						maxTok = 1024
					}
					resp, cerr := prov.Stream(ctx, ProviderRequest{
						Model:        mName,
						SystemBlocks: []SystemBlock{{Text: sysFinal}},
						Messages:     []Message{{Role: "user", Content: []ContentBlock{{Type: "text", Text: renderedPrompt}}}},
						MaxTokens:    maxTok,
						Temperature:  modelSpec.Temperature,
					}, nil)
					if cerr != nil {
						bLogicErr = &LogicError{
							Status:  http.StatusBadGateway,
							Code:    "LLM_PROVIDER_ERROR",
							Message: fmt.Sprintf("llm_structured block %q provider error: %v", blk.ID, cerr),
						}
						bErr = bLogicErr
					} else {
						bInTok = resp.Usage.InputTokens
						bOutTok = resp.Usage.OutputTokens
						bCost = resp.Usage.CostCNY
						if bCost == 0 {
							bCost = estimateCostCNY(mName, bInTok, bOutTok, resp.Usage.CacheReadTokens)
						}
						var textParts []string
						for _, cb := range resp.Blocks {
							if cb.Type == "text" && strings.TrimSpace(cb.Text) != "" {
								textParts = append(textParts, cb.Text)
							}
						}
						parsed, perr := extractStructuredJSON(strings.Join(textParts, "\n"))
						if perr != nil {
							bLogicErr = &LogicError{
								Status:  http.StatusUnprocessableEntity,
								Code:    "LOGIC_OUTPUT_SCHEMA_INVALID",
								Message: fmt.Sprintf("llm_structured block %q returned non-JSON output: %v", blk.ID, perr),
							}
							bErr = bLogicErr
						} else if blkCompiled != nil {
							normBlk, verr := normalizeAndValidateSchema(blkCompiled, parsed)
							if verr != nil {
								bLogicErr = &LogicError{
									Status:  http.StatusUnprocessableEntity,
									Code:    "LOGIC_OUTPUT_SCHEMA_INVALID",
									Message: fmt.Sprintf("llm_structured block %q output failed schema validation: %v", blk.ID, verr),
								}
								bErr = bLogicErr
							} else {
								bOut = normBlk
							}
						} else {
							bOut = parsed
						}
					}
				}
			}
		}

	recordBlock:
		durMS := max64(1, time.Since(bStart).Milliseconds())
		totalInTok += bInTok
		totalOutTok += bOutTok
		totalCost += bCost
		status := "SUCCEEDED"
		errMsg := ""
		if bErr != nil {
			status = "FAILED"
			errMsg = bErr.Error()
		} else {
			blockOutputs[blk.ID] = bOut
		}
		blockTraces = append(blockTraces, LogicBlockTrace{
			BlockID:      blk.ID,
			Kind:         blk.Kind,
			DependsOn:    append([]string(nil), blk.DependsOn...),
			Status:       status,
			Input:        bIn,
			Output:       bOut,
			DurationMS:   durMS,
			InputTokens:  bInTok,
			OutputTokens: bOutTok,
			ErrorMessage: errMsg,
		})
		inMap, _ := bIn.(map[string]any)
		spans = append(spans, ExecutionSpan{
			SpanKind:   SpanKindLogicBlock,
			Name:       blk.ID,
			InputJSON:  inMap,
			OutputJSON: map[string]any{"output": bOut},
			MetadataJSON: map[string]any{
				"blockId":   blk.ID,
				"blockKind": blk.Kind,
				"dependsOn": blk.DependsOn,
			},
			DurationMS:   durMS,
			InputTokens:  bInTok,
			OutputTokens: bOutTok,
			CostCNY:      bCost,
			Status:       status,
			ErrorMessage: errMsg,
		})
		if bErr != nil {
			if !req.SkipTrace {
				rt.recordExecutionTrace(ctx, ExecutionTrace{
					OrgID:           tenant.OrgFrom(ctx),
					Ontology:        ont.APIName,
					Kind:            TraceKindAIPLogic,
					FunctionName:    ft.APIName,
					PromptVersion:   promptVersion,
					ProviderMode:    mode,
					Model:           lastModelName,
					ActorID:         caller.ID,
					Markings:        caller.Markings,
					InputJSON:       map[string]any{"parameters": req.Parameters},
					OutputJSON:      map[string]any{"blockTrace": blockTraces},
					Status:          "FAILED",
					ErrorMessage:    errMsg,
					TotalDurationMS: max64(1, time.Since(start).Milliseconds()),
					InputTokens:     totalInTok,
					OutputTokens:    totalOutTok,
					CostCNY:         totalCost,
				}, spans)
			}
			if bLogicErr != nil {
				return nil, bLogicErr
			}
			return nil, bErr
		}
	}

	rawResult := blockOutputs[resultBlockID]
	normOut, err := normalizeAndValidateSchema(compiledSchema, rawResult)
	if err != nil {
		return nil, &LogicError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "LOGIC_OUTPUT_SCHEMA_INVALID",
			Message: fmt.Sprintf("result block %q output failed schema validation: %v", resultBlockID, err),
		}
	}
	_, verifiedOut, citReport, blockedErr := VerifyAndApplyCitationPolicy(ft.LLM.CitationPolicy, "", normOut, allowedCitations)
	normOut = verifiedOut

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
			Provider:      firstNonEmptyStr(liveProviderName, mode),
			Model:         firstNonEmptyStr(lastModelName, ft.LLM.Model.Name, "logic-blocks"),
			ProviderMode:  mode,
			InputTokens:   totalInTok,
			OutputTokens:  totalOutTok,
			CostCNY:       totalCost,
			LatencyMS:     latMS,
		})
	}
	if !req.SkipTrace {
		citStatus := "SUCCEEDED"
		traceStatus := "SUCCEEDED"
		traceErr := ""
		if blockedErr != nil {
			citStatus = "BLOCKED"
			traceStatus = "BLOCKED"
			traceErr = blockedErr.Error()
		}
		spans = append(spans, ExecutionSpan{
			SpanKind: SpanKindGuardrail,
			Name:     "citation_verification",
			OutputJSON: map[string]any{
				"policy":          citReport.Policy,
				"totalCount":      citReport.TotalCount,
				"verifiedCount":   len(citReport.Verified),
				"unverifiedCount": len(citReport.Unverified),
				"verifiedRatio":   citReport.VerifiedRatio,
			},
			DurationMS: 1,
			Status:     citStatus,
		})
		rt.recordExecutionTrace(ctx, ExecutionTrace{
			OrgID:           tenant.OrgFrom(ctx),
			Ontology:        ont.APIName,
			Kind:            TraceKindAIPLogic,
			FunctionName:    ft.APIName,
			PromptVersion:   promptVersion,
			ProviderMode:    mode,
			Model:           firstNonEmptyStr(lastModelName, ft.LLM.Model.Name, "logic-blocks"),
			ActorID:         caller.ID,
			Markings:        caller.Markings,
			InputJSON:       map[string]any{"parameters": req.Parameters},
			OutputJSON:      map[string]any{"output": normOut, "blockTrace": blockTraces, "citationVerification": citReport},
			Status:          traceStatus,
			ErrorMessage:    traceErr,
			TotalDurationMS: max64(1, int64(latMS)),
			InputTokens:     totalInTok,
			OutputTokens:    totalOutTok,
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
	return &LogicExecuteResult{
		Function:             ft.APIName,
		Ontology:             ont.APIName,
		OntologyVersion:      ont.Version,
		ProviderMode:         mode,
		Provider:             firstNonEmptyStr(liveProviderName, mode),
		Model:                firstNonEmptyStr(lastModelName, ft.LLM.Model.Name, "logic-blocks"),
		PromptVersion:        promptVersion,
		Output:               normOut,
		CitationVerification: &citReport,
		ToolTrace:            toolTraces,
		BlockTrace:           blockTraces,
		InputTokens:          totalInTok,
		OutputTokens:         totalOutTok,
		CostCNY:              totalCost,
		LatencyMS:            latMS,
		Attempts:             1,
	}, nil
}

func (rt *Runtime) callQueryFunctionForLogicBlock(ctx context.Context, caller Caller, ont, scenarioID, fnName string, args map[string]any) (any, error) {
	base := strings.TrimRight(rt.Config.QueryURL, "/")
	endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/functions/%s/execute", base, url.PathEscape(ont), url.PathEscape(fnName))
	body, _ := json.Marshal(map[string]any{"parameters": args})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	applyCallerForwardHeaders(req, caller, scenarioID)
	client := rt.Config.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return string(raw), nil
	}
	if v, ok := parsed["value"]; ok {
		return v, nil
	}
	if v, ok := parsed["output"]; ok {
		return v, nil
	}
	return parsed, nil
}

func normalizeQueryObjectsOutput(out any) any {
	m, ok := out.(map[string]any)
	if !ok {
		return out
	}
	if data, exists := m["data"]; exists {
		return data
	}
	return out
}

func lookupLogicPath(path string, params, blocks map[string]any) (any, bool) {
	segs := strings.Split(strings.TrimSpace(path), ".")
	if len(segs) == 0 {
		return nil, false
	}
	var cur any
	var ok bool
	switch segs[0] {
	case "blocks":
		if len(segs) < 2 {
			return blocks, true
		}
		cur, ok = blocks[segs[1]]
		segs = segs[2:]
	case "params":
		if len(segs) < 2 {
			return params, true
		}
		cur, ok = params[segs[1]]
		segs = segs[2:]
	default:
		cur, ok = params[segs[0]]
		segs = segs[1:]
	}
	if !ok {
		return nil, false
	}
	for _, seg := range segs {
		mp, isMap := cur.(map[string]any)
		if !isMap {
			return nil, false
		}
		if next, exists := mp[seg]; exists {
			cur = next
		} else if props, hasProps := mp["properties"].(map[string]any); hasProps {
			cur, ok = props[seg]
			if !ok {
				return nil, false
			}
		} else {
			return nil, false
		}
	}
	return cur, true
}

func renderLogicBlockTemplate(tmpl string, params, blocks map[string]any) string {
	return reLogicTemplateVar.ReplaceAllStringFunc(tmpl, func(match string) string {
		m := reLogicTemplateVar.FindStringSubmatch(match)
		if len(m) < 2 {
			return match
		}
		val, ok := lookupLogicPath(m[1], params, blocks)
		if !ok || val == nil {
			return ""
		}
		switch x := val.(type) {
		case string:
			return x
		default:
			b, _ := json.Marshal(x)
			return string(b)
		}
	})
}

func resolveLogicValue(v any, params, blocks map[string]any) any {
	switch x := v.(type) {
	case string:
		if m := reWholeBlockPlaceholder.FindStringSubmatch(strings.TrimSpace(x)); len(m) == 2 {
			if val, ok := lookupLogicPath(m[1], params, blocks); ok {
				return val
			}
		}
		if strings.Contains(x, "{{") {
			return renderLogicBlockTemplate(x, params, blocks)
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, mv := range x {
			out[k] = resolveLogicValue(mv, params, blocks)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, iv := range x {
			out[i] = resolveLogicValue(iv, params, blocks)
		}
		return out
	default:
		return v
	}
}

func extractStructuredJSON(text string) (any, error) {
	s := strings.TrimSpace(text)
	if strings.HasPrefix(s, "```") {
		if idx := strings.Index(s, "\n"); idx >= 0 {
			s = s[idx+1:]
		}
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
		s = strings.TrimSpace(s)
	}
	var out any
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, err
	}
	return out, nil
}
