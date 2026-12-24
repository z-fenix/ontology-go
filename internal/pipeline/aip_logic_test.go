package pipeline

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func makeAIPLogicPipelineOntology() *spec.CompiledOntology {
	return &spec.CompiledOntology{
		APIName: "supply_chain",
		Version: 5,
		ObjectTypes: map[string]*spec.ObjectType{
			"SupplyOrder": {
				APIName:    "SupplyOrder",
				PrimaryKey: "orderId",
				TableName:  "obj.supply_order",
				Properties: map[string]*spec.Property{
					"orderId":  {APIName: "orderId", Type: spec.TypeRef{Base: spec.TString}},
					"severity": {APIName: "severity", Type: spec.TypeRef{Base: spec.TString}},
				},
			},
		},
		FunctionTypes: map[string]*spec.FunctionType{
			"assessDisruptionLogic": {
				APIName:    "assessDisruptionLogic",
				Kind:       spec.FunctionKindLLM,
				ParamOrder: []string{"order"},
				Parameters: map[string]*spec.FunctionParam{
					"order": {APIName: "order", Required: true, Type: spec.FunctionDataType{Kind: spec.FKindObjectRef, ObjectType: "SupplyOrder"}},
				},
				LLM: &spec.LLMFunctionSpec{
					Prompt: spec.LLMPromptSpec{Template: "Assess {{order}}"},
				},
			},
			"computeMargin": {
				APIName: "computeMargin",
				Kind:    spec.FunctionKindRuntime,
			},
		},
	}
}

func TestValidateAIPLogicNodeAndRunnerDispatch(t *testing.T) {
	ont := makeAIPLogicPipelineOntology()

	validDef := &PipelineDefinition{
		ID:       "pipe_ai_1",
		Ontology: "supply_chain",
		APIName:  "ai_disruption_enrichment",
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "INLINE", InlineRows: []map[string]any{{"orderId": "ORD-1"}}}},
			{ID: "ai", Kind: NodeAIPLogic, Config: NodeConfig{
				LogicFunction: "assessDisruptionLogic",
				InputMapping:  map[string]string{"order": "orderId"},
				OutputColumns: map[string]string{"severity": "ai_severity"},
				MaxRows:       100,
				Concurrency:   4,
				OnError:       "QUARANTINE",
				ProviderMode:  "replay",
			}},
			{ID: "out", Kind: NodeOutput, Config: NodeConfig{TargetKind: TargetObjectType, TargetObjectType: "SupplyOrder", PKField: "orderId"}},
		},
		Edges: []PipelineEdge{
			{ID: "e1", Source: "src", Target: "ai"},
			{ID: "e2", Source: "ai", Target: "out"},
		},
	}

	dag, err := ValidateAndSortDAG(validDef, ont)
	if err != nil {
		t.Fatalf("valid AIP_LOGIC DAG rejected: %v", err)
	}
	if !dag.RequiresRunner() {
		t.Fatal("AIP_LOGIC DAG must require standalone pipeline-runner")
	}

	// Reject non-LLM runtime function binding.
	badFn := *validDef
	badFn.Nodes = append([]PipelineNode(nil), validDef.Nodes...)
	badFn.Nodes[1].Config.LogicFunction = "computeMargin"
	if _, err := ValidateAndSortDAG(&badFn, ont); err == nil || !strings.Contains(err.Error(), "kind: llm") {
		t.Fatalf("expected non-LLM function rejection, got %v", err)
	}

	// Reject maxRows > 5000 and concurrency > 16.
	badRows := *validDef
	badRows.Nodes = append([]PipelineNode(nil), validDef.Nodes...)
	badRows.Nodes[1].Config.MaxRows = 5001
	if _, err := ValidateAndSortDAG(&badRows, ont); err == nil || !strings.Contains(err.Error(), "maxRows") {
		t.Fatalf("expected maxRows > 5000 rejection, got %v", err)
	}

	badConc := *validDef
	badConc.Nodes = append([]PipelineNode(nil), validDef.Nodes...)
	badConc.Nodes[1].Config.Concurrency = 17
	if _, err := ValidateAndSortDAG(&badConc, ont); err == nil || !strings.Contains(err.Error(), "concurrency") {
		t.Fatalf("expected concurrency > 16 rejection, got %v", err)
	}

	// Runner request fails closed with 503 LLM_PROVIDER_NOT_CONFIGURED when AgentBaseURL is unset.
	exec := &Executor{}
	ctx := tenant.WithOrg(context.Background(), "org-a")
	if _, err := exec.buildRunnerRequest(ctx, ont, dag, "run_1", "PREVIEW", 10, "alice"); err == nil {
		t.Fatal("expected 503 LLM_PROVIDER_NOT_CONFIGURED when AgentBaseURL is empty")
	} else {
		apiErr, ok := err.(*RunnerAPIError)
		if !ok || apiErr.Status != http.StatusServiceUnavailable || apiErr.Code != "LLM_PROVIDER_NOT_CONFIGURED" {
			t.Fatalf("expected 503 LLM_PROVIDER_NOT_CONFIGURED, got %#v", err)
		}
	}

	// When AgentBaseURL is configured and caller headers are present, AIPLogicTarget forwards them.
	exec.AgentBaseURL = "http://agent-service:8086"
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer jwt-caller-token")
	hdr.Set("X-Actor-Markings", "COMPARTMENT:OPS")
	ctxWithAuth := WithCallerHeaders(ctx, hdr)
	req, err := exec.buildRunnerRequest(ctxWithAuth, ont, dag, "run_2", "RUN", 0, "alice")
	if err != nil {
		t.Fatalf("buildRunnerRequest failed: %v", err)
	}
	if req.AIPLogicTarget == nil || req.AIPLogicTarget.BaseURL != "http://agent-service:8086" || req.AIPLogicTarget.AuthHeader != "Bearer jwt-caller-token" {
		t.Fatalf("unexpected AIPLogicTarget: %+v", req.AIPLogicTarget)
	}
}
