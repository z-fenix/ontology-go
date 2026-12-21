package verify

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/iceberg-go"
	"github.com/apache/iceberg-go/catalog"
	sqlcat "github.com/apache/iceberg-go/catalog/sql"
	icebergio "github.com/apache/iceberg-go/io"
	_ "github.com/apache/iceberg-go/io/gocloud/s3"
	"github.com/apache/iceberg-go/table"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// IcebergConfig configures the PostgreSQL SQL Catalog + S3 validation run.
type IcebergConfig struct {
	PGDSN          string
	PGSchema       string
	S3Endpoint     string
	S3Region       string
	S3Bucket       string
	S3Prefix       string
	S3AccessKey    string
	S3SecretKey    string
	S3PathStyle    bool
	CleanupOnClose bool
}

// IcebergStepResult records one assertion step of the Iceberg validation suite.
type IcebergStepResult struct {
	Name       string         `json:"name"`
	Passed     bool           `json:"passed"`
	DurationMs int64          `json:"durationMs"`
	Details    map[string]any `json:"details,omitempty"`
	Error      string         `json:"error,omitempty"`
}

// IcebergReport summarizes the full Apache Iceberg Go v0.8.0 validation run.
type IcebergReport struct {
	LibraryVersion string              `json:"libraryVersion"`
	Warehouse      string              `json:"warehouse"`
	PGSchema       string              `json:"pgSchema"`
	Passed         bool                `json:"passed"`
	TotalMs        int64               `json:"totalMs"`
	Steps          []IcebergStepResult `json:"steps"`
}

