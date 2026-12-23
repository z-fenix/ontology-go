package spec

import (
	"testing"
	"testing/fstest"
)

func TestCompileGeoshapeLifecycleRetentionAndConnectors(t *testing.T) {
	fs := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: geo_ops
  displayName: Geo Operations
  connectors:
    erp_mssql:
      kind: mssql
      dsnRef: vault://erp/mssql
    partner_sftp:
      kind: sftp
      host: sftp.partner.internal
      port: 22
      remotePath: /outbound/zones
      hostKeyFingerprint: SHA256:abc123fingerprint
      authSecretRef: vault://partner/sftp
    sensor_push:
      kind: webhook_push
      hmacSecretRef: vault://sensor/hmac
`)},
		"object-types/zone.yaml": {Data: []byte(`
objectType:
  apiName: AirspaceZone
  displayName: Airspace Zone
  status: EXPERIMENTAL
  aliases: ["Geofence", "禁飞区", "Geofence"]
  aiHints: "Use AirspaceZone for polygonal flight restriction regions"
  primaryKey: zoneId
  titleProperty: name
  retention:
    ttlDays: 365
    archiveDataset: airspace_zone_archive
    mode: SOFT_DELETE
  properties:
    zoneId: { type: string, required: true }
    name: { type: string, required: true, aliases: ["区域名"] }
    boundary: { type: geoshape }
    legacyCode:
      type: string
      status: DEPRECATED
      deprecatedReason: "Use zoneId instead"
      replacedBy: zoneId
  datasource:
    connector: sensor_push
    table: airspace_zones
    columnMapping:
      zoneId: zone_id
      name: name
      boundary: boundary_geojson
`)},
	}

	files, ldiags := LoadFS(fs, "test")
	if ldiags.HasErrors(false) {
		t.Fatalf("load errors: %v", ldiags)
	}
	ont, diags := Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", diags)
	}
	ot := ont.ObjectTypes["AirspaceZone"]
	if ot == nil {
		t.Fatal("AirspaceZone missing")
	}
	if ot.Status != StatusExperimental || len(ot.Aliases) != 2 || ot.AIHints == "" {
		t.Fatalf("unexpected semantic metadata: status=%q aliases=%v aiHints=%q", ot.Status, ot.Aliases, ot.AIHints)
	}
	if ot.Properties["boundary"].Type.Base != TGeoShape {
		t.Fatalf("boundary type = %v, want geoshape", ot.Properties["boundary"].Type)
	}
	if ot.Properties["legacyCode"].Status != StatusDeprecated || ot.Properties["legacyCode"].ReplacedBy != "zoneId" {
		t.Fatalf("unexpected property lifecycle: %+v", ot.Properties["legacyCode"])
	}
	if ot.Retention == nil || ot.Retention.TTLDays != 365 || ot.Retention.ArchiveDataset != "airspace_zone_archive" || ot.Retention.Mode != "SOFT_DELETE" {
		t.Fatalf("unexpected retention: %+v", ot.Retention)
	}
}

func TestCompileConnectorAndRetentionValidationErrors(t *testing.T) {
	fs := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: bad_ops
  connectors:
    bad_sftp:
      kind: sftp
      host: sftp.example.com
    bad_push:
      kind: webhook_push
      hmacSecretRef: plaintext-secret
`)},
		"object-types/item.yaml": {Data: []byte(`
objectType:
  apiName: Item
  status: UNKNOWN_STATE
  primaryKey: id
  titleProperty: id
  retention:
    ttlDays: 0
    archiveDataset: "INVALID NAME"
    mode: WIPE
  properties:
    id: { type: string, required: true }
`)},
	}
	files, _ := LoadFS(fs, "test")
	_, diags := Compile(files)
	wantCodes := map[string]bool{"OT034": false, "OT035": false, "OT036": false}
	for _, d := range diags {
		if _, ok := wantCodes[d.Code]; ok {
			wantCodes[d.Code] = true
		}
	}
	for code, seen := range wantCodes {
		if !seen {
			t.Errorf("expected diagnostic %s, got: %v", code, diags)
		}
	}
}
