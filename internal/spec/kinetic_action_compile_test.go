package spec

import (
	"testing"
)

func TestKineticActionPreCommitConditionalRulesAndWritebackReconcile(t *testing.T) {
	baseFiles := map[string]string{
		"ontology.yaml": `ontology:
  apiName: kinetic_ops
  displayName: Kinetic Ops
  connectors:
    erp_api:
      kind: rest
      baseUrl: "https://erp.internal"
    kafka_bus:
      kind: kafka
      topic: orders.v1
`,
		"interfaces.yaml": `interfaceTypes:
  - apiName: Trackable
    properties:
      status: { type: string }
`,
		"objects.yaml": `objectTypes:
  - apiName: Order
    primaryKey: id
    titleProperty: id
    implements: [Trackable]
    properties:
      id: { type: string, required: true }
      erpOrderNo: { type: string }
      status: { type: string }
      total: { type: double }
  - apiName: OrderItem
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      orderId: { type: string, required: true }
      sku: { type: string, required: true }
  - apiName: AuditNote
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      body: { type: string, required: true }
`,
		"links.yaml": `linkTypes:
  - apiName: orderItems
    from: { objectType: Order, apiName: items, cardinality: MANY }
    to: { objectType: OrderItem, apiName: order, cardinality: ONE }
    foreignKey: { on: OrderItem, property: orderId }
`,
		"webhooks.yaml": `webhooks:
  - name: erpCreateOrder
    method: POST
    url: "https://erp.internal/orders"
    auth: { type: none }
    body:
      sku: "{{params.sku}}"
      total: "{{total}}"
  - name: erpBadParam
    method: POST
    url: "https://erp.internal/orders/{{params.nonExistent}}"
    auth: { type: none }
`,
		"actions.yaml": `actionTypes:
  - apiName: createOrderWithPreCommit
    parameters:
      orderId: { type: string, required: true }
      itemId: { type: string, required: true }
      sku: { type: string, required: true }
      total: { type: double, required: true }
      includeNote: { type: boolean, default: false }
    sideEffects:
      - webhook: erpCreateOrder
        webhookMode: PRE_COMMIT
        timeoutMs: 3000
        responseMapping:
          erpOrderNo: "$.data.orderId"
        sandboxMockResponse:
          erpOrderNo: "SIM-ERP-001"
    rules:
      - id: newOrder
        createObject:
          objectType: Order
          set:
            id: "{{orderId}}"
            erpOrderNo: "{{webhookResponse.erpOrderNo}}"
            status: "OPEN"
            total: "{{total}}"
      - id: newItem
        when: "total > 0.0"
        createObject:
          objectType: OrderItem
          set:
            id: "{{itemId}}"
            orderId: "{{rules.newOrder}}"
            sku: "{{sku}}"
      - when: "includeNote == true"
        createObject:
          objectType: AuditNote
          set:
            id: "note-{{orderId}}"
            body: "Created {{webhookResponse.erpOrderNo}}"
      - addLink:
          linkType: orderItems
          from: "{{rules.newOrder}}"
          to: "{{rules.newItem}}"
  - apiName: bulkCloseTrackables
    parameters:
      targets: { type: "objectSet<@Trackable>", required: true }
      newStatus: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{targets}}"
          set:
            status: "{{newStatus}}"
`,
		"writeback.yaml": `writebackSinks:
  - apiName: erpRestSync
    objectType: Order
    connector: erp_api
    endpoint: "/v1/orders"
    method: POST
    hmacSecretRef: "vault://erp/hmac"
    reconcile:
      endpoint: "/v1/orders/{pk}"
      method: GET
      primaryKeyField: "id"
`,
	}

	ont, diags := compileMapFS(t, baseFiles, CompileOptions{})
	if diags.HasErrors(false) {
		t.Fatalf("expected valid kinetic ontology, got errors: %s", diags)
	}
	act := ont.ActionTypes["createOrderWithPreCommit"]
	if act == nil || act.PreCommitEffect() == nil || act.PreCommitEffect().EffectiveTimeoutMs() != 3000 {
		t.Fatalf("expected compiled PRE_COMMIT effect on createOrderWithPreCommit: %+v", act)
	}
	bulk := ont.ActionTypes["bulkCloseTrackables"]
	if bulk == nil || bulk.Parameters["targets"].Type.Kind != KindObjectSet || bulk.Parameters["targets"].Type.Interface != "Trackable" {
		t.Fatalf("expected objectSet<@Trackable> param, got %+v", bulk)
	}
	sink := ont.WritebackSinks["erpRestSync"]
	if sink == nil || sink.HMACSecretRef != "vault://erp/hmac" || sink.Reconcile == nil || sink.Reconcile.Endpoint != "/v1/orders/{pk}" {
		t.Fatalf("unexpected writebackSink: %+v", sink)
	}

	// Negative cases: AT018 (bad timeout, duplicate PRE_COMMIT, bad webhook param, undeclared webhookResponse key)
	badPreCommit := cloneStringMap(baseFiles)
	badPreCommit["actions.yaml"] = `actionTypes:
  - apiName: badPre
    parameters:
      sku: { type: string, required: true }
    sideEffects:
      - webhook: erpBadParam
        webhookMode: PRE_COMMIT
        timeoutMs: 50
        responseMapping:
          erpOrderNo: "data.orderId"
      - webhook: erpCreateOrder
        webhookMode: PRE_COMMIT
        timeoutMs: 25000
    rules:
      - createObject:
          objectType: Order
          set:
            id: "{{webhookResponse.missingKey}}"
`
	_, badPreDiags := compileMapFS(t, badPreCommit, CompileOptions{})
	if !hasDiagCode(badPreDiags, "AT018") {
		t.Fatalf("expected AT018 diagnostics, got: %s", badPreDiags)
	}

	// Negative cases: AT019 (forward rule ref, duplicate rule ID, non-create rule ref, link endpoint type mismatch)
	badRules := cloneStringMap(baseFiles)
	badRules["actions.yaml"] = `actionTypes:
  - apiName: badRuleRefs
    parameters:
      o: { type: objectRef<Order>, required: true }
    rules:
      - id: dup
        createObject:
          objectType: OrderItem
          set:
            id: "i1"
            orderId: "{{rules.laterOrder}}"
            sku: "SKU-1"
      - id: laterOrder
        createObject:
          objectType: Order
          set:
            id: "o1"
      - id: dup
        modifyObject:
          object: "{{o}}"
          set:
            status: "CLOSED"
      - addLink:
          linkType: orderItems
          from: "{{rules.dup}}"
          to: "{{rules.laterOrder}}"
`
	_, badRuleDiags := compileMapFS(t, badRules, CompileOptions{})
	if !hasDiagCode(badRuleDiags, "AT019") {
		t.Fatalf("expected AT019 diagnostics, got: %s", badRuleDiags)
	}

	// Negative case: WS003 (hmacSecretRef on kafka, non-relative reconcile endpoint)
	badWS := cloneStringMap(baseFiles)
	badWS["writeback.yaml"] = `writebackSinks:
  - apiName: badKafka
    objectType: Order
    connector: kafka_bus
    hmacSecretRef: "plain://nope"
    reconcile:
      endpoint: "https://evil.example/orders"
      method: DELETE
`
	_, badWSDiags := compileMapFS(t, badWS, CompileOptions{})
	if !hasDiagCode(badWSDiags, "WS003") {
		t.Fatalf("expected WS003 diagnostics, got: %s", badWSDiags)
	}
}

func cloneStringMap(src map[string]string) map[string]string {
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}
