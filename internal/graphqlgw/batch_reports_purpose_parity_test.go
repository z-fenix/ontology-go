package graphqlgw

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
)

func TestGraphQLHeterogeneousBatchReportsClarifyEdgeWhereAndPurpose(t *testing.T) {
	ont := loadOntology(t)
	be := &fakeBackend{}
	gw := &Gateway{
		Ontologies: fixedOnt{ont},
		Backend:    be,
		Auth:       auth.HeaderAuthenticator{},
	}
	srv := gw.Routes()

	execGQL := func(query string, vars map[string]any, extraHeaders map[string]string) map[string]any {
		t.Helper()
		payload := map[string]any{"query": query, "variables": vars}
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", "alice")
		req.Header.Set("Authorization", "Bearer tok-alice")
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		rr := httptest.NewRecorder()
		srv.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("graphql HTTP %d: %s", rr.Code, rr.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode graphql response: %v", err)
		}
		if errs, ok := out["errors"].([]any); ok && len(errs) > 0 {
			t.Fatalf("graphql returned errors: %v", errs)
		}
		return out
	}

	// 1. Heterogeneous cross-action applyBatch with {{$batch.<stepId>}} and X-Onto-Purpose forwarding.
	batchOut := execGQL(`
mutation RunBatch($steps: [BatchActionStepInput!]!) {
  applyBatch(requests: $steps, atomic: true)
}`, map[string]any{
		"steps": []map[string]any{
			{"id": "createStep", "actionType": "assignWorkOrder", "parameters": map[string]any{"workOrder": "WO-1", "technician": "tech-1"}},
			{"id": "assignStep", "actionType": "assignWorkOrder", "parameters": map[string]any{"workOrder": "{{$batch.createStep}}", "technician": "tech-2"}},
		},
	}, map[string]string{"X-Onto-Purpose": "MAINTENANCE_OPS"})
	data := batchOut["data"].(map[string]any)
	res := data["applyBatch"].(map[string]any)
	if res["atomic"] != true {
		t.Fatalf("expected atomic=true, got %+v", res)
	}
	lastBatch, ok := be.lastOp("applyHeterogeneousBatch")
	if !ok || lastBatch.body["purpose"] != "MAINTENANCE_OPS" {
		t.Fatalf("expected X-Onto-Purpose forwarded to heterogeneous applyBatch, got %+v", lastBatch)
	}

	// 2. Parameterized report render + generateDossiers.
	repOut := execGQL(`
query Render($params: JSON) {
  renderReport(reportId: "rpt-fleet", parameters: $params)
}`, map[string]any{"params": map[string]any{"region": "EAST"}}, map[string]string{"X-Onto-Purpose": "COMPLIANCE_AUDIT"})
	if repOut["data"].(map[string]any)["renderReport"].(map[string]any)["reportId"] != "rpt-fleet" {
		t.Fatalf("unexpected renderReport output: %+v", repOut)
	}
	lastRep, ok := be.lastOp("renderReport:rpt-fleet")
	if !ok || lastRep.body["purpose"] != "COMPLIANCE_AUDIT" {
		t.Fatalf("expected X-Onto-Purpose forwarded to renderReport, got %+v", lastRep)
	}

	dosOut := execGQL(`
mutation GenDossiers($in: JSON!) {
  generateDossiers(reportId: "rpt-fleet", input: $in)
}`, map[string]any{"in": map[string]any{"mode": "BATCH_ZIP", "items": []any{map[string]any{"parameters": map[string]any{"region": "EAST"}}}}}, nil)
	if dosOut["data"].(map[string]any)["generateDossiers"].(map[string]any)["jobId"] != "dos_1" {
		t.Fatalf("unexpected generateDossiers output: %+v", dosOut)
	}

	// 3. Agent session clarification mutation.
	clrOut := execGQL(`
mutation Clarify($ans: JSON!) {
  clarifyAgentSession(sessionId: "sess-1", clarificationId: "clr-1", answers: $ans, sync: true)
}`, map[string]any{"ans": map[string]any{"priority": "HIGH"}}, nil)
	if clrOut["data"].(map[string]any)["clarifyAgentSession"].(map[string]any)["clarificationAccepted"] != true {
		t.Fatalf("unexpected clarifyAgentSession output: %+v", clrOut)
	}

	// 4. Link traversal with edgeWhere delegates to ObjectSetSearch searchAround.
	_ = execGQL(`
query EdgeFiltered($ew: JSON) {
  workOrder(pk: "WO-1") {
    pk
    aircraft(edgeWhere: $ew) { pk }
  }
}`, map[string]any{"ew": map[string]any{"eq": map[string]any{"field": "role", "value": "PRIMARY"}}}, nil)
	osCall, ok := be.lastOp("objectSetSearch")
	if !ok {
		t.Fatalf("expected edgeWhere link traversal to invoke ObjectSetSearch")
	}
	osDef, _ := osCall.body["objectSet"].(map[string]any)
	sa, _ := osDef["searchAround"].(map[string]any)
	if sa == nil || sa["edgeWhere"] == nil {
		t.Fatalf("expected searchAround.edgeWhere in ObjectSetSearch body, got %+v", osCall.body)
	}
	fromNode, _ := sa["from"].(map[string]any)
	filtNode, _ := fromNode["filter"].(map[string]any)
	whereNode, _ := filtNode["where"].(map[string]any)
	if whereNode == nil || whereNode["eq"] == nil {
		t.Fatalf("expected canonical eq where AST on linkResolver searchAround filter, got %+v", filtNode)
	}
}
