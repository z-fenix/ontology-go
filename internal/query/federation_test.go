package query

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"strings"
)

type mapOntSource struct {
	byName     map[string]*spec.CompiledOntology
	lastBranch map[string]string
}

func (m *mapOntSource) Active(ctx context.Context) (*spec.CompiledOntology, error) {
	name := omsclient.OntologyFromContext(ctx)
	if name == "" {
		name = "supply_ops"
	}
	if m.lastBranch != nil {
		m.lastBranch[name] = tenant.BranchFrom(ctx)
	}
	return m.byName[name], nil
}

func (m *mapOntSource) Get(ctx context.Context, _ int64) (*spec.CompiledOntology, error) {
	return m.Active(ctx)
}

type fedSetStore struct {
	*scopedMemSetStore
}

func evalSimpleWhere(o *objstore.Object, w *objstore.Where) bool {
	if w == nil {
		return true
	}
	if w.In != nil {
		got := fmt.Sprint(o.Props[w.In.Field])
		for _, v := range w.In.Values {
			if got == fmt.Sprint(v) {
				return true
			}
		}
		return false
	}
	if w.Eq != nil {
		return fmt.Sprint(o.Props[w.Eq.Field]) == fmt.Sprint(w.Eq.Value)
	}
	if len(w.And) > 0 {
		for i := range w.And {
			if !evalSimpleWhere(o, &w.And[i]) {
				return false
			}
		}
		return true
	}
	return true
}

func (f *fedSetStore) ObjectSetSearch(ctx context.Context, ont *spec.CompiledOntology, q objstore.ObjectSetSearchQuery) ([]*objstore.Object, *objstore.Position, error) {
	plan, err := objstore.InspectObjectSet(ont, q.Set, nil)
	if err != nil {
		return nil, nil, err
	}
	all := f.filterVisible(ont, plan.Target.Name, nil, nil, q.Vis)
	callerMarkings, markingActive := objstore.CallerMarkingsFrom(ctx)
	var kept []*objstore.Object
	for _, o := range all {
		if markingActive && !authz.SatisfiesMarkings(callerMarkings, o.Markings) {
			continue
		}
		if q.Set != nil && q.Set.Filter != nil && !evalSimpleWhere(o, q.Set.Filter.Where) {
			continue
		}
		kept = append(kept, o)
	}
	return nextPage(kept, q.After, q.Limit)
}

func compileFederationPair(t *testing.T) (*spec.CompiledOntology, *spec.CompiledOntology) {
	t.Helper()
	coreFiles, d1 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: enterprise_core\n  displayName: Core\n  exports:\n    objectTypes: [CostCenter]\n")},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: CostCenter
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      region: { type: string }
`)},
	}, "")
	coreOnt, d2 := spec.Compile(coreFiles)
	if append(d1, d2...).HasErrors(false) {
		t.Fatalf("core compile: %s", append(d1, d2...))
	}
	coreOnt.Version = 2

	opsFiles, d3 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: supply_ops\n  displayName: Supply Ops\n  imports:\n    - alias: core\n      ontology: enterprise_core\n      minVersion: 1\n")},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Warehouse
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      costCenterId:
        type: string
        sensitivity: CONFIDENTIAL
`)},
		"links.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: warehouseCostCenter
    targetOntology: core
    from: { objectType: Warehouse, apiName: costCenter, cardinality: ONE }
    to: { objectType: CostCenter }
    foreignKey: { on: from, property: costCenterId }
