package spec

import (
	"testing"
	"testing/fstest"
)

func TestGeofenceAutomationTriggerAU011AndWorkshopClustering(t *testing.T) {
	baseFS := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: atlas_test
  displayName: Atlas Test
  connectors:
    extPg:
      kind: postgres
      dsnRef: env://EXT_PG
`)},
		"cipher.yaml": {Data: []byte(`cipherChannels:
  - apiName: secretVault
    defaultMaskPattern: full
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Aircraft
    primaryKey: tailNumber
    titleProperty: tailNumber
    properties:
      tailNumber: { type: string, required: true }
      currentPosition: { type: geopoint }
      status: { type: string }
  - apiName: AirspaceZone
    primaryKey: zoneId
    titleProperty: name
    properties:
      zoneId: { type: string, required: true }
      name: { type: string, required: true }
      boundary: { type: geoshape }
      restricted: { type: boolean }
      secretTag:
        type: string
        cipher: { channel: secretVault }
  - apiName: VirtualFeed
    primaryKey: id
    titleProperty: id
    datasource:
      connector: extPg
      table: v_feed
      mode: VIRTUAL
    properties:
      id: { type: string, required: true }
      pos: { type: geopoint }
      poly: { type: geoshape }
`)},
		"actions.yaml": {Data: []byte(`actionTypes:
  - apiName: alertDispatchControl
    parameters:
      aircraft: { type: objectRef<Aircraft>, required: true }
      zoneKey: { type: string, required: false }
    rules:
      - modifyObject:
          object: "{{aircraft}}"
          set:
            status: ALERTED
`)},
		"automations.yaml": {Data: []byte(`automationTypes:
  - apiName: aircraftEnterNoFlyZone
    trigger:
      geofence:
        objectType: Aircraft
        geometryProperty: currentPosition
        transition: ENTER
        zoneObjectType: AirspaceZone
        zoneGeometryProperty: boundary
        zoneWhere:
          eq: { field: restricted, value: true }
        bufferMeters: 100
        includeInitialSync: false
    muteWindow: 10m
    action:
      type: alertDispatchControl
      parameters:
        aircraft: "{{pk}}"
        zoneKey: "{{zoneKey}}"
`)},
		"views.yaml": {Data: []byte(`workshopApps:
  - apiName: fleetRadar
    displayName: Fleet Radar
    variables:
      - name: fleet
        kind: objectSet
        objectType: Aircraft
    widgets:
      - id: map1
        kind: spatial_map
        title: Live Fleet Map
        layers:
          - id: aircraftLayer
            inputVariable: fleet
            geoProperty: currentPosition
            clusterMode: geohash
            geohashPrecision: 5
`)},
	}

	files, ld := LoadFS(baseFS, ".")
	if ld.HasErrors(false) {
		t.Fatalf("load valid geofence spec: %v", ld)
	}
	ont, diags := Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("expected valid geofence & cluster spec to compile cleanly, got: %v", diags)
	}
	at := ont.Automations["aircraftEnterNoFlyZone"]
	if at == nil || at.Trigger.Geofence == nil {
		t.Fatalf("expected compiled geofence automation")
	}
	if at.MuteWindowSeconds != 600 {
		t.Fatalf("expected muteWindow: 10m to compile to 600s, got %d", at.MuteWindowSeconds)
	}
	if at.Trigger.Geofence.BufferMeters != 100 || at.Trigger.Geofence.Transition != "ENTER" {
		t.Fatalf("unexpected geofence trigger: %+v", at.Trigger.Geofence)
	}
	app := ont.WorkshopApps["fleetRadar"]
	if app == nil || len(app.Widgets) != 1 || app.Widgets[0].Layers[0].ClusterMode != "geohash" || app.Widgets[0].Layers[0].GeohashPrecision != 5 {
		t.Fatalf("expected WorkshopMapLayer clusterMode=geohash precision=5")
	}

	// Negative cases: AU011 and VW014 diagnostics.
	badFS := fstest.MapFS{}
	for k, v := range baseFS {
		badFS[k] = v
	}
	badFS["automations.yaml"] = &fstest.MapFile{Data: []byte(`automationTypes:
  - apiName: badMissingTypes
    trigger:
      geofence:
        objectType: UnknownCraft
        geometryProperty: currentPosition
        transition: INVALID
        zoneObjectType: UnknownZone
        zoneGeometryProperty: boundary
        bufferMeters: -5
    action: { type: alertDispatchControl }
  - apiName: badVirtualAndNonGeo
    trigger:
      geofence:
        objectType: VirtualFeed
        geometryProperty: pos
        transition: BOTH
        zoneObjectType: AirspaceZone
        zoneGeometryProperty: name
        zoneWhere:
          eq: { field: secretTag, value: "x" }
        bufferMeters: 250000
    action: { type: alertDispatchControl }
  - apiName: badVirtualZone
    trigger:
      geofence:
        objectType: Aircraft
        geometryProperty: status
        transition: EXIT
        zoneObjectType: VirtualFeed
        zoneGeometryProperty: poly
    action: { type: alertDispatchControl }
`)}
	badFS["views.yaml"] = &fstest.MapFile{Data: []byte(`workshopApps:
  - apiName: badMap
    title: Bad Map
    variables:
      - name: fleet
        kind: objectSet
        objectType: Aircraft
    widgets:
      - id: mapBad
        kind: spatial_map
        title: Bad Cluster Map
        layers:
          - id: l1
            inputVariable: fleet
            geoProperty: currentPosition
            clusterMode: invalidMode
            geohashPrecision: 9
`)}

	badFiles, ld2 := LoadFS(badFS, ".")
	if ld2.HasErrors(false) {
		t.Fatalf("load bad spec: %v", ld2)
	}
	_, badDiags := Compile(badFiles)
	au011Count, vw014Count := 0, 0
	for _, d := range badDiags {
		if d.Code == "AU011" {
			au011Count++
		}
		if d.Code == "VW014" {
			vw014Count++
		}
	}
	if au011Count < 8 {
		t.Fatalf("expected >= 8 AU011 diagnostics across bad geofence cases, got %d: %v", au011Count, badDiags)
	}
	if vw014Count < 2 {
		t.Fatalf("expected >= 2 VW014 diagnostics for invalid clusterMode/geohashPrecision, got %d: %v", vw014Count, badDiags)
	}
}
