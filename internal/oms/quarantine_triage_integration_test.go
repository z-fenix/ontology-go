//go:build integration

package oms

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
)

const quarantineTriageTypesYAML = `objectTypes:
  - apiName: WorkOrder
    primaryKey: orderId
    titleProperty: orderId
    properties:
      orderId: { type: string, required: true }
      status: { type: string, required: true }
      hours: { type: double }
      costSecret: { type: string, sensitivity: RESTRICTED }
      itarTag: { type: string, markings: [EXPORT_CONTROL:ITAR] }
      dueDate: { type: timestamp }
    stateMachine:
      property: status
      initial: OPEN
      enforceOnSync: BLOCK
      transitions:
        - from: OPEN
          to: IN_PROGRESS
        - from: IN_PROGRESS
          to: CLOSED
      terminalStates: [CLOSED]
    healthChecks:
      numericBounds:
        - property: hours
          min: 0
          max: 500
      crossObjectInvariants:
        - name: dueAfterDispatch
          kind: PROPERTY_COMPARISON
          link: dispatches
          sourceProperty: dueDate
          targetProperty: dispatchedAt
          operator: ">="
  - apiName: Dispatch
    primaryKey: dispatchId
    titleProperty: dispatchId
    properties:
      dispatchId: { type: string, required: true }
      orderId: { type: string, required: true }
      dispatchedAt: { type: timestamp }
`

const quarantineTriageLinksYAML = `linkTypes:
  - apiName: orderDispatch
    from: { objectType: WorkOrder, cardinality: MANY, apiName: dispatches }
    to: { objectType: Dispatch, cardinality: ONE, apiName: order }
    foreignKey: { on: Dispatch, property: orderId }
`

