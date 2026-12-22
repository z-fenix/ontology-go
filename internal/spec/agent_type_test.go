package spec_test

import (
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func compileMap(t *testing.T, files map[string]string) (*spec.CompiledOntology, spec.Diagnostics) {
	t.Helper()
	fsys := fstest.MapFS{}
	for name, content := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}
	loaded, diags := spec.LoadFS(fsys, "mem")
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS unexpected errors: %v", diags)
	}
	return spec.Compile(loaded)
}

func baseOntologyFiles() map[string]string {
	return map[string]string{
		"ontology.yaml": `ontology:
  apiName: ops_demo
  displayName: Ops Demo
`,
		"object-types/order.yaml": `objectType:
  apiName: Order
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string }
`,
		"action-types/approve.yaml": `actionTypes:
  - apiName: approveOrder
    description: Approve an order
    ai:
      exposeToAgents: true
    parameters:
      order: { type: "objectRef<Order>", required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            status: "APPROVED"
  - apiName: hiddenAction
    description: Internal only
    parameters:
      order: { type: "objectRef<Order>", required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            status: "HIDDEN"
`,
	}
}

func TestAgentTypeCompileDefaultsLineageDiffAndSchema(t *testing.T) {
	files := baseOntologyFiles()
	files["agents/copilot.yaml"] = `agentType:
  apiName: orderCopilot
  displayName: Order Copilot
  description: Assists planners with order triage and approval staging.
  i18n:
    zh-CN: { displayName: 订单副驾驶 }
    en-US: { displayName: Order Copilot }
  systemPrompt: "You are a governed order assistant."
  permissionMode: default
  model:
    provider: anthropic
    name: claude-sonnet-4-20250514
    temperature: 0.2
    maxTokens: 2048
  capabilities:
    objectTypes: [Order]
    actionTypes: [approveOrder]
  budgets:
    maxTurns: 8
    maxCostCny: 5.5
  tags: [operations, triage]
`
	files["automations/auto_triage.yaml"] = `automationType:
  apiName: autoTriageOrder
  trigger:
    event:
      objectType: Order
      on: CREATE
  effect:
    agentTask:
      agentType: orderCopilot
      prompt: "Investigate new order {{pk}}"
      guardrailMode: READ_ONLY
`

	// 1. JSON Schema validation
	fsys := fstest.MapFS{}
	for name, content := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}
	loaded, ldiags := spec.LoadFS(fsys, "mem")
	if ldiags.HasErrors(false) {
		t.Fatalf("LoadFS: %v", ldiags)
	}
	v, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := v.Check(loaded); sdiags.HasErrors(false) {
		t.Fatalf("schema check failed: %v", sdiags)
	}

	// 2. Compile & verify defaults
	compiled, diags := spec.Compile(loaded)
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", diags)
	}
	ag := compiled.AgentTypes["orderCopilot"]
	if ag == nil {
		t.Fatalf("expected agentType orderCopilot")
	}
	if ag.Guardrails.DirectInjection != "BLOCK" || ag.Guardrails.IndirectInjection != "SANITIZE" ||
		!ag.Guardrails.TaintDowngradeToApproval || !ag.Guardrails.CanaryProtection {
		t.Fatalf("unexpected default guardrails: %+v", ag.Guardrails)
	}
	if !ag.Capabilities.AllowReadTools {
		t.Fatalf("expected default allowReadTools=true")
	}

	// 3. Lineage edges
	foundNode := false
	foundObjEdge := false
	foundActEdge := false
	foundAutoEdge := false
	for _, n := range compiled.Lineage.Nodes {
		if n.ID == "agent:orderCopilot" && n.Kind == spec.LineageNodeAgentType {
			foundNode = true
		}
	}
	for _, e := range compiled.Lineage.Edges {
		if e.From == "ot:Order" && e.To == "agent:orderCopilot" && e.Relation == "AGENT_USES_OBJECT_TYPE" {
			foundObjEdge = true
		}
		if e.From == "action:approveOrder" && e.To == "agent:orderCopilot" && e.Relation == "AGENT_USES_ACTION" {
			foundActEdge = true
		}
		if e.From == "automation:autoTriageOrder" && e.To == "agent:orderCopilot" && e.Relation == "INVOKES_AGENT" {
			foundAutoEdge = true
		}
	}
	if !foundNode || !foundObjEdge || !foundActEdge || !foundAutoEdge {
		t.Fatalf("missing lineage entries: node=%v obj=%v act=%v auto=%v", foundNode, foundObjEdge, foundActEdge, foundAutoEdge)
	}

	// 4. Diff detection: weakening guardrails + auto_safe marks breaking
	filesV2 := baseOntologyFiles()
	filesV2["agents/copilot.yaml"] = `agentType:
  apiName: orderCopilot
  systemPrompt: "Updated prompt."
  permissionMode: auto_safe
  guardrails:
    directInjection: OFF
    taintDowngradeToApproval: false
`
	compiledV2, diagsV2 := compileMap(t, filesV2)
	if diagsV2.HasErrors(false) {
		t.Fatalf("unexpected v2 errors: %v", diagsV2)
	}
	// Expect AG004 warning on weakened auto_safe guardrails
	foundWarn := false
	for _, d := range diagsV2 {
		if d.Code == "AG004" && d.Severity == spec.SevWarning {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("expected AG004 warning, got: %v", diagsV2)
	}

	cs := spec.Diff(compiled, compiledV2)
	foundBreaking := false
	for _, ch := range cs.Changes {
		if ch.Kind == spec.ChangeAgentType && ch.Path == "agentTypes.orderCopilot" && ch.Breaking {
			foundBreaking = true
		}
	}
	if !foundBreaking {
		t.Fatalf("expected breaking ChangeAgentType diff, got: %+v", cs.Changes)
	}
}

func TestAgentTypeCompileDiagnostics(t *testing.T) {
	files := baseOntologyFiles()
	files["agents/bad.yaml"] = `agentTypes:
  - apiName: brokenAgent
    permissionMode: invalid_mode
    capabilities:
      objectTypes: [MissingObject]
      actionTypes: [hiddenAction, MissingAction]
      functionTypes: [MissingFn]
    budgets:
      maxTurns: -1
    guardrails:
      directInjection: INVALID
`
	files["automations/bad_auto.yaml"] = `automationType:
  apiName: badAuto
  trigger:
    event:
      objectType: Order
      on: CREATE
  effect:
    agentTask:
      agentType: nonexistentAgent
      prompt: "Check {{pk}}"
`
	_, diags := compileMap(t, files)
	codes := map[string]bool{}
	for _, d := range diags {
		codes[d.Code] = true
	}
	for _, want := range []string{"AG001", "AG002", "AG003", "AU008"} {
		if !codes[want] {
			t.Fatalf("expected diagnostic %s, got: %v", want, diags)
		}
	}
}
