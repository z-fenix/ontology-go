package pipeline

import "testing"

// A branch stores the hash of the main pipeline from its first edit, so a pipeline without triggers must keep the hash
// that releases before the triggers computed. The hashes below come from v1.3.0.
func TestContentHashOfPipelinesWithoutTriggersMatchesEarlierReleases(t *testing.T) {
	orders := PipelineDefinition{
		APIName: "orders", DisplayName: "Orders", Status: "ACTIVE",
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Label: "Source", Config: NodeConfig{SourceKind: "INLINE", InlineRows: []map[string]any{{"id": "1"}}}},
			{ID: "out", Kind: NodeOutput, Label: "Output", Config: NodeConfig{TargetKind: TargetIcebergDataset, DatasetName: "orders_gold", DatasetWriteMode: IcebergModeOverwrite}},
		},
		Edges: []PipelineEdge{{ID: "e1", Source: "src", Target: "out"}},
	}
	stock := PipelineDefinition{
		APIName: "stock", DisplayName: "Stock", Description: "Stock per site", TargetObjectType: "Stock", Status: "PAUSED",
		Nodes: []PipelineNode{}, Edges: []PipelineEdge{}, ScheduleCron: "0 * * * *", WatermarkColumn: "updated_at", WatermarkLookback: "24h",
		DependsOnDatasets: []string{"stock_raw"}, CascadeEnabled: boolPtr(false), CooldownSeconds: 60,
	}
	for _, tc := range []struct {
		def  PipelineDefinition
		want string
	}{
		{orders, "711a0d230bbd7f9090511d88d8612068332363b33c4d4c5188b4b223a3157663"},
		{stock, "a5887a16c77ac799cd1ea87264daa65a78df6246552bc66a87325e3a03210205"},
	} {
		if got := tc.def.ContentHash(); got != tc.want {
			t.Errorf("%s: hash = %s, want %s", tc.def.APIName, got, tc.want)
		}
		tc.def.Triggers.Upstreams = []PipelineUpstreamTrigger{}
		if got := tc.def.ContentHash(); got != tc.want {
			t.Errorf("%s with an empty list of triggers: hash = %s, want %s", tc.def.APIName, got, tc.want)
		}
	}
}

func TestContentHashCoversTriggers(t *testing.T) {
	hash := func(ups ...PipelineUpstreamTrigger) string {
		return PipelineDefinition{APIName: "orders", Triggers: PipelineTriggers{Upstreams: ups}}.ContentHash()
	}
	orders := PipelineUpstreamTrigger{Kind: TriggerUpstreamObjectType, Name: "Order"}
	slower := orders
	slower.DebounceSeconds = 60
	seen := map[string]bool{hash(): true, hash(orders): true, hash(slower): true}
	if len(seen) != 3 {
		t.Fatalf("got %d different hashes for no trigger, a trigger and a changed trigger, want 3", len(seen))
	}
}
