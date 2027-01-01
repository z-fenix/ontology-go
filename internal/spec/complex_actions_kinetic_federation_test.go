package spec_test

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/spec"
)

func compileYAMLFiles(t *testing.T, files map[string]string, opts spec.CompileOptions) (*spec.CompiledOntology, spec.Diagnostics) {
	t.Helper()
	fsys := fstest.MapFS{}
	for name, body := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(body)}
	}
	parsed, ldiags := spec.LoadFS(fsys, ".")
	compiled, cdiags := spec.CompileWithOptions(parsed, opts)
	return compiled, append(ldiags, cdiags...)
}

func TestComplexAndSpatialActionParamsCompile(t *testing.T) {
	baseFiles := map[string]string{
		"ontology.yaml": `ontology:
  apiName: field_ops
  displayName: Field Ops
`,
		"objects.yaml": `objectTypes:
  - apiName: InspectionSite
    primaryKey: siteId
    titleProperty: name
    properties:
      siteId: { type: string, required: true }
      name: string
      coords: geopoint
      boundary: geoshape
      tags: array<string>
      address:
        type: struct
        fields:
          city: { type: string, required: true }
          zip: { type: string }
          geo:
            type: struct
            fields:
              zone: string
      checkpoints:
        type: array<struct>
        fields:
          label: { type: string, required: true }
          point: geopoint
      cityName: string
      latitude: double
`,
		"actions.yaml": `actionTypes:
  - apiName: registerSite
    parameters:
      siteId: { type: string, required: true }
      name: { type: string, required: true }
      coords:
        type: geopoint
        required: true
        default: { lat: 31.23, lon: 121.47 }
      boundary:
        type: geoshape
        default:
          type: Polygon
          coordinates: [[[121.4, 31.2], [121.5, 31.2], [121.5, 31.3], [121.4, 31.2]]]
      tags:
        type: array<string>
        default: ["primary", "verified"]
      address:
        type: struct
        required: true
        fields:
          city: { type: string, required: true }
          zip: { type: string }
          geo:
            type: struct
            fields:
              zone: string
        default: { city: "Shanghai", geo: { zone: "East" } }
      checkpoints:
        type: array<struct>
        fields:
          label: { type: string, required: true }
          point: geopoint
    submissionCriteria:
      - expr: "coords.lat >= -90.0 && coords.lat <= 90.0 && size(tags) <= 20"
        message: "invalid coordinates or tag count"
    rules:
      - createObject:
          objectType: InspectionSite
          set:
            siteId: "{{siteId}}"
            name: "{{name}}"
            coords: "{{coords}}"
            boundary: "{{boundary}}"
            tags: "{{tags}}"
            address: "{{address}}"
            checkpoints: "{{checkpoints}}"
            cityName: "{{address.city}}"
            latitude: "{{coords.lat}}"
`,
	}

	compiled, diags := compileYAMLFiles(t, baseFiles, spec.CompileOptions{})
	if diags.HasErrors(false) {
		t.Fatalf("expected valid complex/spatial action params to compile, got: %s", diags)
	}
	at := compiled.ActionTypes["registerSite"]
	if at == nil {
		t.Fatal("missing registerSite action")
	}
	if got := at.Parameters["checkpoints"].Type.String(); got != "array<struct>" {
		t.Fatalf("expected array<struct>, got %q", got)
	}
	if _, ok := spec.LookupStructField(at.Parameters["address"].Fields, []string{"geo", "zone"}); !ok {
		t.Fatal("expected nested struct field address.geo.zone to compile")
	}

	// Negative 1: unknown struct subfield -> AT022
	badSubfield := map[string]string{
		"ontology.yaml": baseFiles["ontology.yaml"],
		"objects.yaml":  baseFiles["objects.yaml"],
		"actions.yaml": strings.ReplaceAll(baseFiles["actions.yaml"],
			`cityName: "{{address.city}}"`,
			`cityName: "{{address.nonexistent}}"`),
	}
	_, diags = compileYAMLFiles(t, badSubfield, spec.CompileOptions{})
	if !hasDiagCode(diags, "AT022") {
		t.Fatalf("expected AT022 for unknown struct subfield, got: %s", diags)
	}

	// Negative 2: mismatched bare complex assignment (struct param -> string prop) -> AT022
	badAssign := map[string]string{
		"ontology.yaml": baseFiles["ontology.yaml"],
		"objects.yaml":  baseFiles["objects.yaml"],
		"actions.yaml": strings.ReplaceAll(baseFiles["actions.yaml"],
			`cityName: "{{address.city}}"`,
			`cityName: "{{address}}"`),
	}
	_, diags = compileYAMLFiles(t, badAssign, spec.CompileOptions{})
	if !hasDiagCode(diags, "AT022") {
		t.Fatalf("expected AT022 for struct->string assignment, got: %s", diags)
	}

	// Negative 3: fields on non-struct param -> AT022
	badFields := map[string]string{
		"ontology.yaml": baseFiles["ontology.yaml"],
		"objects.yaml":  baseFiles["objects.yaml"],
		"actions.yaml": `actionTypes:
  - apiName: badParamFields
    parameters:
      note:
        type: string
        fields:
          x: string
    rules:
      - createObject:
          objectType: InspectionSite
          set:
            siteId: "S-1"
            name: "{{note}}"
`,
	}
	_, diags = compileYAMLFiles(t, badFields, spec.CompileOptions{})
	if !hasDiagCode(diags, "AT022") {
		t.Fatalf("expected AT022 for fields on string param, got: %s", diags)
	}

	// Negative 4: vector param disallowed -> AT002
	badVector := map[string]string{
		"ontology.yaml": baseFiles["ontology.yaml"],
		"objects.yaml":  baseFiles["objects.yaml"],
		"actions.yaml": `actionTypes:
  - apiName: badVec
    parameters:
      emb: { type: "vector(8)" }
    rules:
      - createObject:
          objectType: InspectionSite
          set:
            siteId: "S-1"
            name: "n"
`,
	}
	_, diags = compileYAMLFiles(t, badVector, spec.CompileOptions{})
	if !hasDiagCode(diags, "AT002") {
		t.Fatalf("expected AT002 for vector action param, got: %s", diags)
	}
}

