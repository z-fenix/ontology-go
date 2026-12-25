package action

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

type statefulCommitter struct {
	fakeCommitter
	store *fakeObjects
}

func (c *statefulCommitter) Commit(ctx context.Context, in *CommitInput) (*ApplyResult, error) {
	res, err := c.fakeCommitter.Commit(ctx, in)
	if err != nil {
		return nil, err
	}
	for _, ed := range in.Edits {
		switch ed.Op {
		case objstore.OpCreate:
			props := cloneAnyMap(ed.Changes)
			if props == nil {
				props = map[string]any{}
			}
			if ot := in.Ontology.ObjectTypes[ed.Ref.Type]; ot != nil {
				props[ot.PrimaryKey] = ed.Ref.PK
			}
			c.store.objs[ed.Ref] = &objstore.Object{Ref: ed.Ref, RID: "ri.obj." + ed.Ref.PK, Version: 1, Props: props}
		case objstore.OpModify:
			if cur := c.store.objs[ed.Ref]; cur != nil {
				for k, v := range ed.Changes {
					cur.Props[k] = v
				}
				cur.Version++
			}
		case objstore.OpDelete:
			delete(c.store.objs, ed.Ref)
		}
	}
	return res, nil
}

func compileKineticOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	fs := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: kinetic_ops
  displayName: Kinetic Operations
`)},
		"webhooks.yaml": {Data: []byte(`
webhooks:
  - name: notify_erp
    method: POST
    auth: { type: none }
    url: "https://erp.example.local/orders/{{order.id}}"
    body:
      id: "{{order.id}}"
      priority: "{{order.priority}}"
      status: "{{order.status}}"
      notes: "{{order.notes}}"
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Department
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      managerId: { type: string }
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: title
    stateMachine:
      property: status
      initial: OPEN
      terminalStates: [CLOSED, CANCELLED]
      enforceOnSync: BLOCK
      transitions:
        - from: OPEN
          to: ASSIGNED
          allowedActions: [assignWorkOrder]
        - from: ASSIGNED
          to: IN_PROGRESS
          allowedActions: [updateWorkOrderStatus]
        - from: [ASSIGNED, IN_PROGRESS]
          to: CLOSED
          allowedActions: [updateWorkOrderStatus]
        - from: [OPEN, ASSIGNED]
          to: CANCELLED
          allowedActions: [cancelWorkOrder]
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      priority: { type: string }
      notes: { type: string }
      ownerId: { type: string }
      departmentId: { type: string }
      status:
        type: string
        required: true
        constraints:
          enum: [OPEN, ASSIGNED, IN_PROGRESS, CLOSED, CANCELLED]
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: workOrderDepartment
    from: { objectType: WorkOrder, apiName: department, cardinality: ONE }
    to: { objectType: Department, apiName: workOrders, cardinality: MANY }
    foreignKey:
      on: WorkOrder
      property: departmentId
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: createWorkOrder
    displayName: Create Work Order
    parameters:
      id: { type: string, required: true }
      title: { type: string, required: true }
      status: { type: string, required: true }
    rules:
      - createObject:
          objectType: WorkOrder
          set:
            id: "{{id}}"
            title: "{{title}}"
            status: "{{status}}"
            priority: "NORMAL"
            notes: ""
  - apiName: assignWorkOrder
    displayName: Assign Work Order
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
      notes: { type: string, required: true }
    submissionCriteria:
      - expr: 'order.status == "OPEN"'
        message: "Order must be OPEN to assign"
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            status: ASSIGNED
            notes: "{{notes}}"
    sideEffects:
      - webhook: notify_erp
        mode: SIDE_EFFECT
  - apiName: updateWorkOrderStatus
    displayName: Update Work Order Status
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
      nextStatus: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            status: "{{nextStatus}}"
  - apiName: updateWorkOrderNotes
    displayName: Update Notes
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
      notes: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            notes: "{{notes}}"
    sideEffects:
      - webhook: notify_erp
        mode: SIDE_EFFECT
  - apiName: cancelWorkOrder
    displayName: Cancel Work Order
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            status: CANCELLED
  - apiName: expediteWorkOrder
    displayName: Expedite Work Order
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
      priority: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            priority: "{{priority}}"
    approval:
      stages:
        - name: dept_manager_review
          approverFromProperty: order.department.managerId
