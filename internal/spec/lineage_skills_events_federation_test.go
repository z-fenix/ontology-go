package spec

import (
	"testing"
	"testing/fstest"
)

func TestBuildLineageIncludesSkillTypesEventSubscriptionsAndFederation(t *testing.T) {
	providerFiles, pld := LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: enterprise_core
  displayName: Enterprise Core
  exports:
    objectTypes: [CostCenter]
    interfaceTypes: [TrackableAsset]
`)},
		"iface.yaml": {Data: []byte(`
interfaceType:
  apiName: TrackableAsset
  displayName: Trackable Asset
  properties:
    assetCode: { type: string, required: true }
`)},
		"cost_center.yaml": {Data: []byte(`
objectType:
  apiName: CostCenter
  displayName: Cost Center
  primaryKey: centerId
  titleProperty: name
  properties:
    centerId: { type: string, required: true }
    name: { type: string, required: true }
`)},
	}, "provider")
	if pld.HasErrors(false) {
		t.Fatalf("provider load: %v", pld)
	}
	providerOnt, pcd := Compile(providerFiles)
	if pcd.HasErrors(false) {
		t.Fatalf("provider compile: %v", pcd)
	}
	providerOnt.Version = 1

	consumerFiles, cld := LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: ops_domain
  displayName: Operations Domain
  imports:
    - alias: core
      ontology: enterprise_core
      minVersion: 1
  connectors:
    kafka_events:
      kind: kafka
      brokers: ["kafka.internal:9092"]
`)},
		"warehouse.yaml": {Data: []byte(`
objectType:
  apiName: Warehouse
  displayName: Warehouse
  primaryKey: warehouseId
  titleProperty: warehouseId
  implements: [core.TrackableAsset]
  properties:
    warehouseId: { type: string, required: true }
    assetCode: { type: string, required: true }
    status: { type: string, required: true }
    costCenterId: { type: string, required: true }
    costCenterName:
      type: string
      derived:
        select:
          link: costCenter
          property: name
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: warehouseCostCenter
    targetOntology: enterprise_core
    from: { objectType: Warehouse, apiName: costCenter, cardinality: ONE }
    to: { objectType: CostCenter, apiName: warehouses, cardinality: MANY }
    foreignKey: { on: Warehouse, property: costCenterId }
`)},
		"webhooks.yaml": {Data: []byte(`
webhooks:
  - name: opsAlertHook
    url: https://alerts.internal.example/events
    method: POST
`)},
		"fn.yaml": {Data: []byte(`
functionType:
  apiName: scoreWarehouseRisk
  displayName: Score Warehouse Risk
  description: Compute risk score for a warehouse
  expression: "1"
  output: { type: integer }
  ai: { exposeToAgents: true }
`)},
		"action.yaml": {Data: []byte(`
actionType:
  apiName: flagWarehouse
  displayName: Flag Warehouse
  description: Flag warehouse status for inspection
  ai: { exposeToAgents: true }
  parameters:
    warehouse: { type: objectRef<Warehouse>, required: true }
  rules:
    - modifyObject:
        object: "{{warehouse}}"
        set:
          status: "FLAGGED"
`)},
		"skill.yaml": {Data: []byte(`
skillType:
  apiName: warehouseTriageSop
  displayName: Warehouse Triage SOP
  description: Standard triage steps for warehouse alerts
  actionTypes: [flagWarehouse]
  functionTypes: [scoreWarehouseRisk]
  steps:
    - id: score
      title: Score risk
      instruction: Compute risk score first.
      functionType: scoreWarehouseRisk
    - id: flag
      title: Flag warehouse
      instruction: Apply flag action when needed.
      actionType: flagWarehouse
`)},
		"agent.yaml": {Data: []byte(`
agentType:
  apiName: opsAssistant
  displayName: Ops Assistant
  systemPrompt: Assist operations teams.
  capabilities:
    objectTypes: [Warehouse]
    actionTypes: [flagWarehouse]
    functionTypes: [scoreWarehouseRisk]
    skills: [warehouseTriageSop]
`)},
		"eventsub_webhook.yaml": {Data: []byte(`
eventSubscription:
  apiName: warehouseWebhookStream
  displayName: Warehouse Webhook Stream
  objectType: Warehouse
  principalId: svc-events
  events: [ADDED, MODIFIED]
  filter:
    eq: { field: status, value: FLAGGED }
  target:
    webhook: opsAlertHook
`)},
		"eventsub_kafka.yaml": {Data: []byte(`
eventSubscription:
  apiName: warehouseKafkaStream
  displayName: Warehouse Kafka Stream
  objectType: Warehouse
  principalId: svc-events
  events: [MODIFIED]
  envelope: cloudevents_1_0
  target:
    kafka:
      connector: kafka_events
      topic: ops.warehouse.events
      keyField: warehouseId
`)},
	}, "consumer")
	if cld.HasErrors(false) {
		t.Fatalf("consumer load: %v", cld)
	}
	consumerOnt, ccd := CompileWithOptions(consumerFiles, CompileOptions{
		Upstream: map[string]*CompiledOntology{"enterprise_core": providerOnt},
	})
	if ccd.HasErrors(false) {
		t.Fatalf("consumer compile: %v", ccd)
	}
	g := consumerOnt.Lineage
	if g == nil {
		t.Fatalf("expected compiled lineage graph")
	}

	nodeByID := map[string]LineageNode{}
	for _, n := range g.Nodes {
		nodeByID[n.ID] = n
	}
	for _, e := range g.Edges {
		if _, ok := nodeByID[e.From]; !ok {
			t.Fatalf("dangling lineage edge source %+v", e)
		}
		if _, ok := nodeByID[e.To]; !ok {
			t.Fatalf("dangling lineage edge target %+v", e)
		}
	}

	for _, wantNode := range []struct {
		id    string
		kind  LineageNodeKind
		layer int
	}{
		{"skill:warehouseTriageSop", LineageNodeSkillType, 7},
		{"eventsub:warehouseWebhookStream", LineageNodeEventSubscription, 5},
		{"eventsub:warehouseKafkaStream", LineageNodeEventSubscription, 5},
		{"iface:enterprise_core.TrackableAsset", LineageNodeInterfaceType, 4},
		{"prop:enterprise_core.CostCenter.name", LineageNodeProperty, 4},
	} {
		n, ok := nodeByID[wantNode.id]
		if !ok {
			t.Fatalf("missing lineage node %q", wantNode.id)
		}
		if n.Kind != wantNode.kind || n.Layer != wantNode.layer {
			t.Fatalf("node %q = kind:%s layer:%d, want kind:%s layer:%d", wantNode.id, n.Kind, n.Layer, wantNode.kind, wantNode.layer)
		}
	}

	hasEdge := func(from, to, rel string) bool {
		for _, e := range g.Edges {
			if e.From == from && e.To == to && e.Relation == rel {
				return true
			}
		}
		return false
	}
	for _, wantEdge := range [][3]string{
		{"action:flagWarehouse", "skill:warehouseTriageSop", "SKILL_USES_ACTION"},
		{"fn:scoreWarehouseRisk", "skill:warehouseTriageSop", "SKILL_USES_FUNCTION"},
		{"skill:warehouseTriageSop", "agent:opsAssistant", "AGENT_USES_SKILL"},
		{"ot:Warehouse", "eventsub:warehouseWebhookStream", "FEEDS_EVENT_SUBSCRIPTION"},
		{"prop:Warehouse.status", "eventsub:warehouseWebhookStream", "FILTERS_EVENT_SUBSCRIPTION"},
		{"eventsub:warehouseWebhookStream", "webhook:opsAlertHook", "DELIVERS_EVENT_WEBHOOK"},
		{"prop:Warehouse.warehouseId", "eventsub:warehouseKafkaStream", "EVENT_PARTITION_KEY"},
		{"eventsub:warehouseKafkaStream", "conn:kafka_events", "STREAMS_EVENT_TO_KAFKA"},
		{"iface:enterprise_core.TrackableAsset", "ot:Warehouse", "FEDERATED_INTERFACE_CONTRACT"},
		{"prop:enterprise_core.CostCenter.name", "prop:Warehouse.costCenterName", "CROSS_ONTOLOGY_DERIVES"},
	} {
		if !hasEdge(wantEdge[0], wantEdge[1], wantEdge[2]) {
			t.Errorf("missing expected lineage edge %s -[%s]-> %s", wantEdge[0], wantEdge[2], wantEdge[1])
		}
	}

	rep := AnalyzeImpactOnGraph(consumerOnt, consumerOnt, g, "prop:Warehouse.status", "property")
	impactedIDs := map[string]bool{}
	for _, item := range rep.Impacted {
		impactedIDs[item.Node.ID] = true
	}
	if !impactedIDs["eventsub:warehouseWebhookStream"] {
		t.Errorf("expected prop:Warehouse.status impact to reach eventsub:warehouseWebhookStream, got %+v", rep.Impacted)
	}
	if !impactedIDs["webhook:opsAlertHook"] {
		t.Errorf("expected prop:Warehouse.status impact to propagate to webhook:opsAlertHook, got %+v", rep.Impacted)
	}
	repFn := AnalyzeImpactOnGraph(consumerOnt, consumerOnt, g, "fn:scoreWarehouseRisk", "property")
	fnImpacted := map[string]bool{}
	for _, item := range repFn.Impacted {
		fnImpacted[item.Node.ID] = true
	}
	if !fnImpacted["skill:warehouseTriageSop"] || !fnImpacted["agent:opsAssistant"] {
		t.Errorf("expected fn:scoreWarehouseRisk impact to reach skill:warehouseTriageSop and agent:opsAssistant, got %+v", repFn.Impacted)
	}
}
