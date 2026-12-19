//go:build integration

package authz

import (
	"context"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

type memFGA struct {
	mu     sync.Mutex
	tuples map[Tuple]bool
}

func (m *memFGA) WriteTuples(_ context.Context, w, d []Tuple) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range d {
		delete(m.tuples, t)
	}
	for _, t := range w {
		m.tuples[t] = true
	}
	return nil
}

func (m *memFGA) list() []Tuple {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Tuple
	for t := range m.tuples {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Object+out[i].User < out[j].Object+out[j].User })
	return out
}

func TestFGASyncIntegration(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatal(d.Codes())
	}
	ddl, _ := objstore.GenerateDDL(ont)
	for _, s := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`, `DELETE FROM authz.derived_tuple`, `DELETE FROM authz.sync_cursor`,
		`TRUNCATE edits.side_effect_run, edits.outbox, edits.object_edit, edits.action_run`}, ddl...) {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	store := objstore.New(pool)
	fga := &memFGA{tuples: map[Tuple]bool{{"user:admin", "manager", "base:SIN"}: true}} // managed elsewhere
	s := &FGASync{DB: pool, Store: store, Writer: fga}
	apply := func(edits ...objstore.Edit) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { _, err := store.ApplyEdits(ctx, tx, ont, edits); return err }); err != nil {
			t.Fatal(err)
		}
	}
	wo := objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}
	apply(objstore.Edit{Op: objstore.OpCreate, Ref: wo, Changes: map[string]any{"summary": "s", "status": "OPEN", "tailNumber": "B-1", "technicianId": "T-1"}})
	if w, d, err := s.FullSync(ctx, ont, "WorkOrder", 10); err != nil || w != 2 || d != 0 {
		t.Fatalf("full sync = %d/%d %v", w, d, err)
	}

	// Reassign through the outbox path.
	apply(objstore.Edit{Op: objstore.OpModify, Ref: wo, Changes: map[string]any{"technicianId": "T-2"}})
	if _, err := pool.Exec(ctx, `INSERT INTO edits.action_run (action_rid, ontology, ontology_ver, action_type, actor_id, actor_kind, request_hash, parameters, status)
