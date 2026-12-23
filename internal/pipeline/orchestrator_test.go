package pipeline

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func boolPtr(v bool) *bool { return &v }

func TestDetectOrchestrationCycleAcrossDatasetsPipelinesAndMaterializations(t *testing.T) {
	// Dataset raw_events -> Pipeline p1 -> ObjectType Order -> Materialization m1 -> Dataset gold_orders
	// Adding Pipeline p2: gold_orders -> raw_events MUST trigger OrchestrationCycleError!
	p1 := PipelineDefinition{
		ID:                "pipe_1",
		Ontology:          "supply",
		APIName:           "ingestOrders",
		Status:            "ACTIVE",
		DependsOnDatasets: []string{"raw_events"},
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "ICEBERG_DATASET", DatasetName: "raw_events"}},
			{ID: "out", Kind: NodeOutput, Config: NodeConfig{TargetKind: TargetObjectType, TargetObjectType: "Order", PKField: "id"}},
		},
		Edges: []PipelineEdge{{ID: "e1", Source: "src", Target: "out"}},
	}
	m1 := MaterializationJob{
		ID:          "mat_1",
		Ontology:    "supply",
		ObjectType:  "Order",
		DatasetName: "gold_orders",
		Status:      MaterializationStatusActive,
	}
	// Acyclic case succeeds.
	if err := DetectOrchestrationCycle("supply", []PipelineDefinition{p1}, []MaterializationJob{m1}); err != nil {
		t.Fatalf("expected acyclic graph to pass, got %v", err)
	}

	// Cyclic pipeline feeding back into raw_events fails with OrchestrationCycleError.
	pCycle := PipelineDefinition{
		ID:                "pipe_2",
		Ontology:          "supply",
		APIName:           "loopBack",
		Status:            "ACTIVE",
		DependsOnDatasets: []string{"gold_orders"},
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "ICEBERG_DATASET", DatasetName: "gold_orders"}},
			{ID: "out", Kind: NodeOutput, Config: NodeConfig{TargetKind: TargetIcebergDataset, DatasetName: "raw_events"}},
		},
		Edges: []PipelineEdge{{ID: "e2", Source: "src", Target: "out"}},
	}
	err := DetectOrchestrationCycle("supply", []PipelineDefinition{p1, pCycle}, []MaterializationJob{m1})
	if !IsOrchestrationCycle(err) {
		t.Fatalf("expected OrchestrationCycleError, got %v", err)
	}
}

