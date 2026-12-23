//go:build integration

package iam

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Requires ONTO_TEST_DSN with migrations applied. Whoever may write an audit ledger, even its owner, cannot change,
// delete or empty it. Clearing out old records may delete rows, but not empty a ledger, which would take the recent ones.
// Cold-archive receipts cannot be deleted or truncated either, while still permitting ARCHIVED -> PRUNED status updates.
func TestAuditLedgersCannotBeChangedOrEmptied(t *testing.T) {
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
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `SELECT DISTINCT t.tgrelid::regclass::text FROM pg_trigger t JOIN pg_proc p ON p.oid = t.tgfoid
WHERE p.oid = 'audit.enforce_audit_immutability'::regproc ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	ledgers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"audit.read_log", "iam.audit_log", "iam.checkpoint_event", "iam.erasure_receipt", "oms.secret_audit"}; !slices.Equal(ledgers, want) {
		t.Fatalf("protected ledgers = %v, want %v", ledgers, want)
	}
	refused := func(statement string) {
		t.Helper()
		_, err := tx.Exec(ctx, "SAVEPOINT attempt")
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(ctx, statement)
		if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "55000" {
			t.Errorf("%s: %v", statement, err)
		}
		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT attempt"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO oms.secret_audit (org_id, secret_name, action, actor, recorded_at) VALUES
('ledger-test', 'erp', 'SET', 'alice', now()), ('ledger-test', 'erp', 'SET', 'alice', now() - interval '200 days')`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO iam.audit_archive_receipt
(id, org_id, table_name, archive_date, row_count, status)
VALUES ('arc-ledger-test-1', 'ledger-test', 'iam.audit_log', CURRENT_DATE - 200, 1, 'ARCHIVED')`); err != nil {
		t.Fatal(err)
	}
	truncateProtected := append(slices.Clone(ledgers), "iam.audit_archive_receipt")
	for _, purging := range []string{"false", "true"} {
		if _, err := tx.Exec(ctx, `SELECT set_config('app.audit_purge_authorized', $1, true)`, purging); err != nil {
			t.Fatal(err)
		}
		refused(`UPDATE oms.secret_audit SET actor = 'mallory' WHERE org_id = 'ledger-test'`)
		refused(`DELETE FROM oms.secret_audit WHERE org_id = 'ledger-test'`)
		refused(`DELETE FROM iam.audit_archive_receipt WHERE id = 'arc-ledger-test-1'`)
		for _, ledger := range truncateProtected {
			refused(`TRUNCATE ` + ledger)
			refused(`TRUNCATE ` + ledger + ` CASCADE`)
		}
	}
	if tag, err := tx.Exec(ctx, `UPDATE iam.audit_archive_receipt SET status = 'PRUNED', pruned_rows = 1, pruned_at = now() WHERE id = 'arc-ledger-test-1'`); err != nil || tag.RowsAffected() != 1 {
		t.Errorf("updating cold-archive receipt ARCHIVED -> PRUNED: %v, %v", tag, err)
	}
	if tag, err := tx.Exec(ctx, `DELETE FROM oms.secret_audit WHERE org_id = 'ledger-test' AND recorded_at < now() - interval '180 days'`); err != nil || tag.RowsAffected() != 1 {
		t.Errorf("clearing out an old record: %v, %v", tag, err)
	}
}