`)},
	}
	files, diags := spec.LoadFS(fs, ".")
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS: %v", diags)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("Compile: %v", cdiags)
	}
	ont.Version = 1
	return ont
}

func TestStateMachineRuntimeEnforcementAndScenarioMultiStepCommit(t *testing.T) {
	ont := compileKineticOntology(t)
	objects := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{}}
	committer := &statefulCommitter{store: objects}
	scenarios := objstore.NewMemScenarioStore()
	eng := &Engine{
		Ontologies: fakeOnt{o: ont},
		Objects:    objects,
		Authz:      fakeAuthz{},
		Committer:  committer,
		Scenarios:  scenarios,
	}
	ctx := tenant.WithOrg(context.Background(), "org-sm")
	alice := Actor{ID: "alice", OrgID: "org-sm", Kind: ActorUser}

	// 1. Creating an object in a non-initial state fails with 409 INVALID_STATE_TRANSITION.
	_, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "createWorkOrder",
		Parameters: map[string]any{"id": "WO-BAD", "title": "Bad Init", "status": "ASSIGNED"},
		Actor:      alice,
		Mode:       ModeApply,
	})
	if err == nil || apperr.As(err).Code != "INVALID_STATE_TRANSITION" || apperr.As(err).HTTPStatus != http.StatusConflict {
		t.Fatalf("expected 409 INVALID_STATE_TRANSITION for wrong initial state, got %v", err)
	}

	// 2. Creating an object in initial state OPEN succeeds.
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "createWorkOrder",
		Parameters: map[string]any{"id": "WO-1", "title": "Inspect Valve", "status": "OPEN"},
		Actor:      alice,
		Mode:       ModeApply,
	}); err != nil {
		t.Fatalf("createWorkOrder OPEN: %v", err)
	}

	// 3. Disallowed direct jump OPEN -> CLOSED via updateWorkOrderStatus fails with 409 INVALID_STATE_TRANSITION.
	_, err = eng.Apply(ctx, ApplyRequest{
		ActionType: "updateWorkOrderStatus",
		Parameters: map[string]any{"order": "WO-1", "nextStatus": "CLOSED"},
		Actor:      alice,
		Mode:       ModeApply,
	})
	if err == nil || apperr.As(err).Code != "INVALID_STATE_TRANSITION" {
		t.Fatalf("expected INVALID_STATE_TRANSITION for OPEN -> CLOSED, got %v", err)
	}

	// 4. Wrong action attempting OPEN -> ASSIGNED fails (updateWorkOrderStatus not in allowedActions).
	_, err = eng.Apply(ctx, ApplyRequest{
		ActionType: "updateWorkOrderStatus",
		Parameters: map[string]any{"order": "WO-1", "nextStatus": "ASSIGNED"},
		Actor:      alice,
		Mode:       ModeApply,
	})
	if err == nil || apperr.As(err).Code != "INVALID_STATE_TRANSITION" {
		t.Fatalf("expected INVALID_STATE_TRANSITION for wrong action, got %v", err)
	}

	// 5. Multi-step valid transition inside a CoW Scenario (OPEN -> ASSIGNED -> IN_PROGRESS) commits cleanly!
	sc, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "MultiStep SM"})
	if err != nil {
		t.Fatalf("CreateScenario: %v", err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "assignWorkOrder",
		Parameters: map[string]any{"order": "WO-1", "notes": "Assigned to team A"},
		ScenarioID: sc.ScenarioID,
		Actor:      alice,
		Mode:       ModeApply,
	}); err != nil {
		t.Fatalf("scenario step 1 assignWorkOrder: %v", err)
	}
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "updateWorkOrderStatus",
		Parameters: map[string]any{"order": "WO-1", "nextStatus": "IN_PROGRESS"},
		ScenarioID: sc.ScenarioID,
		Actor:      alice,
		Mode:       ModeApply,
	}); err != nil {
		t.Fatalf("scenario step 2 updateWorkOrderStatus: %v", err)
	}
	if _, err := eng.CommitScenario(ctx, ont.APIName, sc.ScenarioID, alice); err != nil {
		t.Fatalf("CommitScenario multi-step state machine: %v", err)
	}
	cur := objects.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}]
	if cur.Props["status"] != "IN_PROGRESS" {
		t.Fatalf("expected WO-1 status IN_PROGRESS after commit, got %v", cur.Props["status"])
	}

	// 6. Transition to terminal state CLOSED, then verify departing CLOSED is rejected.
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "updateWorkOrderStatus",
		Parameters: map[string]any{"order": "WO-1", "nextStatus": "CLOSED"},
		Actor:      alice,
		Mode:       ModeApply,
	}); err != nil {
		t.Fatalf("IN_PROGRESS -> CLOSED: %v", err)
	}
	_, err = eng.Apply(ctx, ApplyRequest{
		ActionType: "cancelWorkOrder",
		Parameters: map[string]any{"order": "WO-1"},
		Actor:      alice,
		Mode:       ModeApply,
	})
	if err == nil || apperr.As(err).Code != "INVALID_STATE_TRANSITION" {
		t.Fatalf("expected INVALID_STATE_TRANSITION departing terminal CLOSED, got %v", err)
	}
}

func TestCollaborativeScenarioSharesForkAndThreeWayRebase(t *testing.T) {
	ont := compileKineticOntology(t)
	objects := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{
		{Type: "WorkOrder", PK: "WO-10"}: {
			Ref:     objstore.ObjectRef{Type: "WorkOrder", PK: "WO-10"},
			RID:     "ri.obj.wo.10",
			Version: 1,
			Props: map[string]any{
				"id":       "WO-10",
				"title":    "Pump Overhaul",
				"priority": "NORMAL",
				"notes":    "initial",
				"status":   "OPEN",
			},
		},
	}}
	committer := &statefulCommitter{store: objects}
	scenarios := objstore.NewMemScenarioStore()
	eng := &Engine{
		Ontologies: fakeOnt{o: ont},
		Objects:    objects,
		Authz:      fakeAuthz{},
		Committer:  committer,
		Scenarios:  scenarios,
		Webhooks:   webhook.NewExecutor(nil, nil),
	}
	ctx := tenant.WithOrg(context.Background(), "org-collab")
	alice := Actor{ID: "alice", OrgID: "org-collab", Kind: ActorUser}
	bob := Actor{ID: "bob", OrgID: "org-collab", Kind: ActorUser}
	carol := Actor{ID: "carol", OrgID: "org-collab", Kind: ActorUser}

	// 1. Alice creates scenario, shares VIEWER to carol and CONTRIBUTOR to bob.
	sc, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "Q4 Plan"})
	if err != nil {
		t.Fatalf("CreateScenario: %v", err)
	}
	if _, _, err := eng.UpsertScenarioShare(ctx, ont.APIName, sc.ScenarioID, alice, UpsertScenarioShareRequest{
		SubjectType: "USER", SubjectID: "carol", Role: objstore.ScenarioRoleViewer,
	}); err != nil {
		t.Fatalf("share viewer carol: %v", err)
	}
	if _, _, err := eng.UpsertScenarioShare(ctx, ont.APIName, sc.ScenarioID, alice, UpsertScenarioShareRequest{
		SubjectType: "USER", SubjectID: "bob", Role: objstore.ScenarioRoleContributor,
	}); err != nil {
		t.Fatalf("share contributor bob: %v", err)
	}

	// Carol (VIEWER) can read detail, cannot apply (403 SCENARIO_PERMISSION_DENIED).
	if det, err := eng.GetScenarioDetail(ctx, ont.APIName, sc.ScenarioID, carol); err != nil || det.CallerRole != objstore.ScenarioRoleViewer {
		t.Fatalf("carol GetScenarioDetail: err=%v det=%+v", err, det)
	}
	_, err = eng.Apply(ctx, ApplyRequest{
		ActionType: "updateWorkOrderNotes",
		Parameters: map[string]any{"order": "WO-10", "notes": "carol-edit"},
		ScenarioID: sc.ScenarioID,
		Actor:      carol,
		Mode:       ModeApply,
	})
	if err == nil || apperr.As(err).Code != "SCENARIO_PERMISSION_DENIED" {
		t.Fatalf("expected 403 SCENARIO_PERMISSION_DENIED for VIEWER apply, got %v", err)
	}

	// Bob (CONTRIBUTOR) appends updateWorkOrderNotes, cannot commit (OWNER required).
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "updateWorkOrderNotes",
		Parameters: map[string]any{"order": "WO-10", "notes": "scenario-notes"},
		ScenarioID: sc.ScenarioID,
		Actor:      bob,
		Mode:       ModeApply,
	}); err != nil {
		t.Fatalf("bob contributor apply: %v", err)
	}
	if _, err := eng.CommitScenario(ctx, ont.APIName, sc.ScenarioID, bob); err == nil || apperr.As(err).Code != "SCENARIO_PERMISSION_DENIED" {
		t.Fatalf("expected 403 SCENARIO_PERMISSION_DENIED for CONTRIBUTOR commit, got %v", err)
	}

	// 2. Carol forks Alice's scenario and compares parent vs fork cleanly.
	forked, err := eng.ForkScenario(ctx, ont.APIName, sc.ScenarioID, carol, ForkScenarioRequest{Name: "Carol Fork"})
	if err != nil {
		t.Fatalf("ForkScenario: %v", err)
	}
	if forked.ParentScenarioID != sc.ScenarioID || forked.CreatedBy != "carol" {
		t.Fatalf("unexpected fork meta: %+v", forked)
	}

	// 3. Baseline advances on a NON-OVERLAPPING property (priority: NORMAL -> HIGH, version 1 -> 2).
	objects.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-10"}].Props["priority"] = "HIGH"
	objects.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-10"}].Version = 2

	// Direct commit fails with 409 STALE_OBJECT.
	if _, err := eng.CommitScenario(ctx, ont.APIName, sc.ScenarioID, alice); err == nil || apperr.As(err).Code != "STALE_OBJECT" {
		t.Fatalf("expected 409 STALE_OBJECT before rebase, got %v", err)
	}

	// 3-Way Rebase fast-forwards priority=HIGH while preserving scenario notes="scenario-notes"
	// AND re-renders PlannedEffects webhook payload with priority="HIGH"!
	rebased, err := eng.RebaseScenario(ctx, ont.APIName, sc.ScenarioID, alice, RebaseScenarioRequest{})
	if err != nil {
		t.Fatalf("fast-forward RebaseScenario: %v", err)
	}
	if rebased.RebasedObjects != 1 || rebased.FastForwardedProperties < 1 {
		t.Fatalf("unexpected fast-forward counts: %+v", rebased)
	}
	if len(rebased.Scenario.PendingEffects) != 1 || rebased.Scenario.PendingEffects[0].Request.Body["priority"] != "HIGH" {
		t.Fatalf("expected re-rendered PlannedEffects body to contain priority=HIGH, got %+v", rebased.Scenario.PendingEffects)
	}

	// 4. Now baseline advances on the SAME property (notes: "initial" -> "baseline-notes", version 2 -> 3) -> 409 REBASE_CONFLICT!
	objects.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-10"}].Props["notes"] = "baseline-notes"
	objects.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-10"}].Version = 3
	_, err = eng.RebaseScenario(ctx, ont.APIName, sc.ScenarioID, alice, RebaseScenarioRequest{})
	if err == nil || apperr.As(err).Code != "REBASE_CONFLICT" {
		t.Fatalf("expected 409 REBASE_CONFLICT, got %v", err)
	}

	// Resolve with SET_VALUE -> succeeds and commits cleanly!
	resolved, err := eng.RebaseScenario(ctx, ont.APIName, sc.ScenarioID, alice, RebaseScenarioRequest{
		Resolutions: []RebaseResolution{{
			ObjectType: "WorkOrder", ObjectPK: "WO-10", Property: "notes", Strategy: "SET_VALUE", Value: "merged-notes",
		}},
	})
	if err != nil {
		t.Fatalf("resolved RebaseScenario: %v", err)
	}
	if resolved.ResolvedConflicts != 1 {
		t.Fatalf("expected ResolvedConflicts=1, got %d", resolved.ResolvedConflicts)
	}
	if _, err := eng.CommitScenario(ctx, ont.APIName, sc.ScenarioID, alice); err != nil {
		t.Fatalf("CommitScenario after rebase: %v", err)
	}
	finalObj := objects.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-10"}]
	if finalObj.Props["notes"] != "merged-notes" || finalObj.Props["priority"] != "HIGH" {
		t.Fatalf("unexpected final baseline props after commit: %+v", finalObj.Props)
	}

	// 5. Rebase criteria violation: fork has assignWorkOrder (requires status==OPEN); baseline moves WO-10 -> CANCELLED -> 409 REBASE_CRITERIA_VIOLATED!
	sc2, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "Criteria Fail Sandbox"})
	if err != nil {
		t.Fatalf("CreateScenario sc2: %v", err)
	}
	objects.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-20"}] = &objstore.Object{
		Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-20"}, RID: "ri.obj.wo.20", Version: 1,
		Props: map[string]any{"id": "WO-20", "title": "Valve", "status": "OPEN", "priority": "NORMAL", "notes": "init"},
	}
	if _, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "assignWorkOrder",
		Parameters: map[string]any{"order": "WO-20", "notes": "assign"},
		ScenarioID: sc2.ScenarioID,
		Actor:      alice,
		Mode:       ModeApply,
	}); err != nil {
		t.Fatalf("sc2 assignWorkOrder: %v", err)
	}
	// Baseline cancels WO-20 while keeping notes unchanged.
	objects.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-20"}].Props["status"] = "CANCELLED"
	objects.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-20"}].Version = 2
	// Even if caller resolves the status property conflict with KEEP_SCENARIO, step 1 submissionCriteria (`order.status == "OPEN"`) fails!
	_, err = eng.RebaseScenario(ctx, ont.APIName, sc2.ScenarioID, alice, RebaseScenarioRequest{
		Resolutions: []RebaseResolution{{
			ObjectType: "WorkOrder", ObjectPK: "WO-20", Property: "status", Strategy: "KEEP_SCENARIO",
		}},
	})
	if err == nil || apperr.As(err).Code != "REBASE_CRITERIA_VIOLATED" {
		t.Fatalf("expected 409 REBASE_CRITERIA_VIOLATED when baseline cancelled order, got %v", err)
	}
}

func TestApproverFromPropertyAndSingleHopVacationDelegation(t *testing.T) {
	ont := compileKineticOntology(t)
	objects := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{
		{Type: "Department", PK: "DEPT-1"}: {
			Ref: objstore.ObjectRef{Type: "Department", PK: "DEPT-1"}, RID: "ri.obj.dept.1", Version: 1,
			Props: map[string]any{"id": "DEPT-1", "name": "Ops", "managerId": "mgr_chen"},
		},
		{Type: "WorkOrder", PK: "WO-30"}: {
			Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-30"}, RID: "ri.obj.wo.30", Version: 1,
			Props: map[string]any{"id": "WO-30", "title": "Motor", "status": "OPEN", "priority": "NORMAL", "departmentId": "DEPT-1"},
		},
	}}
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	committer := &statefulCommitter{store: objects}
	eng := &Engine{
		Ontologies:  fakeOnt{o: ont},
		Objects:     objects,
		Authz:       fakeAuthz{},
		Committer:   committer,
		Approvals:   NewMemApprovalStore(),
		Delegations: NewMemApprovalDelegationStore(),
		Now:         func() time.Time { return now },
	}
	ctx := tenant.WithOrg(context.Background(), "org-del")
	requester := Actor{ID: "alice", OrgID: "org-del", Kind: ActorUser}
	mgr := Actor{ID: "mgr_chen", OrgID: "org-del", Kind: ActorUser}
	deputy := Actor{ID: "deputy_li", OrgID: "org-del", Kind: ActorUser}
	third := Actor{ID: "third_wang", OrgID: "org-del", Kind: ActorUser}

	// 1. Submit expediteWorkOrder -> resolves 1-hop FK order.department.managerId = mgr_chen!
	res, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "expediteWorkOrder",
		Parameters: map[string]any{"order": "WO-30", "priority": "URGENT"},
		Actor:      requester,
		Mode:       ModeApply,
	})
	if err != nil || res.Status != StatusPendingApproval {
		t.Fatalf("expected PENDING_APPROVAL, got res=%+v err=%v", res, err)
	}
	ar, err := eng.GetApproval(ctx, ont.APIName, res.ApprovalID)
	if err != nil {
		t.Fatalf("GetApproval: %v", err)
	}
	if len(ar.Stages[0].ApproverUsers) != 1 || ar.Stages[0].ApproverUsers[0] != "mgr_chen" {
		t.Fatalf("expected resolved ApproverUsers=[mgr_chen], got %+v", ar.Stages[0].ApproverUsers)
	}

	// 2. mgr_chen delegates approvals to deputy_li.
	del, err := eng.CreateApprovalDelegation(ctx, mgr, CreateApprovalDelegationRequest{
		DelegateID: "deputy_li",
		Ontologies: []string{ont.APIName},
		StartsAt:   now.Add(-time.Hour),
		EndsAt:     now.Add(24 * time.Hour),
		Reason:     "Annual leave",
	})
	if err != nil {
		t.Fatalf("CreateApprovalDelegation: %v", err)
	}

	// 3. Multi-hop chain deputy_li -> third_wang MUST fail with 409 DELEGATION_CHAIN_FORBIDDEN!
	_, err = eng.CreateApprovalDelegation(ctx, deputy, CreateApprovalDelegationRequest{
		DelegateID: "third_wang",
		StartsAt:   now,
		EndsAt:     now.Add(12 * time.Hour),
	})
	if err == nil || apperr.As(err).Code != "DELEGATION_CHAIN_FORBIDDEN" {
		t.Fatalf("expected 409 DELEGATION_CHAIN_FORBIDDEN, got %v", err)
	}

	// 4. Anti-self-approval via delegation: if mgr_chen himself is the requester, deputy_li CANNOT use mgr_chen's delegation!
	selfRes, err := eng.Apply(ctx, ApplyRequest{
		ActionType: "expediteWorkOrder",
		Parameters: map[string]any{"order": "WO-30", "priority": "CRITICAL"},
		Actor:      mgr,
		Mode:       ModeApply,
	})
	if err != nil || selfRes.Status != StatusPendingApproval {
		t.Fatalf("expected PENDING_APPROVAL for mgr_chen request, got %+v err=%v", selfRes, err)
	}
	_, err = eng.DecideApproval(ctx, ont.APIName, selfRes.ApprovalID, deputy, "APPROVE", "trying to bypass self approval")
	if err == nil || apperr.As(err).Code != "SELF_APPROVAL_FORBIDDEN" {
		t.Fatalf("expected 403 SELF_APPROVAL_FORBIDDEN when delegator is requester, got %v", err)
	}

	// 5. deputy_li approves alice's request on behalf of mgr_chen -> APPLIED & DelegatedFrom == "mgr_chen"!
	decRes, err := eng.DecideApproval(ctx, ont.APIName, res.ApprovalID, deputy, "APPROVE", "Approved during manager leave")
	if err != nil {
		t.Fatalf("deputy DecideApproval: %v", err)
	}
	if decRes.Request.Status != ApprovalApplied {
		t.Fatalf("expected APPLIED, got %s", decRes.Request.Status)
	}
	if len(decRes.Request.Decisions) != 1 || decRes.Request.Decisions[0].DelegatedFrom != "mgr_chen" {
		t.Fatalf("expected DelegatedFrom=mgr_chen, got %+v", decRes.Request.Decisions)
	}
	if objects.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-30"}].Props["priority"] != "URGENT" {
		t.Fatalf("expected WO-30 priority=URGENT after delegated approval")
	}

	// 6. Test HTTP endpoints for /api/v1/approvals/delegations.
	h := &Handler{Engine: eng, Ontology: ont.APIName, Identity: HeaderIdentity}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	reqList, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/approvals/delegations", nil)
	reqList.Header.Set("X-Actor", "mgr_chen")
	reqList.Header.Set("X-Org-Id", "org-del")
	respList, err := http.DefaultClient.Do(reqList)
	if err != nil || respList.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/approvals/delegations: status=%v err=%v", respList, err)
	}
	var listBody struct {
		Delegations []ApprovalDelegation `json:"delegations"`
	}
	_ = json.NewDecoder(respList.Body).Decode(&listBody)
	respList.Body.Close()
	if len(listBody.Delegations) != 1 || listBody.Delegations[0].ID != del.ID {
		t.Fatalf("unexpected HTTP delegations list: %+v", listBody)
	}

	reqDel, _ := http.NewRequest(http.MethodDelete, srv.URL+"/api/v1/approvals/delegations/"+del.ID, nil)
	reqDel.Header.Set("X-Actor", "mgr_chen")
	reqDel.Header.Set("X-Org-Id", "org-del")
	respDel, err := http.DefaultClient.Do(reqDel)
	if err != nil || respDel.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/v1/approvals/delegations/%s: status=%v err=%v", del.ID, respDel, err)
	}
	respDel.Body.Close()
	_ = third
}
