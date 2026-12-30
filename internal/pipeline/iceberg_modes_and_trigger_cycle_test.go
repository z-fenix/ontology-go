package pipeline

import (
	"testing"
)

func TestPipelineIcebergMergeAndSCD2ValidationAndTriggerCycles(t *testing.T) {
	// 1. Valid MERGE pipeline compiles cleanly.
	mergeDef := &PipelineDefinition{
		APIName: "orders_merge",
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "INLINE", InlineRows: []map[string]any{{"id": "1", "val": 10}}}},
			{ID: "out", Kind: NodeOutput, Config: NodeConfig{
				TargetKind:       TargetIcebergDataset,
				DatasetName:      "orders_gold",
				DatasetWriteMode: IcebergModeMerge,
				MergeKeys:        []string{"id"},
				DeleteWhen:       "_op = 'DELETE'",
			}},
		},
		Edges: []PipelineEdge{{ID: "e1", Source: "src", Target: "out"}},
	}
	if _, err := ValidateAndSortDAG(mergeDef, nil); err != nil {
		t.Fatalf("expected MERGE pipeline to validate, got: %v", err)
	}

	// 2. MERGE without mergeKeys fails validation.
	badMerge := *mergeDef
	badMerge.Nodes = []PipelineNode{
		mergeDef.Nodes[0],
		{ID: "out", Kind: NodeOutput, Config: NodeConfig{
			TargetKind:       TargetIcebergDataset,
			DatasetName:      "orders_gold",
			DatasetWriteMode: IcebergModeMerge,
		}},
	}
	if _, err := ValidateAndSortDAG(&badMerge, nil); err == nil {
		t.Fatalf("expected MERGE without mergeKeys to fail")
	}

	// 3. Valid SCD_TYPE_2 pipeline compiles cleanly; missing businessKeys fails.
	scdDef := &PipelineDefinition{
		APIName: "customers_scd2",
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "INLINE", InlineRows: []map[string]any{{"cust_id": "C1", "tier": "GOLD", "seq": 1}}}},
			{ID: "out", Kind: NodeOutput, Config: NodeConfig{
				TargetKind:       TargetIcebergDataset,
				DatasetName:      "customers_history",
				DatasetWriteMode: IcebergModeSCDType2,
				BusinessKeys:     []string{"cust_id"},
				OrderByColumn:    "seq",
			}},
		},
		Edges: []PipelineEdge{{ID: "e1", Source: "src", Target: "out"}},
	}
	if _, err := ValidateAndSortDAG(scdDef, nil); err != nil {
		t.Fatalf("expected SCD_TYPE_2 pipeline to validate, got: %v", err)
	}
	badSCD := *scdDef
	badSCD.Nodes = []PipelineNode{
		scdDef.Nodes[0],
		{ID: "out", Kind: NodeOutput, Config: NodeConfig{
			TargetKind:       TargetIcebergDataset,
			DatasetName:      "customers_history",
			DatasetWriteMode: IcebergModeSCDType2,
		}},
	}
	if _, err := ValidateAndSortDAG(&badSCD, nil); err == nil {
		t.Fatalf("expected SCD_TYPE_2 without businessKeys to fail")
	}

	// 4. Cross-pipeline triggers.upstreams[] cycle detection (P1 writes dsA, triggered by ObjB; P2 writes ObjB, triggered by dsA).
	p1 := PipelineDefinition{
		ID:      "p1",
		APIName: "pipe_a",
		Status:  "ACTIVE",
		Triggers: PipelineTriggers{
			Upstreams: []PipelineUpstreamTrigger{{Kind: TriggerUpstreamObjectType, Name: "Order"}},
		},
		Nodes: []PipelineNode{
			{ID: "out", Kind: NodeOutput, Config: NodeConfig{TargetKind: TargetIcebergDataset, DatasetName: "ds_a"}},
		},
	}
	p2 := PipelineDefinition{
		ID:      "p2",
		APIName: "pipe_b",
		Status:  "ACTIVE",
		Triggers: PipelineTriggers{
			Upstreams: []PipelineUpstreamTrigger{{Kind: TriggerUpstreamIcebergDataset, Name: "ds_a"}},
		},
		Nodes: []PipelineNode{
			{ID: "out", Kind: NodeOutput, Config: NodeConfig{TargetKind: TargetObjectType, TargetObjectType: "Order"}},
		},
	}
	err := DetectOrchestrationCycle("ops", []PipelineDefinition{p1, p2}, nil)
	if !IsOrchestrationCycle(err) {
		t.Fatalf("expected OrchestrationCycleError for cyclic triggers.upstreams, got: %v", err)
	}
}
