package spec

import (
	"strings"
	"testing"
)

func compileMultimodalSpec(t *testing.T, fnYAML string) (*CompiledOntology, []Diagnostic) {
	t.Helper()
	return compileMapFS(t, map[string]string{
		"ontology.yaml": `
ontology:
  apiName: inspection_demo
  displayName: Inspection Demo
`,
		"interfaces.yaml": `
interfaceTypes:
  - apiName: Inspectable
    displayName: Inspectable
    properties:
      photoRef:
        type: mediaReference
`,
		"objects.yaml": `
objectTypes:
  - apiName: WorkOrder
    displayName: Work Order
    primaryKey: id
    titleProperty: title
    implements: [Inspectable]
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      photoRef: { type: mediaReference }
      galleryRefs: { type: "array<mediaReference>" }
      reportFile: { type: attachment }
      extraRef1: { type: mediaReference }
      extraRef2: { type: mediaReference }
`,
		"functions.yaml": fnYAML,
	}, CompileOptions{})
}

func TestMultimodalFunctionCompileValid(t *testing.T) {
	ont, diags := compileMultimodalSpec(t, `
functionTypes:
  - apiName: inspectCrackSeverity
    kind: llm
    displayName: Inspect Crack Severity
    description: Analyze inspection photos and PDF reports
    parameters:
      workOrder:
        type: objectRef<WorkOrder>
        required: true
    output:
      type: struct
      fields:
        severity: { type: string, required: true }
        pageRef: { type: integer }
    llm:
      prompt:
        template: "Assess crack severity for {{workOrder.title}}"
      allowedTools: [objects_get, inspect_object_media]
      mediaInputs:
        - param: workOrder
          property: photoRef
        - param: workOrder
          property: galleryRefs
          maxPages: 10
        - param: workOrder
          property: reportFile
          maxPages: 5
`)
	for _, d := range diags {
		if d.Severity == SevError {
			t.Fatalf("unexpected compile error: %s %s %s", d.Code, d.Path, d.Message)
		}
	}
	ft := ont.FunctionTypes["inspectCrackSeverity"]
	if ft == nil || ft.LLM == nil {
		t.Fatalf("expected compiled llm function")
	}
	if len(ft.LLM.MediaInputs) != 3 {
		t.Fatalf("expected 3 mediaInputs, got %d", len(ft.LLM.MediaInputs))
	}
	if ft.LLM.MediaInputs[2].Property != "reportFile" || ft.LLM.MediaInputs[2].MaxPages != 5 {
		t.Fatalf("unexpected third mediaInput: %+v", ft.LLM.MediaInputs[2])
	}
}

func TestMultimodalFunctionCompileRejectsInvalidFT008(t *testing.T) {
	cases := []struct {
		name       string
		yaml       string
		wantSubstr string
	}{
		{
			name: "exceeds max 4 bindings",
			yaml: `
functionTypes:
  - apiName: tooManyMedia
    kind: llm
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
    output: string
    llm:
      prompt: { template: "analyze" }
      mediaInputs:
        - { param: wo, property: photoRef }
        - { param: wo, property: galleryRefs }
        - { param: wo, property: reportFile }
        - { param: wo, property: extraRef1 }
        - { param: wo, property: extraRef2 }
`,
			wantSubstr: "cannot exceed 4",
		},
		{
			name: "unknown parameter",
			yaml: `
functionTypes:
  - apiName: badParam
    kind: llm
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
    output: string
    llm:
      prompt: { template: "analyze" }
      mediaInputs:
        - { param: missingParam, property: photoRef }
`,
			wantSubstr: "does not reference a declared parameter",
		},
		{
			name: "non-objectRef scalar param",
			yaml: `
functionTypes:
  - apiName: scalarParam
    kind: llm
    parameters:
      woId: { type: string, required: true }
    output: string
    llm:
      prompt: { template: "analyze" }
      mediaInputs:
        - { param: woId, property: photoRef }
`,
			wantSubstr: "concrete objectRef<T>",
		},
		{
			name: "objectSet param rejected",
			yaml: `
functionTypes:
  - apiName: setParam
    kind: llm
    parameters:
      wos: { type: objectSet<WorkOrder>, required: true }
    output: string
    llm:
      prompt: { template: "analyze" }
      mediaInputs:
        - { param: wos, property: photoRef }
`,
			wantSubstr: "concrete objectRef<T>",
		},
		{
			name: "interface objectRef param rejected",
			yaml: `
functionTypes:
  - apiName: ifaceParam
    kind: llm
    parameters:
      item: { type: objectRef<@Inspectable>, required: true }
    output: string
    llm:
      prompt: { template: "analyze" }
      mediaInputs:
        - { param: item, property: photoRef }
`,
			wantSubstr: "concrete objectRef<T>",
		},
		{
			name: "unknown property",
			yaml: `
functionTypes:
  - apiName: missingProp
    kind: llm
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
    output: string
    llm:
      prompt: { template: "analyze" }
      mediaInputs:
        - { param: wo, property: noSuchPhoto }
`,
			wantSubstr: "does not exist",
		},
		{
			name: "non-media string property",
			yaml: `
functionTypes:
  - apiName: stringProp
    kind: llm
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
    output: string
    llm:
      prompt: { template: "analyze" }
      mediaInputs:
        - { param: wo, property: title }
`,
			wantSubstr: "must be mediaReference, array<mediaReference>, or attachment",
		},
		{
			name: "maxPages out of bounds high",
			yaml: `
functionTypes:
  - apiName: highPages
    kind: llm
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
    output: string
    llm:
      prompt: { template: "analyze" }
      mediaInputs:
        - { param: wo, property: photoRef, maxPages: 21 }
`,
			wantSubstr: "between 1 and 20",
		},
		{
			name: "maxPages zero explicit",
			yaml: `
functionTypes:
  - apiName: zeroPages
    kind: llm
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
    output: string
    llm:
      prompt: { template: "analyze" }
      mediaInputs:
        - { param: wo, property: photoRef, maxPages: 0 }
`,
			wantSubstr: "between 1 and 20",
		},
		{
			name: "duplicate param and property",
			yaml: `
functionTypes:
  - apiName: dupBinding
    kind: llm
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
    output: string
    llm:
      prompt: { template: "analyze" }
      mediaInputs:
        - { param: wo, property: photoRef }
        - { param: wo, property: photoRef }
`,
			wantSubstr: "duplicate mediaInputs binding",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := compileMultimodalSpec(t, tc.yaml)
			if !hasDiagCode(diags, "FT008") {
				t.Fatalf("expected FT008 diagnostic, got %+v", diags)
			}
			matched := false
			for _, d := range diags {
				if d.Code == "FT008" && strings.Contains(d.Message, tc.wantSubstr) {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("expected FT008 message containing %q, got %+v", tc.wantSubstr, diags)
			}
		})
	}
}
