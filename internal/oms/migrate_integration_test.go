//go:build integration

package oms

import (
	"errors"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/platform/apperr"
)

// woRenamed is woYAML after renaming status to state, with a new required property backfilled.
const woRenamed = `objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    state: { type: string }
    shift: { type: string, required: true }
  datasource:
    connector: mro_db
    table: public.wo
    columnMapping: { state: status }
`

const renameMigrations = `migrations:
  - { type: renameProperty, objectType: WorkOrder, from: status, to: state }
  - { type: backfill, objectType: WorkOrder, property: shift, default: DAY }
`

func errCode(err error) string {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func TestPublishRunsMigrations(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	for _, stmt := range []string{`TRUNCATE edits.side_effect_run, edits.outbox, edits.object_edit, edits.action_run`} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c1", Actor: "u", Files: files(woYAML(""))}); err != nil {
		t.Fatal(err)
	}
	// An edited object and its audit record under the old property name.
	for _, stmt := range []string{
		`INSERT INTO obj.mro__work_order ("_pk", "_rid", "id", "status", "_edited_props") VALUES ('WO-1', 'ri.1', 'WO-1', 'OPEN', '{"status":"2026-12-16T00:00:00Z"}'::jsonb)`,
		`INSERT INTO edits.action_run (action_rid, ontology, ontology_ver, action_type, actor_id, actor_kind, request_hash, parameters, status)
VALUES ('ri.action.1', 'mro', 1, 'x', 'u', 'USER', 'h', '{}', 'COMMITTED')`,
		`INSERT INTO edits.object_edit (action_rid, ontology, object_type, object_pk, op, changes, before)
VALUES ('ri.action.1', 'mro', 'WorkOrder', 'WO-1', 'MODIFY', '{"status": "OPEN"}', '{"status": "NEW"}')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}

	// Without the migrations the rename is two breaking changes.
	_, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c2", Actor: "u", Files: files(woRenamed)})
	if errCode(err) != "PUB002" {
		t.Fatalf("publish without migrations: %v", err)
	}

	withMigrations := files(woRenamed, SourceFile{Path: "migrations.yaml", Content: renameMigrations})
	dry, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c2", Actor: "u", DryRun: true, Files: withMigrations})
	if err != nil || len(dry.Migrations) != 2 || dry.Migrations[0].Status != StepPending {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}

	res, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c2", Actor: "alice", Files: withMigrations})
	if err != nil {
		t.Fatalf("publish with migrations: %v", err)
	}
	if res.Version != 2 || len(res.Migrations) != 2 || res.Migrations[0].Status != StepApplied {
		t.Fatalf("result = %+v", res)
	}
	var state, shift string
	var edited map[string]any
	if err := pool.QueryRow(ctx, `SELECT "state", "shift", "_edited_props" FROM obj.mro__work_order WHERE "_pk" = 'WO-1'`).Scan(&state, &shift, &edited); err != nil {
		t.Fatal(err)
	}
	if state != "OPEN" || shift != "DAY" || len(edited) != 1 || edited["state"] == nil {
		t.Errorf("row after migration: state=%q shift=%q edited=%v", state, shift, edited)
	}
	var changes, before string
	pool.QueryRow(ctx, `SELECT changes::text, before::text FROM edits.object_edit WHERE object_pk = 'WO-1'`).Scan(&changes, &before)
	if !strings.Contains(changes, `"state"`) || strings.Contains(changes, `"status"`) || !strings.Contains(before, `"state"`) {
		t.Errorf("edit history not renamed: changes=%s before=%s", changes, before)
	}

	migs, err := store.ListMigrations(ctx, "mro", 0)
	if err != nil || len(migs) != 2 || migs[0].AppliedBy != "alice" || migs[0].Version != 2 {
		t.Fatalf("audit records = %+v, %v", migs, err)
	}

	// Publishing on top with the stale declarations kept: nothing runs again (MG002 warnings).
	again, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c3", Actor: "u",
		Files: files(strings.Replace(woRenamed, "    shift:", "    note: { type: string }\n    shift:", 1),
			SourceFile{Path: "migrations.yaml", Content: renameMigrations})})
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Diagnostics) != 2 || again.Diagnostics[0].Code != "MG002" {
		t.Errorf("re-publish diagnostics = %v", again.Diagnostics)
	}
	for _, st := range again.Migrations {
		if st.Status != StepSkipped {
			t.Errorf("re-publish step %+v", st)
		}
	}

	// Rolling back across the rename is refused.
	if err := svc.ActivateVersion(ctx, "mro", 1); errCode(err) != "ROLLBACK_INCOMPATIBLE" {
		t.Errorf("rollback across a rename: %v", err)
	}
}

func TestDropAllEditsNeedsConfirmationAndRunsOnce(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c1", Actor: "u", Files: files(woYAML(""))}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO obj.mro__work_order ("_pk", "_rid", "id", "status", "_source_ts") VALUES ('WO-S', 'ri.s', 'WO-S', 'OPEN', now())`,
		`UPDATE obj.mro__work_order SET "status" = 'EDITED', "_edited_props" = '{"status":"2026-12-16T00:00:00Z"}'::jsonb, "_edit_ts" = now() WHERE "_pk" = 'WO-S'`,
		`INSERT INTO obj.mro__work_order ("_pk", "_rid", "id", "status") VALUES ('WO-A', 'ri.a', 'WO-A', 'OPEN')`,
		`INSERT INTO indexer.sync_state (ontology, source, last_full_sync) VALUES ('mro', 'object:WorkOrder', now())
ON CONFLICT (org_id, ontology, source) DO UPDATE SET last_full_sync = now()`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	drop := files(woYAML(""), SourceFile{Path: "migrations.yaml",
		Content: "migrations:\n  - { type: dropAllEdits, objectType: WorkOrder, id: reset-1 }\n"})

	_, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c2", Actor: "u", Files: drop})
	if errCode(err) != "MIGRATION_CONFIRMATION_REQUIRED" {
		t.Fatalf("unconfirmed dropAllEdits: %v", err)
	}
	res, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c2", Actor: "u", Files: drop,
		ConfirmDropAllEdits: []string{"WorkOrder"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Migrations) != 1 || res.Migrations[0].Status != StepApplied || res.Migrations[0].Details["deleted"] != 1 {
		t.Fatalf("result = %+v", res.Migrations)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM obj.mro__work_order WHERE "_pk" = 'WO-A'`).Scan(&n)
	var edited map[string]any
	pool.QueryRow(ctx, `SELECT "_edited_props" FROM obj.mro__work_order WHERE "_pk" = 'WO-S'`).Scan(&edited)
	var reset bool
	pool.QueryRow(ctx, `SELECT last_full_sync IS NULL FROM indexer.sync_state WHERE ontology = 'mro' AND source = 'object:WorkOrder'`).Scan(&reset)
	var events int
	pool.QueryRow(ctx, `SELECT count(*) FROM edits.outbox WHERE aggregate = 'WorkOrder' AND aggregate_id = 'WO-A'`).Scan(&events)
	if n != 0 || len(edited) != 0 || !reset || events == 0 {
		t.Errorf("after dropAllEdits: WO-A rows %d, WO-S edited %v, indexer reset %v, outbox events %d", n, edited, reset, events)
	}

	// The declaration stays in the sources; the next publish does not run it again.
	next, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c3", Actor: "u",
		Files: files(woYAML("    note: { type: string }\n"), drop[2])})
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Migrations) != 1 || next.Migrations[0].Status != StepAlreadyApplied {
		t.Errorf("second publish = %+v", next.Migrations)
	}
	migs, _ := store.ListMigrations(ctx, "mro", 0)
	if len(migs) != 1 || migs[0].Key != "id:reset-1" {
		t.Errorf("audit = %+v", migs)
	}
}
