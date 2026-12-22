//go:build integration

package objstore

import (
	"context"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
)

func compileMultiSourceOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: ms_test
  displayName: MultiSource Test
  connectors:
    erp_db: { kind: postgres, dsnRef: "env://ERP" }
    wms_db: { kind: postgres, dsnRef: "env://WMS" }
    iot_db: { kind: postgres, dsnRef: "env://IOT" }
`)},
		"objects/machine.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: Machine
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
    status: string
    warehouse: string
    temperature: double
    notes: string
  datasources:
    - id: erp_primary
      connector: erp_db
      table: public.erp_machines
      primaryKeyColumn: machine_id
      lifecycle: PRIMARY
      priority: 100
      conflictStrategy: APPLY_USER_EDITS
      columnMapping:
        id: machine_id
        name: name
        status: erp_status
        notes: notes
    - id: wms_primary
      connector: wms_db
      table: public.wms_machines
      primaryKeyColumn: asset_code
      lifecycle: PRIMARY
      priority: 50
      conflictStrategy: APPLY_USER_EDITS
      columnMapping:
        id: asset_code
        name: label
        status: wms_status
        warehouse: warehouse_code
    - id: iot_enrich
      connector: iot_db
      table: public.iot_telemetry
      primaryKeyColumn: dev_id
      lifecycle: ENRICHMENT
      priority: 200
      conflictStrategy: APPLY_USER_EDITS
      columnMapping:
        temperature: temp_c
`)},
	}
	loaded, ldiags := spec.LoadFS(files, "mem")
	if ldiags.HasErrors(false) {
		t.Fatalf("load: %v", ldiags)
	}
	ont, cdiags := spec.Compile(loaded)
	if cdiags.HasErrors(false) {
		t.Fatalf("compile: %v", cdiags)
	}
	ont.Version = 1
	return ont
}

