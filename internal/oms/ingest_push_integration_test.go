//go:build integration

package oms

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationWebhookPushIngestHMACIdempotencyAndEditedProps(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	t.Setenv("TEST_PUSH_HMAC_SECRET", "super-secret-webhook-key-2026")

	pushFiles := []SourceFile{
		{
			Path: "ontology.yaml",
			Content: `ontology:
  apiName: pushdemo
  displayName: Push Demo
  connectors:
    erp_push:
      kind: webhook_push
      hmacSecretRef: env://TEST_PUSH_HMAC_SECRET
`,
		},
		{
			Path: "sensor.yaml",
			Content: `objectType:
  apiName: Sensor
  displayName: Sensor
  primaryKey: sensorId
  titleProperty: label
  datasource:
    connector: erp_push
    table: sensors
    timestampColumn: updated_at
  properties:
    sensorId: { type: string, required: true }
    label: { type: string, required: true }
    tempC: { type: double }
`,
		},
	}
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "pushdemo", Files: pushFiles, Actor: "alice"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM indexer.push_ingest_receipt WHERE ontology = 'pushdemo'`)
		_, _ = pool.Exec(ctx, `DELETE FROM edits.outbox WHERE ontology = 'pushdemo'`)
		_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS obj.pushdemo_sensor`)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology_version WHERE ontology = 'pushdemo'`)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology WHERE api_name = 'pushdemo'`)
	})

	now := time.Now().UTC().Truncate(time.Second)
	hd := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"onto-owners"})
	hd.nowFn = func() time.Time { return now }
	routes := hd.Routes()

	sendPush := func(idemKey string, ts time.Time, secret string, body []byte) *httptest.ResponseRecorder {
		sig, tsStr := secrets.SignWebhookPayload(secret, ts, body)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/pushdemo/Sensor", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(HeaderPushIdempotencyKey, idemKey)
		req.Header.Set(HeaderPushTimestamp, tsStr)
		req.Header.Set(HeaderPushSignature, sig)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	body1 := []byte(`{"actor":"erp-gateway","rows":[{"sensorId":"S-1","label":"Turbine A","tempC":42.5},{"sensorId":"S-2","label":"Turbine B","tempC":38.0}]}`)

	// 1. Bad HMAC secret -> 401 PUSH_SIGNATURE_INVALID.
	recBad := sendPush("batch-bad", now, "wrong-secret", body1)
	if recBad.Code != http.StatusUnauthorized || !strings.Contains(recBad.Body.String(), "PUSH_SIGNATURE_INVALID") {
		t.Fatalf("expected 401 PUSH_SIGNATURE_INVALID, got %d %s", recBad.Code, recBad.Body.String())
	}

	// A blank secret protects nothing, so a request signed with it is refused too.
	t.Setenv("TEST_PUSH_HMAC_SECRET", " \n")
	if rec := sendPush("batch-blank", now, " \n", body1); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "PUSH_SECRET_UNAVAILABLE") {
		t.Fatalf("blank secret: expected 503 PUSH_SECRET_UNAVAILABLE, got %d %s", rec.Code, rec.Body.String())
	}
	t.Setenv("TEST_PUSH_HMAC_SECRET", "super-secret-webhook-key-2026")

	// 2. Valid HMAC -> 200 OK, inserts 2 rows + emits edits.outbox.
	rec1 := sendPush("batch-001", now, "super-secret-webhook-key-2026", body1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("valid push failed: %d %s", rec1.Code, rec1.Body.String())
	}
	var receipt1 PushIngestReceipt
	if err := json.Unmarshal(rec1.Body.Bytes(), &receipt1); err != nil {
		t.Fatalf("unmarshal receipt1: %v", err)
	}
	if receipt1.Deduplicated || receipt1.InsertedRows != 2 || receipt1.AcceptedRows != 2 {
		t.Fatalf("unexpected receipt1: %+v", receipt1)
	}

	// Verify edits.outbox captured both inserts.
	var outboxCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM edits.outbox WHERE ontology = 'pushdemo' AND aggregate = 'Sensor'`).Scan(&outboxCount); err != nil {
		t.Fatalf("query outbox: %v", err)
	}
	if outboxCount < 2 {
		t.Fatalf("expected >=2 edits.outbox rows, got %d", outboxCount)
	}

	// 3. Exact idempotent replay -> 200 OK with deduplicated: true, no duplicate receipt.
	recReplay := sendPush("batch-001", now, "super-secret-webhook-key-2026", body1)
	if recReplay.Code != http.StatusOK {
		t.Fatalf("replay failed: %d %s", recReplay.Code, recReplay.Body.String())
	}
	var receiptReplay PushIngestReceipt
	if err := json.Unmarshal(recReplay.Body.Bytes(), &receiptReplay); err != nil {
		t.Fatalf("unmarshal replay: %v", err)
	}
	if !receiptReplay.Deduplicated || receiptReplay.ID != receipt1.ID {
		t.Fatalf("expected deduplicated receipt %s, got %+v", receipt1.ID, receiptReplay)
	}

	// 4. Same Idempotency-Key with mutated payload -> 409 IDEMPOTENCY_CONFLICT.
	bodyDifferent := []byte(`{"rows":[{"sensorId":"S-1","label":"Tampered","tempC":99.0}]}`)
	recConflict := sendPush("batch-001", now, "super-secret-webhook-key-2026", bodyDifferent)
	if recConflict.Code != http.StatusConflict || !strings.Contains(recConflict.Body.String(), "IDEMPOTENCY_CONFLICT") {
		t.Fatalf("expected 409 IDEMPOTENCY_CONFLICT, got %d %s", recConflict.Code, recConflict.Body.String())
	}

	// 5. Simulate user action edit on S-1.label (_edited_props), then push an update -> label stays user-edited, tempC updates!
	ont, err := store.GetActiveCompiled(ctx, "pushdemo")
	if err != nil {
		t.Fatalf("GetActiveCompiled: %v", err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`UPDATE %s SET label = 'Operator Override', _edited_props = '{"label":"2099-01-01T00:00:00Z"}'::jsonb WHERE sensor_id = 'S-1'`, ont.ObjectTypes["Sensor"].TableName)); err != nil {
		t.Fatalf("simulate edited prop: %v", err)
	}
	bodyUpdate := []byte(`{"rows":[{"sensorId":"S-1","label":"ERP Overwrite Attempt","tempC":51.2}]}`)
	recUpd := sendPush("batch-002", now, "super-secret-webhook-key-2026", bodyUpdate)
	if recUpd.Code != http.StatusOK {
		t.Fatalf("update push failed: %d %s", recUpd.Code, recUpd.Body.String())
	}
	got, err := objstore.New(pool).Get(tenant.WithOrg(ctx, tenant.DefaultOrgID), ont, objstore.ObjectRef{Type: "Sensor", PK: "S-1"})
	if err != nil {
		t.Fatalf("Get S-1: %v", err)
	}
	if got.Props["label"] != "Operator Override" {
		t.Fatalf("user-edited label must be preserved on push ingest, got %v", got.Props["label"])
	}
	if got.Props["tempC"] != 51.2 {
		t.Fatalf("non-edited tempC should update to 51.2, got %v", got.Props["tempC"])
	}

	// 6. Batch limit > 5000 rows -> 400 PUSH_BATCH_LIMIT_EXCEEDED.
	var sb strings.Builder
	sb.WriteString(`{"rows":[`)
	for i := 0; i < MaxPushIngestRows+1; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"sensorId":"B-%d","label":"X"}`, i)
	}
	sb.WriteString(`]}`)
	recTooBig := sendPush("batch-over-limit", now, "super-secret-webhook-key-2026", []byte(sb.String()))
	if recTooBig.Code != http.StatusBadRequest || !strings.Contains(recTooBig.Body.String(), "PUSH_BATCH_LIMIT_EXCEEDED") {
		t.Fatalf("expected 400 PUSH_BATCH_LIMIT_EXCEEDED, got %d %s", recTooBig.Code, recTooBig.Body.String())
	}

	// 7. Owner receipt listing returns both committed batches.
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/ontologies/pushdemo/ingest/receipts", nil)
	listReq.Header.Set("X-Actor", "alice")
	listReq.Header.Set("X-Actor-Groups", "onto-owners")
	listRec := httptest.NewRecorder()
	routes.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), "batch-001") || !strings.Contains(listRec.Body.String(), "batch-002") {
		t.Fatalf("list receipts failed: %d %s", listRec.Code, listRec.Body.String())
	}
}
