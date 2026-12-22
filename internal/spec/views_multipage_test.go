package spec_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestWorkshopMultiPageChartEventsAccessAndEditableGanttCompile(t *testing.T) {
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: ops
  displayName: Ops
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      status: { type: string, required: true }
      priority: { type: integer }
      dueAt: { type: timestamp }
      assignee: { type: string }
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: rescheduleOrder
    parameters:
      order: { type: "objectRef<WorkOrder>", required: true }
      dueAt: { type: timestamp, required: true }
      assignee: { type: string }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            dueAt: "{{dueAt}}"
`)},
		"views/order-360.yaml": {Data: []byte(`
objectViews:
  - apiName: orderDetail
    objectType: WorkOrder
    isDefault: true
    headerKpis:
      - label: Status
        property: status
        format: badge
`)},
		"views/ops-workbench.yaml": {Data: []byte(`
workshopApps:
  - apiName: opsWorkbench
    displayName: Ops Workbench
    navigation: sidebar
    access:
      allowedGroups: [ops_team, sys_admin]
      requiredMarkings: ["COMPARTMENT:OPS"]
    variables:
      - { name: orders, kind: objectSet, objectType: WorkOrder }
      - { name: selectedOrder, kind: selectedObject, objectType: WorkOrder }
    pages:
      - id: overview
        title: Overview
        widgets:
          - id: statusChart
            kind: chart
            title: Orders by Status
            colSpan: 6
            inputVariable: orders
            chart:
              chartType: donut
              groupBy: status
              metricOp: count
            events:
              onChartClick:
                - kind: setVariable
                  targetVariable: orders
                  filterField: status
                  value: "{{clicked.group}}"
          - id: quickNav
            kind: button_group
            colSpan: 6
            buttons:
              - id: goSchedule
                label: Open Schedule
                variant: primary
                events:
                  - kind: navigatePage
                    pageId: schedule
              - id: openDetail
                label: Inspect Order
                events:
                  - kind: openDrawer
                    objectView: orderDetail
      - id: schedule
        title: Schedule
        access:
          allowedRoles: [platform_admin]
        widgets:
          - id: orderGantt
            kind: gantt_timeline
            title: WorkOrder Schedule
            colSpan: 12
            inputVariable: orders
            outputVariable: selectedOrder
            startProperty: dueAt
            endProperty: dueAt
            groupByProperty: assignee
            editable: true
            actionType: rescheduleOrder
            objectParam: order
            endParam: dueAt
            laneParam: assignee
            stepHours: 12
            events:
              onActionSuccess:
                - kind: refreshObjectSet
                  targetVariable: orders
`)},
	}

	files, ldiags := spec.LoadFS(fsys, ".")
	if ldiags.HasErrors(false) {
		t.Fatalf("LoadFS failed: %+v", ldiags)
	}
	val, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := val.Check(files); sdiags.HasErrors(false) {
		t.Fatalf("schema validation failed: %+v", sdiags)
	}
	compiled, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("expected zero errors, got: %+v", diags)
	}
	app := compiled.WorkshopApps["opsWorkbench"]
	if app == nil {
		t.Fatalf("expected opsWorkbench compiled")
	}
	if app.Navigation != "sidebar" || len(app.Pages) != 2 {
		t.Fatalf("unexpected app pages/navigation: %+v", app)
	}
	if app.Access == nil || len(app.Access.RequiredMarkings) != 1 || app.Pages[1].Access == nil {
		t.Fatalf("expected app and page access policies compiled")
	}
}

func TestWorkshopMultiPageChartEventsAccessValidationErrors(t *testing.T) {
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: ops\n  displayName: Ops\n")},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    properties:
      id: { type: string, required: true }
      status: { type: string, required: true }
      dueAt: { type: timestamp }
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: rescheduleOrder
    parameters:
      order: { type: "objectRef<WorkOrder>", required: true }
      dueAt: { type: timestamp, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set: { dueAt: "{{dueAt}}" }
`)},
		"views/bad-workbench.yaml": {Data: []byte(`
workshopApps:
  - apiName: badApp
    navigation: floating
    access:
      requiredMarkings: ["INVALID_MARKING"]
    variables:
      - { name: orders, kind: objectSet, objectType: WorkOrder }
    pages:
      - id: mainPage
        title: Main
        widgets:
          - id: badChart
            kind: chart
            inputVariable: orders
            chart:
              chartType: radar
              groupBy: nonexistentProp
              metricOp: sum
          - id: badBtns
            kind: button_group
            buttons:
              - id: b1
                label: Jump
                events:
                  - kind: navigatePage
                    pageId: missingPage
                  - kind: openDrawer
                    objectView: missingView
          - id: badGantt
            kind: gantt_timeline
            inputVariable: orders
            editable: true
            actionType: rescheduleOrder
            startParam: nonExistentStart
`)},
	}

	files, _ := spec.LoadFS(fsys, ".")
	_, diags := spec.Compile(files)
	gotCodes := map[string]bool{}
	var allText strings.Builder
	for _, d := range diags {
		gotCodes[d.Code] = true
		fmt.Fprintf(&allText, "%s %s: %s\n", d.Code, d.Path, d.Message)
	}
	for _, want := range []string{"VW005", "VW006", "VW007", "VW008"} {
		if !gotCodes[want] {
			t.Errorf("expected diagnostic %s, got:\n%s", want, allText.String())
		}
	}
	if !strings.Contains(allText.String(), "nonExistentStart") {
		t.Errorf("expected startParam error message, got:\n%s", allText.String())
	}
}
