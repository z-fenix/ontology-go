//go:build integration

package query

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

type multiTypeAuthz struct {
	visible map[string]map[string]map[string]bool // user -> fgaType -> id -> bool
}

func (a *multiTypeAuthz) Check(_ context.Context, user, _, object string) (bool, error) {
	typ, id, ok := strings.Cut(object, ":")
	if !ok {
		return true, nil
	}
	return a.visible[user][typ][id], nil
}

func (a *multiTypeAuthz) ListObjects(_ context.Context, user, _, objectType string) (authz.ListResult, error) {
	var ids []string
	for id, ok := range a.visible[user][objectType] {
		if ok {
			ids = append(ids, id)
		}
	}
	return authz.ListResult{IDs: ids, Complete: true}, nil
}

func compileObjectifiedLinkOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: objlink_test
  displayName: Objectified Link Test
`)},
		"objects/wo.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: summary
  authz:
    fgaType: work_order
  properties:
    id: { type: string, required: true }
    summary: { type: string, required: true }
    partCount:
      type: integer
      derived:
        aggregate:
          link: parts
          op: count
`)},
		"objects/part.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: Part
  primaryKey: id
  titleProperty: name
  authz:
    fgaType: part
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
`)},
		"objects/alloc.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: WorkOrderPartAllocation
  primaryKey: id
  titleProperty: id
  authz:
    fgaType: allocation
  properties:
    id: { type: string, required: true }
    workOrderId: { type: string, required: true }
    partId: { type: string, required: true }
    quantity: { type: integer, required: true }
    unitCost: { type: double, sensitivity: CONFIDENTIAL }
`)},
		"links/wo_parts.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: workOrderParts
    from: { objectType: WorkOrder, apiName: parts, cardinality: MANY }
    to: { objectType: Part, apiName: workOrders, cardinality: MANY }
    viaObjectType:
      objectType: WorkOrderPartAllocation
      fromProperty: workOrderId
      toProperty: partId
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

