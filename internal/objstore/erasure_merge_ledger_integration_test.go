//go:build integration

package objstore

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type erasureStore struct {
	*Store
	pool *pgxpool.Pool
	ont  *spec.CompiledOntology
}

// newErasureStore returns an empty store and the context of an organization, under row-level security.
func newErasureStore(t *testing.T) (context.Context, erasureStore) {
	t.Helper()
	ctx, pool, ont, s := setup(t)
	for _, table := range []string{"edits.object_merge_ledger", "edits.erased_object"} {
		if _, err := pool.Exec(ctx, `DELETE FROM `+table+` WHERE org_id IN ('org_erasure', 'org_other')`); err != nil {
			t.Fatal(err)
		}
	}
	return tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_erasure"), true), erasureStore{s, pool, ont}
}

func (e erasureStore) edit(t *testing.T, ctx context.Context, edits ...Edit) {
	t.Helper()
	err := tenant.WithTx(ctx, e.pool, func(tx pgx.Tx) error {
		_, err := e.ApplyEdits(ctx, tx, e.ont, edits)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// mergedAircraft creates 9V-MASTER, 9V-DUP1 and 9V-DUP2, whose models all name their owner, and merges the
// duplicates into the master, which takes over the model of 9V-DUP1. A work order and a part are linked to 9V-DUP1,
// another work order to 9V-DUP2.
func mergedAircraft(t *testing.T, ctx context.Context, e erasureStore) *MergeLedgerRecord {
	t.Helper()
	aircraft := func(pk, model string) Edit {
		return Edit{Op: OpCreate, Ref: ObjectRef{Type: "Aircraft", PK: pk}, Markings: []string{"COMPARTMENT:FINANCE"}, SetMarkings: true,
			Changes: map[string]any{"tailNumber": pk, "model": model, "status": "ACTIVE", "baseAirport": "SIN"}}
	}
	order := func(pk, tail string) Edit {
		return Edit{Op: OpCreate, Ref: ObjectRef{Type: "WorkOrder", PK: pk}, Changes: map[string]any{"summary": "check", "status": "OPEN", "priority": 2, "tailNumber": tail}}
	}
	part := ObjectRef{Type: "Part", PK: "PSN-1"}
	e.edit(t, ctx,
		aircraft("9V-MASTER", "owned by Ann Master"), aircraft("9V-DUP1", "owned by Bob One"), aircraft("9V-DUP2", "owned by Cid Two"),
		order("WO-1", "9V-DUP1"), order("WO-2", "9V-DUP2"),
		Edit{Op: OpCreate, Ref: part, Changes: map[string]any{"partNumber": "PN-1", "description": "Bolt"}},
		Edit{Op: OpLink, Ref: ObjectRef{Type: "Aircraft", PK: "9V-DUP1"}, LinkType: "aircraftParts", Target: part, Changes: map[string]any{"quantity": 2, "installPosition": "seat of Bob One"}})
	var rec *MergeLedgerRecord
	err := tenant.WithTx(ctx, e.pool, func(tx pgx.Tx) (err error) {
		rec, err = ExecuteEntityMergeTx(ctx, tx, e.Store, e.ont, EntityMergeTxInput{ObjectType: "Aircraft", TargetPK: "9V-MASTER",
			SourcePKs: []string{"9V-DUP1", "9V-DUP2"}, FieldResolutions: map[string]any{"model": "owned by Bob One"}, Actor: "alice", Reason: "duplicates"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.MigratedLinks) != 3 {
		t.Fatalf("migrated links: %+v", rec.MigratedLinks)
	}
	return rec
}

func (e erasureStore) erase(t *testing.T, ctx context.Context, objectType, pk string, suppressResync bool) *ErasureResult {
	t.Helper()
	res, err := e.EraseObject(ctx, e.pool, e.ont, objectType, pk, ErasureOptions{ReceiptID: "ers_1", Actor: "alice", SuppressResync: suppressResync})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (e erasureStore) unmerge(ctx context.Context, id string, force bool) error {
	return tenant.WithTx(ctx, e.pool, func(tx pgx.Tx) error {
		_, err := ExecuteEntityUnmergeTx(ctx, tx, e.Store, e.ont, EntityUnmergeTxInput{MergeID: id, Actor: "bob", Reason: "mistake", Force: force})
		return err
	})
}

// ledger returns the record of the only merge, and the whole row as text to search it for what must be gone.
func (e erasureStore) ledger(t *testing.T, ctx context.Context) (MergeLedgerRecord, string) {
	t.Helper()
	var recs []MergeLedgerRecord
	var raw string
	err := tenant.WithReadTx(ctx, e.pool, func(tx pgx.Tx) (err error) {
		if recs, err = ListMergeLedger(ctx, tx, e.ont.APIName, "Aircraft", "", 10); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT to_jsonb(l)::text FROM edits.object_merge_ledger l WHERE org_id = $1`, tenant.OrgFrom(ctx)).Scan(&raw)
	})
	if err != nil || len(recs) != 1 {
		t.Fatalf("ledger: %+v, %v", recs, err)
	}
	return recs[0], raw
}

func absent(t *testing.T, raw string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if strings.Contains(raw, text) {
			t.Errorf("the merge ledger still has %q: %s", text, raw)
		}
	}
}

func present(t *testing.T, raw string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(raw, text) {
			t.Errorf("the merge ledger lost %q: %s", text, raw)
		}
	}
}

// Erasing a merged-away object removes its properties and links from the merge ledger. What the merge recorded of
// the other objects stays, but the merge cannot be undone any more, whether or not a tombstone was written.
func TestErasedMergeSourceLeavesTheLedger(t *testing.T) {
	for _, suppressResync := range []bool{true, false} {
		ctx, e := newErasureStore(t)
		merge := mergedAircraft(t, ctx, e)
		if res := e.erase(t, ctx, "Aircraft", "9V-DUP1", suppressResync); res.MergeRecordsScrubbed != 1 {
			t.Errorf("result %+v, want one merge record scrubbed", res)
		}
		rec, raw := e.ledger(t, ctx)
		absent(t, raw, "Bob One", "WO-1", "PSN-1")
		present(t, raw, "Ann Master", "Cid Two", "WO-2")
		if rec.Status != "ACTIVE" || rec.Actor != "alice" || !slices.Equal(rec.SourcePKs, []string{"9V-DUP1", "9V-DUP2"}) || !slices.Equal(rec.ErasedPKs, []string{"9V-DUP1"}) {
			t.Errorf("record %+v, want the merge itself on record", rec)
		}
		for _, force := range []bool{false, true} {
			if err := e.unmerge(ctx, merge.ID, force); !errors.Is(err, ErrObjectPhysicallyErased) {
				t.Errorf("unmerge (tombstone %v, force %v): %v, want ErrObjectPhysicallyErased", suppressResync, force, err)
			}
		}
		if _, err := e.Get(ctx, e.ont, ObjectRef{Type: "Aircraft", PK: "9V-DUP1"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("the erased object is back: %v", err)
		}
	}
}

// Erasing the object that others were merged into removes its properties, the values chosen for it and the links it
// took over. The states of the merged-away objects are not its data; they go when those are erased.
func TestErasedMergeTargetLeavesTheLedger(t *testing.T) {
	for _, suppressResync := range []bool{true, false} {
		ctx, e := newErasureStore(t)
		merge := mergedAircraft(t, ctx, e)
		e.erase(t, ctx, "Aircraft", "9V-MASTER", suppressResync)
		rec, raw := e.ledger(t, ctx)
		absent(t, raw, "Ann Master", "WO-1", "WO-2", "PSN-1")
		present(t, raw, "Bob One", "Cid Two")
		if len(rec.FieldResolutions) != 0 || len(rec.TargetBeforeProps) != 0 || len(rec.TargetBeforeMarkings) != 0 || !slices.Equal(rec.ErasedPKs, []string{"9V-MASTER"}) {
			t.Errorf("record %+v", rec)
		}
		if err := e.unmerge(ctx, merge.ID, true); !errors.Is(err, ErrObjectPhysicallyErased) {
			t.Errorf("unmerge (tombstone %v): %v, want ErrObjectPhysicallyErased", suppressResync, err)
		}

		e.erase(t, ctx, "Aircraft", "9V-DUP1", suppressResync)
		e.erase(t, ctx, "Aircraft", "9V-DUP2", suppressResync)
		rec, raw = e.ledger(t, ctx)
		absent(t, raw, "Bob One", "Cid Two")
		if !slices.Equal(rec.ErasedPKs, []string{"9V-DUP1", "9V-DUP2", "9V-MASTER"}) {
			t.Errorf("erased = %v", rec.ErasedPKs)
		}
	}
}

// The ledger of a merge that was undone has the same properties and is scrubbed as well.
func TestErasureScrubsUndoneMerges(t *testing.T) {
	ctx, e := newErasureStore(t)
	merge := mergedAircraft(t, ctx, e)
	if err := e.unmerge(ctx, merge.ID, false); err != nil {
		t.Fatal(err)
	}
	e.erase(t, ctx, "Aircraft", "9V-DUP1", true)
	rec, raw := e.ledger(t, ctx)
	absent(t, raw, "Bob One")
	if rec.Status != "UNMERGED" {
		t.Errorf("status %s", rec.Status)
	}
}

// Erasing an object that was only linked to a merged one keeps the merge reversible, but undoing it does not bring
// the link and its properties back.
func TestErasedLinkedObjectStaysGoneAfterUnmerge(t *testing.T) {
	ctx, e := newErasureStore(t)
	merge := mergedAircraft(t, ctx, e)
	e.erase(t, ctx, "Part", "PSN-1", false)
	e.erase(t, ctx, "WorkOrder", "WO-2", false)
	rec, raw := e.ledger(t, ctx)
	absent(t, raw, "PSN-1", "seat of", "WO-2")
	present(t, raw, "Ann Master", "Bob One", "WO-1")
	if len(rec.ErasedPKs) != 0 {
		t.Errorf("erased = %v, want none of the merged objects", rec.ErasedPKs)
	}
	if err := e.unmerge(ctx, merge.ID, false); err != nil {
		t.Fatalf("unmerge: %v", err)
	}
	if o, err := e.Get(ctx, e.ont, ObjectRef{Type: "Aircraft", PK: "9V-DUP1"}); err != nil || o.Props["model"] != "owned by Bob One" {
		t.Errorf("restored: %+v, %v", o, err)
	}
	if o, err := e.Get(ctx, e.ont, ObjectRef{Type: "WorkOrder", PK: "WO-1"}); err != nil || o.Props["tailNumber"] != "9V-DUP1" {
		t.Errorf("work order: %+v, %v", o, err)
	}
	var links int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM `+tableIdent(LinkTableName(e.ont.LinkTypes["aircraftParts"]))+` WHERE to_pk = 'PSN-1'`).Scan(&links); err != nil || links != 0 {
		t.Errorf("%d links to the erased part, %v", links, err)
	}
}

// An object of another type or organization that has the same key is not the erased one.
func TestErasureSparesNamesakesInTheMergeLedger(t *testing.T) {
	ctx, e := newErasureStore(t)
	mergedAircraft(t, ctx, e)
	_, before := e.ledger(t, ctx)
	if res := e.erase(t, ctx, "Part", "9V-DUP1", true); res.MergeRecordsScrubbed != 0 {
		t.Errorf("result %+v", res)
	}
	e.erase(t, tenant.WithOrg(ctx, "org_other"), "Aircraft", "9V-DUP1", true)
	if _, after := e.ledger(t, ctx); after != before {
		t.Errorf("the ledger changed:\n%s\n%s", after, before)
	}
}
