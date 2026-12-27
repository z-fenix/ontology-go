package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestValidateAndSortDAGSupportsSQLPythonConnectorAndIceberg(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mro",
		Connectors: map[string]spec.Connector{
			"erp_pg":  {Kind: "postgres", DSNRef: "vault://erp_pg"},
			"raw_s3":  {Kind: "s3_parquet", Bucket: "landing"},
			"cdc_bus": {Kind: "kafka", Topic: "work_orders"},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {APIName: "WorkOrder", PrimaryKey: "id", TableName: "obj.mro_work_order"},
		},
	}

	validDef := &PipelineDefinition{
		APIName:  "erp_to_iceberg_and_objects",
		Ontology: "mro",
		Nodes: []PipelineNode{
			{ID: "src_erp", Kind: NodeSource, Config: NodeConfig{SourceKind: "CONNECTOR", ConnectorName: "erp_pg", ResourcePath: "public.orders"}},
			{ID: "sql_clean", Kind: NodeSQL, Config: NodeConfig{
				SQL:          "WITH base AS (SELECT * FROM erp_orders) SELECT id, amount * 1.1 AS adj_amount FROM base",
				InputAliases: map[string]string{"src_erp": "erp_orders"},
			}},
			{ID: "py_score", Kind: NodePython, Config: NodeConfig{RuntimeName: "py_mro", FunctionRef: "score_risk", TransferMode: "JSON_BATCH"}},
			{ID: "out_iceberg", Kind: NodeOutput, Config: NodeConfig{TargetKind: TargetIcebergDataset, DatasetName: "scored_orders", DatasetBranch: "main", DatasetWriteMode: IcebergModeAppend, SchemaEvolution: SchemaEvolutionAddColumns}},
			{ID: "out_obj", Kind: NodeOutput, Config: NodeConfig{TargetKind: TargetObjectType, TargetObjectType: "WorkOrder", WriteMode: WriteModeUpsert}},
		},
		Edges: []PipelineEdge{
			{ID: "e1", Source: "src_erp", Target: "sql_clean"},
			{ID: "e2", Source: "sql_clean", Target: "py_score"},
			{ID: "e3", Source: "py_score", Target: "out_iceberg"},
			{ID: "e4", Source: "py_score", Target: "out_obj"},
		},
	}
	dag, err := ValidateAndSortDAG(validDef, ont)
	if err != nil {
		t.Fatalf("expected valid DAG, got %v", err)
	}
	if !dag.RequiresRunner() {
		t.Fatalf("expected DAG with SQL/PYTHON/CONNECTOR/ICEBERG to require standalone runner")
	}
	if len(dag.OutputNodes) != 2 {
		t.Fatalf("expected 2 output nodes, got %d", len(dag.OutputNodes))
	}

	// Reject Kafka connectors in batch pipelines.
	badKafka := &PipelineDefinition{
		APIName: "kafka_bad",
		Nodes:   []PipelineNode{{ID: "s1", Kind: NodeSource, Config: NodeConfig{SourceKind: "CONNECTOR", ConnectorName: "cdc_bus"}}},
	}
	if _, err := ValidateAndSortDAG(badKafka, ont); err == nil || !strings.Contains(err.Error(), "unsupported batch pipeline kind") {
		t.Fatalf("expected kafka connector rejection, got %v", err)
	}

	// Reject DuckDB mutating or admin SQL keywords in SQL node.
	for _, badSQL := range []string{
		"PRAGMA database_list",
		"ATTACH 'postgres://x' AS p",
		"COPY (SELECT 1) TO '/tmp/x'",
		"SELECT 1; DROP TABLE x",
	} {
		if err := ValidateReadOnlyDuckDBSQL(badSQL); err == nil {
			t.Fatalf("expected SQL %q to be rejected", badSQL)
		}
	}
}

