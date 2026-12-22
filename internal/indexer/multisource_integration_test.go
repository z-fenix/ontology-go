//go:build integration

package indexer

import (
	"context"
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func TestIntegrationIndexerMultiDatasourceIndependentCursors(t *testing.T) {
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

	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: ix_ms
  displayName: Indexer MultiSource
  connectors:
    erp_db: { kind: postgres, dsnRef: "env://ERP" }
    iot_db: { kind: postgres, dsnRef: "env://IOT" }
`)},
		"objects/machine.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: Machine
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
    temperature: double
  datasources:
    - id: erp_primary
      connector: erp_db
      table: src_ms.erp_machines
      primaryKeyColumn: machine_id
      lifecycle: PRIMARY
      priority: 100
      columnMapping:
        id: machine_id
        name: machine_name
    - id: iot_enrich
      connector: iot_db
      table: src_ms.iot_readings
      primaryKeyColumn: dev_id
      lifecycle: ENRICHMENT
      priority: 50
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

	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	setup := append([]string{
		`DROP SCHEMA IF EXISTS obj CASCADE`,
		`DROP SCHEMA IF EXISTS src_ms CASCADE`,
		`CREATE SCHEMA src_ms`,
		`CREATE TABLE src_ms.erp_machines (machine_id TEXT PRIMARY KEY, machine_name TEXT NOT NULL)`,
		`CREATE TABLE src_ms.iot_readings (dev_id TEXT PRIMARY KEY, temp_c DOUBLE PRECISION)`,
		`INSERT INTO src_ms.erp_machines VALUES ('M-1', 'Lathe 1'), ('M-2', 'Mill 2')`,
		`INSERT INTO src_ms.iot_readings VALUES ('M-1', 55.2), ('ORPHAN', 99.9)`,
		`DELETE FROM indexer.sync_state WHERE ontology = 'ix_ms'`,
	}, ddl...)
	for _, s := range setup {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}

	store := objstore.New(pool)
	ix := &Indexer{
		DB:    pool,
		Store: store,
		Sources: map[string]Querier{
			"erp_db": pool,
			"iot_db": pool,
		},
	}

	results := ix.SyncAll(ctx, ont, true)
	seenSources := map[string]Result{}
	for _, r := range results {
		if r.Error != "" {
			t.Fatalf("sync error on %s: %s", r.Source, r.Error)
		}
		seenSources[r.Source] = r
	}
	if _, ok := seenSources["object:Machine:erp_primary"]; !ok {
		t.Fatalf("missing independent erp_primary sync result: %+v", results)
	}
	if _, ok := seenSources["object:Machine:iot_enrich"]; !ok {
		t.Fatalf("missing independent iot_enrich sync result: %+v", results)
	}

	m1, err := store.Get(ctx, ont, objstore.ObjectRef{Type: "Machine", PK: "M-1"})
	if err != nil || m1 == nil || m1.Props["name"] != "Lathe 1" || m1.Props["temperature"] != 55.2 {
		t.Fatalf("M-1 after multi-source sync: %+v, err=%v", m1, err)
	}
	if orphan, _ := store.Get(ctx, ont, objstore.ObjectRef{Type: "Machine", PK: "ORPHAN"}); orphan != nil {
		t.Fatalf("ORPHAN from enrichment source should not exist: %+v", orphan)
	}

	// Verify both independent cursors persisted in indexer.sync_state!
	var cnt int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM indexer.sync_state WHERE ontology = 'ix_ms' AND source IN ('object:Machine:erp_primary','object:Machine:iot_enrich')`).Scan(&cnt); err != nil || cnt != 2 {
		t.Fatalf("expected 2 independent sync_state cursors, got %d (err=%v)", cnt, err)
	}
}
