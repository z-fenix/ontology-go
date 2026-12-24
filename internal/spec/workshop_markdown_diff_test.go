package spec_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func baseMarkdownDiffFS(viewsYAML string) fstest.MapFS {
	return fstest.MapFS{
		"ontology.yaml": {
			Data: []byte(`ontology:
  apiName: ops_demo
  displayName: Ops Demo
`),
		},
		"order.yaml": {
			Data: []byte(`objectType:
  apiName: Order
  primaryKey: orderId
  titleProperty: title
  properties:
    orderId: { type: string, required: true }
    title: { type: string, required: true }
    status: { type: string }
    amount: { type: double }
`),
		},
		"views.yaml": {
			Data: []byte(viewsYAML),
		},
	}
}

func TestWorkshopMarkdownCardAndObjectDiffCompileValid(t *testing.T) {
	views := `workshopApp:
  apiName: opsPortalApp
  displayName: Ops Portal App
  variables:
    - name: orders
      kind: objectSet
      objectType: Order
    - name: leftOrder
      kind: selectedObject
      objectType: Order
    - name: rightOrder
      kind: selectedObject
      objectType: Order
    - name: shiftNote
      kind: scalar
      defaultValue: DayShift
    - name: totalAmount
      kind: aggregation
      sourceVariable: orders
      aggregation:
        op: sum
        field: amount
  widgets:
    - id: briefCard
      kind: markdown_card
      title: Shift Brief
      colSpan: 12
      markdownTemplate: |
        ### {{shiftNote}} Summary
        Orders: **{{orders.count}}**, Total: **{{totalAmount}}**, Selected: {{leftOrder.title}} ({{leftOrder.pk}})
    - id: scenarioDiff
      kind: object_diff
      title: Main vs Scenario
      colSpan: 6
      inputVariable: leftOrder
      diffMode: scenario
      diffProperties: [title, status, amount]
    - id: sideBySideDiff
      kind: object_diff
      title: Compare Two Orders
      colSpan: 6
      inputVariable: leftOrder
      compareVariable: rightOrder
      diffMode: objects
      diffProperties: [status, amount]
`
	fsys := baseMarkdownDiffFS(views)
	files, loadDiags := spec.LoadFS(fsys, ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("LoadFS errors: %v", loadDiags)
	}
	v, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if schDiags := v.Check(files); schDiags.HasErrors(false) {
		t.Fatalf("unexpected schema errors: %v", schDiags)
	}
	compiled, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", diags)
	}
	app := compiled.WorkshopApps["opsPortalApp"]
	if app == nil || len(app.Widgets) != 3 {
		t.Fatalf("expected 3 compiled widgets, got %+v", app)
	}
	if app.Widgets[0].Kind != "markdown_card" || !strings.Contains(app.Widgets[0].MarkdownTemplate, "{{orders.count}}") {
		t.Fatalf("unexpected markdown_card widget: %+v", app.Widgets[0])
	}
	if app.Widgets[1].DiffMode != "scenario" || app.Widgets[2].CompareVariable != "rightOrder" {
		t.Fatalf("unexpected object_diff widgets: %+v / %+v", app.Widgets[1], app.Widgets[2])
	}
}

func TestWorkshopMarkdownCardAndObjectDiffRejectsInvalidVW012(t *testing.T) {
	views := `workshopApp:
  apiName: brokenApp
  variables:
    - name: orders
      kind: objectSet
      objectType: Order
    - name: selectedOrder
      kind: selectedObject
      objectType: Order
  widgets:
    - id: emptyMd
      kind: markdown_card
    - id: xssMd
      kind: markdown_card
      markdownTemplate: "Hello <script>alert(1)</script> {{selectedOrder.title}}"
    - id: undeclaredVarMd
      kind: markdown_card
      markdownTemplate: "Count: {{missingVar}}"
    - id: evalExprMd
      kind: markdown_card
      markdownTemplate: "Unsafe: {{selectedOrder.amount + 1}}"
    - id: unknownPropMd
      kind: markdown_card
      markdownTemplate: "Bad prop: {{selectedOrder.nonExistent}}"
    - id: badDiffMode
      kind: object_diff
      inputVariable: selectedOrder
      diffMode: invalid_mode
    - id: missingCompare
      kind: object_diff
      inputVariable: selectedOrder
      diffMode: objects
    - id: badDiffProp
      kind: object_diff
      inputVariable: selectedOrder
      diffMode: scenario
      diffProperties: [ghostField]
    - id: wrongInputKind
      kind: object_diff
      inputVariable: orders
      diffMode: scenario
`
	files, loadDiags := spec.LoadFS(baseMarkdownDiffFS(views), ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("LoadFS errors: %v", loadDiags)
	}
	_, diags := spec.Compile(files)
	vw012 := 0
	var msgs []string
	for _, d := range diags {
		if d.Code == "VW012" {
			vw012++
		}
		msgs = append(msgs, d.Code+":"+d.Message)
	}
	if vw012 < 9 {
		t.Fatalf("expected >= 9 VW012 diagnostics, got %d (%s)", vw012, strings.Join(msgs, "; "))
	}
}
