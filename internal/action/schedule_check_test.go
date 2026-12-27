package action

import (
	"testing"
	"time"

	"github.com/acme/ontology/internal/platform/apperr"
)

// A scenario has no time at which an action could run later, so an action with a scheduledAt is refused there instead
// of being applied at once. Without a scheduledAt the same request is applied.
func TestScenarioRefusesScheduledActions(t *testing.T) {
	for _, mode := range []Mode{ModeApply, ModeValidate} {
		eng, _, id := approvalScenario(t)
		scheduled := &memScheduledActions{}
		eng.ScheduledActions = scheduled
		steps := func() int {
			rec, err := eng.Scenarios.GetScenario(t.Context(), "mro", id)
			if err != nil {
				t.Fatal(err)
			}
			return len(rec.Actions)
		}
		before := steps()
		req := ApplyRequest{ActionType: "updateBudget", ScenarioID: id, Actor: member("bob"), Mode: mode,
			Parameters: map[string]any{"wo": "WO-1", "cost": "900.00"}}
		for name, after := range map[string]time.Duration{"later": time.Hour, "in the past": -time.Hour} {
			when := eng.nowTime().Add(after)
			req.ScheduledAt = &when
			res, err := eng.Apply(t.Context(), req)
			if err == nil || apperr.As(err).Code != "SCENARIO_SCHEDULING_UNSUPPORTED" || apperr.As(err).HTTPStatus != 400 {
				t.Errorf("mode %d, %s: %+v, %v; want 400 SCENARIO_SCHEDULING_UNSUPPORTED", mode, name, res, err)
			}
		}
		if n := steps(); n != before || len(scheduled.recs) != 0 {
			t.Errorf("mode %d: %d new steps in the scenario, %d scheduled; want none", mode, n-before, len(scheduled.recs))
		}
		req.ScheduledAt = nil
		if _, err := eng.Apply(t.Context(), req); err != nil {
			t.Errorf("mode %d without scheduledAt: %v", mode, err)
		}
	}
}

// Validating an action with a scheduledAt says what submitting it would say about the schedule, and stores nothing.
func TestValidateChecksTheSchedule(t *testing.T) {
	for name, tc := range map[string]struct {
		after   time.Duration
		refused error
		code    string
	}{
		"later":                      {time.Hour, nil, ""},
		"now":                        {0, nil, "INVALID_SCHEDULED_AT"},
		"in the past":                {-time.Hour, nil, "INVALID_SCHEDULED_AT"},
		"where nothing is scheduled": {time.Hour, SchedulingRefusal(false, nil), "SCHEDULED_ACTIONS_DISABLED"},
	} {
		for _, mode := range []Mode{ModeValidate, ModeApply} {
			eng, _, _, clock := approvalTestFixture(t)
			scheduled := &memScheduledActions{}
			eng.ScheduledActions, eng.SchedulingRefused = scheduled, tc.refused
			when := clock.Add(tc.after)
			res, err := eng.Apply(t.Context(), ApplyRequest{ActionType: "updateBudget", Actor: member("bob"), Mode: mode, ScheduledAt: &when,
				Parameters: map[string]any{"wo": "WO-1", "cost": "100.00"}})
			if tc.code != "" {
				if err == nil || apperr.As(err).Code != tc.code || len(scheduled.recs) != 0 {
					t.Errorf("%s, mode %d: %+v, %v, %d scheduled; want %s", name, mode, res, err, len(scheduled.recs), tc.code)
				}
				continue
			}
			want, stored := StatusValid, 0
			if mode == ModeApply {
				want, stored = StatusScheduled, 1
			}
			if err != nil || res.Status != want || len(scheduled.recs) != stored {
				t.Errorf("%s, mode %d: %+v, %v, %d scheduled; want %s and %d", name, mode, res, err, len(scheduled.recs), want, stored)
			}
		}
	}
}
