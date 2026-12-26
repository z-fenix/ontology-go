package spec_test

import (
	"testing"
	"testing/fstest"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/spec"
)

const baseActionValidatorOntology = `
ontology:
  apiName: hangar
  displayName: Hangar Ops
  cipherChannels:
    - apiName: piiVault
      displayName: PII Vault
      defaultMaskPattern: last4
`

const baseActionValidatorObjects = `
objectTypes:
  - apiName: WorkOrder
    displayName: Work Order
    primaryKey: id
    titleProperty: title
    properties:
      id:
        type: string
        required: true
      title:
        type: string
        required: true
      priority:
        type: integer
      scheduledStart:
        type: string
      secretNote:
        type: string
        cipher:
          channel: piiVault
          maskPattern: last4
`

const baseActionValidatorFunctions = `
functionTypes:
  - apiName: validateScheduleCapacity
    displayName: Validate Schedule Capacity
    parameters:
      workOrder:
        type: objectRef<WorkOrder>
        required: true
      newStart:
        type: string
        required: true
    output:
      type: struct
      fields:
        valid:
          type: boolean
          required: true
        message:
          type: string
    function:
      runtime: python
      ref: validate_schedule_capacity

  - apiName: llmChecker
    displayName: LLM Checker
    kind: llm
    parameters:
      workOrder:
        type: objectRef<WorkOrder>
        required: true
    output:
      type: boolean
    llm:
      prompt:
        template: "Check {{workOrder}}"

  - apiName: celOnlyChecker
    displayName: CEL Only Checker
    parameters:
      newStart:
        type: string
        required: true
    output:
      type: boolean
    expression: "newStart != ''"
`

func compileValidatorFS(t *testing.T, actionYAML string) (*spec.CompiledOntology, spec.Diagnostics) {
	t.Helper()
	fsys := fstest.MapFS{
		"ontology.yaml":       {Data: []byte(baseActionValidatorOntology)},
		"object-types.yaml":   {Data: []byte(baseActionValidatorObjects)},
		"function-types.yaml": {Data: []byte(baseActionValidatorFunctions)},
		"action-types.yaml":   {Data: []byte(actionYAML)},
	}
	files, diags := spec.LoadFS(fsys, ".")
	ont, more := spec.Compile(files)
	return ont, append(diags, more...)
}

func hasDiagCode(diags spec.Diagnostics, code string) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}

func TestSubmissionCriteriaFunctionCompileValid(t *testing.T) {
	actionYAML := `
actionTypes:
  - apiName: rescheduleWorkOrder
    displayName: Reschedule Work Order
    parameters:
      workOrder:
        type: objectRef<WorkOrder>
        required: true
      scheduledStart:
        type: string
        required: true
      priority:
        type: integer
        required: true
    submissionCriteria:
      - expr: "priority >= 1 && priority <= 5"
        message: "priority out of range"
      - function:
          ref: validateScheduleCapacity
          params:
            workOrder: "{{params.workOrder}}"
            newStart: "{{params.scheduledStart}}"
          timeoutMs: 2500
        message: "hangar schedule capacity exceeded"
    rules:
      - modifyObject:
          object: "{{workOrder}}"
          set:
            scheduledStart: "{{scheduledStart}}"
            priority: "{{priority}}"
`
	ont, diags := compileValidatorFS(t, actionYAML)
	if diags.HasErrors(false) {
		t.Fatalf("expected clean compile, got diagnostics: %v", diags)
	}
	at := ont.ActionTypes["rescheduleWorkOrder"]
	if at == nil || len(at.SubmissionCriteria) != 2 {
		t.Fatalf("unexpected action or criteria: %+v", at)
	}
	fn := at.SubmissionCriteria[1].Function
	if fn == nil || fn.Ref != "validateScheduleCapacity" || fn.EffectiveTimeoutMs() != 2500 {
		t.Fatalf("unexpected criterion function: %+v", fn)
	}
}

