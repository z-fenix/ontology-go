package spec

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestCrossObjectInvariantsCompileAndValidation(t *testing.T) {
	files, ldiags := LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: finance_demo
  displayName: Finance Demo
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: PurchaseOrder
    primaryKey: poId
    titleProperty: poId
    properties:
      poId: { type: string, required: true }
      totalAmount: { type: double }
      status: { type: string }
    healthChecks:
      crossObjectInvariants:
        - name: po_must_have_lines
          kind: LINK_CARDINALITY
          link: lineItems
          minCount: 1
          maxCount: 100
          severity: CRITICAL
          onFailure: BLOCK_DOWNSTREAM
        - name: po_total_matches_lines
          kind: AGGREGATE_EQUALITY
          link: lineItems
          sourceProperty: totalAmount
          targetProperty: lineAmount
          aggregate: sum
          tolerance: 0.01
          severity: WARNING
  - apiName: POLineItem
    primaryKey: lineId
    titleProperty: lineId
    properties:
      lineId: { type: string, required: true }
      poId: { type: string }
      lineAmount: { type: double }
      sku: { type: string }
`)},
		"links.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: poHasLineItems
    from: { objectType: PurchaseOrder, apiName: lineItems, cardinality: MANY }
    to: { objectType: POLineItem, apiName: purchaseOrder, cardinality: ONE }
    foreignKey:
      on: POLineItem
      property: poId
`)},
	}, ".")
	if ldiags.HasErrors(false) {
		t.Fatalf("load failed: %v", ldiags)
	}
	ont, diags := Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("expected valid crossObjectInvariants to compile, got: %v", diags)
	}
	po := ont.ObjectTypes["PurchaseOrder"]
	if po == nil || po.HealthChecks == nil || len(po.HealthChecks.CrossObjectInvariants) != 2 {
		t.Fatalf("expected 2 compiled crossObjectInvariants, got %+v", po)
	}
	if po.HealthChecks.CrossObjectInvariants[0].Kind != "LINK_CARDINALITY" ||
		po.HealthChecks.CrossObjectInvariants[1].Kind != "AGGREGATE_EQUALITY" {
		t.Fatalf("unexpected invariant kinds: %+v", po.HealthChecks.CrossObjectInvariants)
	}

	// Negative cases: non-numeric aggregate target property & minCount > maxCount -> HC006.
	badObj := `objectTypes:
  - apiName: PurchaseOrder
    primaryKey: poId
    titleProperty: poId
    properties:
      poId: { type: string, required: true }
      totalAmount: { type: double }
      status: { type: string }
    healthChecks:
      crossObjectInvariants:
        - name: po_must_have_lines
          kind: LINK_CARDINALITY
          link: lineItems
          minCount: 10
          maxCount: 2
          severity: CRITICAL
          onFailure: BLOCK_DOWNSTREAM
        - name: po_total_matches_lines
          kind: AGGREGATE_EQUALITY
          link: lineItems
          sourceProperty: totalAmount
          targetProperty: sku
          aggregate: sum
          tolerance: 0.01
          severity: WARNING
  - apiName: POLineItem
    primaryKey: lineId
    titleProperty: lineId
    properties:
      lineId: { type: string, required: true }
      poId: { type: string }
      lineAmount: { type: double }
      sku: { type: string }
`
	badFiles, _ := LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: finance_demo\n  displayName: Finance Demo\n")},
		"objects.yaml":  &fstest.MapFile{Data: []byte(badObj)},
		"links.yaml":    &fstest.MapFile{Data: []byte("linkTypes:\n  - apiName: poHasLineItems\n    from: { objectType: PurchaseOrder, apiName: lineItems, cardinality: MANY }\n    to: { objectType: POLineItem, apiName: purchaseOrder, cardinality: ONE }\n    foreignKey:\n      on: POLineItem\n      property: poId\n")},
	}, ".")
	_, badDiags := Compile(badFiles)
	var hc006Count int
	for _, d := range badDiags {
		if d.Code == "HC006" {
			hc006Count++
		}
	}
	if hc006Count < 2 {
		t.Fatalf("expected >=2 HC006 diagnostics for invalid invariants, got %d (%v)", hc006Count, badDiags)
	}
}

