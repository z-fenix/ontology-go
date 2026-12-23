package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestWorkshopDerivedVariablesVisibilityAndNewWidgets(t *testing.T) {
	baseFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: ops
  displayName: Operations
  connectors:
    erp: { kind: postgres, dsnRef: env://ERP_DSN }
`)},
		"order.yaml": {Data: []byte(`
objectType:
  apiName: Order
  primaryKey: orderId
  titleProperty: summary
  datasource: { connector: erp, table: orders }
  properties:
    orderId: { type: string, required: true }
    summary: { type: string, required: true }
    region: { type: string }
    status: { type: string }
    amount: { type: double }
    zone: { type: geoshape }
`)},
		"fn.yaml": {Data: []byte(`
functionTypes:
  - apiName: scoreOrderRisk
    expression: "1.0"
    parameters:
      orderId: { type: string }
    output: { type: double }
`)},
		"act.yaml": {Data: []byte(`
actionTypes:
  - apiName: cancelOrder
    parameters:
      order: { type: "objectRef<Order>", required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            status: "'CANCELLED'"
`)},
		"agent.yaml": {Data: []byte(`
agentTypes:
  - apiName: opsCopilot
    displayName: Ops Copilot
    systemPrompt: Help operators inspect orders.
`)},
		"views.yaml": {Data: []byte(`
workshopApp:
  apiName: dispatchApp
  displayName: Dispatch App
  variables:
    - { name: orders, kind: objectSet, objectType: Order }
    - { name: selected, kind: selectedObject, objectType: Order }
    - name: riskScore
      kind: function
      function: scoreOrderRisk
      params:
        orderId: "{{var.selected.orderId}}"
    - name: p95Amount
      kind: aggregation
      sourceVariable: orders
      aggregation:
        op: percentile
        field: amount
        percentile: 0.95
  pages:
    - id: overview
      title: Overview
      widgets:
        - id: geofenceMap
          kind: map
          inputVariable: orders
          geoProperty: zone
          geofenceTargetVariable: orders
          colSpan: 6
        - id: regionalPivot
          kind: pivot_table
          inputVariable: orders
          pivot:
            rowProperty: region
            columnProperty: status
            metricOp: sum
            metricField: amount
          colSpan: 6
        - id: orderCards
          kind: object_list
          inputVariable: orders
          outputVariable: selected
          columns: [summary, status, amount]
          colSpan: 6
        - id: copilotPanel
          kind: aip_agent
          agentType: opsCopilot
          contextVariables: [selected, orders]
          visibleWhen:
            variable: selected
            op: isNotEmpty
          colSpan: 6
`)},
	}

	files, ld := spec.LoadFS(baseFS, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	v, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := v.Check(files); sdiags.HasErrors(false) {
		t.Fatalf("schema check failed: %v", sdiags)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile failed: %v", cd)
	}
	app := ont.WorkshopApps["dispatchApp"]
	if app == nil || len(app.Variables) != 4 || len(app.Pages[0].Widgets) != 4 {
		t.Fatalf("unexpected compiled WorkshopApp: %+v", app)
	}

	// Negative test: VW009 blocks binding a write ActionType to a function derived variable, and VW010 blocks undeclared visibleWhen variable.
	badFS := fstest.MapFS{}
	for k, f := range baseFS {
		badFS[k] = f
	}
	badFS["views.yaml"] = &fstest.MapFile{Data: []byte(`
workshopApp:
  apiName: badApp
  variables:
    - { name: orders, kind: objectSet, objectType: Order }
    - name: badWriteVar
      kind: function
      function: cancelOrder
    - name: badAgg
      kind: aggregation
      sourceVariable: orders
      aggregation:
        op: percentile
        field: amount
        percentile: 1.5
  widgets:
    - id: hiddenCard
      kind: object_list
      inputVariable: orders
      visibleWhen:
        variable: missingVar
        op: eq
        value: true
`)}
	badFiles, _ := spec.LoadFS(badFS, "mem")
	_, badDiags := spec.Compile(badFiles)
	hasCode := func(code string) bool {
		for _, d := range badDiags {
			if d.Code == code {
				return true
			}
		}
		return false
	}
	if !hasCode("VW009") {
		t.Fatalf("expected VW009 when binding ActionType / invalid percentile, got: %v", badDiags)
	}
	if !hasCode("VW010") {
		t.Fatalf("expected VW010 for undeclared visibleWhen variable, got: %v", badDiags)
	}
}