`)},
	}, "")
	opsOnt, d4 := spec.CompileWithOptions(opsFiles, spec.CompileOptions{
		Upstream: map[string]*spec.CompiledOntology{"enterprise_core": coreOnt},
	})
	if append(d3, d4...).HasErrors(false) {
		t.Fatalf("ops compile: %s", append(d3, d4...))
	}
	opsOnt.Version = 1
	return coreOnt, opsOnt
}

func TestTargetBranchHeaderParsing(t *testing.T) {
	ctx := context.Background()
	if got := targetBranchFor(ctx, "enterprise_core"); got != tenant.DefaultBranch {
		t.Fatalf("default branch = %q, want %q", got, tenant.DefaultBranch)
	}
	ctxSingle := WithTargetBranches(ctx, "draft-core")
	if got := targetBranchFor(ctxSingle, "enterprise_core"); got != "draft-core" {
		t.Fatalf("single override = %q, want draft-core", got)
	}
	ctxMap := WithTargetBranches(ctx, "enterprise_core=feat/cc-v2,hr_core=draft-hr")
	if got := targetBranchFor(ctxMap, "enterprise_core"); got != "feat/cc-v2" {
		t.Fatalf("mapped override enterprise_core = %q, want feat/cc-v2", got)
	}
	if got := targetBranchFor(ctxMap, "other_core"); got != tenant.DefaultBranch {
		t.Fatalf("unmatched ontology = %q, want %q", got, tenant.DefaultBranch)
	}
}

func TestCrossOntologyLinksAndSearchAroundDualSideAuth(t *testing.T) {
	coreOnt, opsOnt := compileFederationPair(t)
	mem := &fedSetStore{scopedMemSetStore: &scopedMemSetStore{fakeStore: &fakeStore{objs: []*objstore.Object{
		{Ref: objstore.ObjectRef{Type: "Warehouse", PK: "WH-1"}, RID: "ri.ops.wh.1", Version: 1,
			Props: map[string]any{"id": "WH-1", "name": "Shanghai", "costCenterId": "CC-1001"}},
		{Ref: objstore.ObjectRef{Type: "Warehouse", PK: "WH-2"}, RID: "ri.ops.wh.2", Version: 1,
			Props: map[string]any{"id": "WH-2", "name": "Secret Depot", "costCenterId": "CC-9999"}},
		{Ref: objstore.ObjectRef{Type: "CostCenter", PK: "CC-1001"}, RID: "ri.core.cc.1001", Version: 2,
			Markings: []string{"COMPARTMENT:FINANCE"},
			Props:    map[string]any{"id": "CC-1001", "name": "APAC Ops", "region": "APAC"}},
		{Ref: objstore.ObjectRef{Type: "CostCenter", PK: "CC-9999"}, RID: "ri.core.cc.9999", Version: 2,
			Markings: []string{"COMPARTMENT:EXECUTIVE"},
			Props:    map[string]any{"id": "CC-9999", "name": "Exec Reserve", "region": "GLOBAL"}},
	}}}}
	clearances, _ := authz.ParseClearances("finance=CONFIDENTIAL")
	ontSrc := &mapOntSource{
		byName:     map[string]*spec.CompiledOntology{"enterprise_core": coreOnt, "supply_ops": opsOnt},
		lastBranch: map[string]string{},
	}
	svc := &Service{
		Ontologies: ontSrc,
		Store:      mem,
		Authz:      allowAllAuthz{},
		Clearances: clearances,
	}

	ctx := WithTargetBranches(omsclient.WithOntology(context.Background(), "supply_ops"), "enterprise_core=feat/cc-v2")

	// 1. Authorized on both sides sees CC-1001 (stamped ontology=enterprise_core), not CC-9999.
	finCaller := Caller{ID: "alice", Kind: "USER", Groups: []string{"finance"}, Markings: []string{"COMPARTMENT:FINANCE"}}
	p1, err := svc.Links(ctx, finCaller, nil, "Warehouse", "WH-1", "costCenter", 10)
	if err != nil || len(p1.Data) != 1 || p1.Data[0].PK != "CC-1001" || p1.Data[0].Ontology != "enterprise_core" {
		t.Fatalf("expected CC-1001 with ontology=enterprise_core, got %+v err=%v", p1, err)
	}
	if ontSrc.lastBranch["enterprise_core"] != "feat/cc-v2" {
		t.Fatalf("expected target branch header forwarded to enterprise_core, got %q", ontSrc.lastBranch["enterprise_core"])
	}

	// Target marking denied -> empty slice, zero PK leakage.
	p2, err := svc.Links(ctx, finCaller, nil, "Warehouse", "WH-2", "costCenter", 10)
	if err != nil || len(p2.Data) != 0 {
		t.Fatalf("expected CC-9999 hidden when missing COMPARTMENT:EXECUTIVE, got %+v err=%v", p2, err)
	}

	// 2. Source FK property redacted (no finance clearance) -> empty slice even with target marking!
	redactedCaller := Caller{ID: "bob", Kind: "USER", Markings: []string{"COMPARTMENT:FINANCE"}}
	p3, err := svc.Links(ctx, redactedCaller, nil, "Warehouse", "WH-1", "costCenter", 10)
	if err != nil || len(p3.Data) != 0 {
		t.Fatalf("expected empty links when costCenterId is redacted, got %+v err=%v", p3, err)
	}

	// 3. ObjectSetSearch direct SearchAround + Filter wrapping SearchAround across ontologies.
	saPage, err := svc.ObjectSetSearch(ctx, finCaller, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Warehouse"}},
				Link: "costCenter",
			},
		},
		PageSize: 10,
	})
	if err != nil || len(saPage.Data) != 1 || saPage.Data[0].PK != "CC-1001" || saPage.Data[0].Ontology != "enterprise_core" {
		t.Fatalf("expected SearchAround to return only CC-1001, got %+v err=%v", saPage, err)
	}

	filteredPage, err := svc.ObjectSetSearch(ctx, finCaller, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			Filter: &objstore.FilterObjectSet{
				From: objstore.ObjectSetDef{
					SearchAround: &objstore.SearchAroundObjectSet{
						From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Warehouse"}},
						Link: "costCenter",
					},
				},
				Where: &objstore.Where{Eq: &objstore.Cmp{Field: "region", Value: "EMEA"}},
			},
		},
		PageSize: 10,
	})
	if err != nil || len(filteredPage.Data) != 0 {
		t.Fatalf("expected outer Filter(region=EMEA) to filter out APAC CC-1001, got %+v err=%v", filteredPage, err)
	}

	// Confirm redacted caller also gets 0 rows in SearchAround.
	redactedSA, err := svc.ObjectSetSearch(ctx, redactedCaller, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Warehouse"}},
				Link: "costCenter",
			},
		},
		PageSize: 10,
	})
	if err != nil || len(redactedSA.Data) != 0 {
		t.Fatalf("expected SearchAround empty when FK redacted, got %+v err=%v", redactedSA, err)
	}
	if slices.Contains(p1.Data[0].Redacted, "name") {
		t.Fatalf("unexpected redaction of non-sensitive name: %v", p1.Data[0].Redacted)
	}
}

type staticFedResolver struct {
	byProvider map[string][]FederationConsumerRef
}

func (r staticFedResolver) ListDownstreamConsumers(_ context.Context, provider string) ([]FederationConsumerRef, error) {
	return r.byProvider[provider], nil
}

type staticBranchChecker struct {
	allow map[string]bool // "actor|ont|branch" -> allowed
}

func (b staticBranchChecker) CheckBranchReadAccess(_ context.Context, c Caller, targetOnt, branch string) error {
	if b.allow[c.ID+"|"+targetOnt+"|"+branch] {
		return nil
	}
	return apperr.New(403, "TARGET_BRANCH_FORBIDDEN", "forbidden draft branch")
}

func TestReverseCrossOntologyLinksSearchAroundDerivedMaskingAndPolymorphicInterface(t *testing.T) {
	coreFiles, d1 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: enterprise_core
  displayName: Enterprise Core
  exports:
    interfaceTypes: [CostBearing]
    objectTypes: [CostCenter]
`)},
		"interfaces.yaml": &fstest.MapFile{Data: []byte(`interfaceTypes:
  - apiName: CostBearing
    properties:
      costCenterId: { type: string, required: true }
      amount: { type: double }
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: CostCenter
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      secretCode:
        type: string
        sensitivity: CONFIDENTIAL
      rebateRate:
        type: double
        maskingPolicy:
          combine: ANY
          maskMode: NULL
          rules:
            - "'rebate_viewer' IN actor.groups"
`)},
	}, "")
	coreOnt, d2 := spec.Compile(coreFiles)
	if append(d1, d2...).HasErrors(false) {
		t.Fatalf("core compile: %s", append(d1, d2...))
	}
	coreOnt.Version = 3

	opsFiles, d3 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: supply_ops
  displayName: Supply Ops
  imports:
    - alias: core
      ontology: enterprise_core
      minVersion: 1
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: PurchaseOrder
    primaryKey: id
    titleProperty: id
    implements: [core.CostBearing]
    properties:
      id: { type: string, required: true }
      costCenterId: { type: string, required: true }
      amount: { type: double }
      ccName:
        type: string
        derived:
          select: { link: costCenter, property: name }
      ccSecret:
        type: string
        derived:
          select: { link: costCenter, property: secretCode }
      ccRebate:
        type: double
        derived:
          select: { link: costCenter, property: rebateRate }
