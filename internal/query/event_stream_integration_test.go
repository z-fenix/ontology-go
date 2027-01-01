//go:build integration

package query

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/eventsub"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type streamStaticOnt struct{ ont *spec.CompiledOntology }

func (s streamStaticOnt) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }
func (s streamStaticOnt) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

type staticStreamPrincipalResolver struct {
	profiles map[string]*serviceprincipal.Profile
	granted  map[string]bool
}

func (r *staticStreamPrincipalResolver) ResolveGranted(_ context.Context, ontology, principalID string) (*serviceprincipal.Profile, error) {
	p, ok := r.profiles[principalID]
	if !ok {
		return nil, serviceprincipal.ErrNotActive
	}
	if !r.granted[ontology+":"+principalID] {
		return nil, serviceprincipal.ErrNotGranted
	}
	return p, nil
}

func TestIntegrationInboundEventSubscriptionPullAckSSEAndAudit(t *testing.T) {
	pool := testPool(t)
	ctx := tenant.WithOrg(context.Background(), "default")

	mfs := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: stream_it\n  displayName: Stream IT\n")},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Shipment
    displayName: Shipment
    primaryKey: id
    titleProperty: id
    properties:
      id:
        type: string
        required: true
      route:
        type: string
      secretCode:
        type: string
        sensitivity: CONFIDENTIAL
`)},
		"event_subscriptions.yaml": &fstest.MapFile{Data: []byte(`eventSubscriptions:
  - apiName: shipmentStream
    displayName: Shipment Inbound Stream
    objectType: Shipment
    principalId: svc_stream_reader
    events: [ADDED, MODIFIED, REMOVED]
    envelope: cloudevents_1_0
    target:
      stream:
        enabled: true
        retentionHours: 48
`)},
	}
	files, loadDiags := spec.LoadFS(mfs, ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("LoadFS: %v", loadDiags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile failed: %v", diags)
	}

	osStore := objstore.New(pool)
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	for _, stmt := range ddl {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("exec DDL: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM eventsub.consumer_cursor WHERE org_id = 'default' AND ontology = 'stream_it'`)
		_, _ = pool.Exec(ctx, `DELETE FROM edits.outbox WHERE org_id = 'default' AND ontology = 'stream_it'`)
		_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS obj.stream_it_shipment CASCADE`)
	})

	// Seed 2 object edits into obj.* and edits.outbox.
	seedProps := []map[string]any{
		{"id": "SHP-1", "route": "SHA-LAX", "secretCode": "TOP-999"},
		{"id": "SHP-2", "route": "PVG-FRA", "secretCode": "TOP-888"},
	}
	if _, err := osStore.ApplyEdits(ctx, pool, ont, []objstore.Edit{
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Shipment", PK: "SHP-1"}, Changes: seedProps[0]},
		{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Shipment", PK: "SHP-2"}, Changes: seedProps[1]},
	}); err != nil {
		t.Fatalf("ApplyEdits: %v", err)
	}
	for _, p := range seedProps {
		pk := p["id"].(string)
		payload, _ := json.Marshal(objstore.ObjectEditedPayload{
			Op:     objstore.OpCreate,
			Source: objstore.OutboxSourceAction,
			After:  p,
		})
		if _, err := pool.Exec(ctx, `
