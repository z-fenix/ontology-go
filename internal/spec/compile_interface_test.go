package spec

import "testing"

const ifaceOK = `interfaceType:
  apiName: Taggable
  displayName: 可贴标签
  properties:
    tag: string
`

const workOrderImpl = `objectType:
  apiName: WorkOrder
  primaryKey: workOrderId
  titleProperty: workOrderId
  implements: [Taggable]
  properties:
    workOrderId: { type: string, required: true }
    tag:         { type: string }
    status:      { type: string }
  datasource:
    connector: mro_db
    table: public.work_orders
`

func TestInterfaceCompileOK(t *testing.T) {
	ont, diags := compileMap(t, withOntology(map[string]string{"i.yaml": ifaceOK, "wo.yaml": workOrderImpl}))
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags.Codes())
	}
	it := ont.InterfaceTypes["Taggable"]
	if it == nil || len(it.PropertyOrder) != 1 || it.Properties["tag"].Type.Base != TString {
		t.Fatalf("interface = %+v", it)
	}
	wo := ont.ObjectTypes["WorkOrder"]
	if len(wo.Implements) != 1 || wo.Implements[0] != "Taggable" || !wo.ImplementsInterface("Taggable") {
		t.Fatalf("implements = %v", wo.Implements)
	}
}

func TestInterfaceDiagnostics(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		code  string
	}{
		{"IF001 duplicate interface", withOntology(map[string]string{"a.yaml": ifaceOK, "b.yaml": ifaceOK}), "IF001"},
		{"IF002 non-scalar property", withOntology(map[string]string{"i.yaml": replace(ifaceOK, "tag: string", "tag: { type: objectRef<WorkOrder> }")}), "IF002"},
		{"IF003 no properties (warning)", withOntology(map[string]string{"i.yaml": "interfaceType:\n  apiName: Empty\n  properties: {}\n"}), "IF003"},
		{"IM001 unknown interface", withOntology(map[string]string{"wo.yaml": replace(workOrderImpl, "implements: [Taggable]", "implements: [Nope]")}), "IM001"},
		{"IM001 implements twice", withOntology(map[string]string{"i.yaml": ifaceOK, "wo.yaml": replace(workOrderImpl, "implements: [Taggable]", "implements: [Taggable, Taggable]")}), "IM001"},
		{
			"IM002 missing property",
			withOntology(map[string]string{"i.yaml": ifaceOK, "wo.yaml": replace(workOrderImpl, "    tag:         { type: string }\n", "")}),
			"IM002",
		},
		{
			"IM002 wrong type",
			withOntology(map[string]string{"i.yaml": ifaceOK, "wo.yaml": replace(workOrderImpl, "tag:         { type: string }", "tag:         { type: integer }")}),
			"IM002",
		},
		{
			"IM002 interface requires required, object type does not",
			withOntology(map[string]string{
				"i.yaml": replace(ifaceOK, "tag: string", "tag: { type: string, required: true }"), "wo.yaml": workOrderImpl,
			}),
			"IM002",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := compileMap(t, tc.files)
			if !hasCode(diags, tc.code) {
				t.Errorf("expected %s, got %v", tc.code, diags.Codes())
			}
		})
	}
}

// aircraftTaggable and setTagAction together declare an action type whose single parameter is
// objectRef<@Taggable>, to test the parser and AT009.
const aircraftTaggable = `objectType:
  apiName: Aircraft
  primaryKey: tailNumber
  titleProperty: tailNumber
  implements: [Taggable]
  authz: { fgaType: aircraft, tuples: [] }
  properties:
    tailNumber: { type: string, required: true }
    tag:        { type: string }
  datasource:
    connector: mro_db
    table: public.aircraft
`

const setTagAction = `actionType:
  apiName: setTag
  parameters:
    target: { type: objectRef<@Taggable>, required: true }
    tag:    { type: string, required: true }
  rules:
    - modifyObject: { object: "{{target}}", set: { tag: "{{tag}}" } }
  permission: { relation: viewer, on: "{{target}}" }
`

func TestInterfaceObjectRefParam(t *testing.T) {
	ont, diags := compileMap(t, withOntology(map[string]string{"i.yaml": ifaceOK, "ac.yaml": aircraftTaggable, "at.yaml": setTagAction}))
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags.Codes())
	}
	at := ont.ActionTypes["setTag"]
	if at == nil {
		t.Fatal("setTag not compiled")
	}
	pt := at.Parameters["target"].Type
	if pt.Kind != KindObjectRef || pt.Interface != "Taggable" || pt.ObjectType != "" {
		t.Errorf("target type = %+v", pt)
	}
}

func TestInterfaceObjectRefParam_AT009WhenOneImplementerLacksAuthz(t *testing.T) {
	// WorkOrder implements Taggable but has no authz block, so permission.on through the
	// interface cannot be statically guaranteed to work for every implementer.
	_, diags := compileMap(t, withOntology(map[string]string{
		"i.yaml": ifaceOK, "ac.yaml": aircraftTaggable, "wo.yaml": workOrderImpl, "at.yaml": setTagAction,
	}))
	if !hasCode(diags, "AT009") {
		t.Errorf("expected AT009, got %v", diags.Codes())
	}
}

func TestInterfaceObjectRefParam_UnknownInterface(t *testing.T) {
	_, diags := compileMap(t, withOntology(map[string]string{
		"i.yaml": ifaceOK, "ac.yaml": aircraftTaggable,
		"at.yaml": replace(setTagAction, "objectRef<@Taggable>", "objectRef<@Nope>"),
	}))
	if !hasCode(diags, "AT002") {
		t.Errorf("expected AT002, got %v", diags.Codes())
	}
}
