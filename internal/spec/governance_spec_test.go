package spec_test

import (
	"strings"
	"testing"
	"testing/fstest"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestGovernanceSpecsLineageHealthApprovalsAndLinkProps(t *testing.T) {
	filesYAML := map[string]string{
		"ontology.yaml": `ontology:
  apiName: fleet
  displayName: Fleet Ops
  connectors:
    erp:
      kind: postgres
      dsnRef: env://ERP_DSN
`,
		"objects.yaml": `objectTypes:
  - apiName: Aircraft
    displayName: Aircraft
    primaryKey: tailNumber
    titleProperty: tailNumber
    properties:
      tailNumber: { type: string, required: true }
      model: { type: string, required: true }
      openCost:
        type: decimal(12,2)
        derived:
          aggregate:
            link: workOrders
            op: sum
            property: estimatedCost
    datasource:
      connector: erp
      table: aircraft
    healthChecks:
      freshness:
        maxSyncLagMinutes: 60
        severity: CRITICAL
      completeness:
        - property: model
          maxNullRatio: 0.05
      uniqueness:
        - property: tailNumber
  - apiName: Part
    displayName: Part
    primaryKey: partNumber
    titleProperty: partNumber
    properties:
      partNumber: { type: string, required: true }
      name: { type: string, required: true }
  - apiName: WorkOrder
    displayName: Work Order
    primaryKey: woId
    titleProperty: summary
    properties:
      woId: { type: string, required: true }
      summary: { type: string, required: true }
      tailNumber: { type: string, required: true }
      estimatedCost: { type: "decimal(12,2)", required: true }
      reason: { type: string }
    datasource:
      connector: erp
      table: work_orders
    healthChecks:
      referentialIntegrity:
        - linkType: workOrderAircraft
          severity: CRITICAL
`,
		"links.yaml": `linkTypes:
  - apiName: workOrderAircraft
    from: { objectType: WorkOrder, apiName: aircraft, cardinality: ONE }
    to: { objectType: Aircraft, apiName: workOrders, cardinality: MANY }
    foreignKey: { on: WorkOrder, property: tailNumber }
  - apiName: aircraftParts
    from: { objectType: Aircraft, apiName: parts, cardinality: MANY }
    to: { objectType: Part, apiName: aircraft, cardinality: MANY }
    joinTable:
      connector: erp
      table: aircraft_parts
      fromColumn: tail_number
      toColumn: part_number
    properties:
      quantity: { type: integer, required: true }
      installedAt: { type: timestamp }
      unitCost: { type: "decimal(10,2)", sensitivity: CONFIDENTIAL, markings: ["COMPARTMENT:FINANCE"] }
`,
		"actions.yaml": `actionTypes:
  - apiName: approveHighCostWorkOrder
    displayName: Approve High Cost Work Order
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
      cost:
        type: decimal
        required: true
      justification:
        type: string
        visibleWhen: "cost > 10000.0"
      aircraftTail:
        type: string
        optionsFrom:
          objectType: Aircraft
          valueField: tailNumber
          labelField: model
    approval:
      when: "cost > 50000.0"
      stages:
        - name: manager_review
          displayName: Manager Review
          mode: ANY
          requiredApprovals: 1
          approverGroups: ["approvers"]
          timeoutMinutes: 60
          onTimeout: ESCALATE
          escalateToGroups: ["sys_admin"]
        - name: finance_signoff
          displayName: Finance Signoff
          mode: ALL
          requiredApprovals: 2
          approverGroups: ["finance_committee"]
    rules:
      - modifyObject:
          object: "{{wo}}"
          set:
            estimatedCost: "{{cost}}"
            reason: "{{justification}}"
  - apiName: installPart
    displayName: Install Part
    parameters:
      ac: { type: objectRef<Aircraft>, required: true }
      part: { type: objectRef<Part>, required: true }
      qty: { type: integer, required: true }
    rules:
      - addLink:
          linkType: aircraftParts
          from: "{{ac}}"
          to: "{{part}}"
          set:
            quantity: "{{qty}}"
      - updateLink:
          linkType: aircraftParts
          from: "{{ac}}"
          to: "{{part}}"
          set:
            quantity: "{{qty}}"
`,
	}

	fsys := fstest.MapFS{}
	for name, body := range filesYAML {
		fsys[name] = &fstest.MapFile{Data: []byte(body)}
	}
	parsed, loadDiags := spec.LoadFS(fsys, ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("load diags: %+v", loadDiags)
	}
	v, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sDiags := v.Check(parsed); sDiags.HasErrors(false) {
		t.Fatalf("schema errors: %+v", sDiags)
	}

	ont, diags := spec.Compile(parsed)
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %+v", diags)
	}

	// Verify HealthChecks
	woOT := ont.ObjectTypes["WorkOrder"]
	if woOT.HealthChecks == nil || len(woOT.HealthChecks.ReferentialIntegrity) != 1 || woOT.HealthChecks.ReferentialIntegrity[0].Property != "tailNumber" {
		t.Fatalf("WorkOrder healthChecks = %+v", woOT.HealthChecks)
	}

	// Verify LinkType edge properties
	lt := ont.LinkTypes["aircraftParts"]
	if len(lt.Properties) != 3 || lt.Properties["unitCost"].Sensitivity != spec.SensConfidential || len(lt.Properties["unitCost"].Markings) != 1 {
		t.Fatalf("aircraftParts edge props = %+v", lt.Properties)
	}

	// Verify ActionType approval + param UI rules + updateLink
	act := ont.ActionTypes["approveHighCostWorkOrder"]
	if act.Approval == nil || len(act.Approval.Stages) != 2 || act.Approval.Stages[0].OnTimeout != "ESCALATE" {
		t.Fatalf("approval = %+v", act.Approval)
	}
	if act.Parameters["justification"].VisibleWhen != "cost > 10000.0" {
		t.Fatalf("visibleWhen = %q", act.Parameters["justification"].VisibleWhen)
	}
	if act.Parameters["aircraftTail"].OptionsFrom == nil || act.Parameters["aircraftTail"].OptionsFrom.ObjectType != "Aircraft" {
		t.Fatalf("optionsFrom = %+v", act.Parameters["aircraftTail"].OptionsFrom)
	}

	// Verify static Lineage DAG & downstream blast radius
	if ont.Lineage == nil || len(ont.Lineage.Nodes) == 0 || len(ont.Lineage.Edges) == 0 {
		t.Fatalf("lineage graph empty: %+v", ont.Lineage)
	}
	sub := ont.Lineage.Subgraph("prop:WorkOrder.estimatedCost", "downstream", 4)
	foundDerived := false
	foundAction := false
	for _, n := range sub.Nodes {
		if n.ID == "prop:Aircraft.openCost" {
			foundDerived = true
		}
		if n.ID == "action:approveHighCostWorkOrder" {
			foundAction = true
		}
	}
	if !foundDerived || !foundAction {
		t.Fatalf("downstream lineage from WorkOrder.estimatedCost missing derived (%v) or action (%v): %+v", foundDerived, foundAction, sub.Nodes)
	}

	// Simulate dropping WorkOrder.estimatedCost and verify blast radius impact report
	modified := *ont
	modOT := *woOT
	modProps := make(map[string]*spec.Property, len(woOT.Properties))
	for k, v := range woOT.Properties {
		if k != "estimatedCost" {
			modProps[k] = v
		}
	}
	modOT.Properties = modProps
	modOTs := make(map[string]*spec.ObjectType, len(ont.ObjectTypes))
	for k, v := range ont.ObjectTypes {
		modOTs[k] = v
	}
	modOTs["WorkOrder"] = &modOT
	modified.ObjectTypes = modOTs

	impact := spec.AnalyzeImpact(ont, &modified)
	if impact.BreakingCount == 0 || (impact.RiskLevel != "HIGH" && impact.RiskLevel != "CRITICAL") {
		t.Fatalf("unexpected impact report: %+v", impact)
	}
	if !strings.Contains(strings.Join(impact.ImpactedByKind["PROPERTY"], ","), "Aircraft.openCost") {
		t.Fatalf("expected Aircraft.openCost in impacted properties, got %+v", impact.ImpactedByKind)
	}
}
