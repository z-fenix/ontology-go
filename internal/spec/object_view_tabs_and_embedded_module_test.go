package spec

import (
	"strings"
	"testing"
	"testing/fstest"
)

func compileViewsFS(t *testing.T, fs fstest.MapFS) (*CompiledOntology, Diagnostics) {
	t.Helper()
	files, ldiags := LoadFS(fs, ".")
	ont, cdiags := Compile(files)
	return ont, append(ldiags, cdiags...)
}

func baseViewsAndWorkshopFS() fstest.MapFS {
	return fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: ops_views
  displayName: Ops Views
`)},
		"objects.yaml": {Data: []byte(`
objectTypes:
  - apiName: Asset
    displayName: Asset
    primaryKey: assetId
    titleProperty: name
    stateMachine:
      property: status
      initial: ACTIVE
      terminalStates: [RETIRED]
      transitions:
        - from: ACTIVE
          to: MAINTENANCE
        - from: MAINTENANCE
          to: RETIRED
    properties:
      assetId: { type: string, required: true }
      name: { type: string, required: true }
      status:
        type: string
        constraints: { enum: [ACTIVE, MAINTENANCE, RETIRED] }
      location: { type: geopoint }
      zone: { type: geoshape }
      manual: { type: mediaReference }
      telemetry: { type: timeseries }
      cost: { type: double }
  - apiName: Ticket
    displayName: Ticket
    primaryKey: ticketId
    titleProperty: summary
    properties:
      ticketId: { type: string, required: true }
      summary: { type: string }
      assetId: { type: string }
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: assetTickets
    from: { objectType: Asset, apiName: tickets, cardinality: MANY }
    to: { objectType: Ticket, apiName: asset, cardinality: ONE }
    foreignKey: { property: assetId, on: Ticket }
`)},
		"actions.yaml": {Data: []byte(`
actionTypes:
  - apiName: updateAssetStatus
    displayName: Update Asset Status
    parameters:
      asset: { type: objectRef<Asset>, required: true }
      status: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{asset}}"
          properties:
            status: "{{status}}"
`)},
		"functions.yaml": {Data: []byte(`
functionTypes:
  - apiName: computeScore
    displayName: Compute Score
    expression: "1.0"
    parameters:
      assetId: { type: string }
    output: { type: double }
`)},
	}
}

func TestObjectViewTabsRuleVW017(t *testing.T) {
	// 1. Valid multi-tab ObjectView with access, visibleWhen, spatialMaps, processFlows, mediaPreviews, and quiverCards.
	fs := baseViewsAndWorkshopFS()
	fs["views.yaml"] = &fstest.MapFile{Data: []byte(`
objectViews:
  - apiName: asset360
    displayName: Asset 360
    objectType: Asset
    isDefault: true
    headerKpis:
      - { label: Cost, property: cost, format: currency }
    tabs:
      - id: overview
        title: Overview
        propertyGroups:
          - { title: Core, properties: [name, status, cost] }
        linkedTables:
          - { title: Tickets, link: tickets, columns: [ticketId, summary] }
      - id: spatialAndLifecycle
        title: Spatial & Lifecycle
        visibleWhen: { property: status, op: eq, value: ACTIVE }
        spatialMaps:
          - { title: Asset Position, geoProperty: location, fenceProperty: zone, zoom: 12 }
        processFlows:
          - { title: Lifecycle, slaThresholdSeconds: 3600, windowDays: 30 }
      - id: confidentialMedia
        title: Confidential Media & Analytics
        access:
          allowedGroups: [ops_leads]
          requiredMarkings: ["COMPARTMENT:OPS"]
        mediaPreviews:
          - { title: Manual, property: manual }
        quiverCards:
          - { title: Related Tickets, cardKind: metric, metricOp: count, link: tickets }
        actions: [updateAssetStatus]
        includeActionLogs: true
`)}
	ont, diags := compileViewsFS(t, fs)
	if diags.HasErrors(false) {
		t.Fatalf("expected valid ObjectView.tabs, got diagnostics: %s", diags)
	}
	ov := ont.ObjectViews["asset360"]
	if ov == nil || len(ov.Tabs) != 3 {
		t.Fatalf("expected 3 compiled tabs on asset360, got %+v", ov)
	}

	// 2. Invalid VW017 cases.
	badCases := []struct {
		name string
		yaml string
	}{
		{
			name: "duplicate tab id",
			yaml: `
objectViews:
  - apiName: badDup
    objectType: Asset
    tabs:
      - { id: mainTab, title: One, propertyGroups: [{ title: G, properties: [name] }] }
      - { id: mainTab, title: Two, propertyGroups: [{ title: G, properties: [status] }] }
`,
		},
		{
			name: "empty tab content",
			yaml: `
