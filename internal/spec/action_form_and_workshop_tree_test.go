package spec_test

import (
	"strings"
	"testing"
	"testing/fstest"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func baseActionAndWorkshopFS(extra map[string]string) fstest.MapFS {
	fs := fstest.MapFS{
		"ontology.yaml": {
			Data: []byte(`ontology:
  apiName: ops_hierarchy
  displayName: Ops Hierarchy
`),
		},
		"objects.yaml": {
			Data: []byte(`objectTypes:
  - apiName: Warehouse
    primaryKey: warehouseId
    titleProperty: name
    properties:
      warehouseId: { type: string, required: true }
      name: { type: string, required: true }
      region: { type: string }
      status: { type: string }
      parentWarehouseId: { type: string }
  - apiName: SupplyOrder
    primaryKey: orderId
    titleProperty: orderNumber
    properties:
      orderId: { type: string, required: true }
      orderNumber: { type: string, required: true }
      materialId: { type: string }
      priority: { type: string }
      requestedQty: { type: integer }
  - apiName: InventoryPosition
    primaryKey: positionId
    titleProperty: positionId
    properties:
      positionId: { type: string, required: true }
      warehouseId: { type: string }
      materialId: { type: string }
      availableQty: { type: integer }
`),
		},
		"links.yaml": {
			Data: []byte(`linkTypes:
  - apiName: warehouseHierarchy
    from: { objectType: Warehouse, apiName: parentWarehouse, cardinality: ONE }
    to:   { objectType: Warehouse, apiName: childWarehouses, cardinality: MANY }
    foreignKey: { on: Warehouse, property: parentWarehouseId }
`),
		},
		"functions.yaml": {
			Data: []byte(`functionTypes:
  - apiName: recommendTransferQty
    displayName: Recommend Transfer Qty
    parameters:
      order: { type: "objectRef<SupplyOrder>", required: true }
      sourcePosition: { type: "objectRef<InventoryPosition>", required: true }
    output: { type: integer }
    expression: "sourcePosition.availableQty < order.requestedQty ? sourcePosition.availableQty : order.requestedQty"
  - apiName: recommendTransferPlan
    displayName: Recommend Transfer Plan
    parameters:
      order: { type: "objectRef<SupplyOrder>", required: true }
    output:
      type: struct
      fields:
        suggestedQty: { type: integer, required: true }
        carrier: { type: string, required: true }
    expression: '{"suggestedQty": order.requestedQty, "carrier": "AIR_EXPRESS"}'
`),
		},
	}
	for k, v := range extra {
		fs[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return fs
}

func TestActionCascadingOptionsDefaultFromFunctionAndSectionsValid(t *testing.T) {
	actionYAML := `actionType:
  apiName: reallocateStock
  displayName: Reallocate Stock
  parameters:
    order:
      type: objectRef<SupplyOrder>
      required: true
      optionsFrom:
        objectType: SupplyOrder
        valueField: orderId
        labelField: orderNumber
    sourcePosition:
      type: objectRef<InventoryPosition>
      required: true
      optionsFrom:
        objectType: InventoryPosition
        valueField: positionId
        labelField: positionId
        filter:
          materialId: "{{order.materialId}}"
    quantity:
      type: integer
      required: true
      defaultFromFunction:
        function: recommendTransferQty
        params:
          order: "{{order}}"
          sourcePosition: "{{sourcePosition}}"
    carrier:
      type: string
      defaultFromFunction:
        function: recommendTransferPlan
        params:
          order: "{{order}}"
        field: carrier
    note:
      type: string
      visibleWhen: "order.priority != 'note' && quantity > 0"
  sections:
    - id: sourceSelect
      title: Order & Source
      description: Select order and cascading stock source
      parameters: [order, sourcePosition]
    - id: transferDetails
      title: Transfer Details
      parameters: [quantity, carrier, note]
  rules:
    - modifyObject:
        object: "{{order}}"
        set:
          priority: "EXPEDITED"
`
	fs := baseActionAndWorkshopFS(map[string]string{"action.yaml": actionYAML})
	files, diags := spec.LoadFS(fs, ".")
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS errors: %v", diags)
	}
	v, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sDiags := v.Check(files); sDiags.HasErrors(false) {
		t.Fatalf("schema errors: %v", sDiags)
	}
	ont, cDiags := spec.Compile(files)
	if cDiags.HasErrors(false) {
		t.Fatalf("Compile errors: %v", cDiags)
	}
	act := ont.ActionTypes["reallocateStock"]
	if act == nil {
		t.Fatalf("reallocateStock not compiled")
	}
	if len(act.Sections) != 2 || act.Sections[0].ID != "sourceSelect" {
		t.Fatalf("unexpected sections: %+v", act.Sections)
	}
	if act.Parameters["quantity"].DefaultFromFunction == nil || act.Parameters["quantity"].DefaultFromFunction.Function != "recommendTransferQty" {
		t.Fatalf("unexpected defaultFromFunction: %+v", act.Parameters["quantity"].DefaultFromFunction)
	}
	if act.Parameters["carrier"].DefaultFromFunction == nil || act.Parameters["carrier"].DefaultFromFunction.Field != "carrier" {
		t.Fatalf("unexpected struct field defaultFromFunction: %+v", act.Parameters["carrier"].DefaultFromFunction)
	}
	foundLineage := false
	for _, e := range ont.Lineage.Edges {
		if e.From == "fn:recommendTransferQty" && e.To == "action:reallocateStock" && e.Relation == "PARAM_DEFAULT_FN" {
			foundLineage = true
			break
		}
	}
	if !foundLineage {
		t.Fatalf("expected PARAM_DEFAULT_FN lineage edge for recommendTransferQty")
	}
}

func TestActionDynamicFormDiagnosticsAT013AndAT015(t *testing.T) {
	actionYAML := `actionTypes:
  - apiName: writeHelperAction
    parameters:
      order: { type: objectRef<SupplyOrder>, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set: { priority: "HIGH" }

  - apiName: brokenDynamicForm
    parameters:
      region:
        type: string
      order:
        type: objectRef<SupplyOrder>
        required: true
      badCascadeParam:
        type: string
        optionsFrom:
          objectType: InventoryPosition
          filter:
            materialId: "{{missingParam}}"
            warehouseId: "{{region.unknownProp}}"
      badObjPropCascade:
        type: string
        optionsFrom:
          objectType: InventoryPosition
          filter:
            materialId: "{{order.noSuchProp}}"
      writeActionDefault:
        type: string
        defaultFromFunction:
          function: writeHelperAction
      missingFnParam:
        type: integer
        defaultFromFunction:
          function: recommendTransferQty
          params:
            order: "{{order}}"
            unknownParam: "x"
      missingStructField:
        type: string
        defaultFromFunction:
          function: recommendTransferPlan
          params:
            order: "{{order}}"
      badStructField:
        type: string
        defaultFromFunction:
          function: recommendTransferPlan
          params:
            order: "{{order}}"
          field: nope
    sections:
      - id: secOne
        title: Section One
        parameters: [order, missingParamName]
      - id: secOne
        title: ""
        parameters: [order]
    rules:
      - modifyObject:
          object: "{{order}}"
          set: { priority: "HIGH" }

  - apiName: cyclicParamsAction
    parameters:
      selfLoop:
        type: string
        visibleWhen: "selfLoop == 'yes'"
      alpha:
        type: objectRef<SupplyOrder>
        optionsFrom:
          objectType: SupplyOrder
          filter:
            materialId: "{{beta}}"
      beta:
        type: string
        defaultFromFunction:
          function: recommendTransferPlan
          params:
            order: "{{alpha}}"
          field: carrier
      stepA:
        type: string
        visibleWhen: "stepC == 'go'"
      stepB:
        type: string
        optionsFrom:
          objectType: Warehouse
          filter:
            region: "{{stepA}}"
      stepC:
        type: string
        visibleWhen: "stepB == 'WH-1'"
      targetOrder:
        type: objectRef<SupplyOrder>
        required: true
    rules:
      - modifyObject:
          object: "{{targetOrder}}"
          set: { priority: "HIGH" }
`
	fs := baseActionAndWorkshopFS(map[string]string{"actions.yaml": actionYAML})
	files, diags := spec.LoadFS(fs, ".")
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS errors: %v", diags)
	}
	_, cDiags := spec.Compile(files)

	countCode := func(code, substr string) int {
		n := 0
		for _, d := range cDiags {
			if d.Code == code && (substr == "" || strings.Contains(d.Message, substr)) {
				n++
			}
		}
		return n
	}

	if got := countCode("AT013", ""); got < 3 {
		t.Fatalf("expected >= 3 AT013 diagnostics for invalid cascading optionsFrom.filter, got %d (%v)", got, cDiags)
	}
	if countCode("AT015", "cannot bind write actionType") == 0 {
		t.Fatalf("expected AT015 rejecting write ActionType in defaultFromFunction; got %v", cDiags)
	}
	if countCode("AT015", "omits required parameter") == 0 {
		t.Fatalf("expected AT015 for missing required function parameter; got %v", cDiags)
	}
	if countCode("AT015", "must declare field") == 0 {
		t.Fatalf("expected AT015 for struct output without field; got %v", cDiags)
	}
	if countCode("AT015", "duplicate section id") == 0 {
		t.Fatalf("expected AT015 for duplicate section id; got %v", cDiags)
	}
	if countCode("AT015", "listed in multiple sections") == 0 {
		t.Fatalf("expected AT015 for parameter listed in multiple sections; got %v", cDiags)
	}
	if got := countCode("AT015", "cyclic parameter dependency"); got < 3 {
		t.Fatalf("expected >= 3 AT015 cycle diagnostics (selfLoop, alpha<->beta, stepA->stepC->stepB->stepA), got %d (%v)", got, cDiags)
	}
}

func TestWorkshopCrossAppNavigateOpenActionDrawerAndTreeTableValid(t *testing.T) {
	// Place appA before appB in file order AND appB navigating back to appA to prove cross-app post-pass is order-independent.
	actionYAML := `actionType:
  apiName: updateWarehouseStatus
  parameters:
    warehouse: { type: objectRef<Warehouse>, required: true }
    status: { type: string, required: true }
  rules:
    - modifyObject:
        object: "{{warehouse}}"
        set:
          status: "{{status}}"
`
	viewsYAML := `workshopApps:
  - apiName: controlTowerApp
    displayName: Control Tower
    variables:
      - name: orders
        kind: objectSet
        objectType: SupplyOrder
      - name: selectedOrder
        kind: selectedObject
        objectType: SupplyOrder
      - name: activeRegion
        kind: scalar
        defaultValue: APAC
    pages:
      - id: overview
        title: Overview
        widgets:
          - id: navButtons
            kind: button_group
            buttons:
              - id: jumpTree
                label: Open Warehouse Tree
                events:
                  - kind: navigateApp
                    targetApp: warehouseTreeApp
                    pageId: treePage
                    variableBindings:
                      targetOrder: "{{vars.selectedOrder}}"
                      regionTag: "{{vars.activeRegion}}"
  - apiName: warehouseTreeApp
    displayName: Warehouse Tree App
    variables:
      - name: warehouses
        kind: objectSet
        objectType: Warehouse
      - name: selectedWarehouse
        kind: selectedObject
        objectType: Warehouse
      - name: targetOrder
        kind: selectedObject
        objectType: SupplyOrder
      - name: regionTag
        kind: scalar
    pages:
      - id: treePage
        title: Tree Page
        widgets:
          - id: treeTable
            kind: tree_table
            title: Warehouse Hierarchy
            inputVariable: warehouses
            outputVariable: selectedWarehouse
            parentProperty: parentWarehouseId
            maxDepth: 6
            columns: [warehouseId, name, region, status]
            multiSelect: true
            bulkActions:
              - id: bulkPause
                label: Mark Constrained
                actionType: updateWarehouseStatus
                objectParam: warehouse
                paramBindings:
                  status: "'CONSTRAINED'"
            inlineEdit:
              - property: status
                actionType: updateWarehouseStatus
                objectParam: warehouse
                valueParam: status
            events:
              onRowClick:
                - kind: openActionDrawer
                  actionType: updateWarehouseStatus
                  title: Update Warehouse
                  paramBindings:
                    warehouse: "{{row.pk}}"
          - id: backBtns
            kind: button_group
            buttons:
              - id: goBack
                label: Back
                events:
                  - kind: navigateApp
                    targetApp: controlTowerApp
                    pageId: overview
                    variableBindings:
                      selectedOrder: "{{vars.targetOrder}}"
`
	fs := baseActionAndWorkshopFS(map[string]string{
		"action.yaml": actionYAML,
		"views.yaml":  viewsYAML,
	})
	files, diags := spec.LoadFS(fs, ".")
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS errors: %v", diags)
	}
	v, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sDiags := v.Check(files); sDiags.HasErrors(false) {
		t.Fatalf("schema errors: %v", sDiags)
	}
	ont, cDiags := spec.Compile(files)
	if cDiags.HasErrors(false) {
		t.Fatalf("Compile errors: %v", cDiags)
	}
	treeApp := ont.WorkshopApps["warehouseTreeApp"]
	if treeApp == nil || len(treeApp.Pages) != 1 || treeApp.Pages[0].Widgets[0].Kind != "tree_table" || treeApp.Pages[0].Widgets[0].MaxDepth != 6 {
		t.Fatalf("unexpected compiled tree_table app: %+v", treeApp)
	}
}

