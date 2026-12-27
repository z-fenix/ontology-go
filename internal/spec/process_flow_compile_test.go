package spec

import (
	"testing"
)

func TestWorkshopProcessFlowRuleVW016(t *testing.T) {
	baseOntology := `ontology:
  apiName: proc_demo
  displayName: Process Demo
  connectors:
    erp_db:
      kind: postgres
`
	baseInterfaces := `interfaceTypes:
  - apiName: Trackable
    properties:
      status: { type: string }
`
	baseObjects := `objectTypes:
  - apiName: WorkTicket
    primaryKey: id
    titleProperty: title
    implements: [Trackable]
    stateMachine:
      property: status
      initial: OPEN
      terminalStates: [RESOLVED]
      transitions:
        - from: [OPEN]
          to: IN_PROGRESS
        - from: [IN_PROGRESS]
          to: RESOLVED
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      status:
        type: string
        constraints:
          enum: [OPEN, IN_PROGRESS, RESOLVED]
      stage:
        type: string
        constraints:
          enum: [TRIAGE, BUILD, VERIFY]
      notes: { type: string }
  - apiName: VirtualTicket
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      status:
        type: string
        constraints:
          enum: [OPEN, DONE]
    datasource:
      connector: erp_db
      table: tickets
      mode: VIRTUAL
`

	// 1. Valid process_flow binding stateMachine default & enum stateProperty + declarative onNodeClick/onEdgeClick.
	validApp := `workshopApp:
  apiName: opsFlow
  displayName: Ops Flow
  variables:
    - name: tickets
      kind: objectSet
      objectType: WorkTicket
    - name: selectedState
      kind: scalar
  widgets:
    - id: flowDefault
      kind: process_flow
      inputVariable: tickets
      processFlow:
        slaThresholdSeconds: 3600
        windowDays: 30
        topVariantsLimit: 10
        targetVariable: tickets
      events:
        onNodeClick:
          - kind: setVariable
            targetVariable: selectedState
            value: "{{clickedGroup}}"
        onEdgeClick:
          - kind: refreshObjectSet
            targetVariable: tickets
    - id: flowEnum
      kind: process_flow
      inputVariable: tickets
      processFlow:
        stateProperty: stage
        slaThresholdSeconds: 1800
`
	_, diags := compileMapFS(t, map[string]string{
		"ontology.yaml":   baseOntology,
		"interfaces.yaml": baseInterfaces,
		"objects.yaml":    baseObjects,
		"views.yaml":      validApp,
	}, CompileOptions{})
	if diags.HasErrors(false) {
		t.Fatalf("expected valid process_flow app, got errors: %s", diags)
	}

	// 2. Invalid cases must all fail with VW016.
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "slaThresholdSeconds zero",
			yaml: `workshopApp:
  apiName: badSla
  variables:
    - { name: tickets, kind: objectSet, objectType: WorkTicket }
  widgets:
    - id: pf
      kind: process_flow
      inputVariable: tickets
      processFlow:
        slaThresholdSeconds: 0
`,
		},
		{
			name: "non-enum stateProperty",
			yaml: `workshopApp:
  apiName: badProp
  variables:
    - { name: tickets, kind: objectSet, objectType: WorkTicket }
  widgets:
    - id: pf
      kind: process_flow
      inputVariable: tickets
      processFlow:
        stateProperty: notes
        slaThresholdSeconds: 600
`,
		},
		{
			name: "interface objectSet forbidden",
			yaml: `workshopApp:
  apiName: badIface
  variables:
    - { name: tracked, kind: objectSet, interfaceType: Trackable }
  widgets:
    - id: pf
      kind: process_flow
      inputVariable: tracked
      processFlow:
        slaThresholdSeconds: 600
`,
		},
		{
			name: "virtual objectType forbidden",
			yaml: `workshopApp:
  apiName: badVirtual
  variables:
    - { name: vtickets, kind: objectSet, objectType: VirtualTicket }
  widgets:
    - id: pf
      kind: process_flow
      inputVariable: vtickets
      processFlow:
        stateProperty: status
        slaThresholdSeconds: 600
`,
		},
		{
			name: "invalid onNodeClick event kind",
			yaml: `workshopApp:
  apiName: badEvent
  variables:
    - { name: tickets, kind: objectSet, objectType: WorkTicket }
  widgets:
    - id: pf
      kind: process_flow
      inputVariable: tickets
      processFlow:
        slaThresholdSeconds: 600
      events:
        onNodeClick:
          - kind: evalJavaScript
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, d := compileMapFS(t, map[string]string{
				"ontology.yaml":   baseOntology,
				"interfaces.yaml": baseInterfaces,
				"objects.yaml":    baseObjects,
				"views.yaml":      tc.yaml,
			}, CompileOptions{})
			var sawVW016 bool
			for _, diag := range d {
				if diag.Code == "VW016" {
					sawVW016 = true
					break
				}
			}
			if !sawVW016 {
				t.Fatalf("expected VW016 error for %s, got: %s", tc.name, d)
			}
		})
	}
}
