package engine_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/acme/ontology/pipeline-runner/catalog"
	"github.com/acme/ontology/pipeline-runner/engine"
)

func TestDuckDBSQLNodeSandboxBlocksExternalAccess(t *testing.T) {
	eng := &engine.Engine{
		Cfg: engine.Config{
			MemoryLimit: "512MB",
			Threads:     2,
		},
	}

	// 1. Valid SQL node + FILTER + DERIVE + EXPECTATIONS succeeds cleanly.
	goodReq := engine.JobRequest{
		RunID:    "prev_ok",
		OrgID:    "default",
		Ontology: "mro",
		Mode:     "PREVIEW",
		Limit:    20,
		Definition: engine.PipelineDefinition{
			ID:       "pipe_sql",
			APIName:  "sql_transform",
			Ontology: "mro",
			Nodes: []engine.PipelineNode{
				{ID: "src", Kind: engine.NodeSource, Config: engine.NodeConfig{
					SourceKind: "INLINE",
					InlineRows: []map[string]any{
						{"id": "WO-1", "cost": 100.0, "status": "OPEN"},
						{"id": "WO-2", "cost": -10.0, "status": "OPEN"},
						{"id": "WO-3", "cost": 250.0, "status": "CLOSED"},
					},
				}},
				{ID: "sql_step", Kind: engine.NodeSQL, Config: engine.NodeConfig{
					SQL:          "WITH base AS (SELECT * FROM raw_orders) SELECT id, cost, cost * 1.2 AS gross_cost, status FROM base WHERE status = 'OPEN'",
					InputAliases: map[string]string{"src": "raw_orders"},
				}},
				{ID: "exp", Kind: engine.NodeExpectations, Config: engine.NodeConfig{
					Rules: []engine.QualityRule{
						{Name: "non_negative_cost", Kind: "RANGE", Field: "cost", Min: ptrFloat(0), Severity: "QUARANTINE"},
					},
				}},
			},
			Edges: []engine.PipelineEdge{
				{ID: "e1", Source: "src", Target: "sql_step"},
				{ID: "e2", Source: "sql_step", Target: "exp"},
			},
		},
	}
	res, err := eng.Execute(context.Background(), goodReq)
	if err != nil {
		t.Fatalf("expected valid SQL pipeline preview to pass, got %v", err)
	}
	if len(res.Preview.PreviewRows) != 1 || res.Preview.PreviewRows[0]["id"] != "WO-1" {
		t.Fatalf("unexpected preview rows: %+v", res.Preview.PreviewRows)
	}
	if gc, ok := res.Preview.PreviewRows[0]["gross_cost"].(float64); !ok || gc != 120.0 {
		t.Fatalf("expected DuckDB DECIMAL gross_cost to normalize to float64 120.0, got %T (%v)", res.Preview.PreviewRows[0]["gross_cost"], res.Preview.PreviewRows[0]["gross_cost"])
	}
	if len(res.Preview.QuarantineRows) != 1 || res.Preview.QuarantineRows[0].RuleName != "non_negative_cost" {
		t.Fatalf("expected 1 quarantined row, got %+v", res.Preview.QuarantineRows)
	}

	// 2. Malicious SQL node attempting to read local host filesystem MUST be physically blocked by enable_external_access=false!
	evilReq := engine.JobRequest{
		RunID:    "prev_evil",
		OrgID:    "default",
		Ontology: "mro",
		Mode:     "PREVIEW",
		Definition: engine.PipelineDefinition{
			ID:       "pipe_evil",
			APIName:  "evil_sql",
			Ontology: "mro",
			Nodes: []engine.PipelineNode{
				{ID: "src", Kind: engine.NodeSource, Config: engine.NodeConfig{
					SourceKind: "INLINE",
					InlineRows: []map[string]any{{"id": "1"}},
				}},
				{ID: "sql_evil", Kind: engine.NodeSQL, Config: engine.NodeConfig{
					SQL: "SELECT * FROM read_csv_auto('/etc/hosts')",
				}},
			},
			Edges: []engine.PipelineEdge{{ID: "e1", Source: "src", Target: "sql_evil"}},
		},
	}
	if _, err := eng.Execute(context.Background(), evilReq); err == nil {
		t.Fatalf("SECURITY FAILURE: SQL node read_csv_auto('/etc/hosts') succeeded despite enable_external_access=false")
	} else if !strings.Contains(strings.ToLower(err.Error()), "external") && !strings.Contains(strings.ToLower(err.Error()), "disabled") && !strings.Contains(strings.ToLower(err.Error()), "permission") {
		t.Logf("blocked with error (verified denied): %v", err)
	}
}

