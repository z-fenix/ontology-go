//go:build integration

package oms

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationCrossOntologyFederationRLSAndProposalGate(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	ctxDefault := tenant.WithStrictRLS(tenant.WithOrg(ctx, tenant.DefaultOrgID), true)
	_, _ = pool.Exec(ctxDefault, `TRUNCATE oms.ontology_import_ref, oms.branch_protection, oms.change_proposal, oms.proposal_review, oms.proposal_comment CASCADE`)

	// Ensure a second tenant org exists to verify strict same-org isolation (FD001 + RLS).
	_, _ = pool.Exec(ctxDefault, `INSERT INTO iam.organization (id, name, status) VALUES ('org_isolated', 'Isolated Org', 'ACTIVE') ON CONFLICT (id) DO NOTHING`)
	ctxOrgB := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_isolated"), true)

	coreOntYAML := `ontology:
  apiName: fed_core
  displayName: Federated Core
  exports:
    valueTypes: [CostCenterCode]
    sharedProperties: [orgUnitCode]
    interfaceTypes: [CostBearing]
    objectTypes: [CostCenter]
`
	coreVTYAML := `valueTypes:
  - apiName: CostCenterCode
    baseType: string
    constraints:
      regex: "^CC-[0-9]{4}$"
`
	coreSPYAML := `sharedProperties:
  - apiName: orgUnitCode
    type: string
`
	coreIfaceYAML := `interfaceTypes:
  - apiName: CostBearing
    properties:
      costCenterId: { type: string, required: true }
`
	coreObjYAML := `objectTypes:
  - apiName: CostCenter
    displayName: Cost Center
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
`

	if _, err := svc.Publish(ctxDefault, PublishInput{
		Ontology:  "fed_core",
		GitCommit: "core-v1",
		Actor:     "alice",
		Files: []SourceFile{
			{Path: "ontology.yaml", Content: coreOntYAML},
			{Path: "value-types.yaml", Content: coreVTYAML},
			{Path: "shared-properties.yaml", Content: coreSPYAML},
			{Path: "interfaces.yaml", Content: coreIfaceYAML},
			{Path: "objects.yaml", Content: coreObjYAML},
		},
	}); err != nil {
		t.Fatalf("publish fed_core: %v", err)
	}

	opsOntYAML := `ontology:
  apiName: fed_ops
  displayName: Federated Ops
  imports:
    - alias: core
      ontology: fed_core
      minVersion: 1
`
	opsObjYAML := `objectTypes:
  - apiName: Warehouse
    displayName: Warehouse
    primaryKey: id
    titleProperty: name
    implements: [core.CostBearing]
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      costCenterId: { type: string, required: true, valueType: core.CostCenterCode }
      unitCode: { sharedProperty: core.orgUnitCode }
      costCenterName:
        type: string
        derived:
          select: { link: costCenter, property: name }
`
	opsLinkYAML := `linkTypes:
  - apiName: warehouseCostCenter
    targetOntology: core
    from: { objectType: Warehouse, apiName: costCenter, cardinality: ONE }
    to: { objectType: CostCenter, apiName: warehouses, cardinality: MANY }
    foreignKey: { on: from, property: costCenterId }
`

	// 1. Cross-tenant import MUST fail with FD001 because fed_core belongs to default org, not org_isolated.
	if _, err := svc.Publish(ctxOrgB, PublishInput{
		Ontology:  "fed_ops",
		GitCommit: "ops-orgb",
		Actor:     "bob",
		Files: []SourceFile{
			{Path: "ontology.yaml", Content: opsOntYAML},
			{Path: "objects.yaml", Content: opsObjYAML},
			{Path: "links.yaml", Content: opsLinkYAML},
		},
	}); err == nil {
		t.Fatalf("expected cross-org import to fail with FD001, got nil")
	} else {
		ae := apperr.As(err)
		det, _ := json.Marshal(ae.Details)
		if ae.Code != "VALIDATION_FAILED" || !strings.Contains(string(det), "FD001") {
			t.Fatalf("expected VALIDATION_FAILED with FD001 details, got code=%s err=%v details=%s", ae.Code, err, det)
		}
	}

	// 2. Same-tenant import succeeds and persists oms.ontology_import_ref.
	if _, err := svc.Publish(ctxDefault, PublishInput{
		Ontology:  "fed_ops",
		GitCommit: "ops-v1",
		Actor:     "alice",
		Files: []SourceFile{
			{Path: "ontology.yaml", Content: opsOntYAML},
			{Path: "objects.yaml", Content: opsObjYAML},
			{Path: "links.yaml", Content: opsLinkYAML},
		},
	}); err != nil {
		t.Fatalf("publish fed_ops: %v", err)
	}

	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	doReq := func(method, path, actor, groups, org string, body any) *http.Response {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		if org != "" {
			req.Header.Set(tenant.OrgHeader, org)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	// 3. GET /api/v1/ontologies/fed_core/federation reports fed_ops as downstream consumer; org_isolated sees nothing.
	resp := doReq(http.MethodGet, "/api/v1/ontologies/fed_core/federation", "alice", "sys_admin", tenant.DefaultOrgID, nil)
	var fedResp FederationDependenciesResponse
	_ = json.NewDecoder(resp.Body).Decode(&fedResp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(fedResp.DownstreamConsumers) != 1 || fedResp.DownstreamConsumers[0].ConsumerOntology != "fed_ops" {
		t.Fatalf("unexpected federation dependencies response (%d): %+v", resp.StatusCode, fedResp)
	}
	assets := fedResp.DownstreamConsumers[0].ReferencedAssets
	if len(assets.ReverseLinks) != 1 || assets.ReverseLinks[0].ReverseNavName != "warehouses" || assets.ReverseLinks[0].ConsumerObjectType != "Warehouse" {
		t.Fatalf("expected reverseLinks persisted in oms.ontology_import_ref, got %+v", assets.ReverseLinks)
	}
	if len(assets.InterfaceImplementations["CostBearing"]) != 1 || assets.InterfaceImplementations["CostBearing"][0] != "Warehouse" {
		t.Fatalf("expected interfaceImplementations[CostBearing]=[Warehouse], got %+v", assets.InterfaceImplementations)
	}
	if len(assets.DerivedDependencies) != 1 || assets.DerivedDependencies[0].TargetField != "name" {
		t.Fatalf("expected derivedDependencies referencing CostCenter.name, got %+v", assets.DerivedDependencies)
	}

	respOrgB := doReq(http.MethodGet, "/api/v1/ontologies/fed_core/federation", "bob", "sys_admin", "org_isolated", nil)
	respOrgB.Body.Close()
	if respOrgB.StatusCode != http.StatusNotFound {
		t.Fatalf("expected org_isolated to get 404 for default org fed_core, got %d", respOrgB.StatusCode)
	}

	// 4. DELETE /api/v1/ontologies/fed_core MUST fail with 409 ONTOLOGY_HAS_DEPENDENTS while fed_ops exists.
	respDel := doReq(http.MethodDelete, "/api/v1/ontologies/fed_core", "alice", "sys_admin", tenant.DefaultOrgID, nil)
	var delErr map[string]any
	_ = json.NewDecoder(respDel.Body).Decode(&delErr)
	respDel.Body.Close()
	if respDel.StatusCode != http.StatusConflict || delErr["errorCode"] != "ONTOLOGY_HAS_DEPENDENTS" {
		t.Fatalf("expected 409 ONTOLOGY_HAS_DEPENDENTS, got %d %v", respDel.StatusCode, delErr)
	}

	// 5. Proposal Gate 7 (cross_ontology_consumers): draft branch removing CostCenter from exports MUST FAIL gate 7 and block merge.
	if _, err := svc.CreateBranch(ctxDefault, "fed_core", "feat/unexport-costcenter", "alice"); err != nil {
		t.Fatalf("create branch: %v", err)
	}
	breakingCoreYAML := strings.Replace(coreOntYAML, "    objectTypes: [CostCenter]\n", "    objectTypes: []\n", 1)
	if _, err := svc.PublishBranch(ctxDefault, "fed_core", "feat/unexport-costcenter", []SourceFile{
		{Path: "ontology.yaml", Content: breakingCoreYAML},
		{Path: "value-types.yaml", Content: coreVTYAML},
		{Path: "shared-properties.yaml", Content: coreSPYAML},
		{Path: "interfaces.yaml", Content: coreIfaceYAML},
		{Path: "objects.yaml", Content: coreObjYAML},
	}, "alice"); err != nil {
		t.Fatalf("publish breaking branch: %v", err)
	}
	prop, err := svc.CreateProposal(ctxDefault, "fed_core", CreateProposalInput{
		Title:             "Remove CostCenter export",
		SourceBranch:      "feat/unexport-costcenter",
		SubmitImmediately: true,
	}, "alice")
	if err != nil {
		t.Fatalf("create proposal: %v", err)
	}
	detail, err := svc.GetProposalDetail(ctxDefault, "fed_core", prop.ID)
	if err != nil {
		t.Fatalf("get proposal detail: %v", err)
	}
	if len(detail.Checks) != 10 {
		t.Fatalf("expected 10 checks, got %d", len(detail.Checks))
	}
	var gate7 *ProposalCheck
	for i := range detail.Checks {
		if detail.Checks[i].Name == "cross_ontology_consumers" {
			gate7 = &detail.Checks[i]
		}
	}
	if gate7 == nil || gate7.Status != CheckFail {
		t.Fatalf("expected cross_ontology_consumers FAIL, got %+v", gate7)
	}
	if _, err := svc.MergeProposal(ctxDefault, "fed_core", prop.ID, MergeProposalInput{}, auth.Principal{ID: "alice", Groups: []string{"sys_admin"}}); err == nil || apperr.As(err).Code != "CROSS_ONTOLOGY_CONSUMERS_BROKEN" {
		t.Fatalf("expected merge blocked with CROSS_ONTOLOGY_CONSUMERS_BROKEN, got: %v", err)
	}

	// Restore CostCenter export on the branch (with an additive displayName update) -> Gate 7 flips to PASS!
	restoredCoreYAML := strings.Replace(coreOntYAML, "displayName: Federated Core", "displayName: Federated Core v2", 1)
	if _, err := svc.PublishBranch(ctxDefault, "fed_core", "feat/unexport-costcenter", []SourceFile{
		{Path: "ontology.yaml", Content: restoredCoreYAML},
		{Path: "value-types.yaml", Content: coreVTYAML},
		{Path: "shared-properties.yaml", Content: coreSPYAML},
		{Path: "interfaces.yaml", Content: coreIfaceYAML},
		{Path: "objects.yaml", Content: coreObjYAML},
	}, "alice"); err != nil {
		t.Fatalf("restore branch export: %v", err)
	}
	detailFixed, err := svc.GetProposalDetail(ctxDefault, "fed_core", prop.ID)
	if err != nil {
		t.Fatalf("get restored proposal detail: %v", err)
	}
	gate7 = nil
	for i := range detailFixed.Checks {
		if detailFixed.Checks[i].Name == "cross_ontology_consumers" {
			gate7 = &detailFixed.Checks[i]
		}
	}
	if gate7 == nil || gate7.Status != CheckPass {
		t.Fatalf("expected cross_ontology_consumers PASS after restore, got %+v", gate7)
	}

	// 5b. Breaking derived dependency (changing CostCenter.name from string -> integer) OR adding a new link on exported CostBearing MUST FAIL Gate 7.
	breakingDerivedObjYAML := strings.Replace(coreObjYAML, "      name: { type: string, required: true }\n", "      name: { type: integer, required: true }\n", 1)
	if _, err := svc.PublishBranch(ctxDefault, "fed_core", "feat/unexport-costcenter", []SourceFile{
		{Path: "ontology.yaml", Content: restoredCoreYAML},
		{Path: "value-types.yaml", Content: coreVTYAML},
		{Path: "shared-properties.yaml", Content: coreSPYAML},
		{Path: "interfaces.yaml", Content: coreIfaceYAML},
		{Path: "objects.yaml", Content: breakingDerivedObjYAML},
	}, "alice"); err != nil {
		t.Fatalf("publish breaking derived type branch: %v", err)
	}
	detailDerivedBroken, err := svc.GetProposalDetail(ctxDefault, "fed_core", prop.ID)
	if err != nil {
		t.Fatalf("get derived broken proposal detail: %v", err)
	}
	gate7 = nil
	for i := range detailDerivedBroken.Checks {
		if detailDerivedBroken.Checks[i].Name == "cross_ontology_consumers" {
			gate7 = &detailDerivedBroken.Checks[i]
		}
	}
	if gate7 == nil || gate7.Status != CheckFail {
		t.Fatalf("expected cross_ontology_consumers FAIL when CostCenter.name type changed, got %+v", gate7)
	}

	breakingIfaceLinkYAML := coreIfaceYAML + `    links:
      - apiName: parentCenter
        cardinality: ONE
        target: CostCenter
`
	if _, err := svc.PublishBranch(ctxDefault, "fed_core", "feat/unexport-costcenter", []SourceFile{
		{Path: "ontology.yaml", Content: restoredCoreYAML},
		{Path: "value-types.yaml", Content: coreVTYAML},
		{Path: "shared-properties.yaml", Content: coreSPYAML},
		{Path: "interfaces.yaml", Content: breakingIfaceLinkYAML},
		{Path: "objects.yaml", Content: coreObjYAML},
	}, "alice"); err != nil {
		t.Fatalf("publish breaking iface link branch: %v", err)
	}
	detailIfaceBroken, err := svc.GetProposalDetail(ctxDefault, "fed_core", prop.ID)
	if err != nil {
		t.Fatalf("get iface broken proposal detail: %v", err)
	}
	gate7 = nil
	for i := range detailIfaceBroken.Checks {
		if detailIfaceBroken.Checks[i].Name == "cross_ontology_consumers" {
			gate7 = &detailIfaceBroken.Checks[i]
		}
	}
	if gate7 == nil || gate7.Status != CheckFail {
		t.Fatalf("expected cross_ontology_consumers FAIL when exported interface added breaking link, got %+v", gate7)
	}

	// 6. Deleting fed_ops first unblocks deleting fed_core.
	respDelOps := doReq(http.MethodDelete, "/api/v1/ontologies/fed_ops", "alice", "sys_admin", tenant.DefaultOrgID, nil)
	respDelOps.Body.Close()
	if respDelOps.StatusCode != http.StatusOK {
		t.Fatalf("expected DELETE fed_ops 200, got %d", respDelOps.StatusCode)
	}
	respDelCore := doReq(http.MethodDelete, "/api/v1/ontologies/fed_core", "alice", "sys_admin", tenant.DefaultOrgID, nil)
	respDelCore.Body.Close()
	if respDelCore.StatusCode != http.StatusOK {
		t.Fatalf("expected DELETE fed_core 200 after consumer deleted, got %d", respDelCore.StatusCode)
	}
}
