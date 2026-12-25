//go:build integration

package automate

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// facilities replaces the ontology of f by one with the interface Facility, which two stored object types and a virtual
// table implement.
func (f *fixture) facilities(t *testing.T) {
	t.Helper()
	facility := func(apiName, extra string) string {
		return `objectType:
  apiName: ` + apiName + `
  primaryKey: id
  titleProperty: id
  implements: [Facility]
  properties:
    id: { type: string, required: true }
    status: { type: string, required: true }
` + extra
	}
	files := fstest.MapFS{}
	for name, content := range map[string]string{
		"ontology.yaml": `ontology:
  apiName: mro
  displayName: MRO
  connectors: { carriers: { kind: postgres, dsnRef: "vault://x" } }
`,
		"facility.yaml": `interfaceTypes:
  - apiName: Facility
    properties:
      status: { type: string, required: true }
`,
		"plant.yaml":     facility("Plant", ""),
		"warehouse.yaml": facility("Warehouse", ""),
		"carrier.yaml":   facility("CarrierSite", "  datasource: { connector: carriers, mode: VIRTUAL, table: public.carrier_site }\n"),
		"notify.yaml": `actionType:
  apiName: notifyFacility
  parameters:
    facility: { type: "objectRef<@Facility>", required: true }
  rules:
    - modifyObject: { object: "{{facility}}", set: { status: "'NOTIFIED'" } }
`,
	} {
		files[name] = &fstest.MapFile{Data: []byte(content)}
	}
	loaded, ld := spec.LoadFS(files, "mem")
	ont, cd := spec.Compile(loaded)
	if diags := append(ld, cd...); diags.HasErrors(false) {
		t.Fatalf("compile: %v", diags)
	}
	ont.Version = 1
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range ddl {
		if _, err := f.pool.Exec(f.ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	f.ont = ont
}

// A virtual table among the implementations of an interface does not keep the stored objects from triggering.
func TestIntegrationThresholdOfAnInterfaceLeavesVirtualTablesOut(t *testing.T) {
	limit := 2
	for name, condition := range map[string]string{
		EvalModeSQLAggregate: `object.status == "DOWN"`,
		EvalModeCELScan:      `object.status.matches("^DOWN$")`,
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.facilities(t)
			f.only(&spec.AutomationType{
				APIName: "facilitiesDown",
				Trigger: spec.AutomationTrigger{ObjectSet: &spec.AutomationObjectSetTrigger{InterfaceType: "Facility", Mode: "THRESHOLD",
					Condition: condition, ThresholdOp: "gte", ThresholdValue: &limit}},
				Action: spec.AutomationAction{Type: "notifyFacility"},
			})
			facility := func(op objstore.EditOp, typ, pk, status string) {
				f.apply(t, objstore.Edit{Op: op, Ref: objstore.ObjectRef{Type: typ, PK: pk}, Changes: map[string]any{"status": status}})
			}
			facility(objstore.OpCreate, "Plant", "P-1", "DOWN")
			facility(objstore.OpCreate, "Warehouse", "W-1", "OPEN")
			app := &polyRecordingApplier{}
			w := f.watcher(app)
			if err := w.checkOnce(f.ctx); err != nil {
				t.Errorf("below the threshold: %v", err)
			}
			facility(objstore.OpModify, "Warehouse", "W-1", "DOWN")
			if err := w.checkOnce(f.ctx); err != nil {
				t.Errorf("at the threshold: %v", err)
			}
			var ran []string
			for _, c := range app.calls {
				ran = append(ran, fmt.Sprint(c.Parameters["facility"].(map[string]any)["pk"]))
			}
			slices.Sort(ran)
			if strings.Join(ran, " ") != "P-1 W-1" {
				t.Errorf("ran for %v, want both facilities", ran)
			}
		})
	}
}

// A trigger that watches a virtual table alone cannot work, and says so.
func TestIntegrationThresholdOfAVirtualTable(t *testing.T) {
	f := setup(t)
	f.facilities(t)
	at := fleetGrounded(1, "x")
	at.Trigger.ObjectSet.ObjectType = "CarrierSite"
	f.only(at)
	if err := f.watcher(&recordingApplier{}).checkOnce(f.ctx); err == nil || !strings.Contains(err.Error(), "objects of CarrierSite are not stored here and cannot be watched") {
		t.Errorf("watching a virtual table: %v", err)
	}
}
