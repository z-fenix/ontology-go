//go:build integration

package oms

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationPortalWorkspaceStrictRLSMultiTenantIsolation(t *testing.T) {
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

	orgA := "portal_rls_org_a"
	orgB := "portal_rls_org_b"

	cleanup := func() {
		for _, org := range []string{orgA, orgB} {
			octx := tenant.WithOrg(ctx, org)
			_ = tenant.WithTx(octx, pool, func(tx pgx.Tx) error {
				_, _ = tx.Exec(octx, `DELETE FROM oms.portal_workspace WHERE org_id = $1`, org)
				_, _ = tx.Exec(octx, `DELETE FROM query.live_report_share WHERE org_id = $1`, org)
				_, _ = tx.Exec(octx, `DELETE FROM query.live_report WHERE org_id = $1`, org)
				return nil
			})
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	pStore := NewPortalStore(pool)
	store := NewStore(pool)

	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)

	// Seed one workspace with identical slug in orgA and orgB.
	wsA, err := pStore.CreateWorkspace(ctxA, PortalWorkspace{
		Slug:         "frontline-hub",
		DisplayName:  "Org A Frontline Hub",
		Icon:         "layout-grid",
		TargetGroups: []string{"ops"},
		PinnedReports: []PortalPinnedReport{
			{Ontology: "supply_chain", ReportID: "rpt_org_a_shared"},
			{Ontology: "supply_chain", ReportID: "rpt_org_a_private"},
		},
		ShowInbox: true,
		UpdatedBy: "alice-a",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace orgA: %v", err)
	}
	wsB, err := pStore.CreateWorkspace(ctxB, PortalWorkspace{
		Slug:         "frontline-hub",
		DisplayName:  "Org B Frontline Hub",
		Icon:         "layout-grid",
		TargetGroups: []string{"ops"},
		ShowInbox:    true,
		UpdatedBy:    "alice-b",
	})
	if err != nil {
		t.Fatalf("CreateWorkspace orgB (same slug allowed across tenants): %v", err)
	}

	// Seed live_report rows in orgA: one shared to group ops, one private to alice-a.
	if err := tenant.WithTx(ctxA, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctxA, `
INSERT INTO query.live_report (id, org_id, ontology, title, description, visibility, created_by)
VALUES ('rpt_org_a_shared', $1, 'supply_chain', 'Shared Ops Brief', 'Visible to ops', 'SHARED', 'alice-a'),
       ('rpt_org_a_private', $1, 'supply_chain', 'Private Exec Brief', 'Owner only', 'PRIVATE', 'alice-a')
ON CONFLICT (id) DO NOTHING`, orgA); err != nil {
			return err
		}
		_, err := tx.Exec(ctxA, `
INSERT INTO query.live_report_share (report_id, org_id, principal_kind, principal_id, role, granted_by)
VALUES ('rpt_org_a_shared', $1, 'GROUP', 'ops', 'VIEWER', 'alice-a')
ON CONFLICT DO NOTHING`, orgA)
		return err
	}); err != nil {
		t.Fatalf("seed live reports: %v", err)
	}

	// Verify strict PG 19 RLS isolation: orgA sees only wsA; orgB sees only wsB; orgB cannot delete wsA!
	listA, err := pStore.ListWorkspaces(ctxA)
	if err != nil || len(listA) != 1 || listA[0].ID != wsA.ID {
		t.Fatalf("orgA ListWorkspaces = %+v, err=%v (want only %s)", listA, err, wsA.ID)
	}
	listB, err := pStore.ListWorkspaces(ctxB)
	if err != nil || len(listB) != 1 || listB[0].ID != wsB.ID {
		t.Fatalf("orgB ListWorkspaces = %+v, err=%v (want only %s)", listB, err, wsB.ID)
	}
	if err := pStore.DeleteWorkspace(ctxB, wsA.ID); err == nil {
		t.Fatalf("expected orgB DeleteWorkspace(wsA.ID) to fail with not found under strict RLS")
	}

	// End-to-end HTTP GET /api/v1/portal/me for operator in orgA: sees rpt_org_a_shared, NOT rpt_org_a_private.
	h := NewHandler(nil, store, auth.HeaderAuthenticator{}, []string{"platform_admin"})
	h.SetPortalStore(pStore)
	routes := h.Routes()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/portal/me", nil)
	req.Header.Set("X-Actor", "bob-a")
	req.Header.Set("X-Org-Id", orgA)
	req.Header.Set("X-Actor-Groups", "ops")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/portal/me = %d %s", rec.Code, rec.Body.String())
	}
	var resp PortalMeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.OrgID != orgA || resp.DefaultMode != "portal" || resp.CanSwitchConsole {
		t.Fatalf("unexpected orgA portal response metadata: %+v", resp)
	}
	if len(resp.Workspaces) != 1 || resp.Workspaces[0].ID != wsA.ID {
		t.Fatalf("expected only orgA workspace, got %+v", resp.Workspaces)
	}
	if len(resp.Workspaces[0].PinnedReports) != 1 || resp.Workspaces[0].PinnedReports[0].ReportID != "rpt_org_a_shared" {
		t.Fatalf("expected only shared live report after RLS+ACL trimming, got %+v", resp.Workspaces[0].PinnedReports)
	}
	if strings.Contains(rec.Body.String(), "rpt_org_a_private") || strings.Contains(rec.Body.String(), "Org B") {
		t.Fatalf("private report or cross-tenant workspace leaked in response: %s", rec.Body.String())
	}
}
