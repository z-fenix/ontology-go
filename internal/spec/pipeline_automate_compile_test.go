package spec_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/schemacheck"
	"github.com/acme/ontology/internal/spec"
)

func TestPipelineTransformWritebackAndAdvancedAutomationsCompile(t *testing.T) {
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: ops_pipe
  displayName: Ops Pipeline
  connectors:
    erp_db: { kind: postgres, dsnRef: "vault://ops/erp" }
    telemetry_api: { kind: timeseries_http, baseUrl: "http://telemetry.local" }
`)},
		"webhooks.yaml": {Data: []byte(`
webhooks:
  - name: erpPush
    method: POST
    url: https://erp.internal/hooks/orders
`)},
		"objects/order.yaml": {Data: []byte(`
objectType:
  apiName: Order
  primaryKey: orderId
  titleProperty: orderId
  properties:
    orderId: { type: string, required: true }
    status: { type: string, required: true }
    riskScore: { type: integer }
    tempSeries:
      type: timeseries
      timeseries:
        connector: telemetry_api
        endpoint: /telemetry/points
  datasource:
    connector: erp_db
    table: public.orders
    schemaDriftPolicy: WARN
    transformSql: |
      WITH normalized AS (
        SELECT order_id, UPPER(status) AS status, COALESCE(risk_score, 0) AS risk_score, temp_series
        FROM public.orders
      )
      SELECT * FROM normalized
`)},
		"actions/flag.yaml": {Data: []byte(`
actionType:
  apiName: flagOrder
  displayName: Flag Order
  parameters:
    order: { type: objectRef<Order>, required: true }
  rules:
    - modifyObject:
        object: "{{order}}"
        set:
          status: "'FLAGGED'"
`)},
		"pipelines/sinks.yaml": {Data: []byte(`
writebackSinks:
  - apiName: erpOrderWriteback
    displayName: ERP Order Sync
    objectType: Order
    connector: erp_db
    targetTable: public.erp_orders_out
    operations: [CREATE, MODIFY]
    columnMapping:
      orderId: order_id
      status: status_code
    batchSize: 50
  - apiName: webhookOrderPush
    objectType: Order
    webhook: erpPush
`)},
		"automations/advanced.yaml": {Data: []byte(`
automationTypes:
  - apiName: highRiskSetWatch
    displayName: High Risk Set Watch
    trigger:
      objectSet:
        objectType: Order
        mode: ADDED
        condition: "object.riskScore >= 80"
        pollIntervalSeconds: 30
    action:
      type: flagOrder
      parameters:
        order: "{{pk}}"
  - apiName: tempSpikeAlert
    displayName: Temperature Spike Alert
    trigger:
      timeseries:
        objectType: Order
        property: tempSeries
        agg: max
        interval: 15m
        windowMinutes: 60
        op: gt
        threshold: 700
        cooldownMinutes: 15
    action:
      type: flagOrder
      parameters:
        order: "{{pk}}"
`)},
	}

	files, ldiags := spec.LoadFS(fsys, ".")
	if len(ldiags) != 0 {
		t.Fatalf("LoadFS: %+v", ldiags)
	}
	chk, err := schemacheck.New()
	if err != nil {
		t.Fatalf("schemacheck.New: %v", err)
	}
	if sdiags := chk.Check(files); len(sdiags) != 0 {
		t.Fatalf("expected 0 schema diagnostics, got %+v", sdiags)
	}
	ont, diags := spec.Compile(files)
	if len(diags) != 0 {
		t.Fatalf("expected 0 compile diagnostics, got %+v", diags)
	}
	if ont.ObjectTypes["Order"].Datasource.TransformSQL == "" {
		t.Fatalf("expected compiled transformSql")
	}
	if len(ont.WritebackSinks) != 2 {
		t.Fatalf("expected 2 writeback sinks, got %d", len(ont.WritebackSinks))
	}
	if ont.Automations["highRiskSetWatch"].Trigger.ObjectSet == nil {
		t.Fatalf("expected objectSet trigger")
	}
	if ont.Automations["tempSpikeAlert"].Trigger.TimeSeries == nil {
		t.Fatalf("expected timeseries trigger")
	}

	// Verify lineage contains WRITEBACK_SINK node and TIMESERIES_THRESHOLD edge.
	hasSinkNode, hasTsEdge := false, false
	for _, n := range ont.Lineage.Nodes {
		if n.ID == "sink:erpOrderWriteback" && n.Kind == spec.LineageNodeWritebackSink {
			hasSinkNode = true
		}
	}
	for _, e := range ont.Lineage.Edges {
		if e.From == "prop:Order.tempSeries" && e.To == "automation:tempSpikeAlert" && e.Relation == "TIMESERIES_THRESHOLD" {
			hasTsEdge = true
		}
	}
	if !hasSinkNode || !hasTsEdge {
		t.Fatalf("missing expected lineage artifacts: hasSinkNode=%v hasTsEdge=%v", hasSinkNode, hasTsEdge)
	}
}

func TestPipelineAndAdvancedAutomationDiagnostics(t *testing.T) {
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: broken_ops
  displayName: Broken
  connectors:
    erp_db: { kind: postgres, dsnRef: "vault://ops/erp" }
`)},
		"objects/order.yaml": {Data: []byte(`
objectType:
  apiName: Order
  primaryKey: orderId
  properties:
    orderId: { type: string, required: true }
    status: { type: string }
  datasource:
    connector: erp_db
    table: public.orders
    transformSql: "DELETE FROM public.orders; SELECT * FROM public.orders"
`)},
		"actions/flag.yaml": {Data: []byte(`
actionType:
  apiName: flagOrder
  parameters:
    order: { type: objectRef<Order>, required: true }
  rules:
    - modifyObject:
        object: "{{order}}"
        set: { status: "'X'" }
`)},
		"pipelines/bad-sinks.yaml": {Data: []byte(`
writebackSinks:
  - apiName: badSink1
    objectType: Order
    connector: erp_db
  - apiName: badSink2
    objectType: GhostType
    connector: ghostConn
    targetTable: t
`)},
		"automations/bad-auto.yaml": {Data: []byte(`
automationTypes:
  - apiName: badSet
    trigger:
      objectSet:
        objectType: Order
        mode: THRESHOLD
    action: { type: flagOrder }
  - apiName: badTs
    trigger:
      timeseries:
        objectType: Order
        property: status
        op: gt
        threshold: 10
    action: { type: flagOrder }
`)},
	}

	files, _ := spec.LoadFS(fsys, ".")
	_, diags := spec.Compile(files)
	codes := map[string]int{}
	for _, d := range diags {
		codes[d.Code]++
	}
	for _, want := range []string{"OT030", "WS001", "WS002", "AU006", "AU007"} {
		if codes[want] == 0 {
			t.Errorf("expected diagnostic %s, got codes=%+v all=%+v", want, codes, diags)
		}
	}
}

func TestWritebackSinksNeedAWebhookWithAFixedURL(t *testing.T) {
	compile := func(url string) spec.Diagnostics {
		files, _ := spec.LoadFS(fstest.MapFS{
			"ontology.yaml": {Data: []byte("ontology: { apiName: erp }\n")},
			"order.yaml": {Data: []byte("objectType:\n  apiName: Order\n  primaryKey: orderId\n  titleProperty: orderId\n" +
				"  properties:\n    orderId: { type: string, required: true }\n")},
			"hooks.yaml": {Data: []byte("webhooks:\n  - { name: erp_sync, method: POST, url: \"" + url + "\" }\n")},
			"sinks.yaml": {Data: []byte("writebackSinks:\n  - { apiName: orderSync, objectType: Order, webhook: erp_sync }\n")},
		}, ".")
		_, diags := spec.Compile(files)
		return diags
	}
	if diags := compile("https://erp.internal/orders"); diags.HasErrors(false) {
		t.Errorf("fixed URL: %v", diags)
	}
	diags := compile("https://erp.internal/orders/{{order.orderId}}")
	if !diags.HasErrors(false) || !strings.Contains(fmt.Sprint(diags), "fixed URL") {
		t.Errorf("URL template: %v, want an error", diags)
	}
}
