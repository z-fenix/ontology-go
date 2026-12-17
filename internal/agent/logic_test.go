package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type staticOntSource struct{ ont *spec.CompiledOntology }

func (s staticOntSource) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }

type scriptedLiveProvider struct {
	name      string
	responses []*ProviderResponse
	calls     int
}

func (p *scriptedLiveProvider) Name() string         { return p.name }
func (p *scriptedLiveProvider) DefaultModel() string { return "gpt-4o-mini" }
func (p *scriptedLiveProvider) IsCloud() bool        { return false }
func (p *scriptedLiveProvider) Stream(_ context.Context, _ ProviderRequest, _ func(ProviderDelta)) (*ProviderResponse, error) {
	if p.calls >= len(p.responses) {
		return &ProviderResponse{Blocks: []ContentBlock{{Type: "text", Text: "{}"}}}, nil
	}
	r := p.responses[p.calls]
	p.calls++
	return r, nil
}

func sampleLogicOntology() *spec.CompiledOntology {
	return &spec.CompiledOntology{
		APIName: "mro",
		Version: 3,
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {APIName: "WorkOrder", PrimaryKey: "workOrderId"},
		},
		FunctionTypes: map[string]*spec.FunctionType{
			"triageWorkOrder": {
				APIName:     "triageWorkOrder",
				Kind:        spec.FunctionKindLLM,
				DisplayName: "AI Triage Work Order",
				ParamOrder:  []string{"workOrder"},
				Parameters: map[string]*spec.FunctionParam{
					"workOrder": {
						APIName:  "workOrder",
						Required: true,
						Type:     spec.FunctionDataType{Kind: spec.FKindObjectRef, ObjectType: "WorkOrder"},
					},
				},
				Output: spec.FunctionOutput{
					Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TStruct}},
					Fields: map[string]*spec.StructField{
						"riskLevel":  {APIName: "riskLevel", Type: spec.TypeRef{Base: spec.TString}, Required: true},
						"actionHint": {APIName: "actionHint", Type: spec.TypeRef{Base: spec.TString}, Required: true},
						"confidence": {APIName: "confidence", Type: spec.TypeRef{Base: spec.TDouble}, Required: true},
					},
				},
				LLM: &spec.LLMFunctionSpec{
					Model:         spec.LLMModelSpec{Provider: "openai", Name: "gpt-4o-mini", MaxTokens: 512},
					PromptVersion: "v1.0",
					Prompt: spec.LLMPromptSpec{
						System:   "Triage MRO work order strictly in JSON.",
						Template: "Evaluate WorkOrder {{workOrder}} ({{workOrder.summary}}).",
					},
					AllowedTools: []string{"objects_get", "objects_links"},
					MaxRetries:   2,
					ReplayFixtures: []spec.LLMReplayFixture{
						{
							Match: map[string]any{"workOrder": "WO-100"},
							ToolCalls: []spec.LLMToolCallFixture{
								{Tool: "objects_get", Input: map[string]any{"objectType": "WorkOrder", "pk": "WO-100"}, Output: map[string]any{"status": "OPEN"}},
							},
							Output: map[string]any{
								"riskLevel":  "HIGH",
								"actionHint": "Dispatch senior technician immediately",
								"confidence": 0.94,
							},
							InputTokens:  300,
							OutputTokens: 80,
						},
					},
				},
			},
		},
	}
}

func TestExecuteLogicLiveMissingProviderReturns503(t *testing.T) {
	rt := NewRuntime(NewMemoryStore(), staticOntSource{sampleLogicOntology()}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})
	ctx := tenant.WithOrg(context.Background(), "default")
	_, err := rt.ExecuteLogic(ctx, Caller{ID: "alice", OrgID: "default"}, LogicExecuteRequest{
		Ontology:     "mro",
		FunctionName: "triageWorkOrder",
		Parameters:   map[string]any{"workOrder": "WO-100"},
	})
	var lerr *LogicError
	if !errors.As(err, &lerr) || lerr.Status != http.StatusServiceUnavailable || lerr.Code != "LLM_PROVIDER_NOT_CONFIGURED" {
		t.Fatalf("expected 503 LLM_PROVIDER_NOT_CONFIGURED, got %v", err)
	}
}

