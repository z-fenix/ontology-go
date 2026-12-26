//go:build integration

package query

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

// ticketRow is a row of the source, with nil for NULL.
type ticketRow struct {
	id, region, assignees, owner, approver, severity, opened, due any
}

func utc(month time.Month, day, hour, minute int) time.Time {
	return time.Date(2026, month, day, hour, minute, 0, 0, time.UTC)
}

var ticketRows = []ticketRow{
	{"T-1", "APAC", []string{"alice", "bob"}, "alice", "bob", 1, utc(1, 1, 8, 0), "2026-01-01"},
	{"T-2", "APAC", []string{"alice2"}, "bob", "bob", 2, utc(1, 1, 0, 0), "2026-01-02"},
	{"T-3", "EU", []string{"alice"}, "bob", nil, 3, utc(1, 0, 23, 0), "2025-12-31"},
	{"T-4", nil, nil, nil, nil, nil, nil, nil},
	{"T-5", "apac", []string{}, "a_ice", "alice", 5, utc(1, 2, 0, 0), "2026-01-10"},
	{"T-6", "50% off", []string{"5"}, `al\ice`, "[a]lice", 6, utc(6, 1, 12, 30), "2026-06-01"},
}

func (r ticketRow) assigneesJSON(t *testing.T) any {
	t.Helper()
	if r.assignees == nil {
		return nil
	}
	b, err := json.Marshal(r.assignees)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// checkRestrictedTickets asks a source for the tickets each rule shows to alice, by reading and by counting.
func checkRestrictedTickets(t *testing.T, kind string) {
	t.Helper()
	exec := NewVirtualTableExecutor(webhook.EnvSecrets{}, nil)
	defer exec.Close()
	caller := Caller{ID: "alice", OrgID: "default", Department: "APAC", Groups: []string{"APAC", "EU"},
		Attributes: map[string]any{"none": "", "pattern": "a_ice", "level": "high", "percent": "50%", "escape": `al\i`, "class": "[a]", "days": []any{"2026-01-01T08:00:00Z", "soon"}}}
	for _, tc := range []struct {
		want  string
		rules []string
	}{
		{"T-1", []string{"region == actor.department", "actor.id IN assignees"}},
		{"T-1 T-3", []string{"actor.id IN assignees"}},
		{"T-1 T-3", []string{"assignees CONTAINS actor.id"}},
		{"T-2 T-4 T-5 T-6", []string{"NOT (actor.id IN assignees)"}},
		{"T-6", []string{"5 IN assignees"}},
		{"T-1", []string{"ownerId IN assignees"}},
		{"T-2 T-3 T-4 T-5 T-6", []string{"NOT (assignees CONTAINS ownerId)"}},
		{"T-1 T-2 T-3 T-4 T-5 T-6", []string{"region == actor.department OR actor.id == 'alice'"}},
		{"", []string{"region == actor.department AND actor.id == 'bob'"}},
		{"T-1 T-2", []string{"region == actor.department"}},
		{"T-3 T-4 T-5 T-6", []string{"region != actor.department"}},
		{"T-3 T-4 T-5 T-6", []string{"NOT (region == actor.department)"}},
		{"T-1 T-2", []string{"NOT (region != actor.department)"}},
		{"T-4 T-5 T-6", []string{"NOT (region IN actor.groups)"}},
		{"T-1 T-2 T-5", []string{"region CONTAINS 'pac'"}},
		{"T-3 T-4 T-6", []string{"NOT (region CONTAINS 'pac')"}},
		{"T-1 T-2", []string{"region STARTS_WITH 'AP'"}},
		{"T-3 T-4 T-5 T-6", []string{"NOT (region STARTS_WITH 'AP')"}},
		{"T-5", []string{"ownerId CONTAINS actor.attributes.pattern"}},
		{"T-1 T-2 T-3 T-4 T-6", []string{"NOT (ownerId CONTAINS actor.attributes.pattern)"}},
		{"T-1 T-2 T-3 T-4 T-6", []string{"NOT (ownerId STARTS_WITH actor.attributes.pattern)"}},
		{"T-6", []string{"region STARTS_WITH actor.attributes.percent"}},
		{"T-6", []string{"ownerId CONTAINS actor.attributes.escape"}},
		{"T-6", []string{"ownerId STARTS_WITH actor.attributes.escape"}},
		{"T-6", []string{"approverId CONTAINS actor.attributes.class"}},
		{"T-1 T-2 T-3 T-5 T-6", []string{"region CONTAINS actor.attributes.none"}},
		{"T-2", []string{"ownerId == approverId"}},
		{"T-1 T-3 T-4 T-5 T-6", []string{"NOT (ownerId == approverId)"}},
		{"T-1 T-3 T-5 T-6", []string{"ownerId != approverId"}},
		{"T-3 T-5", []string{"region > 'B'", "severity >= 3"}},
		{"T-1 T-2 T-4", []string{"NOT (severity > 2)"}},
		{"", []string{"severity == actor.attributes.level"}},
		{"", []string{"severity != actor.attributes.level"}},
		{"", []string{"NOT (severity == actor.attributes.level)"}},
		{"T-5 T-6", []string{"severity >= '5'"}},
		{"T-1 T-2 T-3", []string{"severity STARTS_WITH '1' OR severity < 4.5"}},

		{"T-2 T-3", []string{"openedAt <= '2026-01-01T00:00:00Z'"}},
		{"T-1 T-2 T-5 T-6", []string{"openedAt >= '2026-01-01T00:00:00Z'"}},
		{"T-1 T-4 T-5 T-6", []string{"NOT (openedAt <= '2026-01-01T00:00:00Z')"}},
		{"T-2", []string{"openedAt == '2026-01-01T08:00:00+08:00'"}},
		{"T-1 T-3 T-4 T-5 T-6", []string{"openedAt != '2026-01-01T08:00:00+08:00'"}},
		{"T-1 T-5", []string{"openedAt IN ('2026-01-01T08:00:00Z', '2026-01-02T00:00:00Z')"}},
		{"T-1 T-2 T-5 T-6", []string{"openedAt >= '2026-01-01'"}},
		{"T-1 T-2 T-3", []string{"openedAt < '2026-01-01 08:30'"}},
		{"T-4", []string{"openedAt == null"}},
		{"T-1 T-3", []string{"dueOn <= '2026-01-01'"}},
		{"T-1", []string{"dueOn == '2026-01-01T00:00:00Z'"}},
		// What is no time matches nothing, whichever way it is asked.
		{"", []string{"openedAt <= 'soon'"}},
		{"", []string{"NOT (openedAt <= 'soon')"}},
		{"", []string{"openedAt != 'soon'"}},
		{"", []string{"NOT (openedAt == 'soon')"}},
		{"T-1", []string{"openedAt IN actor.attributes.days"}},
		{"", []string{"NOT (openedAt IN actor.attributes.days)"}},
		{"", []string{"dueOn != 'soon'"}},
		{"T-1 T-2", []string{"openedAt != 'soon' OR region == actor.department"}},
	} {
		ot := restrictedTicketOT("ALL", tc.rules...)
		svc := &Service{
			Ontologies: virtualStaticOnt{&spec.CompiledOntology{
				APIName: "support", Version: 1, Connectors: map[string]spec.Connector{"source": {Kind: kind}},
				ObjectTypes: map[string]*spec.ObjectType{ot.APIName: ot},
			}},
			Authz:   authz.AllowAll{},
			Virtual: exec,
		}
		name := strings.Join(tc.rules, " and ")
		page, err := svc.Search(context.Background(), caller, ot.APIName, SearchRequest{})
		if err != nil {
			t.Errorf("%s: search: %v", name, err)
		} else {
			var got []string
			for _, o := range page.Data {
				got = append(got, o.PK)
			}
			if strings.Join(got, " ") != tc.want {
				t.Errorf("%s: search = %v, want %s", name, got, tc.want)
			}
		}
		res, err := svc.Aggregate(context.Background(), caller, ot.APIName, AggregateRequest{Metrics: []objstore.Metric{{Op: "count", Name: "n"}}})
		if err != nil {
			t.Errorf("%s: count: %v", name, err)
		} else if got, want := fmt.Sprint(res.Groups[0].Metrics["n"]), fmt.Sprint(len(strings.Fields(tc.want))); got != want {
			t.Errorf("%s: count = %s, want %s", name, got, want)
		}
	}
}

func TestIntegrationRestrictedVirtualTableOfPostgres(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	t.Setenv("ONTO_SOURCE_SOURCE_DSN", dsn+"&timezone=Asia/Shanghai") // times without a zone are in UTC all the same
	pool, ctx := testPool(t), context.Background()
	const drop = `DROP TABLE IF EXISTS public.ext_tickets; DROP TYPE IF EXISTS public.ext_region;`
	if _, err := pool.Exec(ctx, drop+`CREATE TYPE public.ext_region AS ENUM ('apac', 'EU', 'APAC', '50% off')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, drop) })
	for column, opened := range map[string]string{"text[]": "timestamptz", "varchar(20)[]": "timestamp", "jsonb": "timestamptz", "json": "timestamp", "text": "timestamptz"} {
		t.Run(column, func(t *testing.T) {
			pool := testPool(t) // a new one, for connections remember the types of the columns
			if _, err := pool.Exec(ctx, `
				DROP TABLE IF EXISTS public.ext_tickets;
				CREATE TABLE public.ext_tickets (ticket_id text PRIMARY KEY, region public.ext_region, assignees `+column+`,
					owner_id varchar(20), approver_id text, severity integer, opened_at `+opened+`, due_on date)`); err != nil {
				t.Fatal(err)
			}
			for _, r := range ticketRows {
				assignees := r.assignees
				if !strings.HasSuffix(column, "[]") {
					assignees = r.assigneesJSON(t)
				}
				if _, err := pool.Exec(ctx, `INSERT INTO public.ext_tickets VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
					r.id, r.region, assignees, r.owner, r.approver, r.severity, r.opened, r.due); err != nil {
					t.Fatal(err)
				}
			}
			checkRestrictedTickets(t, "postgres")
		})
	}
}