// RunIcebergValidation verifies apache/iceberg-go with PostgreSQL SQL Catalog + S3 storage:
//   1. Catalog schema initialization & namespace creation
//   2. Iceberg v2 table creation on S3
//   3. Multi-snapshot transactional appends (Snap #1: 1000 rows, Snap #2: +500 rows = 1500)
//   4. Historical time-travel scan on Snap #1 (exact 1000 rows)
//   5. Branch ("feature_pricing") & Tag ("release_v1") creation + isolated write on branch (+250 rows)
//   6. Fast-forward merge of branch into main (main -> 1750 rows)
//   7. Rollback main back to Snap #1 (main -> 1000 rows) while branch & tag stay intact
//   8. Optimistic concurrency control (CAS conflict rejection on stale snapshot transaction)
func RunIcebergValidation(ctx context.Context, cfg IcebergConfig) (*IcebergReport, error) {
	totalStart := time.Now()
	if cfg.PGSchema == "" {
		cfg.PGSchema = "iceberg_tech_verify"
	}
	if cfg.S3Region == "" {
		cfg.S3Region = "us-east-1"
	}
	if cfg.S3Prefix == "" {
		cfg.S3Prefix = fmt.Sprintf("iceberg-verify-%d", time.Now().UTC().Unix())
	}
	warehouse := fmt.Sprintf("s3://%s/%s", strings.Trim(cfg.S3Bucket, "/"), strings.Trim(cfg.S3Prefix, "/"))

	rep := &IcebergReport{
		LibraryVersion: "github.com/apache/iceberg-go v0.8.0",
		Warehouse:      warehouse,
		PGSchema:       cfg.PGSchema,
	}

	// Ensure isolated PostgreSQL schema exists for validation catalog tables.
	adminDB, err := sql.Open("pgx", cfg.PGDSN)
	if err != nil {
		return nil, fmt.Errorf("open postgres admin db: %w", err)
	}
	adminDB.SetMaxOpenConns(2)
	if _, err := adminDB.ExecContext(ctx, fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE; CREATE SCHEMA %s;`, cfg.PGSchema, cfg.PGSchema)); err != nil {
		_ = adminDB.Close()
		return nil, fmt.Errorf("create validation schema: %w", err)
	}
	if cfg.CleanupOnClose {
		defer func() {
			_, _ = adminDB.ExecContext(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE;`, cfg.PGSchema))
			_ = adminDB.Close()
		}()
	} else {
		defer adminDB.Close()
	}

	// Connect SQL Catalog DB scoped to the isolated schema via search_path.
	sep := "?"
	if strings.Contains(cfg.PGDSN, "?") {
		sep = "&"
	}
	catDSN := cfg.PGDSN + sep + "search_path=" + cfg.PGSchema
	catDB, err := sql.Open("pgx", catDSN)
	if err != nil {
		return nil, fmt.Errorf("open catalog db: %w", err)
	}
	catDB.SetMaxOpenConns(2)
	defer catDB.Close()

	props := iceberg.Properties{
		"warehouse":                 warehouse,
		"init_catalog_tables":       "true",
		icebergio.S3EndpointURL:     cfg.S3Endpoint,
		icebergio.S3Region:          cfg.S3Region,
		icebergio.S3AccessKeyID:     cfg.S3AccessKey,
		icebergio.S3SecretAccessKey: cfg.S3SecretKey,
	}
	if cfg.S3PathStyle {
		props[icebergio.S3ForceVirtualAddressing] = "false"
	}

	var cat *sqlcat.Catalog
	var tbl *table.Table
	var snap1ID, snap2ID, branchSnapID int64
	ns := table.Identifier{"mro_datasets"}
	ident := table.Identifier{"mro_datasets", "work_order_metrics"}

	runStep := func(name string, fn func() (map[string]any, error)) error {
		st := time.Now()
		details, err := fn()
		step := IcebergStepResult{
			Name:       name,
			Passed:     err == nil,
			DurationMs: time.Since(st).Milliseconds(),
			Details:    details,
		}
		if err != nil {
			step.Error = err.Error()
		}
		rep.Steps = append(rep.Steps, step)
		return err
	}

	// PostgreSQL SQL Catalog initialization and namespace creation
	if err := runStep("pg_sql_catalog_init_and_namespace", func() (map[string]any, error) {
		var cerr error
		cat, cerr = sqlcat.NewCatalog(ctx, "ontology_pg_catalog", catDB, sqlcat.Postgres, props)
		if cerr != nil {
			return nil, cerr
		}
		if err := cat.CreateNamespace(ctx, ns, iceberg.Properties{"owner": "ontology-pipeline"}); err != nil {
			return nil, err
		}
		exists, err := cat.CheckNamespaceExists(ctx, ns)
		if err != nil || !exists {
			return nil, fmt.Errorf("namespace check failed: exists=%v err=%v", exists, err)
		}
		return map[string]any{"namespace": "mro_datasets", "catalogType": string(cat.CatalogType())}, nil
	}); err != nil {
		rep.TotalMs = time.Since(totalStart).Milliseconds()
		return rep, err
	}
	defer cat.Close()

	// Create Iceberg v2 table backed by S3 object storage
	if err := runStep("create_iceberg_v2_table", func() (map[string]any, error) {
		sc := iceberg.NewSchema(0,
			iceberg.NestedField{ID: 1, Name: "order_id", Type: iceberg.PrimitiveTypes.String, Required: true},
			iceberg.NestedField{ID: 2, Name: "aircraft_tail", Type: iceberg.PrimitiveTypes.String, Required: true},
			iceberg.NestedField{ID: 3, Name: "cost_cny", Type: iceberg.PrimitiveTypes.Float64, Required: true},
			iceberg.NestedField{ID: 4, Name: "status", Type: iceberg.PrimitiveTypes.String, Required: true},
		)
		var cerr error
		tbl, cerr = cat.CreateTable(ctx, ident, sc, catalog.WithLocation(warehouse+"/mro_datasets/work_order_metrics"))
		if cerr != nil {
			return nil, cerr
		}
		return map[string]any{
			"table":            strings.Join(ident, "."),
			"location":         tbl.Location(),
			"metadataLocation": tbl.MetadataLocation(),
			"formatVersion":    tbl.Metadata().FormatVersion(),
		}, nil
	}); err != nil {
		rep.TotalMs = time.Since(totalStart).Milliseconds()
		return rep, err
	}

	// Commit initial and incremental snapshots and verify time-travel reads
	if err := runStep("commit_snapshots_and_time_travel", func() (map[string]any, error) {
		rdr1 := makeWorkOrderBatch(0, 1000, "OPEN", 100.0)
		defer rdr1.Release()
		t1, err := tbl.Append(ctx, rdr1, iceberg.Properties{"pipeline_run": "run_001"})
		if err != nil {
			return nil, fmt.Errorf("append snap1: %w", err)
		}
		snap1 := t1.CurrentSnapshot()
		if snap1 == nil {
			return nil, fmt.Errorf("snap1 is nil")
		}
		snap1ID = snap1.SnapshotID

		rdr2 := makeWorkOrderBatch(1000, 500, "CLOSED", 200.0)
		defer rdr2.Release()
		t2, err := t1.Append(ctx, rdr2, iceberg.Properties{"pipeline_run": "run_002"})
		if err != nil {
			return nil, fmt.Errorf("append snap2: %w", err)
		}
		snap2 := t2.CurrentSnapshot()
		if snap2 == nil {
			return nil, fmt.Errorf("snap2 is nil")
		}
		snap2ID = snap2.SnapshotID
		tbl = t2

		cntMain, sumMain, err := scanRowCountAndSum(ctx, tbl.Scan())
		if err != nil {
			return nil, fmt.Errorf("scan main: %w", err)
		}
		if cntMain != 1500 {
			return nil, fmt.Errorf("expected 1500 rows on main, got %d", cntMain)
		}

		// Time-travel scan back to Snapshot #1
		cntSnap1, sumSnap1, err := scanRowCountAndSum(ctx, tbl.Scan(table.WithSnapshotID(snap1ID)))
		if err != nil {
			return nil, fmt.Errorf("time-travel scan snap1: %w", err)
		}
		if cntSnap1 != 1000 {
			return nil, fmt.Errorf("expected 1000 rows at snap1 time-travel, got %d", cntSnap1)
		}

		return map[string]any{
			"snapshot1Id":    snap1ID,
			"snapshot2Id":    snap2ID,
			"mainRowCount":   cntMain,
			"mainCostSum":    sumMain,
			"snap1RowCount":  cntSnap1,
			"snap1CostSum":   sumSnap1,
			"metadataLatest": tbl.MetadataLocation(),
		}, nil
	}); err != nil {
		rep.TotalMs = time.Since(totalStart).Milliseconds()
		return rep, err
	}

	// Create isolated branch "feature_pricing" and tag "release_v1", then commit on branch
	if err := runStep("create_branch_and_tag_with_isolated_write", func() (map[string]any, error) {
		// Create branch "feature_pricing" at snap2ID and tag "release_v1" at snap1ID via catalog CAS commit.
		_, _, err := cat.CommitTable(ctx, ident,
			[]table.Requirement{table.AssertRefSnapshotID(table.MainBranch, &snap2ID)},
			[]table.Update{
				table.NewSetSnapshotRefUpdate("feature_pricing", snap2ID, table.BranchRef, 0, 0, 0),
				table.NewSetSnapshotRefUpdate("release_v1", snap1ID, table.TagRef, 0, 0, 0),
			},
		)
		if err != nil {
			return nil, fmt.Errorf("create branch/tag commit: %w", err)
		}
		tbl, err = cat.LoadTable(ctx, ident)
		if err != nil {
			return nil, fmt.Errorf("reload table after branch/tag: %w", err)
		}

		// Append 250 experimental rows ONLY on branch "feature_pricing"
		txBranch, err := tbl.NewTransactionOnBranch("feature_pricing")
		if err != nil {
			return nil, fmt.Errorf("NewTransactionOnBranch: %w", err)
		}
		rdrB := makeWorkOrderBatch(2000, 250, "SIMULATED", 500.0)
		defer rdrB.Release()
		if err := txBranch.Append(ctx, rdrB, iceberg.Properties{"branch_experiment": "pricing_v2"}); err != nil {
			return nil, fmt.Errorf("branch append: %w", err)
		}
		tbl, err = txBranch.Commit(ctx)
		if err != nil {
			return nil, fmt.Errorf("branch commit: %w", err)
		}
		brSnap := tbl.SnapshotByName("feature_pricing")
		if brSnap == nil {
			return nil, fmt.Errorf("branch feature_pricing snapshot missing")
		}
		branchSnapID = brSnap.SnapshotID

		// Verify strict isolation: feature_pricing=1750, main=1500, release_v1=1000
		brScan, err := tbl.Scan().UseRef("feature_pricing")
		if err != nil {
			return nil, err
		}
		cntBranch, _, err := scanRowCountAndSum(ctx, brScan)
		if err != nil {
			return nil, err
		}
		mainScan, err := tbl.Scan().UseRef(table.MainBranch)
		if err != nil {
			return nil, err
		}
		cntMain, _, err := scanRowCountAndSum(ctx, mainScan)
		if err != nil {
			return nil, err
		}
		tagScan, err := tbl.Scan().UseRef("release_v1")
		if err != nil {
			return nil, err
		}
		cntTag, _, err := scanRowCountAndSum(ctx, tagScan)
		if err != nil {
			return nil, err
		}
		if cntBranch != 1750 || cntMain != 1500 || cntTag != 1000 {
			return nil, fmt.Errorf("isolation mismatch: branch=%d main=%d tag=%d", cntBranch, cntMain, cntTag)
		}
		return map[string]any{
			"branchSnapshotId": branchSnapID,
			"branchRows":       cntBranch,
			"mainRows":         cntMain,
			"tagReleaseV1Rows": cntTag,
		}, nil
	}); err != nil {
		rep.TotalMs = time.Since(totalStart).Milliseconds()
		return rep, err
	}

	// Fast-forward merge main <- feature_pricing
	if err := runStep("fast_forward_branch_to_main", func() (map[string]any, error) {
		txFF := tbl.NewTransaction()
		if err := txFF.FastForwardBranch(table.MainBranch, "feature_pricing"); err != nil {
			return nil, fmt.Errorf("FastForwardBranch: %w", err)
		}
		var err error
		tbl, err = txFF.Commit(ctx)
		if err != nil {
			return nil, fmt.Errorf("commit fast-forward: %w", err)
		}
		cntMain, _, err := scanRowCountAndSum(ctx, tbl.Scan())
		if err != nil {
			return nil, err
		}
		if cntMain != 1750 || tbl.CurrentSnapshot().SnapshotID != branchSnapID {
			return nil, fmt.Errorf("fast-forward failed: mainRows=%d head=%d want=%d", cntMain, tbl.CurrentSnapshot().SnapshotID, branchSnapID)
		}
		return map[string]any{"mainHeadAfterFF": tbl.CurrentSnapshot().SnapshotID, "mainRowsAfterFF": cntMain}, nil
	}); err != nil {
		rep.TotalMs = time.Since(totalStart).Milliseconds()
		return rep, err
	}

	// Rollback main -> first snapshot while branch and tag stay intact
	if err := runStep("rollback_main_to_snapshot1", func() (map[string]any, error) {
		txRB := tbl.NewTransaction()
		if err := txRB.RollbackToSnapshot(snap1ID); err != nil {
			return nil, fmt.Errorf("RollbackToSnapshot: %w", err)
		}
		var err error
		tbl, err = txRB.Commit(ctx)
		if err != nil {
			return nil, fmt.Errorf("commit rollback: %w", err)
		}
		cntMain, _, err := scanRowCountAndSum(ctx, tbl.Scan())
		if err != nil {
			return nil, err
		}
		brScan, err := tbl.Scan().UseRef("feature_pricing")
		if err != nil {
			return nil, err
		}
		cntBranch, _, err := scanRowCountAndSum(ctx, brScan)
		if err != nil {
			return nil, err
		}
		if cntMain != 1000 || cntBranch != 1750 {
			return nil, fmt.Errorf("rollback mismatch: main=%d (want 1000) branch=%d (want 1750)", cntMain, cntBranch)
		}
		return map[string]any{
			"mainHeadAfterRollback": tbl.CurrentSnapshot().SnapshotID,
			"mainRowsAfterRollback": cntMain,
			"branchRowsPreserved":   cntBranch,
		}, nil
	}); err != nil {
		rep.TotalMs = time.Since(totalStart).Milliseconds()
		return rep, err
	}

	// Optimistic concurrency control (CAS conflict rejection in PostgreSQL SQL Catalog)
	if err := runStep("optimistic_concurrency_cas_conflict", func() (map[string]any, error) {
		tA, err := cat.LoadTable(ctx, ident)
		if err != nil {
			return nil, err
		}
		tB, err := cat.LoadTable(ctx, ident)
		if err != nil {
			return nil, err
		}
		// TX A succeeds first via explicit CAS requirement on current main snapshot.
		curID := tA.CurrentSnapshot().SnapshotID
		if _, _, err := cat.CommitTable(ctx, ident,
			[]table.Requirement{table.AssertRefSnapshotID(table.MainBranch, &curID)},
			[]table.Update{table.NewSetSnapshotRefUpdate(table.MainBranch, snap2ID, table.BranchRef, 0, 0, 0)},
		); err != nil {
			return nil, fmt.Errorf("tx A expected to succeed: %w", err)
		}
		// TX B holds stale snapshot ID curID -> MUST fail with CAS conflict!
		staleID := tB.CurrentSnapshot().SnapshotID
		_, _, conflictErr := cat.CommitTable(ctx, ident,
			[]table.Requirement{table.AssertRefSnapshotID(table.MainBranch, &staleID)},
			[]table.Update{table.NewSetSnapshotRefUpdate(table.MainBranch, branchSnapID, table.BranchRef, 0, 0, 0)},
		)
		if conflictErr == nil {
			return nil, fmt.Errorf("expected CAS conflict error for stale transaction B, but commit succeeded")
		}
		return map[string]any{
			"txACommittedHead": snap2ID,
			"txBConflictError": conflictErr.Error(),
		}, nil
	}); err != nil {
		rep.TotalMs = time.Since(totalStart).Milliseconds()
		return rep, err
	}

	rep.Passed = true
	rep.TotalMs = time.Since(totalStart).Milliseconds()
	return rep, nil
}

