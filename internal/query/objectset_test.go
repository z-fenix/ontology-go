package query

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// scopedMemSetStore wraps fakeStore and implements SetStore so unit tests can exercise 2-phase SQL
// RowScope pushdown, UNION ALL InterfaceAggregate(groupBy), and ObjectSet algebra without Postgres.
type scopedMemSetStore struct {
	*fakeStore
	lastScope *objstore.RowScope
	lastVis   objstore.VisMap
}

func evalScopeInMem(ont *spec.CompiledOntology, all []*objstore.Object, o *objstore.Object, sc *objstore.RowScope) bool {
	if sc == nil || sc.All {
		return true
	}
	if sc.None {
		return false
	}
	if len(sc.Or) > 0 {
		for i := range sc.Or {
			if evalScopeInMem(ont, all, o, &sc.Or[i]) {
				return true
			}
		}
		return false
	}
	if len(sc.And) > 0 {
		for i := range sc.And {
			if !evalScopeInMem(ont, all, o, &sc.And[i]) {
				return false
			}
		}
		return true
	}
	if sc.Not != nil {
		return !evalScopeInMem(ont, all, o, sc.Not)
	}
	if sc.PKIn != nil {
		for _, id := range sc.PKIn.PKs {
			if o.Ref.PK == id {
				return true
			}
		}
		return false
	}
	if sc.PropIn != nil {
		v := fmt.Sprint(o.Props[sc.PropIn.Property])
		for _, want := range sc.PropIn.Values {
			if v == want {
				return true
			}
		}
		return false
	}
	if sc.Parent != nil {
		fk := fmt.Sprint(o.Props[sc.Parent.FKProperty])
		for _, p := range all {
			if p.Ref.Type == sc.Parent.ParentType && p.Ref.PK == fk {
				return evalScopeInMem(ont, all, p, &sc.Parent.Pred)
			}
		}
		return false
	}
	return true
}

func (m *scopedMemSetStore) filterVisible(ont *spec.CompiledOntology, typ string, pks []string, sc *objstore.RowScope, vis objstore.VisMap) []*objstore.Object {
	m.lastScope = sc
	m.lastVis = vis
	rows := m.ofType(typ)
	if ta, has := vis[typ]; has {
		if pks == nil && ta.PKs != nil {
			pks = ta.PKs
		}
		if sc == nil && ta.Scope != nil {
			sc = ta.Scope
		}
	}
	var out []*objstore.Object
	keepPK := map[string]bool{}
	if pks != nil {
		for _, pk := range pks {
			keepPK[pk] = true
		}
	}
	for _, o := range rows {
		if pks != nil && !keepPK[o.Ref.PK] {
			continue
		}
		if sc != nil && !evalScopeInMem(ont, m.objs, o, sc) {
			continue
		}
		out = append(out, o)
	}
	return out
}

func (m *scopedMemSetStore) Search(_ context.Context, ont *spec.CompiledOntology, typ string, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	all := m.filterVisible(ont, typ, q.RestrictPKs, q.Scope, q.Vis)
	return pageObjects(all, q, compareNullsLast)
}

// nextPage is the page after a position, and the position that the next one continues after.
func nextPage(all []*objstore.Object, after *objstore.Position, limit int) ([]*objstore.Object, *objstore.Position, error) {
	objs, more, err := pageObjects(all, objstore.SearchQuery{After: after, Limit: limit}, compareNullsLast)
	if err != nil || !more {
		return objs, nil, err
	}
	return objs, objs[len(objs)-1].Position, nil
}

func (m *scopedMemSetStore) Aggregate(_ context.Context, ont *spec.CompiledOntology, typ string, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	all := m.filterVisible(ont, typ, q.RestrictPKs, q.Scope, q.Vis)
	return []objstore.AggRow{{Metrics: map[string]any{"count": int64(len(all))}}}, false, nil
}

func (m *scopedMemSetStore) GetManyScoped(ctx context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef, _ objstore.VisMap) (map[objstore.ObjectRef]*objstore.Object, error) {
	return m.GetMany(ctx, ont, refs)
}

func (m *scopedMemSetStore) LinksScoped(ctx context.Context, ont *spec.CompiledOntology, from objstore.ObjectRef, nav string, limit int, _ objstore.VisMap) ([]*objstore.Object, error) {
	return m.Links(ctx, ont, from, nav, limit)
}

