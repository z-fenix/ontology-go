package action

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

type approvalTestCommitter struct {
	objs *fakeObjects
	runs map[string]*RunRecord
	last *CommitInput
}

func (c *approvalTestCommitter) FindByIdempotency(context.Context, string, string, string) (*PriorRun, error) {
	return nil, nil
}
func (c *approvalTestCommitter) Commit(_ context.Context, in *CommitInput) (*ApplyResult, error) {
	c.last = in
	for _, ed := range in.Edits {
		if ed.Op == objstore.OpModify {
			o := c.objs.objs[ed.Ref]
			if o == nil {
				return nil, objstore.ErrNotFound
			}
			if ed.ExpectedVersion > 0 && o.Version != ed.ExpectedVersion {
				return nil, objstore.ErrStale
			}
			for k, v := range ed.Changes {
				o.Props[k] = v
			}
			o.Version++
		}
	}
	res := *in.Result
	res.ActionRID = in.ActionRID
	res.Status = StatusCommitted
	return &res, nil
}
func (c *approvalTestCommitter) Reserve(context.Context, *CommitInput) error { return nil }
func (c *approvalTestCommitter) MarkRun(context.Context, string, string, string, string) error {
	return nil
}
func (c *approvalTestCommitter) GetRun(_ context.Context, rid string) (*RunRecord, error) {
	return c.runs[rid], nil
}

func approvalTestFixture(t *testing.T) (*Engine, *fakeObjects, *MemApprovalStore, *time.Time) {
	t.Helper()
	ont := loadOntology(t)
	ont.ActionTypes["updateBudget"] = &spec.ActionType{
		APIName:     "updateBudget",
		DisplayName: "Update WorkOrder Budget",
		Parameters: map[string]*spec.ActionParam{
			"wo":   {APIName: "wo", Type: spec.ParamType{Kind: spec.KindObjectRef, ObjectType: "WorkOrder"}, Required: true},
			"cost": {APIName: "cost", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TDecimal}, Required: true},
		},
		ParamOrder: []string{"wo", "cost"},
		Approval: &spec.ActionApproval{
			When: "cost > 50000.0",
			Stages: []spec.ApprovalStage{
				{
					Name:              "lead_review",
					DisplayName:       "Lead Review",
					Mode:              "ANY",
					RequiredApprovals: 1,
					ApproverGroups:    []string{"managers"},
					TimeoutMinutes:    30,
					OnTimeout:         "ESCALATE",
					EscalateToGroups:  []string{"directors"},
				},
				{
					Name:              "finance_quorum",
					DisplayName:       "Finance Quorum",
					Mode:              "ALL",
					RequiredApprovals: 2,
					ApproverGroups:    []string{"finance"},
					TimeoutMinutes:    60,
					OnTimeout:         "EXPIRE",
				},
			},
		},
		Rules: []spec.Rule{
			{
				Kind:   spec.RuleModify,
				Object: "{{wo}}",
				Set:    map[string]string{"estimatedCost": "{{cost}}"},
			},
		},
	}

	ms := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{
		{Type: "WorkOrder", PK: "WO-1"}: {
			Ref:     objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
			Version: 1,
			Props:   map[string]any{"workOrderId": "WO-1", "summary": "Overhaul", "status": "OPEN", "tailNumber": "B-1001", "estimatedCost": "1000.00"},
		},
	}}
	cm := &approvalTestCommitter{objs: ms, runs: map[string]*RunRecord{}}
	apStore := NewMemApprovalStore()
	clock := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	eng := &Engine{
		Ontologies: fakeOnt{ont},
		Objects:    ms,
		Authz:      authz.AllowAll{},
		Committer:  cm,
		Approvals:  apStore,
		Now:        func() time.Time { return clock },
	}
	return eng, ms, apStore, &clock
}

