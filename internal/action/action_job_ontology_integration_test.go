//go:build integration

package action

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// fakeOMS serves the versions of one ontology of one organization over HTTP, like OMS does.
type fakeOMS struct {
	org      string
	versions map[int64]*spec.CompiledOntology
	active   atomic.Int64
	down     atomic.Bool // it breaks connections off
}

func (o *fakeOMS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if o.down.Load() {
		panic(http.ErrAbortHandler)
	}
	version := o.active.Load()
	if v := r.URL.Query().Get("version"); v != "" {
		version, _ = strconv.ParseInt(v, 10, 64)
	}
	ont := o.versions[version]
	if ont == nil || r.Header.Get(tenant.OrgHeader) != o.org || r.URL.Path != "/api/v1/ontologies/"+ont.APIName+"/compiled" {
		http.Error(w, `{"code": "NOT_FOUND"}`, http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(ont)
}

// useOMS lets the engine load the ontology of sc from an OMS that has the versions 1 and 2, of which 1 is active. The
// engine starts with an empty cache, as after a restart.
func (f *actionJobRecovery) useOMS(t *testing.T, sc tenant.Scope) *fakeOMS {
	t.Helper()
	next := compileTicketOntology(t, sc.Ontology)
	next.Version = 2
	oms := &fakeOMS{org: sc.Org, versions: map[int64]*spec.CompiledOntology{1: compileTicketOntology(t, sc.Ontology), 2: next}}
	oms.active.Store(1)
	srv := httptest.NewServer(oms)
	t.Cleanup(srv.Close)
	f.engine.Ontologies = omsclient.NewRegistry(sc.Ontology, []string{sc.Ontology}, false, 3,
		func(ont string) omsclient.Loader { return omsclient.NewHTTPLoader(srv.URL, ont) }, nil)
	return oms
}

// queueVersion queues a job that closes the tickets with a fixed version of the ontology, as createActionJob does.
func (f *actionJobRecovery) queueVersion(t *testing.T, sc tenant.Scope, job ActionJob, version int64, tickets ...string) string {
	t.Helper()
	job.ActionType = "closeTicket"
	id := f.queue(t, sc, job, "ticket", tickets...)
	f.exec(t, `UPDATE edits.action_job SET payload = jsonb_set(payload, '{ontologyVersion}', to_jsonb($2::bigint)) WHERE id = $1`, id, version)
	return id
}

func (f *actionJobRecovery) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.admin.Exec(f.ctx, sql, args...); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
}

func (f *actionJobRecovery) cancel(t *testing.T, sc tenant.Scope, id string) ActionJob {
	t.Helper()
	job, err := f.store.RequestCancel(tenant.WithOrg(f.ctx, sc.Org), sc.Ontology, id)
	if err != nil || job == nil {
		t.Fatalf("RequestCancel = %v, %v", job, err)
	}
	return *job
}

func TestIntegrationActionJobWaitsUntilOMSCanBeReached(t *testing.T) {
	f := newActionJobRecovery(t)
	for _, sc := range f.scopes {
		for _, mode := range []string{ActionJobModeChunked, ActionJobModeAtomic} {
			t.Run(sc.Org+"/"+mode, func(t *testing.T) {
				a, b := mode+"-A", mode+"-B"
				f.useOMS(t, sc)
				f.openTickets(t, sc, a, b)
				before := f.closings(t, sc)
				oms := f.useOMS(t, sc) // the service has restarted and has not loaded the ontology
				oms.down.Store(true)
				id := f.queueVersion(t, sc, ActionJob{Mode: mode}, 1, a, b)

				for range maxActionJobAttempts + 2 { // waiting does not count as an interruption
					job := f.process(t, sc, id)
					if job.Status != ActionJobStatusQueued || job.ProcessedItems != 0 || !strings.HasPrefix(job.ErrorSummary, "waiting: ") {
						t.Fatalf("job without OMS = %+v, want it to wait", job)
					}
					if again := f.process(t, sc, id); !again.UpdatedAt.Equal(job.UpdatedAt) {
						t.Fatal("the job was tried again at once")
					}
					f.expire(t, id)
				}
				oms.down.Store(false)
				f.runWorker(t, f.store)
				if job := f.awaitSuccess(t, sc, id); job.SucceededItems != 2 || job.ErrorSummary != "" {
					t.Errorf("job = %+v, want 2 succeeded items and no error", job)
				}
				if n := f.closings(t, sc) - before; n != 2 {
					t.Errorf("tickets were closed %d times, want 2", n)
				}
			})
		}
	}
}

func TestIntegrationInterruptedActionJobWaitsForOMSAndCanBeCancelled(t *testing.T) {
	f := newActionJobRecovery(t)
	sc := f.scopes[1]
	f.openTickets(t, sc, "A", "B", "C")
	id := f.queueVersion(t, sc, ActionJob{ChunkSize: 1}, 1, "A", "B", "C")
	f.kill(t, sc, id, 1) // A is recorded, B applied only
	oms := f.useOMS(t, sc)
	oms.down.Store(true)
	if job := f.process(t, sc, id); job.Status != ActionJobStatusRunning || job.ProcessedItems != 1 {
		t.Fatalf("job without OMS = %+v, want it to go on later", job)
	}
	f.cancel(t, sc, id)
	f.expire(t, id)
	if job := f.process(t, sc, id); job.Status != ActionJobStatusCancelled || job.ProcessedItems != 2 || job.SucceededItems != 2 {
		t.Errorf("job = %+v, want it cancelled after 2 items although OMS is down", job)
	}
	if n := f.closings(t, sc); n != 2 {
		t.Errorf("tickets were closed %d times, want 2", n)
	}

	id = f.queueVersion(t, sc, ActionJob{}, 1, "A")
	f.process(t, sc, id)
	if job := f.cancel(t, sc, id); job.Status != ActionJobStatusCancelled {
		t.Errorf("a waiting job that has not started is %s after the cancellation, want CANCELLED", job.Status)
	}
}

// outageAfter cannot load the ontology any more after a number of times.
type outageAfter struct {
	OntologySource
	left *atomic.Int32
}

func (o outageAfter) Get(ctx context.Context, version int64) (*spec.CompiledOntology, error) {
	if o.left.Add(-1) < 0 {
		return nil, errors.New("connection refused")
	}
	return o.OntologySource.Get(ctx, version)
}

func TestIntegrationActionJobGoesOnAfterOutageInTheMiddle(t *testing.T) {
	f := newActionJobRecovery(t)
	sc := f.scopes[1]
	f.openTickets(t, sc, "A", "B", "C")
	reachable := f.engine.Ontologies
	left := &atomic.Int32{}
	left.Store(3) // at the start, and for two items
	f.engine.Ontologies = outageAfter{reachable, left}
	id := f.queueVersion(t, sc, ActionJob{}, 1, "A", "B", "C")
	if job := f.process(t, sc, id); job.Status != ActionJobStatusRunning || job.ProcessedItems != 2 || job.FailedItems != 0 {
		t.Fatalf("job = %+v, want 2 items recorded and none failed", job)
	}
	f.engine.Ontologies = reachable
	f.expire(t, id)
	if job := f.process(t, sc, id); job.Status != ActionJobStatusSucceeded || job.SucceededItems != 3 || len(job.ActionRIDs) != 3 {
		t.Errorf("job = %+v, want 3 succeeded items", job)
	}
	if n := f.closings(t, sc); n != 3 {
		t.Errorf("tickets were closed %d times, want 3", n)
	}
}

func TestIntegrationActionJobEndsWithoutItsOntology(t *testing.T) {
	f := newActionJobRecovery(t)
	sc := f.scopes[1]
	f.openTickets(t, sc, "A", "B")
	oms := f.useOMS(t, sc)

	for _, mode := range []string{ActionJobModeChunked, ActionJobModeAtomic} {
		id := f.queueVersion(t, sc, ActionJob{Mode: mode}, 9, "A", "B")
		job := f.process(t, sc, id)
		if job.Status != ActionJobStatusFailed || job.ErrorSummary != "ontology version 9 not found; 2 of 2 items were not processed" || job.FinishedAt == nil {
			t.Errorf("%s job of a version that does not exist = %+v, want it failed", mode, job)
		}
	}

	oms.active.Store(0)
	id := f.queue(t, sc, ActionJob{ActionType: "closeTicket"}, "ticket", "A")
	if job := f.process(t, sc, id); job.Status != ActionJobStatusFailed || !strings.HasPrefix(job.ErrorSummary, "no active ontology; ") {
		t.Errorf("job without an active version = %+v, want it failed", job)
	}

	id = f.queueVersion(t, sc, ActionJob{ChunkSize: 1}, 1, "A", "B")
	f.kill(t, sc, id, 1) // A is recorded, B applied only
	oms = f.useOMS(t, sc)
	oms.down.Store(true)
	f.process(t, sc, id)
	f.expire(t, id)
	f.exec(t, `UPDATE edits.action_job SET blocked_since = blocked_since - interval '24 hours' WHERE id = $1`, id)
	if job := f.process(t, sc, id); job.Status != ActionJobStatusSucceeded || job.SucceededItems != 2 {
		t.Errorf("job that was complete = %+v, want it succeeded even without OMS", job)
	}

	id = f.queueVersion(t, sc, ActionJob{}, 1, "A", "B")
	f.process(t, sc, id)
	f.expire(t, id)
	f.exec(t, `UPDATE edits.action_job SET blocked_since = blocked_since - interval '24 hours' WHERE id = $1`, id)
	if job := f.process(t, sc, id); job.Status != ActionJobStatusFailed || !strings.HasPrefix(job.ErrorSummary, "the ontology could not be loaded for 24 hours; ") {
		t.Errorf("job after a day without OMS = %+v, want it given up", job)
	}
	if n := f.closings(t, sc); n != 2 {
		t.Errorf("tickets were closed %d times, want 2", n)
	}
}

// asBeforeLeases makes the job look like one that a service without leases has started a while ago.
func (f *actionJobRecovery) asBeforeLeases(t *testing.T, id string) {
	t.Helper()
	f.exec(t, `
UPDATE edits.action_job SET status = 'RUNNING', claim_token = 0, claim_attempts = 0, lease_until = NULL, started_at = now() - interval '1 hour',
  updated_at = now() - interval '2 minutes'
WHERE id = $1`, id)
}

func TestIntegrationActionJobsFromBeforeLeasesAreHandled(t *testing.T) {
	f := newActionJobRecovery(t)
	sc := f.scopes[1]
	f.openTickets(t, sc, "A", "B", "C")
	oms := f.useOMS(t, sc)
	versions := func(id string) (used []int64) {
		t.Helper()
		if err := f.admin.QueryRow(f.ctx, `
SELECT COALESCE(array_agg(ontology_ver ORDER BY ontology_ver), '{}') FROM edits.action_run WHERE idempotency_key LIKE 'job:' || $1 || ':%'`, id).Scan(&used); err != nil {
			t.Fatal(err)
		}
		return used
	}

	t.Run("queued without a version", func(t *testing.T) {
		id := f.queue(t, sc, ActionJob{ActionType: "closeTicket", ChunkSize: 1}, "ticket", "A", "B", "C")
		f.kill(t, sc, id, 1)
		oms.active.Store(2) // published while nobody runs the job
		if job := f.process(t, sc, id); job.Status != ActionJobStatusSucceeded || job.SucceededItems != 3 {
			t.Errorf("job = %+v, want 3 succeeded items", job)
		}
		if got := versions(id); len(got) != 3 || got[0] != 1 || got[2] != 1 {
			t.Errorf("the items used the versions %v, want the one of the start only", got)
		}
		oms.active.Store(1)
	})

	t.Run("running in chunks", func(t *testing.T) {
		before := f.closings(t, sc)
		id := f.queue(t, sc, ActionJob{ActionType: "closeTicket", ChunkSize: 2}, "ticket", "A", "B", "C")
		f.kill(t, sc, id, 0) // A and B are applied
		f.asBeforeLeases(t, id)
		f.exec(t, `UPDATE edits.action_job SET updated_at = now() WHERE id = $1`, id)
		if job := f.process(t, sc, id); job.ProcessedItems != 0 {
			t.Errorf("job = %+v, want it left to the service that may still run it", job)
		}
		f.asBeforeLeases(t, id)
		f.runWorker(t, f.store)
		if job := f.awaitSuccess(t, sc, id); job.SucceededItems != 3 {
			t.Errorf("job = %+v, want 3 succeeded items", job)
		}
		if n := f.closings(t, sc) - before; n != 3 {
			t.Errorf("tickets were closed %d times, want 3", n)
		}
	})

	t.Run("running atomically", func(t *testing.T) {
		for _, cancelled := range []bool{false, true} {
			before := f.closings(t, sc)
			id := f.queue(t, sc, ActionJob{ActionType: "closeTicket", Mode: ActionJobModeAtomic}, "ticket", "A", "B")
			f.asBeforeLeases(t, id)
			f.exec(t, `UPDATE edits.action_job SET cancel_requested = $2 WHERE id = $1`, id, cancelled)
			if job := f.process(t, sc, id); job.Status != ActionJobStatusFailed || !strings.Contains(job.ErrorSummary, "check whether its changes were applied") {
				t.Errorf("job = %+v, want it failed with an unknown result", job)
			}
			if n := f.closings(t, sc) - before; n != 0 {
				t.Errorf("tickets were closed %d times, want none", n)
			}
		}
	})
}
