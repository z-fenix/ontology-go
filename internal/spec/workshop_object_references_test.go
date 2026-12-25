package spec_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

// objectReferenceFS adds actions that take a concrete type, a sub-interface and the root interface.
func objectReferenceFS() fstest.MapFS {
	fsys := polymorphicBaseFS()
	fsys["actions/typed.yaml"] = &fstest.MapFile{Data: []byte(`
actionTypes:
  - apiName: groundAircraft
    displayName: Ground Aircraft
    parameters:
      aircraft: { type: "objectRef<Aircraft>", required: true }
      note: { type: string }
    rules:
      - modifyObject:
          object: "{{aircraft}}"
          set: { status: "GROUNDED" }
  - apiName: inspectFlyingAsset
    displayName: Inspect Flying Asset
    parameters:
      asset: { type: "objectRef<@FlyingAsset>", required: true }
    rules:
      - modifyObject:
          object: "{{asset}}"
          set: { status: "INSPECTING" }
`)}
	return fsys
}

const objectReferenceVariables = `
    variables:
      - { name: assets, kind: objectSet, interfaceType: Asset }
      - { name: selectedAsset, kind: selectedObject, interfaceType: Asset }
      - { name: flyingAssets, kind: objectSet, interfaceType: FlyingAsset }
      - { name: selectedFlying, kind: selectedObject, interfaceType: FlyingAsset }
      - { name: aircraftSet, kind: objectSet, objectType: Aircraft }
      - { name: droneSet, kind: objectSet, objectType: Drone }
      - { name: facilitySet, kind: objectSet, objectType: Facility }
      - { name: selectedAircraft, kind: selectedObject, objectType: Aircraft }
      - { name: selectedFacility, kind: selectedObject, objectType: Facility }
      - { name: hint, kind: scalar, defaultValue: "" }
`

