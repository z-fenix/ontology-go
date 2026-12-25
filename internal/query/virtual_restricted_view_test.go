package query

import (
	"context"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/spec"
)

// restrictedTicketOT is a virtual table that shows its rows by the given rules.
func restrictedTicketOT(combine string, rules ...string) *spec.ObjectType {
	str := spec.TypeRef{Base: spec.TString}
	ot := &spec.ObjectType{
		APIName:       "Ticket",
		PrimaryKey:    "ticketId",
		TitleProperty: "ticketId",
		PropertyOrder: []string{"ticketId", "region", "assignees", "ownerId", "approverId", "severity", "openedAt", "dueOn"},
		Properties: map[string]*spec.Property{
			"ticketId":   {APIName: "ticketId", Column: "ticket_id", Type: str, Required: true},
			"region":     {APIName: "region", Column: "region", Type: str},
			"assignees":  {APIName: "assignees", Column: "assignees", Type: spec.TypeRef{Base: spec.TArray, Elem: &str}},
			"ownerId":    {APIName: "ownerId", Column: "owner_id", Type: str},
			"approverId": {APIName: "approverId", Column: "approver_id", Type: str},
			"severity":   {APIName: "severity", Column: "severity", Type: spec.TypeRef{Base: spec.TInteger}},
			"openedAt":   {APIName: "openedAt", Column: "opened_at", Type: spec.TypeRef{Base: spec.TTimestamp}},
			"dueOn":      {APIName: "dueOn", Column: "due_on", Type: spec.TypeRef{Base: spec.TDate}},
		},
		RestrictedView: &spec.RestrictedViewPolicy{Combine: combine},
		Datasource:     &spec.Datasource{Connector: "source", Mode: spec.DatasourceModeVirtual, Table: "public.ext_tickets"},
	}
	for _, r := range rules {
		ot.RestrictedView.Rules = append(ot.RestrictedView.Rules, spec.RestrictedViewRule{Expr: r})
	}
	return ot
}

var virtualDialects = map[string]sqlDialect{
	"postgres": dialectPG, "mysql": dialectMySQL, "clickhouse": dialectClickHouse, "mssql": dialectMSSQL, "duckdb": dialectDuckDB,
}

var numberedParam = regexp.MustCompile(`(?:@p|\$)(\d+)`)

// checkParams fails the test unless the statement uses each argument, and no other.
func checkParams(t *testing.T, dialect sqlDialect, sqlStr string, args []any) {
	t.Helper()
	if dialect == dialectMySQL || dialect == dialectClickHouse {
		if n := strings.Count(sqlStr, "?"); n != len(args) {
			t.Errorf("%d placeholders for %d arguments %v: %s", n, len(args), args, sqlStr)
		}
		return
	}
	used := map[int]bool{}
	for _, m := range numberedParam.FindAllStringSubmatch(sqlStr, -1) {
		n, _ := strconv.Atoi(m[1])
		used[n] = true
	}
	for n := 1; n <= len(args); n++ {
		if !used[n] {
			t.Errorf("argument %d of %v is not used: %s", n, args, sqlStr)
		}
		delete(used, n)
	}
	if len(used) > 0 {
		t.Errorf("no arguments for %v among %v: %s", used, args, sqlStr)
	}
}

func TestVirtualRestrictedViewBindsWhatItUses(t *testing.T) {
	actor := &authz.ActorContext{ID: "alice", Department: "APAC", Groups: []string{"APAC", "EU"}}
	for name, rules := range map[string][]string{
		"array after a scalar":          {"region == actor.department", "actor.id IN assignees"},
		"array contains after a scalar": {"region IN actor.groups", "assignees CONTAINS actor.id"},
		"array within one rule":         {"region == actor.department OR NOT (actor.id IN assignees)"},
		"a condition always false":      {"region == actor.department AND actor.id == 'bob'"},
		"a condition always true":       {"region == actor.department OR actor.id == 'alice'"},
		"operators without a source":    {"ownerId == actor.id", "ownerId CONTAINS approverId"},
	} {
		for dname, dialect := range virtualDialects {
			t.Run(name+"/"+dname, func(t *testing.T) {
				ot := restrictedTicketOT("ALL", rules...)
				where := &objstore.Where{Eq: &objstore.Cmp{Field: "severity", Value: 3}}
				sqlStr, args, _, err := buildVirtualSearchSQLWithActor(dialect, nil, ot, objstore.SearchQuery{Where: where, RestrictPKs: []string{"T-1"}}, objstore.KeyRange{}, 11, actor)
				if err != nil {
					t.Fatal(err)
				}
				checkParams(t, dialect, sqlStr, args)
				if args[0] != 3 || args[len(args)-2] != "T-1" || args[len(args)-1] != 11 {
					t.Errorf("the other conditions lost their arguments: %v", args)
				}
				sqlStr, args, err = buildVirtualAggregateSQLWithActor(dialect, ot, objstore.AggQuery{Where: where, GroupBy: []string{"region"}, RestrictPKs: []string{"T-1"}}, actor)
				if err != nil {
					t.Fatal(err)
				}
				checkParams(t, dialect, sqlStr, args)
			})
		}
	}
}

