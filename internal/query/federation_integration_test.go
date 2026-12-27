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
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/spec"
)

type multiOntSource struct {
	byName map[string]*spec.CompiledOntology
}

func (m multiOntSource) Active(ctx context.Context) (*spec.CompiledOntology, error) {
	name := omsclient.OntologyFromContext(ctx)
	if o, ok := m.byName[name]; ok {
		return o, nil
	}
	return m.byName["fed_ops"], nil
}

func (m multiOntSource) Get(ctx context.Context, _ int64) (*spec.CompiledOntology, error) {
	return m.Active(ctx)
}

func TestIntegrationCrossOntologyDualSideSecurityTrimming(t *testing.T) {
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

	coreFiles, d1 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: fed_core
  displayName: Core
  exports:
    objectTypes: [CostCenter]
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: CostCenter
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      region: { type: string }
    restrictedView:
      combine: ANY
      rules:
        - expr: "region IN actor.groups"
`)},
	}, "")
	coreOnt, d2 := spec.Compile(coreFiles)
	if append(d1, d2...).HasErrors(false) {
		t.Fatalf("core compile: %s", append(d1, d2...))
	}
	coreOnt.Version = 1

	opsFiles, d3 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: fed_ops
  displayName: Ops
  imports:
    - alias: core
      ontology: fed_core
      minVersion: 1
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Warehouse
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      costCenterId:
        type: string
        sensitivity: CONFIDENTIAL
`)},
		"links.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: warehouseCostCenter
    targetOntology: core
    from: { objectType: Warehouse, apiName: costCenter, cardinality: ONE }
    to: { objectType: CostCenter }
    foreignKey: { on: from, property: costCenterId }
`)},
	}, "")
	opsOnt, d4 := spec.CompileWithOptions(opsFiles, spec.CompileOptions{
		Upstream: map[string]*spec.CompiledOntology{"fed_core": coreOnt},
	})
	if append(d3, d4...).HasErrors(false) {
		t.Fatalf("ops compile: %s", append(d3, d4...))
	}
	opsOnt.Version = 1

	for _, ont := range []*spec.CompiledOntology{coreOnt, opsOnt} {
		ddl, err := objstore.GenerateDDL(ont)
		if err != nil {
			t.Fatalf("ddl %s: %v", ont.APIName, err)
		}
		for _, stmt := range ddl {
			if _, err := pool.Exec(ctx, stmt); err != nil {
				t.Fatalf("exec ddl %s: %v\n%s", ont.APIName, err, stmt)
			}
		}
	}

	store := objstore.New(pool)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := store.ApplyEdits(ctx, tx, coreOnt, []objstore.Edit{
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "CostCenter", PK: "CC-APAC"},
				Changes: map[string]any{"name": "APAC Ops", "region": "APAC"}, Markings: []string{"COMPARTMENT:FINANCE"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "CostCenter", PK: "CC-EMEA"},
				Changes: map[string]any{"name": "EMEA Ops", "region": "EMEA"}, Markings: []string{"COMPARTMENT:FINANCE"}},
		}); err != nil {
			return err
		}
		_, err := store.ApplyEdits(ctx, tx, opsOnt, []objstore.Edit{
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Warehouse", PK: "WH-1"},
				Changes: map[string]any{"name": "Shanghai", "costCenterId": "CC-APAC"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Warehouse", PK: "WH-2"},
				Changes: map[string]any{"name": "Berlin", "costCenterId": "CC-EMEA"}},
		})
		return err
	}); err != nil {
		t.Fatalf("seed objects: %v", err)
	}

	clearances, _ := authz.ParseClearances("finance=CONFIDENTIAL")
	svc := &Service{
		Ontologies: multiOntSource{byName: map[string]*spec.CompiledOntology{"fed_core": coreOnt, "fed_ops": opsOnt}},
		Store:      store,
		Authz:      authz.AllowAll{},
		Clearances: clearances,
	}

	opsCtx := omsclient.WithOntology(ctx, "fed_ops")

	// 1. Authorized on BOTH sides (finance clearance + APAC group RV + COMPARTMENT:FINANCE marking):
	// sees CC-APAC via Links and SearchAround, does NOT see CC-EMEA.
	aliceAPAC := Caller{ID: "alice", Kind: "USER", Groups: []string{"finance", "APAC"}, Markings: []string{"COMPARTMENT:FINANCE"}}
	p1, err := svc.Links(opsCtx, aliceAPAC, nil, "Warehouse", "WH-1", "costCenter", 10)
	if err != nil || len(p1.Data) != 1 || p1.Data[0].PK != "CC-APAC" || p1.Data[0].Ontology != "fed_core" {
		t.Fatalf("expected CC-APAC with ontology=fed_core, got page=%+v err=%v", p1, err)
	}
	p2, err := svc.Links(opsCtx, aliceAPAC, nil, "Warehouse", "WH-2", "costCenter", 10)
	if err != nil || len(p2.Data) != 0 {
		t.Fatalf("expected CC-EMEA trimmed by target restrictedView, got page=%+v err=%v", p2, err)
	}

	// ObjectSetSearch searchAround across ontologies returns only CC-APAC.
	saPage, err := svc.ObjectSetSearch(opsCtx, aliceAPAC, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Warehouse"}},
				Link: "costCenter",
			},
		},
		PageSize: 10,
	})
	if err != nil || len(saPage.Data) != 1 || saPage.Data[0].PK != "CC-APAC" || saPage.Data[0].Ontology != "fed_core" {
		t.Fatalf("expected searchAround to return only CC-APAC, got %+v err=%v", saPage, err)
	}

	// 2. Caller missing COMPARTMENT:FINANCE marking gets zero target objects (zero PK leak).
	noMarking := Caller{ID: "bob", Kind: "USER", Groups: []string{"finance", "APAC"}}
	p3, err := svc.Links(opsCtx, noMarking, nil, "Warehouse", "WH-1", "costCenter", 10)
	if err != nil || len(p3.Data) != 0 {
		t.Fatalf("expected empty links without target marking, got %+v err=%v", p3, err)
	}

	// 3. Caller missing finance clearance (costCenterId redacted on source) cannot traverse even with target access.
	redactedFK := Caller{ID: "carol", Kind: "USER", Groups: []string{"APAC"}, Markings: []string{"COMPARTMENT:FINANCE"}}
	p4, err := svc.Links(opsCtx, redactedFK, nil, "Warehouse", "WH-1", "costCenter", 10)
	if err != nil || len(p4.Data) != 0 {
		t.Fatalf("expected empty links when source FK property is redacted, got %+v err=%v", p4, err)
	}
}
