package agent

import (
	"context"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

type blockTestOntSource struct{ ont *spec.CompiledOntology }

func (s blockTestOntSource) Active(context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestExecuteLogicBlocksDAGWaterfallAndLiveFailClosed(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mro",
		Version: 1,
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {APIName: "WorkOrder", PrimaryKey: "id"},
		},
		FunctionTypes: map[string]*spec.FunctionType{
			"triageDag": {
				APIName: "triageDag",
				Kind:    spec.FunctionKindLLM,
				Parameters: map[string]*spec.FunctionParam{
					"threshold": {APIName: "threshold", Required: true, Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TInteger}}},
				},
				ParamOrder: []string{"threshold"},
				Output: spec.FunctionOutput{
					Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TStruct}},
					Fields: map[string]*spec.StructField{
						"band":  {APIName: "band", Required: true, Type: spec.TypeRef{Base: spec.TString}},
						"count": {APIName: "count", Required: true, Type: spec.TypeRef{Base: spec.TInteger}},
					},
					FieldOrder: []string{"band", "count"},
				},
				LLM: &spec.LLMFunctionSpec{
					Blocks: []spec.LLMLogicBlock{
						{ID: "fetch", Kind: spec.LogicBlockQueryObjects, ObjectType: "WorkOrder", Limit: 10},
						{ID: "count", Kind: spec.LogicBlockCELCompute, DependsOn: []string{"fetch"}, Expression: "size(blocks.fetch)"},
						{ID: "band", Kind: spec.LogicBlockConditional, DependsOn: []string{"count"}, Condition: "blocks.count >= params.threshold", Then: "CRITICAL", Else: "NORMAL"},
						{ID: "summarize", Kind: spec.LogicBlockLLMStructured, DependsOn: []string{"count", "band"}, Prompt: &spec.LLMPromptSpec{Template: "Count={{blocks.count}}, Band={{blocks.band}}"}},
					},
					ResultBlock: "summarize",
					ReplayFixtures: []spec.LLMReplayFixture{
						{
							BlockOutputs: map[string]any{
								"summarize": map[string]any{"band": "CRITICAL", "count": 2},
							},
						},
					},
				},
			},
		},
	}

	traceStore := NewMemoryTraceStore()
	rt := &Runtime{
		Ontologies: blockTestOntSource{ont: ont},
		Traces:     traceStore,
	}

	res, err := rt.ExecuteLogic(context.Background(), Caller{ID: "alice", OrgID: "default"}, LogicExecuteRequest{
		Ontology:     "mro",
		FunctionName: "triageDag",
		Parameters:   map[string]any{"threshold": 2},
		ResolvedObjects: map[string]any{
			"WorkOrder": []any{
				map[string]any{"id": "WO-1"},
				map[string]any{"id": "WO-2"},
			},
		},
		ProviderMode: ProviderModeReplay,
	})
	if err != nil {
		t.Fatalf("ExecuteLogic replay failed: %v", err)
	}
	if len(res.BlockTrace) != 4 {
		t.Fatalf("expected 4 block traces, got %d", len(res.BlockTrace))
	}
	if res.BlockTrace[1].BlockID != "count" || res.BlockTrace[1].Output != int64(2) {
		t.Fatalf("unexpected count block output: %+v", res.BlockTrace[1])
	}
	if res.BlockTrace[2].BlockID != "band" || res.BlockTrace[2].Output != "CRITICAL" {
		t.Fatalf("unexpected band block output: %+v", res.BlockTrace[2])
	}

	traces, err := traceStore.ListTraces(context.Background(), TraceFilter{Ontology: "mro", Limit: 5})
	if err != nil || len(traces) != 1 {
		t.Fatalf("expected 1 persisted trace, got %d (err=%v)", len(traces), err)
	}
	detail, err := traceStore.GetTrace(context.Background(), "mro", traces[0].ID)
	if err != nil {
		t.Fatalf("GetTrace: %v", err)
	}
	logicSpans := 0
	for _, sp := range detail.Spans {
		if sp.SpanKind == SpanKindLogicBlock {
			logicSpans++
		}
	}
	if logicSpans != 4 {
		t.Fatalf("expected 4 LOGIC_BLOCK spans in waterfall, got %d", logicSpans)
	}

	// Live mode without configured LLM provider must strictly fail closed (HTTP 503).
	_, err = rt.ExecuteLogic(context.Background(), Caller{ID: "alice", OrgID: "default"}, LogicExecuteRequest{
		Ontology:     "mro",
		FunctionName: "triageDag",
		Parameters:   map[string]any{"threshold": 2},
		ProviderMode: ProviderModeLive,
	})
	if err == nil {
		t.Fatalf("expected live mode error when providers/query-service are not configured")
	}
}