func makeWorkOrderBatch(startID, count int, status string, unitCost float64) array.RecordReader {
	pool := memory.DefaultAllocator
	schema := arrow.NewSchema([]arrow.Field{
		{Name: "order_id", Type: arrow.BinaryTypes.String, Nullable: false},
		{Name: "aircraft_tail", Type: arrow.BinaryTypes.String, Nullable: false},
		{Name: "cost_cny", Type: arrow.PrimitiveTypes.Float64, Nullable: false},
		{Name: "status", Type: arrow.BinaryTypes.String, Nullable: false},
	}, nil)

	idB := array.NewStringBuilder(pool)
	tailB := array.NewStringBuilder(pool)
	costB := array.NewFloat64Builder(pool)
	statusB := array.NewStringBuilder(pool)
	defer idB.Release()
	defer tailB.Release()
	defer costB.Release()
	defer statusB.Release()

	for i := 0; i < count; i++ {
		idx := startID + i
		idB.Append(fmt.Sprintf("WO-%06d", idx))
		tailB.Append(fmt.Sprintf("B-%04d", 9000+(idx%25)))
		costB.Append(unitCost)
		statusB.Append(status)
	}
	rec := array.NewRecordBatch(schema, []arrow.Array{idB.NewArray(), tailB.NewArray(), costB.NewArray(), statusB.NewArray()}, int64(count))
	rdr, err := array.NewRecordReader(schema, []arrow.RecordBatch{rec})
	rec.Release()
	if err != nil {
		panic(err)
	}
	return rdr
}

func scanRowCountAndSum(ctx context.Context, scan *table.Scan) (int64, float64, error) {
	defer scan.Close()
	_, recs, err := scan.ToArrowRecords(ctx)
	if err != nil {
		return 0, 0, err
	}
	var count int64
	var sum float64
	for rec, rerr := range recs {
		if rerr != nil {
			return 0, 0, rerr
		}
		count += rec.NumRows()
		if col, ok := rec.Column(2).(*array.Float64); ok {
			for i := 0; i < col.Len(); i++ {
				sum += col.Value(i)
			}
		}
		rec.Release()
	}
	return count, sum, nil
}
