//go:build integration

package query

import (
	"context"
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/codegen"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func TestIntegrationInterfaceInheritancePolymorphicQueriesAndSDK(t *testing.T) {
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
  apiName: iface_dag
  displayName: Interface DAG Test
`)},
		"interfaces/all.yaml": &fstest.MapFile{Data: []byte(`interfaceTypes:
  - apiName: Asset
    properties:
      serialNumber: { type: string, required: true }
      status: string
  - apiName: MaintainedAsset
    extends: [Asset]
    properties:
      status: { type: string, required: true }
      hoursUsed: integer
`)},
		"objects/all.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Aircraft
    primaryKey: id
    titleProperty: serialNumber
    implements: [MaintainedAsset]
    properties:
      id: { type: string, required: true }
      serialNumber: { type: string, required: true }
      status: { type: string, required: true }
      hoursUsed: integer
  - apiName: Generator
    primaryKey: id
    titleProperty: serialNumber
    implements: [Asset]
    properties:
      id: { type: string, required: true }
      serialNumber: { type: string, required: true }
      status: string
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
	for _, s := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}

	store := objstore.New(pool)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-1"},
				Changes: map[string]any{"id": "AC-1", "serialNumber": "SN-100", "status": "ACTIVE", "hoursUsed": int64(420)}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Generator", PK: "GEN-1"},
				Changes: map[string]any{"id": "GEN-1", "serialNumber": "SN-200", "status": "ACTIVE"}},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	svc := &Service{Ontologies: fakeOnt{ont}, Store: store, Authz: authz.AllowAll{}}
	alice := Caller{ID: "alice", Kind: "USER"}

	// 1. InterfaceSearch on ancestor @Asset MUST return BOTH Aircraft (via MaintainedAsset) and Generator!
	page, err := svc.InterfaceSearch(ctx, alice, "Asset", SearchRequest{
		Where: &objstore.Where{Eq: &objstore.Cmp{Field: "status", Value: "ACTIVE"}},
	})
	if err != nil {
		t.Fatalf("InterfaceSearch @Asset: %v", err)
	}
	if len(page.Data) != 2 {
		t.Fatalf("expected 2 polymorphic objects under ancestor @Asset (Aircraft + Generator), got %+v", page.Data)
	}

	// 2. InterfaceAggregate on ancestor @Asset counts both types (cnt = 2).
	agg, err := svc.InterfaceAggregate(ctx, alice, "Asset", AggregateRequest{
		GroupBy: []string{"status"},
		Metrics: []objstore.Metric{{Op: "count", Name: "cnt"}},
	})
	if err != nil || len(agg.Groups) != 1 || agg.Groups[0].Metrics["cnt"] != int64(2) {
		t.Fatalf("InterfaceAggregate @Asset: %+v, err=%v", agg, err)
	}

	// 3. ObjectSet targeting sub-interface @MaintainedAsset returns ONLY Aircraft (1 object) and filters on inherited property serialNumber!
	subPage, err := svc.ObjectSetSearch(ctx, alice, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			Filter: &objstore.FilterObjectSet{
				From:  objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{InterfaceType: "MaintainedAsset"}},
				Where: &objstore.Where{Eq: &objstore.Cmp{Field: "serialNumber", Value: "SN-100"}},
			},
		},
	})
	if err != nil || len(subPage.Data) != 1 || subPage.Data[0].Type != "Aircraft" {
		t.Fatalf("ObjectSet @MaintainedAsset: %+v, err=%v", subPage, err)
	}

	// 4. Verify SDK codegen succeeds cleanly on ontology with interface inheritance DAG!
	if _, err := codegen.TypeScript(ont, codegen.Options{}); err != nil {
		t.Fatalf("TS codegen failed: %v", err)
	}
	if _, err := codegen.Python(ont, codegen.Options{}); err != nil {
		t.Fatalf("Python codegen failed: %v", err)
	}
}
