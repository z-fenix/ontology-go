//go:build integration

package query

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), os.Getenv("ONTO_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// TestIntegrationRestrictedViewOnSQLReads runs against real SQL what restricted_read_test.go checks in memory.
func TestIntegrationRestrictedViewOnSQLReads(t *testing.T) {
	s, az := integrationService(t)
	store, pool := s.Store.(*objstore.Store), testPool(t)
	ont := s.Ontologies.(fakeOnt).o
	restrictWorkOrders(ont)
	ctx := context.Background()
	apply := func(edits ...objstore.Edit) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := store.ApplyEdits(ctx, tx, ont, edits)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Two of alice's 23 work orders move to the aircraft her attribute names; a third is marked as well.
	move := func(pk string) objstore.Edit {
		return objstore.Edit{Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: pk}, Changes: map[string]any{"tailNumber": "B-1"}}
	}
	marked := move("WO-03")
	marked.SetMarkings, marked.Markings = true, []string{"COMPARTMENT:FINANCE"}
	apply(move("WO-01"), move("WO-02"), marked)

	for name, visible := range map[string]*authz.VisibleSets{"per object": nil, "pushdown": {Lister: az}} {
		s.Visible = visible
		page, err := s.Search(ctx, tailOne, "WorkOrder", SearchRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if got := pksOf(page.Data); got != "WO-01 WO-02 " {
			t.Errorf("%s: search = %s, want WO-01 WO-02", name, got)
		}
		res, err := s.Aggregate(ctx, tailOne, "WorkOrder", AggregateRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Groups[0].Metrics["count"]; got != int64(2) {
			t.Errorf("%s: aggregate counted %v, want 2", name, got)
		}
		set := objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "WorkOrder"}}
		if page, err = s.ObjectSetSearch(ctx, tailOne, ObjectSetSearchRequest{ObjectSet: set}); err != nil {
			t.Fatal(err)
		}
		if got := pksOf(page.Data); got != "WO-01 WO-02 " {
			t.Errorf("%s: object set = %s, want WO-01 WO-02", name, got)
		}
		for _, pk := range []string{"WO-03", "WO-05"} {
			if _, _, err := s.Get(ctx, tailOne, nil, "WorkOrder", pk); err == nil {
				t.Errorf("%s: %s is readable", name, pk)
			}
		}
	}

	// A part of the rule that is the same for all rows takes nothing away from the arguments of the others.
	policy := ont.ObjectTypes["WorkOrder"].RestrictedView
	for expr, want := range map[string]int64{
		"tailNumber == actor.attributes.tail OR actor.id == 'alice'":  22, // all but the marked one
		"tailNumber == actor.attributes.tail AND actor.id == 'alice'": 2,
		"tailNumber == actor.attributes.tail AND actor.id == 'bob'":   0,
	} {
		ont.ObjectTypes["WorkOrder"].RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: expr}}}
		if page, err := s.Search(ctx, tailOne, "WorkOrder", SearchRequest{}); err != nil || int64(len(page.Data)) != want {
			t.Errorf("%s: search = %+v, %v, want %d", expr, page, err, want)
		}
		if res, err := s.Aggregate(ctx, tailOne, "WorkOrder", AggregateRequest{}); err != nil || res.Groups[0].Metrics["count"] != want {
			t.Errorf("%s: aggregate = %+v, %v, want %d", expr, res, err, want)
		}
	}
	ont.ObjectTypes["WorkOrder"].RestrictedView = policy

	del := func(pk string) objstore.Edit {
		return objstore.Edit{Op: objstore.OpDelete, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: pk}}
	}
	apply(del("WO-01"), del("WO-03"), del("WO-05"))
	for pk, want := range map[string]bool{"WO-01": true, "WO-03": false, "WO-05": false, "WO-NONE": false} {
		got, err := s.couldSeeDeleted(callerCtx(ctx, tailOne), tailOne, ont, ont.ObjectTypes["WorkOrder"], pk)
		if err != nil || got != want {
			t.Errorf("deletion of %s reported = %v, %v, want %v", pk, got, err, want)
		}
	}
}