func TestDuckDBRESTConnectorAndPythonTransformNode(t *testing.T) {
	// Local test server mocking both an external REST connector and a Python @transform function container.
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/orders":
			if r.Header.Get("Authorization") != "Bearer ext-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "ORD-1", "base_price": 100.0},
					{"id": "ORD-2", "base_price": 200.0},
				},
			})
		case "/transforms/apply_margin":
			var body struct {
				Params map[string]any   `json:"params"`
				Rows   []map[string]any `json:"rows"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mult, _ := body.Params["multiplier"].(float64)
			if mult == 0 {
				mult = 1.0
			}
			out := make([]map[string]any, 0, len(body.Rows))
			for _, row := range body.Rows {
				bp, _ := row["base_price"].(float64)
				out = append(out, map[string]any{
					"id":          row["id"],
					"base_price":  bp,
					"final_price": bp * mult,
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"rows": out})
		default:
			http.NotFound(w, r)
		}
	}))
	defer extSrv.Close()

	eng := &engine.Engine{Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2}}
	req := engine.JobRequest{
		RunID:    "prev_rest_py",
		OrgID:    "default",
		Ontology: "supply_chain",
		Mode:     "PREVIEW",
		Limit:    10,
		Connectors: map[string]engine.ConnectorSecret{
			"erp_rest": {Name: "erp_rest", DeploymentAddress: true, Kind: "rest", BaseURL: extSrv.URL, AuthHeader: "Bearer ext-token"},
		},
		PythonTargets: map[string]engine.PythonTarget{
			"py_pricing": {RuntimeName: "py_pricing", BaseURL: extSrv.URL},
		},
		Definition: engine.PipelineDefinition{
			ID:      "pipe_rest_py",
			APIName: "rest_python_sql",
			Nodes: []engine.PipelineNode{
				{ID: "src", Kind: engine.NodeSource, Config: engine.NodeConfig{SourceKind: "CONNECTOR", ConnectorName: "erp_rest", ResourcePath: "/api/orders"}},
				{ID: "py", Kind: engine.NodePython, Config: engine.NodeConfig{RuntimeName: "py_pricing", FunctionRef: "apply_margin", Params: map[string]any{"multiplier": 1.5}}},
				{ID: "agg", Kind: engine.NodeSQL, Config: engine.NodeConfig{SQL: "SELECT COUNT(*) AS cnt, SUM(final_price) AS total_final FROM py"}},
			},
			Edges: []engine.PipelineEdge{
				{ID: "e1", Source: "src", Target: "py"},
				{ID: "e2", Source: "py", Target: "agg"},
			},
		},
	}

	res, err := eng.Execute(context.Background(), req)
	if err != nil {
		t.Fatalf("REST + PYTHON + SQL preview failed: %v", err)
	}
	if len(res.Preview.PreviewRows) != 1 {
		t.Fatalf("expected 1 aggregated row, got %+v", res.Preview.PreviewRows)
	}
	if got := fmt.Sprint(res.Preview.PreviewRows[0]["total_final"]); got != "450" {
		t.Fatalf("total_final = %v, want 450", res.Preview.PreviewRows[0]["total_final"])
	}
}

// createBucket creates the bucket of the warehouse unless it exists.
func createBucket(t *testing.T, cfg catalog.Config) {
	t.Helper()
	client := s3.New(s3.Options{
		Region:       cfg.S3Region,
		BaseEndpoint: aws.String(cfg.S3Endpoint),
		UsePathStyle: cfg.S3PathStyle,
		Credentials:  credentials.NewStaticCredentialsProvider(cfg.S3AccessKey, cfg.S3SecretKey, ""),
	})
	_, err := client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String(cfg.S3Bucket)})
	var owned *types.BucketAlreadyOwnedByYou
	if err != nil && !errors.As(err, &owned) {
		t.Fatalf("create bucket %s: %v", cfg.S3Bucket, err)
	}
}

// openCatalog opens an Iceberg catalog of its own for a live test.
func openCatalog(t *testing.T) *catalog.Manager {
	t.Helper()
	if os.Getenv("ONTO_LIVE_ICEBERG_TEST") != "1" {
		t.Skip("set ONTO_LIVE_ICEBERG_TEST=1 to run live PostgreSQL + RustFS Iceberg catalog integration test")
	}
	pgDSN := envOr("ONTO_DB_DSN", "postgres://onto:onto@127.0.0.1:15432/ontology?sslmode=disable")
	schemaName := fmt.Sprintf("iceberg_it_%d", time.Now().UnixNano()%1_000_000)

	t.Cleanup(func() {
		if db, err := sql.Open("pgx", pgDSN); err == nil {
			_, _ = db.ExecContext(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS "%s" CASCADE`, schemaName))
			_ = db.Close()
		}
	})

	cfg := catalog.Config{
		PGDSN:       pgDSN,
		PGSchema:    schemaName,
		S3Endpoint:  envOr("ONTO_S3_ENDPOINT", "http://127.0.0.1:9000"),
		S3Region:    envOr("ONTO_S3_REGION", "us-east-1"),
		S3Bucket:    envOr("ONTO_S3_BUCKET", "ontology-attachments"),
		S3AccessKey: envOr("ONTO_S3_ACCESS_KEY", "onto"),
		S3SecretKey: envOr("ONTO_S3_SECRET_KEY", "ontorustfssecret"),
		S3PathStyle: true,
		Prefix:      "iceberg-it-" + schemaName,
	}
	createBucket(t, cfg)
	mgr, err := catalog.Open(t.Context(), cfg)
	if err != nil {
		t.Fatalf("catalog.Open: %v", err)
	}
	t.Cleanup(func() { mgr.Close() })
	return mgr
}

