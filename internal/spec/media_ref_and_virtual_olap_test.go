package spec_test

import (
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestMediaReferenceOT041AndVirtualOLAPOT042ValidCompile(t *testing.T) {
	files := map[string]string{
		"ontology.yaml": `
ontology:
  apiName: telemetry_ops
  displayName: Telemetry Ops
  connectors:
    ch_olap:
      kind: clickhouse
      dsnRef: vault://analytics/clickhouse
    erp_mssql:
      kind: mssql
      dsnRef: vault://erp/mssql
`,
		"object-types/inspection.yaml": `
objectType:
  apiName: Inspection
  displayName: Inspection
  primaryKey: id
  titleProperty: title
  properties:
    id: { type: string, required: true }
    title: { type: string, required: true }
    manualRef:
      type: mediaReference
      mediaConstraint:
        allowedMediaSets: [maintenance_manuals, sop_library]
        acceptMimeTypes: ["application/pdf", "image/*", "audio/*"]
    evidenceGallery:
      type: array<mediaReference>
      mediaConstraint:
        allowedMediaSets: [inspection_photos]
        acceptMimeTypes: ["image/png", "image/jpeg"]
`,
		"object-types/clickhouse-event.yaml": `
objectType:
  apiName: FlightTelemetry
  displayName: Flight Telemetry
  primaryKey: eventId
  titleProperty: tailNumber
  properties:
    eventId: { type: string, required: true }
    tailNumber: { type: string, required: true }
    egtCelsius: { type: double }
  datasource:
    connector: ch_olap
    table: telemetry.flight_events
    mode: VIRTUAL
`,
		"object-types/mssql-invoice.yaml": `
objectType:
  apiName: ErpInvoice
  displayName: ERP Invoice
  primaryKey: invoiceId
  titleProperty: vendorName
  properties:
    invoiceId: { type: string, required: true }
    vendorName: { type: string, required: true }
    amount: { type: double }
  datasource:
    connector: erp_mssql
    table: dbo.invoices
    mode: VIRTUAL
`,
		"object-types/iceberg-snapshot.yaml": `
objectType:
  apiName: FleetForecast
  displayName: Fleet Forecast
  primaryKey: forecastId
  titleProperty: region
  properties:
    forecastId: { type: string, required: true }
    region: { type: string, required: true }
    projectedHours: { type: double }
  datasource:
    mode: VIRTUAL
    dataset: fleet_forecast_gold
    datasetBranch: release_q4
`,
		"action-types/attach-manual.yaml": `
actionType:
  apiName: attachManual
  parameters:
    insp: { type: objectRef<Inspection>, required: true }
    manual: { type: mediaReference, required: true }
  rules:
    - modifyObject:
        object: "{{insp}}"
        set:
          manualRef: "{{manual}}"
`,
	}

	compiled, diags := spec.Compile(loadFilesYAML(t, files))
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", diags)
	}
	insp := compiled.ObjectTypes["Inspection"]
	if insp == nil || insp.Properties["manualRef"].Type.Base != spec.TMediaReference {
		t.Fatalf("expected Inspection.manualRef mediaReference property, got %+v", insp)
	}
	if mc := insp.Properties["manualRef"].MediaConstraint; mc == nil || len(mc.AllowedMediaSets) != 2 || len(mc.AcceptMimeTypes) != 3 {
		t.Fatalf("unexpected MediaConstraint: %+v", mc)
	}
	for _, name := range []string{"FlightTelemetry", "ErpInvoice", "FleetForecast"} {
		ot := compiled.ObjectTypes[name]
		if ot == nil || !ot.IsVirtualTable() || ot.HasMaterializedTable() {
			t.Fatalf("expected %s to be a virtual table, got %+v", name, ot)
		}
	}
	ff := compiled.ObjectTypes["FleetForecast"]
	if !ff.Datasource.IsHostedIceberg() || ff.Datasource.Dataset != "fleet_forecast_gold" || ff.Datasource.DatasetBranch != "release_q4" {
		t.Fatalf("unexpected hosted iceberg datasource: %+v", ff.Datasource)
	}
}

func TestMediaReferenceOT041AndVirtualOLAPOT042Rejections(t *testing.T) {
	files := map[string]string{
		"ontology.yaml": `
ontology:
  apiName: bad_ops
  displayName: Bad Ops
  connectors:
    ch_olap:
      kind: clickhouse
      dsnRef: vault://analytics/clickhouse
`,
		"object-types/bad-media.yaml": `
objectType:
  apiName: BadMedia
  displayName: Bad Media
  primaryKey: id
  titleProperty: docRef
  properties:
    id: { type: string, required: true }
    docRef:
      type: mediaReference
      mediaConstraint:
        allowedMediaSets: ["bad space!", "dup_set", "dup_set"]
        acceptMimeTypes: ["not-a-mime", "image/*", "image/*"]
    plainText:
      type: string
      mediaConstraint:
        allowedMediaSets: [docs]
`,
		"object-types/bad-iceberg.yaml": `
objectType:
  apiName: BadIceberg
  displayName: Bad Iceberg
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    region: { type: string }
  datasource:
    mode: MATERIALIZED
    connector: ch_olap
    dataset: fleet_gold
    endpoint: /bad
  indexes:
    - fields: [{ field: region }]
`,
		"object-types/bad-iceberg-index.yaml": `
objectType:
  apiName: BadIcebergIndex
  displayName: Bad Iceberg Index
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    region: { type: string }
  datasource:
    mode: VIRTUAL
    dataset: fleet_gold
  indexes:
    - fields: [{ field: region }]
`,
		"object-types/bad-ch.yaml": `
objectType:
  apiName: BadClickHouse
  displayName: Bad ClickHouse
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
  datasource:
    connector: ch_olap
    mode: VIRTUAL
    endpoint: /events
`,
	}

	_, diags := spec.Compile(loadFilesYAML(t, files))
	counts := map[string]int{}
	for _, d := range diags {
		counts[d.Code]++
	}
	if counts["OT041"] < 5 {
		t.Errorf("expected >= 5 OT041 diagnostics, got %d (%v)", counts["OT041"], diags)
	}
	if counts["OT042"] < 4 {
		t.Errorf("expected >= 4 OT042 diagnostics, got %d (%v)", counts["OT042"], diags)
	}
	if counts["OT031"] < 1 {
		t.Errorf("expected OT031 forbidding index on hosted iceberg VIRTUAL table, got %v", diags)
	}
}
