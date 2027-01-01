package oms

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/spec"
)

func TestCrossOntologyGateBlocksBreakingKineticExportChanges(t *testing.T) {
	compile := func(files map[string]string, up map[string]*spec.CompiledOntology) *spec.CompiledOntology {
		t.Helper()
		fsys := fstest.MapFS{}
		for k, v := range files {
			fsys[k] = &fstest.MapFile{Data: []byte(v)}
		}
		loaded, ldiags := spec.LoadFS(fsys, ".")
		compiled, cdiags := spec.CompileWithOptions(loaded, spec.CompileOptions{Upstream: up})
		all := append(ldiags, cdiags...)
		if all.HasErrors(false) {
			t.Fatalf("compile failed: %s", all)
		}
		return compiled
	}

	providerMain := compile(map[string]string{
		"ontology.yaml": `ontology:
  apiName: core_erp
  exports:
    objectTypes: [Order]
    actionTypes: [escalateOrder]
    functionTypes: [calcRisk]
`,
		"objects.yaml": `objectTypes:
  - apiName: Order
    primaryKey: orderId
    titleProperty: title
    properties:
      orderId: { type: string, required: true }
      title: string
      priority: string
      amount: double
`,
		"actions.yaml": `actionTypes:
  - apiName: escalateOrder
    description: Escalate ERP order
    parameters:
      order: { type: "objectRef<Order>", required: true }
      priority: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            priority: "{{priority}}"
    ai: { exposeToAgents: true }
`,
		"functions.yaml": `functionTypes:
  - apiName: calcRisk
    description: Risk calculation
    parameters:
      order: { type: "objectRef<Order>", required: true }
    output: { type: double }
    expression: "order.amount * 0.1"
    ai: { exposeToAgents: true }
`,
	}, nil)
	providerMain.Version = 1

	consumer := compile(map[string]string{
		"ontology.yaml": `ontology:
  apiName: field_ops
  imports:
    - alias: core
      ontology: core_erp
      minVersion: 1
`,
		"objects.yaml": `objectTypes:
  - apiName: Dispatch
    primaryKey: dispatchId
    titleProperty: summary
    properties:
      dispatchId: { type: string, required: true }
      summary: string
      orderId: string
`,
		"automations.yaml": `automationTypes:
  - apiName: escalateOnCreate
    trigger:
      event:
        objectType: Dispatch
        on: CREATE
    effects:
      - id: calc
        kind: functionCall
        functionCall:
          function: core.calcRisk
          parameters:
            order: "{{object.orderId}}"
      - id: act
        kind: action
        action:
          type: core.escalateOrder
          parameters:
            order: "{{object.orderId}}"
            priority: "HIGH"
`,
	}, map[string]*spec.CompiledOntology{"core_erp": providerMain})
	consumer.Version = 1

	refs := extractReferencedAssets(consumer, consumer.Imports[0])
	if !slices.Contains(refs.ActionTypes, "escalateOrder") || !slices.Contains(refs.FunctionTypes, "calcRisk") {
		t.Fatalf("expected ReferencedExportAssets to include escalateOrder & calcRisk, got %+v", refs)
	}

	downstream := []OntologyImportRef{{
		ConsumerOntology: "field_ops",
		ConsumerVersion:  1,
		ProviderOntology: "core_erp",
		Alias:            "core",
		MinVersion:       1,
		ReferencedAssets: refs,
	}}

	// Compatible branch passes cleanly.
	if impacts := evaluateCrossOntologyImpacts(providerMain, providerMain, downstream); len(impacts) != 0 {
		t.Fatalf("expected zero impacts for compatible branch, got %+v", impacts)
	}

	// Un-exporting actionTypes + changing function output type breaks Gate #7.
	providerBroken := compile(map[string]string{
		"ontology.yaml": `ontology:
  apiName: core_erp
  exports:
    objectTypes: [Order]
    functionTypes: [calcRisk]
`,
		"objects.yaml": `objectTypes:
  - apiName: Order
    primaryKey: orderId
    titleProperty: title
    properties:
      orderId: { type: string, required: true }
      title: string
      priority: string
      amount: double
`,
		"actions.yaml": `actionTypes:
  - apiName: escalateOrder
    description: Escalate ERP order
    parameters:
      order: { type: "objectRef<Order>", required: true }
      priority: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            priority: "{{priority}}"
`,
		"functions.yaml": `functionTypes:
  - apiName: calcRisk
    description: Risk calculation
    parameters:
      order: { type: "objectRef<Order>", required: true }
    output: { type: string }
    expression: "'HIGH'"
`,
	}, nil)
	impacts := evaluateCrossOntologyImpacts(providerMain, providerBroken, downstream)
	if len(impacts) != 1 {
		t.Fatalf("expected 1 impacted consumer, got %+v", impacts)
	}
	joined := strings.Join(impacts[0].Reasons, "; ")
	if !strings.Contains(joined, "actionType \"escalateOrder\" removed from exports") || !strings.Contains(joined, "functionType \"calcRisk\" output type changed") {
		t.Fatalf("unexpected gate #7 impact reasons: %s", joined)
	}
}