// The embedding index is shared, so the first caller's restrictions must not decide what is in it.
func TestIntegrationVectorBackfillIgnoresTheCaller(t *testing.T) {
	s, _ := integrationService(t)
	pool := testPool(t)
	ont := s.Ontologies.(fakeOnt).o
	restrictWorkOrders(ont)
	ctx, cancel := context.WithTimeout(tenant.WithOrg(context.Background(), "default"), 30*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `DELETE FROM obj_vector.object_embedding`); err != nil {
		t.Fatal(err)
	}
	s.PgVector = search.NewPgVectorSink(pool, 0)
	ix := search.PgVectorIndex{Ontology: ont.APIName, ObjectType: "WorkOrder", Mode: "deterministic"}
	if complete, err := s.updateSearchIndex(callerCtx(ctx, tailOne), ont, ix, search.FakeEmbedder{Dim: search.DefaultPgVectorDim}); err != nil || !complete {
		t.Fatal(complete, err)
	}
	var indexed int
	if err := testPool(t).QueryRow(ctx, `SELECT count(*) FROM obj_vector.object_embedding WHERE object_type = 'WorkOrder' AND embedding_mode = $1`, ix.Mode).Scan(&indexed); err != nil || indexed != 30 {
		t.Errorf("indexed %d of 30 work orders, %v", indexed, err)
	}
}

// The database compares times as authz.MatchRestrictedView does, whatever the time zone of its session is.
func TestIntegrationRestrictedViewOnTimes(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn+"&timezone=Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	str := spec.TypeRef{Base: spec.TString}
	visit := &spec.ObjectType{APIName: "Visit", TableName: "obj.visit", PrimaryKey: "id", TitleProperty: "id", PropertyOrder: []string{"id", "openedAt", "dueOn"},
		Properties: map[string]*spec.Property{
			"id":       {APIName: "id", Column: "id", Type: str, Required: true},
			"openedAt": {APIName: "openedAt", Column: "opened_at", Type: spec.TypeRef{Base: spec.TTimestamp}},
			"dueOn":    {APIName: "dueOn", Column: "due_on", Type: spec.TypeRef{Base: spec.TDate}},
		}}
	ont := &spec.CompiledOntology{APIName: "clinic", Version: 1, ObjectTypes: map[string]*spec.ObjectType{"Visit": visit}}
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	store := objstore.New(pool)
	var edits []objstore.Edit
	for pk, props := range map[string]map[string]any{
		"V-1": {"openedAt": "2026-01-01T08:00:00Z", "dueOn": "2026-01-01"},
		"V-2": {"openedAt": "2026-01-01T08:00:00+08:00", "dueOn": "2026-01-02"},
		"V-3": {"openedAt": "2025-12-31T23:00:00Z", "dueOn": "2026-01-01"},
		"V-4": {},
	} {
		edits = append(edits, objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Visit", PK: pk}, Changes: props})
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, edits)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s := &Service{Ontologies: fakeOnt{ont}, Store: store, Authz: authz.AllowAll{}}
	caller := Caller{ID: "alice", Attributes: map[string]any{"since": "2026-01-01T07:00:00Z", "days": []any{"soon", "2026-01-01T08:00:00Z"}}}
	for expr, want := range map[string]string{
		"openedAt <= '2026-01-01T00:00:00Z'":                         "V-2 V-3 ",
		"openedAt >= '2026-01-01T00:00:00Z'":                         "V-1 V-2 ",
		"NOT (openedAt <= '2026-01-01T00:00:00Z')":                   "V-1 V-4 ",
		"openedAt != '2026-01-01T00:00:00Z'":                         "V-1 V-3 V-4 ",
		"openedAt >= '2026-01-01'":                                   "V-1 V-2 ",
		"openedAt >= actor.attributes.since":                         "V-1 ",
		"openedAt IN actor.attributes.days":                          "V-1 ",
		"NOT (openedAt IN actor.attributes.days)":                    "",
		"openedAt >= dueOn":                                          "V-1 ",
		"dueOn > openedAt":                                           "V-2 V-3 ",
		"dueOn == '2026-01-01T00:00:00Z'":                            "V-1 V-3 ",
		"openedAt != 'soon'":                                         "",
		"NOT (dueOn == 'soon')":                                      "",
		"openedAt != 'soon' OR openedAt == '2026-01-01T08:00:00.0Z'": "V-1 ",
		"openedAt STARTS_WITH '2026-01-01T00:00:00Z'":                "V-2 ",
		"openedAt CONTAINS 't08'":                                    "V-1 ",
	} {
		visit.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: expr}}}
		page, err := s.Search(ctx, caller, "Visit", SearchRequest{})
		if err != nil {
			t.Errorf("%s: search: %v", expr, err)
			continue
		}
		if got := pksOf(page.Data); got != want {
			t.Errorf("%s: search = %s, want %s", expr, got, want)
		}
		// Counting is left to the database, and does not check the rows again.
		res, err := s.Aggregate(ctx, caller, "Visit", AggregateRequest{})
		if err != nil || res.Groups[0].Metrics["count"] != int64(len(want)/4) {
			t.Errorf("%s: aggregate = %+v, %v, want %d", expr, res, err, len(want)/4)
		}
	}
}

