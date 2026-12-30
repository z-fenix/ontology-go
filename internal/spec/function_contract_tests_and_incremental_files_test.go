package spec

import (
	"testing"
	"testing/fstest"
)

func compileTestFS(t *testing.T, files map[string]string) (*CompiledOntology, Diagnostics) {
	t.Helper()
	fs := fstest.MapFS{}
	for name, body := range files {
		fs[name] = &fstest.MapFile{Data: []byte(body)}
	}
	loaded, err := LoadFS(fs, ".")
	if err != nil {
		t.Fatalf("LoadFS: %v", err)
	}
	return Compile(loaded)
}

func TestFunctionContractTestsAndIncrementalFileSyncCompilation(t *testing.T) {
	baseOntology := `ontology:
  apiName: ops
  displayName: Ops
  connectors:
    lakeS3:
      kind: s3_parquet
      bucket: raw-lake
`
	baseObjects := `objectTypes:
  - apiName: WorkOrder
    displayName: Work Order
    primaryKey: orderId
    titleProperty: title
    datasource:
      connector: lakeS3
      table: work_orders
      syncMode: incremental_files
      fullReconcileEveryRuns: 24
    properties:
      orderId: { type: string, required: true }
      title: { type: string, required: true }
      hours: { type: double }
`
	baseFunctions := `functionTypes:
  - apiName: estimateCost
    displayName: Estimate Cost
    parameters:
      hours: { type: double, required: true }
      rate: { type: double, default: 100.0 }
    output: double
    expression: "hours * rate"
`

	// 1. Valid functionTests + incremental_files datasource compiles cleanly.
	ont, diags := compileTestFS(t, map[string]string{
		"ontology.yaml":  baseOntology,
		"objects.yaml":   baseObjects,
		"functions.yaml": baseFunctions,
		"fn_tests.yaml": `functionTests:
  - apiName: estimateBasic
    displayName: Estimate Basic
    functionType: estimateCost
    inputs: { hours: 4.5, rate: 80.0 }
    mockObjects:
      WorkOrder:
        - { orderId: "WO-1", title: "Pump", hours: 4.5 }
    expect:
      output: 360.0
      maxDurationMs: 500
`,
	})
	if diags.HasErrors(false) {
		t.Fatalf("expected valid compilation, got diagnostics: %s", diags)
	}
	if ont.ObjectTypes["WorkOrder"].Datasource.SyncMode != DatasourceSyncModeIncrementalFiles {
		t.Fatalf("expected incremental_files syncMode, got %q", ont.ObjectTypes["WorkOrder"].Datasource.SyncMode)
	}
	if ont.ObjectTypes["WorkOrder"].Datasource.FullReconcileEveryRuns != 24 {
		t.Fatalf("expected fullReconcileEveryRuns=24, got %d", ont.ObjectTypes["WorkOrder"].Datasource.FullReconcileEveryRuns)
	}
	tc := ont.FunctionTests["estimateBasic"]
	if tc == nil || tc.FunctionType != "estimateCost" || !tc.Expect.HasOutput {
		t.Fatalf("unexpected compiled functionTest: %#v", tc)
	}

	// 2. Invalid functionTests emit FT010 errors.
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "unknown functionType",
			yaml: `functionTests:
  - apiName: badFn
    functionType: missingFn
    expect: { output: 1 }
`,
		},
		{
			name: "missing required parameter",
			yaml: `functionTests:
  - apiName: missingParam
    functionType: estimateCost
    inputs: { rate: 50.0 }
    expect: { output: 50.0 }
`,
		},
		{
			name: "unknown input parameter",
			yaml: `functionTests:
  - apiName: extraParam
    functionType: estimateCost
    inputs: { hours: 2.0, bogus: 1 }
    expect: { output: 200.0 }
`,
		},
		{
			name: "both output and errorCode",
			yaml: `functionTests:
  - apiName: bothExpect
    functionType: estimateCost
    inputs: { hours: 2.0 }
    expect: { output: 200.0, errorCode: "BAD" }
`,
		},
		{
			name: "neither output nor errorCode",
			yaml: `functionTests:
  - apiName: emptyExpect
    functionType: estimateCost
    inputs: { hours: 2.0 }
    expect: { maxDurationMs: 100 }
`,
		},
		{
			name: "unknown mock object type",
			yaml: `functionTests:
  - apiName: badMockType
    functionType: estimateCost
    inputs: { hours: 2.0 }
    mockObjects:
      UnknownObj:
        - { id: "1" }
    expect: { output: 200.0 }
`,
		},
		{
			name: "mock object missing primary key",
			yaml: `functionTests:
  - apiName: badMockPK
    functionType: estimateCost
    inputs: { hours: 2.0 }
    mockObjects:
      WorkOrder:
        - { title: "No PK" }
    expect: { output: 200.0 }
`,
		},
		{
			name: "duplicate apiName",
			yaml: `functionTests:
  - apiName: dupTest
    functionType: estimateCost
    inputs: { hours: 1.0 }
    expect: { output: 100.0 }
  - apiName: dupTest
    functionType: estimateCost
    inputs: { hours: 2.0 }
    expect: { output: 200.0 }
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, d := compileTestFS(t, map[string]string{
				"ontology.yaml":  baseOntology,
				"objects.yaml":   baseObjects,
				"functions.yaml": baseFunctions,
				"fn_tests.yaml":  tc.yaml,
			})
			found := false
			for _, diag := range d {
				if diag.Code == "FT010" && diag.Severity == SevError {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected FT010 error for %s, got: %s", tc.name, d)
			}
		})
	}
}
