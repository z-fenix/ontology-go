package spec_test

import (
	"slices"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestStateMachineCompileOT040AndApproverFromPropertyAT012(t *testing.T) {
	goodFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: ops_sm
  displayName: Ops State Machine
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
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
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
  - apiName: assignWorkOrder
    displayName: Assign Work Order
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            status: ASSIGNED
    approval:
      stages:
        - name: owner_review
          approverFromProperty: "{{order.ownerId}}"
        - name: manager_review
          approverFromProperty: order.department.managerId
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
`)},
	}

	files, diags := spec.LoadFS(goodFS, ".")
	if diags.HasErrors(false) {
		t.Fatalf("unexpected load errors: %v", diags)
	}
	compiled, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", cdiags)
	}
	sm := compiled.ObjectTypes["WorkOrder"].StateMachine
	if sm == nil {
		t.Fatalf("expected StateMachine on WorkOrder")
	}
	if sm.EffectiveEnforceOnSync() != "BLOCK" {
		t.Fatalf("expected BLOCK, got %q", sm.EffectiveEnforceOnSync())
	}
	if ok, allowed := sm.ValidateTransition("OPEN", "ASSIGNED", "assignWorkOrder"); !ok {
		t.Fatalf("expected OPEN -> ASSIGNED via assignWorkOrder to succeed; allowed=%v", allowed)
	}
	if ok, _ := sm.ValidateTransition("OPEN", "ASSIGNED", "updateWorkOrderStatus"); ok {
		t.Fatalf("expected wrong action updateWorkOrderStatus to be rejected for OPEN -> ASSIGNED")
	}
	if ok, _ := sm.ValidateTransition("CLOSED", "OPEN", "updateWorkOrderStatus"); ok {
		t.Fatalf("expected departing terminal state CLOSED to be rejected")
	}
	if !sm.IsReachable("OPEN", "IN_PROGRESS") {
		t.Fatalf("expected multi-step OPEN -> IN_PROGRESS to be reachable")
	}
	if sm.IsReachable("CLOSED", "OPEN") {
		t.Fatalf("expected CLOSED -> OPEN not reachable")
	}
	if want := []string{"OPEN", "ASSIGNED", "IN_PROGRESS", "CLOSED", "CANCELLED"}; !slices.Equal(sm.AllStates(), want) {
		t.Fatalf("AllStates() = %v, want %v", sm.AllStates(), want)
	}

	// Verify AT012 normalized approverFromProperty.
	stages := compiled.ActionTypes["assignWorkOrder"].Approval.Stages
	if stages[0].ApproverFromProperty != "order.ownerId" {
		t.Fatalf("stage 0 approverFromProperty = %q, want order.ownerId", stages[0].ApproverFromProperty)
	}
	if stages[1].ApproverFromProperty != "order.department.managerId" {
		t.Fatalf("stage 1 approverFromProperty = %q, want order.department.managerId", stages[1].ApproverFromProperty)
	}

	// Verify schema validation passes with SCH001 clean.
	validator, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := validator.Check(files); sdiags.HasErrors(false) {
		t.Fatalf("unexpected schema errors: %v", sdiags)
	}
}

func TestStateMachineCompileOT040AndAT012Rejections(t *testing.T) {
	badFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: ops_bad
  displayName: Ops Bad
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: id
    stateMachine:
      property: status
      initial: NOT_IN_ENUM
      terminalStates: [CLOSED]
      enforceOnSync: INVALID_POLICY
      transitions:
        - from: CLOSED
          to: OPEN
          allowedActions: [nonExistentAction]
        - from: OPEN
          to: OPEN
    properties:
      id: { type: string, required: true }
      priority: { type: integer }
      status:
        type: string
        constraints:
          enum: [OPEN, CLOSED]
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: badApproval
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
      note: { type: string }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            status: CLOSED
    approval:
      stages:
        - name: bad_prop_type
          approverFromProperty: order.priority
        - name: bad_param_kind
          approverFromProperty: note.something
        - name: bad_segments
          approverFromProperty: order
`)},
	}

	files, loadDiags := spec.LoadFS(badFS, ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("unexpected load errors: %v", loadDiags)
	}
	_, diags := spec.Compile(files)
	ot040, at012 := 0, 0
	for _, d := range diags {
		switch d.Code {
		case "OT040":
			ot040++
		case "AT012":
			at012++
		}
	}
	if ot040 < 5 {
		t.Fatalf("expected >= 5 OT040 diagnostics, got %d (%v)", ot040, diags)
	}
	if at012 < 3 {
		t.Fatalf("expected >= 3 AT012 diagnostics, got %d (%v)", at012, diags)
	}
}