// Reading, counting in the database, and the check in memory, which actions rely on, agree on every rule.
func TestIntegrationRestrictedViewAgreesWithMemory(t *testing.T) {
	if os.Getenv("ONTO_TEST_DSN") == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx, pool := context.Background(), testPool(t)
	doc := &spec.ObjectType{APIName: "Doc", TableName: "obj.doc", PrimaryKey: "id", TitleProperty: "id", Properties: map[string]*spec.Property{}}
	for _, p := range []struct {
		name string
		base spec.BaseType
	}{{"id", spec.TString}, {"owner", spec.TString}, {"approver", spec.TString}, {"level", spec.TInteger}, {"score", spec.TDouble}, {"sealed", spec.TBoolean}, {"day", spec.TDate}, {"opened", spec.TTimestamp}, {"ratio", spec.TDouble}} {
		doc.Properties[p.name] = &spec.Property{APIName: p.name, Column: p.name, Type: spec.TypeRef{Base: p.base}, Required: p.name == "id"}
		doc.PropertyOrder = append(doc.PropertyOrder, p.name)
	}
	ont := &spec.CompiledOntology{APIName: "archive", Version: 1, ObjectTypes: map[string]*spec.ObjectType{"Doc": doc}}
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	docs := []objstore.Edit{
		{Ref: objstore.ObjectRef{Type: "Doc", PK: "D-1"}, Changes: map[string]any{"owner": "a", "approver": "a", "level": int64(15), "score": 2.5, "sealed": true, "day": "2026-01-15", "opened": "2026-01-15T04:00:00.5Z", "ratio": 1000000.0}},
		{Ref: objstore.ObjectRef{Type: "Doc", PK: "D-2"}, Changes: map[string]any{}},
		{Ref: objstore.ObjectRef{Type: "Doc", PK: "D-3"}, Changes: map[string]any{"owner": "5", "approver": "C", "level": int64(3), "score": 10.0, "sealed": false, "day": "2026-02-01", "opened": "2026-02-01T00:30:00+08:00", "ratio": 0.00001}},
		{Ref: objstore.ObjectRef{Type: "Doc", PK: "D-4"}, Changes: map[string]any{"owner": "B", "level": int64(14), "opened": "2025-12-31T23:59:59Z", "ratio": 1e15}},
	}
	store := objstore.New(pool)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for i := range docs {
			docs[i].Op = objstore.OpCreate
		}
		_, err := store.ApplyEdits(ctx, tx, ont, docs)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s := &Service{Ontologies: fakeOnt{ont}, Store: store, Authz: authz.AllowAll{}}
	caller := Caller{ID: "alice", Groups: []string{"a", "b"}, Attributes: map[string]any{
		"word": "high", "text": "9", "half": 14.5, "whole": 15.0, "mixed": []any{"3", "high"}, "yes": "yes", "true": "true", "million": 1000000.0}}
	for _, tc := range []struct{ expr, want string }{
		// Two properties without a value are not equal, and not different either.
		{"owner == approver", "D-1 "},
		{"owner != approver", "D-3 D-4 "},
		{"NOT (owner == approver)", "D-2 D-3 D-4 "},
		{"owner == null", "D-2 "},
		// What cannot be compared with a property matches nothing, whichever way it is asked.
		{"level == actor.attributes.word", ""},
		{"level != actor.attributes.word", ""},
		{"NOT (level >= actor.attributes.word)", ""},
		{"level IN actor.attributes.mixed", "D-3 "},
		{"NOT (level IN actor.attributes.mixed)", ""},
		{"level != actor.attributes.word OR owner == 'B'", "D-4 "},
		{"sealed != actor.attributes.yes", ""},
		{"owner != actor.groups", ""},
		// Numbers may be written as text, and are numbers still.
		{"level > actor.attributes.text", "D-1 D-4 "},
		{"score > actor.attributes.text", "D-3 "},
		{"level >= actor.attributes.half", "D-1 "},
		{"level < actor.attributes.half", "D-3 D-4 "},
		{"level == actor.attributes.whole", "D-1 "},
		{"level < 3000000000", "D-1 D-3 D-4 "},
		{"sealed == actor.attributes.true", "D-1 "},
		{"owner == 5", "D-3 "},
		{"owner IN (5, 6)", "D-3 "},
		// Text sorts by its bytes.
		{"owner > 'A'", "D-1 D-4 "},
		{"owner >= 'a'", "D-1 "},
		{"owner < approver", "D-3 "},
		{"approver < 'a'", "D-3 "},
		// Other types are searched as text.
		{"level CONTAINS '5'", "D-1 "},
		{"level STARTS_WITH 1", "D-1 D-4 "},
		{"NOT (level STARTS_WITH '1')", "D-2 D-3 "},
		{"sealed STARTS_WITH 'tr'", "D-1 "},
		{"day STARTS_WITH '2026-01'", "D-1 "},
		// Times are in UTC, and decimals have no exponent.
		{"opened STARTS_WITH '2026-01'", "D-1 D-3 "},
		{"opened STARTS_WITH '2026-01-31T16:30:00Z'", "D-3 "},
		{"opened CONTAINS 't04:00:00.5z'", "D-1 "},
		{"NOT (opened STARTS_WITH '2026')", "D-2 D-4 "},
		{"opened CONTAINS '+'", ""},
		{"score CONTAINS '.5'", "D-1 "},
		{"score STARTS_WITH 10", "D-3 "},
		{"NOT (score STARTS_WITH 2.5)", "D-2 D-3 D-4 "},
		{"ratio STARTS_WITH '10000'", "D-1 D-4 "},
		{"ratio STARTS_WITH actor.attributes.million", "D-1 D-4 "},
		{"ratio STARTS_WITH '0.00001'", "D-3 "},
		{"ratio CONTAINS 'e'", ""},
	} {
		doc.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: tc.expr}}}
		memory := ""
		for _, d := range docs {
			if ok, _, _, err := authz.MatchRestrictedView(doc, caller.ActorContext(), d.Changes); err != nil {
				t.Errorf("%s: %v", tc.expr, err)
			} else if ok {
				memory += d.Ref.PK + " "
			}
		}
		if memory != tc.want {
			t.Errorf("%s: in memory = %s, want %s", tc.expr, memory, tc.want)
		}
		page, err := s.Search(ctx, caller, "Doc", SearchRequest{})
		if err != nil {
			t.Errorf("%s: search: %v", tc.expr, err)
			continue
		}
		if got := pksOf(page.Data); got != tc.want {
			t.Errorf("%s: search = %s, want %s", tc.expr, got, tc.want)
		}
		res, err := s.Aggregate(ctx, caller, "Doc", AggregateRequest{})
		if err != nil || res.Groups[0].Metrics["count"] != int64(len(tc.want)/4) {
			t.Errorf("%s: aggregate = %+v, %v, want %d", tc.expr, res, err, len(tc.want)/4)
		}
	}
}
