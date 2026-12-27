//go:build integration

package objstore

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/tenant"
)

func TestErasureRemovesTheWritebackStatusOfTheObject(t *testing.T) {
	ctx, e := newErasureStore(t)
	other := tenant.WithOrg(ctx, "org_other")
	inBoth := func(sql string, args ...any) {
		t.Helper()
		for _, org := range []string{"org_erasure", "org_other"} {
			ctx := tenant.WithOrg(ctx, org)
			if err := tenant.WithTx(ctx, e.pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, sql, append([]any{org}, args...)...)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	inBoth(`DELETE FROM edits.object_writeback_status WHERE org_id = $1`)
	inBoth(`
INSERT INTO edits.object_writeback_status (org_id, ontology, object_type, pk, sink_name, status, last_error)
SELECT $1, $2, t, pk, sink, 'RETRYING', 'refused: owner Bob One'
FROM (VALUES ('WorkOrder', 'WO-1', 'erp'), ('WorkOrder', 'WO-1', 'crm'), ('WorkOrder', 'WO-2', 'erp'), ('Aircraft', 'WO-1', 'erp')) v(t, pk, sink)`, e.ont.APIName)

	e.erase(t, ctx, "WorkOrder", "WO-1", false)

	for _, tc := range []struct {
		org  string
		want []string
	}{
		{"org_erasure", []string{"Aircraft/WO-1", "WorkOrder/WO-2"}},
		{tenant.OrgFrom(other), []string{"Aircraft/WO-1", "WorkOrder/WO-1", "WorkOrder/WO-1", "WorkOrder/WO-2"}},
	} {
		ctx := tenant.WithOrg(ctx, tc.org)
		var got []string
		if err := tenant.WithReadTx(ctx, e.pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT object_type || '/' || pk FROM edits.object_writeback_status WHERE org_id = $1 ORDER BY 1`, tc.org)
			if err != nil {
				return err
			}
			got, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s keeps the status of %v, want %v", tc.org, got, tc.want)
		}
	}
}