func TestKineticFederationExportsAndImportsCompile(t *testing.T) {
	providerFiles := map[string]string{
		"ontology.yaml": `ontology:
  apiName: core_erp
  exports:
    objectTypes: [Order]
    actionTypes: [escalateOrder]
    functionTypes: [calcOrderRisk]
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
		"functions.yaml": `functionTypes:
  - apiName: calcOrderRisk
    description: Compute risk score for an order
    parameters:
      order: { type: "objectRef<Order>", required: true }
    output: { type: double }
    expression: "order.amount * 0.1"
    ai: { exposeToAgents: true }
  - apiName: internalCalc
    parameters:
      amount: { type: double }
    output: { type: double }
    expression: "amount * 2.0"
`,
		"actions.yaml": `actionTypes:
  - apiName: escalateOrder
    description: Escalate an ERP order
    parameters:
      order: { type: "objectRef<Order>", required: true }
      priority: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            priority: "{{priority}}"
    ai: { exposeToAgents: true }
  - apiName: internalClose
    parameters:
      order: { type: "objectRef<Order>", required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            priority: "CLOSED"
`,
	}
	provider, pDiags := compileYAMLFiles(t, providerFiles, spec.CompileOptions{})
	if pDiags.HasErrors(false) {
		t.Fatalf("provider compile failed: %s", pDiags)
	}
	provider.Version = 2

	// Self-contained check: exporting an action referencing an UNEXPORTED objectType must fail with FD004.
	badProviderFiles := map[string]string{
		"ontology.yaml": `ontology:
  apiName: core_erp
  exports:
    actionTypes: [escalateOrder]
`,
		"objects.yaml":   providerFiles["objects.yaml"],
		"functions.yaml": providerFiles["functions.yaml"],
		"actions.yaml":   providerFiles["actions.yaml"],
	}
	_, badPDiags := compileYAMLFiles(t, badProviderFiles, spec.CompileOptions{})
	if !hasDiagCode(badPDiags, "FD004") {
		t.Fatalf("expected FD004 when exporting action referencing unexported objectType, got: %s", badPDiags)
	}

	// Consumer imports core_erp and binds core.escalateOrder + core.calcOrderRisk across skills, agents, automations, views.
	consumerFiles := map[string]string{
		"ontology.yaml": `ontology:
  apiName: field_service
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
      priority: string
`,
		"skills.yaml": `skillTypes:
  - apiName: escalateDispatchOrder
    description: Escalate linked ERP order
    actionTypes: [core.escalateOrder]
    functionTypes: [core.calcOrderRisk]
    steps:
      - id: s1
        instruction: Evaluate risk and escalate
        functionType: core.calcOrderRisk
      - id: s2
        instruction: Execute escalation
        actionType: core.escalateOrder
`,
		"agents.yaml": `agentTypes:
  - apiName: opsCopilot
    systemPrompt: Help triage dispatch orders.
    capabilities:
      objectTypes: [Dispatch, core.Order]
      actionTypes: [core.escalateOrder]
      functionTypes: [core.calcOrderRisk]
      skills: [escalateDispatchOrder]
`,
		"automations.yaml": `automationTypes:
  - apiName: autoEscalate
    trigger:
      event:
        objectType: Dispatch
        on: CREATE
    effects:
      - id: calc
        kind: functionCall
        functionCall:
          function: core.calcOrderRisk
          parameters:
            order: "{{object.orderId}}"
      - id: esc
        kind: action
        action:
          type: core.escalateOrder
          parameters:
            order: "{{object.orderId}}"
            priority: "HIGH"
`,
	}
	consumer, cDiags := compileYAMLFiles(t, consumerFiles, spec.CompileOptions{
		Upstream: map[string]*spec.CompiledOntology{"core_erp": provider},
	})
	if cDiags.HasErrors(false) {
		t.Fatalf("consumer compile failed: %s", cDiags)
	}
	fedAct := consumer.ActionTypes["core.escalateOrder"]
	if fedAct == nil || !fedAct.IsFederated() || fedAct.SourceOntology != "core_erp" || fedAct.RemoteAPIName != "escalateOrder" {
		t.Fatalf("unexpected federated action metadata: %+v", fedAct)
	}
	fedFn := consumer.FunctionTypes["core.calcOrderRisk"]
	if fedFn == nil || !fedFn.IsFederated() || fedFn.SourceOntology != "core_erp" || fedFn.RemoteAPIName != "calcOrderRisk" {
		t.Fatalf("unexpected federated function metadata: %+v", fedFn)
	}

	// Referencing unexported core.internalClose in automation must fail with FD004.
	unexpAuto := map[string]string{
		"ontology.yaml": consumerFiles["ontology.yaml"],
		"objects.yaml":  consumerFiles["objects.yaml"],
		"automations.yaml": `automationTypes:
  - apiName: badAuto
    trigger:
      event:
        objectType: Dispatch
        on: CREATE
    action:
      type: core.internalClose
      parameters:
        order: "{{object.orderId}}"
`,
	}
	_, uDiags := compileYAMLFiles(t, unexpAuto, spec.CompileOptions{
		Upstream: map[string]*spec.CompiledOntology{"core_erp": provider},
	})
	if !hasDiagCode(uDiags, "FD004") {
		t.Fatalf("expected FD004 for unexported federated action in automation, got: %s", uDiags)
	}
}

func TestExtendedDerivedExprCompile(t *testing.T) {
	files := map[string]string{
		"ontology.yaml": `ontology:
  apiName: slas
`,
		"objects.yaml": `objectTypes:
  - apiName: Ticket
    primaryKey: ticketId
    titleProperty: title
    properties:
      ticketId: { type: string, required: true }
      title: string
      severity: string
      cost: double
      budget: double
      delta: double
      createdAt: timestamp
      dueAt: timestamp
      slaBand:
        type: string
        derived:
          expr:
            op: case
            cases:
              - when: { property: severity, op: in, values: ["P0", "P1"] }
                then: { literal: "URGENT" }
              - when: { property: cost, op: gt, value: 1000.0 }
                then: { literal: "HIGH_VALUE" }
            else: { literal: "STANDARD" }
      ageHours:
        type: double
        derived:
          expr:
            op: dateDiff
            unit: hour
            args: [{ property: dueAt }, { property: createdAt }]
      graceDueAt:
        type: timestamp
        derived:
          expr:
            op: dateAdd
            unit: day
            args: [{ property: dueAt }, { literal: 2 }]
      absDelta:
        type: double
        derived:
          expr:
            op: abs
            args: [{ property: delta }]
      roundedCost:
        type: double
        derived:
          expr:
            op: round
            args: [{ property: cost }, { literal: 2 }]
      minSpend:
        type: double
        derived:
          expr:
            op: least
            args: [{ property: cost }, { property: budget }]
      maxSpend:
        type: double
        derived:
          expr:
            op: greatest
            args: [{ property: cost }, { property: budget }]
      nonZeroCost:
        type: double
        derived:
          expr:
            op: nullif
            args: [{ property: cost }, { literal: 0.0 }]
`,
	}
	compiled, diags := compileYAMLFiles(t, files, spec.CompileOptions{})
	if diags.HasErrors(false) {
		t.Fatalf("expected extended derived expressions to compile, got: %s", diags)
	}
	slaBand := compiled.ObjectTypes["Ticket"].Properties["slaBand"]
	refs := slaBand.Derived.Expr.ReferencedProperties()
	if !slices.Contains(refs, "severity") || !slices.Contains(refs, "cost") {
		t.Fatalf("expected ReferencedProperties to contain severity and cost, got %v", refs)
	}

	// Invalid case without branches -> OT019
	badFiles := map[string]string{
		"ontology.yaml": files["ontology.yaml"],
		"objects.yaml": `objectTypes:
  - apiName: Ticket
    primaryKey: ticketId
    titleProperty: title
    properties:
      ticketId: { type: string, required: true }
      title: string
      badCase:
        type: string
        derived:
          expr:
            op: case
`,
	}
	_, badDiags := compileYAMLFiles(t, badFiles, spec.CompileOptions{})
	if !hasDiagCode(badDiags, "OT019") {
		t.Fatalf("expected OT019 for empty case expression, got: %s", badDiags)
	}
}
