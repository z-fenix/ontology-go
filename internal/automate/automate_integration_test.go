//go:build integration

package automate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/action"
	_ "github.com/acme/ontology/internal/expr" // CEL validators for spec.Compile
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// Requires ONTO_TEST_DSN with migrations applied (make dev-up). Resets obj, edits and automate.

type staticOntology struct{ o *spec.CompiledOntology }

func (s staticOntology) Active(context.Context) (*spec.CompiledOntology, error)     { return s.o, nil }
func (s staticOntology) Get(context.Context, int64) (*spec.CompiledOntology, error) { return s.o, nil }

// recordingApplier stands in for action.Engine: it records each request and returns status.
type recordingApplier struct {
	mu     sync.Mutex
	calls  []action.ApplyRequest
	status string
}

func (r *recordingApplier) Apply(_ context.Context, req action.ApplyRequest) (*action.ApplyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, req)
	status := r.status
	if status == "" {
		status = action.StatusCommitted
	}
	return &action.ApplyResult{ActionRID: "ri.action.auto." + req.Parameters["aircraft"].(string), Status: status}, nil
}

func (r *recordingApplier) setStatus(status string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = status
}

func (r *recordingApplier) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

type fixture struct {
	ctx   context.Context
	pool  *pgxpool.Pool
	ont   *spec.CompiledOntology
	store *objstore.Store
	as    *Store
}

func setup(t *testing.T) *fixture {
	t.Helper()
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

	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if diags := append(ld, cd...); diags.HasErrors(false) {
		t.Fatalf("example ontology: %v", diags.Codes())
	}
	ont.Version = 1
	if ont.Automations == nil {
		ont.Automations = map[string]*spec.AutomationType{}
	}
	ont.Automations["groundedFollowUp"] = &spec.AutomationType{
		APIName: "groundedFollowUp",
		Enabled: true,
		Trigger: spec.AutomationTrigger{Event: &spec.AutomationEvent{
			ObjectType: "Aircraft", On: "MODIFY", Condition: `object.status == "GROUNDED"`}},
		Action: spec.AutomationAction{Type: "groundAircraft",
			Parameters: map[string]string{"aircraft": "{{pk}}", "reason": "follow-up for {{object.model}}"}},
	}
	ont.Automations["nightly"] = &spec.AutomationType{
		APIName: "nightly",
		Enabled: true,
		Trigger: spec.AutomationTrigger{Schedule: &spec.AutomationSchedule{Cron: "0 2 * * *"}},
		Action: spec.AutomationAction{Type: "groundAircraft",
			Parameters: map[string]string{"aircraft": "B-1234", "reason": "nightly at {{now}}"}},
	}

	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	reset := append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...)
	reset = append(reset,
		`TRUNCATE edits.side_effect_run, edits.outbox, edits.object_edit, edits.action_run`,
		`TRUNCATE automate.partition_cursor, automate.cursor, automate.schedule_tick, automate.run, automate.run_history, automate.dead_letter, automate.trigger_watch, automate.trigger_state`)
	for _, s := range reset {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	f := &fixture{ctx: ctx, pool: pool, ont: ont, store: objstore.New(pool), as: &Store{Pool: pool}}
	f.apply(t, objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-1234"},
		Changes: map[string]any{"model": "A320", "status": "ACTIVE", "baseAirport": "SIN"}})
	f.apply(t, objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
		Changes: map[string]any{"summary": "A-check", "status": "OPEN", "tailNumber": "B-1234", "priority": int64(3)}})
	return f
}