func TestMultiStageActionApprovalWorkflowAndOptimisticConflict(t *testing.T) {
	eng, ms, _, clock := approvalTestFixture(t)
	ctx := context.Background()
	requester := Actor{ID: "bob", OrgID: "default", Kind: ActorUser, Groups: []string{"engineer"}}

	// 1. Low-cost request (< 50000) bypasses approval and commits immediately.
	res, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "updateBudget",
		Parameters: map[string]any{"wo": "WO-1", "cost": "2500.00"},
		Actor:      requester,
	})
	if err != nil {
		t.Fatalf("low-cost apply failed: %v", err)
	}
	if res.Status != StatusCommitted || ms.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Version != 2 {
		t.Fatalf("low-cost apply did not commit directly: res=%+v", res)
	}

	// 2. High-cost request (> 50000) queues PENDING_APPROVAL without modifying WO-1.
	res, err = eng.Apply(ctx, ApplyRequest{
		ActionType: "updateBudget",
		Parameters: map[string]any{"wo": "WO-1", "cost": "85000.00"},
		Actor:      requester,
	})
	if err != nil {
		t.Fatalf("high-cost apply failed: %v", err)
	}
	if res.Status != StatusPendingApproval || res.ApprovalID == "" || res.ApprovalRID == "" {
		t.Fatalf("expected PENDING_APPROVAL, got %+v", res)
	}
	if got := fmt.Sprint(ms.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Props["estimatedCost"]); got != "2500.00" && got != "2500" {
		t.Fatalf("object should not have been mutated while pending approval: got %q", got)
	}

	// 3. Unauthorized user cannot approve Stage 0.
	_, err = eng.DecideApproval(ctx, "mro", res.ApprovalID, requester, "APPROVE", "self")
	if apperr.As(err).Code != "APPROVAL_FORBIDDEN" {
		t.Fatalf("expected APPROVAL_FORBIDDEN, got %v", err)
	}

	// 4. Advance clock past Stage 0 timeout (30m) -> escalates to "directors".
	*clock = clock.Add(45 * time.Minute)
	director := Actor{ID: "diana", OrgID: "default", Kind: ActorUser, Groups: []string{"directors"}}
	decRes, err := eng.DecideApproval(ctx, "mro", res.ApprovalID, director, "APPROVE", "approved on escalation")
	if err != nil {
		t.Fatalf("director escalated approve failed: %v", err)
	}
	if decRes.Request.Status != StatusPendingApproval || decRes.Request.CurrentStage != 1 {
		t.Fatalf("expected advance to stage 1, got %+v", decRes.Request)
	}

	// 5. Stage 1 requires 2 finance approvals; double-vote by same user is blocked.
	fin1 := Actor{ID: "carol", OrgID: "default", Kind: ActorUser, Groups: []string{"finance"}}
	fin2 := Actor{ID: "dave", OrgID: "default", Kind: ActorUser, Groups: []string{"finance"}}
	decRes, err = eng.DecideApproval(ctx, "mro", res.ApprovalID, fin1, "APPROVE", "ok 1")
	if err != nil || decRes.Request.Status != StatusPendingApproval {
		t.Fatalf("first finance vote failed: res=%+v err=%v", decRes, err)
	}
	if _, err := eng.DecideApproval(ctx, "mro", res.ApprovalID, fin1, "APPROVE", "dup"); apperr.As(err).Code != "ALREADY_DECIDED" {
		t.Fatalf("expected ALREADY_DECIDED on double vote, got %v", err)
	}

	// 6. Second finance approval triggers final execution & commits WO-1 to 85000.00 (v3).
	decRes, err = eng.DecideApproval(ctx, "mro", res.ApprovalID, fin2, "APPROVE", "ok 2")
	if err != nil {
		t.Fatalf("final finance approval failed: %v", err)
	}
	if decRes.Request.Status != ApprovalApplied || decRes.ApplyResult == nil || decRes.ApplyResult.Status != StatusCommitted {
		t.Fatalf("expected APPLIED + COMMITTED, got %+v", decRes)
	}
	if got := fmt.Sprint(ms.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Props["estimatedCost"]); got != "85000.00" && got != "85000" {
		t.Fatalf("WO-1 estimatedCost not updated: got %q (%+v)", got, ms.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Props)
	}

	// 7. Optimistic baseline conflict detection: submit another high-cost request, mutate WO-1 while pending, then approve.
	res2, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "updateBudget",
		Parameters: map[string]any{"wo": "WO-1", "cost": "99000.00"},
		Actor:      requester,
	})
	if err != nil || res2.Status != StatusPendingApproval {
		t.Fatalf("second pending approval failed: %+v, %v", res2, err)
	}
	// Concurrent mutation bumps WO-1 version while request is awaiting approval.
	ms.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Version++

	mgr := Actor{ID: "eve", OrgID: "default", Kind: ActorUser, Groups: []string{"managers"}}
	if _, err := eng.DecideApproval(ctx, "mro", res2.ApprovalID, mgr, "APPROVE", "ok"); err != nil {
		t.Fatalf("stage 0 approve: %v", err)
	}
	if _, err := eng.DecideApproval(ctx, "mro", res2.ApprovalID, fin1, "APPROVE", "ok"); err != nil {
		t.Fatalf("stage 1 approve 1: %v", err)
	}
	_, err = eng.DecideApproval(ctx, "mro", res2.ApprovalID, fin2, "APPROVE", "ok")
	if apperr.As(err).Code != "APPROVAL_VERSION_CONFLICT" {
		t.Fatalf("expected APPROVAL_VERSION_CONFLICT, got %v", err)
	}
	ar2, _ := eng.GetApproval(ctx, "mro", res2.ApprovalID)
	if ar2.Status != ApprovalConflict {
		t.Fatalf("expected approval request status CONFLICT, got %s", ar2.Status)
	}
}

