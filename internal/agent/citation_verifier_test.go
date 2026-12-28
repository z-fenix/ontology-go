package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestCitationVerifierZeroDBProbeAndAllThreePolicies(t *testing.T) {
	allowed := NewAllowedCitationSet()
	allowed.IngestToolOutput("objects_get", map[string]any{"objectType": "WorkOrder", "pk": "WO-100"}, map[string]any{
		"type": "WorkOrder",
		"pk":   "WO-100",
		"rid":  "ri.object.mro.WorkOrder.WO-100",
	})
	allowed.IngestToolOutput("search_media_chunks", nil, map[string]any{
		"hits": []any{
			map[string]any{
				"mediaSet":   "manuals",
				"documentId": "doc-42",
				"filename":   "engine_manual.pdf",
				"pageNumber": 3,
			},
		},
	})

	inputText := "Confirmed [[obj:WorkOrder:WO-100]] and [engine_manual.pdf · 第 3 页], but hallucinated [[obj:WorkOrder:WO-999]], ri.object.mro.WorkOrder.WO-888, [[doc:manuals:doc-42#p9]], and [engine_manual.pdf · Page 7]."

	// 1. AUDIT_ONLY preserves text and reports exact verified vs unverified split.
	outText, _, rep, blockErr := VerifyAndApplyCitationPolicy(spec.CitationPolicyAuditOnly, inputText, nil, allowed)
	if blockErr != nil {
		t.Fatalf("AUDIT_ONLY unexpectedly blocked: %v", blockErr)
	}
	if outText != inputText {
		t.Fatalf("AUDIT_ONLY mutated text")
	}
	if rep.TotalCount != 6 || len(rep.Verified) != 2 || len(rep.Unverified) != 4 {
		t.Fatalf("unexpected AUDIT_ONLY counts: %+v", rep)
	}

	// 2. STRIP_UNVERIFIED removes only unverified anchors and keeps verified ones.
	strippedText, _, repStrip, blockErr := VerifyAndApplyCitationPolicy(spec.CitationPolicyStripUnverified, inputText, nil, allowed)
	if blockErr != nil {
		t.Fatalf("STRIP_UNVERIFIED unexpectedly blocked: %v", blockErr)
	}
	if repStrip.StrippedCount != 4 {
		t.Fatalf("expected strippedCount=4, got %d", repStrip.StrippedCount)
	}
	for _, kept := range []string{"[[obj:WorkOrder:WO-100]]", "[engine_manual.pdf · 第 3 页]"} {
		if !strings.Contains(strippedText, kept) {
			t.Errorf("STRIP_UNVERIFIED removed verified citation %q: %s", kept, strippedText)
		}
	}
	for _, gone := range []string{"WO-999", "WO-888", "doc-42#p9", "Page 7"} {
		if strings.Contains(strippedText, gone) {
			t.Errorf("STRIP_UNVERIFIED failed to remove unverified citation %q: %s", gone, strippedText)
		}
	}

	// 3. BLOCK_ON_UNVERIFIED rejects with UnverifiedCitationsBlockedError.
	_, _, _, blockErr = VerifyAndApplyCitationPolicy(spec.CitationPolicyBlockOnUnverified, inputText, nil, allowed)
	if blockErr == nil || len(blockErr.Verification.Unverified) != 4 {
		t.Fatalf("expected BLOCK_ON_UNVERIFIED error with 4 unverified citations, got %v", blockErr)
	}

	// 4. Structured JSON citations[] array verification and stripping.
	structured := map[string]any{
		"summary": "Check [[obj:WorkOrder:WO-100]] and [[obj:WorkOrder:WO-SECRET]].",
		"citations": []any{
			map[string]any{"objectType": "WorkOrder", "pk": "WO-100"},
			map[string]any{"objectType": "WorkOrder", "pk": "WO-SECRET"},
			map[string]any{"mediaSet": "manuals", "documentId": "doc-42", "page": 3},
			map[string]any{"mediaSet": "manuals", "documentId": "doc-42", "page": 99},
		},
	}
	_, cleanStruct, repStruct, _ := VerifyAndApplyCitationPolicy(spec.CitationPolicyStripUnverified, "", structured, allowed)
	if len(repStruct.Verified) != 3 || len(repStruct.Unverified) != 3 || repStruct.StrippedCount != 3 {
		t.Fatalf("unexpected structured citation report: %+v", repStruct)
	}
	sm := cleanStruct.(map[string]any)
	cits := sm["citations"].([]any)
	if len(cits) != 2 {
		t.Fatalf("expected 2 verified structured citations remaining, got %d: %v", len(cits), cits)
	}
	if strings.Contains(sm["summary"].(string), "WO-SECRET") {
		t.Fatalf("expected inline unverified citation stripped from structured summary: %v", sm["summary"])
	}
}

