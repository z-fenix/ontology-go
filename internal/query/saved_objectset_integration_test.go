//go:build integration

package query

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
)

func TestIntegrationSavedObjectSetsPGAndCrossUserTrimming(t *testing.T) {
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

	ont := loadOntology(t)
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	reset := append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...)
	reset = append(reset, `TRUNCATE query.saved_object_set_acl, query.saved_object_set`)
	for _, s := range reset {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}

	store := objstore.New(pool)
	az := &setAuthz{visible: map[string]map[string]bool{
		"user:alice": {"WO-1": true, "WO-2": true, "WO-3": true},
		"user:bob":   {"WO-1": true}, // Bob can ONLY see WO-1 (not WO-2, not WO-3!)
	}}
	seed := []objstore.Edit{
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
			Changes: map[string]any{"summary": "Public Order", "status": "OPEN", "tailNumber": "B-1001", "priority": int64(1)}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-2"},
			Changes:  map[string]any{"summary": "Restricted Order", "status": "OPEN", "tailNumber": "B-1002", "priority": int64(2)},
			Markings: []string{"SECRET"}},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-3"},
			Changes: map[string]any{"summary": "Closed Order", "status": "DONE", "tailNumber": "B-1003", "priority": int64(3)}},
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, seed)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      store,
		Authz:      az,
		ObjectSets: &PGObjectSetStore{DB: pool},
	}

	alice := Caller{ID: "alice", Kind: "USER", Groups: []string{"ops"}, Markings: []string{"SECRET"}}
	bob := Caller{ID: "bob", Kind: "USER", Groups: []string{"analysts"}}
	eve := Caller{ID: "eve", Kind: "USER", Groups: []string{"guests"}}

	// 1. Alice creates a STATIC saved ObjectSet pinning [WO-1, WO-2, WO-3] and shares it with Bob (VIEWER).
	stat, err := svc.CreateSavedObjectSet(ctx, alice, CreateSavedObjectSetRequest{
		Name:             "Executive Watchlist",
		Kind:             SavedObjectSetKindStatic,
		StaticTargetType: "WorkOrder",
		StaticPKs:        []string{"WO-1", "WO-2", "WO-3"},
		Visibility:       SavedVisibilityShared,
		Shares: []SavedObjectSetShare{
			{PrincipalKind: SharePrincipalUser, PrincipalID: "bob", Role: ShareRoleViewer},
		},
	})
	if err != nil {
		t.Fatalf("create static saved set in PG: %v", err)
	}

	// Alice sees all 3 pinned rows.
	alicePage, err := svc.ObjectSetSearch(ctx, alice, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: stat.ID}},
	})
	if err != nil {
		t.Fatalf("alice search static set: %v", err)
	}
	if len(alicePage.Data) != 3 {
		t.Fatalf("expected Alice to see 3 pinned rows, got %d", len(alicePage.Data))
	}

	// Bob evaluates the EXACT SAME shared STATIC ObjectSet: must ONLY see WO-1 (trimmed by OpenFGA + Markings!).
	bobPage, err := svc.ObjectSetSearch(ctx, bob, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: stat.ID}},
	})
	if err != nil {
		t.Fatalf("bob search shared static set: %v", err)
	}
	if len(bobPage.Data) != 1 || bobPage.Data[0].PK != "WO-1" {
		t.Fatalf("SECURITY VIOLATION or mismatch: expected Bob to see only WO-1, got %+v", bobPage.Data)
	}

	// Eve (not shared) gets 404 when trying to evaluate via Ref!
	if _, err := svc.ObjectSetSearch(ctx, eve, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: stat.ID}},
	}); apperr.As(err).HTTPStatus != http.StatusNotFound {
		t.Fatalf("expected 404 for unauthorized caller Eve, got %v", err)
	}

	// 2. Composing a DYNAMIC ObjectSet referencing the shared STATIC set (Filter(Ref(sos_*))) with Aggregation!
	dyn, err := svc.CreateSavedObjectSet(ctx, alice, CreateSavedObjectSetRequest{
		Name:       "Open Subset of Watchlist",
		Kind:       SavedObjectSetKindDynamic,
		Visibility: SavedVisibilityOrg,
		ObjectSet: &objstore.ObjectSetDef{
			Filter: &objstore.FilterObjectSet{
				From:  objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: stat.ID}},
				Where: &objstore.Where{Eq: &objstore.Cmp{Field: "status", Value: "OPEN"}},
			},
		},
	})
	if err != nil {
		t.Fatalf("create nested dynamic saved set: %v", err)
	}

	// Alice aggregates: 2 OPEN rows (WO-1, WO-2).
	aliceAgg, err := svc.ObjectSetAggregate(ctx, alice, ObjectSetAggregateRequest{
		ObjectSet: objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: dyn.ID}},
		Metrics:   []objstore.Metric{{Op: "count", Name: "cnt"}},
	})
	if err != nil || len(aliceAgg.Groups) != 1 || aliceAgg.Groups[0].Metrics["cnt"] != int64(2) {
		t.Fatalf("alice aggregate nested saved set: %+v, err=%v", aliceAgg, err)
	}

	// Bob aggregates: only 1 OPEN row (WO-1), proving zero aggregation leakage!
	bobAgg, err := svc.ObjectSetAggregate(ctx, bob, ObjectSetAggregateRequest{
		ObjectSet: objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: dyn.ID}},
		Metrics:   []objstore.Metric{{Op: "count", Name: "cnt"}},
	})
	if err != nil || len(bobAgg.Groups) != 1 || bobAgg.Groups[0].Metrics["cnt"] != int64(1) {
		t.Fatalf("bob aggregate nested saved set: %+v, err=%v", bobAgg, err)
	}
}
