package oms

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/pkg/functionsdk"
)

func TestContractTestsWithAsPrincipalMockLinksAndLLMReplay(t *testing.T) {
	typesYAML := `objectTypes:
  - apiName: Patient
    primaryKey: id
    titleProperty: name
    requirePurpose: true
    allowedPurposes: [CLINICAL_CARE]
    restrictedView:
      rules:
        - name: deptScope
          expr: "dept == actor.department"
      bypassRoles: [clinical_admin, clinical_auditor]
    properties:
      id: { type: string, required: true }
      name: { type: string }
      dept: { type: string }
      ssn:
        type: string
        maskingPolicy:
          maskMode: LAST4
          rules:
            - name: deptOwner
              expr: "dept == actor.department"
          bypassRoles: [clinical_admin]
      diagnosis: { type: string, sensitivity: RESTRICTED }
  - apiName: LabOrder
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      patientId: { type: string }
      status: { type: string }
      cost: { type: double }
`

	linksYAML := `linkTypes:
  - apiName: patientOrders
    from: { objectType: Patient, apiName: orders, cardinality: MANY }
    to: { objectType: LabOrder, apiName: patients, cardinality: MANY }
    joinTable:
      connector: mainDb
      table: patient_order_links
      fromColumn: patient_id
      toColumn: order_id
    properties:
      priority: { type: string }
      billingTag: { type: string, sensitivity: CONFIDENTIAL }
`

	functionsYAML := `functionTypes:
  - apiName: callerDept
    output: string
    expression: "caller.department + ':' + caller.purpose"
  - apiName: readPatientSsn
    parameters: { patient: { type: "objectRef<Patient>", required: true } }
    output: string
    expression: "patient.ssn"
  - apiName: sumUrgentOrders
    parameters: { patientId: { type: string, required: true } }
    output: double
    function: { runtime: go_test, ref: sumUrgentOrders }
  - apiName: probeRestrictedEdge
    parameters: { patientId: { type: string, required: true } }
    output: integer
    function: { runtime: go_test, ref: probeRestrictedEdge }
  - apiName: triageSummary
    kind: llm
    parameters: { patient: { type: "objectRef<Patient>", required: true } }
    output:
      type: struct
      fields:
        severity: { type: string, required: true }
        score: { type: integer, required: true }
    llm:
      model: { provider: openai, name: gpt-4o }
      promptVersion: v1
      prompt:
        system: Triage assistant
        template: "Assess patient {{patient.name}}"
      outputSchema:
        type: object
        required: [severity, score]
        properties:
          severity: { type: string, enum: [LOW, MEDIUM, HIGH] }
          score: { type: integer, minimum: 1, maximum: 100 }
`

	testsYAML := `functionTests:
  - apiName: principalClaimEcho
    functionType: callerDept
    asPrincipal:
      id: dr-lin
      department: cardiology
      purpose: CLINICAL_CARE
    expect: { output: "cardiology:CLINICAL_CARE" }

  - apiName: purposeMissingRejected
    functionType: readPatientSsn
    asPrincipal:
      id: dr-lin
      department: cardiology
    inputs: { patient: PT-1 }
    mockObjects:
      Patient:
        - { id: PT-1, name: Alice, dept: cardiology, ssn: "123-45-6789" }
    expect: { errorCode: PURPOSE_REQUIRED }

  - apiName: restrictedViewHidesOtherDept
    functionType: readPatientSsn
    asPrincipal:
      id: dr-lin
      department: neurology
      purpose: CLINICAL_CARE
    inputs: { patient: PT-1 }
    mockObjects:
      Patient:
        - { id: PT-1, name: Alice, dept: cardiology, ssn: "123-45-6789" }
    expect: { errorCode: OBJECT_NOT_FOUND }

  - apiName: maskingAndPurposeAllowed
    functionType: readPatientSsn
    asPrincipal:
      id: dr-lin
      department: cardiology
      purpose: CLINICAL_CARE
    inputs: { patient: PT-1 }
    mockObjects:
      Patient:
        - { id: PT-1, name: Alice, dept: cardiology, ssn: "123-45-6789" }
    expect: { output: "123-45-6789" }

  - apiName: cellMaskingLast4Applied
    functionType: readPatientSsn
    asPrincipal:
      id: auditor-lee
      roles: [clinical_auditor]
      department: billing
      purpose: CLINICAL_CARE
    inputs: { patient: PT-1 }
    mockObjects:
      Patient:
        - { id: PT-1, name: Alice, dept: cardiology, ssn: "123-45-6789" }
    expect: { output: "****6789" }

  - apiName: graphEdgeWhereAndAggregate
    functionType: sumUrgentOrders
    asPrincipal:
      id: dr-lin
      department: cardiology
      purpose: CLINICAL_CARE
    inputs: { patientId: PT-1 }
    mockObjects:
      Patient:
        - { id: PT-1, name: Alice, dept: cardiology, ssn: "123-45-6789" }
      LabOrder:
        - { id: LO-1, patientId: PT-1, status: OPEN, cost: 120.5 }
        - { id: LO-2, patientId: PT-1, status: OPEN, cost: 79.5 }
        - { id: LO-3, patientId: PT-1, status: CLOSED, cost: 500.0 }
    mockLinks:
      patientOrders:
        - { from: PT-1, to: LO-1, properties: { priority: URGENT, billingTag: VIP } }
        - { from: PT-1, to: LO-2, properties: { priority: ROUTINE, billingTag: STD } }
        - { from: PT-1, to: LO-3, properties: { priority: URGENT, billingTag: VIP } }
    expect: { output: 620.5 }

  - apiName: edgeSideChannelBlocked
    functionType: probeRestrictedEdge
    asPrincipal:
      id: dr-lin
      department: cardiology
      purpose: CLINICAL_CARE
      clearance: INTERNAL
    inputs: { patientId: PT-1 }
    mockObjects:
      Patient:
        - { id: PT-1, name: Alice, dept: cardiology }
      LabOrder:
        - { id: LO-1, patientId: PT-1, status: OPEN, cost: 100 }
    mockLinks:
      patientOrders:
        - { from: PT-1, to: LO-1, properties: { priority: URGENT, billingTag: VIP } }
    expect: { errorCode: FIELD_NOT_PERMITTED }

  - apiName: llmDeterministicReplayPass
    functionType: triageSummary
    asPrincipal:
      id: dr-lin
      department: cardiology
      purpose: CLINICAL_CARE
    inputs: { patient: PT-1 }
    mockObjects:
      Patient:
        - { id: PT-1, name: Alice, dept: cardiology }
    mockLlmOutput: { severity: HIGH, score: 92 }
    expect: { output: { severity: HIGH, score: 92 } }

  - apiName: llmSchemaViolationRejected
    functionType: triageSummary
    asPrincipal:
      id: dr-lin
      department: cardiology
      purpose: CLINICAL_CARE
    inputs: { patient: PT-1 }
    mockObjects:
      Patient:
        - { id: PT-1, name: Alice, dept: cardiology }
    mockLlmOutput: { severity: CRITICAL_UNKNOWN, score: 999 }
    expect: { errorCode: FUNCTION_INVALID_OUTPUT }
`

	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml":  {Data: []byte("ontology:\n  apiName: med\n  connectors:\n    mainDb: { kind: postgres, dsnRef: env://PG_DSN }\n")},
		"types.yaml":     {Data: []byte(typesYAML)},
		"links.yaml":     {Data: []byte(linksYAML)},
		"functions.yaml": {Data: []byte(functionsYAML)},
		"tests.yaml":     {Data: []byte(testsYAML)},
	}, "mem")
	ont, cd := spec.Compile(files)
	if ld.HasErrors(false) || cd.HasErrors(false) {
		t.Fatalf("compile failed: %v %v", ld, cd)
	}

	// Host a real functionsdk Go runtime to exercise /search-around (with edgeWhere) and /aggregate callbacks.
	fnSrv := functionsdk.NewServer(functionsdk.Options{})
	fnSrv.RegisterQuery("sumUrgentOrders", "", func(ctx context.Context, req *functionsdk.Request) (any, error) {
		pid := functionsdk.StringVal(req.Params, "patientId")
		page, err := req.Reader.SearchAround(ctx, functionsdk.SearchAroundRequest{
			Type:      "Patient",
			PK:        pid,
			Link:      "orders",
			EdgeWhere: map[string]any{"eq": map[string]any{"field": "priority", "value": "URGENT"}},
		})
		if err != nil {
			return nil, err
		}
		pks := make([]any, 0, len(page.Data))
		for _, o := range page.Data {
			pks = append(pks, o.PK)
		}
		agg, err := req.Reader.Aggregate(ctx, functionsdk.AggregateRequest{
			Type:    "LabOrder",
			Where:   map[string]any{"in": map[string]any{"field": "id", "values": pks}},
			Metrics: []map[string]any{{"op": "sum", "field": "cost", "name": "total"}},
		})
		if err != nil {
			return nil, err
		}
		return functionsdk.FloatVal(agg.Groups[0].Metrics, "total"), nil
	})
	fnSrv.RegisterQuery("probeRestrictedEdge", "", func(ctx context.Context, req *functionsdk.Request) (any, error) {
		pid := functionsdk.StringVal(req.Params, "patientId")
		_, err := req.Reader.SearchAround(ctx, functionsdk.SearchAroundRequest{
			Type:      "Patient",
			PK:        pid,
			Link:      "orders",
			EdgeWhere: map[string]any{"eq": map[string]any{"field": "billingTag", "value": "VIP"}},
		})
		if err != nil {
			if strings.Contains(err.Error(), "FIELD_NOT_PERMITTED") {
				return nil, functionsdk.Forbidden("FIELD_NOT_PERMITTED", "%v", err)
			}
			return nil, err
		}
		return 1, nil
	})
	fnHTTP := httptest.NewServer(fnSrv.Handler())
	defer fnHTTP.Close()

	svc := NewService(nil)
	var cbSrv *httptest.Server
	ftr := &FunctionTestRuntimes{
		Static: map[string]string{"go_test": fnHTTP.URL},
	}
	svc.SetFunctionTestRuntimes(ftr)
	cbSrv = httptest.NewServer(http.StripPrefix("/internal/function-reads", ftr.CallbackHandler()))
	defer cbSrv.Close()
	ftr.CallbackURL = cbSrv.URL

	res, err := svc.RunFunctionContractTests(tenant.WithOrg(context.Background(), "org-med"), ont, MainBranch, nil)
	if err != nil {
		t.Fatalf("RunFunctionContractTests: %v", err)
	}
	if res.Total != 9 || res.Failed != 0 {
		for _, r := range res.Results {
			if !r.Passed {
				t.Errorf("test %s failed: reason=%s actualOut=%v actualErr=%s", r.APIName, r.FailureReason, r.ActualOutput, r.ActualError)
			}
		}
		t.Fatalf("expected 9/9 passed, got %d/%d", res.Passed, res.Total)
	}
}

func TestFT010CompileValidatesAsPrincipalMockLinksAndMockLLMOutput(t *testing.T) {
	files, _ := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: med\n")},
		"types.yaml": {Data: []byte(`objectTypes:
  - apiName: Alpha
    primaryKey: id
    properties: { id: { type: string, required: true } }
`)},
		"functions.yaml": {Data: []byte(`functionTypes:
  - apiName: exprFn
    output: string
    expression: "'ok'"
`)},
		"tests.yaml": {Data: []byte(`functionTests:
  - apiName: badTest
    functionType: exprFn
    asPrincipal:
      clearance: TOP_SECRET
      markings: ["bad-marking"]
    mockLinks:
      unknownLink:
        - { from: A-1, to: A-2 }
    mockLlmOutput: "not-allowed-on-expr"
    expect: { output: ok }
`)},
	}, "mem")
	_, diags := spec.Compile(files)
	var msgs []string
	for _, d := range diags {
		if d.Code == "FT010" {
			msgs = append(msgs, d.Message)
		}
	}
	joined := strings.Join(msgs, " | ")
	for _, want := range []string{"clearance", "invalid marking", "unknown linkType", "not kind: llm"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected FT010 diagnostic containing %q, got: %s", want, joined)
		}
	}
}