func (m *scopedMemSetStore) InterfaceSearch(_ context.Context, ont *spec.CompiledOntology, _ string, q objstore.InterfaceSearchQuery) ([]*objstore.Object, *objstore.Position, error) {
	var all []*objstore.Object
	for _, t := range q.Types {
		all = append(all, m.filterVisible(ont, t, nil, nil, q.Vis)...)
	}
	return nextPage(all, q.After, q.Limit)
}

func (m *scopedMemSetStore) InterfaceAggregate(_ context.Context, ont *spec.CompiledOntology, _ string, q objstore.InterfaceAggQuery) ([]objstore.AggRow, bool, error) {
	var all []*objstore.Object
	for _, t := range q.Types {
		all = append(all, m.filterVisible(ont, t, nil, nil, q.Vis)...)
	}
	if len(q.GroupBy) == 0 {
		return []objstore.AggRow{{Metrics: map[string]any{"count": int64(len(all))}}}, false, nil
	}
	counts := map[string]int64{}
	for _, o := range all {
		k := fmt.Sprint(o.Props[q.GroupBy[0]])
		counts[k]++
	}
	var rows []objstore.AggRow
	for k, c := range counts {
		rows = append(rows, objstore.AggRow{Group: map[string]any{q.GroupBy[0]: k}, Metrics: map[string]any{"count": c}})
	}
	return rows, false, nil
}

func (m *scopedMemSetStore) ObjectSetSearch(_ context.Context, ont *spec.CompiledOntology, q objstore.ObjectSetSearchQuery) ([]*objstore.Object, *objstore.Position, error) {
	plan, err := objstore.InspectObjectSet(ont, q.Set, nil)
	if err != nil {
		return nil, nil, err
	}
	all := m.filterVisible(ont, plan.Target.Name, nil, nil, q.Vis)
	return nextPage(all, q.After, q.Limit)
}

func (m *scopedMemSetStore) ObjectSetAggregate(_ context.Context, ont *spec.CompiledOntology, q objstore.ObjectSetAggQuery) ([]objstore.AggRow, bool, error) {
	plan, err := objstore.InspectObjectSet(ont, q.Set, nil)
	if err != nil {
		return nil, false, err
	}
	all := m.filterVisible(ont, plan.Target.Name, nil, nil, q.Vis)
	return []objstore.AggRow{{Metrics: map[string]any{"count": int64(len(all))}}}, false, nil
}

type baseScopeLister struct {
	bases map[string][]string // "user|rel" -> base IDs
}

func (b baseScopeLister) ListObjects(_ context.Context, user, relation, objectType string) (authz.ListResult, error) {
	if objectType == "base" {
		return authz.ListResult{IDs: b.bases[user+"|"+relation], Complete: true}, nil
	}
	// Simulate 100k leaf objects exceeding MaxIDs!
	return authz.ListResult{Complete: false}, nil
}

