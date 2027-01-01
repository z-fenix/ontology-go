package spec

import (
	"slices"
	"testing"
	"testing/fstest"
)

func TestTimeSeriesIcebergAndDerivedFormulaCompilation(t *testing.T) {
	compile := func(files map[string]string) (*CompiledOntology, Diagnostics) {
		fsys := fstest.MapFS{}
		for k, v := range files {
			fsys[k] = &fstest.MapFile{Data: []byte(v)}
		}
		loaded, ld := LoadFS(fsys, ".")
		ont, cd := Compile(loaded)
		return ont, append(ld, cd...)
	}

	// 1. Valid hosted Iceberg dataset timeseries + derived formula timeseries + Interface inheritance + monotonic markings/sensitivity.
	ont, diags := compile(map[string]string{
		"ontology.yaml": `ontology:
  apiName: fleet_telemetry
  displayName: Fleet Telemetry
`,
		"interfaces.yaml": `interfaceTypes:
  - apiName: ThermalAsset
    properties:
      inletTemp: { type: timeseries }
      outletTemp: { type: timeseries }
      tempDelta:
        type: timeseries
        timeseries:
          defaultUnit: C
          formula:
            inputs:
              - { alias: inlet, property: inletTemp }
              - { alias: outlet, property: outletTemp }
            steps:
              - { output: delta, op: binaryOp, left: outlet, right: inlet, binaryOp: sub }
            output: delta
`,
		"objects.yaml": `objectTypes:
  - apiName: Turbine
    primaryKey: turbineId
    titleProperty: turbineId
    implements: [ThermalAsset]
    properties:
      turbineId: { type: string, required: true }
      inletTemp:
        type: timeseries
        sensitivity: CONFIDENTIAL
        markings: ["COMPARTMENT:PROPULSION"]
        timeseries:
          dataset: turbine_telemetry_iceberg
          datasetBranch: main
          seriesIdColumn: sensor_key
          timestampColumn: sample_ts
          valueColumn: reading_c
          defaultUnit: C
      outletTemp:
        type: timeseries
        sensitivity: INTERNAL
        markings: ["ORGANIZATION:EAST"]
        timeseries:
          dataset: turbine_telemetry_iceberg
          defaultUnit: C
      tempDelta:
        type: timeseries
`,
	})
	if diags.HasErrors(false) {
		t.Fatalf("expected clean compilation, got: %s", diags)
	}
	turb := ont.ObjectTypes["Turbine"]
	if turb == nil {
		t.Fatal("missing Turbine")
	}
	inlet := turb.Properties["inletTemp"]
	sCol, tCol, vCol := inlet.TimeSeries.EffectiveColumns()
	if sCol != "sensor_key" || tCol != "sample_ts" || vCol != "reading_c" {
		t.Fatalf("unexpected effective columns: %s %s %s", sCol, tCol, vCol)
	}
	delta := turb.Properties["tempDelta"]
	if !delta.IsDerivedTimeSeries() {
		t.Fatalf("expected Turbine.tempDelta to inherit InterfaceType formula config")
	}
	if delta.Sensitivity != SensConfidential {
		t.Fatalf("expected monotonic sensitivity CONFIDENTIAL, got %s", delta.Sensitivity)
	}
	if !slices.Contains(delta.Markings, "COMPARTMENT:PROPULSION") || !slices.Contains(delta.Markings, "ORGANIZATION:EAST") {
		t.Fatalf("expected monotonic marking union, got %v", delta.Markings)
	}

	// 2. Cycle detection -> OT048.
	_, cycDiags := compile(map[string]string{
		"ontology.yaml": "ontology:\n  apiName: cyc_ts\n",
		"objects.yaml": `objectTypes:
  - apiName: Sensor
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      a:
        type: timeseries
        timeseries:
          formula:
            inputs: [{ alias: b, property: b }]
            steps: [{ output: x, op: rollingMean, input: b, window: 3 }]
      b:
        type: timeseries
        timeseries:
          formula:
            inputs: [{ alias: a, property: a }]
            steps: [{ output: y, op: rollingMean, input: a, window: 3 }]
`,
	})
	if !slices.Contains(cycDiags.Codes(), "OT048") {
		t.Fatalf("expected OT048 on cyclic derived timeseries, got %v (%s)", cycDiags.Codes(), cycDiags)
	}

	// 3. Mutually exclusive dataset + connector -> OT048.
	_, clashDiags := compile(map[string]string{
		"ontology.yaml": "ontology:\n  apiName: clash_ts\n  connectors:\n    pg: { kind: postgres }\n",
		"objects.yaml": `objectTypes:
  - apiName: Sensor
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      a:
        type: timeseries
        timeseries:
          connector: pg
          dataset: ts_ds
`,
	})
	if !slices.Contains(clashDiags.Codes(), "OT048") {
		t.Fatalf("expected OT048 on connector+dataset clash, got %v", clashDiags.Codes())
	}
}
