//go:build integration

package pipeline

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type stubIcebergWriter struct {
	calls    []RunnerDatasetWriteRequest
	nextSnap int64
	override func(req RunnerDatasetWriteRequest) (*RunnerDatasetWriteResult, error)
}

func (w *stubIcebergWriter) WriteDatasetRows(_ context.Context, req RunnerDatasetWriteRequest) (*RunnerDatasetWriteResult, error) {
	w.calls = append(w.calls, req)
	if w.override != nil {
		return w.override(req)
	}
	w.nextSnap++
	return &RunnerDatasetWriteResult{
		Dataset:     req.Dataset,
		Namespace:   req.Namespace,
		Branch:      req.Branch,
		SnapshotID:  SnapshotID(5873964413942826000 + w.nextSnap), // real 64-bit Iceberg snapshot ID
		WrittenRows: int64(len(req.Rows)),
	}, nil
}

func compileMaterializationTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: matdemo
  displayName: Materialization Demo
  connectors:
    erp: { kind: postgres, dsnRef: env://ERP_DSN }
`)},
		"customer.yaml": {Data: []byte(`
objectType:
  apiName: Customer
  displayName: Customer
  primaryKey: customerId
  titleProperty: name
  markings: [COMPARTMENT:PII, EXPORT_CONTROL:EAR99]
  authz:
    fgaType: customer
  retention:
    ttlDays: 30
    archiveDataset: customer_cold_archive
    mode: SOFT_DELETE
  datasource:
    connector: erp
    table: customers
  properties:
    customerId: { type: string, required: true }
    name: { type: string, required: true }
    region: { type: string, sensitivity: INTERNAL }
    taxId: { type: string, sensitivity: CONFIDENTIAL }
    marginSecret: { type: double, visibleToRelation: finance_viewer }
    territory: { type: geoshape }
    employees: { type: integer }
    active: { type: boolean }
    creditLimit: { type: decimal }
`)},
		"order.yaml": {Data: []byte(`
objectType:
  apiName: Order
  displayName: Order
  primaryKey: orderId
  titleProperty: orderId
  datasource:
    connector: erp
    table: orders
  properties:
    orderId: { type: string, required: true }
    customerId: { type: string }
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: customerOrders
    from: { objectType: Order, apiName: customer, cardinality: ONE }
    to: { objectType: Customer, apiName: orders, cardinality: MANY }
    foreignKey:
      on: Order
      property: customerId
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}
	ont.Version = 1
	return ont
}

