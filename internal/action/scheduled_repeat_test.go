package action

import (
	"errors"
	"testing"
	"time"

	"github.com/acme/ontology/internal/platform/apperr"
)

// A client that repeats a request with its idempotency key, because the answer got lost, gets the action it
// scheduled the first time.
func TestRepeatedRequestsScheduleOnce(t *testing.T) {
	bob := Actor{ID: "bob", OrgID: "default", Kind: ActorUser, Groups: []string{"engineer"}}
	for name, tc := range map[string]struct{ cost, status string }{
		"without approval": {"100.00", StatusScheduled},
		"with approval":    {"85000.00", StatusPendingApproval},
	} {
		type fixture struct {
			eng       *Engine
			scheduled *memScheduledActions
			clock     *time.Time
			req       ApplyRequest
			first     *ApplyResult
		}
		setup := func(t *testing.T) *fixture {
			t.Helper()
			eng, _, _, clock := approvalTestFixture(t)
			f := &fixture{eng: eng, scheduled: &memScheduledActions{fail: map[string]error{}}, clock: clock}
			eng.ScheduledActions = f.scheduled
			when := clock.Add(time.Hour)
			f.req = ApplyRequest{ActionType: "updateBudget", Actor: bob, IdempotencyKey: "k1", ScheduledAt: &when,
				Parameters: map[string]any{"wo": "WO-1", "cost": tc.cost}}
			res, err := eng.Apply(t.Context(), f.req)
			if err != nil || res.Status != tc.status || res.ScheduledActionID == "" {
				t.Fatalf("%+v, %v; want %s", res, err, tc.status)
			}
			f.first = res
			return f
		}
		// same checks that the request in its present form returns what the first one scheduled.
		same := func(t *testing.T, f *fixture) {
			t.Helper()
			res, err := f.eng.Apply(t.Context(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.status || res.ScheduledActionID != f.first.ScheduledActionID || res.ApprovalID != f.first.ApprovalID ||
				res.ScheduledAt == nil || !res.ScheduledAt.Equal(*f.first.ScheduledAt) {
				t.Errorf("%+v; want the answer to the first request, %+v", res, f.first)
			}
			if n := len(f.scheduled.recs); n != 1 {
				t.Errorf("%d scheduled actions, want 1", n)
			}
		}

		t.Run(name, func(t *testing.T) {
			t.Run("the same request", func(t *testing.T) { same(t, setup(t)) })
			t.Run("the same time in another time zone", func(t *testing.T) {
				f := setup(t)
				local := f.req.ScheduledAt.In(time.FixedZone("CST", 8*3600))
				f.req.ScheduledAt = &local
				same(t, f)
			})
			t.Run("after its time", func(t *testing.T) {
				f := setup(t)
				*f.clock = f.req.ScheduledAt.Add(time.Minute)
				same(t, f)
			})
			t.Run("scheduling refused by now", func(t *testing.T) {
				f := setup(t)
				f.eng.SchedulingRefused = SchedulingRefusal(false, nil)
				same(t, f)
			})
			t.Run("something else with the same key", func(t *testing.T) {
				f := setup(t)
				later := f.req.ScheduledAt.Add(time.Minute)
				for what, change := range map[string]func(*ApplyRequest){
					"other parameters": func(r *ApplyRequest) { r.Parameters = map[string]any{"wo": "WO-1", "cost": tc.cost + "1"} },
					"another time":     func(r *ApplyRequest) { r.ScheduledAt = &later },
					"at once":          func(r *ApplyRequest) { r.ScheduledAt = nil },
				} {
					req := f.req
					change(&req)
					if res, err := f.eng.Apply(t.Context(), req); err == nil || apperr.As(err).Code != "IDEMPOTENCY_KEY_REUSED" {
						t.Errorf("%s: %+v, %v; want IDEMPOTENCY_KEY_REUSED", what, res, err)
					}
				}
				if n := len(f.scheduled.recs); n != 1 {
					t.Errorf("%d scheduled actions, want 1", n)
				}
			})
			t.Run("a request of its own", func(t *testing.T) {
				f := setup(t)
				for i, key := range []string{"k2", "", ""} {
					f.req.IdempotencyKey = key
					res, err := f.eng.Apply(t.Context(), f.req)
					if err != nil || res.ScheduledActionID == f.first.ScheduledActionID || len(f.scheduled.recs) != i+2 {
						t.Errorf("key %q: %+v, %v, %d scheduled actions; want another one", key, res, err, len(f.scheduled.recs))
					}
				}
			})
		})
	}

	ended := func(t *testing.T, end func(*Engine, *memScheduledActions)) (*ApplyResult, error) {
		t.Helper()
		eng, _, _, clock := approvalTestFixture(t)
		scheduled := &memScheduledActions{fail: map[string]error{}}
		eng.ScheduledActions = scheduled
		when := clock.Add(time.Hour)
		req := ApplyRequest{ActionType: "updateBudget", Actor: bob, IdempotencyKey: "k1", ScheduledAt: &when,
			Parameters: map[string]any{"wo": "WO-1", "cost": "100.00"}}
		if res, err := eng.Apply(t.Context(), req); err != nil || res.Status != StatusScheduled {
			t.Fatalf("%+v, %v", res, err)
		}
		end(eng, scheduled)
		res, err := eng.Apply(t.Context(), req)
		if n := len(scheduled.recs); n != 1 {
			t.Errorf("%d scheduled actions, want 1", n)
		}
		return res, err
	}
	t.Run("after the action ran", func(t *testing.T) {
		res, err := ended(t, func(_ *Engine, m *memScheduledActions) {
			m.recs[0].Status, m.recs[0].ActionRunID = ScheduledStatusCommitted, "ri.run"
		})
		if err != nil || res.Status != StatusCommitted || res.ActionRID != "ri.run" || res.ScheduledActionID != "sched_1" {
			t.Errorf("%+v, %v; want the run of sched_1", res, err)
		}
	})
	t.Run("after the action was withdrawn", func(t *testing.T) {
		res, err := ended(t, func(eng *Engine, _ *memScheduledActions) {
			if _, err := eng.CancelScheduledAction(t.Context(), "mro", "sched_1", bob, ""); err != nil {
				t.Fatal(err)
			}
		})
		if err == nil || apperr.As(err).Code != "ACTION_RUN_FAILED" || apperr.As(err).Details["scheduledActionId"] != "sched_1" {
			t.Errorf("%+v, %v; want ACTION_RUN_FAILED for sched_1", res, err)
		}
	})
	for _, status := range []string{ScheduledStatusFailed, ScheduledStatusFailedConflict} {
		t.Run("after the action ended as "+status, func(t *testing.T) {
			res, err := ended(t, func(_ *Engine, m *memScheduledActions) { m.recs[0].Status = status })
			if err == nil || apperr.As(err).Code != "ACTION_RUN_FAILED" {
				t.Errorf("%+v, %v; want ACTION_RUN_FAILED", res, err)
			}
		})
	}
	t.Run("while the schedules cannot be read", func(t *testing.T) {
		res, err := ended(t, func(_ *Engine, m *memScheduledActions) { m.fail["find"] = errors.New("database is down") })
		if err == nil {
			t.Errorf("%+v; want an error", res)
		}
	})

	t.Run("a key that an action used which ran at once", func(t *testing.T) {
		eng, _, _, clock := approvalTestFixture(t)
		scheduled := &memScheduledActions{}
		eng.ScheduledActions, eng.Committer = scheduled, &fakeCommitter{}
		req := ApplyRequest{ActionType: "updateBudget", Actor: bob, IdempotencyKey: "k1", Parameters: map[string]any{"wo": "WO-1", "cost": "100.00"}}
		if res, err := eng.Apply(t.Context(), req); err != nil || res.Status != StatusCommitted {
			t.Fatalf("%+v, %v", res, err)
		}
		when := clock.Add(time.Hour)
		req.ScheduledAt = &when
		if res, err := eng.Apply(t.Context(), req); err == nil || apperr.As(err).Code != "IDEMPOTENCY_KEY_REUSED" || len(scheduled.recs) != 0 {
			t.Errorf("%+v, %v, %d scheduled actions; want IDEMPOTENCY_KEY_REUSED", res, err, len(scheduled.recs))
		}
	})
}