func TestIntegrationMultiDatasourceFusionPriorityAndLifecycle(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	ont := compileMultiSourceOntology(t)
	ddl, err := GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`, `TRUNCATE edits.outbox`}, ddl...) {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}

	store := New(pool)
	now := time.Now().UTC()

	// 1. ENRICHMENT arrives before any PRIMARY source: must skip, never create orphan object!
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		st, err := store.UpsertFromSourceWith(ctx, tx, ont, "Machine", []SourceRow{
			{PK: "M-1", Props: map[string]any{"temperature": 41.5}, TS: now},
		}, SyncOptions{SourceID: "iot_enrich", EmitOutbox: true})
		if err != nil {
			return err
		}
		if st.Inserted != 0 || st.Skipped != 1 {
			t.Fatalf("expected enrichment to skip non-existent PK, got %+v", st)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if ghost, _ := store.Get(ctx, ont, ObjectRef{Type: "Machine", PK: "M-1"}); ghost != nil {
		t.Fatalf("enrichment created orphan row: %+v", ghost)
	}

	// 2. ERP PRIMARY (priority 100) inserts M-1 with status=RUNNING.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		st, err := store.UpsertFromSourceWith(ctx, tx, ont, "Machine", []SourceRow{
			{PK: "M-1", Props: map[string]any{"id": "M-1", "name": "CNC-01", "status": "RUNNING", "notes": "erp-note"}, TS: now},
		}, SyncOptions{SourceID: "erp_primary", EmitOutbox: true})
		if err != nil || st.Inserted != 1 {
			t.Fatalf("erp insert: %+v, err=%v", st, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 3. WMS PRIMARY (priority 50) merges M-1 with warehouse=WH-A and status=IDLE.
	// Priority arbitration: status MUST remain RUNNING (ERP priority 100 > WMS priority 50), while warehouse becomes WH-A!
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		st, err := store.UpsertFromSourceWith(ctx, tx, ont, "Machine", []SourceRow{
			{PK: "M-1", Props: map[string]any{"id": "M-1", "name": "WMS-CNC-01", "status": "IDLE", "warehouse": "WH-A"}, TS: now.Add(time.Minute)},
		}, SyncOptions{SourceID: "wms_primary", EmitOutbox: true})
		if err != nil || st.Updated != 1 {
			t.Fatalf("wms merge: %+v, err=%v", st, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m1, err := store.Get(ctx, ont, ObjectRef{Type: "Machine", PK: "M-1"})
	if err != nil || m1.Props["status"] != "RUNNING" || m1.Props["name"] != "CNC-01" || m1.Props["warehouse"] != "WH-A" {
		t.Fatalf("priority merge mismatch: %+v, err=%v", m1, err)
	}

	// 4. IoT ENRICHMENT attaches temperature=42.5 on existing M-1!
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		st, err := store.UpsertFromSourceWith(ctx, tx, ont, "Machine", []SourceRow{
			{PK: "M-1", Props: map[string]any{"temperature": 42.5}, TS: now.Add(2 * time.Minute)},
		}, SyncOptions{SourceID: "iot_enrich", EmitOutbox: true})
		if err != nil || st.Updated != 1 {
			t.Fatalf("iot enrich: %+v, err=%v", st, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m1, _ = store.Get(ctx, ont, ObjectRef{Type: "Machine", PK: "M-1"})
	if m1.Props["temperature"] != 42.5 || m1.Props["status"] != "RUNNING" || m1.Props["warehouse"] != "WH-A" {
		t.Fatalf("after enrichment: %+v", m1.Props)
	}

	// 5. User manually edits "notes" via ApplyEdits -> _edited_props protects "notes" from ERP overwrite!
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, []Edit{{
			Op: OpModify, Ref: ObjectRef{Type: "Machine", PK: "M-1"},
			Changes: map[string]any{"notes": "manual-override"},
		}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.UpsertFromSourceWith(ctx, tx, ont, "Machine", []SourceRow{
			{PK: "M-1", Props: map[string]any{"id": "M-1", "name": "CNC-01", "status": "RUNNING", "notes": "erp-overwrite-attempt"}, TS: now.Add(3 * time.Minute)},
		}, SyncOptions{SourceID: "erp_primary", EmitOutbox: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	m1, _ = store.Get(ctx, ont, ObjectRef{Type: "Machine", PK: "M-1"})
	if m1.Props["notes"] != "manual-override" {
		t.Fatalf("user-edited notes was overwritten: %+v", m1.Props)
	}

	// 6. IoT ENRICHMENT drops M-1 -> NEVER soft-deletes M-1; clears temperature to nil!
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		del, err := store.MarkMissingFromSourceWith(ctx, tx, ont, "Machine", []string{}, SyncOptions{SourceID: "iot_enrich", EmitOutbox: true})
		if err != nil || del != 0 {
			t.Fatalf("enrichment missing must not delete objects, got del=%d err=%v", del, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m1, _ = store.Get(ctx, ont, ObjectRef{Type: "Machine", PK: "M-1"})
	if m1 == nil || m1.Props["temperature"] != nil {
		t.Fatalf("expected M-1 alive with temperature=nil after enrichment drop, got %+v", m1)
	}

	// 7. ERP PRIMARY drops M-1 while WMS PRIMARY still holds M-1 -> M-1 survives!
	// status falls back to WMS's value ("IDLE"), name falls back to "WMS-CNC-01", user-edited notes STAYS "manual-override"!
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		del, err := store.DeleteFromSourceWith(ctx, tx, ont, "Machine", []string{"M-1"}, SyncOptions{SourceID: "erp_primary", EmitOutbox: true})
		if err != nil || del != 0 {
			t.Fatalf("single primary delete must not delete object while wms_primary still holds it, got del=%d err=%v", del, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m1, _ = store.Get(ctx, ont, ObjectRef{Type: "Machine", PK: "M-1"})
	if m1 == nil || m1.Props["status"] != "IDLE" || m1.Props["name"] != "WMS-CNC-01" || m1.Props["notes"] != "manual-override" {
		t.Fatalf("expected fallback to WMS values with manual notes preserved, got %+v", m1)
	}

	// 8. WMS PRIMARY also drops M-1 -> zero PRIMARY sources remain -> M-1 is soft-deleted!
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		del, err := store.DeleteFromSourceWith(ctx, tx, ont, "Machine", []string{"M-1"}, SyncOptions{SourceID: "wms_primary", EmitOutbox: true})
		if err != nil || del != 1 {
			t.Fatalf("expected final primary delete to soft-delete 1 row, got del=%d err=%v", del, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if gone, _ := store.Get(ctx, ont, ObjectRef{Type: "Machine", PK: "M-1"}); gone != nil {
		t.Fatalf("expected M-1 soft-deleted when all PRIMARY sources dropped it, got %+v", gone)
	}
}
