//go:build integration

package indexer

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// recordingQuerier keeps the last statement that it was asked to run.
type recordingQuerier struct {
	Querier
	sql string
}

func (r *recordingQuerier) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.sql = sql
	return r.Querier.Query(ctx, sql, args...)
}

// genericPlan returns the plan that PostgreSQL uses for a prepared statement whatever its parameters are.
func genericPlan(t *testing.T, pool *pgxpool.Pool, sql string) string {
	t.Helper()
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	res, err := conn.Conn().PgConn().Exec(context.Background(), "EXPLAIN (GENERIC_PLAN) "+sql).ReadAll()
	if err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
	var lines []string
	for _, row := range res[0].Rows {
		lines = append(lines, string(row[0]))
	}
	return strings.Join(lines, "\n")
}

// The indexer reads changes through prepared statements on long-lived connections, so PostgreSQL soon settles on the
// generic plan. That plan has to start at the cursor: one that filters reads every older index entry for each batch.
func TestReadChangesStartsAtCursorInGenericPlan(t *testing.T) {
	ctx, pool, ont, _ := setup(t)
	exec(t, pool, `CREATE INDEX work_orders_changes ON public.work_orders (updated_at, work_order_id)`)
	exec(t, pool, `INSERT INTO public.work_orders (work_order_id, summary, updated_at)
SELECT 'WO-' || lpad(i::text, 6, '0'), 'inspection', timestamptz '2026-01-01' + i * interval '1 second' FROM generate_series(1, 20000) i`)
	exec(t, pool, `ANALYZE public.work_orders`)
	plan, err := planFor(ont.ObjectTypes["WorkOrder"])
	if err != nil {
		t.Fatal(err)
	}

	q := &recordingQuerier{Querier: pool}
	after := time.Date(2026, 1, 1, 0, 0, 19990, 0, time.UTC)
	rows, err := ReadChanges(ctx, q, plan, &after, "WO-019990", 100)
	if err != nil || len(rows) != 10 || rows[0].PK != "WO-019991" || rows[9].PK != "WO-020000" {
		t.Fatalf("rows after the cursor = %d (%v), want WO-019991 to WO-020000", len(rows), err)
	}

	got := genericPlan(t, pool, q.sql)
	if !strings.Contains(got, "work_orders_changes") || !strings.Contains(got, "Index Cond: (ROW(updated_at, work_order_id) > ROW($1, $2))") {
		t.Errorf("the cursor must bound the index scan, plan:\n%s", got)
	}
}

// Rows written by one statement share a timestamp, so a batch can end between them.
func TestReadChangesPagesThroughEqualTimestamps(t *testing.T) {
	ctx, pool, ont, _ := setup(t)
	exec(t, pool, `INSERT INTO public.work_orders (work_order_id, updated_at)
SELECT 'WO-' || i, timestamptz '2026-01-01' + (i / 5) * interval '1 second' FROM generate_series(10, 26) i`)
	plan, err := planFor(ont.ObjectTypes["WorkOrder"])
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	var afterTS *time.Time
	afterPK := ""
	for {
		rows, err := ReadChanges(ctx, pool, plan, afterTS, afterPK, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			got = append(got, r.PK)
		}
		last := rows[len(rows)-1]
		afterTS, afterPK = &last.TS, last.PK
	}
	var want []string
	for i := 10; i <= 26; i++ {
		want = append(want, fmt.Sprintf("WO-%d", i))
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("read %v, want every row once and in order: %v", got, want)
	}
}

var boundedByTimestamp = regexp.MustCompile(`Index Cond: .*updated_at >= \$1`)

