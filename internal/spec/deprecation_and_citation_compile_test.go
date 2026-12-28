package spec

import (
	"testing"
	"testing/fstest"
)

func TestDeprecationSunsetAllSixAssetKindsAndCitationPoliciesCompileValid(t *testing.T) {
	fs := fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: gov_demo\n  displayName: Governance Demo\n")},
		"interfaces.yaml": {Data: []byte(`interfaceTypes:
  - apiName: TrackableV2
    displayName: Trackable V2
    status: ACTIVE
    properties:
      id: { type: string, required: true }
  - apiName: TrackableLegacy
    displayName: Trackable Legacy
    status: DEPRECATED
    deprecatedReason: "Migrate to TrackableV2"
    replacedBy: TrackableV2
    sunsetAt: "2027-06-01T00:00:00Z"
    properties:
      id: { type: string, required: true }
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: OrderV2
    displayName: Order V2
    primaryKey: orderId
    titleProperty: orderId
    implements: [TrackableV2]
    properties:
      id: { type: string, required: true }
      orderId: { type: string, required: true }
      customerCode: { type: string }
      legacyRef:
        type: string
        status: DEPRECATED
        deprecatedReason: "Use customerCode"
        replacedBy: customerCode
        sunsetAt: "2027-06-01T00:00:00Z"
  - apiName: LegacyOrder
    displayName: Legacy Order
    status: DEPRECATED
    deprecatedReason: "Replaced by OrderV2"
    replacedBy: OrderV2
    sunsetAt: "2027-05-01T00:00:00Z"
    primaryKey: orderId
    titleProperty: orderId
    properties:
      orderId: { type: string, required: true }
      parentOrderId: { type: string }
`)},
		"links.yaml": {Data: []byte(`linkTypes:
  - apiName: orderParentV2
    from: { objectType: LegacyOrder, apiName: parentV2, cardinality: ONE }
    to: { objectType: OrderV2, apiName: legacyChildrenV2, cardinality: MANY }
    foreignKey: { on: LegacyOrder, property: parentOrderId }
  - apiName: orderParentLegacy
    status: DEPRECATED
    deprecatedReason: "Use orderParentV2"
    replacedBy: orderParentV2
    sunsetAt: "2027-06-15T00:00:00Z"
    from: { objectType: LegacyOrder, apiName: parentLegacy, cardinality: ONE }
    to: { objectType: OrderV2, apiName: legacyChildren, cardinality: MANY }
    foreignKey: { on: LegacyOrder, property: parentOrderId }
`)},
		"actions.yaml": {Data: []byte(`actionTypes:
  - apiName: updateCustomerCode
    parameters:
      order: { type: objectRef<OrderV2>, required: true }
      code: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            customerCode: "{{code}}"
  - apiName: updateLegacyRef
    status: DEPRECATED
    deprecatedReason: "Use updateCustomerCode"
    replacedBy: updateCustomerCode
    sunsetAt: "2027-06-01T00:00:00Z"
    parameters:
      order: { type: objectRef<OrderV2>, required: true }
      ref: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            legacyRef: "{{ref}}"
`)},
		"functions.yaml": {Data: []byte(`functionTypes:
  - apiName: summarizeOrderV2
    kind: llm
    parameters:
      order: { type: objectRef<OrderV2>, required: true }
    output: string
    llm:
      citationPolicy: BLOCK_ON_UNVERIFIED
      prompt:
        template: "Summarize {{order.orderId}}"
  - apiName: summarizeOrderLegacy
    kind: llm
    status: DEPRECATED
    deprecatedReason: "Use summarizeOrderV2"
    replacedBy: summarizeOrderV2
    sunsetAt: "2027-06-01T00:00:00Z"
    parameters:
      order: { type: objectRef<OrderV2>, required: true }
    output: string
    llm:
      citationPolicy: STRIP_UNVERIFIED
      prompt:
        template: "Legacy summary {{order.orderId}}"
`)},
		"agents.yaml": {Data: []byte(`agentTypes:
  - apiName: orderAnalyst
    systemPrompt: "Answer only with verified citations."
    guardrails:
      citationPolicy: BLOCK_ON_UNVERIFIED
`)},
	}

	files, ld := LoadFS(fs, "test")
	if ld.HasErrors(false) {
		t.Fatalf("load errors: %v", ld)
	}
	ont, cd := Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile errors: %v", cd)
	}
	if ont.ObjectTypes["LegacyOrder"].SunsetAt != "2027-05-01T00:00:00Z" {
		t.Fatalf("expected LegacyOrder sunsetAt, got %+v", ont.ObjectTypes["LegacyOrder"])
	}
	if ont.InterfaceTypes["TrackableLegacy"].Status != StatusDeprecated || ont.InterfaceTypes["TrackableLegacy"].ReplacedBy != "TrackableV2" {
		t.Fatalf("unexpected InterfaceType deprecation: %+v", ont.InterfaceTypes["TrackableLegacy"])
	}
	if ont.LinkTypes["orderParentLegacy"].Status != StatusDeprecated || ont.LinkTypes["orderParentLegacy"].SunsetAt == "" {
		t.Fatalf("unexpected LinkType deprecation: %+v", ont.LinkTypes["orderParentLegacy"])
	}
	if ont.ActionTypes["updateLegacyRef"].Status != StatusDeprecated || ont.ActionTypes["updateLegacyRef"].ReplacedBy != "updateCustomerCode" {
		t.Fatalf("unexpected ActionType deprecation: %+v", ont.ActionTypes["updateLegacyRef"])
	}
	if ont.FunctionTypes["summarizeOrderLegacy"].Status != StatusDeprecated || ont.FunctionTypes["summarizeOrderV2"].LLM.CitationPolicy != CitationPolicyBlockOnUnverified {
		t.Fatalf("unexpected FunctionType lifecycle/citationPolicy: %+v", ont.FunctionTypes)
	}
	if ont.AgentTypes["orderAnalyst"].Guardrails.CitationPolicy != CitationPolicyBlockOnUnverified {
		t.Fatalf("unexpected AgentType citationPolicy: %+v", ont.AgentTypes["orderAnalyst"].Guardrails)
	}
}