`)},
		"links.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: orderCostCenter
    targetOntology: core
    from: { objectType: PurchaseOrder, apiName: costCenter, cardinality: ONE }
    to: { objectType: CostCenter, apiName: purchaseOrders, cardinality: MANY }
    foreignKey: { on: from, property: costCenterId }
`)},
	}, "")
	opsOnt, d4 := spec.CompileWithOptions(opsFiles, spec.CompileOptions{
		Upstream: map[string]*spec.CompiledOntology{"enterprise_core": coreOnt},
	})
	if append(d3, d4...).HasErrors(false) {
		t.Fatalf("ops compile: %s", append(d3, d4...))
	}
	opsOnt.Version = 2

	mem := &fedSetStore{scopedMemSetStore: &scopedMemSetStore{fakeStore: &fakeStore{objs: []*objstore.Object{
		{Ref: objstore.ObjectRef{Type: "CostCenter", PK: "CC-1"}, RID: "ri.core.cc.1", Version: 1,
			Props: map[string]any{"id": "CC-1", "name": "APAC Ops", "secretCode": "TOP-SEC-1", "rebateRate": 0.15}},
		{Ref: objstore.ObjectRef{Type: "PurchaseOrder", PK: "PO-1"}, RID: "ri.ops.po.1", Version: 1,
			Props: map[string]any{"id": "PO-1", "costCenterId": "CC-1", "amount": 100.0, "ccName": "APAC Ops", "ccSecret": "TOP-SEC-1", "ccRebate": 0.15}},
		{Ref: objstore.ObjectRef{Type: "PurchaseOrder", PK: "PO-2"}, RID: "ri.ops.po.2", Version: 1,
			Markings: []string{"COMPARTMENT:RESTRICTED_OPS"},
			Props:    map[string]any{"id": "PO-2", "costCenterId": "CC-1", "amount": 300.0, "ccName": "APAC Ops", "ccSecret": "TOP-SEC-1", "ccRebate": 0.15}},
	}}}}

	ref, ok := extractConsumerFederationRef("enterprise_core", opsOnt)
	if !ok || len(ref.ReverseLinks) != 1 || len(ref.InterfaceImpls["CostBearing"]) != 1 {
		t.Fatalf("unexpected consumer ref: %+v ok=%v", ref, ok)
	}

	clearances, _ := authz.ParseClearances("finance=CONFIDENTIAL")
	svc := &Service{
		Ontologies: &mapOntSource{
			byName:     map[string]*spec.CompiledOntology{"enterprise_core": coreOnt, "supply_ops": opsOnt},
			lastBranch: map[string]string{},
		},
		Store:      mem,
		Authz:      allowAllAuthz{},
		Clearances: clearances,
		Federation: staticFedResolver{byProvider: map[string][]FederationConsumerRef{
			"enterprise_core": {ref},
		}},
		BranchAccess: staticBranchChecker{allow: map[string]bool{
			"alice|supply_ops|feat/draft": true,
		}},
	}

	// 1. Reverse Links from enterprise_core.CostCenter -> supply_ops.PurchaseOrder (respects CBAC markings).
	coreCtx := omsclient.WithOntology(context.Background(), "enterprise_core")
	stdCaller := Caller{ID: "bob", Kind: "USER"}
	revLinks, err := svc.Links(coreCtx, stdCaller, nil, "CostCenter", "CC-1", "purchaseOrders", 10)
	if err != nil || len(revLinks.Data) != 1 || revLinks.Data[0].PK != "PO-1" || revLinks.Data[0].Ontology != "supply_ops" {
		t.Fatalf("expected only PO-1 via reverse link, got %+v err=%v", revLinks, err)
	}

	// 2. Reverse ObjectSetSearch searchAround (qualified & unqualified).
	revSA, err := svc.ObjectSetSearch(coreCtx, stdCaller, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "CostCenter"}},
				Link: "supply_ops.purchaseOrders",
			},
		},
		PageSize: 10,
	})
	if err != nil || len(revSA.Data) != 1 || revSA.Data[0].PK != "PO-1" || revSA.Data[0].Ontology != "supply_ops" {
		t.Fatalf("expected PO-1 via reverse searchAround, got %+v err=%v", revSA, err)
	}

	// 3. Draft branch authorization: bob denied 403 TARGET_BRANCH_FORBIDDEN; alice allowed 200.
	draftCtx := WithTargetBranches(coreCtx, "supply_ops=feat/draft")
	if _, err := svc.Links(draftCtx, stdCaller, nil, "CostCenter", "CC-1", "purchaseOrders", 10); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("expected 403 TARGET_BRANCH_FORBIDDEN for bob, got %v", err)
	}
	alice := Caller{ID: "alice", Kind: "USER", Groups: []string{"finance", "rebate_viewer"}, Markings: []string{"COMPARTMENT:RESTRICTED_OPS"}}
	aliceRev, err := svc.Links(draftCtx, alice, nil, "CostCenter", "CC-1", "purchaseOrders", 10)
	if err != nil || len(aliceRev.Data) != 2 {
		t.Fatalf("expected alice to see 2 POs on authorized draft branch, got %+v err=%v", aliceRev, err)
	}

	// 4. Cross-ontology derived post-read redaction (sensitivity + cell maskingPolicy) & filter guard!
	opsCtx := omsclient.WithOntology(context.Background(), "supply_ops")
	poBob, _, err := svc.Get(opsCtx, stdCaller, nil, "PurchaseOrder", "PO-1")
	if err != nil {
		t.Fatalf("bob Get PO-1: %v", err)
	}
	if poBob.Properties["ccName"] != "APAC Ops" {
		t.Fatalf("expected ccName visible, got %v", poBob.Properties["ccName"])
	}
	if poBob.Properties["ccSecret"] != nil || !slices.Contains(poBob.Redacted, "ccSecret") {
		t.Fatalf("expected ccSecret redacted for bob, got val=%v redacted=%v", poBob.Properties["ccSecret"], poBob.Redacted)
	}
	if poBob.Properties["ccRebate"] != nil || !slices.Contains(poBob.Redacted, "ccRebate") {
		t.Fatalf("expected ccRebate cell-masked -> redacted for bob, got val=%v redacted=%v", poBob.Properties["ccRebate"], poBob.Redacted)
	}
	// Filtering on ccSecret without CONFIDENTIAL clearance fails closed with 403 FIELD_NOT_PERMITTED.
	if _, err := svc.Search(opsCtx, stdCaller, "PurchaseOrder", SearchRequest{
		Where: &objstore.Where{Eq: &objstore.Cmp{Field: "ccSecret", Value: "TOP-SEC-1"}},
	}); err == nil {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED filtering on cross-ontology CONFIDENTIAL derived prop")
	}
	// Alice (has finance + rebate_viewer) sees both ccSecret and ccRebate unredacted.
	poAlice, _, err := svc.Get(opsCtx, alice, nil, "PurchaseOrder", "PO-1")
	if err != nil {
		t.Fatalf("alice Get PO-1: %v", err)
	}
	if poAlice.Properties["ccSecret"] != "TOP-SEC-1" || poAlice.Properties["ccRebate"] != 0.15 || len(poAlice.Redacted) != 0 {
		t.Fatalf("expected alice to see unredacted cross-ontology derived props, got props=%v redacted=%v", poAlice.Properties, poAlice.Redacted)
	}

	// 5. Polymorphic InterfaceSearch & InterfaceAggregate with IncludeFederated: true on upstream CostBearing (0 local implementers!).
	if _, err := svc.InterfaceSearch(coreCtx, alice, "CostBearing", SearchRequest{PageSize: 10}); err == nil {
		t.Fatalf("expected INTERFACE_NOT_IMPLEMENTED without includeFederated when upstream has 0 local implementers")
	}
	fedIfPage, err := svc.InterfaceSearch(coreCtx, alice, "CostBearing", SearchRequest{PageSize: 10, IncludeFederated: true})
	if err != nil || len(fedIfPage.Data) != 2 || fedIfPage.Data[0].Ontology != "supply_ops" {
		t.Fatalf("expected 2 federated PurchaseOrder rows across CostBearing, got %+v err=%v", fedIfPage, err)
	}
	// Bob only sees PO-1 (PO-2 requires COMPARTMENT:RESTRICTED_OPS).
	fedIfBob, err := svc.InterfaceSearch(coreCtx, stdCaller, "CostBearing", SearchRequest{PageSize: 10, IncludeFederated: true})
	if err != nil || len(fedIfBob.Data) != 1 || fedIfBob.Data[0].PK != "PO-1" {
		t.Fatalf("expected bob to see only PO-1 via federated interface search, got %+v err=%v", fedIfBob, err)
	}

	// 6. Ambiguous reverse link name across two downstream consumers returns 409 AMBIGUOUS_FEDERATED_LINK.
	ref2 := ref
	ref2.ConsumerOntology = "other_ops"
	ref2.ReverseLinks = []spec.ReverseFederationLink{{
		LinkType: "orderCostCenter", ConsumerOntology: "other_ops", ConsumerObjectType: "Invoice",
		FKProperty: "costCenterId", ProviderObjectType: "CostCenter", ReverseNavName: "purchaseOrders", Cardinality: spec.CardMany,
	}}
	svc.Federation = staticFedResolver{byProvider: map[string][]FederationConsumerRef{
		"enterprise_core": {ref, ref2},
	}}
	if _, err := svc.Links(coreCtx, stdCaller, nil, "CostCenter", "CC-1", "purchaseOrders", 10); err == nil || !strings.Contains(err.Error(), "multiple downstream") {
		t.Fatalf("expected 409 AMBIGUOUS_FEDERATED_LINK, got %v", err)
	}
	// Qualified "supply_ops.purchaseOrders" succeeds unambiguously.
	if qualPage, err := svc.Links(coreCtx, stdCaller, nil, "CostCenter", "CC-1", "supply_ops.purchaseOrders", 10); err != nil || len(qualPage.Data) != 1 {
		t.Fatalf("expected qualified reverse link to succeed, got %+v err=%v", qualPage, err)
	}
}

