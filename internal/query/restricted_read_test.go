package query

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// restrictWorkOrders limits work orders to the aircraft named by the caller's "tail" attribute.
func restrictWorkOrders(ont *spec.CompiledOntology) {
	wo := *ont.ObjectTypes["WorkOrder"]
	wo.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: "tailNumber == actor.attributes.tail"}}}
	ont.ObjectTypes["WorkOrder"] = &wo
}

// tailOne may see B-1 only: WO-1, WO-3 and WO-5 of the fixture.
var tailOne = Caller{ID: "alice", Kind: "USER", Attributes: map[string]any{"tail": "B-1"}}

func pksOf(views []ObjectView) string {
	out := ""
	for _, v := range views {
		out += v.PK + " "
	}
	return out
}

func TestRestrictedViewAppliesWithVisibleSetPushdown(t *testing.T) {
	s, fl := pushdownFixture(t)
	fl.allowed["user:alice"] = []string{"WO-1", "WO-2", "WO-3"}
	s.Authz = denyAuthz{deny: map[string]bool{"user:alice|work_order:WO-4": true, "user:alice|work_order:WO-5": true}}
	restrictWorkOrders(s.Ontologies.(fakeOnt).o)
	ctx := context.Background()

	page, err := s.Search(ctx, tailOne, "WorkOrder", SearchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got := pksOf(page.Data); page.Visibility != VisibilityPushdown || got != "WO-1 WO-3 " {
		t.Errorf("search (%s) = %s, want WO-1 WO-3", page.Visibility, got)
	}
	res, err := s.Aggregate(ctx, tailOne, "WorkOrder", AggregateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Groups[0].Metrics["restrict"]; got != "WO-1,WO-3" {
		t.Errorf("aggregate counted %v, want WO-1,WO-3", got)
	}
}

func TestRestrictedViewAppliesToLinkedObjects(t *testing.T) {
	s, fl := pushdownFixture(t)
	fl.allowed["user:alice"] = []string{"WO-1", "WO-2", "WO-3", "WO-4"}
	s.Authz = allowAllAuthz{}
	restrictWorkOrders(s.Ontologies.(fakeOnt).o)
	for tail, want := range map[string]string{"B-1": "WO-1 WO-3 ", "B-2": ""} {
		c := Caller{ID: "alice", Kind: "USER", Attributes: map[string]any{"tail": tail}}
		page, err := s.Links(context.Background(), c, nil, "Aircraft", "B-1", "workOrders", 10)
		if err != nil {
			t.Fatal(err)
		}
		if got := pksOf(page.Data); got != want {
			t.Errorf("caller of %s: work orders of B-1 = %s, want %s", tail, got, want)
		}
	}
}

func TestRestrictedViewAppliesToSearchIndexHits(t *testing.T) {
	s, _ := searchFixture(t)
	srv := fakeOpenSearchServer(t, []string{"WO-2", "WO-4", "WO-1"}, nil)
	t.Cleanup(srv.Close)
	s.OpenSearch.URL = srv.URL
	restrictWorkOrders(s.Ontologies.(fakeOnt).o)
	page, err := s.TextSearch(context.Background(), tailOne, "WorkOrder", TextSearchRequest{Query: "brakes", PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 1 || page.Data[0].PK != "WO-1" {
		t.Errorf("hits = %+v, want WO-1 only: hidden hits are dropped and do not use up the page", page.Data)
	}
}

func TestRestrictedViewAppliesToVirtualTables(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"rate_id":"R-1","lane":"EAST"},{"rate_id":"R-2","lane":"WEST"}]}`))
	}))
	defer srv.Close()
	ont := virtualOntology(srv.URL)
	rate := ont.ObjectTypes["CarrierRate"]
	rate.Authz = &spec.ObjectAuthz{FGAType: "work_order"} // the type fakeLister answers for
	rate.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: "lane == actor.attributes.lane"}}}
	s := &Service{Ontologies: virtualStaticOnt{ont}, Store: &fakeStore{}, Authz: allowAllAuthz{},
		Visible: &authz.VisibleSets{Lister: &fakeLister{allowed: map[string][]string{"user:alice": {"R-1", "R-2"}}}}}
	c := Caller{ID: "alice", Kind: "USER", Attributes: map[string]any{"lane": "EAST"}}

	page, err := s.Search(context.Background(), c, "CarrierRate", SearchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got := pksOf(page.Data); got != "R-1 " {
		t.Errorf("search = %s, want R-1", got)
	}
	res, err := s.Aggregate(context.Background(), c, "CarrierRate", AggregateRequest{Metrics: []objstore.Metric{{Op: "count", Name: "n"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Groups) != 1 || res.Groups[0].Metrics["n"] != int64(1) {
		t.Errorf("aggregate = %+v, want one rate", res.Groups)
	}
}

// historyFixture is a work order that moved from aircraft B-2 to B-1 and is on B-1 now.
func historyFixture(t *testing.T, markings []string, currentTail string) *Service {
	ont := loadOntology(t)
	restrictWorkOrders(ont)
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	props := func(tail, summary string) map[string]any {
		return map[string]any{"workOrderId": "WO-1", "tailNumber": tail, "summary": summary}
	}
	cur := &objstore.Object{Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}, Markings: markings, Props: props(currentTail, "now")}
	return &Service{Ontologies: fakeOnt{ont}, Authz: allowAllAuthz{}, Store: stubHistoryStore{
		stubObjStore: stubObjStore{objs: map[objstore.ObjectRef]*objstore.Object{cur.Ref: cur}},
		snaps: []objstore.ObjectSnapshot{
			{ID: 3, Version: 3, Op: "MODIFY", BeforeProps: props("B-1", "moved"), AfterProps: props(currentTail, "now"), RecordedAt: at.Add(2 * time.Hour)},
			{ID: 2, Version: 2, Op: "MODIFY", BeforeProps: props("B-2", "other aircraft"), AfterProps: props("B-1", "moved"), RecordedAt: at.Add(time.Hour)},
			{ID: 1, Version: 1, Op: "CREATE", AfterProps: props("B-2", "other aircraft"), RecordedAt: at},
		},
	}}
}

func TestHistoryNeedsAccessToTheObject(t *testing.T) {
	ctx := context.Background()
	asOf := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	for name, s := range map[string]*Service{
		"instance marking": historyFixture(t, []string{"COMPARTMENT:FINANCE"}, "B-1"),
		"restricted view":  historyFixture(t, nil, "B-2"),
	} {
		if _, err := s.History(ctx, tailOne, nil, "WorkOrder", "WO-1", 10); err == nil || apperr.As(err).HTTPStatus != http.StatusNotFound {
			t.Errorf("%s: history of a hidden object: err = %v, want 404", name, err)
		}
		if _, _, err := s.GetAt(ctx, tailOne, nil, "WorkOrder", "WO-1", asOf); err == nil || apperr.As(err).HTTPStatus != http.StatusNotFound {
			t.Errorf("%s: past state of a hidden object: err = %v, want 404", name, err)
		}
	}
}

func TestHistoryHidesVersionsOutsideTheRestrictedView(t *testing.T) {
	s := historyFixture(t, nil, "B-1")
	h, err := s.History(context.Background(), tailOne, nil, "WorkOrder", "WO-1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Snapshots) != 2 {
		t.Fatalf("snapshots = %+v, want the two versions on B-1", h.Snapshots)
	}
	if moved := h.Snapshots[1]; moved.Version != 2 || moved.BeforeProps != nil || moved.AfterProps["summary"] != "moved" {
		t.Errorf("version 2 = %+v, want its state on B-1 without the earlier one", moved)
	}
}

func TestWatchReportsDeletionsOfVisibleObjectsOnly(t *testing.T) {
	ont := loadOntology(t)
	restrictWorkOrders(ont)
	gone := func(pk, tail string, markings ...string) *objstore.Object {
		o := wo(pk, tail, "1")
		o.Deleted, o.Markings = true, markings
		return o
	}
	st := &fakeStore{objs: []*objstore.Object{
		gone("WO-MARKED", "B-1", "COMPARTMENT:FINANCE"), gone("WO-OTHER-TAIL", "B-2"), gone("WO-NO-ACCESS", "B-1"), gone("WO-MINE", "B-1"),
	}}
	outbox := newMemOutboxWatcher()
	s := &Service{Ontologies: fakeOnt{ont}, Store: st, Outbox: outbox,
		Authz: denyAuthz{deny: map[string]bool{"user:alice|work_order:WO-NO-ACCESS": true}}}
	outbox.Push(OutboxEvent{OrgID: "default", Ontology: "mro", ObjectType: "WorkOrder", PK: "WO-0", Op: objstore.OpCreate})
	for _, pk := range []string{"WO-MARKED", "WO-OTHER-TAIL", "WO-NO-ACCESS", "WO-NEVER-EXISTED", "WO-MINE"} {
		outbox.Push(OutboxEvent{OrgID: "default", Ontology: "mro", ObjectType: "WorkOrder", PK: pk, Op: objstore.OpDelete})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var deleted []string
	err := s.WatchObjectSet(ctx, tailOne, WatchObjectSetRequest{
		ObjectSet:    &objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "WorkOrder"}},
		LastEventID:  1,
		PollInterval: 20 * time.Millisecond,
	}, func(event string, _ int64, payload any) error {
		if ev, ok := payload.(WatchEvent); ok && event == "DELETED" {
			deleted = append(deleted, ev.PK)
			if ev.PK == "WO-MINE" {
				cancel()
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 1 || deleted[0] != "WO-MINE" {
		t.Errorf("deletions = %v, want WO-MINE only", deleted)
	}
}
