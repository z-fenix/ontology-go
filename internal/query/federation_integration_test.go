//go:build integration

package query

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

func compileFederationIntegrationPair(t *testing.T) (*spec.CompiledOntology, *spec.CompiledOntology) {
	t.Helper()
	coreFiles, d1 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: fed_core_it
  displayName: Federated Core IT
  exports:
    interfaceTypes: [CostNode]
    objectTypes: [Supplier]
`)},
		"interfaces.yaml": {Data: []byte(`interfaceTypes:
  - apiName: CostNode
    properties:
      code: { type: string, required: true }
      region: { type: string }
      amount: { type: double }
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Supplier
    primaryKey: id
    titleProperty: name
    implements: [CostNode]
    restrictedView:
      combine: ANY
      rules:
        - "region == actor.attributes.region"
        - "'global_ops' IN actor.groups"
    properties:
      id: { type: string, required: true }
      code: { type: string, required: true }
      name: { type: string, required: true }
      region: { type: string }
      amount: { type: double }
      bankCode:
        type: string
        sensitivity: CONFIDENTIAL
      negotiatedRebate:
        type: double
        maskingPolicy:
          combine: ANY
          maskMode: NULL
          rules:
            - "'rebate_auditor' IN actor.groups"
`)},
	}, "")
	coreOnt, d2 := spec.Compile(coreFiles)
	if append(d1, d2...).HasErrors(false) {
		t.Fatalf("core compile errors: %s", append(d1, d2...))
	}
	coreOnt.Version = 2

	opsFiles, d3 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: fed_ops_it
  displayName: Federated Ops IT
  imports:
    - alias: core
      ontology: fed_core_it
      minVersion: 1
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: PurchaseOrder
    primaryKey: id
    titleProperty: code
    implements: [core.CostNode]
    properties:
      id: { type: string, required: true }
      code: { type: string, required: true }
      region: { type: string }
      amount: { type: double }
      supplierId: { type: string, required: true }
      supplierName:
        type: string
        derived:
          select: { link: supplier, property: name }
      supplierBankCode:
        type: string
        derived:
          select: { link: supplier, property: bankCode }
      supplierRebate:
        type: double
        derived:
          select: { link: supplier, property: negotiatedRebate }
`)},
		"links.yaml": {Data: []byte(`linkTypes:
  - apiName: poSupplier
    targetOntology: core
    from: { objectType: PurchaseOrder, apiName: supplier, cardinality: ONE }
    to: { objectType: Supplier, apiName: purchaseOrders, cardinality: MANY }
    foreignKey: { on: from, property: supplierId }
`)},
	}, "")
	opsOnt, d4 := spec.CompileWithOptions(opsFiles, spec.CompileOptions{
		Upstream: map[string]*spec.CompiledOntology{"fed_core_it": coreOnt},
	})
	if append(d3, d4...).HasErrors(false) {
		t.Fatalf("ops compile errors: %s", append(d3, d4...))
	}
	opsOnt.Version = 1
	return coreOnt, opsOnt
}

type integrationMapOntSource struct {
	byName map[string]*spec.CompiledOntology
}

func (m *integrationMapOntSource) Active(ctx context.Context) (*spec.CompiledOntology, error) {
	name := omsclient.OntologyFromContext(ctx)
	if name == "" {
		name = "fed_core_it"
	}
	return m.byName[name], nil
}

func (m *integrationMapOntSource) Get(ctx context.Context, _ int64) (*spec.CompiledOntology, error) {
	return m.Active(ctx)
}