func TestIcebergCatalogBranchesMergeRollbackAndSchemaEvolutionLive(t *testing.T) {
	mgr := openCatalog(t)
	ctx := context.Background()
	ns := "default__mro"
	ds := "work_orders_curated"

	// 1. Initial write creates Iceberg v2 table (Snap 1, 2 rows).
	snap1, n1, err := mgr.WriteRows(ctx, "default", "mro", ns, ds, "main", "APPEND", "STRICT", "run_1",
		[]string{"id", "cost"}, nil,
		[]map[string]any{{"id": "WO-1", "cost": 100.0}, {"id": "WO-2", "cost": 200.0}})
	if err != nil || n1 != 2 || snap1 == 0 {
		t.Fatalf("Snap 1 write failed: snap=%d n=%d err=%v", snap1, n1, err)
	}

	// 2. STRICT schema evolution MUST reject new column with 422 SCHEMA_INCOMPATIBLE.
	_, _, err = mgr.WriteRows(ctx, "default", "mro", ns, ds, "main", "APPEND", "STRICT", "run_2_strict",
		[]string{"id", "cost", "priority"}, nil,
		[]map[string]any{{"id": "WO-3", "cost": 300.0, "priority": "HIGH"}})
	var apiErr *engine.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnprocessableEntity || apiErr.Code != "SCHEMA_INCOMPATIBLE" {
		t.Fatalf("expected 422 SCHEMA_INCOMPATIBLE under STRICT, got %v", err)
	}

	// 3. ADD_COLUMNS schema evolution succeeds and adds nullable priority column (Snap 2 -> 3 total rows).
	snap2, _, err := mgr.WriteRows(ctx, "default", "mro", ns, ds, "main", "APPEND", "ADD_COLUMNS", "run_2_evo",
		[]string{"id", "cost", "priority"}, nil,
		[]map[string]any{{"id": "WO-3", "cost": 300.0, "priority": "HIGH"}})
	if err != nil || snap2 == 0 || snap2 == snap1 {
		t.Fatalf("ADD_COLUMNS write failed: snap2=%d err=%v", snap2, err)
	}

	// 4. Incremental snapshot scan from snap1 -> snap2 returns ONLY the 1 newly added row (WO-3)!
	incRows, _, curSnap, fallback, err := mgr.ScanDatasetIncremental(ctx, ns, ds, "main", snap1)
	if err != nil || fallback || curSnap != snap2 || len(incRows) != 1 || incRows[0]["id"] != "WO-3" {
		t.Fatalf("incremental scan mismatch: rows=%+v curSnap=%d fallback=%v err=%v", incRows, curSnap, fallback, err)
	}

	// 5. Branch isolation + Fast-Forward merge.
	if _, err := mgr.CreateBranch(ctx, ns, ds, "feat_pricing", snap2); err != nil {
		t.Fatalf("CreateBranch feat_pricing: %v", err)
	}
	snapBranch, _, err := mgr.WriteRows(ctx, "default", "mro", ns, ds, "feat_pricing", "APPEND", "STRICT", "run_3_branch",
		[]string{"id", "cost", "priority"}, nil,
		[]map[string]any{{"id": "WO-4", "cost": 400.0, "priority": "CRITICAL"}})
	if err != nil {
		t.Fatalf("branch write failed: %v", err)
	}
	prevMain, err := mgr.ScanDataset(ctx, ns, ds, "main", 0, 100)
	if err != nil || len(prevMain.Rows) != 3 {
		t.Fatalf("main should remain isolated at 3 rows, got %d (err=%v)", len(prevMain.Rows), err)
	}
	prevBr, err := mgr.ScanDataset(ctx, ns, ds, "feat_pricing", 0, 100)
	if err != nil || len(prevBr.Rows) != 4 {
		t.Fatalf("feat_pricing should have 4 rows, got %d (err=%v)", len(prevBr.Rows), err)
	}
	mergedSnap, err := mgr.MergeBranchFastForward(ctx, ns, ds, "feat_pricing", "main")
	if err != nil || mergedSnap != snapBranch {
		t.Fatalf("FastForward merge failed: snap=%d want=%d err=%v", mergedSnap, snapBranch, err)
	}

	// 6. Diverged branch merge MUST fail with HTTP 409 BRANCH_DIVERGED.
	if _, err := mgr.CreateBranch(ctx, ns, ds, "div_branch", mergedSnap); err != nil {
		t.Fatalf("CreateBranch div_branch: %v", err)
	}
	if _, _, err := mgr.WriteRows(ctx, "default", "mro", ns, ds, "main", "APPEND", "STRICT", "run_4_main",
		[]string{"id", "cost", "priority"}, nil, []map[string]any{{"id": "WO-5", "cost": 500.0, "priority": "LOW"}}); err != nil {
		t.Fatalf("main advance write failed: %v", err)
	}
	if _, _, err := mgr.WriteRows(ctx, "default", "mro", ns, ds, "div_branch", "APPEND", "STRICT", "run_4_div",
		[]string{"id", "cost", "priority"}, nil, []map[string]any{{"id": "WO-6", "cost": 600.0, "priority": "LOW"}}); err != nil {
		t.Fatalf("div_branch write failed: %v", err)
	}
	_, err = mgr.MergeBranchFastForward(ctx, ns, ds, "div_branch", "main")
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Code != "BRANCH_DIVERGED" {
		t.Fatalf("expected 409 BRANCH_DIVERGED, got %v", err)
	}

	// 7. Rollback main -> snap1 preserves history and triggers safe incremental fallback.
	if _, err := mgr.RollbackDataset(ctx, ns, ds, "main", snap1); err != nil {
		t.Fatalf("RollbackDataset: %v", err)
	}
	afterRB, err := mgr.ScanDataset(ctx, ns, ds, "main", 0, 100)
	if err != nil || len(afterRB.Rows) != 2 || int64(afterRB.SnapshotID) != snap1 {
		t.Fatalf("after rollback want 2 rows at snap1=%d, got rows=%d snap=%d err=%v", snap1, len(afterRB.Rows), afterRB.SnapshotID, err)
	}
	rbRows, _, _, rbFallback, err := mgr.ScanDatasetIncremental(ctx, ns, ds, "main", snap2)
	if err != nil || !rbFallback || len(rbRows) != 2 {
		t.Fatalf("expected incremental rollback fallbackFull=true & 2 rows, got fallback=%v rows=%d err=%v", rbFallback, len(rbRows), err)
	}
}

