//go:build integration

package action

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type staticOntForSched struct{ ont *spec.CompiledOntology }

func (s staticOntForSched) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }
func (s staticOntForSched) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestIntegrationScheduledActionsApprovalCancelAndConflict(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	ontName := "sched_it_" + suffix
	orgA := "org_sa_a_" + suffix
	orgB := "org_sa_b_" + suffix

	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(fmt.Sprintf("ontology:\n  apiName: %s\n  displayName: Scheduled Actions Test\n", ontName))},
		"objects/wo.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      status: { type: string, required: true }
    stateMachine:
      property: status
      initial: OPEN
      transitions:
        - from: OPEN
          to: IN_PROGRESS
        - from: OPEN
          to: CLOSED
        - from: IN_PROGRESS
          to: CLOSED
`)},
		"actions/wo.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: createWO
    parameters:
      id: { type: string, required: true }
      title: { type: string, required: true }
    rules:
      - createObject:
          objectType: WorkOrder
          set:
            id: "{{id}}"
            title: "{{title}}"
            status: "OPEN"
  - apiName: closeWO
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
      title: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{wo}}"
          set:
            title: "{{title}}"
            status: "CLOSED"
  - apiName: approvedCloseWO
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
      title: { type: string, required: true }
    approval:
      stages:
        - name: lead-review
          approverGroups: ["approvers"]
          minApprovals: 1
    rules:
      - modifyObject:
          object: "{{wo}}"
          set:
            title: "{{title}}"
            status: "CLOSED"
`)},
	}
	loaded, d1 := spec.LoadFS(files, ".")
	if d1.HasErrors(false) {
		t.Fatalf("LoadFS: %v", d1)
	}
	ont, d2 := spec.Compile(loaded)
	if d2.HasErrors(false) {
		t.Fatalf("Compile: %v", d2)
	}
	ont.Version = 1

	stmts, err := objstore.PlanDDL(nil, ont)
	if err != nil {
		t.Fatalf("PlanDDL: %v", err)
	}
	for _, st := range stmts {
		if _, err := pool.Exec(ctx, st); err != nil {
			t.Fatalf("DDL %s: %v", st, err)
		}
	}

	now := time.Now().UTC()
	store := objstore.New(pool)
	committer := NewPGCommitter(pool, store)
	schedStore := &PGScheduledActionStore{DB: pool}
	eng := &Engine{
		Ontologies:       staticOntForSched{ont: ont},
		Objects:          store,
		Authz:            authz.AllowAll{},
		Committer:        committer,
		Approvals:        &PGApprovalStore{DB: pool},
		ScheduledActions: schedStore,
		Now:              func() time.Time { return now },
	}

	orgACtx := tenant.WithOrg(ctx, orgA)
	orgBCtx := tenant.WithOrg(ctx, orgB)
	alice := Actor{ID: "alice", OrgID: orgA, Kind: ActorUser, Groups: []string{"ops"}}
	bobApprover := Actor{ID: "bob", OrgID: orgA, Kind: ActorUser, Groups: []string{"approvers"}}

	// Seed 3 WorkOrders
	for _, id := range []string{"WO-CANCEL", "WO-APPROVE", "WO-CONFLICT"} {
		if _, err := eng.Apply(orgACtx, ApplyRequest{
			ActionType: "createWO", Actor: alice,
			Parameters: map[string]any{"id": id, "title": "Initial " + id},
		}); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}

	// 1. Past scheduledAt rejected with 400 INVALID_SCHEDULED_AT
	past := now.Add(-1 * time.Minute)
	if _, err := eng.Apply(orgACtx, ApplyRequest{
		ActionType: "closeWO", Actor: alice, ScheduledAt: &past,
		Parameters: map[string]any{"wo": "WO-CANCEL", "title": "Past"},
	}); err == nil || apperr.As(err).HTTPStatus != http.StatusBadRequest || apperr.As(err).Code != "INVALID_SCHEDULED_AT" {
		t.Fatalf("expected 400 INVALID_SCHEDULED_AT, got %v", err)
	}

	// 2. Direct schedule -> SCHEDULED -> list (RLS isolated) -> cancel -> CANCELLED
	future := now.Add(10 * time.Minute)
	resCancel, err := eng.Apply(orgACtx, ApplyRequest{
		ActionType: "closeWO", Actor: alice, ScheduledAt: &future,
		Parameters: map[string]any{"wo": "WO-CANCEL", "title": "Will Cancel"},
	})
	if err != nil || resCancel.Status != StatusScheduled || resCancel.ScheduledActionID == "" {
		t.Fatalf("expected SCHEDULED result, got res=%+v err=%v", resCancel, err)
	}
	listB, err := eng.ListScheduledActions(orgBCtx, ontName, Actor{ID: "alice", OrgID: orgB, Kind: ActorUser, Roles: []string{"platform_admin"}}, "", 20)
	if err != nil || len(listB) != 0 {
		t.Fatalf("expected 0 scheduled actions for orgB (strict RLS), got %d err=%v", len(listB), err)
	}
	cancelled, err := eng.CancelScheduledAction(orgACtx, ontName, resCancel.ScheduledActionID, alice, "changed mind")
	if err != nil || cancelled.Status != ScheduledStatusCancelled || cancelled.CancelledBy != "alice" {
		t.Fatalf("expected CANCELLED, got %+v err=%v", cancelled, err)
	}

	// 3. Approval-gated scheduledAction: PENDING_APPROVAL -> final APPROVE transitions to SCHEDULED (NOT executed early!) -> due worker commits!
	resApr, err := eng.Apply(orgACtx, ApplyRequest{
		ActionType: "approvedCloseWO", Actor: alice, ScheduledAt: &future,
		Parameters: map[string]any{"wo": "WO-APPROVE", "title": "Scheduled Approved Close"},
	})
	if err != nil || resApr.Status != StatusPendingApproval || resApr.ApprovalID == "" || resApr.ScheduledActionID == "" {
		t.Fatalf("expected PENDING_APPROVAL with scheduledActionId, got res=%+v err=%v", resApr, err)
	}
	decRes, err := eng.DecideApproval(orgACtx, ontName, resApr.ApprovalID, bobApprover, "APPROVE", "looks good")
	if err != nil || decRes.ApplyResult == nil || decRes.ApplyResult.Status != StatusScheduled {
		t.Fatalf("expected final approval to transition to SCHEDULED (not immediate commit), got %+v err=%v", decRes, err)
	}
	// Verify WO-APPROVE is STILL OPEN before scheduledAt!
	objsBefore, _ := store.GetMany(orgACtx, ont, []objstore.ObjectRef{{Type: "WorkOrder", PK: "WO-APPROVE"}})
	if objsBefore[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-APPROVE"}].Props["status"] != "OPEN" {
		t.Fatalf("expected WO-APPROVE to remain OPEN until scheduledAt")
	}

	// 4. Optimistic lock conflict: schedule closeWO on WO-CONFLICT, concurrently mutate WO-CONFLICT, then run due worker -> FAILED_CONFLICT!
	resConf, err := eng.Apply(orgACtx, ApplyRequest{
		ActionType: "closeWO", Actor: alice, ScheduledAt: &future,
		Parameters: map[string]any{"wo": "WO-CONFLICT", "title": "Stale Close"},
	})
	if err != nil || resConf.Status != StatusScheduled {
		t.Fatalf("schedule WO-CONFLICT: %v", err)
	}
	// Concurrent edit bumps _version on WO-CONFLICT
	if _, err := eng.Apply(orgACtx, ApplyRequest{
		ActionType: "closeWO", Actor: alice,
		Parameters: map[string]any{"wo": "WO-CONFLICT", "title": "Concurrent Winner"},
	}); err != nil {
		t.Fatalf("concurrent edit on WO-CONFLICT: %v", err)
	}

	// Advance clock past scheduledAt and run ScheduledActionWorker
	now = future.Add(1 * time.Minute)
	worker := &ScheduledActionWorker{
		Engine:    eng,
		Requester: PresentRequester(&auth.RequesterTokens{Unverified: true}),
		Ontology:  ontName,
		Now:       func() time.Time { return now },
	}
	processed, err := worker.ProcessDueOnce(orgACtx)
	if err != nil || processed != 2 {
		t.Fatalf("expected 2 due scheduled actions processed, got %d err=%v", processed, err)
	}
	saApproved, _ := schedStore.Get(orgACtx, ontName, resApr.ScheduledActionID)
	if saApproved == nil || saApproved.Status != ScheduledStatusCommitted || saApproved.ActionRunID == "" {
		t.Fatalf("expected WO-APPROVE scheduled action COMMITTED, got %+v", saApproved)
	}
	objsAfter, _ := store.GetMany(orgACtx, ont, []objstore.ObjectRef{{Type: "WorkOrder", PK: "WO-APPROVE"}})
	if objsAfter[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-APPROVE"}].Props["status"] != "CLOSED" {
		t.Fatalf("expected WO-APPROVE CLOSED after scheduled execution")
	}

	saConflict, _ := schedStore.Get(orgACtx, ontName, resConf.ScheduledActionID)
	if saConflict == nil || saConflict.Status != ScheduledStatusFailedConflict {
		t.Fatalf("expected WO-CONFLICT scheduled action FAILED_CONFLICT (never overwrite!), got %+v", saConflict)
	}
	objsConf, _ := store.GetMany(orgACtx, ont, []objstore.ObjectRef{{Type: "WorkOrder", PK: "WO-CONFLICT"}})
	if objsConf[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-CONFLICT"}].Props["title"] != "Concurrent Winner" {
		t.Fatalf("expected WO-CONFLICT title preserved as 'Concurrent Winner', got %v", objsConf[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-CONFLICT"}].Props["title"])
	}
}
