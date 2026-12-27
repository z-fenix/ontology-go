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
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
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
