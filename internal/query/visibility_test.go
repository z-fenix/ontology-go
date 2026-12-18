package query

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
)

// fakeLister plays OpenFGA ListObjects: allowed maps "user:<id>" to visible work order ids.
type fakeLister struct {
	mu         sync.Mutex
	allowed    map[string][]string
	incomplete bool
	err        error
	calls      int
	consistent []bool
}

func (f *fakeLister) ListObjects(ctx context.Context, user, relation, objectType string) (authz.ListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.consistent = append(f.consistent, authz.HigherConsistency(ctx))
	if f.err != nil {
		return authz.ListResult{}, f.err
	}
	if relation != "viewer" || objectType != "work_order" {
		return authz.ListResult{Complete: true}, nil
	}
	return authz.ListResult{IDs: append([]string(nil), f.allowed[user]...), Complete: !f.incomplete}, nil
}

func (f *fakeLister) snapshot() (int, []bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, append([]bool(nil), f.consistent...)
}

// pushdownFixture returns a service whose Check denies alice WO-2 and WO-4 and whose ListObjects
// agrees, so both strategies must give the same answers.
func pushdownFixture(t *testing.T) (*Service, *fakeLister) {
	s, _ := fixture(t)
	s.Authz = denyAuthz{deny: map[string]bool{"user:alice|work_order:WO-2": true, "user:alice|work_order:WO-4": true}}
	fl := &fakeLister{allowed: map[string][]string{"user:alice": {"WO-5", "WO-1", "WO-3"}}}
	s.Visible = &authz.VisibleSets{Lister: fl}
	return s, fl
}

func allPages(t *testing.T, s *Service, c Caller, size int) ([]string, []string) {
	t.Helper()
	var pks, modes []string
	tok := ""
	for i := 0; i < 10; i++ {
		page, err := s.Search(context.Background(), c, "WorkOrder", SearchRequest{PageSize: size, PageToken: tok})
		if err != nil {
			t.Fatal(err)
		}
		modes = append(modes, page.Visibility)
		for _, o := range page.Data {
			pks = append(pks, o.PK)
		}
		if tok = page.NextPageToken; tok == "" {
			break
		}
	}
	return pks, modes
}

func TestPushdownSearchMatchesPerObject(t *testing.T) {
	s, fl := pushdownFixture(t)
	got, modes := allPages(t, s, alice, 2)
	if strings.Join(got, ",") != "WO-1,WO-3,WO-5" || modes[0] != VisibilityPushdown {
		t.Fatalf("pushdown pages = %v (%v)", got, modes)
	}
	// Push-down needs no Check at all: an authorizer that always fails must not matter.
	s.Authz = denyAuthz{err: errors.New("check must not be called")}
	if again, _ := allPages(t, s, alice, 2); strings.Join(again, ",") != "WO-1,WO-3,WO-5" {
		t.Fatalf("pushdown without checks = %v", again)
	}
	if fl.calls != 1 {
		t.Errorf("ListObjects calls = %d, want 1 (cached)", fl.calls)
	}

	ref, _ := pushdownFixture(t)
	ref.Visible = nil
	want, modes := allPages(t, ref, alice, 2)
	if strings.Join(want, ",") != strings.Join(got, ",") || modes[0] != VisibilityPerObject {
		t.Errorf("per-object = %v (%v), pushdown = %v", want, modes, got)
	}
}

func TestPushdownFallsBackWhenIncomplete(t *testing.T) {
	for name, mutate := range map[string]func(*Service, *fakeLister){
		"truncated": func(_ *Service, fl *fakeLister) { fl.incomplete = true },
		"too many":  func(s *Service, _ *fakeLister) { s.Visible.MaxIDs = 2 },
		"error":     func(_ *Service, fl *fakeLister) { fl.err = errors.New("list objects down") },
	} {
		s, fl := pushdownFixture(t)
		mutate(s, fl)
		got, modes := allPages(t, s, alice, 2)
		if strings.Join(got, ",") != "WO-1,WO-3,WO-5" || modes[0] != VisibilityPerObject {
			t.Errorf("%s: pages = %v (%v), want per-object results", name, got, modes)
		}
	}
}

func TestPageTokenKeepsItsStrategy(t *testing.T) {
	// A per-object first page continues per-object even once push-down is available.
	s, _ := pushdownFixture(t)
	vis := s.Visible
	s.Visible = nil
	first, err := s.Search(context.Background(), alice, "WorkOrder", SearchRequest{PageSize: 1})
	if err != nil || first.Visibility != VisibilityPerObject {
		t.Fatalf("first = %+v, %v", first, err)
	}
	s.Visible = vis
	next, err := s.Search(context.Background(), alice, "WorkOrder", SearchRequest{PageSize: 1, PageToken: first.NextPageToken})
	if err != nil || next.Visibility != VisibilityPerObject || next.Data[0].PK != "WO-3" {
		t.Fatalf("next = %+v, %v", next, err)
	}

	// A push-down page cannot continue once the visible set is no longer usable.
	s2, fl := pushdownFixture(t)
	first, err = s2.Search(context.Background(), alice, "WorkOrder", SearchRequest{PageSize: 1})
	if err != nil || first.Visibility != VisibilityPushdown || first.NextPageToken == "" {
		t.Fatalf("pushdown first = %+v, %v", first, err)
	}
	fl.incomplete = true
	s2.Visible.Flush()
	_, err = s2.Search(context.Background(), alice, "WorkOrder", SearchRequest{PageSize: 1, PageToken: first.NextPageToken})
	if code(t, err) != "PAGE_TOKEN_EXPIRED" {
		t.Fatalf("err = %v", err)
	}
}

