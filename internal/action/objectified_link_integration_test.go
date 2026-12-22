//go:build integration

package action

import (
	"context"
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func compileObjectifiedActionOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: objlink_act
  displayName: Objectified Action Test
`)},
		"objects/wo.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: summary
  properties:
    id: { type: string, required: true }
    summary: { type: string, required: true }
`)},
		"objects/part.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: Part
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
`)},
		"objects/alloc.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: WorkOrderPartAllocation
  primaryKey: id
  primaryKeyStrategy:
    strategy: uuidv7
  titleProperty: id
  properties:
    id: { type: string, required: true }
    workOrderId: { type: string, required: true }
    partId: { type: string, required: true }
    quantity: { type: integer, required: true }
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
		"actions/all.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: linkPart
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
      part: { type: objectRef<Part>, required: true }
      qty: { type: integer, required: true }
    rules:
      - addLink:
          linkType: workOrderParts
          from: "{{wo}}"
          to: "{{part}}"
          set:
            quantity: "{{qty}}"
  - apiName: updatePartLink
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
      part: { type: objectRef<Part>, required: true }
      qty: { type: integer, required: true }
    rules:
      - updateLink:
          linkType: workOrderParts
          from: "{{wo}}"
          to: "{{part}}"
          set:
            quantity: "{{qty}}"
  - apiName: unlinkPart
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
      part: { type: objectRef<Part>, required: true }
    rules:
      - removeLink:
          linkType: workOrderParts
          from: "{{wo}}"
          to: "{{part}}"
  - apiName: editAllocationDirect
    parameters:
      alloc: { type: objectRef<WorkOrderPartAllocation>, required: true }
      qty: { type: integer, required: true }
    rules:
      - modifyObject:
          object: "{{alloc}}"
          set:
            quantity: "{{qty}}"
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

func TestIntegrationObjectifiedLinksBidirectionalActionsAndUndo(t *testing.T) {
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

	ont := compileObjectifiedActionOntology(t)
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	reset := append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...)
	reset = append(reset, `TRUNCATE edits.side_effect_run, edits.outbox, edits.object_edit, edits.action_run`)
	for _, s := range reset {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}

	store := objstore.New(pool)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}, Changes: map[string]any{"id": "WO-1", "summary": "Check"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Part", PK: "P-1"}, Changes: map[string]any{"id": "P-1", "name": "Filter"}},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	pgc := NewPGCommitter(pool, store)
	e := &Engine{Ontologies: fakeOnt{ont}, Objects: store, Authz: authz.AllowAll{}, Committer: pgc}
	alice := Actor{ID: "alice", Kind: "USER"}

	// 1. addLink creates a real WorkOrderPartAllocation with auto-generated UUIDv7 PK!
	addRes, err := e.Apply(ctx, ApplyRequest{
		ActionType: "linkPart",
		Parameters: map[string]any{"wo": "WO-1", "part": "P-1", "qty": 3},
		Actor:      alice, Mode: ModeApply,
	})
	if err != nil {
		t.Fatalf("addLink on viaObjectType failed: %v", err)
	}
	if len(addRes.Edits.Created) != 1 || addRes.Edits.Created[0].Type != "WorkOrderPartAllocation" {
		t.Fatalf("expected 1 created WorkOrderPartAllocation, got %+v", addRes.Edits)
	}
	allocPK := addRes.Edits.Created[0].PK
	if allocPK == "" {
		t.Fatal("expected auto-generated UUIDv7 PK")
	}

	// Verify link traversal immediately sees P-1 with _viaPk == allocPK and quantity == 3.
	linked, err := store.LinksScoped(ctx, ont, objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}, "parts", 10, nil)
	if err != nil || len(linked) != 1 || linked[0].Ref.PK != "P-1" || linked[0].EdgeProps["_viaPk"] != allocPK || linked[0].EdgeProps["quantity"] != int64(3) {
		t.Fatalf("links after addLink: %+v, err=%v", linked, err)
	}

	// 2. updateLink modifies that exact WorkOrderPartAllocation row!
	if _, err := e.Apply(ctx, ApplyRequest{
		ActionType: "updatePartLink",
		Parameters: map[string]any{"wo": "WO-1", "part": "P-1", "qty": 8},
		Actor:      alice, Mode: ModeApply,
	}); err != nil {
		t.Fatalf("updateLink on viaObjectType failed: %v", err)
	}
	allocObj, err := store.Get(ctx, ont, objstore.ObjectRef{Type: "WorkOrderPartAllocation", PK: allocPK})
	if err != nil || allocObj.Props["quantity"] != int64(8) {
		t.Fatalf("expected WorkOrderPartAllocation.quantity == 8, got %+v, err=%v", allocObj, err)
	}

	// 3. Direct modifyObject on WorkOrderPartAllocation immediately reflects on LinksScoped!
	if _, err := e.Apply(ctx, ApplyRequest{
		ActionType: "editAllocationDirect",
		Parameters: map[string]any{"alloc": allocPK, "qty": 15},
		Actor:      alice, Mode: ModeApply,
	}); err != nil {
		t.Fatalf("direct modifyObject failed: %v", err)
	}
	linked, _ = store.LinksScoped(ctx, ont, objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}, "parts", 10, nil)
	if len(linked) != 1 || linked[0].EdgeProps["quantity"] != int64(15) {
		t.Fatalf("expected direct edit reflected in LinksScoped, got %+v", linked)
	}

	// 4. removeLink soft-deletes WorkOrderPartAllocation, and Undo resurrects it!
	rmRes, err := e.Apply(ctx, ApplyRequest{
		ActionType: "unlinkPart",
		Parameters: map[string]any{"wo": "WO-1", "part": "P-1"},
		Actor:      alice, Mode: ModeApply,
	})
	if err != nil {
		t.Fatalf("removeLink failed: %v", err)
	}
	linked, _ = store.LinksScoped(ctx, ont, objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}, "parts", 10, nil)
	if len(linked) != 0 {
		t.Fatalf("expected 0 links after removeLink, got %+v", linked)
	}
	if _, err := e.Undo(ctx, pgc, UndoRequest{ActionRID: rmRes.ActionRID, Actor: alice}); err != nil {
		t.Fatalf("undo removeLink failed: %v", err)
	}
	linked, _ = store.LinksScoped(ctx, ont, objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}, "parts", 10, nil)
	if len(linked) != 1 || linked[0].EdgeProps["quantity"] != int64(15) {
		t.Fatalf("expected link resurrected after Undo, got %+v", linked)
	}
}
