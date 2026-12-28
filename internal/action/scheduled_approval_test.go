package action

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
)

// memScheduledActions is an in-memory ScheduledActionStore whose operations can be made to fail.
type memScheduledActions struct {
	ScheduledActionStore // operations these tests do not use
	recs                 []*ScheduledAction
	fail                 map[string]error // by operation
}

func (m *memScheduledActions) find(match func(*ScheduledAction) bool) *ScheduledAction {
	if i := slices.IndexFunc(m.recs, match); i >= 0 {
		return m.recs[i]
	}
	return nil
}

func (m *memScheduledActions) Create(_ context.Context, rec *ScheduledAction) error {
	if err := m.fail["create"]; err != nil {
		return err
	}
	if rec.RequestKey != "" && m.byKey(rec.ActorID, rec.RequestKey) != nil {
		return ErrIdempotencyRace
	}
	rec.ID = fmt.Sprintf("sched_%d", len(m.recs)+1)
	m.recs = append(m.recs, rec)
	return nil
}

func (m *memScheduledActions) byKey(actorID, key string) *ScheduledAction {
	return m.find(func(r *ScheduledAction) bool { return r.ActorID == actorID && r.RequestKey == key })
}

func (m *memScheduledActions) FindByKey(_ context.Context, _, _, actorID, key string) (*ScheduledAction, error) {
	return m.byKey(actorID, key), m.fail["find"]
}

func (m *memScheduledActions) Get(_ context.Context, _, id string) (*ScheduledAction, error) {
	return m.find(func(r *ScheduledAction) bool { return r.ID == id }), m.fail["get"]
}

func (m *memScheduledActions) FindByApprovalID(_ context.Context, _, approvalID string) (*ScheduledAction, error) {
	if err := m.fail["find"]; err != nil {
		return nil, err
	}
	return m.find(func(r *ScheduledAction) bool { return r.ApprovalID == approvalID }), nil
}

func (m *memScheduledActions) ActivateAfterApproval(_ context.Context, _, approvalID string) (*ScheduledAction, error) {
	if err := m.fail["activate"]; err != nil {
		return nil, err
	}
	rec := m.find(func(r *ScheduledAction) bool {
		return r.ApprovalID == approvalID && r.Status == ScheduledStatusPendingApproval
	})
	if rec != nil {
		rec.Status = ScheduledStatusScheduled
	}
	return rec, nil
}

