package spec

import "testing"

func TestSharedPropertiesDerivedAndVirtualActionLogs(t *testing.T) {
	files := withOntology(map[string]string{
		"sp.yaml": `sharedProperties:
  - apiName: baseAirport
    type: string
    sensitivity: INTERNAL
  - apiName: tags
    type: "array<string>"
    sensitivity: PUBLIC
`,
		"iface.yaml": `interfaceTypes:
  - apiName: BaseAsset
    properties:
      baseAirport: { sharedProperty: baseAirport, required: true }
      tags:        { sharedProperty: tags }
      location:    { type: geopoint }
    links:
      - { apiName: workOrders, target: WorkOrder, cardinality: MANY }
`,
		"aircraft.yaml": `objectType:
  apiName: Aircraft
  primaryKey: tailNumber
  titleProperty: tailNumber
  implements: [BaseAsset]
  authz:
    fgaType: aircraft
    tuples:
      - { relation: base, target: "base:{{baseAirport}}" }
  properties:
    tailNumber:  { type: string, required: true }
    baseAirport: { sharedProperty: baseAirport, required: true }
    tags:        { sharedProperty: tags }
    location:    { type: geopoint }
    secretNote:  { type: string, sensitivity: CONFIDENTIAL, visibleToRelation: can_ground }
    openOrderCount:
      type: long
      derived:
        aggregate:
          link: workOrders
          op: count
          where: { field: status, eq: OPEN }
  datasource:
    connector: mro_db
    table: public.aircraft
`,
		"wo.yaml": `objectType:
  apiName: WorkOrder
  primaryKey: workOrderId
  titleProperty: summary
  properties:
    workOrderId: { type: string, required: true }
    summary:     { type: string, required: true }
    status:      { type: string, required: true }
    priority:    { type: integer }
    tailNumber:  { type: string, required: true }
    aircraftBase:
      type: string
      derived:
        select: { link: aircraft, property: baseAirport }
    displayLabel:
      type: string
      derived:
        expr:
          op: concat
          args:
            - { property: workOrderId }
            - { literal: ": " }
            - { property: summary }
  datasource:
    connector: mro_db
    table: public.work_orders
`,
		"links.yaml": `linkTypes:
  - apiName: aircraftWorkOrders
    from: { objectType: Aircraft, apiName: workOrders, cardinality: MANY }
    to:   { objectType: WorkOrder, apiName: aircraft, cardinality: ONE }
    foreignKey: { on: WorkOrder, property: tailNumber }
`,
		"action.yaml": `actionType:
  apiName: closeWorkOrder
  displayName: 关闭工单
  actionLog: true
  parameters:
    workOrder: { type: objectRef<WorkOrder>, required: true }
  rules:
    - modifyObject:
        object: "{{workOrder}}"
        set: { status: DONE }
`,
	})

	ont, diags := compileMap(t, files)
	if diags.HasErrors(false) {
		t.Fatalf("unexpected errors: %v (%v)", diags.Codes(), diags)
	}
	if ont.SharedProperties["baseAirport"] == nil || ont.SharedProperties["tags"].Type.Base != TArray {
		t.Fatalf("sharedProperties = %+v", ont.SharedProperties)
	}
	ac := ont.ObjectTypes["Aircraft"]
	if ac.Properties["tags"].Sensitivity != SensPublic {
		t.Errorf("shared sensitivity not inherited: %s", ac.Properties["tags"].Sensitivity)
	}
	if ac.Properties["secretNote"].VisibleToRelation != "can_ground" {
		t.Errorf("visibleToRelation = %q", ac.Properties["secretNote"].VisibleToRelation)
	}
	if !ac.Properties["openOrderCount"].IsDerived() || ac.Properties["openOrderCount"].Column != "" {
		t.Errorf("derived property must not get a source column: %+v", ac.Properties["openOrderCount"])
	}

	refs, types := ont.DerivedSources("WorkOrder", "aircraftBase")
	if len(refs) != 1 || refs[0].Type != "Aircraft" || refs[0].Field != "baseAirport" || len(types) != 1 || types[0] != "Aircraft" {
		t.Errorf("DerivedSources = %v, %v", refs, types)
	}

	// Zero-copy virtual [Log] object type + ActionLog interface + virtual M:N link.
	logOT := ont.ObjectTypes["CloseWorkOrderLog"]
	if logOT == nil || !logOT.IsVirtual() || !logOT.ImplementsInterface(ActionLogInterfaceName) {
		t.Fatalf("CloseWorkOrderLog = %+v", logOT)
	}
	if ont.InterfaceTypes[ActionLogInterfaceName] == nil {
		t.Fatal("ActionLog interface was not synthesized")
	}
	nav, ok := ont.Navigate("WorkOrder", "closeWorkOrderLogs")
	if !ok || !nav.Link.IsVirtual() || nav.Target != "CloseWorkOrderLog" || !nav.Many {
		t.Fatalf("WorkOrder.closeWorkOrderLogs = %+v, %v", nav, ok)
	}
	backNav, ok := ont.Navigate("CloseWorkOrderLog", "editedWorkOrders")
	if !ok || backNav.Target != "WorkOrder" || !backNav.Many {
		t.Fatalf("CloseWorkOrderLog.editedWorkOrders = %+v, %v", backNav, ok)
	}
}

