package writeback

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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

	adapter := &DefaultAdapter{HTTPClient: srv.Client()}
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
	if err := adapter.Deliver(context.Background(), ont, sink, ev); err != nil {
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
		err := NewEngine(nil, tc.egress).Adapter.Deliver(context.Background(), ont, sink, DeliveryEvent{PK: "ORD-1", Op: "MODIFY"})
		if hits != tc.hits || (err == nil) != (tc.hits == 1) {
			t.Errorf("%s: err = %v, requests = %d, want %d", name, err, hits, tc.hits)
		}
	}
}
