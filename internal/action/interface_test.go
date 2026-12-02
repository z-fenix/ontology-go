package action

import (
	"context"
	"os"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// interfaceOntology declares Taggable, two implementing types (one with authz, one without so
// setTag's permission.on only ever resolves to Device), and setTag, a single action parameterized
// by objectRef<@Taggable>.
func interfaceOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	fsys := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: mro
  connectors: { mro_db: { kind: postgres, dsnRef: "env://DSN" } }
`)},
		"iface.yaml": &fstest.MapFile{Data: []byte(`interfaceType:
  apiName: Taggable
  properties: { tag: string }
`)},
		"device.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: Device
  primaryKey: deviceId
  titleProperty: deviceId
  implements: [Taggable]
  authz: { fgaType: device, tuples: [] }
  properties:
    deviceId: { type: string, required: true }
    tag:      { type: string }
  datasource: { connector: mro_db, table: public.devices }
`)},
		"gadget.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: Gadget
  primaryKey: gadgetId
  titleProperty: gadgetId
  implements: [Taggable]
  authz: { fgaType: gadget, tuples: [] }
  properties:
    gadgetId: { type: string, required: true }
    tag:      { type: string }
  datasource: { connector: mro_db, table: public.gadgets }
`)},
		"action.yaml": &fstest.MapFile{Data: []byte(`actionType:
  apiName: setTag
  parameters:
    target: { type: objectRef<@Taggable>, required: true }
    tag:    { type: string, required: true }
  rules:
    - modifyObject: { object: "{{target}}", set: { tag: "{{tag}}" } }
  permission: { relation: viewer, on: "{{target}}" }
`)},
	}
	files, ld := spec.LoadFS(fsys, "mem")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatalf("interfaceOntology: %v", d.Codes())
	}
	ont.Version = 1
	return ont
}

func interfaceEngine(t *testing.T) (*Engine, *fakeCommitter) {
	ont := interfaceOntology(t)
	objs := &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{
		{Type: "Device", PK: "D-1"}: obj("Device", "D-1", map[string]any{"deviceId": "D-1", "tag": "old"}),
		{Type: "Gadget", PK: "G-1"}: obj("Gadget", "G-1", map[string]any{"gadgetId": "G-1", "tag": "old"}),
	}}
	c := &fakeCommitter{}
	return &Engine{Ontologies: fakeOnt{ont}, Objects: objs, Authz: fakeAuthz{}, Committer: c, Functions: NewFunctionRegistry()}, c
}

func setTag(target map[string]any, tag string) ApplyRequest {
	return ApplyRequest{ActionType: "setTag", Actor: user, Mode: ModeApply,
		Parameters: map[string]any{"target": target, "tag": tag}}
}

func TestInterfaceParamResolvesConcreteType(t *testing.T) {
	e, c := interfaceEngine(t)
	res, err := e.Apply(context.Background(), setTag(map[string]any{"type": "Device", "pk": "D-1"}, "new"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusCommitted || len(c.commits) != 1 {
		t.Fatalf("result = %+v", res)
	}
	ed := c.commits[0].Edits[0]
	if ed.Ref.Type != "Device" || ed.Ref.PK != "D-1" || ed.Changes["tag"] != "new" {
		t.Errorf("edit = %+v", ed)
	}
}

func TestInterfaceParamOtherImplementer(t *testing.T) {
	e, c := interfaceEngine(t)
	res, err := e.Apply(context.Background(), setTag(map[string]any{"type": "Gadget", "pk": "G-1"}, "new"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != StatusCommitted || c.commits[0].Edits[0].Ref.Type != "Gadget" {
		t.Fatalf("result = %+v, commits = %+v", res, c.commits)
	}
}

func TestInterfaceParamRejectsBarePK(t *testing.T) {
	e, _ := interfaceEngine(t)
	req := setTag(nil, "new")
	req.Parameters["target"] = "D-1" // bare string, no type: ambiguous under an interface param
	_, err := e.Apply(context.Background(), req)
	if code(t, err) != "INVALID_PARAMETER" {
		t.Errorf("code = %s", code(t, err))
	}
}

func TestInterfaceParamRejectsNonImplementingType(t *testing.T) {
	e, _ := interfaceEngine(t)
	req := setTag(map[string]any{"type": "Device", "pk": "D-1"}, "new")
	req.Parameters["target"] = map[string]any{"type": "WorkOrderDoesNotExist", "pk": "X"}
	if code(t, func() error { _, err := e.Apply(context.Background(), req); return err }()) != "INVALID_PARAMETER" {
		t.Error("a non-implementing (and unknown) object type must be rejected")
	}
}

func TestInterfaceParamExampleOntologyUnaffected(t *testing.T) {
	// Guards the deliberate scope cut: the shipped example ontology does not exercise
	// objectRef<@Interface> through any action parameter, only through StatusTracked on
	// WorkOrder/Aircraft (query-time use). If this ever changes, the codegen/MCP risk noted in
	// the batch checklist needs re-evaluating together with it.
	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatalf("example ontology: %v", d.Codes())
	}
	for _, at := range ont.ActionTypes {
		for _, p := range at.Parameters {
			if p.Type.Interface != "" {
				t.Errorf("%s.%s uses an interface-typed objectRef; re-check SDK/OpenAPI/MCP codegen before keeping this", at.APIName, p.APIName)
			}
		}
	}
}
