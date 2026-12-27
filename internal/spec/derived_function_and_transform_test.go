package spec_test

import (
	"testing"
	"testing/fstest"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/spec"
)

func compileDerivedTransformFS(t *testing.T, objYAML, fnYAML, migYAML string) (*spec.CompiledOntology, spec.Diagnostics) {
	t.Helper()
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: fleet_ops
  displayName: Fleet Ops
  cipherChannels:
    - apiName: piiVault
      displayName: PII Vault
      defaultMaskPattern: last4
`)},
		"object-types.yaml":   {Data: []byte(objYAML)},
		"function-types.yaml": {Data: []byte(fnYAML)},
	}
	if migYAML != "" {
		fsys["migrations.yaml"] = &fstest.MapFile{Data: []byte(migYAML)}
	}
	files, diags := spec.LoadFS(fsys, ".")
	ont, more := spec.Compile(files)
	return ont, append(diags, more...)
}

const sampleDerivedFunctionsYAML = `
functionTypes:
  - apiName: computeOrderRiskBatch
    displayName: Compute Order Risk Batch
    parameters:
      rows: { type: string }
    output:
      type: double
    function:
      runtime: python
      ref: compute_order_risk_batch
  - apiName: llmScorer
    displayName: LLM Scorer
    kind: llm
    parameters:
      rows: { type: string }
    output:
      type: double
    llm:
      prompt:
        template: "score {{rows}}"
`

func TestFunctionDerivedPropertyCompileValidAndInvalid(t *testing.T) {
	validObj := `
objectTypes:
  - apiName: WorkOrder
    displayName: Work Order
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      priority: { type: integer }
      estimatedHours: { type: double }
      riskScore:
        type: double
        derived:
          function:
            ref: computeOrderRiskBatch
            inputProperties: [priority, estimatedHours]
            timeoutMs: 2000
`
	ont, diags := compileDerivedTransformFS(t, validObj, sampleDerivedFunctionsYAML, "")
	if diags.HasErrors(false) {
		t.Fatalf("expected clean compile, got: %v", diags)
	}
	prop := ont.ObjectTypes["WorkOrder"].Properties["riskScore"]
	if !prop.IsDerived() || !prop.IsFunctionDerived() || prop.Derived.Function.EffectiveTimeoutMs() != 2000 {
		t.Fatalf("unexpected riskScore property: %+v", prop)
	}

	invalidCases := []struct {
		name string
		obj  string
	}{
		{
			name: "llm function forbidden",
			obj: `
objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      priority: { type: integer }
      riskScore:
        type: double
        derived:
          function:
            ref: llmScorer
            inputProperties: [priority]
`,
		},
		{
			name: "cipher inputProperty forbidden",
			obj: `
objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      secretCode: { type: string, cipher: { channel: piiVault } }
      riskScore:
        type: double
        derived:
          function:
            ref: computeOrderRiskBatch
            inputProperties: [secretCode]
`,
		},
		{
			name: "derived inputProperty forbidden",
			obj: `
objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      a: { type: integer }
      b:
        type: integer
        derived:
          expr:
            op: add
            args: [{ property: a }, { literal: 1 }]
      riskScore:
        type: double
        derived:
          function:
            ref: computeOrderRiskBatch
            inputProperties: [b]
`,
		},
		{
			name: "timeoutMs out of range",
			obj: `
objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      priority: { type: integer }
      riskScore:
        type: double
        derived:
          function:
            ref: computeOrderRiskBatch
            inputProperties: [priority]
            timeoutMs: 9000
`,
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := compileDerivedTransformFS(t, tc.obj, sampleDerivedFunctionsYAML, "")
			if !hasDiagCode(diags, "OT044") {
				t.Fatalf("expected OT044, got: %v", diags)
			}
		})
	}
}

func TestTransformPropertyMigrationCompileMG004(t *testing.T) {
	baseObj := `
objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      priority: { type: integer }
      priorityBand: { type: string }
      secretCode: { type: string, cipher: { channel: piiVault } }
      riskScore:
        type: double
        derived:
          function:
            ref: computeOrderRiskBatch
            inputProperties: [priority]
`
	validMig := `
migrations:
  - type: transformProperty
    objectType: WorkOrder
    property: priorityBand
    expr: 'object.priority <= 2 ? "URGENT" : "NORMAL"'
`
	if _, diags := compileDerivedTransformFS(t, baseObj, sampleDerivedFunctionsYAML, validMig); diags.HasErrors(false) {
		t.Fatalf("expected clean transformProperty compile, got: %v", diags)
	}

	badCases := []struct {
		name string
		mig  string
	}{
		{
			name: "target primaryKey forbidden",
			mig: `
migrations:
  - type: transformProperty
    objectType: WorkOrder
    property: id
    expr: '"NEW"'
`,
		},
		{
			name: "target cipher forbidden",
			mig: `
migrations:
  - type: transformProperty
    objectType: WorkOrder
    property: secretCode
    expr: '"MASKED"'
`,
		},
		{
			name: "target derived forbidden",
			mig: `
migrations:
  - type: transformProperty
    objectType: WorkOrder
    property: riskScore
    expr: '1.0'
`,
		},
		{
			name: "expr reading cipher property forbidden",
			mig: `
migrations:
  - type: transformProperty
    objectType: WorkOrder
    property: priorityBand
    expr: 'object.secretCode'
`,
		},
		{
			name: "expr syntax error rejected",
			mig: `
migrations:
  - type: transformProperty
    objectType: WorkOrder
    property: priorityBand
    expr: 'object.priority <= '
`,
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := compileDerivedTransformFS(t, baseObj, sampleDerivedFunctionsYAML, tc.mig)
			if !hasDiagCode(diags, "MG004") {
				t.Fatalf("expected MG004, got: %v", diags)
			}
		})
	}
}