func TestActionApprovalRejectAndExpire(t *testing.T) {
	eng, _, _, clock := approvalTestFixture(t)
	ctx := context.Background()
	requester := Actor{ID: "bob", OrgID: "default", Kind: ActorUser}
	mgr := Actor{ID: "eve", OrgID: "default", Kind: ActorUser, Groups: []string{"managers"}}

	// Reject flow
	res, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "updateBudget",
		Parameters: map[string]any{"wo": "WO-1", "cost": "70000.00"},
		Actor:      requester,
	})
	if err != nil {
		t.Fatal(err)
	}
	dec, err := eng.DecideApproval(ctx, "mro", res.ApprovalID, mgr, "REJECT", "too expensive")
	if err != nil || dec.Request.Status != ApprovalRejected {
		t.Fatalf("expected REJECTED, got %+v err=%v", dec, err)
	}

	// Stage 1 EXPIRE flow
	res2, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "updateBudget",
		Parameters: map[string]any{"wo": "WO-1", "cost": "72000.00"},
		Actor:      requester,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.DecideApproval(ctx, "mro", res2.ApprovalID, mgr, "APPROVE", "ok"); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(90 * time.Minute)
	ar, err := eng.GetApproval(ctx, "mro", res2.ApprovalID)
	if err != nil || ar.Status != ApprovalExpired {
		t.Fatalf("expected EXPIRED after stage 1 timeout, got %+v err=%v", ar, err)
	}
}

// An automation asks for approval like a person does: once per occasion. What the approved action changes still
// counts as caused by the automation.
func TestAutomationsAskForApprovalOnce(t *testing.T) {
	eng, ms, store, _ := approvalTestFixture(t)
	ctx := t.Context()
	at := eng.Ontologies.(fakeOnt).o.ActionTypes["updateBudget"]
	at.Approval.Stages = at.Approval.Stages[:1]
	eng.RequesterToken = func(context.Context, string) (string, error) {
		t.Error("asked for a token of an automation, which has no account")
		return "", auth.ErrRequesterRefused
	}
	ask := func(key, cost string) (*ApplyResult, error) {
		return eng.Apply(ctx, ApplyRequest{ActionType: "updateBudget", Actor: AutomationActor("budgetWatch"), IdempotencyKey: key, CausalDepth: 2,
			Parameters: map[string]any{"wo": "WO-1", "cost": cost}})
	}
	first, err := ask("outbox-7", "85000.00")
	if err != nil || first.Status != StatusPendingApproval {
		t.Fatalf("first call: %+v, %v", first, err)
	}
	again, err := ask("outbox-7", "85000.00")
	if err != nil || again.Status != StatusPendingApproval || again.ApprovalID != first.ApprovalID {
		t.Errorf("the same occasion again: %+v, %v, want request %s", again, err, first.ApprovalID)
	}
	if _, err := ask("outbox-7", "99000.00"); apperr.As(err).Code != "IDEMPOTENCY_KEY_REUSED" {
		t.Errorf("the same key for something else: %v", err)
	}
	other, err := ask("outbox-8", "85000.00")
	if err != nil || other.ApprovalID == first.ApprovalID {
		t.Errorf("another occasion: %+v, %v, want a request of its own", other, err)
	}
	if n := len(store.reqs); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}

	res, err := eng.DecideApproval(ctx, "mro", first.ApprovalID, member("eve", "managers"), "APPROVE", "")
	if err != nil || res.Request.Status != ApprovalApplied {
		t.Fatalf("approve: %+v, %v", res, err)
	}
	if got := ms.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Props["estimatedCost"]; fmt.Sprint(got) != "85000" {
		t.Errorf("cost after the approval = %v", got)
	}
	in := eng.Committer.(*approvalTestCommitter).last
	if in == nil || in.CausalDepth != 2 || in.Actor.ID != "automate:budgetWatch" {
		t.Errorf("committed %+v, want the automation as actor and its depth", in)
	}
}