// PostgreSQL has a time after all others, which a source may use for what does not end.
func TestIntegrationRestrictedVirtualTableWithoutEnd(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	t.Setenv("ONTO_SOURCE_SOURCE_DSN", dsn)
	pool, ctx := testPool(t), context.Background()
	const drop = `DROP TABLE IF EXISTS public.ext_tickets`
	if _, err := pool.Exec(ctx, drop+`; CREATE TABLE public.ext_tickets AS SELECT 'T-1' AS ticket_id, NULL AS region, NULL AS assignees, NULL AS owner_id,
		NULL AS approver_id, 1 AS severity, 'infinity'::timestamptz AS opened_at, '-infinity'::date AS due_on`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(ctx, drop) })
	exec := NewVirtualTableExecutor(webhook.EnvSecrets{}, nil)
	defer exec.Close()
	for rule, want := range map[string]int{
		"openedAt >= '2026-01-01T00:00:00Z'": 1, "openedAt < '2026-01-01T00:00:00Z'": 0, "openedAt == 'infinity'": 1,
		"dueOn < '2026-01-01'": 1, "dueOn >= '2026-01-01'": 0, "dueOn == '-infinity'": 1,
	} {
		ot := restrictedTicketOT("ALL", rule)
		svc := &Service{Authz: authz.AllowAll{}, Virtual: exec, Ontologies: virtualStaticOnt{&spec.CompiledOntology{
			APIName: "support", Version: 1, Connectors: map[string]spec.Connector{"source": {Kind: "postgres"}},
			ObjectTypes: map[string]*spec.ObjectType{ot.APIName: ot}}}}
		if page, err := svc.Search(ctx, Caller{ID: "alice", OrgID: "default"}, ot.APIName, SearchRequest{}); err != nil || len(page.Data) != want {
			t.Errorf("%s: %+v, %v, want %d", rule, page, err, want)
		}
	}
}

// MySQL compares text without regard to case and keeps arrays as JSON.
func TestIntegrationRestrictedVirtualTableOfMySQL(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_MYSQL_DSN not set")
	}
	t.Setenv("ONTO_SOURCE_SOURCE_DSN", dsn)
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := db.Exec(stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DROP TABLE IF EXISTS ext_tickets`)
	exec(`CREATE TABLE ext_tickets (ticket_id varchar(20) PRIMARY KEY, region varchar(20), assignees json,
		owner_id varchar(20), approver_id varchar(20), severity int, opened_at datetime, due_on date)`)
	t.Cleanup(func() { _, _ = db.Exec(`DROP TABLE IF EXISTS ext_tickets`) })
	for _, r := range ticketRows {
		exec(`INSERT INTO ext_tickets VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, r.id, r.region, r.assigneesJSON(t), r.owner, r.approver, r.severity, r.opened, r.due)
	}
	checkRestrictedTickets(t, "mysql")
}
