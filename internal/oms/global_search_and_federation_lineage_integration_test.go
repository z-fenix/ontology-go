//go:build integration

package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationGlobalCatalogFifteenKindsCompassTrimmingAndFederationLineage(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect PG: %v", err)
	}
	t.Cleanup(pool.Close)

	t.Setenv("ONTO_STRICT_RLS", "true")
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		t.Fatalf("strict RLS unavailable: %v", err)
	}

	const org = "org_catalog_fed_lineage"
	cleanup := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM query.saved_object_set_acl WHERE org_id = $1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM query.saved_object_set WHERE org_id = $1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.project_resource WHERE org_id = $1`, org)
		for i := 0; i < 6; i++ {
			_, _ = pool.Exec(ctx, `DELETE FROM oms.project WHERE org_id = $1 AND id NOT IN (SELECT parent_id FROM oms.project WHERE org_id = $1 AND parent_id IS NOT NULL)`, org)
		}
		_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology_import_ref WHERE org_id = $1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.branch WHERE org_id = $1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology_version_file WHERE org_id = $1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology_version WHERE org_id = $1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.type_registry WHERE org_id = $1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.applied_migration WHERE org_id = $1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology WHERE org_id = $1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM iam.service_principal_grant WHERE org_id = $1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM iam."user" WHERE org_id = $1`, org)
		_, _ = pool.Exec(ctx, `DELETE FROM iam.organization WHERE id = $1`, org)
	}
	cleanup()
	t.Cleanup(cleanup)

	store := NewStore(pool)
	svc := NewService(store)
	svc.SetServicePrincipalChecker(func(_ context.Context, _ []string) ([]string, error) { return nil, nil })
	svc.SetServicePrincipalGrants(func(_ context.Context, _ string, _ []string) ([]string, error) { return nil, nil })
	hd := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	hd.SetCompassStore(NewCompassStore(pool))
	router := hd.Routes()

	// Seed tenant organization and an authorized service account for eventSubscriptions ES001 validation.
	_, err = pool.Exec(ctx, `
INSERT INTO iam.organization (id, name, display_name, status)
VALUES ($1, $1, 'Catalog Fed Lineage Org', 'ACTIVE')
ON CONFLICT (id) DO NOTHING`, org)
	if err != nil {
		t.Fatalf("seed org: %v", err)
	}
	_, err = pool.Exec(ctx, `
INSERT INTO iam."user" (id, org_id, username, display_name, email, kind, status, password_hash, clearance)
VALUES ('svc-cat-events', $1, 'svc-cat-events', 'Catalog Events Svc', 'svc@cat.local', 'SERVICE', 'ACTIVE', 'unused', 'CONFIDENTIAL')
ON CONFLICT (id) DO NOTHING`, org)
	if err != nil {
		t.Fatalf("seed service account: %v", err)
	}
	if err := tenant.WithTx(tenant.WithOrg(ctx, org), pool, func(tx pgx.Tx) error {
		_, e := tx.Exec(ctx, `
INSERT INTO iam.service_principal_grant (id, org_id, ontology, principal_id, description, granted_by)
VALUES ('spg-cat-1', $1, 'cat_consumer', 'svc-cat-events', 'catalog events', 'alice')
ON CONFLICT DO NOTHING`, org)
		return e
	}); err != nil {
		t.Fatalf("seed service principal grant: %v", err)
	}

	doJSON := func(method, path, actor, groups, markings string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(tenant.OrgHeader, org)
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		if markings != "" {
			req.Header.Set("X-Actor-Markings", markings)
		}
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr
	}

	// 1. Publish provider ontology (cat_provider) exporting CostCenter & TrackableAsset.
	provFiles := []SourceFile{
		{Path: "ontology.yaml", Content: `
ontology:
  apiName: cat_provider
  displayName: Catalog Provider
  exports:
    objectTypes: [CostCenter]
    interfaceTypes: [TrackableAsset]
`},
		{Path: "iface.yaml", Content: `
interfaceType:
  apiName: TrackableAsset
  displayName: Trackable Asset
  properties:
    assetCode: { type: string, required: true }
`},
		{Path: "cost_center.yaml", Content: `
objectType:
  apiName: CostCenter
  displayName: Cost Center
  primaryKey: centerId
  titleProperty: name
  properties:
    centerId: { type: string, required: true }
    name: { type: string, required: true }
`},
	}
	rr := doJSON(http.MethodPost, "/api/v1/ontologies/cat_provider/versions", "alice", "sys_admin", "", map[string]any{
		"files": provFiles,
	})
	if rr.Code != http.StatusCreated && rr.Code != http.StatusOK {
		t.Fatalf("publish cat_provider: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if rrAct := doJSON(http.MethodPost, "/api/v1/ontologies/cat_provider/versions/1/activate", "alice", "sys_admin", "", nil); rrAct.Code != http.StatusOK {
		t.Fatalf("activate cat_provider: status=%d body=%s", rrAct.Code, rrAct.Body.String())
	}

	// 2. Publish consumer ontology (cat_consumer) with SkillType, Automation, EventSubscription, and Federation 2.0 imports.
	consFiles := []SourceFile{
		{Path: "ontology.yaml", Content: `
ontology:
  apiName: cat_consumer
  displayName: Catalog Consumer
  imports:
    - alias: prov
      ontology: cat_provider
      minVersion: 1
`},
		{Path: "fleet.yaml", Content: `
objectType:
  apiName: FleetUnit
  displayName: Fleet Unit
  primaryKey: unitId
  titleProperty: unitId
  implements: [prov.TrackableAsset]
  properties:
    unitId: { type: string, required: true }
    assetCode: { type: string, required: true }
    status: { type: string, required: true }
    centerId: { type: string, required: true }
    centerName:
      type: string
      derived:
        select:
          link: costCenter
          property: name
`},
		{Path: "links.yaml", Content: `
linkTypes:
  - apiName: fleetCostCenter
    targetOntology: cat_provider
    from: { objectType: FleetUnit, apiName: costCenter, cardinality: ONE }
    to: { objectType: CostCenter, apiName: fleetUnits, cardinality: MANY }
    foreignKey: { on: FleetUnit, property: centerId }
`},
		{Path: "webhooks.yaml", Content: `
webhooks:
  - name: fleetHook
    url: https://hooks.internal.example/fleet
    method: POST
`},
		{Path: "action.yaml", Content: `
actionType:
  apiName: markUnitReady
  displayName: Mark Unit Ready
  description: Mark fleet unit status as READY
  ai: { exposeToAgents: true }
  parameters:
    unit: { type: objectRef<FleetUnit>, required: true }
  rules:
    - modifyObject:
        object: "{{unit}}"
        set: { status: "READY" }
`},
		{Path: "skill.yaml", Content: `
skillType:
  apiName: fleetReadySop
  displayName: Fleet Readiness SOP
  description: Standard SOP for fleet readiness checks
  actionTypes: [markUnitReady]
  steps:
    - id: mark
      title: Mark Ready
      instruction: Mark fleet unit ready.
      actionType: markUnitReady
`},
		{Path: "automation.yaml", Content: `
automationType:
  apiName: autoMarkReady
  displayName: Auto Mark Fleet Ready
  trigger:
    event:
      objectType: FleetUnit
      on: CREATE
  action:
    type: markUnitReady
    parameters:
      unit: "{{object.pk}}"
`},
		{Path: "eventsub.yaml", Content: `
eventSubscription:
  apiName: fleetReadyEvents
  displayName: Fleet Ready Event Stream
  objectType: FleetUnit
  principalId: svc-cat-events
  events: [ADDED, MODIFIED]
  target:
    webhook: fleetHook
`},
	}
	rr = doJSON(http.MethodPost, "/api/v1/ontologies/cat_consumer/versions", "alice", "sys_admin", "", map[string]any{
		"files": consFiles,
	})
	if rr.Code != http.StatusCreated && rr.Code != http.StatusOK {
		t.Fatalf("publish cat_consumer: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if rrAct := doJSON(http.MethodPost, "/api/v1/ontologies/cat_consumer/versions/1/activate", "alice", "sys_admin", "", nil); rrAct.Code != http.StatusOK {
		t.Fatalf("activate cat_consumer: status=%d body=%s", rrAct.Code, rrAct.Body.String())
	}

	// 3. Seed Saved ObjectSets (one ORG, one PRIVATE owned by alice) under strict tenant RLS.
	orgCtx := tenant.WithOrg(ctx, org)
	if err := tenant.WithTx(orgCtx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO query.saved_object_set (id, org_id, ontology, name, description, kind, result_kind, result_type, visibility, created_by)
VALUES
  ('sos_org_fleet', $1, 'cat_consumer', 'Org Active Fleet', 'Visible to org', 'DYNAMIC', 'OBJECT_TYPE', 'FleetUnit', 'ORG', 'alice'),
  ('sos_priv_alice', $1, 'cat_consumer', 'Alice Private Fleet', 'Private set', 'DYNAMIC', 'OBJECT_TYPE', 'FleetUnit', 'PRIVATE', 'alice')`, org)
		return err
	}); err != nil {
		t.Fatalf("seed saved_object_set: %v", err)
	}

	// 4. Query /api/v1/search/catalog as bob (non-owner) -> sees SKILL_TYPE, AUTOMATION, EVENT_SUBSCRIPTION, ORG SAVED_OBJECT_SET, NOT alice's PRIVATE set.
	rr = doJSON(http.MethodGet, "/api/v1/search/catalog?limit=100", "bob", "engineers", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("catalog search bob: status=%d body=%s", rr.Code, rr.Body.String())
	}
	var catResp struct {
		Items []CatalogSearchItem `json:"items"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &catResp); err != nil {
		t.Fatalf("unmarshal catalog: %v", err)
	}
	seenIDs := map[string]bool{}
	seenKinds := map[string]bool{}
	for _, it := range catResp.Items {
		seenIDs[it.ID] = true
		seenKinds[it.Kind] = true
	}
	for _, wantKind := range []string{"OBJECT_TYPE", "ACTION_TYPE", "SKILL_TYPE", "AUTOMATION", "EVENT_SUBSCRIPTION", "SAVED_OBJECT_SET"} {
		if !seenKinds[wantKind] {
			t.Errorf("expected catalog kind %q for bob, got kinds=%v", wantKind, seenKinds)
		}
	}
	if !seenIDs["SAVED_OBJECT_SET:sos_org_fleet"] {
		t.Errorf("expected bob to see ORG saved object set, got %v", seenIDs)
	}
	if seenIDs["SAVED_OBJECT_SET:sos_priv_alice"] {
		t.Errorf("expected bob NOT to see alice's PRIVATE saved object set")
	}

	// 5. Mount cat_consumer inside a restricted Compass folder requiring marking ITAR.
	rrProj := doJSON(http.MethodPost, "/api/v1/projects", "alice", "sys_admin", "ITAR", map[string]any{
		"slug":        "restricted-fleet",
		"displayName": "Restricted Fleet Folder",
		"markings":    []string{"ITAR"},
	})
	if rrProj.Code != http.StatusOK && rrProj.Code != http.StatusCreated {
		t.Fatalf("create compass folder: status=%d body=%s", rrProj.Code, rrProj.Body.String())
	}
	var proj struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rrProj.Body.Bytes(), &proj)
	rrMount := doJSON(http.MethodPost, "/api/v1/projects/"+proj.ID+"/resources", "alice", "sys_admin", "ITAR", map[string]any{
		"resourceKind": "ONTOLOGY",
		"ontology":     "cat_consumer",
		"resourceId":   "cat_consumer",
	})
	if rrMount.Code != http.StatusOK && rrMount.Code != http.StatusCreated {
		t.Fatalf("mount ontology: status=%d body=%s", rrMount.Code, rrMount.Body.String())
	}

	// bob WITHOUT ITAR marking must not see cat_consumer assets or saved object sets in catalog search.
	rrBobTrim := doJSON(http.MethodGet, "/api/v1/search/catalog?q=fleet&limit=100", "bob", "engineers", "", nil)
	if rrBobTrim.Code != http.StatusOK {
		t.Fatalf("catalog trimmed bob: status=%d", rrBobTrim.Code)
	}
	var bobTrimResp struct {
		Items []CatalogSearchItem `json:"items"`
	}
	_ = json.Unmarshal(rrBobTrim.Body.Bytes(), &bobTrimResp)
	for _, it := range bobTrimResp.Items {
		if it.Ontology == "cat_consumer" {
			t.Errorf("Compass CBAC leak: bob without ITAR saw %+v", it)
		}
	}

	// alice WITH ITAR marking sees cat_consumer assets and the folder.
	rrAliceOK := doJSON(http.MethodGet, "/api/v1/search/catalog?q=fleet&limit=100", "alice", "sys_admin", "ITAR", nil)
	var aliceResp struct {
		Items []CatalogSearchItem `json:"items"`
	}
	_ = json.Unmarshal(rrAliceOK.Body.Bytes(), &aliceResp)
	foundConsumer := false
	for _, it := range aliceResp.Items {
		if it.Ontology == "cat_consumer" && it.Kind == "SKILL_TYPE" {
			foundConsumer = true
		}
	}
	if !foundConsumer {
		t.Fatalf("expected alice with ITAR to see cat_consumer SKILL_TYPE, got %+v", aliceResp.Items)
	}

	// 6. Verify provider full 7-layer lineage & POST /diff/impact captures downstream cross-ontology Federation 2.0 consumers.
	rrLin := doJSON(http.MethodGet, "/api/v1/ontologies/cat_provider/lineage?scope=full", "alice", "sys_admin", "ITAR", nil)
	if rrLin.Code != http.StatusOK {
		t.Fatalf("provider full lineage: status=%d body=%s", rrLin.Code, rrLin.Body.String())
	}
	var linResp LineageResponse
	if err := json.Unmarshal(rrLin.Body.Bytes(), &linResp); err != nil {
		t.Fatalf("unmarshal lineage: %v", err)
	}
	hasRel := func(rel string) bool {
		for _, e := range linResp.Edges {
			if e.Relation == rel {
				return true
			}
		}
		return false
	}
	for _, wantRel := range []string{"FEDERATED_REVERSE_LINK", "FEDERATED_DERIVED_CONSUMER", "FEDERATED_INTERFACE_CONSUMER"} {
		if !hasRel(wantRel) {
			t.Errorf("expected provider full lineage to contain %q edge, got edges=%+v", wantRel, linResp.Edges)
		}
	}

	// Focus impact analysis on CostCenter.name -> must reach cat_consumer.FleetUnit.centerName!
	rrImp := doJSON(http.MethodPost, "/api/v1/ontologies/cat_provider/diff/impact", "alice", "sys_admin", "ITAR", map[string]any{
		"node":  "prop:CostCenter.name",
		"scope": "full",
	})
	if rrImp.Code != http.StatusOK {
		t.Fatalf("provider diff/impact: status=%d body=%s", rrImp.Code, rrImp.Body.String())
	}
	var impRep spec.ImpactReport
	if err := json.Unmarshal(rrImp.Body.Bytes(), &impRep); err != nil {
		t.Fatalf("unmarshal impact: %v", err)
	}
	foundDerivedImpact := false
	for _, it := range impRep.Impacted {
		if it.Node.ID == "prop:cat_consumer.FleetUnit.centerName" {
			foundDerivedImpact = true
		}
	}
	if !foundDerivedImpact {
		t.Errorf("expected CostCenter.name impact to reach prop:cat_consumer.FleetUnit.centerName, got %+v", impRep.Impacted)
	}
}