// A primary key of another type is still compared as text. The index then bounds the timestamp alone.
func TestReadChangesComparesNumericKeysAsText(t *testing.T) {
	ctx, pool, ont, _ := setup(t)
	exec(t, pool, `ALTER TABLE public.work_orders ALTER COLUMN work_order_id TYPE bigint USING work_order_id::bigint, ALTER COLUMN updated_at DROP NOT NULL`)
	exec(t, pool, `CREATE INDEX work_orders_changes ON public.work_orders (updated_at, work_order_id)`)
	exec(t, pool, `INSERT INTO public.work_orders (work_order_id, updated_at)
SELECT i, timestamptz '2026-01-01' + ((i - 20000) / 20) * interval '1 second' FROM generate_series(20000, 39999) i`)
	exec(t, pool, `INSERT INTO public.work_orders (work_order_id, updated_at) VALUES (1, NULL), (9, '2026-01-01 00:16:39+00'), (100, '2026-01-01 00:16:39+00')`)
	exec(t, pool, `ANALYZE public.work_orders`)
	plan, err := planFor(ont.ObjectTypes["WorkOrder"])
	if err != nil {
		t.Fatal(err)
	}

	q := &recordingQuerier{Querier: pool}
	after := time.Date(2026, 1, 1, 0, 16, 39, 0, time.UTC)
	rows, err := ReadChanges(ctx, q, plan, &after, "39998", 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.PK)
	}
	if strings.Join(got, " ") != "39999 9" { // "100" sorts before "39998" as text, "9" after it
		t.Errorf("rows after the cursor = %v, want 39999 and 9", got)
	}
	if got := genericPlan(t, pool, q.sql); !boundedByTimestamp.MatchString(got) {
		t.Errorf("the cursor must bound the index scan, plan:\n%s", got)
	}
}

// mysqlSession is a MySQL source with one session, whose counter of the rows and index entries read it can tell.
type mysqlSession struct {
	*MySQLSource
	t *testing.T
}

func openMySQLSession(t *testing.T) mysqlSession {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_MYSQL_DSN not set")
	}
	src, err := NewMySQLSource(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = src.Close() })
	src.DB.SetMaxOpenConns(1)
	return mysqlSession{MySQLSource: src, t: t}
}

func (s mysqlSession) exec(stmts ...string) {
	s.t.Helper()
	for _, sql := range stmts {
		if _, err := s.DB.ExecContext(context.Background(), sql); err != nil {
			s.t.Fatalf("%v\n%s", err, sql)
		}
	}
}

func (s mysqlSession) entriesRead() (n int) {
	s.t.Helper()
	for _, counter := range []string{"Handler_read_next", "Handler_read_rnd_next"} {
		var name string
		var v int
		if err := s.DB.QueryRowContext(s.t.Context(), `SHOW SESSION STATUS LIKE '`+counter+`'`).Scan(&name, &v); err != nil {
			s.t.Fatal(err)
		}
		n += v
	}
	return n
}