func TestDeprecationDP001AndCitationPolicyAG006FT009Errors(t *testing.T) {
	fs := fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: bad_gov\n")},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: ActiveWithSunset
    status: ACTIVE
    sunsetAt: "2027-01-01T00:00:00Z"
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      badDate:
        type: string
        status: DEPRECATED
        sunsetAt: "not-a-timestamp"
        replacedBy: missingProp
      selfRef:
        type: string
        status: DEPRECATED
        replacedBy: selfRef
      chainA:
        type: string
        status: DEPRECATED
        replacedBy: chainB
      chainB:
        type: string
        status: DEPRECATED
`)},
		"functions.yaml": {Data: []byte(`functionTypes:
  - apiName: badCiteFn
    kind: llm
    status: INVALID_LIFE
    output: string
    llm:
      citationPolicy: UNKNOWN_MODE
      prompt:
        template: "hello"
`)},
		"agents.yaml": {Data: []byte(`agentTypes:
  - apiName: badCiteAgent
    systemPrompt: "hello"
    guardrails:
      citationPolicy: STRICT_INVALID
`)},
	}

	files, _ := LoadFS(fs, "test")
	_, diags := Compile(files)
	counts := map[string]int{}
	for _, d := range diags {
		if d.Severity == SevError {
			counts[d.Code]++
		}
	}
	if counts["DP001"] < 5 {
		t.Errorf("expected >= 5 DP001 diagnostics, got %d: %v", counts["DP001"], diags)
	}
	if counts["AG006"] != 1 {
		t.Errorf("expected 1 AG006 diagnostic, got %d: %v", counts["AG006"], diags)
	}
	if counts["FT009"] != 1 {
		t.Errorf("expected 1 FT009 diagnostic, got %d: %v", counts["FT009"], diags)
	}
}