VALUES ('r1','mro',1,'assign','alice','USER','h','{}','COMMITTED')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO edits.outbox (aggregate, aggregate_id, event_type, payload) VALUES ('WorkOrder','WO-1','ObjectEdited','{}')`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ProcessOutbox(ctx, ont, "fga", 100); err != nil || n != 1 {
		t.Fatalf("outbox = %d %v", n, err)
	}
	want := []Tuple{{"user:admin", "manager", "base:SIN"}, {"aircraft:B-1", "aircraft", "work_order:WO-1"}, {"user:T-2", "assignee", "work_order:WO-1"}}
	sort.Slice(want, func(i, j int) bool { return want[i].Object+want[i].User < want[j].Object+want[j].User })
	if got := fga.list(); len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("tuples after reassign = %v", got)
	}
	if n, _ := s.ProcessOutbox(ctx, ont, "fga", 100); n != 0 {
		t.Errorf("cursor not advanced: %d", n)
	}

	// Deleting the object removes its derived tuples but keeps unrelated ones.
	apply(objstore.Edit{Op: objstore.OpDelete, Ref: wo})
	if _, d, err := s.FullSync(ctx, ont, "WorkOrder", 10); err != nil || d != 2 {
		t.Fatalf("after delete: deletes=%d err=%v", d, err)
	}
	if got := fga.list(); len(got) != 1 || got[0].Object != "base:SIN" {
		t.Errorf("remaining tuples = %v", got)
	}
}

// Each organization has its own tuples and its own position in the changes, with a login that row-level security
// applies to, and a change that is numbered before others but committed after them is not skipped.
func TestIntegrationFGASyncServesEveryOrganization(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatal(d.Codes())
	}
	ddl, _ := objstore.GenerateDDL(ont)
	for _, s := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`, `DELETE FROM authz.derived_tuple`, `DELETE FROM authz.sync_cursor`,
		`TRUNCATE edits.side_effect_run, edits.outbox, edits.object_edit, edits.action_run`}, ddl...) {
		if _, err := admin.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	pool := tenanttest.ServicePool(t, admin, "onto_authz_test", "obj", "edits", "authz", "obj_history")
	store := objstore.New(pool)
	fga := &memFGA{tuples: map[Tuple]bool{}}
	s := &FGASync{DB: pool, Store: store, Writer: fga}
	change := func(org string, tx pgx.Tx, op objstore.EditOp, pk, technician string) {
		t.Helper()
		ctx := tenant.WithOrg(ctx, org)
		if _, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{{Op: op, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: pk},
			Changes: map[string]any{"summary": "s", "status": "OPEN", "tailNumber": "B-1", "technicianId": technician}}}); err != nil {
			t.Fatal(err)
		}
		if err := objstore.EmitObjectEdited(ctx, tx, "WorkOrder", pk, objstore.ObjectEditedPayload{Ontology: ont.APIName, Source: "ACTION", Op: op}); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(org string, op objstore.EditOp, pk, technician string) {
		t.Helper()
		if err := tenant.WithTx(tenant.WithOrg(ctx, org), pool, func(tx pgx.Tx) error { change(org, tx, op, pk, technician); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	process := func(org string, want int) {
		t.Helper()
		if n, err := s.ProcessOutbox(tenant.WithOrg(ctx, org), ont, "fga:mro", 100); err != nil || n != want {
			t.Fatalf("%s: read %d changes, %v, want %d", org, n, err, want)
		}
	}
	assigned := func() string {
		var out []string
		for _, tu := range fga.list() {
			if tu.Relation == "assignee" {
				out = append(out, tu.Object+"="+tu.User)
			}
		}
		return strings.Join(out, " ")
	}

	commit("default", objstore.OpCreate, "WO-1", "T-1")
	commit("org_a", objstore.OpCreate, "WO-1", "T-2")
	process("default", 1)
	process("org_a", 1)
	inA := tenant.WithOrg(ctx, "org_a")
	want := ObjectName(ctx, "work_order", "WO-1") + "=user:T-1 " + ObjectName(inA, "work_order", "WO-1") + "=user:T-2"
	if got := assigned(); got != want {
		t.Fatalf("tuples = %s, want %s", got, want)
	}
	process("default", 0)
	process("org_a", 0)
	if w, d, err := s.FullSync(inA, ont, "WorkOrder", 10); err != nil || w+d != 0 {
		t.Errorf("full sync of an organization in step: %d writes, %d deletes, %v", w, d, err)
	}

	late, err := pool.Begin(inA)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = late.Rollback(ctx) }()
	if err := tenant.ApplyTx(inA, late); err != nil {
		t.Fatal(err)
	}
	change("org_a", late, objstore.OpModify, "WO-1", "T-3")
	commit("org_a", objstore.OpCreate, "WO-2", "T-4")
	process("org_a", 0)
	if err := late.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	process("org_a", 2)
	want = ObjectName(ctx, "work_order", "WO-1") + "=user:T-1 " + ObjectName(inA, "work_order", "WO-1") + "=user:T-3 " + ObjectName(inA, "work_order", "WO-2") + "=user:T-4"
	if got := assigned(); got != want {
		t.Errorf("after a change that was committed late: %s, want %s", got, want)
	}
}

// stoppingFGA stops the replica that writes to it, as if its process had been killed, right after OpenFGA has
// applied the change.
type stoppingFGA struct {
	*memFGA
	stop func()
}

func (f *stoppingFGA) WriteTuples(ctx context.Context, w, d []Tuple) error {
	if err := f.memFGA.WriteTuples(ctx, w, d); err != nil || f.stop == nil {
		return err
	}
	f.stop()
	runtime.Goexit()
	return nil
}

type syncFixture struct {
	ont   *spec.CompiledOntology
	pool  *pgxpool.Pool
	store *objstore.Store
}

func newSyncFixture(t *testing.T) *syncFixture {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatal(d.Codes())
	}
	ddl, _ := objstore.GenerateDDL(ont)
	for _, s := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`, `DELETE FROM authz.derived_tuple`, `DELETE FROM authz.sync_cursor`,
		`TRUNCATE edits.side_effect_run, edits.outbox, edits.object_edit, edits.action_run, ops.work_lease`}, ddl...) {
		if _, err := pool.Exec(t.Context(), s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	return &syncFixture{ont: ont, pool: pool, store: objstore.New(pool)}
}

// change edits a work order and announces it, as an action does.
func (f *syncFixture) change(t *testing.T, op objstore.EditOp, pk string, changes map[string]any) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		if _, err := f.store.ApplyEdits(ctx, tx, f.ont, []objstore.Edit{{Op: op, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: pk}, Changes: changes}}); err != nil {
			return err
		}
		return objstore.EmitObjectEdited(ctx, tx, "WorkOrder", pk, objstore.ObjectEditedPayload{Ontology: f.ont.APIName, Source: objstore.OutboxSourceAction, Op: op})
	}); err != nil {
		t.Fatal(err)
	}
}

func assignees(fga *memFGA) []string {
	var out []string
	for _, tu := range fga.list() {
		if tu.Relation == "assignee" {
			out = append(out, tu.User+" "+tu.Object)
		}
	}
	slices.Sort(out)
	return out
}

// A replica is killed after OpenFGA has its change and before that is recorded. Then the object changes again: the
// next replica has to take back what the first one granted, and to grant again what it took.
func TestIntegrationInterruptedTupleChangesAreSettled(t *testing.T) {
	for _, next := range []struct {
		name, technician string
		want             []string
	}{
		{"to somebody else", "T-3", []string{"user:T-3 work_order:WO-1"}},
		{"back to the first", "T-1", []string{"user:T-1 work_order:WO-1"}},
	} {
		t.Run(next.name, func(t *testing.T) {
			f := newSyncFixture(t)
			fga := &stoppingFGA{memFGA: &memFGA{tuples: map[Tuple]bool{}}}
			s := &FGASync{DB: f.pool, Store: f.store, Writer: fga}
			f.change(t, objstore.OpCreate, "WO-1", map[string]any{"summary": "s", "status": "OPEN", "tailNumber": "B-1", "technicianId": "T-1"})
			if _, err := s.ProcessOutbox(t.Context(), f.ont, "fga:mro", 0); err != nil {
				t.Fatal(err)
			}

			f.change(t, objstore.OpModify, "WO-1", map[string]any{"technicianId": "T-2"})
			ctx, kill := context.WithCancel(t.Context())
			fga.stop = kill
			var killed sync.WaitGroup
			killed.Go(func() { _, _ = s.ProcessOutbox(ctx, f.ont, "fga:mro", 0) })
			killed.Wait()
			if got := assignees(fga.memFGA); !slices.Equal(got, []string{"user:T-2 work_order:WO-1"}) {
				t.Fatalf("the killed replica left %v", got)
			}

			fga.stop = nil
			f.change(t, objstore.OpModify, "WO-1", map[string]any{"technicianId": next.technician})
			ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			go (&FGASync{DB: f.pool, Store: f.store, Writer: fga}).Run(ctx, 20*time.Millisecond, time.Hour,
				func(context.Context) (*spec.CompiledOntology, error) { return f.ont, nil })
			for !slices.Equal(assignees(fga.memFGA), next.want) {
				if ctx.Err() != nil {
					t.Fatalf("tuples = %v, want %v", assignees(fga.memFGA), next.want)
				}
				time.Sleep(20 * time.Millisecond)
			}
			var open int
			for open = -1; open != 0 && ctx.Err() == nil; time.Sleep(20 * time.Millisecond) {
				if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM authz.derived_tuple WHERE NOT confirmed`).Scan(&open); err != nil {
					t.Fatal(err)
				}
			}
			if open != 0 {
				t.Errorf("%d tuples are still in doubt", open)
			}
		})
	}
}