objectViews:
  - apiName: badEmpty
    objectType: Asset
    tabs:
      - { id: emptyTab, title: Empty }
`,
		},
		{
			name: "invalid marking format",
			yaml: `
objectViews:
  - apiName: badMarking
    objectType: Asset
    tabs:
      - id: sec
        title: Sec
        access: { requiredMarkings: ["INVALID_NO_COLON"] }
        propertyGroups: [{ title: G, properties: [name] }]
`,
		},
		{
			name: "unknown visibleWhen property",
			yaml: `
objectViews:
  - apiName: badVis
    objectType: Asset
    tabs:
      - id: cond
        title: Cond
        visibleWhen: { property: nonExistent, op: eq, value: X }
        propertyGroups: [{ title: G, properties: [name] }]
`,
		},
		{
			name: "spatialMap non-geo property",
			yaml: `
objectViews:
  - apiName: badSpatial
    objectType: Asset
    tabs:
      - id: geo
        title: Geo
        spatialMaps: [{ geoProperty: name }]
`,
		},
		{
			name: "mediaPreview non-media property",
			yaml: `
objectViews:
  - apiName: badMedia
    objectType: Asset
    tabs:
      - id: med
        title: Med
        mediaPreviews: [{ property: cost }]
`,
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			f := baseViewsAndWorkshopFS()
			f["views.yaml"] = &fstest.MapFile{Data: []byte(tc.yaml)}
			_, d := compileViewsFS(t, f)
			var found bool
			for _, diag := range d {
				if diag.Code == "VW017" {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected VW017 diagnostic for %s, got: %s", tc.name, d)
			}
		})
	}
}

func TestWorkshopEmbeddedModuleRuleVW018AndActionCart(t *testing.T) {
	// 1. Valid parent -> child -> grandchild (depth 2 <= 3) with bidirectional typed bindings + enableActionCart + stageAction + generateDossier.
	fs := baseViewsAndWorkshopFS()
	fs["apps.yaml"] = &fstest.MapFile{Data: []byte(`
workshopApps:
  - apiName: childInspector
    displayName: Child Inspector
    variables:
      - { name: targetAsset, kind: selectedObject, objectType: Asset }
      - { name: note, kind: scalar }
      - { name: score, kind: function, function: computeScore }
    pages:
      - id: detail
        title: Detail
        widgets:
          - { id: card1, kind: markdown_card, markdownTemplate: "Inspecting {{vars.note}}" }
  - apiName: parentConsole
    displayName: Parent Console
    enableActionCart: true
    variables:
      - { name: assets, kind: objectSet, objectType: Asset }
      - { name: selectedAsset, kind: selectedObject, objectType: Asset }
      - { name: sharedNote, kind: scalar }
    widgets:
      - id: tbl
        kind: object_table
        inputVariable: assets
        outputVariable: selectedAsset
        columns: [assetId, name, status]
      - id: actionsBar
        kind: button_group
        buttons:
          - id: stageBtn
            label: Stage Status Update
            events:
              - kind: stageAction
                actionType: updateAssetStatus
                paramBindings:
                  asset: "{{vars.selectedAsset}}"
                  status: MAINTENANCE
          - id: dossierBtn
            label: Generate Dossier
            events:
              - kind: generateDossier
                reportId: rpt_asset_360
                paramBindings:
                  asset: "{{vars.selectedAsset}}"
      - id: embeddedInspector
        kind: embedded_module
        embeddedModule:
          targetApp: childInspector
          pageId: detail
          inputBindings:
            targetAsset: selectedAsset
            note: sharedNote
          outputBindings:
            note: sharedNote
`)}
	ont, diags := compileViewsFS(t, fs)
	if diags.HasErrors(false) {
		t.Fatalf("expected valid embedded_module & enableActionCart, got: %s", diags)
	}
	if !ont.WorkshopApps["parentConsole"].EnableActionCart {
		t.Fatalf("expected parentConsole.EnableActionCart == true")
	}

	// 2. Invalid VW018 cases: self-embed, cycle, depth > 3, type mismatch, write to derived var.
	badCases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "self nesting",
			want: "cannot embed itself",
			yaml: `
workshopApps:
  - apiName: selfApp
    widgets:
      - { id: em, kind: embedded_module, embeddedModule: { targetApp: selfApp } }
`,
		},
		{
			name: "two-app cycle A->B->A",
			want: "cycle detected",
			yaml: `
workshopApps:
  - apiName: appA
    widgets:
      - { id: e1, kind: embedded_module, embeddedModule: { targetApp: appB } }
  - apiName: appB
    widgets:
      - { id: e2, kind: embedded_module, embeddedModule: { targetApp: appA } }
`,
		},
		{
			name: "nesting depth 4 exceeds max 3",
			want: "exceeds maximum allowed depth",
			yaml: `
