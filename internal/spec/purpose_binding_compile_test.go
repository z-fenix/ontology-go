package spec_test

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestPurposeBindingCompileRules(t *testing.T) {
	goodMap := map[string]string{
		"ontology.yaml": `
ontology:
  apiName: compliance_demo
  displayName: Compliance Demo
`,
		"webhooks.yaml": `
webhooks:
  - name: auditSink
    method: POST
    url: https://siem.example.com/hook
`,
		"objects/patient.yaml": `
objectType:
  apiName: PatientRecord
  primaryKey: id
  titleProperty: fullName
  requirePurpose: true
  allowedPurposes: [CLINICAL_CARE, SAFETY_AUDIT]
  properties:
    id:
      type: string
      required: true
    fullName:
      type: string
      required: true
    diagnosisNote:
      type: string
      allowedPurposes: [CLINICAL_CARE]
    status:
      type: string
`,
		"actions/flag.yaml": `
actionType:
  apiName: flagPatient
  parameters:
    patient:
      type: objectRef<PatientRecord>
      required: true
  rules:
    - modifyObject:
        object: "{{patient}}"
        set:
          status: "'FLAGGED'"
`,
		"automations/auto_flag.yaml": `
automationType:
  apiName: autoFlagPatient
  purpose: SAFETY_AUDIT
  principalId: svc-safety-bot
  trigger:
    event:
      objectType: PatientRecord
      on: MODIFY
  action:
    type: flagPatient
    parameters:
      patient: "{{pk}}"
`,
		"events/patient_stream.yaml": `
eventSubscription:
  apiName: patientEvents
  objectType: PatientRecord
  principalId: svc-safety-bot
  purpose: SAFETY_AUDIT
  events: [ADDED, MODIFIED]
  target:
    webhook: auditSink
`,
	}

	goodFS := fstest.MapFS{}
	for k, v := range goodMap {
		goodFS[k] = &fstest.MapFile{Data: []byte(v)}
	}
	goodFiles, ld := spec.LoadFS(goodFS, ".")
	ont, cd := spec.Compile(goodFiles)
	diags := append(ld, cd...)
	if diags.HasErrors(false) {
		t.Fatalf("expected valid purpose-binding ontology, got diagnostics: %v", diags)
	}
	v, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := v.Check(goodFiles); sdiags.HasErrors(false) {
		t.Fatalf("expected JSON Schema validation to pass, got: %v", sdiags)
	}
	ot := ont.ObjectTypes["PatientRecord"]
	if !ot.RequirePurpose || !slices.Equal(ot.AllowedPurposes, []string{"CLINICAL_CARE", "SAFETY_AUDIT"}) {
		t.Fatalf("unexpected ObjectType purpose config: require=%v allowed=%v", ot.RequirePurpose, ot.AllowedPurposes)
	}
	diagProp := ot.Properties["diagnosisNote"]
	if !diagProp.RequirePurpose || !slices.Equal(diagProp.AllowedPurposes, []string{"CLINICAL_CARE"}) {
		t.Fatalf("expected allowedPurposes to imply requirePurpose=true on property, got require=%v allowed=%v", diagProp.RequirePurpose, diagProp.AllowedPurposes)
	}
	if ont.Automations["autoFlagPatient"].Purpose != "SAFETY_AUDIT" || ont.Automations["autoFlagPatient"].PrincipalID != "svc-safety-bot" {
		t.Fatalf("unexpected automation purpose config: %+v", ont.Automations["autoFlagPatient"])
	}
	if ont.EventSubscriptions["patientEvents"].Purpose != "SAFETY_AUDIT" {
		t.Fatalf("unexpected eventSubscription purpose: %+v", ont.EventSubscriptions["patientEvents"])
	}

	// Negative tests: OT047, AU012, ES002.
	_, badDiags := compileInlineFiles(t, map[string]string{
		"ontology.yaml": `
ontology:
  apiName: compliance_bad
  displayName: Compliance Bad
`,
		"webhooks.yaml": `
webhooks:
  - name: auditSink
    method: POST
    url: https://siem.example.com/hook
`,
		"objects/patient.yaml": `
objectType:
  apiName: PatientRecord
  primaryKey: id
  titleProperty: fullName
  requirePurpose: false
  allowedPurposes: [SAFETY_AUDIT, SAFETY_AUDIT, "bad purpose!"]
  search:
    enabled: true
    textFields: [diagnosisNote]
  properties:
    id:
      type: string
      required: true
      requirePurpose: true
    fullName:
      type: string
      required: true
    diagnosisNote:
      type: string
      requirePurpose: true
    noteVec:
      type: vector(4)
      derivedFrom: diagnosisNote
      requirePurpose: true
    status:
      type: string
`,
		"actions/flag.yaml": `
actionType:
  apiName: flagPatient
  parameters:
    patient:
      type: objectRef<PatientRecord>
      required: true
  rules:
    - modifyObject:
        object: "{{patient}}"
        set:
          status: "'FLAGGED'"
`,
		"automations/auto_missing.yaml": `
automationType:
  apiName: autoMissingPurpose
  trigger:
    event:
      objectType: PatientRecord
      on: MODIFY
  action:
    type: flagPatient
    parameters:
      patient: "{{pk}}"
`,
		"automations/auto_wrong.yaml": `
automationType:
  apiName: autoWrongPurpose
  purpose: MARKETING_ONLY
  trigger:
    event:
      objectType: PatientRecord
      on: MODIFY
  action:
    type: flagPatient
    parameters:
      patient: "{{pk}}"
`,
		"events/sub_missing.yaml": `
eventSubscription:
  apiName: subMissingPurpose
  objectType: PatientRecord
  principalId: svc-bot
  events: [ADDED]
  target:
    webhook: auditSink
`,
		"events/sub_wrong.yaml": `
eventSubscription:
  apiName: subWrongPurpose
  objectType: PatientRecord
  principalId: svc-bot
  purpose: MARKETING_ONLY
  events: [ADDED]
  target:
    webhook: auditSink
`,
	})
	var codes []string
	var msgs []string
	for _, d := range badDiags {
		codes = append(codes, d.Code)
		msgs = append(msgs, d.Code+": "+d.Message)
	}
	joined := strings.Join(msgs, "\n")
	for _, wantCode := range []string{"OT047", "AU012", "ES002"} {
		if !slices.Contains(codes, wantCode) {
			t.Fatalf("expected diagnostic code %s, got:\n%s", wantCode, joined)
		}
	}
	for _, wantFrag := range []string{
		"cannot set requirePurpose: false while declaring allowedPurposes",
		"duplicate compliance purpose",
		"invalid compliance purpose code",
		"primaryKey property",
		"vector property",
		"search.textFields",
		"vector derivedFrom",
		"must declare a static compliance purpose",
		"not in objectType \"PatientRecord\" allowedPurposes",
	} {
		if !strings.Contains(joined, wantFrag) {
			t.Errorf("expected diagnostic containing %q, got:\n%s", wantFrag, joined)
		}
	}
}
