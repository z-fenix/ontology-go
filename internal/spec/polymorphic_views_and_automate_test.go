package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func polymorphicBaseFS() fstest.MapFS {
	return fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: fleet_poly
  displayName: Fleet Polymorphic
  connectors:
    db: { kind: postgres, dsnRef: "vault://fleet/db" }
`)},
		"interfaces/assets.yaml": {Data: []byte(`
interfaceTypes:
  - apiName: Asset
    displayName: Asset
    properties:
      status: { type: string, required: true }
      location: { type: geopoint }
      slaDueAt: { type: timestamp }
    links:
      - apiName: homeBase
        target: Facility
        cardinality: ONE
      - apiName: relatedAssets
        target: "@Asset"
        cardinality: MANY
  - apiName: FlyingAsset
    displayName: Flying Asset
    extends: [Asset]
    properties:
      flightHours: { type: double }
`)},
		"objects/all.yaml": {Data: []byte(`
objectTypes:
  - apiName: Facility
    primaryKey: facilityId
    titleProperty: name
    properties:
      facilityId: { type: string, required: true }
      name: { type: string, required: true }
      region: { type: string }
    datasource: { connector: db, table: public.facilities }
  - apiName: Aircraft
    primaryKey: id
    titleProperty: id
    implements: [FlyingAsset]
    properties:
      id: { type: string, required: true }
      status: { type: string, required: true }
      location: { type: geopoint }
      slaDueAt: { type: timestamp }
      flightHours: { type: double }
      facilityId: { type: string }
      wingspan: { type: double }
    datasource: { connector: db, table: public.aircraft }
  - apiName: Drone
    primaryKey: id
    titleProperty: id
    implements: [Asset]
    properties:
      id: { type: string, required: true }
      status: { type: string, required: true }
      location: { type: geopoint }
      slaDueAt: { type: timestamp }
      facilityId: { type: string }
      batteryPct: { type: integer }
    datasource: { connector: db, table: public.drones }
`)},
		"links/all.yaml": {Data: []byte(`
linkTypes:
  - apiName: aircraftHomeBase
    from: { objectType: Aircraft, apiName: homeBase, cardinality: ONE }
    to: { objectType: Facility, apiName: aircraftList, cardinality: MANY }
    foreignKey: { on: Aircraft, property: facilityId }
  - apiName: droneHomeBase
    from: { objectType: Drone, apiName: homeBase, cardinality: ONE }
    to: { objectType: Facility, apiName: droneList, cardinality: MANY }
    foreignKey: { on: Drone, property: facilityId }
  - apiName: aircraftRelatedDrones
    from: { objectType: Aircraft, apiName: relatedAssets, cardinality: MANY }
    to: { objectType: Drone, apiName: relatedAssets, cardinality: MANY }
    joinTable: { connector: db, table: public.asset_links, fromColumn: aircraft_id, toColumn: drone_id }
`)},
		"actions/flag.yaml": {Data: []byte(`
actionType:
  apiName: flagAsset
  displayName: Flag Asset
  parameters:
    asset: { type: "objectRef<@Asset>", required: true }
    newStatus: { type: string, required: true }
  rules:
    - modifyObject:
        object: "{{asset}}"
        set:
          status: "{{newStatus}}"
`)},
	}
}

func TestPolymorphicObjectViewWorkshopAndAutomateCompile(t *testing.T) {
	fsys := polymorphicBaseFS()
	fsys["views/asset-360.yaml"] = &fstest.MapFile{Data: []byte(`
objectViews:
  - apiName: asset360
    displayName: Asset 360
    interfaceType: Asset
    isDefault: true
    headerKpis:
      - label: Status
        property: status
        format: badge
    propertyGroups:
      - title: Contract
        properties: [status, slaDueAt]
    linkedTables:
      - title: Home Base
        link: homeBase
        columns: [facilityId, name]
      - title: Related Assets
        link: relatedAssets
        columns: [status]
    actions: [flagAsset]
`)}
	fsys["views/poly-workshop.yaml"] = &fstest.MapFile{Data: []byte(`
workshopApps:
  - apiName: fleetPolymorphicApp
    displayName: Fleet Polymorphic App
    variables:
      - name: assets
        kind: objectSet
        interfaceType: Asset
      - name: selectedAsset
        kind: selectedObject
        interfaceType: Asset
      - name: totalAssets
        kind: aggregation
        sourceVariable: assets
        aggregation: { op: count }
    widgets:
      - id: flt
        kind: filter_bar
        inputVariable: assets
        outputVariable: assets
        filterFields: [status]
      - id: kpi
        kind: metric_card
        inputVariable: assets
        metric: { op: count }
      - id: ch
        kind: chart
        inputVariable: assets
        chart: { chartType: bar, groupBy: status, metricOp: count }
      - id: tbl
        kind: object_table
        inputVariable: assets
        outputVariable: selectedAsset
        columns: [status, slaDueAt]
        bulkActions:
          - id: bulkFlag
            label: Flag Assets
            actionType: flagAsset
            objectParam: asset
            paramBindings: { newStatus: "'FLAGGED'" }
      - id: map1
        kind: spatial_map
        geofenceTargetVariable: assets
        layers:
          - id: layerAssets
            inputVariable: assets
            geoProperty: location
            colorProperty: status
      - id: q1
        kind: operational_queue
        inputVariable: assets
        outputVariable: selectedAsset
        queue:
          slaDueProperty: slaDueAt
          statusProperty: status
          claimAction:
            actionType: flagAsset
            objectParam: asset
            paramBindings: { newStatus: "'CLAIMED'" }
`)}
	fsys["automations/poly-auto.yaml"] = &fstest.MapFile{Data: []byte(`
automationTypes:
  - apiName: onAnyAssetModified
    trigger:
      event:
        interfaceType: Asset
        on: MODIFY
        condition: 'object.status == "CRITICAL"'
    action:
      type: flagAsset
      parameters:
        newStatus: "ESCALATED"
  - apiName: onAssetThreshold
    trigger:
      objectSet:
        interfaceType: Asset
        mode: THRESHOLD
        condition: 'object.status == "CRITICAL"'
        thresholdOp: gte
        thresholdValue: 2
    action:
      type: flagAsset
      parameters:
        asset: "{{ref}}"
        newStatus: "ESCALATED"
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
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("expected 0 compile errors, got %+v", cdiags)
	}
	if ont.ObjectViews["asset360"] == nil || ont.ObjectViews["asset360"].InterfaceType != "Asset" {
		t.Fatalf("expected asset360 interface view, got %+v", ont.ObjectViews["asset360"])
	}
	if ont.Automations["onAnyAssetModified"] == nil || ont.Automations["onAnyAssetModified"].Trigger.Event.InterfaceType != "Asset" {
		t.Fatalf("expected polymorphic event automation, got %+v", ont.Automations["onAnyAssetModified"])
	}

	// Verify lineage links iface:Asset -> view:asset360 and workshop:fleetPolymorphicApp.
	hasEdge := func(from, to, rel string) bool {
		for _, e := range ont.Lineage.Edges {
			if e.From == from && e.To == to && e.Relation == rel {
				return true
			}
		}
		return false
	}
	if !hasEdge("iface:Asset", "view:asset360", "RENDERS_INTERFACE_VIEW") {
		t.Fatalf("expected iface:Asset -> view:asset360 RENDERS_INTERFACE_VIEW edge")
	}
	if !hasEdge("iface:Asset", "workshop:fleetPolymorphicApp", "WORKSHOP_USES_INTERFACE_TYPE") {
		t.Fatalf("expected iface:Asset -> workshop:fleetPolymorphicApp edge")
	}
}

