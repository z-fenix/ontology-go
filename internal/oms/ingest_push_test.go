package oms

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
)

func TestPushIngestGuardrailsWithoutDB(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	h := NewHandler(nil, nil, auth.HeaderAuthenticator{}, []string{"onto-owners"})
	h.nowFn = func() time.Time { return now }
	routes := h.Routes()

	doReq := func(headers map[string]string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest/mro/Sensor", strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	// 1. Missing Idempotency-Key -> 400 IDEMPOTENCY_KEY_REQUIRED
	rec := doReq(nil, `{"rows":[]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "IDEMPOTENCY_KEY_REQUIRED") {
		t.Fatalf("missing idempotency key: %d %s", rec.Code, rec.Body.String())
	}

	// 2. Missing signature/timestamp -> 401 PUSH_SIGNATURE_REQUIRED
	rec = doReq(map[string]string{HeaderPushIdempotencyKey: "k-1"}, `{"rows":[]}`)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "PUSH_SIGNATURE_REQUIRED") {
		t.Fatalf("missing signature: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Stale timestamp (> 5m old) -> 401 PUSH_TIMESTAMP_EXPIRED
	oldSig, oldTS := secrets.SignWebhookPayload("secret", now.Add(-6*time.Minute), []byte(`{"rows":[]}`))
	rec = doReq(map[string]string{
		HeaderPushIdempotencyKey: "k-2",
		HeaderPushTimestamp:      oldTS,
		HeaderPushSignature:      oldSig,
	}, `{"rows":[]}`)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "PUSH_TIMESTAMP_EXPIRED") {
		t.Fatalf("expired timestamp: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Future timestamp (> 5m ahead) -> 401 PUSH_TIMESTAMP_EXPIRED
	futSig, futTS := secrets.SignWebhookPayload("secret", now.Add(6*time.Minute), []byte(`{"rows":[]}`))
	rec = doReq(map[string]string{
		HeaderPushIdempotencyKey: "k-3",
		HeaderPushTimestamp:      futTS,
		HeaderPushSignature:      futSig,
	}, `{"rows":[]}`)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "PUSH_TIMESTAMP_EXPIRED") {
		t.Fatalf("future timestamp: %d %s", rec.Code, rec.Body.String())
	}
}

func TestBuildPushSourceRowsValidationAndMapping(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: fleet
  connectors:
    telemetry_push:
      kind: webhook_push
      hmacSecretRef: env://TELEMETRY_SECRET
`)},
		"zone.yaml": {Data: []byte(`
objectType:
  apiName: Zone
  primaryKey: zoneId
  titleProperty: name
  datasource:
    connector: telemetry_push
    table: zones
    timestampColumn: updated_at
    columnMapping:
      zoneId: zone_id
  properties:
    zoneId: { type: string, required: true }
    name: { type: string, required: true }
    boundary: { type: geoshape }
    priority: { type: integer }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}
	ot := ont.ObjectTypes["Zone"]
	ds := ot.EffectiveDatasources()[0]
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	// Valid GeoShape polygon + mapped column name (zone_id) and direct apiName (name).
	rows, err := buildPushSourceRows(ot, ds, []map[string]any{
		{
			"zone_id":    "Z-1",
			"name":       "Harbor North",
			"priority":   json.Number("3"),
			"updated_at": "2026-06-15T11:55:00Z",
			"boundary": map[string]any{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{121.4, 31.2}, {121.5, 31.2}, {121.5, 31.3}, {121.4, 31.3}, {121.4, 31.2}}},
			},
		},
	}, now)
	if err != nil {
		t.Fatalf("buildPushSourceRows valid: %v", err)
	}
	if len(rows) != 1 || rows[0].PK != "Z-1" || rows[0].Props["priority"] != int64(3) || rows[0].TS.Minute() != 55 {
		t.Fatalf("unexpected row: %+v", rows)
	}

	// Self-intersecting polygon must be rejected before DB write.
	if _, err := buildPushSourceRows(ot, ds, []map[string]any{
		{
			"zoneId": "Z-BAD",
			"name":   "Bowtie",
			"boundary": map[string]any{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{0, 0}, {2, 2}, {2, 0}, {0, 2}, {0, 0}}},
			},
		},
	}, now); err == nil {
		t.Fatalf("expected error for self-intersecting geoshape")
	}

	// Missing primary key must be rejected.
	if _, err := buildPushSourceRows(ot, ds, []map[string]any{{"name": "NoPK"}}, now); err == nil {
		t.Fatalf("expected error for missing primary key")
	}
}
