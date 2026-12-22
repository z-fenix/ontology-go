package spec

import (
	"testing"
)

func TestActionCreateOrModifyAndUndoableCompilation(t *testing.T) {
	t.Run("valid createOrModifyObject with onCreate onModify and undoable flag", func(t *testing.T) {
		ont, diags := compileMap(t, withOntology(map[string]string{
			"objects/work_order.yaml": `objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: summary
  properties:
    id: { type: string, required: true }
    summary: { type: string, required: true }
    status: { type: string, required: true }
    notes: string
    updatedBy: string
  datasource:
    connector: mro_db
    table: public.work_order
`,
			"actions/upsert_wo.yaml": `actionType:
  apiName: upsertWorkOrder
  undoable: false
  parameters:
    id: { type: string, required: true }
    summary: { type: string, required: true }
    notes: { type: string, required: false }
  rules:
    - createOrModifyObject:
        objectType: WorkOrder
        set:
          id: "{{id}}"
          summary: "{{summary}}"
          notes: "{{notes}}"
        onCreate:
          status: "OPEN"
        onModify:
          updatedBy: "{{user.id}}"
`,
		}))
		if diags.HasErrors(false) {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
		at := ont.ActionTypes["upsertWorkOrder"]
		if at == nil {
			t.Fatal("missing compiled action upsertWorkOrder")
		}
		if at.IsUndoable() {
			t.Fatal("expected IsUndoable() == false when undoable: false")
		}
		if len(at.Rules) != 1 || at.Rules[0].Kind != RuleCreateOrModify {
			t.Fatalf("expected RuleCreateOrModify, got %+v", at.Rules)
		}
		if at.Rules[0].OnCreate["status"] != "OPEN" || at.Rules[0].OnModify["updatedBy"] != "{{user.id}}" {
			t.Fatalf("unexpected onCreate/onModify: %+v / %+v", at.Rules[0].OnCreate, at.Rules[0].OnModify)
		}
	})

	t.Run("default undoable is true", func(t *testing.T) {
		ont, diags := compileMap(t, withOntology(map[string]string{
			"objects/aircraft.yaml": aircraftOK,
			"actions/a.yaml": `actionType:
  apiName: updateBase
  parameters:
    ac: { type: objectRef<Aircraft>, required: true }
    airport: { type: string, required: true }
  rules:
    - modifyObject:
        object: "{{ac}}"
        set:
          baseAirport: "{{airport}}"
`,
		}))
		if diags.HasErrors(false) {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
		if !ont.ActionTypes["updateBase"].IsUndoable() {
			t.Fatal("expected IsUndoable() == true by default")
		}
	})

	t.Run("createOrModifyObject rejects missing required property on create and unknown property in onModify", func(t *testing.T) {
		_, diags := compileMap(t, withOntology(map[string]string{
			"objects/work_order.yaml": `objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: summary
  properties:
    id: { type: string, required: true }
    summary: { type: string, required: true }
    status: { type: string, required: true }
  datasource:
    connector: mro_db
    table: public.work_order
`,
			"actions/bad_upsert.yaml": `actionType:
  apiName: badUpsert
  parameters:
    id: { type: string, required: true }
  rules:
    - createOrModifyObject:
        objectType: WorkOrder
        set:
          id: "{{id}}"
        onModify:
          nonexistentProp: "x"
`,
		}))
		if !diags.HasErrors(false) {
			t.Fatal("expected compile diagnostics for missing required props and unknown onModify property")
		}
		if !hasCode(diags, "AT008") && !hasCode(diags, "AT009") && !hasCode(diags, "AT004") {
			t.Fatalf("expected action rule diagnostic codes, got %v", diags)
		}
	})
}
