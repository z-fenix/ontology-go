//go:build integration

package action

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

// scopedOntologies serves an ontology only to the organization that owns it.
type scopedOntologies map[tenant.Scope]*spec.CompiledOntology

func (s scopedOntologies) Active(ctx context.Context) (*spec.CompiledOntology, error) {
	sc := tenant.Scope{Org: tenant.OrgFrom(ctx), Ontology: omsclient.OntologyFromContext(ctx)}
	if ont := s[sc]; ont != nil {
		return ont, nil
	}
	return nil, fmt.Errorf("organization %q has no ontology %q", sc.Org, sc.Ontology)
}

func (s scopedOntologies) Get(ctx context.Context, _ int64) (*spec.CompiledOntology, error) {
	return s.Active(ctx)
}

// claimCountingStore counts how often a worker got hold of a job.
type claimCountingStore struct {
	ActionJobStore
	mu     *sync.Mutex
	claims map[string]int
}

func (s claimCountingStore) ClaimJob(ctx context.Context, ontology, jobID string, lease time.Duration) (*actionJobStored, error) {
	st, err := s.ActionJobStore.ClaimJob(ctx, ontology, jobID, lease)
	if st != nil {
		s.mu.Lock()
		s.claims[jobID]++
		s.mu.Unlock()
	}
	return st, err
}

// dyingStore is that of a service that is killed after it has recorded progress a number of times: nothing it writes
// about the job later arrives.
type dyingStore struct {
	ActionJobStore
	recorded *atomic.Int32 // how often progress is still recorded
}

var errKilled = errors.New("the service was killed")

func (s dyingStore) UpdateProgress(ctx context.Context, c jobClaim, processed, succeeded, failed int, rids []string, errorsCSV string) (bool, error) {
	if s.recorded.Add(-1) < 0 {
		panic(errKilled)
	}
	return s.ActionJobStore.UpdateProgress(ctx, c, processed, succeeded, failed, rids, errorsCSV)
}

func (s dyingStore) FinishJob(context.Context, jobClaim, string, int, int, int, []string, string, string, string) error {
	panic(errKilled)
}

type actionJobRecovery struct {
	ctx    context.Context
	admin  *pgxpool.Pool
	store  *PGActionJobStore
	engine *Engine
	scopes []tenant.Scope
}

// newActionJobRecovery sets up an ontology of the default organization and one of another organization, for a service
// login that row-level security applies to.
func newActionJobRecovery(t *testing.T) *actionJobRecovery {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	t.Cleanup(admin.Close)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}

	const role, otherOrg = "onto_action_job_recovery_it", "org_job_recovery"
	f := &actionJobRecovery{ctx: ctx, admin: admin, scopes: []tenant.Scope{
		{Org: tenant.DefaultOrgID, Ontology: "job_recovery_default"},
		{Org: otherOrg, Ontology: "job_recovery_other"},
	}}
	ontologies := scopedOntologies{}
	cleanup := func() {
		for _, sc := range f.scopes {
			exec(`DELETE FROM edits.action_job WHERE ontology = $1`, sc.Ontology)
			exec(`DELETE FROM edits.object_edit WHERE ontology = $1`, sc.Ontology)
			exec(`DELETE FROM edits.outbox WHERE ontology = $1`, sc.Ontology)
			exec(`DELETE FROM obj_history.object_snapshot WHERE ontology = $1`, sc.Ontology)
			exec(`DELETE FROM edits.action_run WHERE ontology = $1`, sc.Ontology)
			for _, ot := range ontologies[sc].ObjectTypes {
				exec(`DROP TABLE IF EXISTS ` + ot.TableName + ` CASCADE`)
			}
		}
		exec(`DELETE FROM iam.organization WHERE id = $1`, otherOrg)
	}
	for _, sc := range f.scopes {
		ontologies[sc] = compileTicketOntology(t, sc.Ontology)
	}
	cleanup()
	t.Cleanup(cleanup)
	exec(`INSERT INTO iam.organization (id, name, display_name) VALUES ('default', 'default', 'Default') ON CONFLICT DO NOTHING`)
	exec(`INSERT INTO iam.organization (id, name, display_name) VALUES ($1, $1, 'Job recovery')`, otherOrg)
	for _, sc := range f.scopes {
		stmts, err := objstore.GenerateDDL(ontologies[sc])
		if err != nil {
			t.Fatal(err)
		}
		for _, stmt := range stmts {
			exec(stmt)
		}
	}

	pool := tenanttest.ServicePool(t, admin, role, "obj", "edits", "oms", "obj_history", "iam")
	exec(`GRANT onto_tenant_rls TO ` + role)
	objects := objstore.New(pool)
	f.store = &PGActionJobStore{Pool: pool}
	f.engine = &Engine{Ontologies: ontologies, Objects: objects, Authz: authz.AllowAll{}, Committer: NewPGCommitter(pool, objects)}
	return f
}