func TestVirtualTableFederationLimitExceeded422(t *testing.T) {
	coreOnt, opsOnt := compileFederationPair(t)
	// Mark Warehouse as VIRTUAL to exercise the batched 5,000-key cap -> 422 FEDERATION_VIRTUAL_LIMIT_EXCEEDED.
	opsOnt.ObjectTypes["Warehouse"].Datasource = &spec.Datasource{Mode: spec.DatasourceModeVirtual}

	objs := make([]*objstore.Object, 0, MaxFederatedVirtualKeys+5)
	for i := 0; i < MaxFederatedVirtualKeys+2; i++ {
		pk := fmt.Sprintf("WH-%05d", i)
		objs = append(objs, &objstore.Object{
			Ref:   objstore.ObjectRef{Type: "Warehouse", PK: pk},
			RID:   "ri.ops.wh." + pk,
			Props: map[string]any{"id": pk, "name": pk, "costCenterId": fmt.Sprintf("CC-%05d", i)},
		})
	}
	mem := &fedSetStore{scopedMemSetStore: &scopedMemSetStore{fakeStore: &fakeStore{objs: objs}}}
	clearances, _ := authz.ParseClearances("finance=CONFIDENTIAL")
	svc := &Service{
		Ontologies: &mapOntSource{
			byName: map[string]*spec.CompiledOntology{"enterprise_core": coreOnt, "supply_ops": opsOnt},
		},
		Store:      mem,
		Authz:      allowAllAuthz{},
		Clearances: clearances,
	}
	// Override storeForObjectType fallback in unit test by resetting Mode after detection? Instead test via SearchAround:
	// Wait: storeForObjectType routes IsVirtualTable() to virtualStoreAdapter; to test the 5000 limit cleanly without
	// external SQL connector, mark CostCenter (target) as VIRTUAL while Warehouse (source) is in mem!
	opsOnt.ObjectTypes["Warehouse"].Datasource = nil
	coreOnt.ObjectTypes["CostCenter"].Datasource = &spec.Datasource{Mode: spec.DatasourceModeVirtual}

	ctx := omsclient.WithOntology(context.Background(), "supply_ops")
	finCaller := Caller{ID: "alice", Kind: "USER", Groups: []string{"finance"}}
	_, err := svc.ObjectSetSearch(ctx, finCaller, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Warehouse"}},
				Link: "costCenter",
			},
		},
		PageSize: 10,
	})
	if err == nil {
		t.Fatalf("expected 422 FEDERATION_VIRTUAL_LIMIT_EXCEEDED, got nil")
	}
	ae := apperr.As(err)
	if ae.HTTPStatus != 422 || ae.Code != "FEDERATION_VIRTUAL_LIMIT_EXCEEDED" {
		t.Fatalf("expected 422 FEDERATION_VIRTUAL_LIMIT_EXCEEDED, got %d %s: %v", ae.HTTPStatus, ae.Code, err)
	}
}
