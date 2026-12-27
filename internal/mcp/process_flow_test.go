package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
)

func TestMCPProcessFlowAnalyzeToolAndScenarioForwarding(t *testing.T) {
	ont := loadOntology(t)
	tools := BuildTools(ont)
	found := false
	for _, tl := range tools {
		if tl.Name == ToolProcessFlowAnalyze {
			found = true
			if ro, _ := tl.Annotations["readOnlyHint"].(bool); !ro {
				t.Fatalf("expected readOnlyHint=true on %s", ToolProcessFlowAnalyze)
			}
			break
		}
	}
	if !found {
		t.Fatalf("expected tool %q in BuildTools", ToolProcessFlowAnalyze)
	}

	var gotPath, gotScenario string
	var gotBody map[string]any
	qSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotScenario = r.Header.Get("X-Onto-Scenario")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"objectType":"WorkOrder","stateProperty":"status","nodes":[{"state":"OPEN","enteredCount":2,"currentWipCount":1}],"edges":[],"topVariants":[],"summary":{"totalCases":2,"totalTransitions":1,"reworkRate":0,"medianCycleSeconds":600,"scenarioId":"sc-77"}}`))
	}))
	defer qSrv.Close()

	srv := &Server{
		Ontologies: fixedOnt{ont},
		Backend:    &Backend{QueryURL: qSrv.URL, Ontology: ont.APIName},
		Auth:       auth.HeaderAuthenticator{},
	}

	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("X-Actor", "alice")
	p := auth.Principal{ID: "alice", OrgID: "default"}

	// Missing objectType and objectSet returns invalid params.
	if _, perr := srv.callTool(req, ont, p, ToolProcessFlowAnalyze, map[string]any{}, nil, "", nil); perr == nil || perr.Code != CodeInvalidParams {
		t.Fatalf("expected CodeInvalidParams when objectType/objectSet missing, got %+v", perr)
	}

	// Valid call forwards scenarioId via X-Onto-Scenario and strips scenarioId from JSON body.
	res, perr := srv.callTool(req, ont, p, ToolProcessFlowAnalyze, map[string]any{
		"objectType":          "WorkOrder",
		"slaThresholdSeconds": 3600,
		"scenarioId":          "sc-77",
	}, nil, "", nil)
	if perr != nil {
		t.Fatalf("unexpected protoErr: %+v", perr)
	}
	if isErr, _ := res["isError"].(bool); isErr {
		t.Fatalf("expected successful tool result, got %+v", res)
	}
	if gotPath != "/api/v1/ontologies/"+ont.APIName+"/process/analyze" {
		t.Fatalf("unexpected backend path %q", gotPath)
	}
	if gotScenario != "sc-77" {
		t.Fatalf("expected X-Onto-Scenario=sc-77, got %q", gotScenario)
	}
	if _, hasScen := gotBody["scenarioId"]; hasScen {
		t.Fatalf("scenarioId should be forwarded in header, not JSON body: %+v", gotBody)
	}
	if gotBody["objectType"] != "WorkOrder" {
		t.Fatalf("unexpected body: %+v", gotBody)
	}
}