func TestRequireRunnerFailsClosedWithoutFallback(t *testing.T) {
	store := NewMemoryStore()
	exec := NewExecutor(nil, store)
	exec.RequireRunner = true // Production setting: never silently fall back to online PG

	def := &PipelineDefinition{
		ID:       "pipe_1",
		APIName:  "inline_only",
		Ontology: "mro",
		Nodes: []PipelineNode{
			{ID: "s1", Kind: NodeSource, Config: NodeConfig{SourceKind: "INLINE", InlineRows: []map[string]any{{"id": "1"}}}},
		},
	}
	if _, err := exec.Preview(context.Background(), nil, def, 10); !errors.Is(err, ErrRunnerUnavailable) {
		t.Fatalf("Preview error = %v, want ErrRunnerUnavailable", err)
	}
	if _, err := exec.Run(context.Background(), nil, def, "alice"); !errors.Is(err, ErrRunnerUnavailable) {
		t.Fatalf("Run error = %v, want ErrRunnerUnavailable", err)
	}
}

func TestRunnerDispatchAsyncCancelAndMaterializeCallback(t *testing.T) {
	var capturedJob RunnerJobRequest
	var cancelledRunID string
	runnerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-runner-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/jobs":
			_ = json.NewDecoder(r.Body).Decode(&capturedJob)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(PipelineRun{ID: capturedJob.RunID, Status: "QUEUED", RunnerID: "runner-a"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cancel"):
			cancelledRunID = strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/jobs/"), "/cancel")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"cancelled":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer runnerSrv.Close()

	store := NewMemoryStore()
	dsStore := NewMemoryDatasetStore()
	exec := NewExecutor(nil, store)
	exec.Datasets = dsStore
	exec.RequireRunner = true
	exec.Runner = NewRunnerClient(runnerSrv.URL, "test-runner-secret")
	exec.CallbackBaseURL = "http://oms:8080"
	exec.CallbackToken = "test-runner-secret"
	resolvedConns := []string{}
	exec.Connectors = func(_ context.Context, _ *spec.CompiledOntology, name string) (RunnerConnectorSecret, error) {
		resolvedConns = append(resolvedConns, name)
		return RunnerConnectorSecret{Name: name, Kind: "postgres", DSN: "postgres://readonly:pw@db/erp"}, nil
	}

	ont := &spec.CompiledOntology{
		APIName: "mro",
		Connectors: map[string]spec.Connector{
			"erp_pg":    {Kind: "postgres"},
			"unused_db": {Kind: "postgres"},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"Part": {APIName: "Part", PrimaryKey: "id", Properties: map[string]*spec.Property{
				"id":   {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
				"cost": {APIName: "cost", Type: spec.TypeRef{Base: spec.TDouble}},
			}},
		},
	}

	ctx := tenant.WithOrg(context.Background(), "acme")
	def, err := store.UpsertDefinition(ctx, PipelineDefinition{
		Ontology: "mro",
		APIName:  "sync_parts",
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "CONNECTOR", ConnectorName: "erp_pg", ResourcePath: "public.parts"}},
			{ID: "exp", Kind: NodeExpectations, Config: NodeConfig{Rules: []QualityRule{
				{Name: "positive_cost", Kind: RuleRange, Field: "cost", Min: ptrFloat(0), Severity: SeverityQuarantine},
			}}},
			{ID: "out_ds", Kind: NodeOutput, Config: NodeConfig{TargetKind: TargetIcebergDataset, DatasetName: "parts_curated", DatasetMarkings: []string{"COMPARTMENT:MRO"}}},
			{ID: "out_obj", Kind: NodeOutput, Config: NodeConfig{TargetKind: TargetObjectType, TargetObjectType: "Part"}},
		},
		Edges: []PipelineEdge{
			{ID: "e1", Source: "src", Target: "exp"},
			{ID: "e2", Source: "exp", Target: "out_ds"},
			{ID: "e3", Source: "exp", Target: "out_obj"},
		},
	})
	if err != nil {
		t.Fatalf("UpsertDefinition: %v", err)
	}

	run, err := exec.StartRunAsync(ctx, ont, def, "alice")
	if err != nil {
		t.Fatalf("StartRunAsync: %v", err)
	}
	if run.Status != "QUEUED" || run.RunnerID != "runner-a" {
		t.Fatalf("unexpected run state: %+v", run)
	}
	// Verify least-privilege connector decryption: ONLY erp_pg was resolved, NOT unused_db.
	if len(resolvedConns) != 1 || resolvedConns[0] != "erp_pg" || capturedJob.Connectors["unused_db"].Name != "" {
		t.Fatalf("least-privilege connector check failed: resolved=%v captured=%+v", resolvedConns, capturedJob.Connectors)
	}
	if capturedJob.CatalogNamespace != "acme__mro" {
		t.Fatalf("CatalogNamespace = %q, want acme__mro", capturedJob.CatalogNamespace)
	}
	// Verify Iceberg dataset auto-registered with markings.
	ds, err := dsStore.GetDataset(ctx, "mro", "parts_curated")
	if err != nil || len(ds.Markings) != 1 || ds.Markings[0] != "COMPARTMENT:MRO" {
		t.Fatalf("expected auto-registered dataset with markings, got ds=%+v err=%v", ds, err)
	}

	// Verify CancelRun marks PG status and calls runner cancel endpoint.
	cancelled, err := exec.CancelRun(ctx, "mro", run.ID)
	if err != nil {
		t.Fatalf("CancelRun: %v", err)
	}
	if !cancelled.CancelRequested || cancelled.Status != "CANCELLED" || cancelledRunID != run.ID {
		t.Fatalf("unexpected cancel result: run=%+v runnerCancelled=%q", cancelled, cancelledRunID)
	}

	// Verify MaterializeBatch evaluates expectations and quarantines invalid rows.
	matRes, err := exec.MaterializeBatch(ctx, ont, RunnerMaterializeRequest{
		RunID:            run.ID,
		OrgID:            "acme",
		Ontology:         "mro",
		PipelineID:       def.ID,
		PipelineName:     def.APIName,
		TargetObjectType: "Part",
		OutputNodeID:     "out_obj",
		Rows: []map[string]any{
			{"id": "P-1", "cost": 120.5},
			{"id": "P-2", "cost": -5.0},
		},
	})
	if err != nil {
		t.Fatalf("MaterializeBatch: %v", err)
	}
	if matRes.OutputRows != 1 || matRes.QuarantinedRows != 1 {
		t.Fatalf("expected 1 valid + 1 quarantined row, got %+v", matRes)
	}
}

