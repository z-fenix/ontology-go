//go:build integration

package query

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), os.Getenv("ONTO_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// TestIntegrationRestrictedViewOnSQLReads runs against real SQL what restricted_read_test.go checks in memory.
func TestIntegrationRestrictedViewOnSQLReads(t *testing.T) {
	s, az := integrationService(t)
	store, pool := s.Store.(*objstore.Store), testPool(t)
	ont := s.Ontologies.(fakeOnt).o
	restrictWorkOrders(ont)
	ctx := context.Background()
	apply := func(edits ...objstore.Edit) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := store.ApplyEdits(ctx, tx, ont, edits)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Two of alice's 23 work orders move to the aircraft her attribute names; a third is marked as well.
	move := func(pk string) objstore.Edit {
		return objstore.Edit{Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: pk}, Changes: map[string]any{"tailNumber": "B-1"}}
	}
	marked := move("WO-03")
	marked.SetMarkings, marked.Markings = true, []string{"COMPARTMENT:FINANCE"}
	apply(move("WO-01"), move("WO-02"), marked)

	for name, visible := range map[string]*authz.VisibleSets{"per object": nil, "pushdown": {Lister: az}} {
		s.Visible = visible
		page, err := s.Search(ctx, tailOne, "WorkOrder", SearchRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if got := pksOf(page.Data); got != "WO-01 WO-02 " {
			t.Errorf("%s: search = %s, want WO-01 WO-02", name, got)
		}
		res, err := s.Aggregate(ctx, tailOne, "WorkOrder", AggregateRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Groups[0].Metrics["count"]; got != int64(2) {
			t.Errorf("%s: aggregate counted %v, want 2", name, got)
		}
		set := objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "WorkOrder"}}
		if page, err = s.ObjectSetSearch(ctx, tailOne, ObjectSetSearchRequest{ObjectSet: set}); err != nil {
			t.Fatal(err)
		}
		if got := pksOf(page.Data); got != "WO-01 WO-02 " {
			t.Errorf("%s: object set = %s, want WO-01 WO-02", name, got)
		}
		for _, pk := range []string{"WO-03", "WO-05"} {
			if _, _, err := s.Get(ctx, tailOne, nil, "WorkOrder", pk); err == nil {
				t.Errorf("%s: %s is readable", name, pk)
			}
		}
	}

	// A part of the rule that is the same for all rows takes nothing away from the arguments of the others.
	policy := ont.ObjectTypes["WorkOrder"].RestrictedView
	for expr, want := range map[string]int64{
		"tailNumber == actor.attributes.tail OR actor.id == 'alice'":  22, // all but the marked one
		"tailNumber == actor.attributes.tail AND actor.id == 'alice'": 2,
		"tailNumber == actor.attributes.tail AND actor.id == 'bob'":   0,
	} {
		ont.ObjectTypes["WorkOrder"].RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: expr}}}
		if page, err := s.Search(ctx, tailOne, "WorkOrder", SearchRequest{}); err != nil || int64(len(page.Data)) != want {
			t.Errorf("%s: search = %+v, %v, want %d", expr, page, err, want)
		}
		if res, err := s.Aggregate(ctx, tailOne, "WorkOrder", AggregateRequest{}); err != nil || res.Groups[0].Metrics["count"] != want {
			t.Errorf("%s: aggregate = %+v, %v, want %d", expr, res, err, want)
		}
	}
	ont.ObjectTypes["WorkOrder"].RestrictedView = policy

	del := func(pk string) objstore.Edit {
		return objstore.Edit{Op: objstore.OpDelete, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: pk}}
	}
	apply(del("WO-01"), del("WO-03"), del("WO-05"))
	for pk, want := range map[string]bool{"WO-01": true, "WO-03": false, "WO-05": false, "WO-NONE": false} {
		got, err := s.couldSeeDeleted(callerCtx(ctx, tailOne), tailOne, ont, ont.ObjectTypes["WorkOrder"], pk)
		if err != nil || got != want {
			t.Errorf("deletion of %s reported = %v, %v, want %v", pk, got, err, want)
		}
	}
}

// The embedding index is shared, so the first caller's restrictions must not decide what is in it.
func TestIntegrationVectorBackfillIgnoresTheCaller(t *testing.T) {
	s, _ := integrationService(t)
	pool := testPool(t)
	ont := s.Ontologies.(fakeOnt).o
	restrictWorkOrders(ont)
	ctx, cancel := context.WithTimeout(tenant.WithOrg(context.Background(), "default"), 30*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `DELETE FROM obj_vector.object_embedding`); err != nil {
		t.Fatal(err)
	}
	s.PgVector = search.NewPgVectorSink(pool, 0)
	ix := search.PgVectorIndex{Ontology: ont.APIName, ObjectType: "WorkOrder", Mode: "deterministic"}
	if complete, err := s.updateSearchIndex(callerCtx(ctx, tailOne), ont, ix, search.FakeEmbedder{Dim: search.DefaultPgVectorDim}); err != nil || !complete {
		t.Fatal(complete, err)
	}
	var indexed int
	if err := testPool(t).QueryRow(ctx, `SELECT count(*) FROM obj_vector.object_embedding WHERE object_type = 'WorkOrder' AND embedding_mode = $1`, ix.Mode).Scan(&indexed); err != nil || indexed != 30 {
		t.Errorf("indexed %d of 30 work orders, %v", indexed, err)
	}
}