func (m *memScheduledActions) ClaimDue(_ context.Context, _ string, now time.Time, _ int) (out []*ScheduledAction, err error) {
	for _, r := range m.recs {
		if (r.Status == ScheduledStatusScheduled || r.Status == ScheduledStatusExecuting) && !r.ScheduledAt.After(now) {
			r.Status = ScheduledStatusExecuting
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memScheduledActions) Complete(_ context.Context, rec *ScheduledAction, status, actionRunID, errCode, errMsg string) (bool, error) {
	rec.Status, rec.ActionRunID, rec.ErrorCode, rec.ErrorMessage = status, actionRunID, errCode, errMsg
	return true, nil
}

func (m *memScheduledActions) cancel(rec *ScheduledAction, by, reason string) *ScheduledAction {
	if rec == nil || (rec.Status != ScheduledStatusPendingApproval && rec.Status != ScheduledStatusScheduled) {
		return nil
	}
	rec.Status, rec.CancelledBy, rec.CancelReason = ScheduledStatusCancelled, by, reason
	return rec
}

func (m *memScheduledActions) CancelByApproval(ctx context.Context, ontology, approvalID, by, reason string) error {
	if err := m.fail["cancel"]; err != nil {
		return err
	}
	m.cancel(m.find(func(r *ScheduledAction) bool { return r.ApprovalID == approvalID }), by, reason)
	return nil
}

func (m *memScheduledActions) Cancel(ctx context.Context, ontology, id, by, reason string) (*ScheduledAction, error) {
	if err := m.fail["cancel"]; err != nil {
		return nil, err
	}
	return m.cancel(m.find(func(r *ScheduledAction) bool { return r.ID == id }), by, reason), nil
}

// failingApprovals fails to record a request in the given status.
type failingApprovals struct {
	ApprovalStore
	failStatus string
}

func (f *failingApprovals) Update(ctx context.Context, req *ApprovalRequest) error {
	if req.Status == f.failStatus {
		return errors.New("database is down")
	}
	return f.ApprovalStore.Update(ctx, req)
}

// An action that was scheduled and needs approval runs at its time, whatever goes wrong while it is approved,
// rejected or withdrawn; what went wrong is reported and can be repeated.
func TestScheduledActionsNeverRunOnApproval(t *testing.T) {
	bob := Actor{ID: "bob", OrgID: "default", Kind: ActorUser, Groups: []string{"engineer"}}
	lead := Actor{ID: "eve", OrgID: "default", Kind: ActorUser, Groups: []string{"managers"}}
	wo := objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}
	type fixture struct {
		eng       *Engine
		approvals *failingApprovals
		scheduled *memScheduledActions
		clock     *time.Time
		request   ApplyRequest
		executed  func() bool
	}
	setup := func(t *testing.T) *fixture {
		eng, objs, store, clock := approvalTestFixture(t)
		at := eng.Ontologies.(fakeOnt).o.ActionTypes["updateBudget"]
		at.Approval.Stages = at.Approval.Stages[:1]
		f := &fixture{eng: eng, approvals: &failingApprovals{ApprovalStore: store}, clock: clock,
			scheduled: &memScheduledActions{fail: map[string]error{}},
			executed:  func() bool { return objs.objs[wo].Version != 1 }}
		eng.Approvals, eng.ScheduledActions = f.approvals, f.scheduled
		when := clock.Add(24 * time.Hour)
		f.request = ApplyRequest{ActionType: "updateBudget", Actor: bob, ScheduledAt: &when,
			Parameters: map[string]any{"wo": "WO-1", "cost": "85000.00"}}
		return f
	}
	submit := func(t *testing.T, f *fixture) *ApplyResult {
		t.Helper()
		res, err := f.eng.Apply(t.Context(), f.request)
		if err != nil || res.Status != StatusPendingApproval || res.ScheduledActionID == "" || res.ScheduledAt == nil {
			t.Fatalf("submit: %+v, %v", res, err)
		}
		return res
	}
	decide := func(f *fixture, id, decision string) (*ApprovalDecisionResult, error) {
		comment := ""
		if decision == "REJECT" {
			comment = "rejected scheduled action"
		}
		return f.eng.DecideApproval(t.Context(), "mro", id, lead, decision, comment)
	}
	status := func(t *testing.T, f *fixture, id string) string {
		t.Helper()
		ar, err := f.eng.Approvals.Get(t.Context(), "mro", id)
		if err != nil {
			t.Fatal(err)
		}
		return ar.Status
	}
	outage := errors.New("database is down")

	for _, op := range []string{"find", "activate"} {
		t.Run("approving while the schedule is out of reach: "+op, func(t *testing.T) {
			f := setup(t)
			id := submit(t, f).ApprovalID
			f.scheduled.fail[op] = outage
			if res, err := decide(f, id, "APPROVE"); err == nil || f.executed() {
				t.Fatalf("%+v, %v, executed %v; want an error and nothing executed", res, err, f.executed())
			}
			delete(f.scheduled.fail, op)
			res, err := decide(f, id, "APPROVE")
			if err != nil || res.ApplyResult == nil || res.ApplyResult.Status != StatusScheduled || f.executed() {
				t.Fatalf("repeated: %+v, %v, executed %v; want it scheduled", res, err, f.executed())
			}
			if got := f.scheduled.recs[0].Status; got != ScheduledStatusScheduled || status(t, f, id) != ApprovalApproved {
				t.Errorf("schedule %s, approval %s", got, status(t, f, id))
			}
		})
	}
	t.Run("approving while the approval cannot be recorded", func(t *testing.T) {
		f := setup(t)
		id := submit(t, f).ApprovalID
		f.approvals.failStatus = ApprovalApproved
		if _, err := decide(f, id, "APPROVE"); err == nil {
			t.Fatal("want an error")
		}
		f.approvals.failStatus = ""
		if res, err := decide(f, id, "APPROVE"); err != nil || res.ApplyResult.Status != StatusScheduled || f.executed() {
			t.Fatalf("repeated: %+v, %v, executed %v", res, err, f.executed())
		}
	})
	t.Run("the requester does not run it early either", func(t *testing.T) {
		f := setup(t)
		id := submit(t, f).ApprovalID
		if _, err := decide(f, id, "APPROVE"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.eng.ExecuteApproved(t.Context(), "mro", id, bob); apperr.As(err).Code != "ACTION_SCHEDULED" || f.executed() {
			t.Errorf("%v, executed %v; want 409 ACTION_SCHEDULED", err, f.executed())
		}
		ar, _ := f.eng.GetApproval(t.Context(), "mro", id)
		if f.eng.viewFor(t.Context(), bob, ar).CanExecute {
			t.Error("the request is offered for execution")
		}
	})
	t.Run("a schedule that cannot be stored leaves nothing to approve", func(t *testing.T) {
		f := setup(t)
		f.scheduled.fail["create"] = outage
		if res, err := f.eng.Apply(t.Context(), f.request); err == nil {
			t.Fatalf("%+v; want an error", res)
		}
		if open, err := f.eng.ListApprovals(t.Context(), "mro", StatusPendingApproval, "", 10); err != nil || len(open) != 0 {
			t.Errorf("%d requests wait for an approval that would run the action at once, %v", len(open), err)
		}
	})
	t.Run("withdrawing while the approval cannot be closed", func(t *testing.T) {
		f := setup(t)
		sub := submit(t, f)
		f.approvals.failStatus = ApprovalRejected
		if _, err := f.eng.CancelScheduledAction(t.Context(), "mro", sub.ScheduledActionID, bob, "changed my mind"); err == nil {
			t.Fatal("want an error")
		}
		f.approvals.failStatus = ""
		rec, err := f.eng.CancelScheduledAction(t.Context(), "mro", sub.ScheduledActionID, bob, "changed my mind")
		if err != nil || rec.Status != ScheduledStatusCancelled || status(t, f, sub.ApprovalID) != ApprovalRejected {
			t.Fatalf("repeated: %+v, %v, approval %s", rec, err, status(t, f, sub.ApprovalID))
		}
	})
	t.Run("approving what was withdrawn", func(t *testing.T) {
		f := setup(t)
		sub := submit(t, f)
		f.scheduled.recs[0].Status = ScheduledStatusCancelled // withdrawn while the approver decides
		if _, err := decide(f, sub.ApprovalID, "APPROVE"); apperr.As(err).Code != "SCHEDULED_ACTION_CANCELLED" || f.executed() {
			t.Errorf("%v, executed %v; want 409 SCHEDULED_ACTION_CANCELLED", err, f.executed())
		}
		if got := status(t, f, sub.ApprovalID); got != ApprovalRejected {
			t.Errorf("approval %s, want it closed", got)
		}
	})
	t.Run("rejecting while the schedule is out of reach", func(t *testing.T) {
		f := setup(t)
		id := submit(t, f).ApprovalID
		f.scheduled.fail["cancel"] = outage
		if _, err := decide(f, id, "REJECT"); err == nil {
			t.Fatal("want an error")
		}
		delete(f.scheduled.fail, "cancel")
		if _, err := decide(f, id, "REJECT"); err != nil || status(t, f, id) != ApprovalRejected || f.scheduled.recs[0].Status != ScheduledStatusCancelled {
			t.Errorf("repeated: %v, approval %s, schedule %s", err, status(t, f, id), f.scheduled.recs[0].Status)
		}
	})
	t.Run("nobody decides in time", func(t *testing.T) {
		f := setup(t)
		f.eng.Ontologies.(fakeOnt).o.ActionTypes["updateBudget"].Approval.Stages[0].OnTimeout = "EXPIRE"
		id := submit(t, f).ApprovalID
		*f.clock = f.clock.Add(time.Hour)
		f.scheduled.fail["cancel"] = outage
		if _, err := f.eng.GetApproval(t.Context(), "mro", id); err == nil {
			t.Fatal("want an error")
		}
		delete(f.scheduled.fail, "cancel")
		if ar, err := f.eng.GetApproval(t.Context(), "mro", id); err != nil || ar.Status != ApprovalExpired || f.scheduled.recs[0].Status != ScheduledStatusCancelled {
			t.Errorf("repeated: %+v, %v, schedule %s", ar, err, f.scheduled.recs[0].Status)
		}
	})
	t.Run("a second vote of the same approver is still refused", func(t *testing.T) {
		f := setup(t)
		f.eng.Ontologies.(fakeOnt).o.ActionTypes["updateBudget"].Approval.Stages[0].RequiredApprovals = 2
		id := submit(t, f).ApprovalID
		if _, err := decide(f, id, "APPROVE"); err != nil {
			t.Fatal(err)
		}
		if _, err := decide(f, id, "APPROVE"); apperr.As(err).Code != "ALREADY_DECIDED" {
			t.Errorf("%v, want ALREADY_DECIDED", err)
		}
	})
}

// A scheduled action whose write-back is still in flight is finished when the write-back is.
func TestScheduledActionsWaitForTheirWriteback(t *testing.T) {
	eng, _, _, clock := approvalTestFixture(t)
	due := clock.Add(time.Hour)
	rec := &ScheduledAction{ID: "sched_1", OrgID: "default", Ontology: "mro", ActionType: "updateBudget", ActorID: "bob", ActorKind: ActorUser,
		Parameters: map[string]any{"wo": "WO-1", "cost": "10.00"}, ScheduledAt: due, Status: ScheduledStatusScheduled}
	scheduled := &memScheduledActions{recs: []*ScheduledAction{rec}}
	committer := &fakeCommitter{byKey: map[string]*PriorRun{}}
	eng.ScheduledActions, eng.Committer = scheduled, committer
	worker := &ScheduledActionWorker{Engine: eng, Ontology: "mro", Now: func() time.Time { return due },
		Requester: PresentRequester(&auth.RequesterTokens{Unverified: true})}
	for _, step := range []struct{ run, want string }{
		{StatusWritebackPending, ScheduledStatusExecuting},
		{StatusCommitted, ScheduledStatusCommitted},
	} {
		committer.byKey["bob|updateBudget|scheduled:sched_1"] = &PriorRun{ActionRID: "ri.run", Status: step.run,
			RequestHash: requestHash(rec.ActionType, rec.Parameters, nil)}
		if n, err := worker.ProcessDueOnce(t.Context()); err != nil || n != 1 || rec.Status != step.want {
			t.Errorf("write-back %s: %d processed, %v, scheduled action %s, want %s", step.run, n, err, rec.Status, step.want)
		}
	}
	if len(committer.commits) != 0 {
		t.Error("the action was carried out again")
	}
}

// Where nothing would carry a scheduled action out, or nothing knows the rights its initiator has by then, it is
// refused with the reason instead of being kept for ever.
func TestActionsAreOnlyScheduledWhereTheyRun(t *testing.T) {
	iam := &auth.RequesterTokens{IAMURL: "http://iam", ServiceToken: "service"}
	bob := Actor{ID: "bob", OrgID: "default", Kind: ActorUser, Groups: []string{"engineer"}}
	for name, tc := range map[string]struct {
		automate bool
		tokens   *auth.RequesterTokens
		code     string
	}{
		"automate-service and IAM":  {true, iam, ""},
		"development":               {true, &auth.RequesterTokens{Unverified: true}, ""},
		"no automate-service":       {false, iam, "SCHEDULED_ACTIONS_DISABLED"},
		"other identity provider":   {true, &auth.RequesterTokens{}, "SCHEDULED_ACTIONS_NEED_IAM"},
		"IAM without service token": {true, &auth.RequesterTokens{IAMURL: "http://iam"}, "SCHEDULED_ACTIONS_NEED_IAM"},
	} {
		for cost, atOnce := range map[string]string{"85000.00": StatusPendingApproval, "100.00": StatusCommitted} {
			eng, _, _, clock := approvalTestFixture(t)
			scheduled := &memScheduledActions{}
			eng.ScheduledActions, eng.SchedulingRefused = scheduled, SchedulingRefusal(tc.automate, tc.tokens)
			when := clock.Add(time.Hour)
			req := ApplyRequest{ActionType: "updateBudget", Actor: bob, ScheduledAt: &when, Parameters: map[string]any{"wo": "WO-1", "cost": cost}}
			res, err := eng.Apply(t.Context(), req)
			open, lerr := eng.ListApprovals(t.Context(), "mro", "", "", 10)
			if lerr != nil {
				t.Fatal(lerr)
			}
			if tc.code == "" {
				if err != nil || res.ScheduledActionID == "" {
					t.Errorf("%s, cost %s: %+v, %v; want it scheduled", name, cost, res, err)
				}
				continue
			}
			if err == nil || apperr.As(err).Code != tc.code || len(scheduled.recs)+len(open) != 0 {
				t.Errorf("%s, cost %s: %+v, %v, %d scheduled, %d approvals; want %s and nothing stored", name, cost, res, err, len(scheduled.recs), len(open), tc.code)
			}
			req.ScheduledAt = nil
			if res, err := eng.Apply(t.Context(), req); err != nil || res.Status != atOnce {
				t.Errorf("%s, cost %s, not scheduled: %+v, %v; want %s", name, cost, res, err, atOnce)
			}
		}
	}
}
