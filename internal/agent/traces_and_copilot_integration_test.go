//go:build integration

package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/agent"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type traceTestOntSource struct{ ont *spec.CompiledOntology }

func (s traceTestOntSource) Active(context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestExecutionTracesPIIRedactionMarkingsReplayAndStrictRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		dsn = os.Getenv("ONTO_DB_DSN")
	}
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN / ONTO_DB_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect PG: %v", err)
	}
	t.Cleanup(pool.Close)

	t.Setenv("ONTO_STRICT_RLS", "true")
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		t.Fatalf("strict RLS unavailable: %v", err)
	}

	// Verify PG 19 ENABLE + FORCE ROW LEVEL SECURITY on both new trace tables.
	for _, tbl := range []string{"execution_trace", "execution_span"} {
		var rlsEnabled, rlsForced bool
		if err := pool.QueryRow(ctx, `
SELECT relrowsecurity, relforcerowsecurity
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'agent' AND c.relname = $1`, tbl).Scan(&rlsEnabled, &rlsForced); err != nil {
			t.Fatalf("inspect agent.%s RLS: %v", tbl, err)
		}
		if !rlsEnabled || !rlsForced {
			t.Fatalf("agent.%s must have ENABLE + FORCE ROW LEVEL SECURITY, got enabled=%v forced=%v", tbl, rlsEnabled, rlsForced)
		}
	}

	const (
		orgA    = "org_trace_a"
		orgB    = "org_trace_b"
		ontName = "trace_demo"
	)
	cleanup := func() {
		for _, org := range []string{orgA, orgB} {
			_, _ = pool.Exec(ctx, `DELETE FROM agent.execution_span WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM agent.execution_trace WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM agent.prompt_version WHERE org_id = $1`, org)
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	// Build a minimal compiled ontology with one AIP Logic function that supports replay fixtures.
	compiled := &spec.CompiledOntology{
		APIName: ontName,
		Version: 1,
		FunctionTypes: map[string]*spec.FunctionType{
			"triageAlert": {
				APIName:     "triageAlert",
				DisplayName: "Triage Alert",
				Kind:        spec.FunctionKindLLM,
				ParamOrder:  []string{"summary"},
				Parameters: map[string]*spec.FunctionParam{
					"summary": {
						APIName:  "summary",
						Required: true,
						Type:     spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TString}},
					},
				},
				Output: spec.FunctionOutput{
					Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TStruct}},
					Fields: map[string]*spec.StructField{
						"severity": {APIName: "severity", Type: spec.TypeRef{Base: spec.TString}, Required: true},
						"action":   {APIName: "action", Type: spec.TypeRef{Base: spec.TString}, Required: true},
					},
				},
				LLM: &spec.LLMFunctionSpec{
					PromptVersion: "v1",
					Model:         spec.LLMModelSpec{Provider: "openai", Name: "gpt-5"},
					Prompt: spec.LLMPromptSpec{
						System:   "Triage operational alerts.",
						Template: "Analyze: {{summary}}",
					},
					ReplayFixtures: []spec.LLMReplayFixture{
						{
							Match: map[string]any{},
							Output: map[string]any{
								"severity": "HIGH",
								"action":   "ESCALATE_TO_CONTROL_TOWER",
							},
							InputTokens:  180,
							OutputTokens: 64,
						},
					},
				},
			},
		},
	}

	// Ensure no live LLM keys are picked up in this test.
	t.Setenv("ONTO_OPENAI_API_KEY", "")
	t.Setenv("ONTO_ANTHROPIC_API_KEY", "")

	store := agent.NewPGStore(pool)
	rt := agent.NewRuntime(store, traceTestOntSource{ont: compiled}, agent.NewProviderRouterFromEnv(), agent.RuntimeConfig{
		AdminGroups: []string{"sys_admin"},
	})
	handler := (&agent.Handler{Runtime: rt}).Routes()

	// 1. Execute AIP Logic in replay mode with PII + credentials in input parameters and CBAC marking.
	ctxA := tenant.WithOrg(ctx, orgA)
	secretCaller := agent.Caller{
		ID:       "alice",
		OrgID:    orgA,
		Groups:   []string{"ops"},
		Markings: []string{"CLASSIFICATION:SECRET"},
	}
	res, err := rt.ExecuteLogic(ctxA, secretCaller, agent.LogicExecuteRequest{
		Ontology:     ontName,
		FunctionName: "triageAlert",
		Parameters: map[string]any{
			"summary":       "Contact 13812345678 / alice.ops@example.com with Bearer eyJhbGciOiJIUzI1NiJ9.payloadpayload.signaturesig and sk-liveSecretKey99887766",
			"authorization": "super-secret-header",
		},
		ProviderMode: agent.ProviderModeReplay,
	})
	if err != nil || res == nil {
		t.Fatalf("ExecuteLogic replay failed: %v", err)
	}

	// 2. Verify raw PostgreSQL rows contain ZERO plaintext phone, email, JWT, API key, or authorization secret.
	var traceID, rawInput, rawSpans string
	if err := tenant.WithTx(ctxA, pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctxA, `SELECT id, input_json::text FROM agent.execution_trace WHERE org_id = $1 AND ontology = $2`, orgA, ontName).Scan(&traceID, &rawInput); err != nil {
			return err
		}
		return tx.QueryRow(ctxA, `SELECT COALESCE(string_agg(input_json::text || output_json::text, ' '), '') FROM agent.execution_span WHERE org_id = $1 AND trace_id = $2`, orgA, traceID).Scan(&rawSpans)
	}); err != nil {
		t.Fatalf("query persisted trace rows: %v", err)
	}
	for _, leaked := range []string{"13812345678", "alice.ops@example.com", "eyJhbGciOiJIUzI1NiJ9", "sk-liveSecretKey99887766", "super-secret-header"} {
		if strings.Contains(rawInput, leaked) || strings.Contains(rawSpans, leaked) {
			t.Fatalf("persisted trace leaked sensitive value %q! input=%s spans=%s", leaked, rawInput, rawSpans)
		}
	}

	doHTTP := func(method, target, actor, org, groups, markings string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, target, rdr)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("X-Actor", actor)
		req.Header.Set(tenant.OrgHeader, org)
		if groups != "" {
			req.Header.Set("X-Actor-Groups", groups)
		}
		if markings != "" {
			req.Header.Set("X-Actor-Markings", markings)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 3. CBAC Markings & Cross-Tenant RLS checks:
	// 3a. Admin in orgA WITHOUT CLASSIFICATION:SECRET marking MUST be denied 403 TRACE_ACCESS_DENIED.
	rec := doHTTP(http.MethodGet, "/api/v1/ontologies/"+ontName+"/traces/"+traceID, "admin_nomark", orgA, "sys_admin", "", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for admin missing CBAC marking, got %d: %s", rec.Code, rec.Body.String())
	}
	// 3b. Cross-tenant caller in orgB MUST get 404 (RLS isolation).
	rec = doHTTP(http.MethodGet, "/api/v1/ontologies/"+ontName+"/traces/"+traceID, "alice", orgB, "sys_admin", "CLASSIFICATION:SECRET", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 across org boundary (RLS), got %d: %s", rec.Code, rec.Body.String())
	}
	// 3c. Owner alice with matching marking retrieves trace + ordered waterfall spans.
	rec = doHTTP(http.MethodGet, "/api/v1/ontologies/"+ontName+"/traces/"+traceID, "alice", orgA, "ops", "CLASSIFICATION:SECRET", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for authorized trace owner, got %d: %s", rec.Code, rec.Body.String())
	}
	var detail agent.TraceDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode trace detail: %v", err)
	}
	if len(detail.Spans) < 3 {
		t.Fatalf("expected >= 3 waterfall spans (PROMPT_RENDER, LLM_CALL, GUARDRAIL), got %d", len(detail.Spans))
	}

	// 4. Replay fail-closed & candidate diff checks:
	// 4a. Default live mode without LLM key MUST return 503 LLM_PROVIDER_NOT_CONFIGURED.
	rec = doHTTP(http.MethodPost, "/api/v1/ontologies/"+ontName+"/traces/"+traceID+"/replay", "alice", orgA, "ops", "CLASSIFICATION:SECRET", map[string]any{
		"model": "claude-sonnet-5-5",
	})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "LLM_PROVIDER_NOT_CONFIGURED") {
		t.Fatalf("expected 503 LLM_PROVIDER_NOT_CONFIGURED on live replay without key, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4b. Create candidate PromptVersion v2 and replay in explicit replay sandbox mode.
	pv, err := rt.DomainGov.UpsertPromptVersion(ctxA, agent.PromptVersion{
		Ontology:       ontName,
		FunctionName:   "triageAlert",
		VersionTag:     "v2-strict",
		SystemPrompt:   "Strictly triage alerts with escalation rationale.",
		PromptTemplate: "Inspect alert: {{summary}}",
		Model:          "claude-sonnet-5-5",
		CreatedBy:      "alice",
	})
	if err != nil {
		t.Fatalf("upsert prompt version: %v", err)
	}
	rec = doHTTP(http.MethodPost, "/api/v1/ontologies/"+ontName+"/traces/"+traceID+"/replay", "alice", orgA, "ops", "CLASSIFICATION:SECRET", map[string]any{
		"promptVersionId": pv.ID,
		"model":           "claude-sonnet-5-5",
		"providerMode":    "replay",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on explicit replay mode, got %d: %s", rec.Code, rec.Body.String())
	}
	var replayOut agent.TraceReplayResult
	if err := json.Unmarshal(rec.Body.Bytes(), &replayOut); err != nil {
		t.Fatalf("decode replay result: %v", err)
	}
	if !replayOut.ReadOnlySandbox || replayOut.CandidateModel != "claude-sonnet-5-5" || replayOut.CandidatePromptVersion != "v2-strict" {
		t.Fatalf("unexpected replay result: %+v", replayOut)
	}
	if replayOut.OutputUnifiedDiff == "" || len(replayOut.SpanDiffs) < 3 {
		t.Fatalf("expected non-empty unified diff and span diffs, got diff=%q spans=%d", replayOut.OutputUnifiedDiff, len(replayOut.SpanDiffs))
	}

	// Ensure replay did NOT pollute agent.execution_trace with duplicate rows.
	listRec := doHTTP(http.MethodGet, "/api/v1/ontologies/"+ontName+"/traces", "alice", orgA, "ops", "CLASSIFICATION:SECRET", nil)
	var listResp struct {
		Traces []agent.ExecutionTrace `json:"traces"`
	}
	_ = json.Unmarshal(listRec.Body.Bytes(), &listResp)
	if len(listResp.Traces) != 1 {
		t.Fatalf("expected exactly 1 persisted trace after replay, got %d", len(listResp.Traces))
	}

	// 5. Copilot generate endpoint guardrails:
	// 5a. Reject main branch with 403 COPILOT_MAIN_BRANCH_FORBIDDEN.
	rec = doHTTP(http.MethodPost, "/api/v1/agent/copilot/generate", "alice", orgA, "ops", "", map[string]any{
		"ontology": ontName, "branch": "main", "prompt": "Add field", "providerMode": "replay",
	})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "COPILOT_MAIN_BRANCH_FORBIDDEN") {
		t.Fatalf("expected 403 COPILOT_MAIN_BRANCH_FORBIDDEN, got %d: %s", rec.Code, rec.Body.String())
	}
	// 5b. Live mode without LLM key MUST return 503 LLM_PROVIDER_NOT_CONFIGURED.
	rec = doHTTP(http.MethodPost, "/api/v1/agent/copilot/generate", "alice", orgA, "ops", "", map[string]any{
		"ontology": ontName, "branch": "feat/copilot", "prompt": "Add priorityNote string field", "providerMode": "live",
	})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "LLM_PROVIDER_NOT_CONFIGURED") {
		t.Fatalf("expected 503 LLM_PROVIDER_NOT_CONFIGURED, got %d: %s", rec.Code, rec.Body.String())
	}
}
