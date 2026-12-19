//go:build integration

package objstore

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Declared indexes serve every page of a search without sorting.
func TestIntegrationSearchUsesDeclaredIndex(t *testing.T) {
	ctx, pool, ont, _ := setup(t)
	withIndexes(ont, "WorkOrder", []spec.IndexField{{Field: "status"}, {Field: "priority", Direction: "desc"}}, []spec.IndexField{{Field: "estimatedCost"}})
	list, err := DeclaredIndexes(ont)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO obj.mro__work_order ("_pk", "_rid", "work_order_id", "status", "priority", "estimated_cost", "_deleted")
SELECT 'W' || i, 'r' || i, 'W' || i, (ARRAY['OPEN','CLOSED'])[1 + i % 2], nullif(i % 6, 0), nullif(i % 100, 0), i % 50 = 0 FROM generate_series(1, 5000) i`); err != nil {
		t.Fatal(err)
	}
	for _, ix := range list {
		if _, err := pool.Exec(ctx, ix.Create); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `ANALYZE obj.mro__work_order`); err != nil {
		t.Fatal(err)
	}
	text := func(s string) *string { return &s }
	open := &Where{Eq: &Cmp{Field: "status", Value: "OPEN"}}
	for name, tc := range map[string]struct {
		index string
		q     SearchQuery
	}{
		"first page":                  {list[0].Name, SearchQuery{Where: open, OrderBy: []OrderBy{{Field: "priority", Direction: "desc"}}}},
		"after a value":               {list[0].Name, SearchQuery{Where: open, OrderBy: []OrderBy{{Field: "priority", Direction: "desc"}}, After: &Position{Keys: []*string{text("3")}, PK: "W2001"}}},
		"after NULL":                  {list[0].Name, SearchQuery{Where: open, OrderBy: []OrderBy{{Field: "priority", Direction: "desc"}}, After: &Position{Keys: []*string{nil}, PK: "W2002"}}},
		"decimal, ascending":          {list[1].Name, SearchQuery{OrderBy: []OrderBy{{Field: "estimatedCost"}}}},
		"decimal, ascending, after 7": {list[1].Name, SearchQuery{OrderBy: []OrderBy{{Field: "estimatedCost"}}, After: &Position{Keys: []*string{text("7.00")}, PK: "W1007"}}},
	} {
		for i, r := range tc.q.After.Ranges(false, nil) {
			sql, args, _, err := compileSearchSQL(ctx, ont, "WorkOrder", tc.q, r, 11, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, strict := range []bool{false, true} {
				if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					if err := tenant.ApplyTx(tenant.WithStrictRLS(ctx, strict), tx); err != nil {
						return err
					}
					plan := explain(t, ctx, tx, sql, args)
					if !strings.Contains(plan, tc.index) || strings.Contains(plan, "Sort") {
						t.Errorf("%s, range %d, strict %v does not read %s in order:\n%s", name, i, strict, tc.index, plan)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func explain(t *testing.T, ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, sql string, args []any) string {
	t.Helper()
	rows, err := db.Query(ctx, "EXPLAIN "+sql, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

// A publish that changes no table must not wait for running writers, nor stop the next ones.
func TestIntegrationRepeatedDDLTakesNoTableLock(t *testing.T) {
	ctx, pool, ont, _ := setup(t)
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx) //nolint:errcheck
	for _, stmt := range []string{
		`INSERT INTO obj.mro__work_order ("_pk", "_rid", "work_order_id") VALUES ('W1', 'r1', 'W1')`,
		`INSERT INTO obj.mro__aircraft ("_pk", "_rid", "tail_number") VALUES ('B-1', 'r1', 'B-1')`,
	} {
		if _, err := writer.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	stmts, err := PlanDDL(ont, ont)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET lock_timeout = '300ms'`); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(ctx, `RESET lock_timeout`) //nolint:errcheck
	for _, stmt := range stmts {
		if strings.Contains(stmt, "link_") { // join tables hold their policies in every plan
			continue
		}
		if _, err := conn.Exec(ctx, stmt); err != nil {
			t.Errorf("%v\n%s", err, stmt)
		}
	}
}
