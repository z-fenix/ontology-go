//go:build integration

package query

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type mutableOntProvider struct {
	ont *spec.CompiledOntology
}

func (m *mutableOntProvider) Active(_ context.Context) (*spec.CompiledOntology, error) {
	return m.ont, nil
}

func (m *mutableOntProvider) Get(_ context.Context, _ int64) (*spec.CompiledOntology, error) {
	return m.ont, nil
}

func (m *mutableOntProvider) Subscribe() <-chan int64 { return nil }

func TestIntegrationWorkshopSavedViewsStrictRLSZeroCacheAndSchemaEvolution(t *testing.T) {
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

	ontV1 := &spec.CompiledOntology{
		APIName: "mro_sv_test",
		Version: 1,
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {
				APIName:       "WorkOrder",
				PrimaryKey:    "id",
				PropertyOrder: []string{"id", "status", "legacyRegion"},
				Properties: map[string]*spec.Property{
					"id":           {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
					"status":       {APIName: "status", Type: spec.TypeRef{Base: spec.TString}},
					"legacyRegion": {APIName: "legacyRegion", Type: spec.TypeRef{Base: spec.TString}},
				},
			},
		},
		WorkshopApps: map[string]*spec.WorkshopApp{
			"dispatchHub": {
				APIName: "dispatchHub",
				Access: &spec.WorkshopAccessPolicy{
					AllowedGroups: []string{"ops"},
				},
				Variables: []spec.WorkshopVariable{
					{Name: "orders", Kind: "objectSet", ObjectType: "WorkOrder"},
				},
			},
		},
	}

	prov := &mutableOntProvider{ont: ontV1}
	svc := &Service{
		Ontologies: prov,
		ObjectSets: &PGObjectSetStore{DB: pool},
	}

	orgACtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_sv_a"), true)
	orgBCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_sv_b"), true)
	alice := Caller{ID: "alice", OrgID: "org_sv_a", Groups: []string{"ops"}}
	bobOps := Caller{ID: "bob", OrgID: "org_sv_a", Groups: []string{"ops"}}
	charlieNoOps := Caller{ID: "charlie", OrgID: "org_sv_a", Groups: []string{"guest"}}
	otherOrgAlice := Caller{ID: "alice", OrgID: "org_sv_b", Groups: []string{"ops"}}

	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM query.workshop_saved_view WHERE ontology = 'mro_sv_test'`)
	})

	// 1. Zero-cache security gate: attempting to store cached rows or static PKs MUST fail with 400 SAVED_VIEW_FORBIDDEN_ROW_CACHE.
	_, err = svc.CreateWorkshopSavedView(orgACtx, alice, CreateWorkshopSavedViewRequest{
		AppName: "dispatchHub",
		PageID:  "board",
		Name:    "Illegal Row Cache",
		State:   json.RawMessage(`{"filters":{"orders":{"status":"OPEN"}},"rows":[{"pk":"WO-1"}]}`),
	})
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusBadRequest || ae.Code != "SAVED_VIEW_FORBIDDEN_ROW_CACHE" {
		t.Fatalf("expected 400 SAVED_VIEW_FORBIDDEN_ROW_CACHE, got %v", err)
	}

	// 2. Create a valid zero-cache shared saved view marked isDefault=true.
	v1, err := svc.CreateWorkshopSavedView(orgACtx, alice, CreateWorkshopSavedViewRequest{
		AppName:    "dispatchHub",
		PageID:     "board",
		Name:       "High Priority Open Orders",
		Visibility: SavedVisibilityShared,
		IsDefault:  true,
		State: json.RawMessage(`{
			"filters": {"orders": {"status": "OPEN", "legacyRegion": "CN-EAST"}},
			"scalarVariables": {"slaMode": "strict"}
		}`),
		Shares: []WorkshopSavedViewShare{
			{GranteeKind: SharePrincipalGroup, GranteeID: "ops", Role: ShareRoleViewer},
			{GranteeKind: SharePrincipalUser, GranteeID: "charlie", Role: ShareRoleViewer},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkshopSavedView: %v", err)
	}
	if v1.OntologyVersion != 1 || !v1.IsDefault {
		t.Fatalf("unexpected saved view v1: %+v", v1)
	}

	// 3. Cross-tenant PG 19 strict-RLS isolation: org_sv_b MUST NOT see org_sv_a's saved view!
	if _, err := svc.GetWorkshopSavedView(orgBCtx, otherOrgAlice, v1.ID); !errors.As(err, &ae) || ae.HTTPStatus != http.StatusNotFound {
		t.Fatalf("expected 404 cross-tenant RLS isolation for org_sv_b, got %v", err)
	}

	// 4. Viewer-scoped WorkshopAccessPolicy: charlie has direct share ACL, yet lacks "ops" group -> MUST receive 403 APP_ACCESS_DENIED!
	if _, err := svc.GetWorkshopSavedView(orgACtx, charlieNoOps, v1.ID); !errors.As(err, &ae) || ae.HTTPStatus != http.StatusForbidden || ae.Code != "APP_ACCESS_DENIED" {
		t.Fatalf("expected 403 APP_ACCESS_DENIED for charlie lacking ops group, got %v", err)
	}

	// 5. Authorized viewer bobOps reads the shared view cleanly.
	gotBob, err := svc.GetWorkshopSavedView(orgACtx, bobOps, v1.ID)
	if err != nil || gotBob.MyRole != ShareRoleViewer || gotBob.State.Filters["orders"]["legacyRegion"] != "CN-EAST" {
		t.Fatalf("bobOps get saved view: %+v, err=%v", gotBob, err)
	}

	// 6. Ontology evolves to v2 dropping WorkOrder.legacyRegion -> GetWorkshopSavedView MUST NOT fail;
	//    it strips legacyRegion non-blockingly and reports staleProperties=["orders.legacyRegion"] & schemaOutdated=true.
	prov.ont = &spec.CompiledOntology{
		APIName: "mro_sv_test",
		Version: 2,
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {
				APIName:       "WorkOrder",
				PrimaryKey:    "id",
				PropertyOrder: []string{"id", "status"},
				Properties: map[string]*spec.Property{
					"id":     {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
					"status": {APIName: "status", Type: spec.TypeRef{Base: spec.TString}},
				},
			},
		},
		WorkshopApps: ontV1.WorkshopApps,
	}

	sanitized, err := svc.GetWorkshopSavedView(orgACtx, bobOps, v1.ID)
	if err != nil {
		t.Fatalf("GetWorkshopSavedView after schema evolution failed: %v", err)
	}
	if !sanitized.SchemaOutdated || !slices.Equal(sanitized.StaleProperties, []string{"orders.legacyRegion"}) {
		t.Fatalf("expected schemaOutdated=true & staleProperties=[orders.legacyRegion], got %+v", sanitized)
	}
	if _, stillThere := sanitized.State.Filters["orders"]["legacyRegion"]; stillThere {
		t.Fatalf("expected removed property legacyRegion to be stripped from sanitized state: %+v", sanitized.State)
	}
	if sanitized.State.Filters["orders"]["status"] != "OPEN" {
		t.Fatalf("expected valid property status=OPEN to be preserved: %+v", sanitized.State)
	}

	// 7. One-click refresh update by owner bumps ontologyVersion to v2 and clears staleProperties.
	refreshedBytes, _ := json.Marshal(sanitized.State)
	refreshedRaw := json.RawMessage(refreshedBytes)
	updated, err := svc.UpdateWorkshopSavedView(orgACtx, alice, v1.ID, UpdateWorkshopSavedViewRequest{
		State: &refreshedRaw,
	})
	if err != nil || updated.OntologyVersion != 2 || len(updated.StaleProperties) != 0 || updated.SchemaOutdated {
		t.Fatalf("expected clean refreshed view at v2, got %+v (err=%v)", updated, err)
	}
}
