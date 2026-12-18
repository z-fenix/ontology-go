package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func baseFilesMapForViews() fstest.MapFS {
	return fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: ops
  displayName: Operations
  connectors:
    ops_db: { kind: postgres, dsnRef: "vault://ops/db" }
    telemetry_api: { kind: timeseries_http, baseUrl: "http://telemetry.local" }
`)},
		"objects/order.yaml": {Data: []byte(`
objectTypes:
  - apiName: Order
    primaryKey: orderId
    titleProperty: orderId
    properties:
      orderId: { type: string, required: true }
      status: { type: string, required: true }
      amount: { type: double }
      telemetry:
        type: timeseries
        timeseries:
          connector: telemetry_api
          endpoint: /telemetry/points
    datasource:
      connector: ops_db
      table: public.orders
  - apiName: LineItem
    primaryKey: itemId
    titleProperty: itemId
    properties:
      itemId: { type: string, required: true }
      orderId: { type: string, required: true }
      sku: { type: string }
    datasource:
      connector: ops_db
      table: public.line_items
`)},
		"links/order-items.yaml": {Data: []byte(`
linkTypes:
  - apiName: orderHasItems
    from: { objectType: Order, apiName: items, cardinality: MANY }
    to: { objectType: LineItem, apiName: order, cardinality: ONE }
    foreignKey: { on: LineItem, property: orderId }
`)},
		"actions/expedite.yaml": {Data: []byte(`
actionType:
  apiName: expediteOrder
  displayName: Expedite Order
  parameters:
    order: { type: objectRef<Order>, required: true }
    reason: { type: string, required: true }
  rules:
    - modifyObject:
        object: "{{order}}"
        set:
          status: "'EXPEDITED'"
`)},
	}
}

func TestDeclarativeViewsCompileLineageAndBlastRadius(t *testing.T) {
	fsys := baseFilesMapForViews()
	fsys["views/order-360.yaml"] = &fstest.MapFile{Data: []byte(`
objectViews:
  - apiName: order360
    displayName: Order 360
    objectType: Order
    isDefault: true
    headerKpis:
      - label: Status
        property: status
        format: badge
      - label: Amount
        property: amount
        format: currency
    propertyGroups:
      - title: Core
        columns: 2
        properties: [orderId, status, amount]
    linkedTables:
      - title: Line Items
        link: items
        columns: [itemId, sku]
    actions: [expediteOrder]
    includeActionLogs: true
    timeseriesCharts:
      - title: Sensor Telemetry
        property: telemetry
        defaultInterval: 1h
        defaultAgg: avg
`)}
	fsys["views/control-tower.yaml"] = &fstest.MapFile{Data: []byte(`
workshopApps:
  - apiName: orderControlTower
    displayName: Order Control Tower
    icon: layout-dashboard
    variables:
      - name: orders
        kind: objectSet
        objectType: Order
      - name: selectedOrder
        kind: selectedObject
        objectType: Order
    widgets:
      - id: filter
        kind: filter_bar
        inputVariable: orders
        outputVariable: orders
        filterFields: [status]
      - id: totalAmount
        kind: metric_card
        title: Total Amount
        inputVariable: orders
        metric: { op: sum, field: amount, unit: USD }
      - id: table
        kind: object_table
        title: Orders
        inputVariable: orders
        outputVariable: selectedOrder
        columns: [orderId, status, amount]
      - id: inspector
        kind: object_view
        title: Order Detail
        inputVariable: selectedOrder
      - id: action
        kind: action_panel
        title: Expedite
        actionType: expediteOrder
        paramBindings:
          order: selectedOrder
`)}

	files, ldiags := spec.LoadFS(fsys, ".")
	if len(ldiags) != 0 {
		t.Fatalf("LoadFS: %+v", ldiags)
	}
	chk, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := chk.Check(files); len(sdiags) != 0 {
		t.Fatalf("expected 0 schema diagnostics, got %+v", sdiags)
	}

	ont, diags := spec.Compile(files)
	if len(diags) != 0 {
		t.Fatalf("expected 0 compile diagnostics, got %+v", diags)
	}
	if ont.ObjectViews["order360"] == nil {
		t.Fatalf("expected compiled objectView order360")
	}
	if ont.WorkshopApps["orderControlTower"] == nil {
		t.Fatalf("expected compiled workshopApp orderControlTower")
	}

	// Verify lineage nodes & edges include ObjectView and WorkshopApp.
	nodes := map[string]spec.LineageNode{}
	for _, n := range ont.Lineage.Nodes {
		nodes[n.ID] = n
	}
	if n, ok := nodes["view:order360"]; !ok || n.Kind != spec.LineageNodeObjectView {
		t.Fatalf("expected OBJECT_VIEW lineage node, got %+v", n)
	}
	if n, ok := nodes["workshop:orderControlTower"]; !ok || n.Kind != spec.LineageNodeWorkshopApp {
		t.Fatalf("expected WORKSHOP_APP lineage node, got %+v", n)
	}

	// Verify Blast Radius flags both view:order360 and workshop:orderControlTower when Order.amount changes type.
	v2FS := baseFilesMapForViews()
	v2FS["views/order-360.yaml"] = fsys["views/order-360.yaml"]
	v2FS["views/control-tower.yaml"] = fsys["views/control-tower.yaml"]
	v2FS["objects/order.yaml"] = &fstest.MapFile{Data: []byte(`
objectTypes:
  - apiName: Order
    primaryKey: orderId
    titleProperty: orderId
    properties:
      orderId: { type: string, required: true }
      status: { type: string, required: true }
      amount: { type: string }
      telemetry:
        type: timeseries
        timeseries:
          connector: telemetry_api
          endpoint: /telemetry/points
    datasource:
      connector: ops_db
      table: public.orders
  - apiName: LineItem
    primaryKey: itemId
    titleProperty: itemId
    properties:
      itemId: { type: string, required: true }
      orderId: { type: string, required: true }
      sku: { type: string }
    datasource:
      connector: ops_db
      table: public.line_items
`)}
	v2Files, ldiags2 := spec.LoadFS(v2FS, ".")
	if len(ldiags2) != 0 {
		t.Fatalf("LoadFS v2: %+v", ldiags2)
	}
	ontV2, diags2 := spec.Compile(v2Files)
	if len(diags2) != 0 {
		t.Fatalf("compile v2: %+v", diags2)
	}
	impact := spec.AnalyzeImpact(ont, ontV2)
	if len(impact.ImpactedByKind[string(spec.LineageNodeObjectView)]) == 0 {
		t.Fatalf("expected OBJECT_VIEW in blast radius when dropping Order.amount, got %+v", impact.ImpactedByKind)
	}
	if len(impact.ImpactedByKind[string(spec.LineageNodeWorkshopApp)]) == 0 {
		t.Fatalf("expected WORKSHOP_APP in blast radius when dropping Order.amount, got %+v", impact.ImpactedByKind)
	}
}

func TestDeclarativeViewsValidationDiagnostics(t *testing.T) {
	fsys := baseFilesMapForViews()
	fsys["views/broken-obj.yaml"] = &fstest.MapFile{Data: []byte(`
objectViews:
  - apiName: badObjView
    objectType: GhostType
  - apiName: badRefsView
    objectType: Order
    headerKpis:
      - label: Missing
        property: noSuchProp
    linkedTables:
      - link: noSuchLink
    actions: [noSuchAction]
    timeseriesCharts:
      - property: status
`)}
	fsys["views/broken-app.yaml"] = &fstest.MapFile{Data: []byte(`
workshopApps:
  - apiName: badWorkshop
    variables:
      - name: badVar
        kind: invalidKind
      - name: orders
        kind: objectSet
        objectType: Order
    widgets:
      - id: w1
        kind: object_table
        inputVariable: ghostVar
        objectType: Order
        columns: [noSuchCol]
      - id: w1
        kind: action_panel
        actionType: expediteOrder
        paramBindings:
          noSuchParam: ghostBindVar
`)}
	files, ldiags := spec.LoadFS(fsys, ".")
	if len(ldiags) != 0 {
		t.Fatalf("LoadFS: %+v", ldiags)
	}
	_, diags := spec.Compile(files)
	codes := map[string]int{}
	for _, d := range diags {
		codes[d.Code]++
	}
	for _, want := range []string{"VW001", "VW002", "VW003", "VW004"} {
		if codes[want] == 0 {
			t.Errorf("expected diagnostic %s, got codes=%+v all=%+v", want, codes, diags)
		}
	}
}

func TestWorkshopAdvancedWidgetsSchemaAndCompiler(t *testing.T) {
	fsys := baseFilesMapForViews()
	fsys["views/advanced-ops.yaml"] = &fstest.MapFile{Data: []byte(`
workshopApps:
  - apiName: orderAdvancedSuite
    displayName: Order Advanced Suite
    variables:
      - name: orders
        kind: objectSet
        objectType: Order
      - name: selectedOrder
        kind: selectedObject
        objectType: Order
    widgets:
      - id: board
        kind: kanban_board
        title: Order Kanban
        colSpan: 12
        inputVariable: orders
        outputVariable: selectedOrder
        groupByProperty: status
        actionType: expediteOrder
        objectParam: order
      - id: schedule
        kind: gantt_timeline
        title: Delivery Gantt
        colSpan: 12
        inputVariable: orders
        outputVariable: selectedOrder
        groupByProperty: status
        startProperty: orderId
        endProperty: status
      - id: inlineGrid
        kind: editable_grid
        title: Inline Edit Grid
        colSpan: 8
        inputVariable: orders
        outputVariable: selectedOrder
        columns: [orderId, status, amount]
        editableColumns: [status, amount]
        actionType: expediteOrder
        objectParam: order
      - id: docPreview
        kind: document_preview
        title: Order Document Preview
        colSpan: 4
        inputVariable: selectedOrder
        mediaSet: ops_docs
`)}
	files, ldiags := spec.LoadFS(fsys, ".")
	if len(ldiags) != 0 {
		t.Fatalf("LoadFS: %+v", ldiags)
	}
	chk, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if diags := chk.Check(files); len(diags) != 0 {
		t.Fatalf("schemacheck failed on advanced widgets: %+v", diags)
	}
	compiled, cdiags := spec.Compile(files)
	if len(cdiags) != 0 {
		t.Fatalf("Compile failed on advanced widgets: %+v", cdiags)
	}
	app := compiled.WorkshopApps["orderAdvancedSuite"]
	if app == nil || len(app.Widgets) != 4 {
		t.Fatalf("expected compiled advanced WorkshopApp with 4 widgets, got %+v", app)
	}
}
