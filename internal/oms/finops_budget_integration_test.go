//go:build integration

package oms

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationFinOpsBudgetsAlertsHardCapAndOverride(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	orgID := "default"
	ontName := "finops_guard_lab"
	pipeID := "pipe_guard_lab"
	cleanup := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM ops.finops_budget_alert WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM ops.finops_budget WHERE org_id = $1 AND name LIKE 'Test Budget%'`, orgID)
		_, _ = pool.Exec(ctx, `DELETE FROM pipeline.run WHERE org_id = $1 AND pipeline_id = $2`, orgID, pipeID)
		_, _ = pool.Exec(ctx, `DELETE FROM pipeline.definition WHERE org_id = $1 AND id = $2`, orgID, pipeID)
	}
	cleanup()
	t.Cleanup(cleanup)

	// Seed a pipeline definition and a completed run consuming 12,000 ms today.
	if _, err := pool.Exec(ctx, `
INSERT INTO pipeline.definition (id, org_id, ontology, api_name, display_name, status, nodes, edges)
VALUES ($1, $2, $3, 'sync_orders', 'Sync Orders', 'ACTIVE', '[]'::jsonb, '[]'::jsonb)
ON CONFLICT (id) DO NOTHING`, pipeID, orgID, ontName); err != nil {
		t.Fatalf("seed pipeline.definition: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO pipeline.run (id, org_id, pipeline_id, ontology, pipeline_name, mode, status, duration_ms, started_at, finished_at)
VALUES ('prun_finops_1', $1, $2, $3, 'sync_orders', 'RUN', 'SUCCEEDED', 12000, now(), now())`,
		orgID, pipeID, ontName); err != nil {
		t.Fatalf("seed pipeline.run: %v", err)
	}

	doReq := func(method, path string, body any) (int, []byte) {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", "alice")
		req.Header.Set("X-Actor-Groups", "sys_admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.Bytes()
	}

	// 1. Create HARD_CAP budget of 10,000 ms for pipeline duration (already exceeded by 12,000 ms).
	code, raw := doReq(http.MethodPost, "/api/v1/finops/budgets", map[string]any{
		"name":            "Test Budget Pipeline Cap",
		"scopeKind":       "PIPELINE",
		"scopeId":         pipeID,
		"period":          "DAILY",
		"metric":          "PIPELINE_DURATION_MS",
		"limitValue":      10000,
		"warnPercent":     80,
		"enforcementMode": "HARD_CAP",
		"enabled":         true,
	})
	if code != http.StatusCreated {
		t.Fatalf("create budget = %d: %s", code, raw)
	}
	var created struct {
		Budget FinOpsBudget `json:"budget"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created.Budget.Status != "BREACHED" || created.Budget.UtilizationRatio < 1.0 {
		t.Fatalf("expected BREACHED budget, got %+v", created.Budget)
	}

	// 2. Evaluate emits 1 BREACH alert; second evaluate is deduplicated (0 new alerts).
	code, raw = doReq(http.MethodPost, "/api/v1/finops/budgets/evaluate", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("evaluate 1 = %d: %s", code, raw)
	}
	var eval1 FinOpsEvaluateResult
	_ = json.Unmarshal(raw, &eval1)
	if eval1.NewAlerts < 1 {
		t.Fatalf("expected >=1 new alert on first evaluation, got %+v", eval1)
	}
	code, raw = doReq(http.MethodPost, "/api/v1/finops/budgets/evaluate", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("evaluate 2 = %d: %s", code, raw)
	}
	var eval2 FinOpsEvaluateResult
	_ = json.Unmarshal(raw, &eval2)
	if eval2.NewAlerts != 0 {
		t.Fatalf("expected deduplicated 0 new alerts on second evaluation, got %+v", eval2)
	}

	// 3. HARD_CAP blocks pipeline trigger with 429 FINOPS_BUDGET_EXCEEDED.
	err := CheckPipelineFinOpsHardCap(tenant.WithOrg(ctx, orgID), pool, ontName, pipeID, "sync_orders")
	if err == nil || apperr.As(err).HTTPStatus != http.StatusTooManyRequests || apperr.As(err).Code != "FINOPS_BUDGET_EXCEEDED" {
		t.Fatalf("expected 429 FINOPS_BUDGET_EXCEEDED, got %v", err)
	}

	// 4. Temporary override without justification fails with 428; valid override raises effectiveLimit and unblocks!
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	code, raw = doReq(http.MethodPut, "/api/v1/finops/budgets/"+created.Budget.ID, map[string]any{
		"overrideLimitValue":    50000,
		"overrideExpiresAt":     future,
		"overrideJustification": "short",
	})
	if code != http.StatusPreconditionRequired {
		t.Fatalf("expected 428 OVERRIDE_JUSTIFICATION_REQUIRED, got %d: %s", code, raw)
	}
	code, raw = doReq(http.MethodPut, "/api/v1/finops/budgets/"+created.Budget.ID, map[string]any{
		"overrideLimitValue":    50000,
		"overrideExpiresAt":     future,
		"overrideJustification": "Emergency month-end reconciliation window approved by FinOps lead",
	})
	if code != http.StatusOK {
		t.Fatalf("apply override = %d: %s", code, raw)
	}
	if err := CheckPipelineFinOpsHardCap(tenant.WithOrg(ctx, orgID), pool, ontName, pipeID, "sync_orders"); err != nil {
		t.Fatalf("expected temporary override to unblock HARD_CAP, got %v", err)
	}
}