func TestIntegrationMaterializationMarkingInheritanceAndTTLVerifyBeforePrune(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithOrg(context.Background(), tenant.DefaultOrgID)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	ont := compileMaterializationTestOntology(t)
	stmts, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	for _, stmt := range stmts {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("DDL failed: %v\n%s", err, stmt)
		}
	}
	custTbl := ont.ObjectTypes["Customer"].TableName
	ordTbl := ont.ObjectTypes["Order"].TableName
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM edits.scenario_object_overlay WHERE scenario_id = 'scn-ttl-1'`)
		_, _ = pool.Exec(ctx, `DELETE FROM edits.scenario WHERE scenario_id = 'scn-ttl-1'`)
		_, _ = pool.Exec(ctx, `DELETE FROM edits.outbox WHERE ontology = 'matdemo'`)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.materialization_run WHERE ontology = 'matdemo'`)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.materialization_job WHERE ontology = 'matdemo'`)
		_, _ = pool.Exec(ctx, `DELETE FROM pipeline.dataset WHERE ontology = 'matdemo'`)
		_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS `+ordTbl)
		_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS `+custTbl)
	})

	// Pre-register target dataset with an existing Marking ("COMPARTMENT:FINANCE") to prove non-downgrading union.
	dsStore := NewPGDatasetStore(pool)
	if _, err := dsStore.UpsertDataset(ctx, DatasetRecord{
		Ontology: "matdemo",
		Name:     "customer_mat",
		Markings: []string{"COMPARTMENT:FINANCE"},
	}); err != nil {
		t.Fatalf("UpsertDataset: %v", err)
	}

	// Seed 4 expired customers (60 days old) + 1 fresh customer (5 days old).
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	oldTS := now.Add(-60 * 24 * time.Hour)
	freshTS := now.Add(-5 * 24 * time.Hour)
	poly := map[string]any{
		"type":        "Polygon",
		"coordinates": [][][]float64{{{121.0, 31.0}, {122.0, 31.0}, {122.0, 32.0}, {121.0, 32.0}, {121.0, 31.0}}},
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = objstore.New(pool).UpsertFromSource(ctx, tx, ont, "Customer", []objstore.SourceRow{
		{PK: "C-REF", Props: map[string]any{"customerId": "C-REF", "name": "Linked Corp", "region": "APAC", "taxId": "TAX-1", "marginSecret": 0.42, "territory": poly}, TS: oldTS},
		{PK: "C-SCN", Props: map[string]any{"customerId": "C-SCN", "name": "Scenario Corp", "region": "EMEA", "taxId": "TAX-2", "marginSecret": 0.35}, TS: oldTS},
		{PK: "C-EXP1", Props: map[string]any{"customerId": "C-EXP1", "name": "Old Archive 1", "region": "NA", "taxId": "TAX-3", "marginSecret": 0.25}, TS: oldTS},
		{PK: "C-EXP2", Props: map[string]any{"customerId": "C-EXP2", "name": "Old Archive 2", "region": "NA", "taxId": "TAX-4", "marginSecret": 0.20}, TS: oldTS},
		{PK: "C-FRESH", Props: map[string]any{"customerId": "C-FRESH", "name": "Fresh Corp", "region": "APAC", "taxId": "TAX-5", "marginSecret": 0.50}, TS: freshTS},
	})
	if err != nil {
		t.Fatalf("UpsertFromSource Customer: %v", err)
	}
	_, err = objstore.New(pool).UpsertFromSource(ctx, tx, ont, "Order", []objstore.SourceRow{
		{PK: "O-1", Props: map[string]any{"orderId": "O-1", "customerId": "C-REF"}, TS: freshTS},
	})
	if err != nil {
		t.Fatalf("UpsertFromSource Order: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// Backdate _updated_at on the 4 expired customers so TTL cutoff selects them.
	if _, err := pool.Exec(ctx, `UPDATE `+custTbl+` SET _updated_at = $1 WHERE customer_id IN ('C-REF','C-SCN','C-EXP1','C-EXP2')`, oldTS); err != nil {
		t.Fatalf("backdate _updated_at: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE `+custTbl+` SET _updated_at = $1 WHERE customer_id = 'C-FRESH'`, freshTS); err != nil {
		t.Fatalf("set fresh _updated_at: %v", err)
	}

	// Open Scenario referencing C-SCN so TTL must protect it as SkippedActiveRows.
	if _, err := pool.Exec(ctx, `
INSERT INTO edits.scenario (scenario_id, org_id, ontology, base_ontology_ver, name, status, created_by)
VALUES ('scn-ttl-1', 'default', 'matdemo', 1, 'What-if', 'OPEN', 'alice')`); err != nil {
		t.Fatalf("insert scenario: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO edits.scenario_object_overlay (scenario_id, org_id, object_type, object_pk, op)
VALUES ('scn-ttl-1', 'default', 'Customer', 'C-SCN', 'MODIFY')`); err != nil {
		t.Fatalf("insert scenario overlay: %v", err)
	}

	writer := &stubIcebergWriter{}
	exec := NewMaterializationExecutor(pool, writer)
	exec.NowFn = func() time.Time { return now }

	// --- Part 1: Materialization Job strips sensitive cols by default & inherits Markings ---
	job, err := exec.Store.UpsertJob(ctx, MaterializationJob{
		Ontology:          "matdemo",
		ObjectType:        "Customer",
		DatasetName:       "customer_mat",
		Mode:              MaterializationModeFull,
		IncludeSensitive:  false,
		IncludeSystemCols: true,
		CreatedBy:         "alice",
		UpdatedBy:         "alice",
	})
	if err != nil {
		t.Fatalf("UpsertJob: %v", err)
	}
	matRun, err := exec.RunJob(ctx, ont, job, "alice")
	if err != nil {
		t.Fatalf("RunJob: %v", err)
	}
	if matRun.Status != "SUCCEEDED" || matRun.ExportedRows != 5 || matRun.SnapshotID <= 0 {
		t.Fatalf("unexpected matRun: %+v", matRun)
	}
	wantMarkings := []string{"COMPARTMENT:FINANCE", "COMPARTMENT:PII", "EXPORT_CONTROL:EAR99"}
	if !slices.Equal(matRun.MarkingsInherited, wantMarkings) {
		t.Fatalf("MarkingsInherited = %v, want %v", matRun.MarkingsInherited, wantMarkings)
	}
	dsRec, err := dsStore.GetDataset(ctx, "matdemo", "customer_mat")
	if err != nil || !slices.Equal(dsRec.Markings, wantMarkings) {
		t.Fatalf("dataset markings not inherited: %+v err=%v", dsRec, err)
	}
	if len(writer.calls) != 1 {
		t.Fatalf("expected 1 iceberg write call, got %d", len(writer.calls))
	}
	writtenCols := writer.calls[0].Columns
	if slices.Contains(writtenCols, "taxId") || slices.Contains(writtenCols, "marginSecret") {
		t.Fatalf("sensitive columns must be stripped when includeSensitive=false: %v", writtenCols)
	}
	// No customer has a value for them yet, so the rows do not tell the types. Those of omitted columns stay here.
	if types := writer.calls[0].ColumnTypes; !maps.Equal(types, map[string]string{"employees": "double", "active": "boolean"}) {
		t.Errorf("column types = %v", types)
	}
	if !slices.Contains(writtenCols, "territory") || !slices.Contains(writtenCols, "_version") {
		t.Fatalf("expected geoshape & system cols in materialization: %v", writtenCols)
	}

	// --- Part 2: Verify-Before-Prune Guard (row count mismatch MUST NOT prune hot rows!) ---
	writer.override = func(req RunnerDatasetWriteRequest) (*RunnerDatasetWriteResult, error) {
		return &RunnerDatasetWriteResult{
			Dataset:     req.Dataset,
			SnapshotID:  SnapshotID(7777),
			WrittenRows: int64(len(req.Rows)) - 1, // deliberate mismatch
		}, nil
	}
	failedTTL, err := exec.RunTTLArchive(ctx, ont, "Customer", "schedule:ttl")
	if err == nil || failedTTL.Status != "FAILED" {
		t.Fatalf("expected verify-before-prune failure on row mismatch, got run=%+v err=%v", failedTTL, err)
	}
	// Confirm ZERO rows were deleted in hot table!
	var activeCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+custTbl+` WHERE NOT _deleted`).Scan(&activeCount); err != nil {
		t.Fatal(err)
	}
	if activeCount != 5 {
		t.Fatalf("verify-before-prune violated: hot rows reduced to %d (want 5)", activeCount)
	}

	// Also verify writer error leaves hot rows untouched.
	writer.override = func(req RunnerDatasetWriteRequest) (*RunnerDatasetWriteResult, error) {
		return nil, errors.New("s3 timeout")
	}
	if _, err := exec.RunTTLArchive(ctx, ont, "Customer", "schedule:ttl"); err == nil {
		t.Fatalf("expected error on s3 timeout")
	}

	// --- Part 3: Valid Iceberg Commit -> archives & prunes ONLY C-EXP1 & C-EXP2, skips C-REF & C-SCN ---
	writer.override = nil
	ttlRun, err := exec.RunTTLArchive(ctx, ont, "Customer", "schedule:ttl")
	if err != nil {
		t.Fatalf("RunTTLArchive valid: %v", err)
	}
	if ttlRun.Status != "SUCCEEDED" || ttlRun.ExportedRows != 2 || ttlRun.PrunedRows != 2 ||
		ttlRun.SkippedReferencedRows != 1 || ttlRun.SkippedActiveRows != 1 || ttlRun.SnapshotID <= 0 {
		t.Fatalf("unexpected ttlRun: %+v", ttlRun)
	}
	// Verify archive dataset inherited Customer's CBAC Markings.
	archDS, err := dsStore.GetDataset(ctx, "matdemo", "customer_cold_archive")
	if err != nil || !slices.Equal(archDS.Markings, []string{"COMPARTMENT:PII", "EXPORT_CONTROL:EAR99"}) {
		t.Fatalf("archive dataset markings mismatch: %+v err=%v", archDS, err)
	}
	// Verify hot table still has C-REF, C-SCN, C-FRESH active and C-EXP1, C-EXP2 soft-deleted.
	var remaining []string
	rws, err := pool.Query(ctx, `SELECT customer_id FROM `+custTbl+` WHERE NOT _deleted ORDER BY customer_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rws.Next() {
		var id string
		_ = rws.Scan(&id)
		remaining = append(remaining, id)
	}
	rws.Close()
	if !slices.Equal(remaining, []string{"C-FRESH", "C-REF", "C-SCN"}) {
		t.Fatalf("unexpected remaining active hot customers: %v", remaining)
	}
	// Verify edits.outbox emitted DELETE tombstones for C-EXP1 & C-EXP2.
	var delEvents int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM edits.outbox WHERE ontology = 'matdemo' AND aggregate = 'Customer' AND payload->>'op' = 'DELETE'`).Scan(&delEvents); err != nil {
		t.Fatal(err)
	}
	if delEvents != 2 {
		t.Fatalf("expected 2 TTL DELETE events in edits.outbox, got %d", delEvents)
	}
}
