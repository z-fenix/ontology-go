//go:build integration

package indexer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

type faultInjectingRowSource struct {
	inner     RowSource
	failOn    int // 1-based ReadPage call to fail on; 0 disables failure
	calls     int
	afterArgs []string
}

func (f *faultInjectingRowSource) ReadChanges(ctx context.Context, p *sourcePlan, afterTS *time.Time, afterPK string, limit int) ([]objstore.SourceRow, error) {
	return f.inner.ReadChanges(ctx, p, afterTS, afterPK, limit)
}

func (f *faultInjectingRowSource) ReadPage(ctx context.Context, p *sourcePlan, afterPK string, limit int) ([]objstore.SourceRow, error) {
	f.calls++
	f.afterArgs = append(f.afterArgs, afterPK)
	if f.failOn > 0 && f.calls == f.failOn {
		return nil, errors.New("simulated network interruption mid-full-sync")
	}
	return f.inner.ReadPage(ctx, p, afterPK, limit)
}

func (f *faultInjectingRowSource) ReadLinks(ctx context.Context, p *linkPlan) ([]objstore.LinkRow, error) {
	return f.inner.ReadLinks(ctx, p)
}

func TestChunkedFullSyncResumableAndEpochReconciliation(t *testing.T) {
	ctx, pool, ont, ix := setup(t)
	exec(t, pool, `DELETE FROM indexer.sync_epoch_pk`)

	for i := 1; i <= 10; i++ {
		tail := fmt.Sprintf("B-%02d", i)
		exec(t, pool, `INSERT INTO public.aircraft (tail_no, model_code, status, total_fh, base_iata) VALUES ($1, 'A320', 'ACTIVE', $2, 'SIN')`, tail, float64(i*100))
	}

	faultSrc := &faultInjectingRowSource{
		inner:  PostgresSource{Q: pool},
		failOn: 3, // fail after 2 committed chunks (6 rows)
	}
	ix.FullBatchSize = 3
	ix.Sources = nil
	ix.RowSources = map[string]RowSource{"mro_db": faultSrc}

	res, err := ix.SyncObjectType(ctx, ont, "Aircraft", false)
	if err == nil || !strings.Contains(err.Error(), "simulated network interruption") {
		t.Fatalf("expected simulated interruption on chunk 3, got res=%+v err=%v", res, err)
	}
	if res.Stats.Inserted != 6 {
		t.Fatalf("expected 6 rows committed before interruption, got %+v", res.Stats)
	}

	// Verify chunks 1 & 2 are already query-visible and checkpoint persisted in sync_state & sync_epoch_pk.
	if o := get(t, ix, ont, "Aircraft", "B-06"); o == nil {
		t.Fatal("expected B-06 from chunk 2 to be visible immediately after chunk commit")
	}
	if o := get(t, ix, ont, "Aircraft", "B-07"); o != nil {
		t.Fatal("B-07 should not be committed yet")
	}
	var epoch, seen int64
	var afterPK *string
	var lastFull *time.Time
	if err := pool.QueryRow(ctx, `SELECT full_sync_epoch, full_sync_after_pk, full_sync_seen, last_full_sync FROM indexer.sync_state WHERE ontology = 'mro' AND source = 'object:Aircraft'`).
		Scan(&epoch, &afterPK, &seen, &lastFull); err != nil {
		t.Fatalf("query sync_state checkpoint: %v", err)
	}
	if epoch != 1 || afterPK == nil || *afterPK != "B-06" || seen != 6 || lastFull != nil {
		t.Fatalf("unexpected mid-sync checkpoint: epoch=%d afterPK=%v seen=%d lastFull=%v", epoch, afterPK, seen, lastFull)
	}
	var epochPKCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM indexer.sync_epoch_pk WHERE ontology = 'mro' AND source = 'object:Aircraft' AND epoch = 1`).Scan(&epochPKCount); err != nil || epochPKCount != 6 {
		t.Fatalf("expected 6 rows in sync_epoch_pk for epoch 1, got %d (err=%v)", epochPKCount, err)
	}

	// Clear fault and resume: must pick up at afterPK="B-06" without re-reading B-01..B-06.
	faultSrc.failOn = 0
	faultSrc.calls = 0
	faultSrc.afterArgs = nil
	res, err = ix.SyncObjectType(ctx, ont, "Aircraft", false)
	if err != nil {
		t.Fatalf("resumed full sync failed: %v", err)
	}
	if len(faultSrc.afterArgs) == 0 || faultSrc.afterArgs[0] != "B-06" {
		t.Fatalf("resumed sync should start ReadPage from afterPK=B-06, got %v", faultSrc.afterArgs)
	}
	if res.Stats.Inserted != 4 || res.Stats.Deleted != 0 {
		t.Fatalf("expected 4 remaining rows inserted, got %+v", res.Stats)
	}
	if o := get(t, ix, ont, "Aircraft", "B-10"); o == nil {
		t.Fatal("expected B-10 after resumed completion")
	}
	if err := pool.QueryRow(ctx, `SELECT full_sync_after_pk, last_full_sync FROM indexer.sync_state WHERE ontology = 'mro' AND source = 'object:Aircraft'`).
		Scan(&afterPK, &lastFull); err != nil {
		t.Fatalf("query finalized sync_state: %v", err)
	}
	if afterPK != nil || lastFull == nil {
		t.Fatalf("expected cleared checkpoint and non-null last_full_sync, got afterPK=%v lastFull=%v", afterPK, lastFull)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM indexer.sync_epoch_pk WHERE ontology = 'mro' AND source = 'object:Aircraft'`).Scan(&epochPKCount); err != nil || epochPKCount != 0 {
		t.Fatalf("expected sync_epoch_pk cleaned up after finalize, got %d (err=%v)", epochPKCount, err)
	}

	// Create a user-only object (no _source_ts) and delete 2 source rows: epoch reconciliation must
	// soft-delete the 2 missing source rows while leaving the user-created object intact.
	userEdit(t, pool, ix, ont, objstore.Edit{
		Op:      objstore.OpCreate,
		Ref:     objstore.ObjectRef{Type: "Aircraft", PK: "B-USER"},
		Changes: map[string]any{"tailNumber": "B-USER", "model": "C919", "status": "ACTIVE"},
	})
	exec(t, pool, `DELETE FROM public.aircraft WHERE tail_no IN ('B-02', 'B-09')`)

	res, err = ix.SyncObjectType(ctx, ont, "Aircraft", false)
	if err != nil {
		t.Fatalf("epoch reconciliation sync failed: %v", err)
	}
	if res.Stats.Deleted != 2 {
		t.Fatalf("expected 2 source-deleted rows, got %+v", res.Stats)
	}
	if get(t, ix, ont, "Aircraft", "B-02") != nil || get(t, ix, ont, "Aircraft", "B-09") != nil {
		t.Fatal("missing source rows must be soft-deleted")
	}
	if get(t, ix, ont, "Aircraft", "B-USER") == nil {
		t.Fatal("user-created object must survive source epoch reconciliation")
	}

	// Restore 12 sourced rows then wipe 10 (>50%) -> mass-delete guard must block deletion and clear checkpoint.
	for i := 11; i <= 14; i++ {
		exec(t, pool, `INSERT INTO public.aircraft (tail_no, model_code, status, total_fh, base_iata) VALUES ($1, 'A320', 'ACTIVE', 50, 'SIN')`, fmt.Sprintf("B-%02d", i))
	}
	if _, err := ix.SyncObjectType(ctx, ont, "Aircraft", false); err != nil {
		t.Fatalf("sync 12 rows: %v", err)
	}
	exec(t, pool, `DELETE FROM public.aircraft WHERE tail_no <> 'B-01'`)
	if _, err := ix.SyncObjectType(ctx, ont, "Aircraft", false); !errors.Is(err, ErrDeleteGuard) {
		t.Fatalf("expected ErrDeleteGuard when >50%% rows disappear, got %v", err)
	}
	if get(t, ix, ont, "Aircraft", "B-05") == nil {
		t.Fatal("refused mass-delete must leave existing objects intact")
	}
	if err := pool.QueryRow(ctx, `SELECT full_sync_after_pk FROM indexer.sync_state WHERE ontology = 'mro' AND source = 'object:Aircraft'`).Scan(&afterPK); err != nil {
		t.Fatal(err)
	}
	if afterPK != nil {
		t.Fatalf("delete guard should clear full_sync_after_pk so next run scans cleanly, got %q", *afterPK)
	}
	ix.Force = true
	res, err = ix.SyncObjectType(ctx, ont, "Aircraft", false)
	if err != nil || res.Stats.Deleted != 11 {
		t.Fatalf("forced sync after delete guard = %+v, %v (want 11 deleted)", res.Stats, err)
	}
}