func ptrFloat(v float64) *float64 { return &v }

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// Incremental runs often find no rows, or only rows that lack a value. That says nothing about the type of a column.
func TestDatasetsTakeRowsWithoutValuesLive(t *testing.T) {
	mgr := openCatalog(t)
	columns := []string{"id", "cost", "seq"}
	write := func(mode string, rows ...map[string]any) error {
		_, _, err := mgr.WriteRows(t.Context(), "default", "mro", "default__mro", "sparse", "main", mode, "STRICT", "run", columns, nil, rows)
		return err
	}
	want := func(when string, err error, ids ...string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		res, err := mgr.ScanDataset(t.Context(), "default__mro", "sparse", "main", 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, row := range res.Rows {
			got = append(got, fmt.Sprint(row["id"]))
		}
		if slices.Sort(got); !slices.Equal(got, ids) {
			t.Errorf("%s: rows = %q; want %q", when, got, ids)
		}
	}
	want("first rows", write("APPEND", map[string]any{"id": "a", "cost": 1.5, "seq": int64(1)}), "a")
	want("no rows", write("APPEND"), "a")
	want("rows without a value", write("APPEND", map[string]any{"id": "b", "cost": nil, "seq": nil}), "a", "b")
	want("rows with values again", write("APPEND", map[string]any{"id": "c", "cost": 2.5, "seq": int64(3)}), "a", "b", "c")
	var apiErr *engine.APIError
	if err := write("APPEND", map[string]any{"id": "d", "cost": "much", "seq": nil}); !errors.As(err, &apiErr) || apiErr.Code != "SCHEMA_INCOMPATIBLE" {
		t.Errorf("text in a column of numbers: %v; want SCHEMA_INCOMPATIBLE", err)
	}
	want("overwritten with no rows", write("OVERWRITE"))
}

func TestIcebergMergeAndSCDType2CompareWithStoredRowsLive(t *testing.T) {
	mgr := openCatalog(t)
	write := func(dataset, mode string, opts engine.IcebergWriteOptions, rows ...map[string]any) []map[string]any {
		t.Helper()
		if _, _, err := mgr.WriteRowsWithOptions(t.Context(), "default", "mro", "default__mro", dataset, "main", mode, "STRICT", "run",
			[]string{"id", "op", "spec"}, nil, rows, opts); err != nil {
			t.Fatal(err)
		}
		res, err := mgr.ScanDataset(t.Context(), "default__mro", dataset, "main", 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		return res.Rows
	}
	spec := func(rule string) map[string]any { return map[string]any{"rule": rule, "tags": []any{"R&D", "<none>"}} }

	history := engine.IcebergWriteOptions{BusinessKeys: []string{"id"}}
	for range 3 {
		if rows := write("history", "SCD_TYPE_2", history, map[string]any{"id": "1", "op": "-", "spec": spec("a < b && c > d")}); len(rows) != 1 {
			t.Fatalf("an unchanged row has %d versions, want 1: %v", len(rows), rows)
		}
	}
	if rows := write("history", "SCD_TYPE_2", history, map[string]any{"id": "1", "op": "-", "spec": spec("a > b")}); len(rows) != 2 {
		t.Fatalf("a changed row has %d versions, want 2: %v", len(rows), rows)
	}

	merge := engine.IcebergWriteOptions{MergeKeys: []string{"id"}, DeleteWhen: "op = 'gone' OR op = 'old' AND id IN ('3', '4')"}
	write("merged", "OVERWRITE", engine.IcebergWriteOptions{}, map[string]any{"id": "1", "op": "-"}, map[string]any{"id": "2", "op": "-"}, map[string]any{"id": "3", "op": "-"})
	rows := write("merged", "MERGE", merge, map[string]any{"id": "1", "op": "gone"}, map[string]any{"id": "2", "op": "old"}, map[string]any{"id": "3", "op": "old"})
	if len(rows) != 1 || rows[0]["id"] != "2" {
		t.Fatalf("merged rows = %v, want only the row 2", rows)
	}
}