func TestSubmissionCriteriaFunctionRejectsInvalidRules(t *testing.T) {
	cases := []struct {
		name     string
		wantCode string
		yaml     string
	}{
		{
			name:     "both expr and function set",
			wantCode: "AT016",
			yaml: `
actionTypes:
  - apiName: badBoth
    displayName: Bad Both
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
      scheduledStart: { type: string, required: true }
    submissionCriteria:
      - expr: "true"
        function:
          ref: validateScheduleCapacity
          params: { workOrder: "{{params.workOrder}}", newStart: "{{params.scheduledStart}}" }
    rules:
      - modifyObject: { object: "{{workOrder}}", set: { scheduledStart: "{{scheduledStart}}" } }
`,
		},
		{
			name:     "neither expr nor function set",
			wantCode: "AT016",
			yaml: `
actionTypes:
  - apiName: badEmpty
    displayName: Bad Empty
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
    submissionCriteria:
      - message: "missing both"
    rules:
      - modifyObject: { object: "{{workOrder}}", set: { title: "ok" } }
`,
		},
		{
			name:     "llm function forbidden",
			wantCode: "AT016",
			yaml: `
actionTypes:
  - apiName: badLLM
    displayName: Bad LLM
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
    submissionCriteria:
      - function:
          ref: llmChecker
          params: { workOrder: "{{params.workOrder}}" }
    rules:
      - modifyObject: { object: "{{workOrder}}", set: { title: "ok" } }
`,
		},
		{
			name:     "actionType ref forbidden",
			wantCode: "AT016",
			yaml: `
actionTypes:
  - apiName: helperAction
    displayName: Helper Action
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
    rules:
      - modifyObject: { object: "{{workOrder}}", set: { title: "ok" } }
  - apiName: badActionRef
    displayName: Bad Action Ref
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
    submissionCriteria:
      - function:
          ref: helperAction
    rules:
      - modifyObject: { object: "{{workOrder}}", set: { title: "ok" } }
`,
		},
		{
			name:     "non-hosted expression function forbidden",
			wantCode: "AT016",
			yaml: `
actionTypes:
  - apiName: badCelFn
    displayName: Bad CEL Fn
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
      scheduledStart: { type: string, required: true }
    submissionCriteria:
      - function:
          ref: celOnlyChecker
          params: { newStart: "{{params.scheduledStart}}" }
    rules:
      - modifyObject: { object: "{{workOrder}}", set: { scheduledStart: "{{scheduledStart}}" } }
`,
		},
		{
			name:     "timeoutMs below 100",
			wantCode: "AT016",
			yaml: `
actionTypes:
  - apiName: badLowTimeout
    displayName: Bad Low Timeout
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
      scheduledStart: { type: string, required: true }
    submissionCriteria:
      - function:
          ref: validateScheduleCapacity
          params: { workOrder: "{{params.workOrder}}", newStart: "{{params.scheduledStart}}" }
          timeoutMs: 50
    rules:
      - modifyObject: { object: "{{workOrder}}", set: { scheduledStart: "{{scheduledStart}}" } }
`,
		},
		{
			name:     "timeoutMs above 5000",
			wantCode: "AT016",
			yaml: `
actionTypes:
  - apiName: badHighTimeout
    displayName: Bad High Timeout
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
      scheduledStart: { type: string, required: true }
    submissionCriteria:
      - function:
          ref: validateScheduleCapacity
          params: { workOrder: "{{params.workOrder}}", newStart: "{{params.scheduledStart}}" }
          timeoutMs: 6000
    rules:
      - modifyObject: { object: "{{workOrder}}", set: { scheduledStart: "{{scheduledStart}}" } }
`,
		},
		{
			name:     "missing required function parameter",
			wantCode: "AT016",
			yaml: `
actionTypes:
  - apiName: badMissingParam
    displayName: Bad Missing Param
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
    submissionCriteria:
      - function:
          ref: validateScheduleCapacity
          params: { workOrder: "{{params.workOrder}}" }
    rules:
      - modifyObject: { object: "{{workOrder}}", set: { title: "ok" } }
`,
		},
		{
			name:     "unknown action parameter reference",
			wantCode: "AT016",
			yaml: `
actionTypes:
  - apiName: badUnknownParam
    displayName: Bad Unknown Param
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
    submissionCriteria:
      - function:
          ref: validateScheduleCapacity
          params: { workOrder: "{{params.workOrder}}", newStart: "{{params.doesNotExist}}" }
    rules:
      - modifyObject: { object: "{{workOrder}}", set: { title: "ok" } }
`,
		},
		{
			name:     "cipher property reference refused",
			wantCode: "OT043",
			yaml: `
actionTypes:
  - apiName: badCipherRef
    displayName: Bad Cipher Ref
    parameters:
      workOrder: { type: objectRef<WorkOrder>, required: true }
    submissionCriteria:
      - function:
          ref: validateScheduleCapacity
          params: { workOrder: "{{params.workOrder}}", newStart: "{{params.workOrder.secretNote}}" }
    rules:
      - modifyObject: { object: "{{workOrder}}", set: { title: "ok" } }
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := compileValidatorFS(t, tc.yaml)
			if !hasDiagCode(diags, tc.wantCode) {
				t.Fatalf("expected diagnostic %s, got: %v", tc.wantCode, diags)
			}
		})
	}
}