INSERT INTO edits.outbox (org_id, ontology, event_type, aggregate, aggregate_id, payload)
VALUES ('default', 'stream_it', 'ObjectEdited', 'Shipment', $1, $2::jsonb)`, pk, string(payload)); err != nil {
			t.Fatalf("seed edits.outbox %s: %v", pk, err)
		}
	}

	principals := &staticStreamPrincipalResolver{
		profiles: map[string]*serviceprincipal.Profile{
			"svc_stream_reader": {
				ID:        "svc_stream_reader",
				Username:  "svc-stream-reader",
				OrgID:     "default",
				Clearance: "RESTRICTED",
			},
		},
		granted: map[string]bool{
			"stream_it:svc_stream_reader": true,
		},
	}

	readAudit := audit.NewPGReadAuditStore(pool)
	svc := &Service{
		Ontologies:        streamStaticOnt{ont},
		Store:             osStore,
		Clearances:        authz.Clearances{},
		EventStreamPool:   pool,
		ServicePrincipals: principals,
		ReadAudit:         readAudit,
	}
	h := &Handler{
		Service:          svc,
		Ontology:         "stream_it",
		AllowAnyOntology: true,
		Auth:             auth.HeaderAuthenticator{},
	}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	// 1. Pull batch as bob (INTERNAL clearance): must receive CloudEvents 1.0 envelopes with secretCode redacted.
	pullBody := []byte(`{"consumerGroup":"cg-worker","limit":10}`)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/v1/ontologies/stream_it/event-subscriptions/shipmentStream/pull", bytes.NewReader(pullBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Actor", "bob")
	req.Header.Set("X-Actor-Clearance", "INTERNAL")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /pull: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /pull HTTP %d: %s", resp.StatusCode, string(raw))
	}
	var pulled eventsub.PullResponse
	if err := json.Unmarshal(raw, &pulled); err != nil {
		t.Fatalf("decode PullResponse: %v", err)
	}
	if len(pulled.Events) != 2 {
		t.Fatalf("pulled events = %d, want 2 (%+v)", len(pulled.Events), pulled)
	}
	if pulled.Events[0].SpecVersion != "1.0" || !strings.HasPrefix(pulled.Events[0].Type, "com.ontology.stream_it.Shipment.") {
		t.Fatalf("invalid CloudEvents 1.0 envelope: %+v", pulled.Events[0])
	}
	props0, _ := pulled.Events[0].Data["properties"].(map[string]any)
	if _, leaked := props0["secretCode"]; leaked {
		t.Fatalf("INTERNAL caller received CONFIDENTIAL secretCode: %+v", props0)
	}

	// 2. Ack cursor monotonically (GREATEST) at first event's outboxId, then verify stale ack does NOT regress.
	firstID := pulled.Events[0].OutboxID
	secondID := pulled.Events[1].OutboxID
	ackReq := func(lastID int64) eventsub.ConsumerCursor {
		b, _ := json.Marshal(map[string]any{"consumerGroup": "cg-worker", "lastOutboxId": lastID, "deliveredCount": 1})
		r, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/v1/ontologies/stream_it/event-subscriptions/shipmentStream/ack", bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Actor", "bob")
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("POST /ack: %v", err)
		}
		defer res.Body.Close()
		rb, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("POST /ack HTTP %d: %s", res.StatusCode, string(rb))
		}
		var cur eventsub.ConsumerCursor
		if err := json.Unmarshal(rb, &cur); err != nil {
			t.Fatalf("decode ConsumerCursor: %v", err)
		}
		return cur
	}
	cur1 := ackReq(firstID)
	if cur1.LastOutboxID != firstID {
		t.Fatalf("acked cursor = %d, want %d", cur1.LastOutboxID, firstID)
	}
	// Attempting to ack with 0 must NOT move cursor backward.
	curStale := ackReq(0)
	if curStale.LastOutboxID != firstID {
		t.Fatalf("cursor regressed on stale ack: got %d, want %d", curStale.LastOutboxID, firstID)
	}

	// 3. Subsequent pull without afterOutboxId resumes strictly after firstID and returns ONLY second event.
	req2, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/v1/ontologies/stream_it/event-subscriptions/shipmentStream/pull", bytes.NewReader(pullBody))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Actor", "bob")
	req2.Header.Set("X-Actor-Clearance", "INTERNAL")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("2nd POST /pull: %v", err)
	}
	raw2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	var pulled2 eventsub.PullResponse
	_ = json.Unmarshal(raw2, &pulled2)
	if len(pulled2.Events) != 1 || pulled2.Events[0].OutboxID != secondID {
		t.Fatalf("expected resumed pull to return only outboxId=%d, got %+v", secondID, pulled2.Events)
	}

	// 4. GET /stream?once=true with Last-Event-ID=firstID emits ": connected" + CloudEvents SSE frame for secondID.
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/ontologies/stream_it/event-subscriptions/shipmentStream/stream?consumerGroup=cg-worker&once=true", nil)
	sseReq.Header.Set("X-Actor", "bob")
	sseReq.Header.Set("X-Actor-Clearance", "INTERNAL")
	sseReq.Header.Set("Last-Event-ID", json.Number(string(bytes.TrimSpace([]byte(strings.TrimSpace(
		func() string {
			b, _ := json.Marshal(firstID)
			return string(b)
		}()))))).String())
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /stream: %v", err)
	}
	sseRaw, _ := io.ReadAll(sseResp.Body)
	sseResp.Body.Close()
	sseText := string(sseRaw)
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(sseText, ": connected") || !strings.Contains(sseText, "SHP-2") || strings.Contains(sseText, "SHP-1") {
		t.Fatalf("unexpected SSE output (HTTP %d): %s", sseResp.StatusCode, sseText)
	}

	// 5. Verify fail-closed EVENT_STREAM_READ entries were written to audit.read_log.
	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM audit.read_log WHERE org_id = 'default' AND ontology = 'stream_it' AND operation = 'EVENT_STREAM_READ'`).Scan(&auditCount); err != nil {
		t.Fatalf("query audit.read_log: %v", err)
	}
	if auditCount < 2 {
		t.Fatalf("expected >= 2 EVENT_STREAM_READ audit rows, got %d", auditCount)
	}
}