func TestPostgresLogicalReplicationWalLevelFailClosedAndLiveCDC(t *testing.T) {
	ctx, pool, ont, ix := setup(t)
	exec(t, pool, `DELETE FROM indexer.sync_epoch_pk`)

	// Configure Aircraft datasource to use logical_replication on the test copy of the ontology.
	ont.ObjectTypes["Aircraft"].Datasource.SyncMode = spec.DatasourceSyncModeLogicalReplication
	ont.ObjectTypes["Aircraft"].Datasource.Publication = "onto_pub_test_aircraft"
	ont.ObjectTypes["Aircraft"].Datasource.ReplicationSlot = "onto_slot_test_aircraft"

	// Part 1: Verify fail-closed behavior if the primary test DB has wal_level != logical.
	var walLevel string
	if err := pool.QueryRow(ctx, `SHOW wal_level`).Scan(&walLevel); err != nil {
		t.Fatal(err)
	}
	if strings.ToLower(strings.TrimSpace(walLevel)) != "logical" {
		_, err := ix.SyncObjectType(ctx, ont, "Aircraft", false)
		if !errors.Is(err, ErrLogicalReplicationDisabled) {
			t.Fatalf("expected ErrLogicalReplicationDisabled when wal_level=%q, got %v", walLevel, err)
		}
	}

	// Part 2: Run full live pglogrepl WAL CDC against a wal_level=logical PostgreSQL source (either
	// ONTO_TEST_LOGICAL_DSN or the primary test DB when already logical).
	logicalDSN := strings.TrimSpace(os.Getenv("ONTO_TEST_LOGICAL_DSN"))
	if logicalDSN == "" && strings.ToLower(strings.TrimSpace(walLevel)) == "logical" {
		logicalDSN = os.Getenv("ONTO_TEST_DSN")
	}
	if logicalDSN == "" {
		t.Log("ONTO_TEST_LOGICAL_DSN not set and primary test DB wal_level != logical; skipping live WAL streaming sub-check")
		return
	}

	srcPool, err := pgxpool.New(ctx, logicalDSN)
	if err != nil {
		t.Fatalf("connect logical source DB: %v", err)
	}
	defer srcPool.Close()

	// Prepare clean source table, publication, and slot on the logical replication source DB.
	cleanupLogical := func() {
		_, _ = srcPool.Exec(context.Background(), `SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = 'onto_slot_test_aircraft'`)
		_, _ = srcPool.Exec(context.Background(), `DROP PUBLICATION IF EXISTS onto_pub_test_aircraft`)
	}
	cleanupLogical()
	t.Cleanup(cleanupLogical)

	exec(t, srcPool, `DROP TABLE IF EXISTS public.aircraft`)
	exec(t, srcPool, `CREATE TABLE public.aircraft (tail_no text PRIMARY KEY, model_code text, status text, total_fh numeric, base_iata text, engine_egt_series text)`)
	exec(t, srcPool, `INSERT INTO public.aircraft (tail_no, model_code, status, total_fh, base_iata) VALUES ('B-1001','A320','ACTIVE',100,'SIN'),('B-1002','B737','ACTIVE',200,'HKG')`)
	exec(t, pool, `DELETE FROM indexer.sync_state WHERE ontology = 'mro' AND source = 'object:Aircraft'`)

	ix.Sources = nil
	ix.RowSources = map[string]RowSource{"mro_db": PostgresSource{Q: srcPool, DSN: logicalDSN}}
	ix.FullBatchSize = 10
	ix.CDCIdleTimeout = 250 * time.Millisecond

	// Round 1: creates publication + slot, runs chunked baseline full sync, persists cdc_lsn & cdc_slot.
	res, err := ix.SyncObjectType(ctx, ont, "Aircraft", false)
	if err != nil || res.Mode != "full" || res.Stats.Inserted != 2 {
		t.Fatalf("CDC baseline sync = %+v, %v", res, err)
	}
	var lsn1, slotName string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(cdc_lsn,''), COALESCE(cdc_slot,'') FROM indexer.sync_state WHERE ontology = 'mro' AND source = 'object:Aircraft'`).Scan(&lsn1, &slotName); err != nil {
		t.Fatal(err)
	}
	if lsn1 == "" || slotName != "onto_slot_test_aircraft" {
		t.Fatalf("expected persisted cdc_lsn & cdc_slot, got lsn=%q slot=%q", lsn1, slotName)
	}

	// User edits B-1001 status -> APPLY_USER_EDITS must survive WAL UPDATE!
	userEdit(t, pool, ix, ont, objstore.Edit{
		Op:      objstore.OpModify,
		Ref:     objstore.ObjectRef{Type: "Aircraft", PK: "B-1001"},
		Changes: map[string]any{"status": "GROUNDED"},
	})

	// Perform live INSERT, UPDATE, and DELETE on the logical source DB.
	exec(t, srcPool, `INSERT INTO public.aircraft (tail_no, model_code, status, total_fh, base_iata) VALUES ('B-1003','A350','ACTIVE',300,'PEK')`)
	exec(t, srcPool, `UPDATE public.aircraft SET status = 'ACTIVE', base_iata = 'PVG', total_fh = 150 WHERE tail_no = 'B-1001'`)
	exec(t, srcPool, `DELETE FROM public.aircraft WHERE tail_no = 'B-1002'`)

	// Round 2: streams WAL changes via pglogrepl + pgoutput.
	res, err = ix.SyncObjectType(ctx, ont, "Aircraft", false)
	if err != nil || res.Mode != "logical_replication" {
		t.Fatalf("WAL CDC round = %+v, %v", res, err)
	}
	if res.Stats.Inserted != 1 || res.Stats.Updated != 1 || res.Stats.Deleted != 1 {
		t.Fatalf("expected 1 inserted, 1 updated, 1 deleted from WAL CDC, got %+v", res.Stats)
	}
	o1 := get(t, ix, ont, "Aircraft", "B-1001")
	if o1 == nil || o1.Props["status"] != "GROUNDED" || o1.Props["baseAirport"] != "PVG" || o1.Props["flightHours"] != 150.0 {
		t.Fatalf("WAL UPDATE must preserve user-edited status while updating unedited props: %+v", o1)
	}
	if get(t, ix, ont, "Aircraft", "B-1002") != nil {
		t.Fatal("WAL DELETE must soft-delete B-1002")
	}
	if o3 := get(t, ix, ont, "Aircraft", "B-1003"); o3 == nil || o3.Props["model"] != "A350" || o3.Props["baseAirport"] != "PEK" {
		t.Fatalf("WAL INSERT must materialize B-1003: %+v", o3)
	}
	var lsn2 string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(cdc_lsn,'') FROM indexer.sync_state WHERE ontology = 'mro' AND source = 'object:Aircraft'`).Scan(&lsn2); err != nil {
		t.Fatal(err)
	}
	if lsn2 == "" || lsn2 == lsn1 {
		t.Fatalf("expected cdc_lsn to advance after WAL commits, before=%q after=%q", lsn1, lsn2)
	}
}

