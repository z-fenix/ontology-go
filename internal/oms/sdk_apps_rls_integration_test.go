//go:build integration

package oms

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

func TestSDKApplicationAIMediaScopeStrictRLS(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ONTO_TEST_DSN"))
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		t.Fatalf("CheckStrictRLS: %v", err)
	}

	orgA := "sdk_ai_media_rls_org_a"
	orgB := "sdk_ai_media_rls_org_b"
	cleanup := func() {
		for _, org := range []string{orgA, orgB} {
			octx := tenant.WithOrg(ctx, org)
			_ = tenant.WithTx(octx, pool, func(tx pgx.Tx) error {
				_, _ = tx.Exec(octx, `DELETE FROM oms.sdk_application_release WHERE org_id = $1`, org)
				_, _ = tx.Exec(octx, `DELETE FROM oms.sdk_application WHERE org_id = $1`, org)
				return nil
			})
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	store := NewStore(pool)
	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)

	created, err := store.CreateSDKApplication(ctxA, SDKApplication{
		Ontology:         "mro",
		APIName:          "ai-copilot-app",
		DisplayName:      "AI Copilot App",
		ObjectTypes:      []string{"WorkOrder"},
		AgentTypes:       []string{"mroCopilot"},
		IncludeMediaSets: true,
		LatestSDKVersion: "1.0.0",
		CreatedBy:        "alice-a",
		UpdatedBy:        "alice-a",
	})
	if err != nil {
		t.Fatalf("CreateSDKApplication(orgA): %v", err)
	}
	if len(created.AgentTypes) != 1 || created.AgentTypes[0] != "mroCopilot" || !created.IncludeMediaSets {
		t.Fatalf("expected persisted agent_types & include_media_sets, got %+v", created)
	}

	// Update toggles include_media_sets off and clears agent_types cleanly.
	updated, err := store.UpdateSDKApplication(ctxA, SDKApplication{
		ID:               created.ID,
		Ontology:         "mro",
		APIName:          "ai-copilot-app",
		DisplayName:      "AI Copilot App Updated",
		ObjectTypes:      []string{"WorkOrder"},
		AgentTypes:       []string{},
		IncludeMediaSets: false,
		LatestSDKVersion: "1.0.1",
		UpdatedBy:        "alice-a",
	})
	if err != nil {
		t.Fatalf("UpdateSDKApplication(orgA): %v", err)
	}
	if len(updated.AgentTypes) != 0 || updated.IncludeMediaSets {
		t.Fatalf("expected cleared agent_types & include_media_sets=false, got %+v", updated)
	}

	// Re-enable to test strict PG 19 RLS isolation across orgA and orgB.
	if _, err := store.UpdateSDKApplication(ctxA, SDKApplication{
		ID:               created.ID,
		Ontology:         "mro",
		APIName:          "ai-copilot-app",
		DisplayName:      "AI Copilot App",
		ObjectTypes:      []string{"WorkOrder"},
		AgentTypes:       []string{"mroCopilot"},
		IncludeMediaSets: true,
		LatestSDKVersion: "1.1.0",
		UpdatedBy:        "alice-a",
	}); err != nil {
		t.Fatalf("UpdateSDKApplication(re-enable): %v", err)
	}

	// Store-level cross-tenant isolation: orgB must see zero rows and 404 on direct lookup.
	if listB, err := store.ListSDKApplications(ctxB, "mro"); err != nil || len(listB) != 0 {
		t.Fatalf("orgB leaked sdk_application rows: %+v err=%v", listB, err)
	}
	if _, err := store.GetSDKApplication(ctxB, "mro", created.ID); apperr.As(err).HTTPStatus != http.StatusNotFound {
		t.Fatalf("orgB expected 404 on GetSDKApplication, got %v", err)
	}

	// Direct PostgreSQL 19 engine-level FORCE ROW LEVEL SECURITY verification under non-superuser onto_tenant_rls.
	txA, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := txA.Exec(ctx, `SET LOCAL ROLE onto_tenant_rls`); err != nil {
		_ = txA.Rollback(ctx)
		t.Fatalf("SET LOCAL ROLE onto_tenant_rls: %v", err)
	}
	if err := tenant.ApplyTx(ctxA, txA); err != nil {
		_ = txA.Rollback(ctx)
		t.Fatal(err)
	}
	var gotAgents []string
	var gotMedia bool
	if err := txA.QueryRow(ctx, `SELECT agent_types, include_media_sets FROM oms.sdk_application WHERE id = $1`, created.ID).Scan(&gotAgents, &gotMedia); err != nil {
		_ = txA.Rollback(ctx)
		t.Fatalf("onto_tenant_rls(orgA) SELECT failed: %v", err)
	}
	_ = txA.Rollback(ctx)
	if len(gotAgents) != 1 || gotAgents[0] != "mroCopilot" || !gotMedia {
		t.Fatalf("onto_tenant_rls(orgA) unexpected values: agents=%v media=%v", gotAgents, gotMedia)
	}

	txB, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := txB.Exec(ctx, `SET LOCAL ROLE onto_tenant_rls`); err != nil {
		_ = txB.Rollback(ctx)
		t.Fatalf("SET LOCAL ROLE onto_tenant_rls: %v", err)
	}
	if err := tenant.ApplyTx(ctxB, txB); err != nil {
		_ = txB.Rollback(ctx)
		t.Fatal(err)
	}
	var cntB int
	if err := txB.QueryRow(ctx, `SELECT count(*) FROM oms.sdk_application WHERE id = $1`, created.ID).Scan(&cntB); err != nil {
		_ = txB.Rollback(ctx)
		t.Fatalf("onto_tenant_rls(orgB) SELECT failed: %v", err)
	}
	_ = txB.Rollback(ctx)
	if cntB != 0 {
		t.Fatalf("STRICT RLS VIOLATION: onto_tenant_rls(orgB) saw %d row(s) of orgA's sdk_application", cntB)
	}
}
