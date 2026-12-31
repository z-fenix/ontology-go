package spec

import (
	"testing"
	"testing/fstest"
)

func TestCDCMySQLBinlogMTLSCloudEventsPropertyComparisonAndDateWidening(t *testing.T) {
	files := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: fleet_ops
  displayName: Fleet Ops
  connectors:
    erp_mysql:
      kind: mysql
      dsnRef: vault://erp_mysql_dsn
      tls:
        caCertSecretRef: vault://erp_ca
        clientCertSecretRef: vault://erp_client_cert
        clientKeySecretRef: vault://erp_client_key
    erp_pg:
      kind: postgres
      dsnRef: vault://erp_pg_dsn
`)},
		"webhooks.yaml": {Data: []byte(`webhooks:
  - name: partner_hook
    url: https://partner.example.com/events
    method: POST
    auth:
      type: oauth2
      oauth2:
        tokenUrl: https://idp.example.com/oauth/token
        clientId: partner-client-1
        clientSecretRef: vault://partner_csec
        scope: events:write
    tls:
      caCertSecretRef: vault://partner_ca
      clientCertSecretRef: vault://partner_cert
      clientKeySecretRef: vault://partner_key
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Order
    primaryKey: orderId
    titleProperty: orderId
    datasource:
      connector: erp_mysql
      table: erp.orders
      syncMode: mysql_binlog
      timestampColumn: updated_at
    properties:
      orderId: { type: string, required: true }
      dueDate: { type: timestamp }
      amount: { type: double }
    healthChecks:
      crossObjectInvariants:
        - name: shipBeforeDue
          kind: PROPERTY_COMPARISON
          link: shipments
          sourceProperty: dueDate
          targetProperty: shippedAt
          operator: ">="
  - apiName: Shipment
    primaryKey: shipmentId
    titleProperty: shipmentId
    properties:
      shipmentId: { type: string, required: true }
      orderId: { type: string, required: true }
      shippedAt: { type: timestamp }
`)},
		"links.yaml": {Data: []byte(`linkTypes:
  - apiName: orderShipment
    from: { objectType: Order, cardinality: MANY, apiName: shipments }
    to: { objectType: Shipment, cardinality: ONE, apiName: order }
    foreignKey: { on: Shipment, property: orderId }
`)},
		"event-subscriptions.yaml": {Data: []byte(`eventSubscriptions:
  - apiName: orderCeStream
    displayName: Order CloudEvents Stream
    objectType: Order
    principalId: svc-order-reader
    events: [ADDED, MODIFIED]
    envelope: cloudevents_1_0
    target:
      webhook: partner_hook
`)},
		"migrations.yaml": {Data: []byte(`migrations:
  - type: castProperty
    objectType: Order
    property: dueDate
    timezone: Asia/Shanghai
`)},
	}

	raw, diags := LoadFS(files, "test")
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS errors: %v", diags)
	}
	ont, cdiags := Compile(raw)
	if cdiags.HasErrors(false) {
		t.Fatalf("Compile errors: %v", cdiags)
	}
	if ont.EventSubscriptions["orderCeStream"].Envelope != EventEnvelopeCloudEvents10 {
		t.Fatalf("expected cloudevents_1_0 envelope, got %q", ont.EventSubscriptions["orderCeStream"].Envelope)
	}
	if !WideningCast(TypeRef{Base: TDate}, TypeRef{Base: TTimestamp}) {
		t.Fatal("expected date -> timestamp to be a safe widening cast")
	}
}

func TestCDCMySQLBinlogMTLSCloudEventsAndInvariantsNegativeRules(t *testing.T) {
	files := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: bad_ops
  displayName: Bad Ops
  connectors:
    pg_only:
      kind: postgres
      dsnRef: vault://pg_dsn
      tls:
        clientCertSecretRef: vault://only_cert
`)},
		"webhooks.yaml": {Data: []byte(`webhooks:
  - name: bad_hook
    url: https://partner.example.com/events
    method: POST
    auth:
      type: oauth2
      oauth2:
        tokenUrl: https://idp.example.com/oauth/token
        clientId: partner-client-1
    tls:
      clientKeySecretRef: vault://only_key
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Order
    primaryKey: orderId
    titleProperty: orderId
    datasource:
      connector: pg_only
      table: public.orders
      syncMode: mysql_binlog
      transformSql: "SELECT * FROM public.orders"
    properties:
      orderId: { type: string, required: true }
      dueDate: { type: timestamp }
    healthChecks:
      crossObjectInvariants:
        - name: badOp
          kind: PROPERTY_COMPARISON
          link: shipments
          sourceProperty: dueDate
          targetProperty: shippedAt
          operator: "~="
  - apiName: Shipment
    primaryKey: shipmentId
    titleProperty: shipmentId
    properties:
      shipmentId: { type: string, required: true }
      orderId: { type: string, required: true }
      shippedAt: { type: timestamp }
`)},
		"links.yaml": {Data: []byte(`linkTypes:
  - apiName: orderShipment
    from: { objectType: Order, cardinality: MANY, apiName: shipments }
    to: { objectType: Shipment, cardinality: ONE, apiName: order }
    foreignKey: { on: Shipment, property: orderId }
`)},
		"event-subscriptions.yaml": {Data: []byte(`eventSubscriptions:
  - apiName: badEnv
    objectType: Order
    principalId: svc-order-reader
    events: [ADDED]
    envelope: cloudevents_9_9
    target:
      webhook: bad_hook
`)},
		"migrations.yaml": {Data: []byte(`migrations:
  - type: castProperty
    objectType: Order
    property: dueDate
    timezone: Mars/Olympus_Mons
`)},
	}

	raw, diags := LoadFS(files, "test")
	if diags.HasErrors(false) {
		t.Fatalf("unexpected load error: %v", diags)
	}
	_, cdiags := Compile(raw)
	wantCodes := []string{"WH003", "OT033", "HC006", "ES001", "MG001"}
	codes := cdiags.Codes()
	for _, code := range wantCodes {
		found := false
		for _, c := range codes {
			if c == code {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected diagnostic %s in codes=%v (full=%+v)", code, codes, cdiags)
		}
	}
}
