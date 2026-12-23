package writeback

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
)

func TestMapPayloadAndWebhookIdempotentDelivery(t *testing.T) {
	var gotKey string
	var gotEvent DeliveryEvent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("X-Onto-Idempotency-Key")
		if err := json.NewDecoder(r.Body).Decode(&gotEvent); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ot := &spec.ObjectType{
		APIName:    "SupplyOrder",
		PrimaryKey: "orderId",
	}
	sink := &spec.WritebackSink{
		APIName:    "erpWebhookSync",
		ObjectType: "SupplyOrder",
		Webhook:    "erpHook",
		Operations: []string{"CREATE", "MODIFY"},
		ColumnMapping: map[string]string{
			"orderId": "order_id",
			"status":  "order_status",
		},
	}
	ont := &spec.CompiledOntology{
		APIName:     "supply_chain",
		ObjectTypes: map[string]*spec.ObjectType{"SupplyOrder": ot},
		Webhooks:    map[string]*spec.Webhook{"erpHook": {Name: "erpHook", Method: http.MethodPost, URL: srv.URL}},
	}

	mapped := MapPayload(ot, sink, "ORD-8801", map[string]any{"status": "EXPEDITED", "extra": 123})
	if mapped["order_id"] != "ORD-8801" || mapped["order_status"] != "EXPEDITED" {
		t.Fatalf("unexpected mapped payload: %+v", mapped)
	}
	if _, hasExtra := mapped["extra"]; hasExtra {
		t.Fatalf("unmapped property should be excluded when columnMapping is set")
	}

	target, err := (&Connectors{Egress: secrets.NewEgressStore(nil, "127.0.0.1")}).Open(context.Background(), ont, sink)
	if err != nil {
		t.Fatal(err)
	}
	ev := DeliveryEvent{
		Ontology:       "supply_chain",
		SinkName:       sink.APIName,
		OutboxID:       42,
		IdempotencyKey: "supply_chain:erpWebhookSync:42",
		ObjectType:     "SupplyOrder",
		PK:             "ORD-8801",
		Op:             "MODIFY",
		MappedProps:    mapped,
		OccurredAt:     time.Now().UTC(),
	}
	if err := target.Deliver(context.Background(), ev); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if gotKey != "supply_chain:erpWebhookSync:42" || gotEvent.PK != "ORD-8801" {
		t.Fatalf("unexpected webhook delivery: key=%q event=%+v", gotKey, gotEvent)
	}
}

func TestWebhookSinkStaysWithinTheEgressPolicy(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	ont := &spec.CompiledOntology{APIName: "supply_chain", Webhooks: map[string]*spec.Webhook{"erpHook": {Name: "erpHook", URL: srv.URL}}}
	sink := &spec.WritebackSink{APIName: "erpWebhookSync", Webhook: "erpHook", ObjectType: "SupplyOrder"}
	for name, tc := range map[string]struct {
		egress *secrets.EgressStore
		hits   int
	}{"no policy": {nil, 0}, "unlisted host": {secrets.NewEgressStore(nil, "erp.internal"), 0}, "allowed host": {secrets.NewEgressStore(nil, "127.0.0.1"), 1}} {
		hits = 0
		target, err := (&Connectors{Egress: tc.egress}).Open(context.Background(), ont, sink)
		if err != nil {
			t.Fatal(err)
		}
		err = target.Deliver(context.Background(), DeliveryEvent{PK: "ORD-1", Op: "MODIFY"})
		if hits != tc.hits || (err == nil) != (tc.hits == 1) {
			t.Errorf("%s: err = %v, requests = %d, want %d", name, err, hits, tc.hits)
		}
		if err != nil && (!holdsSink(err) || retryable(err)) {
			t.Errorf("%s: %v must make the sink wait without further attempts", name, err)
		}
	}
}

func TestWebhookAnswersDecideWhatHappensToTheChange(t *testing.T) {
	status := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer srv.Close()
	ont := &spec.CompiledOntology{Webhooks: map[string]*spec.Webhook{"erpHook": {Name: "erpHook", URL: srv.URL}}}
	c := &Connectors{Egress: secrets.NewEgressStore(nil, "127.0.0.1")}
	target, err := c.Open(context.Background(), ont, &spec.WritebackSink{Webhook: "erpHook"})
	if err != nil {
		t.Fatal(err)
	}
	for code, want := range map[int]struct{ retry, hold bool }{
		http.StatusUnprocessableEntity: {false, false}, http.StatusInternalServerError: {true, false},
		http.StatusServiceUnavailable: {true, true}, http.StatusTooManyRequests: {true, true}, http.StatusUnauthorized: {false, true},
	} {
		status = code
		err := target.Deliver(context.Background(), DeliveryEvent{PK: "ORD-1", Op: "MODIFY"})
		if err == nil || retryable(err) != want.retry || holdsSink(err) != want.hold {
			t.Errorf("HTTP %d: %v, retry = %v, hold = %v, want %+v", code, err, retryable(err), holdsSink(err), want)
		}
	}
}

func TestSinksNeedAConfiguredTarget(t *testing.T) {
	ont := &spec.CompiledOntology{
		Connectors: map[string]spec.Connector{"erp_db": {Kind: "postgres"}, "dropzone": {Kind: "sftp"}},
		Webhooks:   map[string]*spec.Webhook{"assign": {Name: "assign", URL: "https://erp.internal/orders/{{order.orderId}}"}},
	}
	t.Setenv("ONTO_DB_DSN", "postgres://platform")
	t.Setenv("ONTO_SOURCE_DROPZONE_DSN", "sftp://dropzone.internal/inbox")
	for want, sink := range map[string]*spec.WritebackSink{
		"set ONTO_SOURCE_ERP_DB_DSN": {Connector: "erp_db", TargetTable: "orders"}, // never the platform's own database
		"is not supported":           {Connector: "dropzone", TargetTable: "orders"},
		"URL template":               {Webhook: "assign"},
	} {
		if _, err := (&Connectors{}).Open(context.Background(), ont, sink); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want one about %q", err, want)
		}
	}
}

func TestKafkaSinkKeysRecordsByObject(t *testing.T) {
	cluster, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "erp.orders"))
	if err != nil {
		t.Fatal(err)
	}
	defer cluster.Close()
	t.Setenv("ONTO_SOURCE_EVENTS_DSN", strings.Join(cluster.ListenAddrs(), ","))
	ont := &spec.CompiledOntology{Connectors: map[string]spec.Connector{"events": {Kind: "kafka", Topic: "erp.orders"}}}
	target, err := (&Connectors{}).Open(context.Background(), ont, &spec.WritebackSink{Connector: "events"})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	if err := target.Deliver(context.Background(), DeliveryEvent{PK: "ORD-1", Op: "MODIFY", IdempotencyKey: "k-1", MappedProps: map[string]any{"status": "OPEN"}}); err != nil {
		t.Fatal(err)
	}
	consumer, err := kgo.NewClient(kgo.SeedBrokers(cluster.ListenAddrs()...), kgo.ConsumeTopics("erp.orders"))
	if err != nil {
		t.Fatal(err)
	}
	defer consumer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	records := consumer.PollFetches(ctx).Records()
	if len(records) != 1 || string(records[0].Key) != "ORD-1" || string(records[0].Headers[0].Value) != "k-1" {
		t.Fatalf("records = %+v", records)
	}
	var ev DeliveryEvent
	if err := json.Unmarshal(records[0].Value, &ev); err != nil || ev.MappedProps["status"] != "OPEN" {
		t.Errorf("value = %s, %v", records[0].Value, err)
	}
}