func TestWorkshopCrossAppAndTreeTableRejectsInvalidVW007AndVW013(t *testing.T) {
	viewsYAML := `workshopApps:
  - apiName: targetApp
    variables:
      - name: orders
        kind: objectSet
        objectType: SupplyOrder
      - name: chosenOrder
        kind: selectedObject
        objectType: SupplyOrder
    pages:
      - id: mainPage
        title: Main
        widgets:
          - id: ordersTbl
            kind: object_table
            inputVariable: orders
            parentProperty: orderId
  - apiName: brokenCallerApp
    variables:
      - name: warehouses
        kind: objectSet
        objectType: Warehouse
      - name: orders
        kind: objectSet
        objectType: SupplyOrder
      - name: chosenWh
        kind: selectedObject
        objectType: Warehouse
    pages:
      - id: p1
        title: P1
        widgets:
          - id: navBtns
            kind: button_group
            buttons:
              - id: b1
                label: Missing Target App
                events:
                  - kind: navigateApp
              - id: b2
                label: Unknown Target App
                events:
                  - kind: navigateApp
                    targetApp: ghostApp
              - id: b3
                label: Bad Page And NonScalar Var
                events:
                  - kind: navigateApp
                    targetApp: targetApp
                    pageId: noSuchPage
                    variableBindings:
                      orders: "x"
                      unknownTargetVar: "{{vars.ghostSrcVar}}"
              - id: b4
                label: Bad Action Drawer
                events:
                  - kind: openActionDrawer
                    actionType: unknownAction
          - id: treeMissingParent
            kind: tree_table
            inputVariable: warehouses
            maxDepth: 11
          - id: treeNotSelfFK
            kind: tree_table
            inputVariable: orders
            parentProperty: materialId
          - id: treeWrongInputKind
            kind: tree_table
            inputVariable: chosenWh
            parentProperty: parentWarehouseId
`
	fs := baseActionAndWorkshopFS(map[string]string{"views.yaml": viewsYAML})
	files, diags := spec.LoadFS(fs, ".")
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS errors: %v", diags)
	}
	_, cDiags := spec.Compile(files)

	countCode := func(code, substr string) int {
		n := 0
		for _, d := range cDiags {
			if d.Code == code && (substr == "" || strings.Contains(d.Message, substr)) {
				n++
			}
		}
		return n
	}

	if countCode("VW007", "requires targetApp") == 0 {
		t.Fatalf("expected VW007 for missing targetApp; got %v", cDiags)
	}
	if countCode("VW007", "unknown targetApp") == 0 {
		t.Fatalf("expected VW007 for unknown targetApp; got %v", cDiags)
	}
	if countCode("VW007", "unknown pageId") == 0 {
		t.Fatalf("expected VW007 for unknown pageId on targetApp; got %v", cDiags)
	}
	if countCode("VW007", "only scalar and selectedObject") == 0 {
		t.Fatalf("expected VW007 rejecting objectSet target variable binding; got %v", cDiags)
	}
	if countCode("VW007", "openActionDrawer references unknown actionType") == 0 {
		t.Fatalf("expected VW007 for openActionDrawer unknown actionType; got %v", cDiags)
	}
	if countCode("VW013", "does not support parentProperty/maxDepth") == 0 {
		t.Fatalf("expected VW013 rejecting parentProperty on object_table; got %v", cDiags)
	}
	if countCode("VW013", "maxDepth must be between 1 and 10") == 0 {
		t.Fatalf("expected VW013 rejecting maxDepth=11; got %v", cDiags)
	}
	if countCode("VW013", "requires parentProperty") == 0 {
		t.Fatalf("expected VW013 rejecting missing parentProperty; got %v", cDiags)
	}
	if countCode("VW013", "self-referential single-valued foreignKey linkType") == 0 {
		t.Fatalf("expected VW013 rejecting non-self-referential parentProperty; got %v", cDiags)
	}
	if countCode("VW013", "must be of kind objectSet") == 0 {
		t.Fatalf("expected VW013 rejecting selectedObject inputVariable; got %v", cDiags)
	}
}
