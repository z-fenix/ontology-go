package spec

import "testing"

func TestEventSubscriptionCompileValidAndES001(t *testing.T) {
	baseOnt := `ontology:
  apiName: supply
  displayName: Supply Chain
  connectors:
    events_kafka: { kind: kafka, brokers: ["kafka:9092"], topic: default-events }
    erp_pg: { kind: postgres, dsnRef: "vault://erp" }
  cipherChannels:
    - apiName: pii
`
	baseObj := `objectTypes:
  - apiName: SupplyAlert
    primaryKey: alertId
    titleProperty: alertId
    properties:
      alertId: { type: string, required: true }
      region: { type: string }
      severity: { type: string, constraints: { enum: [LOW, HIGH, CRITICAL] } }
      secretNote: { type: string, cipher: { channel: pii } }
      emb: { type: vector(4) }
  - apiName: VirtualMetric
    primaryKey: id
    titleProperty: id
    datasource: { connector: erp_pg, table: public.metrics, mode: VIRTUAL }
    properties:
      id: { type: string, required: true }
`
	baseWh := `webhooks:
  - name: apacOpsWebhook
    url: "https://ops.internal/events"
  - name: dynamicWebhook
    url: "https://ops.internal/{{pk}}"
`
	validSub := `eventSubscriptions:
  - apiName: apacCriticalAlertStream
    displayName: APAC Critical Alerts
    objectType: SupplyAlert
    principalId: svc-apac-ops-consumer
    filter:
      and:
        - eq: { field: region, value: APAC }
        - in: { field: severity, values: [CRITICAL, HIGH] }
    events: [ADDED, MODIFIED, REMOVED]
    target:
      webhook: apacOpsWebhook
  - apiName: kafkaAlertStream
    objectType: SupplyAlert
    principalId: svc-kafka-consumer
    events: [ADDED, REMOVED]
    target:
      kafka:
        connector: events_kafka
        topic: supply.alerts
        keyField: region
`
	ont, diags := compileMap(t, map[string]string{
		"ontology.yaml": baseOnt,
		"objects.yaml":  baseObj,
		"webhooks.yaml": baseWh,
		"events.yaml":   validSub,
	})
	if diags.HasErrors(false) {
		t.Fatalf("expected valid eventSubscriptions, got %v", diags)
	}
	sub := ont.EventSubscriptions["apacCriticalAlertStream"]
	if sub == nil || sub.PrincipalID != "svc-apac-ops-consumer" || sub.Target.Webhook != "apacOpsWebhook" || !sub.Enabled {
		t.Fatalf("compiled webhook eventSubscription = %+v", sub)
	}
	ff := sub.FilterFields()
	if len(ff) != 2 || ff[0] != "region" || ff[1] != "severity" {
		t.Fatalf("FilterFields() = %v, want [region severity]", ff)
	}
	ksub := ont.EventSubscriptions["kafkaAlertStream"]
	if ksub == nil || ksub.Target.Kafka == nil || ksub.Target.Kafka.Topic != "supply.alerts" {
		t.Fatalf("compiled kafka eventSubscription = %+v", ksub)
	}

	// ES001 rejection cases
	badCases := map[string]string{
		"virtual objectType": `eventSubscription:
  apiName: badVirtual
  objectType: VirtualMetric
  principalId: svc-1
  events: [ADDED]
  target: { webhook: apacOpsWebhook }
`,
		"cipher filter": `eventSubscription:
  apiName: badCipherFilter
  objectType: SupplyAlert
  principalId: svc-1
  filter: { eq: { field: secretNote, value: x } }
  events: [ADDED]
  target: { webhook: apacOpsWebhook }
`,
		"vector filter": `eventSubscription:
  apiName: badVectorFilter
  objectType: SupplyAlert
  principalId: svc-1
  filter: { isNull: { field: emb } }
  events: [ADDED]
  target: { webhook: apacOpsWebhook }
`,
		"both webhook and kafka": `eventSubscription:
  apiName: badBothTargets
  objectType: SupplyAlert
  principalId: svc-1
  events: [ADDED]
  target:
    webhook: apacOpsWebhook
    kafka: { connector: events_kafka, topic: t }
`,
		"templated webhook URL": `eventSubscription:
  apiName: badTemplatedWebhook
  objectType: SupplyAlert
  principalId: svc-1
  events: [ADDED]
  target: { webhook: dynamicWebhook }
`,
		"non-kafka connector": `eventSubscription:
  apiName: badKafkaConn
  objectType: SupplyAlert
  principalId: svc-1
  events: [ADDED]
  target: { kafka: { connector: erp_pg, topic: t } }
`,
		"missing principalId": `eventSubscription:
  apiName: badNoPrincipal
  objectType: SupplyAlert
  principalId: ""
  events: [ADDED]
  target: { webhook: apacOpsWebhook }
`,
		"duplicate event": `eventSubscription:
  apiName: badDupEvent
  objectType: SupplyAlert
  principalId: svc-1
  events: [ADDED, ADDED]
  target: { webhook: apacOpsWebhook }
`,
	}
	for name, yamlSrc := range badCases {
		_, d := compileMap(t, map[string]string{
			"ontology.yaml": baseOnt,
			"objects.yaml":  baseObj,
			"webhooks.yaml": baseWh,
			"events.yaml":   yamlSrc,
		})
		if !hasCode(d, "ES001") {
			t.Errorf("%s: expected ES001, got %v", name, d.Codes())
		}
	}
}
