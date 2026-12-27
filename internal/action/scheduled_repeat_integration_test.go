//go:build integration

package action

import (
	"sync"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

// Requests with the same idempotency key that arrive at the same time schedule one action, which all of them return.
func TestIntegrationSimultaneousRequestsScheduleOnce(t *testing.T) {
	for actionType, status := range map[string]string{"createWO": StatusScheduled, "createApprovedWO": StatusPendingApproval} {
		t.Run(actionType, func(t *testing.T) {
			f := newScheduledExecution(t)
			req := ApplyRequest{ActionType: actionType, Actor: f.initiator, IdempotencyKey: "k1", ScheduledAt: &f.due,
				Parameters: map[string]any{"id": "WO-1", "title": "Inspect"}}
			results, errs := make([]*ApplyResult, 10), make([]error, 10)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range results {
				wg.Go(func() {
					<-start
					results[i], errs[i] = f.eng.Apply(f.ctx, req)
				})
			}
			close(start)
			wg.Wait()

			var id string
			f.must(f.pool.QueryRow(f.ctx, `SELECT string_agg(id, ' and ') FROM edits.scheduled_action WHERE org_id = $1 AND status <> 'CANCELLED'`, f.org).Scan(&id))
			for i, res := range results {
				if errs[i] != nil {
					t.Errorf("request %d: %v", i, errs[i])
				} else if res.Status != status || res.ScheduledActionID != id || res.ScheduledAt == nil || !res.ScheduledAt.Equal(f.due) {
					t.Errorf("request %d: %s, scheduled action %q at %v; want %s, %q at %v", i, res.Status, res.ScheduledActionID, res.ScheduledAt, status, id, f.due)
				}
			}
		})
	}
}

// What a key was used for stays known after the action ran, and counts for one organization only.
func TestIntegrationRepeatedRequestAfterExecution(t *testing.T) {
	f := newScheduledExecution(t)
	req := ApplyRequest{ActionType: "createWO", Actor: f.initiator, IdempotencyKey: "k1", ScheduledAt: &f.due,
		Parameters: map[string]any{"id": "WO-1", "title": "Inspect"}}
	first, err := f.eng.Apply(f.ctx, req)
	f.must(err)
	f.process(1)
	res, err := f.eng.Apply(f.ctx, req)
	if err != nil || res.ScheduledActionID != first.ScheduledActionID || res.Status != StatusCommitted || res.ActionRID != f.record(first.ScheduledActionID).ActionRunID {
		t.Errorf("%+v, %v; want %s, which was carried out", res, err, first.ScheduledActionID)
	}
	f.process(0)

	other := newScheduledExecution(t)
	other.ont, other.eng.Ontologies = f.ont, f.eng.Ontologies
	req.Actor.OrgID = other.org
	if res, err := other.eng.Apply(tenant.WithOrg(t.Context(), other.org), req); err != nil || res.ScheduledActionID == first.ScheduledActionID {
		t.Errorf("another organization: %+v, %v; want an action of its own", res, err)
	}
}