// compileWorkshopWidget compiles an app holding one widget, next to a target app for navigateApp.
func compileWorkshopWidget(t *testing.T, widget string) spec.Diagnostics {
	t.Helper()
	fsys := objectReferenceFS()
	fsys["views/app.yaml"] = &fstest.MapFile{Data: []byte(`
workshopApps:
  - apiName: assetDesk
    displayName: Asset Desk` + objectReferenceVariables + `
    widgets:
` + widget + `
  - apiName: inspectionDesk
    displayName: Inspection Desk
    variables:
      - { name: anyAsset, kind: selectedObject, interfaceType: Asset }
      - { name: flyingAsset, kind: selectedObject, interfaceType: FlyingAsset }
      - { name: aircraft, kind: selectedObject, objectType: Aircraft }
      - { name: text, kind: scalar, defaultValue: "" }
    widgets:
      - { id: detail, kind: object_view, inputVariable: anyAsset }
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
		t.Fatalf("schema diagnostics: %+v", sdiags)
	}
	_, diags := spec.Compile(files)
	return diags
}

func errorsOf(diags spec.Diagnostics) []spec.Diagnostic {
	var out []spec.Diagnostic
	for _, d := range diags {
		if d.Severity == spec.SevError {
			out = append(out, d)
		}
	}
	return out
}

// eventAt returns a widget that runs events from the named place.
func eventAt(place, event string) string {
	switch place {
	case "button":
		return fmt.Sprintf(`
      - id: ops
        kind: button_group
        buttons:
          - id: btnRun
            label: Run
            events:
              - %s`, event)
	case "onRowClick", "onActionSuccess":
		return fmt.Sprintf(`
      - id: tbl
        kind: object_table
        inputVariable: assets
        columns: [status]
        events:
          %s:
            - %s`, place, event)
	case "onChartClick":
		return fmt.Sprintf(`
      - id: ch
        kind: chart
        inputVariable: assets
        chart: { chartType: bar, groupBy: status, metricOp: count }
        events:
          onChartClick:
            - %s`, event)
	case "map layer":
		return fmt.Sprintf(`
      - id: smap
        kind: spatial_map
        inputVariable: aircraftSet
        layers:
          - { id: fleet, inputVariable: aircraftSet, geoProperty: location }
          - { id: everything, inputVariable: assets, geoProperty: location }
        events:
          onRowClick:
            - %s`, event)
	case "queue":
		return fmt.Sprintf(`
      - id: triage
        kind: operational_queue
        inputVariable: assets
        queue: { slaDueProperty: slaDueAt }
        events:
          onRowClick:
            - %s`, event)
	}
	panic("unknown place " + place)
}

func TestWorkshopActionsMustAcceptTheInterfaceOfTheirObject(t *testing.T) {
	const onAircraft = "kind: %s, actionType: groundAircraft, paramBindings: { aircraft: %q }"
	cases := []struct {
		name   string
		widget string
		want   []string // every fragment must be in the diagnostic
	}{
		{"button runs an action", eventAt("button", "{ "+fmt.Sprintf(onAircraft, "runAction", "{{vars.selectedAsset}}")+" }"),
			[]string{`button "btnRun"`, `widget "ops"`, `"aircraft"`, "Aircraft", "@Asset"}},
		{"button opens a drawer", eventAt("button", "{ "+fmt.Sprintf(onAircraft, "openDrawer", "selectedAsset")+" }"),
			[]string{`button "btnRun"`, `widget "ops"`}},
		{"button opens an action drawer", eventAt("button", "{ "+fmt.Sprintf(onAircraft, "openActionDrawer", "{{vars.selectedAsset.pk}}")+" }"),
			[]string{`button "btnRun"`, `widget "ops"`}},
		{"row click", eventAt("onRowClick", "{ "+fmt.Sprintf(onAircraft, "runAction", "{{row.pk}}")+" }"),
			[]string{`widget "tbl"`, "@Asset"}},
		{"row click without braces", eventAt("onRowClick", "{ "+fmt.Sprintf(onAircraft, "openDrawer", "row")+" }"),
			[]string{`widget "tbl"`}},
		{"action success", eventAt("onActionSuccess", "{ "+fmt.Sprintf(onAircraft, "runAction", "row.pk")+" }"),
			[]string{`widget "tbl"`}},
		{"chart click", eventAt("onChartClick", "{ "+fmt.Sprintf(onAircraft, "runAction", "{{vars.selectedAsset}}")+" }"),
			[]string{`widget "ch"`}},
		{"queue row click", eventAt("queue", "{ "+fmt.Sprintf(onAircraft, "openActionDrawer", "{{row}}")+" }"),
			[]string{`widget "triage"`}},
		{"map layer", eventAt("map layer", "{ "+fmt.Sprintf(onAircraft, "openActionDrawer", "{{row.pk}}")+" }"),
			[]string{`widget "smap"`, `"everything"`, "@Asset"}},
		{"sub-interface of the variable", eventAt("button", `{ kind: runAction, actionType: inspectFlyingAsset, paramBindings: { asset: "{{vars.selectedAsset}}" } }`),
			[]string{`button "btnRun"`, "@FlyingAsset", "@Asset"}},
		{"primary key property", eventAt("onRowClick", "{ "+fmt.Sprintf(onAircraft, "runAction", "{{row.id}}")+" }"),
			[]string{`widget "tbl"`}},
		{"action panel", `
      - id: panel
        kind: action_panel
        actionType: groundAircraft
        paramBindings: { aircraft: selectedAsset }`,
			[]string{`widget "panel"`, `"aircraft"`, "@Asset"}},
		{"bulk action on a widget that also names an object type", `
      - id: tbl
        kind: object_table
        objectType: Aircraft
        inputVariable: assets
        columns: [status]
        bulkActions:
          - { id: ground, label: Ground, actionType: groundAircraft, objectParam: aircraft }`,
			[]string{`"ground"`, "@Asset"}},
		{"inline edit on a widget that also names an object type", `
      - id: tbl
        kind: object_table
        objectType: Aircraft
        inputVariable: assets
        columns: [status]
        inlineEdit:
          - { property: status, actionType: groundAircraft, objectParam: aircraft, valueParam: note }`,
			[]string{`"status"`, "@Asset"}},
		{"queue action on a widget that also names an object type", `
      - id: triage
        kind: operational_queue
        objectType: Aircraft
        inputVariable: assets
        queue:
          slaDueProperty: slaDueAt
          claimAction: { actionType: groundAircraft, objectParam: aircraft }`,
			[]string{"claimAction", "@Asset"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := errorsOf(compileWorkshopWidget(t, tc.widget))
			if len(errs) != 1 || errs[0].Code != "VW015" {
				t.Fatalf("want exactly one VW015, got %+v", errs)
			}
			for _, w := range tc.want {
				if !strings.Contains(errs[0].Message, w) {
					t.Errorf("diagnostic does not mention %s: %s", w, errs[0].Message)
				}
			}
		})
	}
}

func TestWorkshopActionsMustAcceptTheObjectTypeOfTheirObject(t *testing.T) {
	const onAircraft = "{ kind: %s, actionType: groundAircraft, paramBindings: { aircraft: %q } }"
	facilityRow := func(place, event string) string {
		return strings.Replace(eventAt(place, event), "inputVariable: assets\n        columns: [status]", "inputVariable: facilitySet\n        columns: [name]", 1)
	}
	board := func(kind, config string) string {
		return fmt.Sprintf(`
      - id: board
        kind: %s
        inputVariable: droneSet
        actionType: groundAircraft
        %s`, kind, config)
	}
	cases := []struct {
		name   string
		widget string
		code   string
		want   []string
	}{
		{"button runs an action", eventAt("button", fmt.Sprintf(onAircraft, "runAction", "{{vars.selectedFacility}}")), "VW007",
			[]string{`button "btnRun"`, `widget "ops"`, `"aircraft"`, "only Aircraft", `variable "selectedFacility"`, "objectType Facility"}},
		{"button opens a drawer", eventAt("button", fmt.Sprintf(onAircraft, "openDrawer", "selectedFacility")), "VW007", []string{`button "btnRun"`}},
		{"button opens an action drawer", eventAt("button", fmt.Sprintf(onAircraft, "openActionDrawer", "{{vars.selectedFacility.pk}}")), "VW007", []string{`button "btnRun"`}},
		{"row click", facilityRow("onRowClick", fmt.Sprintf(onAircraft, "runAction", "{{row.pk}}")), "VW007", []string{`widget "tbl"`, "Facility"}},
		{"map layer", strings.Replace(eventAt("map layer", fmt.Sprintf(onAircraft, "openActionDrawer", "{{row.pk}}")), "inputVariable: assets", "inputVariable: droneSet", 1), "VW007",
			[]string{`widget "smap"`, `layer "everything"`, "Drone"}},
		{"type without the interface", eventAt("button", `{ kind: runAction, actionType: flagAsset, paramBindings: { asset: "{{vars.selectedFacility}}" } }`), "VW007",
			[]string{"only @Asset", "Facility"}},
		{"action panel", `
      - id: panel
        kind: action_panel
        actionType: groundAircraft
        paramBindings: { aircraft: selectedFacility }`, "VW003", []string{`widget "panel"`, "Facility"}},
		{"kanban board", board("kanban_board", "objectParam: aircraft"), "VW003", []string{`widget "board"`, `"aircraft"`, "Drone"}},
		{"kanban board without a matching parameter", board("kanban_board", "groupByProperty: status"), "VW003", []string{`widget "board"`, "groundAircraft", "Drone"}},
		{"editable grid", board("editable_grid", "objectParam: aircraft"), "VW003", []string{`widget "board"`, "Drone"}},
		{"gantt timeline", board("gantt_timeline", "objectParam: aircraft\n        editable: true\n        startParam: note"), "VW003", []string{`widget "board"`, "Drone"}},
		{"bulk action on a widget that names another object type", `
      - id: tbl
        kind: object_table
        objectType: Aircraft
        inputVariable: droneSet
        columns: [status]
        bulkActions:
          - { id: ground, label: Ground, actionType: groundAircraft, objectParam: aircraft }`, "VW011", []string{`"ground"`, "Drone"}},
		{"navigation", eventAt("button", `{ kind: navigateApp, targetApp: inspectionDesk, variableBindings: { aircraft: "{{vars.selectedFacility}}" } }`), "VW007",
			[]string{`button "btnRun"`, `"inspectionDesk"`, "only Aircraft", "Facility"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := errorsOf(compileWorkshopWidget(t, tc.widget))
			if len(errs) != 1 || errs[0].Code != tc.code {
				t.Fatalf("want exactly one %s, got %+v", tc.code, errs)
			}
			for _, w := range tc.want {
				if !strings.Contains(errs[0].Message, w) {
					t.Errorf("diagnostic does not mention %s: %s", w, errs[0].Message)
				}
			}
		})
	}

	accepted := map[string]string{
		// Types that share keys on purpose bind the property that holds the key.
		"key property":                eventAt("button", `{ kind: runAction, actionType: groundAircraft, paramBindings: { aircraft: "{{vars.selectedFacility.facilityId}}" } }`),
		"implementing type":           eventAt("button", `{ kind: runAction, actionType: flagAsset, paramBindings: { asset: "{{vars.selectedAircraft}}" } }`),
		"board with a matching type":  strings.Replace(board("kanban_board", "objectParam: aircraft"), "droneSet", "aircraftSet", 1),
		"board finds the parameter":   strings.Replace(board("editable_grid", "columns: [status]"), "droneSet", "aircraftSet", 1),
		"timeline that is not edited": board("gantt_timeline", "startProperty: slaDueAt"),
	}
	for name, widget := range accepted {
		t.Run("accepts "+name, func(t *testing.T) {
			if errs := errorsOf(compileWorkshopWidget(t, widget)); len(errs) != 0 {
				t.Fatalf("want no errors, got %+v", errs)
			}
		})
	}
}

func TestMapLayersHaveTheirOwnClickEvents(t *testing.T) {
	const ground = `{ kind: openActionDrawer, actionType: groundAircraft, paramBindings: { aircraft: "{{row.pk}}" } }`
	const flag = `{ kind: openActionDrawer, actionType: flagAsset, paramBindings: { asset: "{{row.pk}}" } }`
	layered := func(widgetEvent, fleetEvent, droneEvent string) string {
		events := func(indent, event string) string {
			if event == "" {
				return ""
			}
			return "\n" + indent + "events:\n" + indent + "  onRowClick:\n" + indent + "    - " + event
		}
		return `
      - id: smap
        kind: spatial_map
        layers:
          - id: fleet
            inputVariable: aircraftSet
            geoProperty: location` + events("            ", fleetEvent) + `
          - id: drones
            inputVariable: droneSet
            geoProperty: location` + events("            ", droneEvent) + events("        ", widgetEvent)
	}
	for name, widget := range map[string]string{
		"only one layer has an event":          layered("", ground, ""),
		"a layer replaces the widget's events": layered(flag, ground, ""),
		"navigation":                           layered("", `{ kind: navigateApp, targetApp: inspectionDesk, variableBindings: { aircraft: "{{row}}" } }`, ""),
	} {
		t.Run("accepts "+name, func(t *testing.T) {
			if errs := errorsOf(compileWorkshopWidget(t, widget)); len(errs) != 0 {
				t.Fatalf("want no errors, got %+v", errs)
			}
		})
	}
	for name, tc := range map[string]struct {
		widget string
		want   []string
	}{
		"an event of the wrong layer":            {layered("", "", ground), []string{`layer "drones" in widget "smap"`, "only Aircraft", "Drone"}},
		"widget events for the remaining layers": {layered(ground, flag, ""), []string{`widget "smap"`, `layer "drones"`, "Drone"}},
		"navigation from the wrong layer":        {layered("", "", `{ kind: navigateApp, targetApp: inspectionDesk, variableBindings: { aircraft: "{{row}}" } }`), []string{`layer "drones" in widget "smap"`, `"inspectionDesk"`}},
		"an unknown action":                      {layered("", `{ kind: runAction, actionType: ghost }`, ""), []string{"ghost"}},
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			errs := errorsOf(compileWorkshopWidget(t, tc.widget))
			if len(errs) != 1 || errs[0].Code != "VW007" {
				t.Fatalf("want exactly one VW007, got %+v", errs)
			}
			for _, w := range tc.want {
				if !strings.Contains(errs[0].Message, w) {
					t.Errorf("diagnostic does not mention %s: %s", w, errs[0].Message)
				}
			}
		})
	}
}

func TestWorkshopActionsAcceptTheInterfaceOrItsAncestors(t *testing.T) {
	cases := map[string]string{
		"same interface":     eventAt("button", `{ kind: runAction, actionType: flagAsset, paramBindings: { asset: "{{vars.selectedAsset}}", newStatus: "OK" } }`),
		"ancestor interface": eventAt("button", `{ kind: runAction, actionType: flagAsset, paramBindings: { asset: "{{vars.selectedFlying}}", newStatus: "OK" } }`),
		"concrete type":      eventAt("button", `{ kind: runAction, actionType: groundAircraft, paramBindings: { aircraft: "{{vars.selectedAircraft}}" } }`),
		"row":                eventAt("onRowClick", `{ kind: openDrawer, actionType: flagAsset, paramBindings: { asset: "{{row.pk}}", newStatus: "{{row.status}}" } }`),
		"map layers":         eventAt("map layer", `{ kind: openActionDrawer, actionType: flagAsset, paramBindings: { asset: "{{row.pk}}" } }`),
		// The value of a text parameter or of another property is not the selected object.
		"text parameter":  eventAt("onRowClick", `{ kind: runAction, actionType: groundAircraft, paramBindings: { note: "{{row.pk}}" } }`),
		"scalar variable": eventAt("button", `{ kind: runAction, actionType: groundAircraft, paramBindings: { aircraft: "{{vars.hint}}" } }`),
		"action panel": `
      - id: panel
        kind: action_panel
        actionType: flagAsset
        paramBindings: { asset: selectedFlying }`,
	}
	for name, widget := range cases {
		t.Run(name, func(t *testing.T) {
			if errs := errorsOf(compileWorkshopWidget(t, widget)); len(errs) != 0 {
				t.Fatalf("want no errors, got %+v", errs)
			}
		})
	}
}

func TestWorkshopNavigationMustAcceptTheObject(t *testing.T) {
	nav := func(place, target, source string) string {
		return eventAt(place, fmt.Sprintf(`{ kind: navigateApp, targetApp: inspectionDesk, variableBindings: { %s: %q } }`, target, source))
	}
	accepted := map[string]string{
		"same interface":        nav("button", "anyAsset", "{{vars.selectedAsset}}"),
		"sub-interface":         nav("button", "anyAsset", "{{vars.selectedFlying}}"),
		"implementing type":     nav("button", "flyingAsset", "{{vars.selectedAircraft}}"),
		"row":                   nav("onRowClick", "anyAsset", "{{row.pk}}"),
		"same object type":      nav("button", "aircraft", "{{vars.selectedAircraft}}"),
		"scalar from an object": nav("button", "text", "{{vars.selectedAsset}}"),
	}
	for name, widget := range accepted {
		t.Run("accepts "+name, func(t *testing.T) {
			if errs := errorsOf(compileWorkshopWidget(t, widget)); len(errs) != 0 {
				t.Fatalf("want no errors, got %+v", errs)
			}
		})
	}
	rejected := map[string]string{
		"ancestor interface":            nav("button", "flyingAsset", "{{vars.selectedAsset}}"),
		"type without the interface":    nav("button", "anyAsset", "{{vars.selectedFacility}}"),
		"interface for a concrete type": nav("button", "aircraft", "{{vars.selectedAsset}}"),
		"row of an ancestor interface":  nav("onRowClick", "flyingAsset", "{{row}}"),
		"value without a type":          nav("button", "anyAsset", "{{vars.hint}}"),
	}
	for name, widget := range rejected {
		t.Run("rejects "+name, func(t *testing.T) {
			errs := errorsOf(compileWorkshopWidget(t, widget))
			if len(errs) != 1 || errs[0].Code != "VW015" || !strings.Contains(errs[0].Message, "inspectionDesk") {
				t.Fatalf("want exactly one VW015 naming the target app, got %+v", errs)
			}
		})
	}
}

func TestWidgetsThatNeedAnObjectTypeRejectInterfaceVariables(t *testing.T) {
	widgets := map[string]string{
		"map":             `geoProperty: location`,
		"semantic_search": `columns: [status]`,
		"kanban_board":    `groupByProperty: status`,
		"gantt_timeline":  `startProperty: slaDueAt`,
		"editable_grid":   `columns: [status]`,
		"object_list":     `columns: [status]`,
		"pivot_table":     `pivot: { rowProperty: status, columnProperty: slaDueAt }`,
		"custom":          `customComponent: AssetBoard`,
	}
	for kind, config := range widgets {
		for _, objectType := range []string{"", "\n        objectType: Aircraft"} {
			name := kind
			if objectType != "" {
				name += " naming an object type"
			}
			t.Run(name, func(t *testing.T) {
				widget := func(variable string) string {
					return fmt.Sprintf("\n      - id: w1\n        kind: %s\n        inputVariable: %s\n        %s%s", kind, variable, config, objectType)
				}
				errs := errorsOf(compileWorkshopWidget(t, widget("assets")))
				if len(errs) != 1 || errs[0].Code != "VW015" {
					t.Fatalf("want exactly one VW015, got %+v", errs)
				}
				for _, want := range []string{`"w1"`, kind, `"assets"`, "@Asset"} {
					if !strings.Contains(errs[0].Message, want) {
						t.Errorf("diagnostic does not mention %s: %s", want, errs[0].Message)
					}
				}
				if errs := errorsOf(compileWorkshopWidget(t, widget("aircraftSet"))); len(errs) != 0 {
					t.Fatalf("an object type variable must still compile, got %+v", errs)
				}
			})
		}
	}
}

// The bundled ontologies must keep compiling.
func TestExampleWorkshopAppsCompile(t *testing.T) {
	for _, dir := range []string{"ontology", "supply-chain", "enterprise-agent"} {
		t.Run(dir, func(t *testing.T) {
			files, ldiags := spec.LoadFS(os.DirFS("../../examples/"+dir), ".")
			if len(ldiags) != 0 {
				t.Fatalf("LoadFS: %+v", ldiags)
			}
			ont, diags := spec.Compile(files)
			for _, d := range errorsOf(diags) {
				if strings.HasPrefix(d.Code, "VW") {
					t.Errorf("%s: %s", d.Code, d.Message)
				}
			}
			if dir == "supply-chain" && !t.Failed() {
				// The action of a layer is part of the lineage, like that of a widget.
				const from, to = "action:rerouteShipment", "globalShipmentMap"
				if !slices.ContainsFunc(ont.Lineage.Edges, func(e spec.LineageEdge) bool {
					return e.From == from && strings.HasSuffix(e.To, to) && e.Relation == "WIDGET_INVOKES_ACTION"
				}) {
					t.Errorf("no lineage edge from %s to %s", from, to)
				}
			}
		})
	}
}
