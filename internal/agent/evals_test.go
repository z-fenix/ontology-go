package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

func TestEvalSuiteRunnerAllThreeAssertionFamilies(t *testing.T) {
	rt := NewRuntime(NewMemoryStore(), staticOntSource{sampleLogicOntology()}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})
	ctx := tenant.WithOrg(context.Background(), "default")

	suiteYAML := []byte(`
evalSuite:
  name: mro-triage-regression
  ontology: mro
  targetKind: AIP_LOGIC
  targetName: triageWorkOrder
  promptVersion: v1.0
  cases:
    - id: high-risk-hydraulic
      description: High priority hydraulic leak should triage as HIGH with confidence >= 0.9
      parameters:
        workOrder: WO-100
      toolAssertions:
        mustCall: [objects_get]
        mustNotCall: [action_apply]
        maxCalls: 3
      outputAssertions:
        exact:
          riskLevel: HIGH
        contains:
          actionHint: technician
        range:
          confidence:
            min: 0.85
            max: 1.0
      rubric:
        - name: actionable_hint
          field: actionHint
          op: non_empty
          weight: 0.4
        - name: high_confidence
          field: confidence
          op: gte
          expected: 0.9
          weight: 0.6
      minRubricScore: 0.8
    - id: failing-assertion-case
      description: Intentionally expects LOW when fixture returns HIGH
      parameters:
        workOrder: WO-100
      outputAssertions:
        exact:
          riskLevel: LOW
`)

	suite, err := ParseEvalSuiteYAML(suiteYAML)
	if err != nil {
		t.Fatalf("ParseEvalSuiteYAML: %v", err)
	}
	run, err := rt.RunEvalSuite(ctx, Caller{ID: "alice", OrgID: "default"}, *suite, EvalRunOptions{
		ProviderMode: ProviderModeReplay,
	})
	if err != nil {
		t.Fatalf("RunEvalSuite: %v", err)
	}
	if run.Status != "FAILED" || run.TotalCases != 2 || run.PassedCases != 1 || run.PassRate != 0.5 {
		t.Fatalf("unexpected eval run summary: %+v", run)
	}
	if !run.Results[0].Passed || run.Results[0].Score != 1.0 {
		t.Fatalf("expected case 0 to pass with score 1.0, got %+v", run.Results[0])
	}
	if run.Results[1].Passed || len(run.Results[1].Failures) == 0 {
		t.Fatalf("expected case 1 to fail exact assertion, got %+v", run.Results[1])
	}

	runs, err := rt.Evals.ListRuns(ctx, "mro", "mro-triage-regression", 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected 1 persisted eval run, got %d (err=%v)", len(runs), err)
	}
}

func TestAgentHTTPGovernanceEndpoints(t *testing.T) {
	rt := NewRuntime(NewMemoryStore(), staticOntSource{sampleLogicOntology()}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})
	h := &Handler{Runtime: rt}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	// 1. Live mode with no key -> 503 LLM_PROVIDER_NOT_CONFIGURED.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/agent/logic/mro/triageWorkOrder/execute", bytes.NewBufferString(`{"parameters":{"workOrder":"WO-100"}}`))
	req.Header.Set("X-Actor", "alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 in live mode without key, got %d", resp.StatusCode)
	}

	// 2. Replay mode via header -> 200 OK with X-AI-Provider-Mode: replay.
	req2, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/agent/logic/mro/triageWorkOrder/execute", bytes.NewBufferString(`{"parameters":{"workOrder":"WO-100"}}`))
	req2.Header.Set("X-Actor", "alice")
	req2.Header.Set(HeaderProviderMode, ProviderModeReplay)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || resp2.Header.Get(HeaderProviderMode) != ProviderModeReplay {
		t.Fatalf("expected 200 + replay header, got %d (%q)", resp2.StatusCode, resp2.Header.Get(HeaderProviderMode))
	}

	// 3. Upsert tight quota policy via PUT /quotas -> next logic call returns 429.
	req3, _ := http.NewRequest(http.MethodPut, srv.URL+"/api/v1/agent/quotas", bytes.NewBufferString(`{"scopeKind":"ORG","scopeId":"default","dailyTokenLimit":100,"enabled":true}`))
	req3.Header.Set("X-Actor", "alice")
	req3.Header.Set("X-Actor-Groups", "sys_admin")
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 upsert quota, got %d", resp3.StatusCode)
	}

	req4, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/agent/logic/mro/triageWorkOrder/execute", bytes.NewBufferString(`{"parameters":{"workOrder":"WO-100"}}`))
	req4.Header.Set("X-Actor", "alice")
	req4.Header.Set(HeaderProviderMode, ProviderModeReplay)
	resp4, err := http.DefaultClient.Do(req4)
	if err != nil {
		t.Fatal(err)
	}
	defer resp4.Body.Close()
	if resp4.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 AI_QUOTA_EXCEEDED, got %d", resp4.StatusCode)
	}
	var errPayload map[string]any
	_ = json.NewDecoder(resp4.Body).Decode(&errPayload)
	if errPayload["errorCode"] != "AI_QUOTA_EXCEEDED" {
		t.Fatalf("unexpected error payload: %#v", errPayload)
	}

	// 4. POST /evals/run in live mode without any configured LLM key MUST return 503 LLM_PROVIDER_NOT_CONFIGURED.
	rt2 := NewRuntime(NewMemoryStore(), staticOntSource{sampleLogicOntology()}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})
	h2 := &Handler{Runtime: rt2}
	srv2 := httptest.NewServer(h2.Routes())
	defer srv2.Close()

	liveEvalBody := `{"providerMode":"live","suite":{"name":"live-gate-suite","ontology":"mro","targetKind":"AIP_LOGIC","targetName":"triageWorkOrder","cases":[{"id":"c1","parameters":{"workOrder":"WO-100"}}]}}`
	req5, _ := http.NewRequest(http.MethodPost, srv2.URL+"/api/v1/agent/evals/run", bytes.NewBufferString(liveEvalBody))
	req5.Header.Set("X-Actor", "alice")
	resp5, err := http.DefaultClient.Do(req5)
	if err != nil {
		t.Fatal(err)
	}
	defer resp5.Body.Close()
	if resp5.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 LLM_PROVIDER_NOT_CONFIGURED on live eval run without key, got %d", resp5.StatusCode)
	}
	var evalErr map[string]any
	_ = json.NewDecoder(resp5.Body).Decode(&evalErr)
	if evalErr["errorCode"] != "LLM_PROVIDER_NOT_CONFIGURED" {
		t.Fatalf("expected errorCode LLM_PROVIDER_NOT_CONFIGURED, got %#v", evalErr)
	}
}
