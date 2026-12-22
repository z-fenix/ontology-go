package query

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type quiverTestOntSource struct{ ont *spec.CompiledOntology }

func (s quiverTestOntSource) Active(context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}
func (s quiverTestOntSource) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestQuiverBoardCRUDSharingAndACL(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "default")
	svc := &Service{
		Ontologies: quiverTestOntSource{ont: &spec.CompiledOntology{APIName: "supply_chain", Version: 1}},
		ObjectSets: NewMemObjectSetStore(),
	}

	alice := Caller{ID: "alice", OrgID: "default", Groups: []string{"ops_team"}}
	bob := Caller{ID: "bob", OrgID: "default", Groups: []string{"ops_team"}}
	carol := Caller{ID: "carol", OrgID: "default", Groups: []string{"finance"}}

	// 1. Alice creates a PRIVATE board.
	board, err := svc.CreateQuiverBoard(ctx, alice, CreateQuiverBoardRequest{
		Name:        "East China Delay Analysis",
		Description: "Shipment bottlenecks",
		Visibility:  SavedVisibilityPrivate,
		Cards:       []map[string]any{{"id": "c1", "kind": "base", "objectType": "Shipment"}},
	})
	if err != nil {
		t.Fatalf("CreateQuiverBoard: %v", err)
	}
	if board.ID == "" || board.MyRole != ShareRoleOwner {
		t.Fatalf("unexpected board: %+v", board)
	}

	// Bob & Carol cannot see a PRIVATE board.
	if _, err := svc.GetQuiverBoard(ctx, bob, board.ID); apperr.As(err).HTTPStatus != http.StatusNotFound {
		t.Fatalf("expected 404 for bob on private board, got %v", err)
	}

	// 2. Alice shares with ops_team as VIEWER and carol as EDITOR.
	if _, err := svc.ReplaceQuiverBoardShares(ctx, alice, board.ID, []QuiverBoardShare{
		{PrincipalKind: SharePrincipalGroup, PrincipalID: "ops_team", Role: ShareRoleViewer},
		{PrincipalKind: SharePrincipalUser, PrincipalID: "carol", Role: ShareRoleEditor},
	}, SavedVisibilityShared); err != nil {
		t.Fatalf("ReplaceQuiverBoardShares: %v", err)
	}

	// Bob can read (VIEWER) but cannot edit (403).
	gotBob, err := svc.GetQuiverBoard(ctx, bob, board.ID)
	if err != nil || gotBob.MyRole != ShareRoleViewer {
		t.Fatalf("expected VIEWER for bob, got err=%v board=%+v", err, gotBob)
	}
	newTitle := "Hijacked Title"
	if _, err := svc.UpdateQuiverBoard(ctx, bob, board.ID, UpdateQuiverBoardRequest{Name: &newTitle}); apperr.As(err).HTTPStatus != http.StatusForbidden {
		t.Fatalf("expected 403 for VIEWER update, got %v", err)
	}

	// Carol (EDITOR) can update cards/title, but cannot change visibility or delete.
	updatedTitle := "East China Delay & Reroute Analysis"
	gotCarol, err := svc.UpdateQuiverBoard(ctx, carol, board.ID, UpdateQuiverBoardRequest{Name: &updatedTitle})
	if err != nil || gotCarol.Name != updatedTitle {
		t.Fatalf("expected EDITOR carol update to succeed, got err=%v board=%+v", err, gotCarol)
	}
	if err := svc.DeleteQuiverBoard(ctx, carol, board.ID); apperr.As(err).HTTPStatus != http.StatusForbidden {
		t.Fatalf("expected 403 for EDITOR delete, got %v", err)
	}

	// 3. Alice (OWNER) deletes cleanly.
	if err := svc.DeleteQuiverBoard(ctx, alice, board.ID); err != nil {
		t.Fatalf("DeleteQuiverBoard: %v", err)
	}
	if list, err := svc.ListQuiverBoards(ctx, alice, QuiverBoardFilter{}); err != nil || len(list) != 0 {
		t.Fatalf("expected empty list after delete, got err=%v len=%d", err, len(list))
	}
}

func TestPGQuiverBoardIntegrationAndTenantRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	svc := &Service{
		Ontologies: quiverTestOntSource{ont: &spec.CompiledOntology{APIName: "supply_chain", Version: 1}},
		ObjectSets: &PGObjectSetStore{DB: pool},
	}

	alice := Caller{ID: "alice", OrgID: "default", Groups: []string{"ops_team"}}
	orgBUser := Caller{ID: "dave", OrgID: "org_other", Groups: []string{"ops_team"}}

	b, err := svc.CreateQuiverBoard(tenant.WithOrg(ctx, "default"), alice, CreateQuiverBoardRequest{
		Name:       "PG Persisted Board",
		Visibility: SavedVisibilityOrg,
		Cards:      []map[string]any{{"id": "c1", "kind": "aggregate", "groupBy": "status"}},
	})
	if err != nil {
		t.Fatalf("PG CreateQuiverBoard: %v", err)
	}
	t.Cleanup(func() {
		_ = svc.DeleteQuiverBoard(tenant.WithOrg(ctx, "default"), alice, b.ID)
	})

	// Same org sees it.
	got, err := svc.GetQuiverBoard(tenant.WithOrg(ctx, "default"), Caller{ID: "viewer_u", OrgID: "default"}, b.ID)
	if err != nil || got.Name != "PG Persisted Board" || got.MyRole != ShareRoleViewer {
		t.Fatalf("PG GetQuiverBoard same org failed: err=%v got=%+v", err, got)
	}

	// Cross-tenant isolation via PG 19 RLS: org_other cannot see default's ORG-wide board!
	if _, err := svc.GetQuiverBoard(tenant.WithOrg(ctx, "org_other"), orgBUser, b.ID); apperr.As(err).HTTPStatus != http.StatusNotFound {
		t.Fatalf("expected RLS 404 across tenants, got %v", err)
	}
}