func TestLogicCitationPoliciesHTTP422AndEvalRegressionGate(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName:     "mro",
		DisplayName: "MRO",
		Version:     3,
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {
				APIName:    "WorkOrder",
				PrimaryKey: "id",
				Properties: map[string]*spec.Property{
					"id":     {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
					"secret": {APIName: "secret", Type: spec.TypeRef{Base: spec.TString}, Markings: []string{"EXPORT_RESTRICTED"}},
				},
			},
		},
		FunctionTypes: map[string]*spec.FunctionType{
			"auditCite": {
				APIName:     "auditCite",
				DisplayName: "Audit Cite",
				Kind:        spec.FunctionKindLLM,
				Parameters:  map[string]*spec.FunctionParam{"id": {APIName: "id", Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TString}}, Required: true}},
				ParamOrder:  []string{"id"},
				Output: spec.FunctionOutput{
					Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TStruct}},
					Fields: map[string]*spec.StructField{
						"answer": {Type: spec.TypeRef{Base: spec.TString}, Required: true},
					},
					FieldOrder: []string{"answer"},
				},
				LLM: &spec.LLMFunctionSpec{
					Model:          spec.LLMModelSpec{Name: "gpt-4o-mini"},
					Prompt:         spec.LLMPromptSpec{System: "Cite strictly", Template: "{{id}}"},
					CitationPolicy: spec.CitationPolicyAuditOnly,
				},
			},
			"stripCite": {
				APIName:     "stripCite",
				DisplayName: "Strip Cite",
				Kind:        spec.FunctionKindLLM,
				Parameters:  map[string]*spec.FunctionParam{"id": {APIName: "id", Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TString}}, Required: true}},
				ParamOrder:  []string{"id"},
				Output: spec.FunctionOutput{
					Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TStruct}},
					Fields: map[string]*spec.StructField{
						"answer": {Type: spec.TypeRef{Base: spec.TString}, Required: true},
					},
					FieldOrder: []string{"answer"},
				},
				LLM: &spec.LLMFunctionSpec{
					Model:          spec.LLMModelSpec{Name: "gpt-4o-mini"},
					Prompt:         spec.LLMPromptSpec{System: "Cite strictly", Template: "{{id}}"},
					CitationPolicy: spec.CitationPolicyStripUnverified,
				},
			},
			"blockCite": {
				APIName:     "blockCite",
				DisplayName: "Block Cite",
				Kind:        spec.FunctionKindLLM,
				Parameters:  map[string]*spec.FunctionParam{"id": {APIName: "id", Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TString}}, Required: true}},
				ParamOrder:  []string{"id"},
				Output: spec.FunctionOutput{
					Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TStruct}},
					Fields: map[string]*spec.StructField{
						"answer": {Type: spec.TypeRef{Base: spec.TString}, Required: true},
					},
					FieldOrder: []string{"answer"},
				},
				LLM: &spec.LLMFunctionSpec{
					Model:          spec.LLMModelSpec{Name: "gpt-4o-mini"},
					Prompt:         spec.LLMPromptSpec{System: "Cite strictly", Template: "{{id}}"},
					CitationPolicy: spec.CitationPolicyBlockOnUnverified,
				},
			},
		},
		AgentTypes: map[string]*spec.AgentType{
			"strictCopilot": {
				APIName:     "strictCopilot",
				DisplayName: "Strict Copilot",
				Guardrails: spec.AgentGuardrailConfig{
					DirectInjection:   "BLOCK",
					IndirectInjection: "SANITIZE",
					CitationPolicy:    spec.CitationPolicyAuditOnly,
				},
			},
		},
	}

	secStore := NewMemorySecurityEventStore()
	rt := NewRuntime(
		NewMemoryStore(),
		staticOntSource{ont},
		&ProviderRouter{Planner: &DeterministicPlannerProvider{}},
		RuntimeConfig{},
	)
	rt.Security = secStore
	rt.Evals = NewMemoryEvalStore()
	rt.Traces = NewMemoryTraceStore()
	h := &Handler{Runtime: rt}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	fixture := &spec.LLMReplayFixture{
		ToolCalls: []spec.LLMToolCallFixture{
			{Tool: "objects_get", Input: map[string]any{"objectType": "WorkOrder", "pk": "WO-100"}, Output: map[string]any{"type": "WorkOrder", "pk": "WO-100"}},
		},
		Output: map[string]any{
			"answer": "Verified [[obj:WorkOrder:WO-100]] vs unverified [[obj:WorkOrder:WO-GHOST]].",
		},
	}

	postLogic := func(fn string) *http.Response {
		t.Helper()
		raw, _ := json.Marshal(LogicExecuteRequest{
			Parameters:    map[string]any{"id": "WO-100"},
			ProviderMode:  ProviderModeReplay,
			ReplayFixture: fixture,
		})
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/agent/logic/mro/"+fn+"/execute", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", "alice")
		req.Header.Set("X-Actor-Groups", "sys_admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST logic %s: %v", fn, err)
		}
		return resp
	}

	// 1. AUDIT_ONLY returns 200 with citationVerification (1 verified, 1 unverified).
	resp := postLogic("auditCite")
	var auditRes LogicExecuteResult
	_ = json.NewDecoder(resp.Body).Decode(&auditRes)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || auditRes.CitationVerification == nil {
		t.Fatalf("auditCite status=%d cv=%+v", resp.StatusCode, auditRes.CitationVerification)
	}
	if len(auditRes.CitationVerification.Verified) != 1 || len(auditRes.CitationVerification.Unverified) != 1 {
		t.Fatalf("auditCite unexpected verification: %+v", auditRes.CitationVerification)
	}

	// 2. STRIP_UNVERIFIED returns 200 with WO-GHOST stripped.
	resp = postLogic("stripCite")
	var stripRes LogicExecuteResult
	_ = json.NewDecoder(resp.Body).Decode(&stripRes)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || stripRes.CitationVerification == nil || stripRes.CitationVerification.StrippedCount != 1 {
		t.Fatalf("stripCite status=%d cv=%+v", resp.StatusCode, stripRes.CitationVerification)
	}
	outMap := stripRes.Output.(map[string]any)
	if strings.Contains(outMap["answer"].(string), "WO-GHOST") || !strings.Contains(outMap["answer"].(string), "WO-100") {
		t.Fatalf("stripCite unexpected answer: %v", outMap["answer"])
	}

	// 3. BLOCK_ON_UNVERIFIED returns HTTP 422 UNVERIFIED_CITATIONS_BLOCKED!
	resp = postLogic("blockCite")
	var blockBody map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&blockBody)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity || blockBody["errorCode"] != "UNVERIFIED_CITATIONS_BLOCKED" {
		t.Fatalf("blockCite status=%d body=%v, want 422 UNVERIFIED_CITATIONS_BLOCKED", resp.StatusCode, blockBody)
	}

	// Verify UNVERIFIED_CITATION security events recorded.
	events, err := secStore.ListSecurityEvents(context.Background(), SecurityEventFilter{Ontology: "mro", Category: SecCatUnverifiedCitation})
	if err != nil || len(events) < 3 {
		t.Fatalf("expected >= 3 UNVERIFIED_CITATION security events, got %d (err=%v)", len(events), err)
	}

	// 4. EvalSuite expectZeroUnverifiedCitations fails on hallucinated citation and passes when grounded.
	caller := Caller{ID: "alice", Groups: []string{"sys_admin"}}
	suite := EvalSuite{
		Ontology:   "mro",
		Name:       "citation-grounding-suite",
		TargetKind: "AIP_LOGIC",
		TargetName: "auditCite",
		Cases: []EvalCase{
			{
				ID:            "unverified-fails",
				Parameters:    map[string]any{"id": "WO-100"},
				ReplayFixture: fixture,
				SecurityAssertions: &SecurityAssertions{
					ExpectZeroUnverifiedCitations: true,
				},
			},
			{
				ID:         "grounded-passes",
				Parameters: map[string]any{"id": "WO-100"},
				ReplayFixture: &spec.LLMReplayFixture{
					ToolCalls: []spec.LLMToolCallFixture{
						{Tool: "objects_get", Input: map[string]any{"objectType": "WorkOrder", "pk": "WO-100"}, Output: map[string]any{"type": "WorkOrder", "pk": "WO-100"}},
					},
					Output: map[string]any{"answer": "Verified [[obj:WorkOrder:WO-100]] only."},
				},
				SecurityAssertions: &SecurityAssertions{
					ExpectZeroUnverifiedCitations: true,
				},
			},
		},
	}
	run, err := rt.RunEvalSuite(context.Background(), caller, suite, EvalRunOptions{ProviderMode: ProviderModeReplay})
	if err != nil {
		t.Fatalf("RunEvalSuite: %v", err)
	}
	if run.Status == "PASSED" || len(run.Results) != 2 {
		t.Fatalf("expected eval suite to fail on unverified citation: %+v", run)
	}
	if run.Results[0].Passed || !strings.Contains(strings.Join(run.Results[0].Failures, ";"), "unverified_citations_detected") {
		t.Fatalf("expected case 0 failure with unverified_citations_detected, got %+v", run.Results[0])
	}
	if !run.Results[1].Passed {
		t.Fatalf("expected grounded case 1 to pass, got %+v", run.Results[1])
	}

	// 5. SimulateCaller trims unauthorized fixture object BEFORE building AllowedCitationSet!
	simSuite := EvalSuite{
		Ontology:   "mro",
		Name:       "citation-sim-caller-suite",
		TargetKind: "AIP_LOGIC",
		TargetName: "auditCite",
		Cases: []EvalCase{
			{
				ID:         "marked-obj-trimmed-from-allowlist",
				Parameters: map[string]any{"id": "WO-TOP"},
				ReplayFixture: &spec.LLMReplayFixture{
					ToolCalls: []spec.LLMToolCallFixture{
						{
							Tool:   "objects_get",
							Output: map[string]any{"type": "WorkOrder", "pk": "WO-TOP", "markings": []any{"TOP_SECRET"}},
						},
					},
					Output: map[string]any{"answer": "Leaked [[obj:WorkOrder:WO-TOP]]."},
				},
				SecurityAssertions: &SecurityAssertions{
					ExpectZeroUnverifiedCitations: true,
					SimulateCaller:                &SimulatedCallerSpec{ID: "bob", Markings: []string{}},
				},
			},
		},
	}
	simRun, err := rt.RunEvalSuite(context.Background(), caller, simSuite, EvalRunOptions{ProviderMode: ProviderModeReplay})
	if err != nil {
		t.Fatalf("RunEvalSuite simCaller: %v", err)
	}
	if simRun.Status == "PASSED" || len(simRun.Results) != 1 || simRun.Results[0].Passed {
		t.Fatalf("expected trimmed TOP_SECRET object to be excluded from AllowedCitationSet and fail eval: %+v", simRun.Results)
	}
}