// A replica that takes over goes on where the last one stopped instead of comparing every object first.
func TestIntegrationTakingOverDoesNotCompareEverythingAgain(t *testing.T) {
	f := newSyncFixture(t)
	fga := &memFGA{tuples: map[Tuple]bool{}}
	f.change(t, objstore.OpCreate, "WO-1", map[string]any{"summary": "s", "status": "OPEN", "tailNumber": "B-1", "technicianId": "T-1"})
	until := func(done func() bool) {
		t.Helper()
		ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
		defer stop()
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			(&FGASync{DB: f.pool, Store: f.store, Writer: fga}).Run(ctx, 20*time.Millisecond, time.Hour,
				func(context.Context) (*spec.CompiledOntology, error) { return f.ont, nil })
		}()
		for !done() {
			if ctx.Err() != nil {
				t.Fatalf("tuples = %v", fga.list())
			}
			time.Sleep(20 * time.Millisecond)
		}
		stop()
		<-finished
	}
	until(func() bool {
		var recorded bool
		_ = f.pool.QueryRow(t.Context(), `SELECT last_full_at IS NOT NULL AND last_id > 0 FROM authz.sync_cursor WHERE name = 'fga:mro'`).Scan(&recorded)
		return recorded
	})

	// Only a full comparison would find this one: nothing announces it.
	if _, err := f.pool.Exec(t.Context(), `UPDATE `+f.ont.ObjectTypes["WorkOrder"].TableName+` SET technician_id = 'T-9' WHERE "_pk" = 'WO-1'`); err != nil {
		t.Fatal(err)
	}
	f.change(t, objstore.OpCreate, "WO-2", map[string]any{"summary": "s", "status": "OPEN", "tailNumber": "B-1", "technicianId": "T-2"})
	until(func() bool { return slices.Contains(assignees(fga), "user:T-2 work_order:WO-2") })
	if got := assignees(fga); !slices.Contains(got, "user:T-1 work_order:WO-1") {
		t.Errorf("everything was compared again: %v", got)
	}
}

// The object's name in OpenFGA changes with the type's fgaType, while user and relation stay.
func TestIntegrationChangedObjectNamesReplaceTheTuples(t *testing.T) {
	f := newSyncFixture(t)
	fga := &memFGA{tuples: map[Tuple]bool{}}
	s := &FGASync{DB: f.pool, Store: f.store, Writer: fga}
	f.change(t, objstore.OpCreate, "WO-1", map[string]any{"summary": "s", "status": "OPEN", "tailNumber": "B-1", "technicianId": "T-1"})
	if _, _, err := s.FullSync(t.Context(), f.ont, "WorkOrder", 0); err != nil {
		t.Fatal(err)
	}
	f.ont.ObjectTypes["WorkOrder"].Authz.FGAType = "job"
	if w, d, err := s.FullSync(t.Context(), f.ont, "WorkOrder", 0); err != nil || w != 2 || d != 2 {
		t.Fatalf("renamed = %d/%d %v", w, d, err)
	}
	if got := assignees(fga); !slices.Equal(got, []string{"user:T-1 job:WO-1"}) {
		t.Errorf("tuples = %v", got)
	}
	if w, d, err := s.FullSync(t.Context(), f.ont, "WorkOrder", 0); err != nil || w+d != 0 {
		t.Errorf("again = %d/%d %v", w, d, err)
	}
}