func TestSkillTypesCompileDiffAndAgentSubsetValidation(t *testing.T) {
	baseFS := func(skillsYAML, agentsYAML string) fstest.MapFS {
		return fstest.MapFS{
			"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: ops_demo
  displayName: Ops Demo
`)},
			"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Ticket
    primaryKey: ticketId
    titleProperty: title
    properties:
      ticketId: { type: string, required: true }
      title: { type: string }
      status: { type: string }
`)},
			"actions.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: resolveTicket
    displayName: Resolve Ticket
    description: Resolve an open incident ticket.
    ai:
      exposeToAgents: true
    parameters:
      ticket: { type: objectRef<Ticket>, required: true }
    rules:
      - modifyObject:
          object: "{{ticket}}"
          set:
            status: RESOLVED
  - apiName: internalOnlyAction
    displayName: Internal Only
    description: Internal ticket closure action.
    ai:
      exposeToAgents: false
    parameters:
      ticket: { type: objectRef<Ticket>, required: true }
    rules:
      - modifyObject:
          object: "{{ticket}}"
          set:
            status: CLOSED
`)},
			"skills.yaml": &fstest.MapFile{Data: []byte(skillsYAML)},
			"agents.yaml": &fstest.MapFile{Data: []byte(agentsYAML)},
		}
	}

	validSkills := `skillTypes:
  - apiName: incidentTriageSop
    displayName: Incident Triage SOP
    description: Standard operating procedure for triaging and resolving incidents.
    triggers: ["incident", "triage"]
    actionTypes: ["resolveTicket"]
    steps:
      - id: gather
        title: Inspect ticket
        instruction: Read Ticket details before acting.
      - id: resolve
        title: Resolve ticket
        instruction: Invoke resolveTicket with verified ID.
        actionType: resolveTicket
`
	validAgents := `agentTypes:
  - apiName: opsCopilot
    displayName: Ops Copilot
    description: Incident copilot
    systemPrompt: Follow incidentTriageSop strictly.
    capabilities:
      objectTypes: ["Ticket"]
      actionTypes: ["resolveTicket"]
      skills: ["incidentTriageSop"]
`
	files1, ldiags1 := LoadFS(baseFS(validSkills, validAgents), ".")
	if ldiags1.HasErrors(false) {
		t.Fatalf("load v1: %v", ldiags1)
	}
	ont1, diags1 := Compile(files1)
	if diags1.HasErrors(false) {
		t.Fatalf("expected valid skillType + agentType to compile, got: %v", diags1)
	}
	if ont1.SkillTypes["incidentTriageSop"] == nil {
		t.Fatalf("expected compiled SkillType incidentTriageSop")
	}

	// Diff detects SkillModified when description changes.
	modSkills := strings.Replace(validSkills, "Standard operating procedure for triaging and resolving incidents.", "Updated SOP description.", 1)
	files2, _ := LoadFS(baseFS(modSkills, validAgents), ".")
	ont2, diags2 := Compile(files2)
	if diags2.HasErrors(false) {
		t.Fatalf("v2 compile failed: %v", diags2)
	}
	diff := Diff(ont1, ont2)
	foundSkillMod := false
	for _, ch := range diff.Changes {
		if ch.Kind == ChangeSkillType && ch.Path == "skillTypes.incidentTriageSop" {
			foundSkillMod = true
		}
	}
	if !foundSkillMod {
		t.Fatalf("expected ChangeSkillType in diff, got %+v", diff.Changes)
	}

	// Negative case 1: skillType referencing actionType with exposeToAgents=false -> SK001.
	badSkills := strings.ReplaceAll(validSkills, "resolveTicket", "internalOnlyAction")
	badFiles1, _ := LoadFS(baseFS(badSkills, validAgents), ".")
	_, badDiags1 := Compile(badFiles1)
	if !hasDiagCode(badDiags1, "SK001") {
		t.Fatalf("expected SK001 for unexposed actionType in skillType, got: %v", badDiags1)
	}

	// Negative case 2: agentType binds skill whose actionType is NOT in agentType.capabilities.actionTypes -> SK001.
	badAgents := strings.Replace(validAgents, `actionTypes: ["resolveTicket"]`, `actionTypes: []`, 1)
	badFiles2, _ := LoadFS(baseFS(validSkills, badAgents), ".")
	_, badDiags2 := Compile(badFiles2)
	if !hasDiagCode(badDiags2, "SK001") {
		t.Fatalf("expected SK001 when skillType action is outside agentType whitelist, got: %v", badDiags2)
	}
}

func TestFederatedCrossOntologyAgentCapabilities(t *testing.T) {
	supFiles, _ := LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: suppliers_core
  displayName: Suppliers Core
  exports:
    objectTypes: ["Supplier"]
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Supplier
    primaryKey: supplierId
    titleProperty: name
    properties:
      supplierId: { type: string, required: true }
      name: { type: string }
      riskScore: { type: double }
`)},
	}, ".")
	supplierOnt, sDiags := Compile(supFiles)
	if sDiags.HasErrors(false) {
		t.Fatalf("compile supplier ontology: %v", sDiags)
	}
	supplierOnt.Version = 2

	upstream := map[string]*CompiledOntology{
		"suppliers_core": supplierOnt,
	}

	mroOntYAML := `ontology:
  apiName: mro_fed
  displayName: MRO Federated
  imports:
    - alias: sup
      ontology: suppliers_core
`
	mroObjYAML := `objectTypes:
  - apiName: WorkOrder
    primaryKey: woId
    titleProperty: woId
    properties:
      woId: { type: string, required: true }
      supplierId: { type: string }
`
	mroFiles, _ := LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(mroOntYAML)},
		"objects.yaml":  &fstest.MapFile{Data: []byte(mroObjYAML)},
		"agents.yaml": &fstest.MapFile{Data: []byte(`agentTypes:
  - apiName: federatedAnalyst
    displayName: Federated Analyst
    description: Cross-ontology read-only analyst
    systemPrompt: Analyze work orders alongside supplier risk.
    capabilities:
      objectTypes: ["WorkOrder", "sup.Supplier"]
`)},
	}, ".")

	ont, diags := CompileWithOptions(mroFiles, CompileOptions{Upstream: upstream})
	if diags.HasErrors(false) {
		t.Fatalf("expected federated AgentType to compile, got: %v", diags)
	}
	if ont.AgentTypes["federatedAnalyst"] == nil {
		t.Fatalf("expected federatedAnalyst in compiled AgentTypes")
	}
	if ont.ImportedObjectTypes == nil || ont.ImportedObjectTypes["suppliers_core.Supplier"] == nil {
		t.Fatalf("expected version-pinned ImportedObjectTypes['suppliers_core.Supplier'], got %+v", ont.ImportedObjectTypes)
	}

	// Negative: federated write action must be rejected with AG002.
	badMroFiles, _ := LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(mroOntYAML)},
		"objects.yaml":  &fstest.MapFile{Data: []byte(mroObjYAML)},
		"agents.yaml": &fstest.MapFile{Data: []byte(`agentTypes:
  - apiName: federatedAnalyst
    displayName: Federated Analyst
    description: Cross-ontology read-only analyst
    systemPrompt: Analyze work orders alongside supplier risk.
    capabilities:
      objectTypes: ["WorkOrder", "sup.Supplier"]
      actionTypes: ["sup.createSupplier"]
`)},
	}, ".")
	_, badDiags := CompileWithOptions(badMroFiles, CompileOptions{Upstream: upstream})
	if !hasDiagCode(badDiags, "AG002") {
		t.Fatalf("expected AG002 rejecting cross-ontology actionType in agent capabilities, got: %v", badDiags)
	}
}
