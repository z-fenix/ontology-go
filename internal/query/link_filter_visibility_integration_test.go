//go:build integration

package query

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
)

// A filter on linked objects must not tell the caller about linked objects they may not view.
func TestIntegrationLinkFiltersMatchVisibleObjectsOnly(t *testing.T) {
	s, az := integrationService(t)
	store, pool := s.Store.(*objstore.Store), testPool(t)
	ont := s.Ontologies.(fakeOnt).o
	ctx := context.Background()
	assign := func(pk, technician, aircraft string) objstore.Edit {
		return objstore.Edit{Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: pk},
			Changes: map[string]any{"technicianId": technician, "tailNumber": aircraft}}
	}
	create := func(typ, pk string, props map[string]any) objstore.Edit {
		return objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: typ, PK: pk}, Changes: props}
	}
	// Alice views WO-01 but not WO-04 (see integrationService); she may view every aircraft.
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{
			create("Aircraft", "B-SEEN", map[string]any{"model": "A320", "status": "ACTIVE"}),
			create("Aircraft", "B-HIDDEN", map[string]any{"model": "A320", "status": "ACTIVE"}),
			assign("WO-01", "T-1", "B-SEEN"), assign("WO-04", "T-2", "B-HIDDEN"),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	az.aircraft = []string{"B-SEEN", "B-HIDDEN"}

	open := &objstore.Where{Eq: &objstore.Cmp{Field: "summary", Value: "s"}}
	link := func(path string, where *objstore.Where) *objstore.Where {
		return &objstore.Where{Link: &objstore.LinkCmp{Path: path, Where: where}}
	}
	for strategy, visible := range map[string]*authz.VisibleSets{"per object": nil, "pushdown": {Lister: az}} {
		s.Visible = visible
		for _, tc := range []struct {
			name, typ string
			where     *objstore.Where
			want      string
		}{
			{"linked property", "Technician", link("workOrders", open), "T-1 "},
			{"existence of a link", "Technician", link("workOrders", nil), "T-1 "},
			{"nested in a disjunction", "Technician", &objstore.Where{Or: []objstore.Where{*link("workOrders", open)}}, "T-1 "},
			{"several hops", "Technician", link("workOrders.aircraft", nil), "T-1 "},
			{"nested link filters", "Technician", link("workOrders", link("aircraft", nil)), "T-1 "},
			{"back to the filtered type", "Technician", link("workOrders.technician", nil), "T-1 "},
			{"negation", "Technician", &objstore.Where{Not: link("workOrders", nil)}, "T-2 T-3 T-4 T-5 "},
		} {
			page, err := s.Search(ctx, alice, tc.typ, SearchRequest{Where: tc.where})
			if err != nil {
				t.Fatalf("%s, %s: %v", strategy, tc.name, err)
			}
			if got := pksOf(page.Data); got != tc.want {
				t.Errorf("%s, %s: search = %q, want %q", strategy, tc.name, got, tc.want)
			}
			res, err := s.Aggregate(ctx, alice, tc.typ, AggregateRequest{Where: tc.where})
			if err != nil {
				t.Fatalf("%s, %s: %v", strategy, tc.name, err)
			}
			if got := res.Groups[0].Metrics["count"]; got != int64(len(page.Data)) {
				t.Errorf("%s, %s: aggregate counted %v, want %d", strategy, tc.name, got, len(page.Data))
			}
			set := objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{
				From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: tc.typ}}, Where: tc.where}}
			if page, err = s.ObjectSetSearch(ctx, alice, ObjectSetSearchRequest{ObjectSet: set}); err != nil {
				t.Fatalf("%s, %s: %v", strategy, tc.name, err)
			}
			if got := pksOf(page.Data); got != tc.want {
				t.Errorf("%s, %s: object set = %q, want %q", strategy, tc.name, got, tc.want)
			}
		}
	}
}
