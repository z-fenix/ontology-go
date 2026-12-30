package writeback

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acme/ontology/internal/spec"
)

type staticSecrets map[string]string

func (s staticSecrets) Secret(_ context.Context, ref string) (string, error) {
	return s[ref], nil
}

func TestRESTWritebackHMACSignatureAndIdempotencyHeader(t *testing.T) {
	const secret = "top-secret-hmac-key"
	var gotSig, gotIdem string
	var gotBody []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get("X-Onto-Signature-256")
		gotIdem = r.Header.Get("Idempotency-Key")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := &Connectors{Secrets: staticSecrets{"vault://erp/hmac": secret}}
	conn := spec.Connector{Kind: "rest", BaseURL: srv.URL}
	sink := &spec.WritebackSink{
		APIName:       "erpOrders",
		ObjectType:    "Order",
		Connector:     "erp_api",
		Endpoint:      "/v1/orders",
		Method:        "POST",
		HMACSecretRef: "vault://erp/hmac",
	}
	target, err := openREST(context.Background(), c, sink, conn)
	if err != nil {
		t.Fatalf("openREST: %v", err)
	}
	defer target.Close()

	ev := DeliveryEvent{
		Ontology:       "mro",
		SinkName:       "erpOrders",
		OutboxID:       42,
		IdempotencyKey: "mro:erpOrders:42",
		ObjectType:     "Order",
		PK:             "ORD-1",
		Op:             "CREATE",
		MappedProps:    map[string]any{"id": "ORD-1", "status": "OPEN"},
		OccurredAt:     time.Now().UTC(),
	}
	if err := target.Deliver(context.Background(), ev); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if gotIdem != "mro:erpOrders:42" {
		t.Fatalf("expected Idempotency-Key header 'mro:erpOrders:42', got %q", gotIdem)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(gotBody)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig != wantSig {
		t.Fatalf("expected HMAC signature %q, got %q", wantSig, gotSig)
	}
}

func TestFetchExternalRESTReconcilePerPKAndBatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/orders/ORD-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "ORD-1", "status": "DRIFTED_EXT"})
		case "/v1/orders/ORD-2":
			http.NotFound(w, r)
		case "/v1/orders/batch":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "ORD-1", "status": "OPEN"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ont := &spec.CompiledOntology{
		APIName: "mro",
		ObjectTypes: map[string]*spec.ObjectType{
			"Order": {APIName: "Order", PrimaryKey: "id", PropertyOrder: []string{"id", "status"}},
		},
	}
	conn := spec.Connector{Kind: "rest", BaseURL: srv.URL}
	sinkPerPK := &spec.WritebackSink{
		APIName: "erpOrders", ObjectType: "Order", Connector: "erp_api",
		Reconcile: &spec.WritebackReconcileConfig{Endpoint: "/v1/orders/{pk}", Method: "GET"},
	}
	rows, err := fetchExternalREST(context.Background(), &Connectors{}, ont, sinkPerPK, conn, []string{"ORD-1", "ORD-2"})
	if err != nil {
		t.Fatalf("fetchExternalREST per-PK: %v", err)
	}
	if len(rows) != 1 || rows["ORD-1"]["status"] != "DRIFTED_EXT" {
		t.Fatalf("unexpected per-PK reconcile rows: %+v", rows)
	}

	sinkBatch := &spec.WritebackSink{
		APIName: "erpOrders", ObjectType: "Order", Connector: "erp_api",
		Reconcile: &spec.WritebackReconcileConfig{Endpoint: "/v1/orders/batch", Method: "POST", ItemsPath: "data", PrimaryKeyField: "id"},
	}
	brows, err := fetchExternalREST(context.Background(), &Connectors{}, ont, sinkBatch, conn, []string{"ORD-1"})
	if err != nil {
		t.Fatalf("fetchExternalREST batch: %v", err)
	}
	if len(brows) != 1 || brows["ORD-1"]["status"] != "OPEN" {
		t.Fatalf("unexpected batch reconcile rows: %+v", brows)
	}
}