func loadFGAModel(t *testing.T) *authz.Model {
	t.Helper()
	raw, err := os.ReadFile("../../deploy/openfga/model.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := authz.ParseModel(raw)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestTwoPhaseScopePushdownBypasses10kCeiling(t *testing.T) {
	ont := loadOntology(t)
	st := &scopedMemSetStore{fakeStore: &fakeStore{}}
	st.objs = append(st.objs,
		&objstore.Object{Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-SIN"}, Props: map[string]any{"tailNumber": "B-SIN", "baseAirport": "SIN", "status": "ACTIVE"}},
		&objstore.Object{Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-PEK"}, Props: map[string]any{"tailNumber": "B-PEK", "baseAirport": "PEK", "status": "ACTIVE"}},
	)
	for i := 1; i <= 25; i++ {
		tail := "B-SIN"
		if i%5 == 0 {
			tail = "B-PEK"
		}
		st.objs = append(st.objs, wo(fmt.Sprintf("WO-%02d", i), tail, "250.00"))
	}

	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      st,
		// Authz fails if per-object Check is ever called: proves 100% SQL pushdown!
		Authz: denyAuthz{err: errors.New("per-object Check must not be called under 2-phase scope pushdown")},
		// MaxIDs = 2 would force 1-phase ListObjects into per_object fallback, but 2-phase lists only 1 base ("SIN")!
		Visible:  &authz.VisibleSets{Lister: baseScopeLister{bases: map[string][]string{"user:alice|engineer": {"SIN"}}}, MaxIDs: 2, TTL: -1},
		FGAModel: loadFGAModel(t),
	}

	agg, err := svc.Aggregate(context.Background(), alice, "WorkOrder", AggregateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if agg.Visibility != VisibilityPushdown || agg.Groups[0].Metrics["count"] != int64(20) {
		t.Fatalf("2-phase aggregate = %+v (want 20 SIN work orders via pushdown)", agg)
	}
}

func TestDynamicVisibleToRelationUnlockAndAntiSideChannel(t *testing.T) {
	ont := loadOntology(t)
	ont.ObjectTypes["WorkOrder"].Properties["estimatedCost"].VisibleToRelation = "can_assign"

	st := &scopedMemSetStore{fakeStore: &fakeStore{}}
	st.objs = append(st.objs,
		&objstore.Object{Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-SIN"}, Props: map[string]any{"tailNumber": "B-SIN", "baseAirport": "SIN"}},
		&objstore.Object{Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-HKG"}, Props: map[string]any{"tailNumber": "B-HKG", "baseAirport": "HKG"}},
		wo("WO-SIN", "B-SIN", "500.00"),
		wo("WO-HKG", "B-HKG", "900.00"),
	)

	// Alice is engineer at SIN & HKG (can view both), but manager only at SIN (holds can_assign only on WO-SIN).
	az := denyAuthz{deny: map[string]bool{"user:alice|work_order:WO-HKG": true}}
	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      st,
		Authz:      az,
		Visible: &authz.VisibleSets{
			Lister: baseScopeLister{bases: map[string][]string{
				"user:alice|engineer": {"SIN", "HKG"},
				"user:alice|manager":  {"SIN"},
			}},
			TTL: -1,
		},
		FGAModel: loadFGAModel(t),
	}

	// Read path: WO-SIN unlocks estimatedCost dynamically; WO-HKG keeps estimatedCost redacted!
	page, err := svc.Search(context.Background(), alice, "WorkOrder", SearchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 2 {
		t.Fatalf("data = %+v", page.Data)
	}
	byPK := map[string]ObjectView{}
	for _, d := range page.Data {
		byPK[d.PK] = d
	}
	if byPK["WO-SIN"].Properties["estimatedCost"] != "500.00" || len(byPK["WO-SIN"].Redacted) != 0 {
		t.Errorf("WO-SIN should have estimatedCost unlocked: %+v", byPK["WO-SIN"])
	}
	if byPK["WO-HKG"].Properties["estimatedCost"] != nil || len(byPK["WO-HKG"].Redacted) != 1 {
		t.Errorf("WO-HKG should have estimatedCost redacted: %+v", byPK["WO-HKG"])
	}

	// Filter path: filtering on estimatedCost narrows SQL scope to can_assign (only WO-SIN evaluated, zero side-channel leak!).
	filtered, err := svc.Search(context.Background(), alice, "WorkOrder", SearchRequest{
		Where: &objstore.Where{Gt: &objstore.Cmp{Field: "estimatedCost", Value: "100.00"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Data) != 1 || filtered.Data[0].PK != "WO-SIN" {
		t.Fatalf("filtered with dynamic field scope = %+v", filtered.Data)
	}

	// Without SQL scope pushdown capability (Visible == nil), filtering on estimatedCost fails closed with 403 FIELD_NOT_PERMITTED.
	svcNoPushdown := &Service{Ontologies: fakeOnt{ont}, Store: st, Authz: authz.AllowAll{}}
	_, err = svcNoPushdown.Search(context.Background(), alice, "WorkOrder", SearchRequest{
		Where: &objstore.Where{Gt: &objstore.Cmp{Field: "estimatedCost", Value: "100.00"}},
	})
	if code(t, err) != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected FIELD_NOT_PERMITTED when scope cannot be pushed down, got %v", err)
	}
}

func TestObjectSetEndpointsAndVirtualLogVisibility(t *testing.T) {
	ont := loadOntology(t)
	ont.ObjectTypes["AssignWorkOrderLog"] = &spec.ObjectType{
		APIName:       "AssignWorkOrderLog",
		PrimaryKey:    "actionRid",
		TitleProperty: "actionRid",
		Virtual:       &spec.VirtualObject{Kind: spec.VirtualActionLog, ActionType: "assignWorkOrder"},
		Properties: map[string]*spec.Property{
			"actionRid":  {APIName: "actionRid", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
			"actorId":    {APIName: "actorId", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
			"onBehalfOf": {APIName: "onBehalfOf", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
			"status":     {APIName: "status", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
		},
		PropertyOrder: []string{"actionRid", "actorId", "onBehalfOf", "status"},
	}

	st := &scopedMemSetStore{fakeStore: &fakeStore{}}
	st.objs = append(st.objs,
		&objstore.Object{Ref: objstore.ObjectRef{Type: "AssignWorkOrderLog", PK: "run-alice"}, Version: 1, Props: map[string]any{"actionRid": "run-alice", "actorId": "alice", "status": "COMMITTED"}},
		&objstore.Object{Ref: objstore.ObjectRef{Type: "AssignWorkOrderLog", PK: "run-bob"}, Version: 1, Props: map[string]any{"actionRid": "run-bob", "actorId": "bob", "status": "COMMITTED"}},
	)

	svc := &Service{
		Ontologies:  fakeOnt{ont},
		Store:       st,
		Authz:       authz.AllowAll{},
		AuditGroups: []string{"auditors"},
	}
	h := &Handler{Service: svc, Ontology: "mro", Auth: auth.HeaderAuthenticator{}}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	// Non-auditor alice only sees her own virtual [Log] object; auditor sees all.
	aliceLogs, err := svc.Search(context.Background(), alice, "AssignWorkOrderLog", SearchRequest{})
	if err != nil || len(aliceLogs.Data) != 1 || aliceLogs.Data[0].PK != "run-alice" {
		t.Fatalf("alice virtual logs = %+v, %v", aliceLogs, err)
	}
	auditor := Caller{ID: "eve", Kind: "USER", Groups: []string{"auditors"}}
	allLogs, err := svc.Search(context.Background(), auditor, "AssignWorkOrderLog", SearchRequest{})
	if err != nil || len(allLogs.Data) != 2 {
		t.Fatalf("auditor virtual logs = %+v, %v", allLogs, err)
	}

	// Register 24h-TTL ObjectSet handle via HTTP POST /objectSets and search via handle.
	createBody, _ := json.Marshal(map[string]any{
		"objectSet": map[string]any{
			"base": map[string]any{"objectType": "AssignWorkOrderLog"},
		},
	})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ontologies/mro/objectSets", bytes.NewReader(createBody))
	req.Header.Set("X-Actor", "alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create objectSet: %v %v", resp, err)
	}
	var handle ObjectSetHandle
	_ = json.NewDecoder(resp.Body).Decode(&handle)
	resp.Body.Close()
	if handle.ObjectSetID == "" || handle.ObjectType != "AssignWorkOrderLog" || time.Until(handle.ExpiresAt) < 23*time.Hour {
		t.Fatalf("handle = %+v", handle)
	}

	sreq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ontologies/mro/objectSets/"+handle.ObjectSetID+"/search", bytes.NewReader([]byte(`{}`)))
	sreq.Header.Set("X-Actor", "alice")
	sresp, err := http.DefaultClient.Do(sreq)
	if err != nil || sresp.StatusCode != http.StatusOK {
		t.Fatalf("handle search: %v %v", sresp, err)
	}
	var page Page
	_ = json.NewDecoder(sresp.Body).Decode(&page)
	sresp.Body.Close()
	if len(page.Data) != 1 || page.Data[0].PK != "run-alice" {
		t.Fatalf("handle search page = %+v", page)
	}

	// InterfaceAggregate with GroupBy supported via SetStore.
	st.objs = append(st.objs,
		&objstore.Object{Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-1"}, Props: map[string]any{"tailNumber": "B-1", "status": "ACTIVE"}},
		wo("WO-1", "B-1", "10.00"),
	)
	ifAgg, err := svc.InterfaceAggregate(context.Background(), auditor, "StatusTracked", AggregateRequest{
		GroupBy: []string{"status"},
		Metrics: []objstore.Metric{{Op: "count"}},
	})
	if err != nil || len(ifAgg.Groups) != 2 {
		t.Fatalf("InterfaceAggregate(groupBy) = %+v, %v", ifAgg, err)
	}
}