func TestExecuteLogicReplayModeAndQuotaEnforcement(t *testing.T) {
	rt := NewRuntime(NewMemoryStore(), staticOntSource{sampleLogicOntology()}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})
	ctx := tenant.WithOrg(context.Background(), "default")

	res, err := rt.ExecuteLogic(ctx, Caller{ID: "alice", OrgID: "default"}, LogicExecuteRequest{
		Ontology:     "mro",
		FunctionName: "triageWorkOrder",
		Parameters:   map[string]any{"workOrder": "WO-100"},
		ProviderMode: ProviderModeReplay,
	})
	if err != nil {
		t.Fatalf("replay execution failed: %v", err)
	}
	if res.ProviderMode != ProviderModeReplay || res.InputTokens != 300 || len(res.ToolTrace) != 1 {
		t.Fatalf("unexpected replay result: %+v", res)
	}
	outMap, ok := res.Output.(map[string]any)
	if !ok || outMap["riskLevel"] != "HIGH" {
		t.Fatalf("unexpected replay output: %#v", res.Output)
	}

	// Set tight function token cap -> next call returns 429 AI_QUOTA_EXCEEDED.
	if _, err := rt.Quotas.UpsertPolicy(ctx, QuotaPolicy{
		ScopeKind:       QuotaScopeLogicFunction,
		ScopeID:         "mro:triageWorkOrder",
		DailyTokenLimit: 350, // already used 380 tokens
		Enabled:         true,
	}); err != nil {
		t.Fatalf("upsert quota policy: %v", err)
	}
	_, err = rt.ExecuteLogic(ctx, Caller{ID: "alice", OrgID: "default"}, LogicExecuteRequest{
		Ontology:     "mro",
		FunctionName: "triageWorkOrder",
		Parameters:   map[string]any{"workOrder": "WO-100"},
		ProviderMode: ProviderModeReplay,
	})
	var qerr *QuotaExceededError
	if !errors.As(err, &qerr) || qerr.HTTPStatus() != http.StatusTooManyRequests {
		t.Fatalf("expected 429 QuotaExceededError, got %v", err)
	}
}

func TestExecuteLogicLiveToolLoopAndSchemaRepairRetry(t *testing.T) {
	// Mock query-service for read-only objects_get tool call.
	qSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/ontologies/mro/objects/WorkOrder/WO-100" {
			_ = json.NewEncoder(w).Encode(map[string]any{"pk": "WO-100", "properties": map[string]any{"summary": "Hydraulic leak"}})
			return
		}
		http.NotFound(w, r)
	}))
	defer qSrv.Close()

	mockProv := &scriptedLiveProvider{
		name: "openai",
		responses: []*ProviderResponse{
			// Round 1: invoke allowed read-only tool + forbidden write tool (must be blocked).
			{
				Blocks: []ContentBlock{
					{Type: "tool_use", ToolUseID: "c1", ToolName: "objects_get", ToolInput: map[string]any{"objectType": "WorkOrder", "pk": "WO-100"}},
					{Type: "tool_use", ToolUseID: "c2", ToolName: "action_apply", ToolInput: map[string]any{"action": "groundAircraft"}},
				},
				Usage: Usage{InputTokens: 120, OutputTokens: 40, CostCNY: 0.01},
			},
			// Attempt 1 final: schema violation (missing required confidence).
			{
				Blocks: []ContentBlock{{Type: "text", Text: `{"riskLevel":"HIGH","actionHint":"Inspect pump"}`}},
				Usage:  Usage{InputTokens: 180, OutputTokens: 30, CostCNY: 0.01},
			},
			// Attempt 2 repair: valid JSON conforming to schema.
			{
				Blocks: []ContentBlock{{Type: "text", Text: "```json\n{\"riskLevel\":\"HIGH\",\"actionHint\":\"Inspect pump\",\"confidence\":0.91}\n```"}},
				Usage:  Usage{InputTokens: 200, OutputTokens: 35, CostCNY: 0.01},
			},
		},
	}

	rt := NewRuntime(NewMemoryStore(), staticOntSource{sampleLogicOntology()}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{
		QueryURL: qSrv.URL,
	})
	ctx := tenant.WithOrg(context.Background(), "default")
	res, err := rt.ExecuteLogic(ctx, Caller{ID: "alice", OrgID: "default"}, LogicExecuteRequest{
		Ontology:             "mro",
		FunctionName:         "triageWorkOrder",
		Parameters:           map[string]any{"workOrder": "WO-100"},
		ProviderMode:         ProviderModeLive,
		LiveProviderOverride: mockProv,
	})
	if err != nil {
		t.Fatalf("live execution with schema repair failed: %v", err)
	}
	if res.ProviderMode != ProviderModeLive || res.Attempts != 2 || len(res.ToolTrace) != 2 {
		t.Fatalf("unexpected live result: %+v", res)
	}
	if res.ToolTrace[0].IsError || !res.ToolTrace[1].IsError {
		t.Fatalf("expected objects_get allowed and action_apply forbidden, got trace: %+v", res.ToolTrace)
	}
	outMap := res.Output.(map[string]any)
	if outMap["confidence"].(float64) != 0.91 {
		t.Fatalf("unexpected repaired output: %+v", outMap)
	}
}