func TestIntegrationObjectifiedLinksDualLayerSecurityTrimming(t *testing.T) {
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

	ont := compileObjectifiedLinkOntology(t)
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
	seed := []objstore.Edit{
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}, Changes: map[string]any{"id": "WO-1", "summary": "Engine Check"}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Part", PK: "P-1"}, Changes: map[string]any{"id": "P-1", "name": "Bolt"}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Part", PK: "P-2"}, Changes: map[string]any{"id": "P-2", "name": "Turbine Blade"}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrderPartAllocation", PK: "ALLOC-1"},
			Changes: map[string]any{"id": "ALLOC-1", "workOrderId": "WO-1", "partId": "P-1", "quantity": int64(4), "unitCost": 12.5}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrderPartAllocation", PK: "ALLOC-2"},
			Changes:  map[string]any{"id": "ALLOC-2", "workOrderId": "WO-1", "partId": "P-2", "quantity": int64(1), "unitCost": 9500.0},
			Markings: []string{"COMPARTMENT:FINANCE"}},
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, seed)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Both Alice and Bob can see WO-1, P-1, AND P-2 —
	// BUT Bob CANNOT see intermediary ALLOC-2 (neither OpenFGA nor FINANCE marking)!
	az := &multiTypeAuthz{visible: map[string]map[string]map[string]bool{
		"user:alice": {
			"work_order": {"WO-1": true},
			"part":       {"P-1": true, "P-2": true},
			"allocation": {"ALLOC-1": true, "ALLOC-2": true},
		},
		"user:bob": {
			"work_order": {"WO-1": true},
			"part":       {"P-1": true, "P-2": true},
			"allocation": {"ALLOC-1": true},
		},
	}}

	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      store,
		Authz:      az,
	}
	alice := Caller{ID: "alice", Kind: "USER", Clearance: string(spec.SensConfidential), Markings: []string{"COMPARTMENT:FINANCE"}}
	bob := Caller{ID: "bob", Kind: "USER", Clearance: string(spec.SensInternal)}

	// 1. Links: Alice sees P-1 and P-2 with unitCost + _viaPk; Bob sees ONLY P-1 and unitCost is redacted!
	aliceLinks, err := svc.Links(ctx, alice, nil, "WorkOrder", "WO-1", "parts", 50)
	if err != nil {
		t.Fatalf("alice links: %v", err)
	}
	if len(aliceLinks.Data) != 2 {
		t.Fatalf("expected Alice to see 2 linked parts, got %d", len(aliceLinks.Data))
	}
	if aliceLinks.Data[0].LinkProperties["_viaPk"] == nil || aliceLinks.Data[0].LinkProperties["unitCost"] == nil {
		t.Fatalf("expected Alice to receive _viaPk and unitCost in __linkProperties, got %+v", aliceLinks.Data[0].LinkProperties)
	}

	bobLinks, err := svc.Links(ctx, bob, nil, "WorkOrder", "WO-1", "parts", 50)
	if err != nil {
		t.Fatalf("bob links: %v", err)
	}
	if len(bobLinks.Data) != 1 || bobLinks.Data[0].PK != "P-1" {
		t.Fatalf("SIDE-CHANNEL LEAK: expected Bob to see only P-1 via visible ALLOC-1, got %+v", bobLinks.Data)
	}
	if bobLinks.Data[0].LinkProperties["unitCost"] != nil || len(bobLinks.Data[0].LinkRedacted) == 0 {
		t.Fatalf("expected CONFIDENTIAL unitCost redacted (nil + listed in LinkRedacted) for Bob, got props=%+v redacted=%v", bobLinks.Data[0].LinkProperties, bobLinks.Data[0].LinkRedacted)
	}
	if bobLinks.Data[0].LinkProperties["_viaPk"] != "ALLOC-1" || bobLinks.Data[0].LinkProperties["quantity"] != int64(4) {
		t.Fatalf("expected Bob _viaPk=ALLOC-1 and quantity=4, got %+v", bobLinks.Data[0].LinkProperties)
	}

	// 2. LinkFilter anti-side-channel: Bob probes WorkOrder WHERE parts.id == 'P-2' -> MUST return 0 rows!
	bobProbe, err := svc.Search(ctx, bob, "WorkOrder", SearchRequest{
		Where: &objstore.Where{Link: &objstore.LinkCmp{
			Path:  "parts",
			Where: &objstore.Where{Eq: &objstore.Cmp{Field: "id", Value: "P-2"}},
		}},
	})
	if err != nil {
		t.Fatalf("bob link filter probe: %v", err)
	}
	if len(bobProbe.Data) != 0 {
		t.Fatalf("SIDE-CHANNEL LEAK via LinkFilter: Bob discovered hidden ALLOC-2 linking WO-1 -> P-2!")
	}
	aliceProbe, err := svc.Search(ctx, alice, "WorkOrder", SearchRequest{
		Where: &objstore.Where{Link: &objstore.LinkCmp{
			Path:  "parts",
			Where: &objstore.Where{Eq: &objstore.Cmp{Field: "id", Value: "P-2"}},
		}},
	})
	if err != nil || len(aliceProbe.Data) != 1 {
		t.Fatalf("expected Alice LinkFilter to match WO-1, got %+v, err=%v", aliceProbe, err)
	}

	// 3. ObjectSet searchAround anti-side-channel: Bob traverses WorkOrder -> parts -> ONLY P-1!
	bobSA, err := svc.ObjectSetSearch(ctx, bob, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "WorkOrder"}},
				Link: "parts",
			},
		},
	})
	if err != nil {
		t.Fatalf("bob searchAround: %v", err)
	}
	if len(bobSA.Data) != 1 || bobSA.Data[0].PK != "P-1" {
		t.Fatalf("SIDE-CHANNEL LEAK via searchAround: expected Bob to see only P-1, got %+v", bobSA.Data)
	}

	// 4. DerivedAggregate (partCount) over objectified link: Alice sees 2, Bob sees 1!
	aliceWO, _, err := svc.Get(ctx, alice, nil, "WorkOrder", "WO-1")
	if err != nil || aliceWO.Properties["partCount"] != int64(2) {
		t.Fatalf("expected Alice derived partCount=2, got %+v (err=%v)", aliceWO, err)
	}
	bobWO, _, err := svc.Get(ctx, bob, nil, "WorkOrder", "WO-1")
	if err != nil || bobWO.Properties["partCount"] != int64(1) {
		t.Fatalf("SIDE-CHANNEL LEAK via DerivedAggregate: expected Bob partCount=1, got %+v (err=%v)", bobWO, err)
	}
}