func TestIntegrationCrossOntologyFederationSQLStrictRLS(t *testing.T) {
	if os.Getenv("ONTO_TEST_DSN") == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	baseCtx := context.Background()
	admin := testPool(t)

	ctxDefault := tenant.WithStrictRLS(tenant.WithOrg(baseCtx, tenant.DefaultOrgID), true)

	// Ensure isolated org exists for strict cross-tenant RLS check.
	_, _ = admin.Exec(baseCtx, `INSERT INTO iam.organization (id, name, status) VALUES ('org_fed_isolated', 'Isolated Fed Org', 'ACTIVE') ON CONFLICT (id) DO NOTHING`)
	ctxOrgB := tenant.WithStrictRLS(tenant.WithOrg(baseCtx, "org_fed_isolated"), true)

	coreOnt, opsOnt := compileFederationIntegrationPair(t)

	// Materialize both ontologies in PostgreSQL 19 obj.* schema.
	coreDDL, err := objstore.GenerateDDL(coreOnt)
	if err != nil {
		t.Fatal(err)
	}
	opsDDL, err := objstore.GenerateDDL(opsOnt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(baseCtx, `DROP SCHEMA IF EXISTS obj CASCADE`); err != nil {
		t.Fatalf("drop obj schema: %v", err)
	}
	for _, stmt := range append(coreDDL, opsDDL...) {
		if _, err := admin.Exec(baseCtx, stmt); err != nil {
			t.Fatalf("DDL failed: %v\n%s", err, stmt)
		}
	}

	pool := tenanttest.ServicePool(t, admin, "onto_query_fed_test", "oms", "obj")
	if _, err := admin.Exec(baseCtx, `GRANT onto_tenant_rls TO onto_query_fed_test`); err != nil {
		t.Fatalf("grant onto_tenant_rls: %v", err)
	}
	if err := tenant.CheckStrictRLS(ctxDefault, pool); err != nil {
		t.Fatalf("CheckStrictRLS: %v", err)
	}

	// Register oms.ontology, oms.ontology_import_ref, and a draft oms.branch under tenant RLS.
	ref, ok := extractConsumerFederationRef("fed_core_it", opsOnt)
	if !ok {
		t.Fatalf("extractConsumerFederationRef returned false")
	}
	assetsRaw, _ := json.Marshal(map[string]any{
		"objectTypes":              []string{"Supplier"},
		"interfaceTypes":           []string{"CostNode"},
		"reverseLinks":             ref.ReverseLinks,
		"interfaceImplementations": ref.InterfaceImpls,
	})
	if err := tenant.WithTx(ctxDefault, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctxDefault, `INSERT INTO oms.ontology (org_id, api_name, display_name) VALUES ($1, 'fed_core_it', 'Core'), ($1, 'fed_ops_it', 'Ops') ON CONFLICT DO NOTHING`, tenant.DefaultOrgID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctxDefault, `DELETE FROM oms.ontology_import_ref WHERE org_id = $1 AND provider_ontology = 'fed_core_it'`, tenant.DefaultOrgID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctxDefault, `
INSERT INTO oms.ontology_import_ref (org_id, consumer_ontology, consumer_version, provider_ontology, alias, min_version, referenced_assets)
VALUES ($1, 'fed_ops_it', 1, 'fed_core_it', 'core', 1, $2::jsonb)`, tenant.DefaultOrgID, string(assetsRaw)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctxDefault, `DELETE FROM oms.branch WHERE org_id = $1 AND ontology = 'fed_ops_it' AND name = 'feat/po-draft'`, tenant.DefaultOrgID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctxDefault, `
INSERT INTO oms.branch (org_id, ontology, name, parent_branch, base_version, head_version, status, created_by)
VALUES ($1, 'fed_ops_it', 'feat/po-draft', 'main', 1, 1, 'OPEN', 'branch_owner')`, tenant.DefaultOrgID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed federation metadata: %v", err)
	}
	t.Cleanup(func() {
		_ = tenant.WithTx(ctxDefault, pool, func(tx pgx.Tx) error {
			_, _ = tx.Exec(ctxDefault, `DELETE FROM oms.ontology_import_ref WHERE org_id = $1 AND provider_ontology = 'fed_core_it'`, tenant.DefaultOrgID)
			_, _ = tx.Exec(ctxDefault, `DELETE FROM oms.branch WHERE org_id = $1 AND ontology = 'fed_ops_it' AND name = 'feat/po-draft'`, tenant.DefaultOrgID)
			return nil
		})
	})

	store := objstore.New(pool)
	seed := func(ctx context.Context, ont *spec.CompiledOntology, edits ...objstore.Edit) {
		t.Helper()
		if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
			_, err := store.ApplyEdits(ctx, tx, ont, edits)
			return err
		}); err != nil {
			t.Fatalf("seed %s: %v", ont.APIName, err)
		}
	}

	seed(ctxDefault, coreOnt,
		objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-CN"},
			Changes: map[string]any{"code": "S-CN", "name": "Shenzhen Forge", "region": "CN", "amount": 100.0, "bankCode": "ICBC-888", "negotiatedRebate": 0.12}},
		objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-EU"},
			Changes: map[string]any{"code": "S-EU", "name": "Munich Aero", "region": "EU", "amount": 200.0, "bankCode": "DB-999", "negotiatedRebate": 0.20}},
	)
	seed(ctxDefault, opsOnt,
		objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "PurchaseOrder", PK: "PO-1"},
			Changes: map[string]any{"code": "PO-CN-1", "region": "CN", "amount": 300.0, "supplierId": "SUP-CN"}},
		objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "PurchaseOrder", PK: "PO-2"},
			Markings: []string{"COMPARTMENT:EXEC_AUDIT"},
			Changes:  map[string]any{"code": "PO-CN-2", "region": "CN", "amount": 500.0, "supplierId": "SUP-CN"}},
		objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "PurchaseOrder", PK: "PO-3"},
			Changes: map[string]any{"code": "PO-EU-1", "region": "EU", "amount": 400.0, "supplierId": "SUP-EU"}},
	)

	clearances, _ := authz.ParseClearances("finance=CONFIDENTIAL")
	fedRes := NewPGFederationResolver(pool)
	svc := &Service{
		Ontologies:   &integrationMapOntSource{byName: map[string]*spec.CompiledOntology{"fed_core_it": coreOnt, "fed_ops_it": opsOnt}},
		Store:        store,
		Authz:        authz.AllowAll{},
		Clearances:   clearances,
		Federation:   fedRes,
		BranchAccess: fedRes,
	}

	cnUser := Caller{ID: "bob", OrgID: tenant.DefaultOrgID, Kind: "USER", Attributes: map[string]any{"region": "CN"}}
	globalAdmin := Caller{
		ID: "alice", OrgID: tenant.DefaultOrgID, Kind: "USER",
		Groups:     []string{"global_ops", "finance", "rebate_auditor", "sys_admin"},
		Markings:   []string{"COMPARTMENT:EXEC_AUDIT"},
		Attributes: map[string]any{"region": "GLOBAL"},
	}

	// 1. Single-tx SQL Reverse Links & Reverse ObjectSetSearch/ObjectSetAggregate with dual-side RestrictedView + CBAC Markings.
	coreCtx := omsclient.WithOntology(ctxDefault, "fed_core_it")
	revLinks, err := svc.Links(coreCtx, cnUser, nil, "Supplier", "SUP-CN", "purchaseOrders", 20)
	if err != nil || len(revLinks.Data) != 1 || revLinks.Data[0].PK != "PO-1" || revLinks.Data[0].Ontology != "fed_ops_it" {
		t.Fatalf("cnUser reverse Links expected [PO-1], got %+v err=%v", revLinks, err)
	}
	revSA, err := svc.ObjectSetSearch(coreCtx, cnUser, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Supplier"}},
				Link: "purchaseOrders",
			},
		},
		PageSize: 20,
	})
	// cnUser sees only SUP-CN (via Supplier RestrictedView) and only PO-1 (PO-2 requires COMPARTMENT:EXEC_AUDIT, PO-3 links to SUP-EU hidden by RV)!
	if err != nil || len(revSA.Data) != 1 || revSA.Data[0].PK != "PO-1" || revSA.Data[0].Ontology != "fed_ops_it" {
		t.Fatalf("cnUser reverse searchAround expected [PO-1] via dual-side RV+CBAC, got %+v err=%v", revSA, err)
	}
	revAgg, err := svc.ObjectSetAggregate(coreCtx, globalAdmin, ObjectSetAggregateRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Supplier"}},
				Link: "purchaseOrders",
			},
		},
		Metrics: []objstore.Metric{
			{Op: "count", Name: "cnt"},
			{Op: "sum", Field: "amount", Name: "total"},
		},
	})
	if err != nil || len(revAgg.Groups) != 1 {
		t.Fatalf("globalAdmin reverse ObjectSetAggregate failed: %+v err=%v", revAgg, err)
	}
	if total, _ := toFloat64(revAgg.Groups[0].Metrics["total"]); total != 1200 {
		t.Fatalf("expected reverse aggregate sum=1200, got %v", revAgg.Groups[0].Metrics)
	}

	// Cross-tenant RLS isolation: org_fed_isolated sees 0 rows on reverse link & federated search.
	isolatedCaller := Caller{ID: "eve", OrgID: "org_fed_isolated", Kind: "USER", Groups: []string{"global_ops"}}
	isoCoreCtx := omsclient.WithOntology(ctxOrgB, "fed_core_it")
	isoIfPage, err := svc.InterfaceSearch(isoCoreCtx, isolatedCaller, "CostNode", SearchRequest{PageSize: 20, IncludeFederated: true})
	if err != nil || len(isoIfPage.Data) != 0 {
		t.Fatalf("expected org_fed_isolated to see 0 federated rows under strict RLS, got %+v err=%v", isoIfPage, err)
	}

	// 2. Cross-ontology derived SQL + upstream RestrictedView + cell maskingPolicy + sensitivity redaction + zero side channels.
	opsCtx := omsclient.WithOntology(ctxDefault, "fed_ops_it")
	po1Bob, _, err := svc.Get(opsCtx, cnUser, nil, "PurchaseOrder", "PO-1")
	if err != nil {
		t.Fatalf("cnUser Get PO-1: %v", err)
	}
	if po1Bob.Properties["supplierName"] != "Shenzhen Forge" {
		t.Fatalf("expected supplierName='Shenzhen Forge', got %v", po1Bob.Properties["supplierName"])
	}
	if po1Bob.Properties["supplierBankCode"] != nil || !slices.Contains(po1Bob.Redacted, "supplierBankCode") {
		t.Fatalf("expected supplierBankCode redacted for cnUser, got val=%v red=%v", po1Bob.Properties["supplierBankCode"], po1Bob.Redacted)
	}
	if po1Bob.Properties["supplierRebate"] != nil || !slices.Contains(po1Bob.Redacted, "supplierRebate") {
		t.Fatalf("expected supplierRebate masked+redacted for cnUser, got val=%v red=%v", po1Bob.Properties["supplierRebate"], po1Bob.Redacted)
	}
	// PO-3 links to SUP-EU which is hidden from cnUser by Supplier RestrictedView -> supplierName MUST be nil!
	po3Bob, _, err := svc.Get(opsCtx, cnUser, nil, "PurchaseOrder", "PO-3")
	if err != nil {
		t.Fatalf("cnUser Get PO-3: %v", err)
	}
	if po3Bob.Properties["supplierName"] != nil {
		t.Fatalf("expected PO-3 supplierName=nil because SUP-EU is hidden by upstream RestrictedView, got %v", po3Bob.Properties["supplierName"])
	}
	// Anti-side-channel: filtering PO by masked supplierRebate > 0 MUST return 0 rows for cnUser (no probing!).
	probePage, err := svc.Search(opsCtx, cnUser, "PurchaseOrder", SearchRequest{
		Where: &objstore.Where{Gt: &objstore.Cmp{Field: "supplierRebate", Value: 0.0}},
	})
	if err != nil {
		t.Fatalf("probe search supplierRebate: %v", err)
	}
	if len(probePage.Data) != 0 {
		t.Fatalf("expected 0 rows probing masked cross-ontology derived supplierRebate, got %d", len(probePage.Data))
	}
	// Filtering by CONFIDENTIAL supplierBankCode without clearance returns 403 FIELD_NOT_PERMITTED.
	if _, err := svc.Search(opsCtx, cnUser, "PurchaseOrder", SearchRequest{
		Where: &objstore.Where{Eq: &objstore.Cmp{Field: "supplierBankCode", Value: "ICBC-888"}},
	}); err == nil || apperr.As(err).HTTPStatus != 403 {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED filtering on supplierBankCode, got %v", err)
	}
	// Global admin (finance + rebate_auditor + global_ops) sees unmasked values and can filter supplierRebate > 0.15 -> PO-3 (SUP-EU rebate 0.20).
	po1Alice, _, err := svc.Get(opsCtx, globalAdmin, nil, "PurchaseOrder", "PO-1")
	if err != nil || po1Alice.Properties["supplierBankCode"] != "ICBC-888" || po1Alice.Properties["supplierRebate"] != 0.12 {
		t.Fatalf("globalAdmin expected full cross-ontology derived values, got %+v err=%v", po1Alice, err)
	}
	adminProbe, err := svc.Search(opsCtx, globalAdmin, "PurchaseOrder", SearchRequest{
		Where: &objstore.Where{Gt: &objstore.Cmp{Field: "supplierRebate", Value: 0.15}},
	})
	if err != nil || len(adminProbe.Data) != 1 || adminProbe.Data[0].PK != "PO-3" {
		t.Fatalf("globalAdmin expected [PO-3] for supplierRebate > 0.15, got %+v err=%v", adminProbe, err)
	}

	// 3. Single-tx UNION ALL Polymorphic InterfaceSearch & InterfaceAggregate (includeFederated: true) across fed_core_it + fed_ops_it!
	p1, err := svc.InterfaceSearch(coreCtx, globalAdmin, "CostNode", SearchRequest{
		OrderBy:          []objstore.OrderBy{{Field: "amount", Direction: "desc"}},
		PageSize:         2,
		IncludeFederated: true,
	})
	if err != nil || len(p1.Data) != 2 || p1.NextPageToken == "" {
		t.Fatalf("federated InterfaceSearch page 1 unexpected: %+v err=%v", p1, err)
	}
	if p1.Data[0].PK != "PO-2" || p1.Data[0].Ontology != "fed_ops_it" || p1.Data[1].PK != "PO-3" {
		t.Fatalf("expected [PO-2 (500), PO-3 (400)], got %+v", p1.Data)
	}
	// Follow encrypted cursor page 2!
	p2, err := svc.InterfaceSearch(coreCtx, globalAdmin, "CostNode", SearchRequest{
		OrderBy:          []objstore.OrderBy{{Field: "amount", Direction: "desc"}},
		PageSize:         3,
		PageToken:        p1.NextPageToken,
		IncludeFederated: true,
	})
	if err != nil || len(p2.Data) != 3 || p2.NextPageToken != "" {
		t.Fatalf("federated InterfaceSearch page 2 unexpected: %+v err=%v", p2, err)
	}
	// Exact cross-ontology weighted avg & groupBy(region):
	// CN: SUP-CN(100) + PO-1(300) + PO-2(500) => count=3, sum=900, avg=300
	// EU: SUP-EU(200) + PO-3(400) => count=2, sum=600, avg=300
	// Overall ungrouped: count=5, sum=1500, avg=300
	aggRes, err := svc.InterfaceAggregate(coreCtx, globalAdmin, "CostNode", AggregateRequest{
		GroupBy: []string{"region"},
		Metrics: []objstore.Metric{
			{Op: "count", Name: "cnt"},
			{Op: "sum", Field: "amount", Name: "sumAmt"},
			{Op: "avg", Field: "amount", Name: "avgAmt"},
		},
		IncludeFederated: true,
	})
	if err != nil || len(aggRes.Groups) != 2 {
		t.Fatalf("federated InterfaceAggregate expected 2 region groups, got %+v err=%v", aggRes, err)
	}
	for _, g := range aggRes.Groups {
		avgVal, _ := toFloat64(g.Metrics["avgAmt"])
		if math.Abs(avgVal-300.0) > 1e-6 {
			t.Fatalf("expected weighted avg=300 for region %v, got %v", g.Group, g.Metrics)
		}
	}

	// 4. X-Onto-Target-Branch authorization against real oms.branch under PG 19 strict RLS!
	draftCtx := WithTargetBranches(coreCtx, "fed_ops_it=feat/po-draft")
	if _, err := svc.Links(draftCtx, cnUser, nil, "Supplier", "SUP-CN", "purchaseOrders", 10); err == nil || apperr.As(err).Code != "TARGET_BRANCH_FORBIDDEN" {
		t.Fatalf("expected 403 TARGET_BRANCH_FORBIDDEN for unauthorized bob, got %v", err)
	}
	missingBranchCtx := WithTargetBranches(coreCtx, "fed_ops_it=feat/does-not-exist")
	if _, err := svc.Links(missingBranchCtx, globalAdmin, nil, "Supplier", "SUP-CN", "purchaseOrders", 10); err == nil || apperr.As(err).Code != "BRANCH_NOT_FOUND" {
		t.Fatalf("expected 404 BRANCH_NOT_FOUND for missing branch, got %v", err)
	}
	branchOwner := Caller{ID: "branch_owner", OrgID: tenant.DefaultOrgID, Kind: "USER", Attributes: map[string]any{"region": "CN"}}
	if brPage, err := svc.Links(draftCtx, branchOwner, nil, "Supplier", "SUP-CN", "purchaseOrders", 10); err != nil || len(brPage.Data) != 1 {
		t.Fatalf("expected branch_owner to access own draft branch, got %+v err=%v", brPage, err)
	}
}
