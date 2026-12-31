//go:build integration

package pipeline

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

type triggerFixture struct {
	*fixture
	orch *Orchestrator
	now  time.Time
}

func setupTriggers(t *testing.T) *triggerFixture {
	t.Helper()
	f := &triggerFixture{fixture: setup(t), now: time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)}
	f.sql(t, `TRUNCATE pipeline.dataset, pipeline.orchestration_event, pipeline.trigger_subscription, oms.sync_run CASCADE`)
	f.orch = NewOrchestrator(f.pool, f.exec, nil)
	f.orch.NowFn = func() time.Time { return f.now }
	for _, name := range []string{"orders", "stock"} {
		if _, err := f.orch.Datasets.UpsertDataset(f.ctx, DatasetRecord{Ontology: f.ont.APIName, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *triggerFixture) save(t *testing.T, change func(*PipelineDefinition), upstreams ...PipelineUpstreamTrigger) *PipelineDefinition {
	t.Helper()
	def := PipelineDefinition{
		Ontology: f.ont.APIName, APIName: "summary", Triggers: PipelineTriggers{Upstreams: upstreams},
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "INLINE", InlineRows: []map[string]any{{"id": "1"}}}},
			{ID: "out", Kind: NodeOutput, Config: NodeConfig{TargetKind: TargetIcebergDataset, DatasetName: "summary"}},
		},
		Edges: []PipelineEdge{{ID: "e1", Source: "src", Target: "out"}},
	}
	if change != nil {
		change(&def)
	}
	saved, err := f.exec.Store.UpsertDefinition(f.ctx, def)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