func TestSharedPropertiesAndDerivedDiagnostics(t *testing.T) {
	base := func(extra map[string]string) map[string]string {
		m := withOntology(map[string]string{
			"wo.yaml": `objectType:
  apiName: WorkOrder
  primaryKey: id
  titleProperty: id
  properties:
    id:   { type: string, required: true }
    cost: { type: integer }
  datasource:
    connector: mro_db
    table: public.wo
`,
		})
		for k, v := range extra {
			m[k] = v
		}
		return m
	}

	cases := []struct {
		name  string
		files map[string]string
		code  string
	}{
		{
			"SP001 vector sharedProperty",
			base(map[string]string{"sp.yaml": "sharedProperties:\n  - { apiName: emb, type: vector(8) }\n"}),
			"SP001",
		},
		{
			"SP002 unknown sharedProperty",
			base(map[string]string{"a.yaml": "objectType:\n  apiName: Asset\n  primaryKey: id\n  titleProperty: id\n  properties:\n    id: { type: string, required: true }\n    tag: { sharedProperty: missing }\n"}),
			"SP002",
		},
		{
			"OT018 visibleToRelation without authz",
			base(map[string]string{"a.yaml": "objectType:\n  apiName: Asset\n  primaryKey: id\n  titleProperty: id\n  properties:\n    id: { type: string, required: true }\n    secret: { type: string, sensitivity: CONFIDENTIAL, visibleToRelation: manager }\n"}),
			"OT018",
		},
		{
			"OT019 derived cycle",
			base(map[string]string{"a.yaml": `objectType:
  apiName: Asset
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    valX:
      type: integer
      derived:
        expr: { op: add, args: [{ property: valY }, { literal: 1 }] }
    valY:
      type: integer
      derived:
        expr: { op: add, args: [{ property: valX }, { literal: 1 }] }
`}),
			"OT019",
		},
		{
			"AT004 action modifies derived property",
			base(map[string]string{
				"a.yaml": `objectType:
  apiName: Asset
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    base: { type: integer }
    doubled:
      type: integer
      derived:
        expr: { op: mul, args: [{ property: base }, { literal: 2 }] }
`,
				"act.yaml": `actionType:
  apiName: badEdit
  parameters:
    item: { type: objectRef<Asset>, required: true }
  rules:
    - modifyObject: { object: "{{item}}", set: { doubled: "10" } }
`,
			}),
			"AT004",
		},
		{
			"IF004 unknown interface link target",
			base(map[string]string{"i.yaml": "interfaceType:\n  apiName: Linked\n  links:\n    - { apiName: rel, target: Ghost, cardinality: ONE }\n"}),
			"IF004",
		},
		{
			"IM002 missing interface link on implementer",
			base(map[string]string{
				"i.yaml": "interfaceType:\n  apiName: Linked\n  properties:\n    id: { type: string, required: true }\n  links:\n    - { apiName: rel, target: WorkOrder, cardinality: ONE }\n",
				"a.yaml": "objectType:\n  apiName: Asset\n  primaryKey: id\n  titleProperty: id\n  implements: [Linked]\n  properties:\n    id: { type: string, required: true }\n",
			}),
			"IM002",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := compileMap(t, tc.files)
			if !hasCode(diags, tc.code) {
				t.Errorf("expected %s, got %v (%v)", tc.code, diags.Codes(), diags)
			}
		})
	}
}