// OMS is upgraded before pipeline-runner, and it refuses requests with fields that it does not know.
func TestBatchesOfAnEarlierRunnerAreAccepted(t *testing.T) {
	dec := json.NewDecoder(strings.NewReader(`{"runId": "prun_1", "orgId": "acme", "ontology": "mro", "pipelineId": "p", "pipelineName": "p",
  "targetObjectType": "Part", "outputNodeId": "out", "rows": [{"id": "P-1"}], "watermarkAfter": "9", "finalBatch": true}`))
	dec.DisallowUnknownFields()
	var req RunnerMaterializeRequest
	if err := dec.Decode(&req); err != nil || len(req.Rows) != 1 {
		t.Errorf("request = %+v, %v", req, err)
	}
}

// pipeline-runner is a module of its own and does not know how columns are named. Its live test reads the example work
// orders with the same file, so both sides agree on the request.
func TestRunnerRequestNamesTheColumnsOfProperties(t *testing.T) {
	ont := loadExampleOntology(t)
	dag, err := ValidateAndSortDAG(&PipelineDefinition{ID: "pipe_orders", APIName: "orders", Ontology: ont.APIName,
		Nodes: []PipelineNode{{ID: "src", Kind: NodeSource, Config: NodeConfig{ObjectType: "WorkOrder"}}}}, ont)
	if err != nil {
		t.Fatal(err)
	}
	req, err := NewExecutor(nil, NewMemoryStore()).buildRunnerRequest(context.Background(), ont, dag, "run_orders", "PREVIEW", 10, "alice")
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(req.ObjectSources, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	const file = "../../pipeline-runner/engine/testdata/work_order_source.json"
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != strings.TrimSpace(string(want)) {
		t.Errorf("%s differs; the request has\n%s", file, got)
	}
}

func ptrFloat(v float64) *float64 { return &v }