workshopApps:
  - apiName: lvl0
    widgets: [{ id: e0, kind: embedded_module, embeddedModule: { targetApp: lvl1 } }]
  - apiName: lvl1
    widgets: [{ id: e1, kind: embedded_module, embeddedModule: { targetApp: lvl2 } }]
  - apiName: lvl2
    widgets: [{ id: e2, kind: embedded_module, embeddedModule: { targetApp: lvl3 } }]
  - apiName: lvl3
    widgets: [{ id: e3, kind: embedded_module, embeddedModule: { targetApp: lvl4 } }]
  - apiName: lvl4
    widgets: [{ id: md4, kind: markdown_card, markdownTemplate: "leaf" }]
`,
		},
		{
			name: "variable type mismatch",
			want: "type mismatch",
			yaml: `
workshopApps:
  - apiName: childApp
    variables: [{ name: t, kind: selectedObject, objectType: Ticket }]
    widgets: [{ id: m, kind: markdown_card, markdownTemplate: "hi" }]
  - apiName: parentApp
    variables: [{ name: a, kind: selectedObject, objectType: Asset }]
    widgets:
      - id: em
        kind: embedded_module
        embeddedModule:
          targetApp: childApp
          inputBindings: { t: a }
`,
		},
		{
			name: "binding into read-only derived function variable",
			want: "read-only derived",
			yaml: `
workshopApps:
  - apiName: childApp
    variables: [{ name: sc, kind: function, function: computeScore }]
    widgets: [{ id: m, kind: markdown_card, markdownTemplate: "hi" }]
  - apiName: parentApp
    variables: [{ name: note, kind: scalar }]
    widgets:
      - id: em
        kind: embedded_module
        embeddedModule:
          targetApp: childApp
          inputBindings: { sc: note }
`,
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			f := baseViewsAndWorkshopFS()
			f["apps.yaml"] = &fstest.MapFile{Data: []byte(tc.yaml)}
			_, d := compileViewsFS(t, f)
			var matched bool
			for _, diag := range d {
				if diag.Code == "VW018" && strings.Contains(diag.Message, tc.want) {
					matched = true
				}
			}
			if !matched {
				t.Fatalf("expected VW018 containing %q for %s, got: %s", tc.want, tc.name, d)
			}
		})
	}
}

// An app without a cart has nowhere to show or submit a staged action.
func TestWorkshopStageActionRequiresActionCart(t *testing.T) {
	const stage = `[{ kind: stageAction, actionType: updateAssetStatus, paramBindings: { status: MAINTENANCE } }]`
	places := []struct {
		name, path, widgets string
	}{
		{"button", "workshopApps.opsConsole.widgets[0].buttons[0].events[0].kind",
			`[{ id: bar, kind: button_group, buttons: [{ id: stageBtn, label: Stage, events: ` + stage + ` }] }]`},
		{"row click", "workshopApps.opsConsole.widgets[0].events.onRowClick[0].kind",
			`[{ id: tbl, kind: object_table, inputVariable: assets, columns: [assetId], events: { onRowClick: ` + stage + ` } }]`},
		{"process node", "workshopApps.opsConsole.widgets[0].events.onNodeClick[0].kind",
			`[{ id: flow, kind: process_flow, inputVariable: assets, processFlow: { stateProperty: status, slaThresholdSeconds: 3600 }, events: { onNodeClick: ` + stage + ` } }]`},
	}
	compile := func(t *testing.T, cart, widgets string) Diagnostics {
		t.Helper()
		fs := baseViewsAndWorkshopFS()
		fs["apps.yaml"] = &fstest.MapFile{Data: []byte(`
workshopApps:
  - apiName: opsConsole
    displayName: Ops Console
` + cart + `
    variables: [{ name: assets, kind: objectSet, objectType: Asset }]
    widgets: ` + widgets + "\n")}
		_, diags := compileViewsFS(t, fs)
		return diags
	}
	for _, place := range places {
		t.Run(place.name, func(t *testing.T) {
			for _, cart := range []string{"", "    enableActionCart: false"} {
				var found []Diagnostic
				for _, d := range compile(t, cart, place.widgets) {
					if d.Severity == SevError {
						found = append(found, d)
					}
				}
				if len(found) != 1 || found[0].Code != "VW007" || found[0].Path != place.path ||
					!strings.Contains(found[0].Message, "enableActionCart: true") || !strings.Contains(found[0].Message, `"opsConsole"`) {
					t.Fatalf("with cart setting %q: want one VW007 at %s that names enableActionCart, got: %+v", cart, place.path, found)
				}
			}
			if diags := compile(t, "    enableActionCart: true", place.widgets); diags.HasErrors(false) {
				t.Fatalf("an app with a cart may stage actions, got: %s", diags)
			}
		})
	}
}