// keyOrderedRowSource pages like a source whose pages follow the primary-key column.
type keyOrderedRowSource struct{ *faultInjectingRowSource }

func (keyOrderedRowSource) pagesInKeyOrder() {}

// An interrupted full sync may only go on in the order in which it began: the rows that another order puts before the
// checkpoint would never be read, and their objects would be deleted as missing.
func TestFullSyncResumesOnlyInItsOwnKeyOrder(t *testing.T) {
	ctx, pool, ont, ix := setup(t)
	exec(t, pool, `DELETE FROM indexer.sync_epoch_pk`)
	exec(t, pool, `INSERT INTO public.aircraft (tail_no, model_code, status) SELECT 'B-' || i, 'A320', 'ACTIVE' FROM generate_series(1, 9) i`)
	src := &faultInjectingRowSource{inner: PostgresSource{Q: pool}}
	ix.FullBatchSize, ix.Sources = 3, nil
	ix.RowSources = map[string]RowSource{"mro_db": keyOrderedRowSource{src}}
	if res, err := ix.SyncObjectType(ctx, ont, "Aircraft", false); err != nil || res.Stats.Inserted != 9 {
		t.Fatalf("first sync = %+v, %v", res, err)
	}

	// An earlier version stopped after B-6 in another order, in which it had not come to B-1 yet.
	exec(t, pool, `UPDATE indexer.sync_state SET full_sync_epoch = 7, full_sync_after_pk = 'B-6', full_sync_seen = 5 WHERE source = 'object:Aircraft'`)
	exec(t, pool, `INSERT INTO indexer.sync_epoch_pk (org_id, ontology, source, epoch, pk)
SELECT 'default', 'mro', 'object:Aircraft', 7, 'B-' || i FROM generate_series(2, 6) i`)
	src.afterArgs = nil
	res, err := ix.SyncObjectType(ctx, ont, "Aircraft", true)
	if err != nil || res.Stats.Deleted != 0 || get(t, ix, ont, "Aircraft", "B-1") == nil {
		t.Fatalf("sync over a checkpoint in another order = %+v, %v; want no deleted object", res, err)
	}
	if len(src.afterArgs) == 0 || src.afterArgs[0] != "" {
		t.Errorf("pages read after %q, want a start from the first row", src.afterArgs)
	}

	// Its own checkpoint is good to go on from.
	src.calls, src.failOn, src.afterArgs = 0, 3, nil
	if _, err := ix.SyncObjectType(ctx, ont, "Aircraft", true); err == nil {
		t.Fatal("the third page must fail")
	}
	src.calls, src.failOn, src.afterArgs = 0, 0, nil
	if res, err := ix.SyncObjectType(ctx, ont, "Aircraft", true); err != nil || res.Stats.Deleted != 0 {
		t.Fatalf("resumed sync = %+v, %v", res, err)
	}
	if len(src.afterArgs) == 0 || src.afterArgs[0] != "B-6" {
		t.Errorf("pages read after %q, want to go on after B-6", src.afterArgs)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM indexer.sync_epoch_pk`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d keys left after the sync (%v), want none", left, err)
	}
}