func TestIntegrationQuarantineTriageRedactionReplayDiscardAndSharedMetrics(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	ctx = tenant.WithOrg(ctx, tenant.DefaultOrgID)

	if _, err := svc.Publish(ctx, PublishInput{
		Ontology: "mro",
		Actor:    "alice",
		Files: []SourceFile{
			{Path: "ontology.yaml", Content: ontologyYAML},
			{Path: "objects.yaml", Content: quarantineTriageTypesYAML},
			{Path: "links.yaml", Content: quarantineTriageLinksYAML},
		},
	}); err != nil {
		t.Fatalf("publish ontology: %v %v", err, apperr.As(err).Details)
	}
	ont, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil {
		t.Fatal(err)
	}

	// Clean any leftover quarantine/health rows from earlier test runs in the shared DB.
	_ = tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, _ = tx.Exec(ctx, `DELETE FROM indexer.sync_quarantine WHERE ontology = 'mro'`)
		_, _ = tx.Exec(ctx, `DELETE FROM ops.health_alert WHERE ontology = 'mro'`)
		_, _ = tx.Exec(ctx, `DELETE FROM ops.health_check_result WHERE ontology = 'mro'`)
		return nil
	})

	// Seed an existing WorkOrder WO-1 (OPEN) and a Dispatch D-1 (dispatchedAt = 2026-12-20) to exercise
	// StateMachine transitions and HC006 PROPERTY_COMPARISON SQL pushdown.
	if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		obj := objstore.New(pool)
		if _, err := obj.ApplyEdits(ctx, tx, ont, []objstore.Edit{
			{
				Op:  objstore.OpCreate,
				Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
				Changes: map[string]any{
					"status":     "OPEN",
					"hours":      12.0,
					"costSecret": "TOP-SECRET-99",
					"itarTag":    "ITAR-A1",
					"dueDate":    "2026-12-25T00:00:00Z",
				},
			},
			{
				Op:  objstore.OpCreate,
				Ref: objstore.ObjectRef{Type: "Dispatch", PK: "D-1"},
				Changes: map[string]any{
					"orderId":      "WO-1",
					"dispatchedAt": "2026-12-20T00:00:00Z",
				},
			},
		}); err != nil {
			return err
		}
		// Seed 2 indexer.sync_quarantine rows for WO-1 (illegal OPEN->CLOSED) and WO-2 (to discard).
		if _, err := tx.Exec(ctx, `
INSERT INTO indexer.sync_quarantine
  (id, org_id, ontology, object_type, source_id, row_pk, from_state, to_state, row_payload, failure_reason, status)
VALUES
  ('sq_wo1', $1, 'mro', 'WorkOrder', 'erp', 'WO-1', 'OPEN', 'CLOSED',
   '{"orderId":"WO-1","status":"CLOSED","hours":-5,"costSecret":"TOP-SECRET-99","itarTag":"ITAR-A1","dueDate":"2026-12-10T00:00:00Z"}'::jsonb,
   'invalid state transition OPEN -> CLOSED', 'QUARANTINED'),
  ('sq_wo2', $1, 'mro', 'WorkOrder', 'erp', 'WO-2', '', 'CLOSED',
   '{"orderId":"WO-2","status":"CLOSED","hours":10}'::jsonb,
   'initial state must be OPEN', 'QUARANTINED')`, tenant.DefaultOrgID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"onto-owners"})
	h.SetReadAuditStore(audit.NewPGReadAuditStore(pool))
	router := h.Routes()

	doReq := func(method, path string, body any, clearance, markings string) *httptest.ResponseRecorder {
		var r *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		} else {
			r = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, r)
		req.Header.Set("X-Actor", "steward-1")
		req.Header.Set("X-Actor-Groups", "onto-owners")
		if clearance != "" {
			req.Header.Set("X-Actor-Clearance", clearance)
		}
		if markings != "" {
			req.Header.Set("X-Actor-Markings", markings)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. GET /quarantine masks costSecret (RESTRICTED) and itarTag (ITAR) to "[REDACTED]" and writes audit.read_log.
	rec := doReq(http.MethodGet, "/api/v1/ontologies/mro/quarantine?status=QUARANTINED", nil, "INTERNAL", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /quarantine: %d %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Items []QuarantineTriageItem `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Items) != 2 {
		t.Fatalf("expected 2 quarantined items, got %d", len(listResp.Items))
	}
	var wo1 *QuarantineTriageItem
	for i := range listResp.Items {
		if listResp.Items[i].ID == "sq_wo1" {
			wo1 = &listResp.Items[i]
		}
	}
	if wo1 == nil {
		t.Fatal("sq_wo1 missing from list response")
	}
	if wo1.RowPayload["costSecret"] != "[REDACTED]" || wo1.RowPayload["itarTag"] != "[REDACTED]" {
		t.Fatalf("expected costSecret & itarTag masked to [REDACTED], got %+v", wo1.RowPayload)
	}
	if !slices.Contains(wo1.RedactedFields, "costSecret") || !slices.Contains(wo1.RedactedFields, "itarTag") {
		t.Fatalf("expected redactedFields to include costSecret & itarTag, got %v", wo1.RedactedFields)
	}

	// Verify audit.read_log recorded channel='quarantine_triage'.
	var auditCount int
	if err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT COUNT(*) FROM audit.read_log WHERE org_id = $1 AND ontology = 'mro' AND channel = 'quarantine_triage'`, tenant.DefaultOrgID).Scan(&auditCount)
	}); err != nil {
		t.Fatal(err)
	}
	if auditCount == 0 {
		t.Fatal("expected audit.read_log entry with channel='quarantine_triage'")
	}

	// 2. Replay with bad state / negative hours / violating PROPERTY_COMPARISON (dueDate 2026-12-10 < dispatchedAt 2026-12-20) -> 422.
	recBad := doReq(http.MethodPost, "/api/v1/ontologies/mro/quarantine/sq_wo1/replay", map[string]any{
		"source": "indexer",
		"patch":  map[string]any{"status": "IN_PROGRESS", "hours": 24, "dueDate": "2026-12-10T00:00:00Z"},
	}, "INTERNAL", "")
	if recBad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on PROPERTY_COMPARISON invariant violation, got %d %s", recBad.Code, recBad.Body.String())
	}

	// 3. Valid patch (echoing "[REDACTED]" for protected fields preserves originals!) -> 200 REPLAYED + edits.outbox(source='QUARANTINE_REPLAY').
	recOK := doReq(http.MethodPost, "/api/v1/ontologies/mro/quarantine/sq_wo1/replay", map[string]any{
		"source": "indexer",
		"patch": map[string]any{
			"status":     "IN_PROGRESS",
			"hours":      24,
			"dueDate":    "2026-12-26T00:00:00Z",
			"costSecret": "[REDACTED]",
			"itarTag":    "[REDACTED]",
		},
		"reason": "Fixed state, hours, and dueDate after dispatch",
	}, "INTERNAL", "")
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid replay, got %d %s", recOK.Code, recOK.Body.String())
	}
	var outboxSource string
	if err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT payload->>'source' FROM edits.outbox WHERE org_id = $1 AND ontology = 'mro' AND aggregate = 'WorkOrder' AND aggregate_id = 'WO-1' ORDER BY id DESC LIMIT 1`, tenant.DefaultOrgID).Scan(&outboxSource)
	}); err != nil {
		t.Fatal(err)
	}
	if outboxSource != objstore.OutboxSourceQuarantineReplay {
		t.Fatalf("expected edits.outbox source QUARANTINE_REPLAY, got %q", outboxSource)
	}

	// 4. Discard with <8 char reason -> 400 INVALID_DISCARD_REASON.
	recShort := doReq(http.MethodPost, "/api/v1/ontologies/mro/quarantine/sq_wo2/discard", map[string]any{
		"source": "indexer",
		"reason": "too_sh",
	}, "INTERNAL", "")
	if recShort.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 INVALID_DISCARD_REASON, got %d %s", recShort.Code, recShort.Body.String())
	}

	// 5. Discard with >=8 char reason -> 200 DISCARDED.
	recDisc := doReq(http.MethodPost, "/api/v1/ontologies/mro/quarantine/sq_wo2/discard", map[string]any{
		"source": "indexer",
		"reason": "Confirmed duplicate legacy record from source",
	}, "INTERNAL", "")
	if recDisc.Code != http.StatusOK {
		t.Fatalf("expected 200 DISCARDED, got %d %s", recDisc.Code, recDisc.Body.String())
	}

	// 6. Run Data Health evaluator (PROPERTY_COMPARISON) and RefreshSharedHealthMetrics across strict RLS.
	he := indexer.NewHealthEvaluator(pool)
	rep, err := he.RunOntology(ctx, ont, "WorkOrder")
	if err != nil {
		t.Fatalf("RunOntology health checks: %v", err)
	}
	if rep.OverallStatus != indexer.HealthHealthy {
		t.Fatalf("expected HEALTHY after valid replay, got %s (%+v)", rep.OverallStatus, rep.Objects)
	}
	// Introduce a stale gauge value on a "second replica", then verify RefreshSharedHealthMetrics clears it from PG!
	metrics.SetDataHealthInvariantViolations(tenant.DefaultOrgID, "mro", "WorkOrder", "crossObjectInvariant:dueAfterDispatch", "PROPERTY_COMPARISON", "WARNING", 99)
	metrics.SetQuarantineBacklogRows(tenant.DefaultOrgID, "mro", "indexer", 42)
	if err := indexer.RefreshSharedHealthMetrics(ctx, pool); err != nil {
		t.Fatalf("RefreshSharedHealthMetrics: %v", err)
	}
	if got := testutil.ToFloat64(metrics.DataHealthInvariantViolations.WithLabelValues(tenant.DefaultOrgID, "mro", "WorkOrder", "crossObjectInvariant:dueAfterDispatch", "PROPERTY_COMPARISON", "WARNING")); got != 0 {
		t.Fatalf("expected refreshed invariant violations gauge 0, got %v", got)
	}
	if got := testutil.ToFloat64(metrics.QuarantineBacklogRows.WithLabelValues(tenant.DefaultOrgID, "mro", "indexer")); got != 0 {
		t.Fatalf("expected refreshed quarantine backlog gauge 0, got %v", got)
	}
}
