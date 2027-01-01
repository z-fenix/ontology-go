package pipeline

import (
	"context"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestMaterializeBatchScopesExpectationsToOutputAncestors(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mro",
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {
				APIName:    "WorkOrder",
				PrimaryKey: "workOrderId",
				TableName:  "obj_work_order",
				Properties: map[string]*spec.Property{
					"workOrderId": {APIName: "workOrderId", Type: spec.TypeRef{Base: spec.TString}},
					"tailNumber":  {APIName: "tailNumber", Type: spec.TypeRef{Base: spec.TString}},
				},
				PropertyOrder: []string{"workOrderId", "tailNumber"},
			},
			"FleetSummary": {
				APIName:    "FleetSummary",
				PrimaryKey: "category",
				TableName:  "obj_fleet_summary",
				Properties: map[string]*spec.Property{
					"category":    {APIName: "category", Type: spec.TypeRef{Base: spec.TString}},
					"order_count": {APIName: "order_count", Type: spec.TypeRef{Base: spec.TInteger}},
				},
				PropertyOrder: []string{"category", "order_count"},
			},
		},
	}

	store := NewMemoryStore()
	def, err := store.UpsertDefinition(context.Background(), PipelineDefinition{
		Ontology: "mro",
		APIName:  "multiOutputScopedQuality",
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "INLINE"}},
			{
				ID:   "gate_wo",
				Kind: NodeExpectations,
				Config: NodeConfig{
					Rules: []QualityRule{
						{Name: "tail_required", Kind: RuleNotNull, Field: "tailNumber", Severity: SeverityFail},
					},
				},
			},
			{
				ID:   "agg_summary",
				Kind: NodeAggregate,
				Config: NodeConfig{
					GroupBy:      []string{"category"},
					Aggregations: []AggregateExpr{{OutputField: "order_count", Op: "COUNT"}},
				},
			},
			{
				ID:   "out_wo",
				Kind: NodeOutput,
				Config: NodeConfig{
					TargetKind:       TargetObjectType,
					TargetObjectType: "WorkOrder",
					PKField:          "workOrderId",
				},
			},
			{
				ID:   "out_summary",
				Kind: NodeOutput,
				Config: NodeConfig{
					TargetKind:       TargetObjectType,
					TargetObjectType: "FleetSummary",
					PKField:          "category",
				},
			},
		},
		Edges: []PipelineEdge{
			{ID: "e1", Source: "src", Target: "gate_wo"},
			{ID: "e2", Source: "gate_wo", Target: "out_wo"},
			{ID: "e3", Source: "src", Target: "agg_summary"},
			{ID: "e4", Source: "agg_summary", Target: "out_summary"},
		},
	})
	if err != nil {
		t.Fatalf("upsert multi-output pipeline: %v", err)
	}

	exec := NewExecutor(nil, store)

	// Branch B (out_summary) has no tailNumber column and no EXPECTATIONS ancestor; must succeed without tripping gate_wo.
	sumRes, err := exec.MaterializeBatch(context.Background(), ont, RunnerMaterializeRequest{
		RunID:            "prun_scoped_1",
		Ontology:         "mro",
		PipelineID:       def.ID,
		PipelineName:     def.APIName,
		TargetObjectType: "FleetSummary",
		OutputNodeID:     "out_summary",
		Rows: []map[string]any{
			{"category": "ENGINE", "order_count": 3},
		},
	})
	if err != nil {
		t.Fatalf("materialize branch B: %v", err)
	}
	if sumRes.Status != "SUCCEEDED" || sumRes.OutputRows != 1 {
		t.Fatalf("expected branch B SUCCEEDED with 1 row, got %+v", sumRes)
	}

	// Branch A (out_wo) has gate_wo as ancestor; missing tailNumber must still block branch A.
	woRes, err := exec.MaterializeBatch(context.Background(), ont, RunnerMaterializeRequest{
		RunID:            "prun_scoped_1",
		Ontology:         "mro",
		PipelineID:       def.ID,
		PipelineName:     def.APIName,
		TargetObjectType: "WorkOrder",
		OutputNodeID:     "out_wo",
		Rows: []map[string]any{
			{"workOrderId": "WO-1", "tailNumber": ""},
		},
	})
	if err != nil {
		t.Fatalf("materialize branch A: %v", err)
	}
	if woRes.Status != "BLOCKED_BY_QUALITY" || woRes.OutputRows != 0 {
		t.Fatalf("expected branch A BLOCKED_BY_QUALITY, got %+v", woRes)
	}
}