func compileTicketOntology(t *testing.T, name string) *spec.CompiledOntology {
	t.Helper()
	files, diags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: " + name + "\n  displayName: Job recovery\n")},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Ticket
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      status: { type: string, required: true }
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: openTicket
    parameters:
      ticketId: { type: string, required: true }
    rules:
      - createObject:
          objectType: Ticket
          primaryKey: "{{ticketId}}"
          set: { id: "{{ticketId}}", status: OPEN }
  - apiName: closeTicket
    parameters:
      ticket: { type: objectRef<Ticket>, required: true }
    rules:
      - modifyObject:
          object: "{{ticket}}"
          set: { status: CLOSED }
`)},
	}, "mem")
	if diags.HasErrors(false) {
		t.Fatalf("load ontology: %v", diags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile ontology: %v", diags)
	}
	ont.Version = 1
	return ont
}

// queueJob stores a job of the scope that opens one ticket per id. Nothing triggers it, as after a restart.
func (f *actionJobRecovery) queueJob(t *testing.T, sc tenant.Scope, mode string, ticketIDs ...string) string {
	t.Helper()
	return f.queue(t, sc, ActionJob{ActionType: "openTicket", Mode: mode}, "ticketId", ticketIDs...)
}

// openTickets opens tickets that a job can then close. Closing one twice succeeds, so a repeated run shows.
func (f *actionJobRecovery) openTickets(t *testing.T, sc tenant.Scope, ids ...string) {
	t.Helper()
	ctx := omsclient.WithOntology(tenant.WithOrg(f.ctx, sc.Org), sc.Ontology)
	for _, id := range ids {
		if _, err := f.engine.Apply(ctx, ApplyRequest{ActionType: "openTicket", Parameters: map[string]any{"ticketId": id},
			Actor: Actor{ID: "alice", OrgID: sc.Org, Kind: ActorUser}, Mode: ModeApply}); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *actionJobRecovery) queue(t *testing.T, sc tenant.Scope, job ActionJob, param string, values ...string) string {
	t.Helper()
	actor := Actor{ID: "alice", OrgID: sc.Org, Kind: ActorUser}
	var items []map[string]any
	for _, v := range values {
		items = append(items, map[string]any{param: v})
	}
	job.Ontology, job.ActorID, job.TotalItems = sc.Ontology, actor.ID, len(items)
	created, err := f.store.CreateJob(tenant.WithOrg(f.ctx, sc.Org), actionJobStored{Job: job, Actor: actor, Payload: actionJobPayload{Items: items}})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	return created.ID
}

// kill runs the job in a service that is killed after recording progress the given number of times, and lets the lease
// of the service run out.
func (f *actionJobRecovery) kill(t *testing.T, sc tenant.Scope, id string, recorded int32) {
	t.Helper()
	left := &atomic.Int32{}
	left.Store(recorded)
	func() {
		defer func() {
			if r := recover(); r != errKilled {
				t.Fatalf("the service ended with %v, want it killed", r)
			}
		}()
		w := NewActionJobWorker(f.engine, dyingStore{ActionJobStore: f.store, recorded: left})
		if err := w.ProcessJob(tenant.WithOrg(f.ctx, sc.Org), sc.Ontology, id); err != nil {
			t.Fatal(err)
		}
	}()
	if job := f.job(t, sc, id); job.Status != ActionJobStatusRunning {
		t.Fatalf("after the kill the job is %s, want RUNNING", job.Status)
	}
	f.expire(t, id)
}

func (f *actionJobRecovery) expire(t *testing.T, id string) {
	t.Helper()
	if _, err := f.admin.Exec(f.ctx, `UPDATE edits.action_job SET lease_until = now() - interval '1 second' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

// process runs the job in a new worker and returns how it ended.
func (f *actionJobRecovery) process(t *testing.T, sc tenant.Scope, id string) ActionJob {
	t.Helper()
	if err := NewActionJobWorker(f.engine, f.store).ProcessJob(tenant.WithOrg(f.ctx, sc.Org), sc.Ontology, id); err != nil {
		t.Fatal(err)
	}
	return f.job(t, sc, id)
}

func (f *actionJobRecovery) job(t *testing.T, sc tenant.Scope, id string) ActionJob {
	t.Helper()
	st, err := f.store.GetJob(tenant.WithOrg(f.ctx, sc.Org), sc.Ontology, id)
	if err != nil || st == nil {
		t.Fatalf("GetJob(%s) = %v, %v", id, st, err)
	}
	return st.Job
}

// runWorker starts a worker with store and ends it with the test.
func (f *actionJobRecovery) runWorker(t *testing.T, store ActionJobStore) {
	t.Helper()
	f.run(t, NewActionJobWorker(f.engine, store))
}

func (f *actionJobRecovery) run(t *testing.T, w *ActionJobWorker) {
	t.Helper()
	w.Interval = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

// awaitSuccess waits until the job has succeeded, and fails the test if it ends otherwise or not in time.
func (f *actionJobRecovery) awaitSuccess(t *testing.T, sc tenant.Scope, id string) ActionJob {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		job := f.job(t, sc, id)
		switch {
		case job.Status == ActionJobStatusSucceeded:
			return job
		case job.Status != ActionJobStatusQueued && job.Status != ActionJobStatusRunning, time.Now().After(deadline):
			t.Fatalf("job of organization %s is %s after the restart (%s), want SUCCEEDED", sc.Org, job.Status, job.ErrorSummary)
		}
	}
}

// closings counts the committed runs that closed a ticket of the scope.
func (f *actionJobRecovery) closings(t *testing.T, sc tenant.Scope) (n int) {
	t.Helper()
	if err := f.admin.QueryRow(f.ctx, `
SELECT count(*) FROM edits.action_run WHERE ontology = $1 AND org_id = $2 AND action_type = 'closeTicket' AND status = 'COMMITTED'`,
		sc.Ontology, sc.Org).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// runsOf counts the committed runs of the scope's ontology that carry the scope's organization, and all of them.
func (f *actionJobRecovery) runsOf(t *testing.T, sc tenant.Scope) (own, all int) {
	t.Helper()
	if err := f.admin.QueryRow(f.ctx, `
SELECT count(*) FILTER (WHERE org_id = $2), count(*) FROM edits.action_run WHERE ontology = $1 AND status = 'COMMITTED'`,
		sc.Ontology, sc.Org).Scan(&own, &all); err != nil {
		t.Fatal(err)
	}
	return own, all
}

func TestIntegrationQueuedActionJobsResumeAfterRestartInEveryOrganization(t *testing.T) {
	f := newActionJobRecovery(t)
	for _, sc := range f.scopes {
		t.Run(sc.Org, func(t *testing.T) {
			id := f.queueJob(t, sc, ActionJobModeChunked, "T-1", "T-2")
			f.runWorker(t, f.store)
			if job := f.awaitSuccess(t, sc, id); job.SucceededItems != 2 || job.OrgID != sc.Org {
				t.Fatalf("job = %+v, want 2 succeeded items in organization %s", job, sc.Org)
			}
			if own, all := f.runsOf(t, sc); own != 2 || all != 2 {
				t.Fatalf("%d of %d runs belong to organization %s, want 2 of 2", own, all, sc.Org)
			}
		})
	}
}

func TestIntegrationReplicasRunEachQueuedActionJobOnce(t *testing.T) {
	f := newActionJobRecovery(t)
	const jobsPerScope = 12 // more than a worker lists at once
	jobs := map[string]tenant.Scope{}
	for _, sc := range f.scopes {
		for i := range jobsPerScope {
			jobs[f.queueJob(t, sc, ActionJobModeAtomic, fmt.Sprintf("T-%d", i))] = sc
		}
	}
	counting := claimCountingStore{ActionJobStore: f.store, mu: &sync.Mutex{}, claims: map[string]int{}}
	for range 3 {
		f.runWorker(t, counting)
	}
	for id, sc := range jobs {
		f.awaitSuccess(t, sc, id)
	}
	counting.mu.Lock()
	defer counting.mu.Unlock()
	for id, sc := range jobs {
		if n := counting.claims[id]; n != 1 {
			t.Errorf("job %s of organization %s was run %d times, want once", id, sc.Org, n)
		}
	}
	for _, sc := range f.scopes {
		if own, all := f.runsOf(t, sc); own != jobsPerScope || all != jobsPerScope {
			t.Errorf("%d of %d runs belong to organization %s, want %d of %d", own, all, sc.Org, jobsPerScope, jobsPerScope)
		}
	}
}

func TestIntegrationInterruptedActionJobsResumeWithoutRepeatingItems(t *testing.T) {
	f := newActionJobRecovery(t)
	for _, sc := range f.scopes {
		for _, mode := range []string{ActionJobModeChunked, ActionJobModeAtomic} {
			t.Run(sc.Org+"/"+mode, func(t *testing.T) {
				a, b := mode+"-A", mode+"-B"
				f.openTickets(t, sc, a, b)
				before := f.closings(t, sc)
				id := f.queue(t, sc, ActionJob{ActionType: "closeTicket", Mode: mode}, "ticket", a, b)
				f.kill(t, sc, id, 0) // everything is applied, and nothing recorded
				if n := f.closings(t, sc) - before; n != 2 {
					t.Fatalf("%d tickets closed before the kill, want 2", n)
				}
				f.runWorker(t, f.store)
				job := f.awaitSuccess(t, sc, id)
				if job.ProcessedItems != 2 || job.SucceededItems != 2 || len(job.ActionRIDs) != 2 {
					t.Errorf("job = %+v, want 2 succeeded items and their runs", job)
				}
				if n := f.closings(t, sc) - before; n != 2 {
					t.Errorf("tickets were closed %d times, want 2", n)
				}
			})
		}
	}
}

func TestIntegrationInterruptedActionJobKeepsRecordedProgress(t *testing.T) {
	f := newActionJobRecovery(t)
	sc := f.scopes[1]
	f.openTickets(t, sc, "A", "B", "C")
	id := f.queue(t, sc, ActionJob{ActionType: "closeTicket", ChunkSize: 2}, "ticket", "absent, \"quoted\"", "A", "B", "C")
	f.kill(t, sc, id, 1) // the first chunk is recorded, the second one applied only
	if job := f.job(t, sc, id); job.ProcessedItems != 2 || job.FailedItems != 1 {
		t.Fatalf("job = %+v, want the first chunk recorded", job)
	}
	job := f.process(t, sc, id)
	if job.Status != ActionJobStatusPartialFailed || job.ProcessedItems != 4 || job.SucceededItems != 3 || job.FailedItems != 1 || len(job.ActionRIDs) != 3 {
		t.Errorf("job = %+v, want 3 of 4 items succeeded", job)
	}
	if !strings.HasPrefix(job.ErrorSummary, "item 0: ") {
		t.Errorf("summary = %q, want the error of the first item", job.ErrorSummary)
	}
	st, err := f.store.GetJob(tenant.WithOrg(f.ctx, sc.Org), sc.Ontology, id)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := parseActionJobErrorsCSV(st.ErrorsCSV); err != nil || len(rows) != 1 || rows[0].Code != "OBJECT_NOT_FOUND" {
		t.Errorf("errors.csv = %q (%v), want the one failed item", st.ErrorsCSV, err)
	}
	if n := f.closings(t, sc); n != 3 {
		t.Errorf("tickets were closed %d times, want 3", n)
	}
}

func TestIntegrationCancelledInterruptedActionJobAppliesNothingMore(t *testing.T) {
	f := newActionJobRecovery(t)
	sc := f.scopes[1]
	f.openTickets(t, sc, "A", "B", "C")
	cancel := func(id string) {
		t.Helper()
		if _, err := f.store.RequestCancel(tenant.WithOrg(f.ctx, sc.Org), sc.Ontology, id); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(id string) {
		t.Helper()
		if st, err := f.store.ClaimJob(tenant.WithOrg(f.ctx, sc.Org), sc.Ontology, id, time.Minute); err != nil || st == nil {
			t.Fatalf("ClaimJob = %v, %v", st, err)
		}
		f.expire(t, id)
	}

	chunked := f.queue(t, sc, ActionJob{ActionType: "closeTicket", ChunkSize: 1}, "ticket", "A", "B", "C")
	f.kill(t, sc, chunked, 1) // A is recorded, B applied only
	cancel(chunked)
	if job := f.process(t, sc, chunked); job.Status != ActionJobStatusCancelled || job.ProcessedItems != 2 || job.SucceededItems != 2 {
		t.Errorf("chunked job = %+v, want it cancelled after 2 items", job)
	}
	if n := f.closings(t, sc); n != 2 {
		t.Errorf("tickets were closed %d times, want 2", n)
	}

	untouched := f.queue(t, sc, ActionJob{ActionType: "closeTicket", Mode: ActionJobModeAtomic}, "ticket", "A", "B")
	claim(untouched) // the service dies before it applies anything
	cancel(untouched)
	if job := f.process(t, sc, untouched); job.Status != ActionJobStatusCancelled || job.ProcessedItems != 0 {
		t.Errorf("atomic job without a commit = %+v, want it cancelled", job)
	}

	committed := f.queue(t, sc, ActionJob{ActionType: "closeTicket", Mode: ActionJobModeAtomic}, "ticket", "A", "B")
	f.kill(t, sc, committed, 0)
	cancel(committed)
	if job := f.process(t, sc, committed); job.Status != ActionJobStatusSucceeded || job.SucceededItems != 2 {
		t.Errorf("atomic job that was committed = %+v, want it succeeded", job)
	}
	if n := f.closings(t, sc); n != 4 {
		t.Errorf("tickets were closed %d times, want 4", n)
	}
}

func TestIntegrationActionJobThatKeepsStoppingTheServiceIsGivenUp(t *testing.T) {
	f := newActionJobRecovery(t)
	sc := f.scopes[1]
	f.openTickets(t, sc, "A", "B")
	id := f.queue(t, sc, ActionJob{ActionType: "closeTicket", ChunkSize: 1}, "ticket", "A", "B")
	f.kill(t, sc, id, 1) // A is recorded, B applied only
	for range maxActionJobAttempts {
		if _, err := f.store.ClaimJob(tenant.WithOrg(f.ctx, sc.Org), sc.Ontology, id, time.Minute); err != nil {
			t.Fatal(err)
		}
		f.expire(t, id)
	}
	if job := f.process(t, sc, id); job.Status != ActionJobStatusSucceeded || job.ProcessedItems != 2 {
		t.Errorf("job whose items are all applied = %+v, want it succeeded", job)
	}

	id = f.queue(t, sc, ActionJob{ActionType: "closeTicket", Mode: ActionJobModeAtomic}, "ticket", "A", "B")
	for range maxActionJobAttempts {
		if st, err := f.store.ClaimJob(tenant.WithOrg(f.ctx, sc.Org), sc.Ontology, id, time.Minute); err != nil || st == nil {
			t.Fatalf("ClaimJob = %v, %v", st, err)
		}
		f.expire(t, id)
	}
	if job := f.process(t, sc, id); job.Status != ActionJobStatusFailed || !strings.Contains(job.ErrorSummary, "2 of 2 items were not processed") {
		t.Errorf("job = %+v, want it given up", job)
	}
	if n := f.closings(t, sc); n != 2 {
		t.Errorf("tickets were closed %d times, want 2", n)
	}
}

// slowOntologies makes every item of a job take a while.
type slowOntologies struct {
	OntologySource
	delay time.Duration
}

func (s slowOntologies) Get(ctx context.Context, version int64) (*spec.CompiledOntology, error) {
	time.Sleep(s.delay)
	return s.OntologySource.Get(ctx, version)
}

func TestIntegrationRunningActionJobIsNotTakenOver(t *testing.T) {
	f := newActionJobRecovery(t)
	sc := f.scopes[1]
	f.engine.Ontologies = slowOntologies{f.engine.Ontologies, 200 * time.Millisecond}
	id := f.queueJob(t, sc, ActionJobModeChunked, "A", "B", "C", "D", "E")
	counting := claimCountingStore{ActionJobStore: f.store, mu: &sync.Mutex{}, claims: map[string]int{}}
	for range 2 {
		w := NewActionJobWorker(f.engine, counting)
		w.Lease = 300 * time.Millisecond // much shorter than the job
		f.run(t, w)
	}
	job := f.awaitSuccess(t, sc, id)
	if took := job.FinishedAt.Sub(*job.StartedAt); took < 3*300*time.Millisecond {
		t.Fatalf("the job took %s, which is too short to need its lease renewed", took)
	}
	counting.mu.Lock()
	defer counting.mu.Unlock()
	if n := counting.claims[id]; n != 1 {
		t.Errorf("the job was claimed %d times, want once", n)
	}
}

func TestIntegrationReplacedActionJobWorkerCannotWrite(t *testing.T) {
	f := newActionJobRecovery(t)
	sc := f.scopes[1]
	ctx := omsclient.WithOntology(tenant.WithOrg(f.ctx, sc.Org), sc.Ontology)
	id := f.queueJob(t, sc, ActionJobModeAtomic, "A")
	old, err := f.store.ClaimJob(ctx, sc.Ontology, id, time.Minute)
	if err != nil || old == nil {
		t.Fatalf("ClaimJob = %v, %v", old, err)
	}
	if again, err := f.store.ClaimJob(ctx, sc.Ontology, id, time.Minute); err != nil || again != nil {
		t.Fatalf("ClaimJob of a running job = %v, %v, want nothing", again, err)
	}

	// While the old worker commits, nobody can take the job over, even if its lease has run out.
	f.expire(t, id)
	if err := tenant.WithTx(ctx, f.store.Pool, func(tx pgx.Tx) error {
		if err := guardJobClaim(withJobClaim(ctx, old.Claim), tx); err != nil {
			return err
		}
		if st, err := f.store.ClaimJob(ctx, sc.Ontology, id, time.Minute); err != nil || st != nil {
			return fmt.Errorf("ClaimJob during a commit = %v, %w", st, err)
		}
		return f.store.RenewClaim(ctx, old.Claim, time.Minute) // does not wait for the commit
	}); err != nil {
		t.Fatal(err)
	}

	f.expire(t, id)
	current, err := f.store.ClaimJob(ctx, sc.Ontology, id, time.Minute)
	if err != nil || current == nil {
		t.Fatalf("ClaimJob after the lease = %v, %v", current, err)
	}
	r := &actionJobRun{engine: f.engine, store: f.store, st: old}
	oldCtx := withJobClaim(ctx, old.Claim)
	if _, err := f.engine.Apply(oldCtx, r.request(0)); !errors.Is(err, errJobTaken) {
		t.Errorf("Apply of the replaced worker = %v, want errJobTaken", err)
	}
	if _, err := f.engine.ApplyBatchAtomic(oldCtx, r.requests()); !errors.Is(err, errJobTaken) {
		t.Errorf("ApplyBatchAtomic of the replaced worker = %v, want errJobTaken", err)
	}
	if err := f.store.RenewClaim(ctx, old.Claim, time.Minute); !errors.Is(err, errJobTaken) {
		t.Errorf("RenewClaim = %v, want errJobTaken", err)
	}
	if _, err := f.store.UpdateProgress(ctx, old.Claim, 1, 1, 0, nil, ""); !errors.Is(err, errJobTaken) {
		t.Errorf("UpdateProgress = %v, want errJobTaken", err)
	}
	if err := f.store.FinishJob(ctx, old.Claim, ActionJobStatusFailed, 1, 0, 1, nil, "", "", ""); !errors.Is(err, errJobTaken) {
		t.Errorf("FinishJob = %v, want errJobTaken", err)
	}
	if _, all := f.runsOf(t, sc); all != 0 {
		t.Errorf("the replaced worker committed %d runs", all)
	}
	if job := f.job(t, sc, id); job.Status != ActionJobStatusRunning || job.ProcessedItems != 0 {
		t.Errorf("job = %+v, want it untouched by the replaced worker", job)
	}
	if _, err := f.engine.ApplyBatchAtomic(withJobClaim(ctx, current.Claim), r.requests()); err != nil {
		t.Errorf("ApplyBatchAtomic of the current worker: %v", err)
	}
}