func inspectionPlan(t *testing.T, key spec.BaseType) *sourcePlan {
	t.Helper()
	plan, err := planFor(&spec.ObjectType{
		APIName:       "Inspection",
		PrimaryKey:    "id",
		PropertyOrder: []string{"id", "summary"},
		Properties: map[string]*spec.Property{
			"id":      {APIName: "id", Column: "inspection_id", Type: spec.TypeRef{Base: key}},
			"summary": {APIName: "summary", Column: "summary", Type: spec.TypeRef{Base: spec.TString}},
		},
		Datasource: &spec.Datasource{Connector: "erp", Table: "inspection", TimestampColumn: "updated_at"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestReadChangesFromMySQLStartsAtCursor(t *testing.T) {
	src := openMySQLSession(t)
	src.exec(`DROP TABLE IF EXISTS inspection`,
		`CREATE TABLE inspection (inspection_id VARCHAR(20) PRIMARY KEY, summary VARCHAR(20), updated_at DATETIME(6) NULL,
		   KEY inspection_changes (updated_at, inspection_id))`,
		`SET SESSION cte_max_recursion_depth = 20000`,
		`INSERT INTO inspection
		   WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 20000)
		   SELECT CONCAT('IN-', LPAD(i, 6, '0')), 'visual', TIMESTAMP('2026-01-01') + INTERVAL i DIV 10 SECOND FROM n`,
		`INSERT INTO inspection VALUES ('IN-999999', 'never dated', NULL)`,
		`ANALYZE TABLE inspection`)
	defer src.exec(`DROP TABLE inspection`)

	// The rows 19990 to 19999 share the timestamp of the cursor and 20000 follows them.
	after := time.Date(2026, 1, 1, 0, 0, 1999, 0, time.UTC)
	before := src.entriesRead()
	rows, err := src.ReadChanges(t.Context(), inspectionPlan(t, spec.TString), &after, "IN-019995", 100)
	read := src.entriesRead() - before
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(keysOf(rows), " "), "IN-019996 IN-019997 IN-019998 IN-019999 IN-020000"; got != want {
		t.Errorf("rows after the cursor = %s, want %s", got, want)
	}
	if read > 100 {
		t.Errorf("read %d entries of 20001 for %d changes, want only those from the cursor on", read, len(rows))
	}
}

func keysOf(rows []objstore.SourceRow) (keys []string) {
	for _, r := range rows {
		keys = append(keys, r.PK)
	}
	return keys
}

// A full sync reads page after page, so a page must cost its own rows and not the whole table.
func TestReadPageFromMySQLFollowsTheKeyIndex(t *testing.T) {
	src := openMySQLSession(t)
	src.exec(`SET SESSION cte_max_recursion_depth = 20000`)
	defer src.exec(`DROP TABLE IF EXISTS inspection`)
	const series = ` WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 20000) SELECT `
	for _, c := range []struct {
		name, column, key string
		base              spec.BaseType
		extra             []string
	}{
		// Beyond 2^53 a comparison as floating-point numbers would take neighbours for equal.
		{"integers", "BIGINT", "IF(i <= 10000, i - 5000, 9007199254740992 + i)", spec.TLong, nil},
		{"integers read as text", "BIGINT", "IF(i <= 10000, i - 5000, 9007199254740992 + i)", spec.TString, nil},
		{"text", "VARCHAR(20)", "CONCAT('IN-', i)", spec.TString, []string{"in_1", "Zürich", "检查-1"}},
		{"text by code point", "VARCHAR(20) COLLATE utf8mb4_bin", "CONCAT('IN-', i)", spec.TString, []string{"in-1", "In-1", "Zürich"}},
		{"text in another character set", "VARCHAR(20) CHARACTER SET latin1", "CONCAT('IN-', i)", spec.TString, []string{"Zürich", "Zurich 2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := mysqlSession{MySQLSource: src.MySQLSource, t: t}
			src.exec(`DROP TABLE IF EXISTS inspection`,
				`CREATE TABLE inspection (inspection_id `+c.column+` PRIMARY KEY, summary VARCHAR(20), updated_at DATETIME(6) NULL)`,
				`INSERT INTO inspection (inspection_id, summary)`+series+c.key+`, 'visual' FROM n`)
			for _, k := range c.extra {
				src.exec(`INSERT INTO inspection (inspection_id) VALUES ('` + k + `')`)
			}
			src.exec(`ANALYZE TABLE inspection`)
			plan, seen, after := inspectionPlan(t, c.base), map[string]bool{}, ""
			for page := 0; ; page++ {
				before := src.entriesRead()
				rows, err := src.ReadPage(t.Context(), plan, after, 1500)
				if err != nil {
					t.Fatal(err)
				}
				if read := src.entriesRead() - before; read > 2000 {
					t.Fatalf("page %d read %d entries for %d rows", page, read, len(rows))
				}
				for _, k := range keysOf(rows) {
					if seen[k] {
						t.Fatalf("page %d has %q again", page, k)
					}
					seen[k] = true
				}
				if len(rows) < 1500 {
					break
				}
				after = rows[len(rows)-1].PK
			}
			if want := 20000 + len(c.extra); len(seen) != want {
				t.Errorf("read %d rows of %d", len(seen), want)
			}
		})
	}
}