func TestPolymorphicViewsAndAutomateValidationDiagnostics(t *testing.T) {
	fsys := polymorphicBaseFS()
	fsys["views/bad-views.yaml"] = &fstest.MapFile{Data: []byte(`
objectViews:
  - apiName: bothTargetsView
    objectType: Aircraft
    interfaceType: Asset
  - apiName: badIfacePropView
    interfaceType: Asset
    headerKpis:
      - label: Wingspan
        property: wingspan
    linkedTables:
      - link: noSuchInterfaceLink
`)}
	fsys["views/bad-app.yaml"] = &fstest.MapFile{Data: []byte(`
workshopApps:
  - apiName: badPolyApp
    variables:
      - name: dupBind
        kind: objectSet
        objectType: Aircraft
        interfaceType: Asset
      - name: assets
        kind: objectSet
        interfaceType: Asset
    widgets:
      - id: badCol
        kind: object_table
        inputVariable: assets
        columns: [wingspan]
`)}
	fsys["automations/bad.yaml"] = &fstest.MapFile{Data: []byte(`
automationTypes:
  - apiName: badEventBoth
    trigger:
      event:
        objectType: Aircraft
        interfaceType: Asset
        on: CREATE
    action:
      type: flagAsset
  - apiName: badSetGhost
    trigger:
      objectSet:
        interfaceType: GhostIface
        mode: ADDED
    action:
      type: flagAsset
`)}
	files, _ := spec.LoadFS(fsys, ".")
	_, diags := spec.Compile(files)
	codes := map[string]int{}
	for _, d := range diags {
		codes[d.Code]++
	}
	for _, want := range []string{"VW015", "AU002", "AU006"} {
		if codes[want] == 0 {
			t.Fatalf("expected diagnostic %s, got %+v", want, diags)
		}
	}
}
