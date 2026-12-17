//go:build integration

package objstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
)

func inTx(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fn func(tx pgx.Tx) error) {
	t.Helper()
	if err := pgx.BeginFunc(ctx, pool, fn); err != nil {
		t.Fatal(err)
	}
}

func sourceRow(pk string, prio int) SourceRow {
	return SourceRow{PK: pk, TS: time.Now().UTC(), Props: map[string]any{
		"summary": "from source", "status": "OPEN", "priority": prio, "tailNumber": "B-1234"}}
}

func editedProps(t *testing.T, ctx context.Context, pool *pgxpool.Pool, pk string) []string {
	t.Helper()
	var raw string
	if err := pool.QueryRow(ctx, `SELECT "_edited_props"::text FROM obj.mro__work_order WHERE "_pk" = $1`, pk).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	keys, _ := decodeEditedProps(raw)
	return keys
}

func TestReuseDeletedPrimaryKey(t *testing.T) {
	ctx, pool, ont, s := setup(t)
	if _, err := apply(ctx, pool, s, ont, newWO("WO-1")); err != nil {
		t.Fatal(err)
	}
	first, _ := s.Get(ctx, ont, wo("WO-1"))
	if _, err := apply(ctx, pool, s, ont, Edit{Op: OpDelete, Ref: wo("WO-1"), ExpectedVersion: 1}); err != nil {
		t.Fatal(err)
	}
	gone, err := s.GetDeleted(ctx, ont, []ObjectRef{wo("WO-1"), wo("WO-404")})
	if err != nil || len(gone) != 1 || gone[wo("WO-1")].RID != first.RID {
		t.Fatalf("GetDeleted = %v, %v", gone, err)
	}

	recreate := Edit{Op: OpCreate, Ref: wo("WO-1"), Changes: map[string]any{"summary": "again", "status": "OPEN", "tailNumber": "B-9"}}
	vers, err := apply(ctx, pool, s, ont, recreate)
	if err != nil {
		t.Fatalf("re-create: %v", err)
	}
	o, err := s.Get(ctx, ont, wo("WO-1"))
	if err != nil {
		t.Fatal(err)
	}
	if o.RID == first.RID || o.Version != 3 || vers[wo("WO-1")] != 3 {
		t.Errorf("new object: rid %s (old %s), version %d", o.RID, first.RID, o.Version)
	}
	if o.Props["summary"] != "again" || o.Props["priority"] != nil || o.Props["estimatedCost"] != nil {
		t.Errorf("properties not taken from the create only: %v", o.Props)
	}
	if got := editedProps(t, ctx, pool, "WO-1"); len(got) != 3 {
		t.Errorf("edited props = %v, want the three created properties", got)
	}

	// A live object still cannot be created twice.
	if _, err := apply(ctx, pool, s, ont, recreate); !errors.Is(err, ErrAlreadyExists) || errors.Is(err, ErrPKReuseForbidden) {
		t.Errorf("duplicate create: %v", err)
	}

	// pkReuse: forbid.
	ont.ObjectTypes["WorkOrder"].PKReuse = spec.PKReuseForbid
	if _, err := apply(ctx, pool, s, ont, Edit{Op: OpDelete, Ref: wo("WO-1")}); err != nil {
		t.Fatal(err)
	}
	_, err = apply(ctx, pool, s, ont, recreate)
	if !errors.Is(err, ErrPKReuseForbidden) || !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("forbidden reuse: %v", err)
	}
}

func TestSourceRowRevivesSourceDeletedObject(t *testing.T) {
	ctx, pool, ont, s := setup(t)
	upsert := func(rows ...SourceRow) {
		inTx(t, ctx, pool, func(tx pgx.Tx) error {
			_, err := s.UpsertFromSource(ctx, tx, ont, "WorkOrder", rows)
			return err
		})
	}
	upsert(sourceRow("WO-S", 2))
	inTx(t, ctx, pool, func(tx pgx.Tx) error {
		_, err := s.DeleteFromSource(ctx, tx, ont, "WorkOrder", []string{"WO-S"})
		return err
	})
	if _, err := s.Get(ctx, ont, wo("WO-S")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after source delete: %v", err)
	}
	upsert(sourceRow("WO-S", 4))
	o, err := s.Get(ctx, ont, wo("WO-S"))
	if err != nil || o.Props["priority"] != int64(4) {
		t.Fatalf("the reappearing source row must bring the object back: %v, %v", o, err)
	}
}