func TestPushdownAggregate(t *testing.T) {
	s, _ := pushdownFixture(t)
	res, err := s.Aggregate(context.Background(), alice, "WorkOrder", AggregateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Visibility != VisibilityPushdown || res.Groups[0].Metrics["restrict"] != "WO-1,WO-3,WO-5" {
		t.Errorf("aggregate = %+v %v", res, res.Groups[0].Metrics)
	}
	s.Visible = nil
	res, err = s.Aggregate(context.Background(), alice, "WorkOrder", AggregateRequest{})
	if err != nil || res.Visibility != VisibilityPerObject || res.Groups[0].Metrics["restrict"] != "WO-1,WO-3,WO-5" {
		t.Errorf("per-object aggregate = %+v, %v", res, err)
	}
	tech, err := s.Aggregate(context.Background(), alice, "Technician", AggregateRequest{})
	if err != nil || tech.Visibility != VisibilityNone {
		t.Errorf("type without authz = %+v, %v", tech, err)
	}
}

// openFGAIDs refuses the user names OpenFGA refuses: it splits type and ID at the only colon.
type openFGAIDs struct{ authz.Authorizer }

func (a openFGAIDs) Check(ctx context.Context, user, relation, object string) (bool, error) {
	if strings.Count(user, ":") != 1 {
		return false, errors.New("invalid 'user' value " + user)
	}
	return a.Authorizer.Check(ctx, user, relation, object)
}

func TestPushdownAgents(t *testing.T) {
	s, fl := pushdownFixture(t)
	fl.allowed["user:bob"] = []string{"WO-2", "WO-3", "WO-4"}
	s.Authz = openFGAIDs{denyAuthz{deny: map[string]bool{"user:bob|work_order:WO-1": true, "user:bob|work_order:WO-5": true}}}
	agent := Caller{ID: "agent:ontology-agent-delegator", Kind: "AGENT", OnBehalfOf: "bob"}
	if got, modes := allPages(t, s, agent, 10); strings.Join(got, ",") != "WO-2,WO-3,WO-4" || modes[0] != VisibilityPushdown {
		t.Errorf("agent sees %v (%v), want what bob sees", got, modes)
	}
	visible := s.Visible
	s.Visible = nil
	if got, modes := allPages(t, s, agent, 10); strings.Join(got, ",") != "WO-2,WO-3,WO-4" || modes[0] != VisibilityPerObject {
		t.Errorf("object by object the agent sees %v (%v), want what bob sees", got, modes)
	}
	s.Visible = visible
	if got, modes := allPages(t, s, Caller{ID: "agent-1", Kind: "AGENT"}, 10); len(got) != 0 || modes[0] != VisibilityPushdown {
		t.Errorf("agent acting for nobody sees %v (%v)", got, modes)
	}
}

func TestLinksUseVisibleSet(t *testing.T) {
	s, fl := pushdownFixture(t)
	fl.allowed["user:alice"] = []string{"WO-1", "WO-5"}
	s.Authz = denyAuthz{} // Check allows everything: only the visible set can drop WO-3
	page, err := s.Links(context.Background(), alice, nil, "Aircraft", "B-1", "workOrders", 10)
	if err != nil {
		t.Fatal(err)
	}
	var pks []string
	for _, o := range page.Data {
		pks = append(pks, o.PK)
	}
	if strings.Join(pks, ",") != "WO-1,WO-5" || page.Visibility != VisibilityPushdown {
		t.Errorf("links = %v (%s)", pks, page.Visibility)
	}
}

func TestConsistencyHeaderBypassesCache(t *testing.T) {
	s, fl := pushdownFixture(t)
	h := &Handler{Service: s, Ontology: "mro", Auth: auth.HeaderAuthenticator{}}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()
	post := func(consistency string) {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+"/api/v1/ontologies/mro/objects/WorkOrder/search", strings.NewReader(`{}`))
		req.Header.Set("X-Actor", "alice")
		if consistency != "" {
			req.Header.Set(ConsistencyHeader, consistency)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	}
	post("")
	post("")
	post("HIGHER_CONSISTENCY")
	calls, flags := fl.snapshot()
	if calls != 2 || flags[0] || !flags[1] {
		t.Errorf("calls = %d, consistency flags = %v; want a cached second call and a fresh third", calls, flags)
	}
}