func (f *fixture) apply(t *testing.T, edits ...objstore.Edit) {
	t.Helper()
	if err := pgx.BeginFunc(f.ctx, f.pool, func(tx pgx.Tx) error {
		_, err := f.store.ApplyEdits(f.ctx, tx, f.ont, edits)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

var emitted atomic.Int64

// emit writes what PGCommitter writes for one committed edit: an action_run, an object_edit and
// an ObjectEdited outbox row whose payload carries the editId (store.PollOutbox joins on it).
func (f *fixture) emit(t *testing.T, objectType, pk, op string) int64 {
	t.Helper()
	rid := fmt.Sprintf("ri.action.test.%d", emitted.Add(1))
	var editID, outboxID int64
	err := pgx.BeginFunc(f.ctx, f.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(f.ctx, `INSERT INTO edits.action_run (action_rid, ontology, ontology_ver, action_type,
  actor_id, actor_kind, request_hash, parameters, status) VALUES ($1, 'mro', 1, 'test', 'alice', 'USER', 'h', '{}', 'COMMITTED')`,
			rid); err != nil {
			return err
		}
		if err := tx.QueryRow(f.ctx, `INSERT INTO edits.object_edit (action_rid, object_type, object_pk, op, changes)
VALUES ($1, $2, $3, $4, '{}') RETURNING edit_id`, rid, objectType, pk, op).Scan(&editID); err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{"actionRid": rid, "op": op, "editId": editID, "ontologyVersion": 1})
		return tx.QueryRow(f.ctx, `INSERT INTO edits.outbox (aggregate, aggregate_id, event_type, payload)
VALUES ($1, $2, 'ObjectEdited', $3) RETURNING id`, objectType, pk, payload).Scan(&outboxID)
	})
	if err != nil {
		t.Fatal(err)
	}
	return outboxID
}

func (f *fixture) setStatus(t *testing.T, status string) {
	t.Helper()
	o, err := f.store.Get(f.ctx, f.ont, objstore.ObjectRef{Type: "Aircraft", PK: "B-1234"})
	if err != nil {
		t.Fatal(err)
	}
	f.apply(t, objstore.Edit{Op: objstore.OpModify, Ref: o.Ref, ExpectedVersion: o.Version,
		Changes: map[string]any{"status": status}})
}

func (f *fixture) runs(t *testing.T) []RunOutcome {
	t.Helper()
	rows, err := f.pool.Query(f.ctx, `SELECT automation, trigger, COALESCE(action_rid, ''), status, COALESCE(error, '')
FROM automate.run ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []RunOutcome
	for rows.Next() {
		var r RunOutcome
		if err := rows.Scan(&r.Automation, &r.Trigger, &r.ActionRID, &r.Status, &r.Error); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestIntegrationPollerFollowsOutbox(t *testing.T) {
	f := setup(t)
	app := &recordingApplier{}
	p := &Poller{Store: f.as, Objects: f.store, Ontologies: staticOntology{f.ont}, Applier: app}

	// History before the first poll is skipped: the cursor starts at the outbox tail.
	f.setStatus(t, "GROUNDED")
	old := f.emit(t, "Aircraft", "B-1234", "MODIFY")
	if n, err := p.pollOnce(f.ctx, 100); err != nil || n != 0 || app.count() != 0 {
		t.Fatalf("first poll = %d, %v, calls %d; want 0 rows (history skipped)", n, err, app.count())
	}
	if cur, err := f.as.Cursor(f.ctx); err != nil || cur != old {
		t.Fatalf("cursor = %d, %v; want %d", cur, err, old)
	}

	// A watched MODIFY whose condition holds fires once; an unwatched type and a CREATE do not.
	f.emit(t, "Technician", "T-1", "MODIFY")
	f.emit(t, "Aircraft", "B-1234", "CREATE")
	hit := f.emit(t, "Aircraft", "B-1234", "MODIFY")
	n, err := p.pollOnce(f.ctx, 100)
	if err != nil || n != 2 {
		t.Fatalf("poll = %d, %v; want the 2 Aircraft rows", n, err)
	}
	if app.count() != 1 {
		t.Fatalf("calls = %d, want 1", app.count())
	}
	req := app.calls[0]
	if req.ActionType != "groundAircraft" || req.Actor.Kind != action.ActorService || req.Actor.ID != "automate:groundedFollowUp" ||
		req.Parameters["aircraft"] != "B-1234" || req.Parameters["reason"] != "follow-up for A320" {
		t.Errorf("request = %+v", req)
	}
	if cur, _ := f.as.Cursor(f.ctx); cur != hit {
		t.Errorf("cursor = %d, want %d", cur, hit)
	}

	// Polling again processes nothing new.
	if n, err := p.pollOnce(f.ctx, 100); err != nil || n != 0 || app.count() != 1 {
		t.Errorf("second poll = %d, %v, calls %d", n, err, app.count())
	}

	// Condition false: no call. A write-back still in flight is recorded as PENDING.
	f.setStatus(t, "ACTIVE")
	f.emit(t, "Aircraft", "B-1234", "MODIFY")
	if _, err := p.pollOnce(f.ctx, 100); err != nil || app.count() != 1 {
		t.Fatalf("condition false: calls = %d, %v", app.count(), err)
	}
	f.setStatus(t, "GROUNDED")
	app.setStatus(action.StatusWritebackPending)
	f.emit(t, "Aircraft", "B-1234", "MODIFY")
	if _, err := p.pollOnce(f.ctx, 100); err != nil || app.count() != 2 {
		t.Fatalf("pending: calls = %d, %v", app.count(), err)
	}

	runs := f.runs(t)
	if len(runs) != 2 || runs[0].Status != "COMMITTED" || runs[1].Status != "PENDING" ||
		runs[0].ActionRID != "ri.action.auto.B-1234" || runs[0].Trigger != "event:Aircraft:B-1234:MODIFY" {
		t.Errorf("runs = %+v", runs)
	}
}

func TestIntegrationScheduleRunsOncePerTick(t *testing.T) {
	f := setup(t)
	app := &recordingApplier{}
	at := f.ont.Automations["nightly"]
	when := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)

	// Two scheduler instances fire the same tick concurrently, twice each: one run in total.
	a := &Scheduler{Store: f.as, Ontologies: staticOntology{f.ont}, Applier: app}
	b := &Scheduler{Store: f.as, Ontologies: staticOntology{f.ont}, Applier: app}
	var wg sync.WaitGroup
	for _, s := range []*Scheduler{a, b, a, b} {
		wg.Add(1)
		go func(s *Scheduler) {
			defer wg.Done()
			s.fire(f.ctx, f.ont, at, when)
		}(s)
	}
	wg.Wait()
	if app.count() != 1 {
		t.Fatalf("calls = %d, want exactly 1", app.count())
	}
	if got := app.calls[0].Parameters["reason"]; got != "nightly at 2026-12-08T02:00:00Z" {
		t.Errorf("reason = %v", got)
	}

	// The next day's tick is a different key and runs.
	a.fire(f.ctx, f.ont, at, when.Add(24*time.Hour))
	if app.count() != 2 {
		t.Errorf("next tick: calls = %d, want 2", app.count())
	}
	var ticks int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM automate.schedule_tick WHERE automation = 'nightly'`).Scan(&ticks); err != nil || ticks != 2 {
		t.Errorf("schedule_tick rows = %d, %v; want 2", ticks, err)
	}
	runs := f.runs(t)
	if len(runs) != 2 || runs[0].Trigger != "schedule:2026-12-08T02:00:00Z" || runs[0].Status != "COMMITTED" {
		t.Errorf("runs = %+v", runs)
	}
}
