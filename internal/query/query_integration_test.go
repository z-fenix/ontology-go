//go:build integration

package query

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
)

// setAuthz answers Check and ListObjects from the same map of visible work orders, so every
// strategy must return identical results.
type setAuthz struct {
	visible    map[string]map[string]bool
	aircraft   []string // listed for every user; Check allows all aircraft
	incomplete bool
}

func (a *setAuthz) Check(_ context.Context, user, _, object string) (bool, error) {
	id, ok := strings.CutPrefix(object, "work_order:")
	if !ok {
		return true, nil
	}
	return a.visible[user][id], nil
}

func (a *setAuthz) ListObjects(_ context.Context, user, _, objectType string) (authz.ListResult, error) {
	if objectType != "work_order" {
		return authz.ListResult{IDs: a.aircraft, Complete: true}, nil
	}
	var ids []string
	for id := range a.visible[user] {
		ids = append(ids, id)
	}
	return authz.ListResult{IDs: ids, Complete: !a.incomplete}, nil
}

func integrationService(t *testing.T) (*Service, *setAuthz) {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ont := loadOntology(t)
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	store := objstore.New(pool)
	az := &setAuthz{visible: map[string]map[string]bool{"user:alice": {}}}
	var edits []objstore.Edit
	statuses := []string{"OPEN", "IN_PROGRESS", "DONE"}
	for i := 1; i <= 30; i++ {
		pk := fmt.Sprintf("WO-%02d", i)
		edits = append(edits, objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: pk},
			Changes: map[string]any{"summary": "s", "status": statuses[i%3], "tailNumber": "B-1234", "priority": int64(i%5 + 1)}})
		if i%4 != 0 {
			az.visible["user:alice"][pk] = true // alice sees 23 of 30
		}
	}
	for i := 1; i <= 5; i++ {
		edits = append(edits, objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Technician", PK: fmt.Sprintf("T-%d", i)},
			Changes: map[string]any{"name": fmt.Sprintf("Tech %d", i)}})
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, edits)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return &Service{Ontologies: fakeOnt{ont}, Store: store, Authz: az}, az
}

func searchAll(t *testing.T, s *Service, typ string, req SearchRequest) ([]string, string) {
	t.Helper()
	var pks []string
	mode := ""
	for i := 0; i < 100; i++ {
		page, err := s.Search(context.Background(), alice, typ, req)
		if err != nil {
			t.Fatal(err)
		}
		mode = page.Visibility
		for _, o := range page.Data {
			pks = append(pks, o.PK)
		}
		if req.PageToken = page.NextPageToken; req.PageToken == "" {
			return pks, mode
		}
	}
	t.Fatal("too many pages")
	return nil, ""
}

func TestIntegrationStrategiesAgree(t *testing.T) {
	s, az := integrationService(t)
	req := SearchRequest{
		PageSize: 4,
		Where:    &objstore.Where{In: &objstore.InCmp{Field: "status", Values: []any{"OPEN", "DONE"}}},
		OrderBy:  []objstore.OrderBy{{Field: "priority", Direction: "desc"}},
	}
	agg := AggregateRequest{GroupBy: []string{"status"}, Metrics: []objstore.Metric{{Op: "count"}, {Op: "sum", Field: "priority"}}}

	type outcome struct {
		search, aggregate string
	}
	run := func(want string) outcome {
		t.Helper()
		pks, mode := searchAll(t, s, "WorkOrder", req)
		if mode != want {
			t.Fatalf("search visibility = %s, want %s", mode, want)
		}
		res, err := s.Aggregate(context.Background(), alice, "WorkOrder", agg)
		if err != nil {
			t.Fatal(err)
		}
		if res.Visibility != want {
			t.Fatalf("aggregate visibility = %s, want %s", res.Visibility, want)
		}
		groups := map[string]string{}
		for _, g := range res.Groups {
			groups[fmt.Sprint(g.Group["status"])] = fmt.Sprint(g.Metrics["count"], "/", g.Metrics["sum_priority"])
		}
		return outcome{strings.Join(pks, ","), fmt.Sprint(groups)}
	}

	perObject := run(VisibilityPerObject)
	if perObject.search == "" {
		t.Fatal("no visible results")
	}
	for _, pk := range strings.Split(perObject.search, ",") {
		if !az.visible["user:alice"][pk] {
			t.Fatalf("%s is not visible to alice", pk)
		}
	}

	s.Visible = &authz.VisibleSets{Lister: az, TTL: -1}
	if got := run(VisibilityPushdown); got != perObject {
		t.Errorf("pushdown = %+v\nper-object = %+v", got, perObject)
	}

	az.incomplete = true
	if got := run(VisibilityPerObject); got != perObject {
		t.Errorf("fallback = %+v\nper-object = %+v", got, perObject)
	}

	tech, mode := searchAll(t, s, "Technician", SearchRequest{PageSize: 2})
	if len(tech) != 5 || mode != VisibilityNone {
		t.Errorf("technicians = %v (%s)", tech, mode)
	}
}

func TestIntegrationSearchRestrictPKs(t *testing.T) {
	s, _ := integrationService(t)
	st := s.Store.(*objstore.Store)
	ont := loadOntology(t)
	objs, more, err := st.Search(context.Background(), ont, "WorkOrder", objstore.SearchQuery{
		RestrictPKs: []string{"WO-03", "WO-01", "WO-99"}, Limit: 10})
	if err != nil || more || len(objs) != 2 || objs[0].Ref.PK != "WO-01" || objs[1].Ref.PK != "WO-03" {
		t.Fatalf("restricted search = %v, %v, %v", objs, more, err)
	}
	none, _, err := st.Search(context.Background(), ont, "WorkOrder", objstore.SearchQuery{RestrictPKs: []string{}, Limit: 10})
	if err != nil || len(none) != 0 {
		t.Errorf("an empty restriction must match nothing: %v, %v", none, err)
	}
}