func TestOrchestratorIdempotentCascadeCooldownMaxDepthAndTopologicalBackfill(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "org_alpha")
	ont := &spec.CompiledOntology{
		APIName: "supply",
		ObjectTypes: map[string]*spec.ObjectType{
			"Order": {
				APIName:    "Order",
				PrimaryKey: "id",
				Properties: map[string]*spec.Property{"id": {APIName: "id", Type: spec.TypeRef{Base: spec.TString}}},
			},
		},
	}

	runnerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"runId":    "prun_mock",
			"status":   "QUEUED",
			"runnerId": "runner-test",
		})
	}))
	defer runnerSrv.Close()

	pStore := NewMemoryStore()
	exec := NewExecutor(nil, pStore)
	exec.Runner = NewRunnerClient(runnerSrv.URL, "")
	orch := NewOrchestrator(nil, exec, nil)
	now := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	orch.NowFn = func() time.Time { return now }

	// Chain: bronze_ds -> pipe_silver -> silver_ds -> pipe_gold -> Order
	pSilver, err := pStore.UpsertDefinition(ctx, PipelineDefinition{
		ID:                "pipe_silver",
		Ontology:          "supply",
		APIName:           "buildSilver",
		DisplayName:       "Build Silver",
		Status:            "ACTIVE",
		DependsOnDatasets: []string{"bronze_ds"},
		CascadeEnabled:    boolPtr(true),
		CooldownSeconds:   60,
		Nodes: []PipelineNode{
			{ID: "s1", Kind: NodeSource, Config: NodeConfig{SourceKind: "INLINE", InlineRows: []map[string]any{{"id": "1"}}}},
			{ID: "o1", Kind: NodeOutput, Config: NodeConfig{TargetKind: TargetIcebergDataset, DatasetName: "silver_ds", PKField: "id"}},
		},
		Edges: []PipelineEdge{{ID: "e1", Source: "s1", Target: "o1"}},
	})
	if err != nil {
		t.Fatalf("upsert pSilver: %v", err)
	}
	pGold, err := pStore.UpsertDefinition(ctx, PipelineDefinition{
		ID:                "pipe_gold",
		Ontology:          "supply",
		APIName:           "buildGold",
		DisplayName:       "Build Gold",
		Status:            "ACTIVE",
		DependsOnDatasets: []string{"silver_ds"},
		CascadeEnabled:    boolPtr(true),
		Nodes: []PipelineNode{
			{ID: "s2", Kind: NodeSource, Config: NodeConfig{SourceKind: "INLINE", InlineRows: []map[string]any{{"id": "1"}}}},
			{ID: "o2", Kind: NodeOutput, Config: NodeConfig{TargetKind: TargetObjectType, TargetObjectType: "Order", PKField: "id"}},
		},
		Edges: []PipelineEdge{{ID: "e2", Source: "s2", Target: "o2"}},
	})
	if err != nil {
		t.Fatalf("upsert pGold: %v", err)
	}

	// 1. Idempotency: committing the same snapshot twice enqueues only once.
	n1, err := orch.OnDatasetSnapshotCommitted(ctx, "supply", "bronze_ds", 1001, 0)
	if err != nil || n1 != 1 {
		t.Fatalf("expected 1 enqueued event, got n=%d err=%v", n1, err)
	}
	n2, err := orch.OnDatasetSnapshotCommitted(ctx, "supply", "bronze_ds", 1001, 0)
	if err != nil || n2 != 0 {
		t.Fatalf("expected duplicate snapshot enqueue to be deduplicated (0), got n=%d err=%v", n2, err)
	}

	// Process pending -> dispatches pipe_silver.
	disp, err := orch.ProcessPendingEvents(ctx, ont)
	if err != nil || disp != 1 {
		t.Fatalf("expected 1 dispatched event, got %d err=%v", disp, err)
	}

	// 2. Cooldown: committing snapshot 1002 within 60s cooldown must be marked SKIPPED_COOLDOWN.
	now = now.Add(15 * time.Second)
	if _, err := orch.OnDatasetSnapshotCommitted(ctx, "supply", "bronze_ds", 1002, 0); err != nil {
		t.Fatalf("enqueue snap 1002: %v", err)
	}
	if _, err := orch.ProcessPendingEvents(ctx, ont); err != nil {
		t.Fatalf("process snap 1002: %v", err)
	}
	evs, _ := orch.Store.ListEvents(ctx, "supply", OrchestrationEventSkippedCooldown, 10)
	if len(evs) != 1 || evs[0].UpstreamSnapshotID != 1002 {
		t.Fatalf("expected snap 1002 SKIPPED_COOLDOWN, got %+v", evs)
	}

	// 3. MaxCascadeDepth: depth >= 8 must be marked SKIPPED_MAX_DEPTH.
	if _, err := orch.OnDatasetSnapshotCommitted(ctx, "supply", "bronze_ds", 1003, DefaultMaxCascadeDepth); err != nil {
		t.Fatalf("enqueue max depth: %v", err)
	}
	if _, err := orch.ProcessPendingEvents(ctx, ont); err != nil {
		t.Fatalf("process max depth: %v", err)
	}
	maxEvs, _ := orch.Store.ListEvents(ctx, "supply", OrchestrationEventSkippedMaxDepth, 10)
	if len(maxEvs) != 1 || maxEvs[0].UpstreamSnapshotID != 1003 {
		t.Fatalf("expected snap 1003 SKIPPED_MAX_DEPTH, got %+v", maxEvs)
	}

	// 4. Topological Backfill Plan & Run from bronze_ds -> [pipe_silver, pipe_gold].
	plan, err := orch.PlanBackfill(ctx, "supply", BackfillPlanRequest{
		RootDataset:    "bronze_ds",
		FromSnapshotID: 1000,
		ToSnapshotID:   1003,
	})
	if err != nil {
		t.Fatalf("PlanBackfill: %v", err)
	}
	if plan.EstimatedTasks != 2 || plan.Nodes[0].TargetID != pSilver.ID || plan.Nodes[1].TargetID != pGold.ID {
		t.Fatalf("expected topological order [pipe_silver, pipe_gold], got %+v", plan.Nodes)
	}

	job, err := orch.StartBackfill(ctx, ont, BackfillPlanRequest{RootDataset: "bronze_ds", FromSnapshotID: 1000, ToSnapshotID: 1003}, "alice")
	if err != nil {
		t.Fatalf("StartBackfill: %v", err)
	}
	if job.Status != BackfillStatusSucceeded || job.ProgressPct != 100 || len(job.CompletedNodes) != 2 {
		t.Fatalf("expected SUCCEEDED backfill at 100%%, got %+v", job)
	}
}