// ticketDataset answers any search with all of its tickets, as a source does that was not given the rules.
type ticketDataset struct {
	rows      [][]any
	aggregate pipeline.RunnerDatasetQueryRequest
}

func (d *ticketDataset) QueryDataset(_ context.Context, req pipeline.RunnerDatasetQueryRequest) (*pipeline.RunnerDatasetQueryResult, error) {
	if strings.HasPrefix(req.SQL, "SELECT COUNT(*)") {
		d.aggregate = req
		return &pipeline.RunnerDatasetQueryResult{Rows: [][]any{{int64(1)}}}, nil
	}
	return &pipeline.RunnerDatasetQueryResult{Rows: d.rows}, nil
}

func TestVirtualAggregateCountsPermittedRowsOnly(t *testing.T) {
	ot := restrictedTicketOT("ALL", "region == actor.department", "actor.id IN assignees")
	ot.Datasource = &spec.Datasource{Mode: spec.DatasourceModeVirtual, Dataset: "tickets"}
	source := &ticketDataset{rows: [][]any{
		{"T-1", "APAC", []any{"alice", "bob"}, nil, nil, 1, nil, nil},
		{"T-2", "APAC", []any{"alice2"}, nil, nil, 2, nil, nil},
		{"T-3", "EU", []any{"alice"}, nil, nil, 3, nil, nil},
		{"T-4", "APAC", `["bob", "alice"]`, nil, nil, 4, nil, nil}, // an array that the source keeps as JSON
	}}
	svc := &Service{
		Ontologies: virtualStaticOnt{&spec.CompiledOntology{APIName: "support", Version: 1, ObjectTypes: map[string]*spec.ObjectType{ot.APIName: ot}}},
		Authz:      authz.AllowAll{},
		Virtual: &VirtualTableExecutor{Runner: source, LookupDataset: func(context.Context, string, string) (*IcebergDatasetMeta, error) {
			return &IcebergDatasetMeta{}, nil
		}},
	}
	caller := Caller{ID: "alice", OrgID: "default", Department: "APAC"}
	if _, err := svc.Aggregate(context.Background(), caller, ot.APIName, AggregateRequest{Metrics: []objstore.Metric{{Op: "count", Name: "n"}}}); err != nil {
		t.Fatal(err)
	}
	checkParams(t, dialectDuckDB, source.aggregate.SQL, source.aggregate.Args)
	if want := []any{"T-1", "T-4", 201}; !strings.Contains(source.aggregate.SQL, `"ticket_id" IN ($1, $2)`) || !reflect.DeepEqual(source.aggregate.Args, want) {
		t.Errorf("counted %v with %s, want %v", source.aggregate.Args, source.aggregate.SQL, want)
	}
}

func TestVirtualArrayValues(t *testing.T) {
	array := &spec.Property{APIName: "assignees", Type: spec.TypeRef{Base: spec.TArray}}
	alice := "alice"
	for name, tc := range map[string]struct{ value, want any }{
		"postgres":            {[]any{"alice"}, []any{"alice"}},
		"json of mysql":       {[]byte(`["alice", 5]`), []any{"alice", 5.0}},
		"json of mssql":       {`["alice"]`, []any{"alice"}},
		"empty json":          {`[]`, []any{}},
		"no json":             {"alice,bob", "alice,bob"},
		"clickhouse":          {[]string{"alice"}, []any{"alice"}},
		"clickhouse nullable": {[]*string{&alice, nil}, []any{"alice", nil}},
		"clickhouse numbers":  {[]uint32{5}, []any{uint32(5)}},
		"null":                {nil, nil},
	} {
		if got := normalizeVirtualValue(array, tc.value); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %#v, want %#v", name, got, tc.want)
		}
	}
}
