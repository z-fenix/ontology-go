package spec_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestWorkshopScenarioMatrixAndCustomIframeValidation(t *testing.T) {
	baseFS := func(viewsYAML string) fstest.MapFS {
		return fstest.MapFS{
			"ontology.yaml": {Data: []byte(`
ontology:
  apiName: ops_matrix
  displayName: Operations Matrix
`)},
			"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      cost: { type: double }
      slaHours: { type: double }
`)},
			"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: updateCost
    parameters:
      order: { type: objectRef<WorkOrder>, required: true }
      cost: { type: double, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            cost: "{{cost}}"
`)},
			"views.yaml": {Data: []byte(viewsYAML)},
		}
	}

	validApp := `
workshopApp:
  apiName: scenarioOps
  displayName: Scenario Ops
  enableActionCart: true
  variables:
    - name: orders
      kind: objectSet
      objectType: WorkOrder
    - name: selectedOrder
      kind: selectedObject
      objectType: WorkOrder
    - name: filterRegion
      kind: scalar
      defaultValue: CN-East
    - name: totalCost
      kind: aggregation
      sourceVariable: orders
      aggregation:
        op: sum
        field: cost
  widgets:
    - id: matrix1
      kind: scenario_matrix
      title: Multi-Scenario Matrix
      scenarioMatrix:
        objectSetVariable: orders
        maxScenarios: 4
        allowSubmitBest: true
        metrics:
          - id: totalCost
            label: Total Cost
            op: sum
            field: cost
            unit: CNY
            direction: minimize
            weight: 0.6
            constraintOp: lte
            constraintValue: 100000
          - id: orderCount
            label: Order Count
            op: count
            direction: maximize
            weight: 0.4
    - id: plugin1
      kind: custom
      title: Sandboxed Scheduler
      customIframe:
        iframeUrl: https://plugins.internal.example/scheduler
        height: 480
        inputVariables: [orders, totalCost, filterRegion]
        writableVariables: [filterRegion, selectedOrder]
        allowedActions: [updateCost]
        allowQueryObjects: true
        allowStageAction: true
`

	files, ldiags := spec.LoadFS(baseFS(validApp), ".")
	if len(ldiags) != 0 {
		t.Fatalf("LoadFS validApp: %+v", ldiags)
	}
	chk, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := chk.Check(files); len(sdiags) != 0 {
		t.Fatalf("expected 0 JSON Schema diagnostics for valid scenario_matrix and customIframe, got %+v", sdiags)
	}
	comp, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("expected valid scenario_matrix and customIframe to compile cleanly, got errors: %v", diags)
	}
	if comp.WorkshopApps["scenarioOps"] == nil {
		t.Fatalf("expected scenarioOps app in compiled ontology")
	}

	// Negative tests for VW020 (bad maxScenarios, unknown field, invalid direction, negative weight, missing constraintValue).
	invalidMatrix := `
workshopApp:
  apiName: badMatrix
  variables:
    - name: orders
      kind: objectSet
      objectType: WorkOrder
  widgets:
    - id: m1
      kind: scenario_matrix
      scenarioMatrix:
        objectSetVariable: orders
        maxScenarios: 9
        metrics:
          - id: mCost
            label: Bad Cost
            op: sum
            field: missingField
            direction: sideways
            weight: -1
            constraintOp: gte
`
	f20, _ := spec.LoadFS(baseFS(invalidMatrix), ".")
	_, diags20 := spec.Compile(f20)
	vw020Count := 0
	for _, d := range diags20 {
		if d.Severity == spec.SevError && d.Code == "VW020" {
			vw020Count++
		}
	}
	if vw020Count < 5 {
		t.Fatalf("expected at least 5 VW020 diagnostics, got %d: %v", vw020Count, diags20)
	}

	// Negative tests for VW021 (javascript: URL, low height, undeclared input, writable derived var, unknown action, stageAction without cart).
	invalidIframe := `
workshopApp:
  apiName: badPlugin
  enableActionCart: false
  variables:
    - name: orders
      kind: objectSet
      objectType: WorkOrder
    - name: totalCost
      kind: aggregation
      sourceVariable: orders
      aggregation:
        op: sum
        field: cost
  widgets:
    - id: p1
      kind: custom
      customIframe:
        iframeUrl: javascript:alert(1)
        height: 50
        inputVariables: [ghostVar]
        writableVariables: [totalCost]
        allowedActions: [ghostAction]
        allowStageAction: true
`
	f21, _ := spec.LoadFS(baseFS(invalidIframe), ".")
	_, diags21 := spec.Compile(f21)
	vw021Count := 0
	var msgs []string
	for _, d := range diags21 {
		if d.Severity == spec.SevError {
			msgs = append(msgs, d.Code+": "+d.Message)
			if d.Code == "VW021" {
				vw021Count++
			}
		}
	}
	if vw021Count < 6 {
		t.Fatalf("expected at least 6 VW021 diagnostics, got %d: %s", vw021Count, strings.Join(msgs, " | "))
	}
}