func TestDropAllEdits(t *testing.T) {
	ctx, pool, ont, s := setup(t)
	inTx(t, ctx, pool, func(tx pgx.Tx) error {
		_, err := s.UpsertFromSource(ctx, tx, ont, "WorkOrder", []SourceRow{sourceRow("WO-S1", 2), sourceRow("WO-S2", 3)})
		return err
	})
	if _, err := apply(ctx, pool, s, ont,
		Edit{Op: OpModify, Ref: wo("WO-S1"), Changes: map[string]any{"priority": 5}},
		Edit{Op: OpDelete, Ref: wo("WO-S2")},
		newWO("WO-A"),
		Edit{Op: OpCreate, Ref: ObjectRef{Type: "Aircraft", PK: "B-1"}, Changes: map[string]any{"status": "ACTIVE"}},
		Edit{Op: OpCreate, Ref: ObjectRef{Type: "Part", PK: "P-1"}, Changes: map[string]any{"partNumber": "PN-1"}},
		Edit{Op: OpLink, LinkType: "aircraftParts", Ref: ObjectRef{Type: "Aircraft", PK: "B-1"}, Target: ObjectRef{Type: "Part", PK: "P-1"}},
	); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Get(ctx, ont, wo("WO-S1"))

	var res DropEditsResult
	inTx(t, ctx, pool, func(tx pgx.Tx) error {
		var err error
		res, err = DropAllEdits(ctx, tx, ont, "WorkOrder")
		return err
	})
	if res.DeletedCount != 1 || res.Deleted[0] != "WO-A" || res.Reverted != 2 || res.LinkRows != 0 {
		t.Fatalf("result = %+v", res)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM obj.mro__work_order WHERE "_pk" = 'WO-A'`).Scan(&n)
	if n != 0 {
		t.Error("the action-created object must be gone")
	}
	after, _ := s.Get(ctx, ont, wo("WO-S1"))
	if len(editedProps(t, ctx, pool, "WO-S1")) != 0 || after.Version != before.Version+1 {
		t.Errorf("WO-S1 after: edited %v, version %d (was %d)", editedProps(t, ctx, pool, "WO-S1"), after.Version, before.Version)
	}

	// The next sync restores the source values and the object a user deleted.
	inTx(t, ctx, pool, func(tx pgx.Tx) error {
		_, err := s.UpsertFromSource(ctx, tx, ont, "WorkOrder", []SourceRow{sourceRow("WO-S1", 2), sourceRow("WO-S2", 3)})
		return err
	})
	o1, _ := s.Get(ctx, ont, wo("WO-S1"))
	if o1 == nil || o1.Props["priority"] != int64(2) {
		t.Errorf("WO-S1 after resync = %v", o1)
	}
	if _, err := s.Get(ctx, ont, wo("WO-S2")); err != nil {
		t.Errorf("WO-S2 should be back after resync: %v", err)
	}

	// Link rows written by actions go with the object types they connect.
	inTx(t, ctx, pool, func(tx pgx.Tx) error {
		var err error
		res, err = DropAllEdits(ctx, tx, ont, "Aircraft")
		return err
	})
	if res.LinkRows != 1 || res.DeletedCount != 1 {
		t.Errorf("Aircraft result = %+v", res)
	}
	if got := LinkTypesTouching(ont, "Part"); len(got) != 1 || got[0] != "aircraftParts" {
		t.Errorf("LinkTypesTouching = %v", got)
	}
}

func TestRenameEditedPropertyAndBackfill(t *testing.T) {
	ctx, pool, ont, s := setup(t)
	noPrio := Edit{Op: OpCreate, Ref: wo("WO-2"), Changes: map[string]any{"summary": "s", "status": "OPEN", "tailNumber": "B-1"}}
	if _, err := apply(ctx, pool, s, ont, newWO("WO-1"), noPrio); err != nil {
		t.Fatal(err)
	}
	inTx(t, ctx, pool, func(tx pgx.Tx) error {
		n, err := RenameEditedProperty(ctx, tx, ont, "WorkOrder", "priority", "urgency")
		if err == nil && n != 1 {
			t.Errorf("renamed markers on %d objects, want 1", n)
		}
		return err
	})
	got := editedProps(t, ctx, pool, "WO-1")
	has := map[string]bool{}
	for _, p := range got {
		has[p] = true
	}
	if !has["urgency"] || has["priority"] {
		t.Errorf("edited props after rename = %v", got)
	}

	inTx(t, ctx, pool, func(tx pgx.Tx) error {
		n, err := BackfillProperty(ctx, tx, ont, "WorkOrder", "priority", 3)
		if err == nil && n != 1 {
			t.Errorf("backfilled %d objects, want 1", n)
		}
		return err
	})
	o1, _ := s.Get(ctx, ont, wo("WO-1"))
	o2, _ := s.Get(ctx, ont, wo("WO-2"))
	if o1.Props["priority"] != int64(2) || o2.Props["priority"] != int64(3) || o2.Version != 2 {
		t.Errorf("after backfill: WO-1 %v, WO-2 %v (v%d)", o1.Props["priority"], o2.Props["priority"], o2.Version)
	}
}

func TestMigrationDDLIsIdempotent(t *testing.T) {
	ctx, pool, _, _ := setup(t)
	old, cur := renameSummary(t)
	cur.ObjectTypes["WorkOrder"].Properties["priority"].Type = spec.TypeRef{Base: spec.TLong}
	migs := []spec.Migration{
		{Type: spec.MigRenameProperty, ObjectType: "WorkOrder", From: "summary", To: "headline"},
		{Type: spec.MigCastProperty, ObjectType: "WorkOrder", Property: "priority"},
	}
	stmts, err := PlanDDLWith(old, cur, migs)
	if err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ {
		for _, st := range stmts {
			if _, err := pool.Exec(ctx, st); err != nil {
				t.Fatalf("round %d: %v\n%s", round, err, st)
			}
		}
	}
	var cols []string
	rows, _ := pool.Query(ctx, `SELECT column_name || ':' || data_type FROM information_schema.columns
WHERE table_schema = 'obj' AND table_name = 'mro__work_order' AND column_name IN ('summary', 'headline', 'priority') ORDER BY 1`)
	for rows.Next() {
		var c string
		_ = rows.Scan(&c)
		cols = append(cols, c)
	}
	rows.Close()
	if len(cols) != 2 || cols[0] != "headline:text" || cols[1] != "priority:bigint" {
		t.Errorf("columns = %v", cols)
	}
}