// commit announces a new snapshot of a dataset the way the services do.
func (f *triggerFixture) commit(t *testing.T, dataset, branch string, snapshot int64) {
	t.Helper()
	if err := f.orch.Datasets.UpdateDatasetSnapshot(f.ctx, f.ont.APIName, dataset, snapshot, "run"); err != nil {
		t.Fatal(err)
	}
	if err := f.orch.Datasets.RecordBranchSnapshot(f.ctx, f.ont.APIName, dataset, branch, snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := f.orch.OnDatasetSnapshotCommitted(f.ctx, f.ont.APIName, dataset, snapshot, 0); err != nil {
		t.Fatal(err)
	}
}

func (f *triggerFixture) synced(t *testing.T, id, status, message, by string) {
	t.Helper()
	f.sql(t, `INSERT INTO oms.sync_run (id, org_id, ontology, object_type, connector, mode, status, error_message, triggered_by, started_at, finished_at)
VALUES ($1, 'default', $2, 'Part', 'erp', 'INCREMENTAL', $3, $4, $5, clock_timestamp(), clock_timestamp())`, id, f.ont.APIName, status, message, by)
}

// events reconciles the subscriptions and returns the events so far, oldest first.
func (f *triggerFixture) events(t *testing.T) string {
	t.Helper()
	if _, err := f.orch.ReconcileTriggerSubscriptions(f.ctx, f.ont); err != nil {
		t.Fatal(err)
	}
	return query[string](t, f.fixture, `SELECT COALESCE(string_agg(upstream_dataset || CASE WHEN upstream_dataset LIKE 'objectType:%' THEN '' ELSE '@' || upstream_snapshot_id END, ' ' ORDER BY created_at), '')
FROM pipeline.orchestration_event`)
}

func (f *triggerFixture) want(t *testing.T, when, want string) {
	t.Helper()
	if got := f.events(t); got != want {
		t.Fatalf("%s: events %q, want %q", when, got, want)
	}
}

func TestIntegrationDatasetTriggerRunsOncePerDebounceWindow(t *testing.T) {
	readsOrders := func(d *PipelineDefinition) {
		d.Nodes[0].Config = NodeConfig{SourceKind: "ICEBERG_DATASET", DatasetName: "orders"}
		d.DependsOnDatasets = []string{"orders"}
	}
	for name, change := range map[string]func(*PipelineDefinition){"trigger only": nil, "also reads the dataset": readsOrders} {
		t.Run(name, func(t *testing.T) {
			f := setupTriggers(t)
			f.save(t, change, PipelineUpstreamTrigger{Kind: TriggerUpstreamIcebergDataset, Name: "orders", DebounceSeconds: 3600})
			f.want(t, "no snapshot yet", "")
			f.commit(t, "orders", "main", 101)
			f.want(t, "first snapshot", "orders@101")
			f.now = f.now.Add(time.Minute)
			f.commit(t, "orders", "main", 102)
			f.want(t, "second snapshot within the window", "orders@101")
			f.now = f.now.Add(time.Minute)
			f.commit(t, "orders", "main", 103)
			f.want(t, "third snapshot within the window", "orders@101")
			f.now = f.now.Add(time.Hour)
			f.want(t, "end of the window", "orders@101 orders@103")
			f.now = f.now.Add(2 * time.Hour)
			f.want(t, "nothing new", "orders@101 orders@103")
		})
	}
}

func TestIntegrationDatasetsWithoutATriggerStillCascadeAtOnce(t *testing.T) {
	f := setupTriggers(t)
	off := false
	f.save(t, func(d *PipelineDefinition) { d.DependsOnDatasets = []string{"stock", "orders"} },
		PipelineUpstreamTrigger{Kind: TriggerUpstreamIcebergDataset, Name: "orders", DebounceSeconds: 3600},
		PipelineUpstreamTrigger{Kind: TriggerUpstreamIcebergDataset, Name: "stock", DebounceSeconds: 3600, Enabled: &off})
	f.commit(t, "stock", "main", 201)
	f.commit(t, "stock", "main", 202)
	f.want(t, "two snapshots", "stock@201 stock@202")
}

func TestIntegrationDatasetTriggerFollowsItsBranch(t *testing.T) {
	f := setupTriggers(t)
	f.save(t, nil,
		PipelineUpstreamTrigger{Kind: TriggerUpstreamIcebergDataset, Name: "orders", Branch: "staging"},
		PipelineUpstreamTrigger{Kind: TriggerUpstreamIcebergDataset, Name: "stock"})
	f.commit(t, "orders", "main", 101)
	f.commit(t, "stock", "staging", 201)
	f.want(t, "snapshots on the other branches", "")
	f.commit(t, "orders", "staging", 102)
	f.commit(t, "orders", "main", 103)
	f.want(t, "a snapshot on staging", "orders@102")
	f.commit(t, "stock", "main", 202)
	f.want(t, "a snapshot on main", "orders@102 stock@202")
}

func TestIntegrationSavingAPipelineDoesNotTriggerIt(t *testing.T) {
	f := setupTriggers(t)
	parts := PipelineUpstreamTrigger{Kind: TriggerUpstreamObjectType, Name: "Part", DebounceSeconds: 60}
	orders := PipelineUpstreamTrigger{Kind: TriggerUpstreamIcebergDataset, Name: "orders", DebounceSeconds: 60}
	f.save(t, nil, parts, orders)
	f.synced(t, "s1", "SUCCEEDED", "", "indexer")
	f.commit(t, "orders", "main", 101)
	f.events(t)
	count := func() int { return query[int](t, f.fixture, `SELECT count(*) FROM pipeline.orchestration_event`) }
	if n := count(); n != 2 {
		t.Fatalf("%d events, want one per upstream", n)
	}
	f.now = f.now.Add(time.Hour)

	parts.DebounceSeconds = 30
	f.save(t, func(d *PipelineDefinition) { d.DisplayName = "Renamed" }, orders, parts)
	f.events(t)
	if n := count(); n != 2 {
		t.Fatalf("saving the pipeline triggered it: %d events, want 2", n)
	}
	if got := query[int](t, f.fixture, `SELECT debounce_seconds FROM pipeline.trigger_subscription WHERE upstream_name = 'Part'`); got != 30 {
		t.Fatalf("debounce = %d, want the saved 30", got)
	}
	f.save(t, nil, parts)
	if got := query[string](t, f.fixture, `SELECT string_agg(upstream_name, ',') FROM pipeline.trigger_subscription`); got != "Part" {
		t.Fatalf("subscriptions = %s, want only Part", got)
	}
	f.synced(t, "s2", "SUCCEEDED", "", "indexer")
	f.events(t)
	if n := count(); n != 3 {
		t.Fatalf("%d events after another sync, want 3", n)
	}
}

func TestIntegrationObjectTypeTriggerNeedsACompletedSync(t *testing.T) {
	f := setupTriggers(t)
	f.save(t, nil, PipelineUpstreamTrigger{Kind: TriggerUpstreamObjectType, Name: "Part", DebounceSeconds: 1})
	want := 0
	for i, tc := range []struct {
		name, status, message, by string
		triggers                  bool
	}{
		{"failed", "FAILED", "connection refused", "indexer", false},
		{"stopped by the BLOCK policy", "DRIFT_DETECTED", "schema drift: Part missing source columns [pn]", "indexer", false},
		{"synced", "SUCCEEDED", "", "indexer", true},
		{"check without drift", "SUCCEEDED", "", "alice", false},
		{"check with drift", "DRIFT_DETECTED", "", "alice", false},
		{"synced with drift", "DRIFT_DETECTED", "", "indexer", true},
	} {
		f.now = f.now.Add(time.Minute)
		f.synced(t, fmt.Sprintf("s%d", i), tc.status, tc.message, tc.by)
		if tc.triggers {
			want++
		}
		if got := strings.Count(f.events(t), "objectType:Part"); got != want {
			t.Fatalf("%s: %d events, want %d", tc.name, got, want)
		}
	}
}

func TestIntegrationTriggerIsKeptWhenItsEventCannotBeSaved(t *testing.T) {
	f := setupTriggers(t)
	f.save(t, nil, PipelineUpstreamTrigger{Kind: TriggerUpstreamObjectType, Name: "Part"})
	f.synced(t, "s1", "SUCCEEDED", "", "indexer")
	f.sql(t, `ALTER TABLE pipeline.orchestration_event ADD CONSTRAINT refuse_events CHECK (false) NOT VALID`)
	drop := func() { f.sql(t, `ALTER TABLE pipeline.orchestration_event DROP CONSTRAINT IF EXISTS refuse_events`) }
	t.Cleanup(drop)
	_, err := f.orch.ReconcileTriggerSubscriptions(f.ctx, f.ont)
	drop()
	if err == nil {
		t.Error("the event was not saved, yet no error is reported")
	}
	f.want(t, "next attempt", "objectType:Part")
}

func TestIntegrationRunnerCallbackRecordsTheSnapshotOfItsBranch(t *testing.T) {
	f := setupTriggers(t)
	def := f.partsPipeline(t, nil)
	f.save(t, nil, PipelineUpstreamTrigger{Kind: TriggerUpstreamIcebergDataset, Name: "orders"})
	f.exec.OnDatasetSnapshot = func(ctx context.Context, ont, dataset string, snapshot int64) {
		if _, err := f.orch.OnDatasetSnapshotCommitted(ctx, ont, dataset, snapshot, 0); err != nil {
			t.Error(err)
		}
	}
	for _, c := range []struct {
		branch, want string
		snapshot     SnapshotID
	}{{"staging", "", 9007199254740993}, {"main", "orders@9007199254740995", 9007199254740995}} {
		if _, err := f.exec.MaterializeBatch(f.ctx, f.ont, RunnerMaterializeRequest{RunID: "prun_1", Ontology: f.ont.APIName, PipelineID: def.ID,
			TargetObjectType: "Part", OutputNodeID: "out", IcebergCommits: []IcebergCommitRef{{Dataset: "orders", Branch: c.branch, SnapshotID: c.snapshot}}}); err != nil {
			t.Fatal(err)
		}
		f.want(t, "snapshot on "+c.branch, c.want)
	}
}
