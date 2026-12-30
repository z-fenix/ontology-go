package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
)

func TestMCPTopologyProcessAndTimeSeriesTools(t *testing.T) {
	var seenPaths []string
	var seenScenario string
	qSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.URL.Path)
		if sc := r.Header.Get("X-Onto-Scenario"); sc != "" {
			seenScenario = sc
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "path": r.URL.Path})
	}))
	defer qSrv.Close()

	ont := loadOntology(t)
	srv := &Server{
		Ontologies: fixedOnt{ont},
		Backend:    &Backend{Ontology: ont.APIName, QueryURL: qSrv.URL, ActionURL: qSrv.URL, HTTP: qSrv.Client()},
		Auth:       auth.HeaderAuthenticator{},
	}
	handler := srv.Routes()

	callTool := func(name string, args map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      name,
				"arguments": args,
				"_meta":     map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28"},
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("MCP-Protocol-Version", "2026-07-28")
		req.Header.Set("Mcp-Method", "tools/call")
		req.Header.Set("Mcp-Name", name)
		req.Header.Set("X-Actor", "alice")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", name, w.Code, w.Body.String())
		}
		var resp struct {
			Error  any            `json:"error"`
			Result map[string]any `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s decode: %v", name, err)
		}
		if resp.Error != nil || resp.Result["isError"] == true {
			t.Fatalf("%s failed: %+v", name, resp)
		}
	}

	callTool(ToolGraphAnalytics, map[string]any{
		"seeds":      []any{map[string]any{"objectType": "WorkOrder", "pk": "WO-1"}},
		"maxHops":    3,
		"scenarioId": "scn-topo",
	})
	callTool(ToolGraphMotifs, map[string]any{
		"hops": []any{map[string]any{"fromType": "WorkOrder", "link": "aircraft", "toType": "Aircraft"}},
	})
	callTool(ToolTimeSeriesCorrelate, map[string]any{
		"left":  map[string]any{"objectType": "Aircraft", "pk": "A-1", "property": "egt"},
		"right": map[string]any{"objectType": "Aircraft", "pk": "A-2", "property": "egt"},
	})
	callTool(ToolTimeSeriesEventsOverlay, map[string]any{
		"objectType": "WorkOrder",
		"pk":         "WO-1",
	})
	callTool(ToolProcessFlowAnalyze, map[string]any{
		"stages":              []any{map[string]any{"objectType": "WorkOrder", "stateProperty": "status"}},
		"rootCauseDimensions": []any{"priority"},
	})

	if seenScenario != "scn-topo" {
		t.Fatalf("expected X-Onto-Scenario=scn-topo, got %q", seenScenario)
	}
	wantSuffixes := []string{
		"/graph/analytics",
		"/graph/motifs",
		"/timeseries/correlate",
		"/timeseries/events-overlay",
		"/process/analyze",
	}
	if len(seenPaths) != len(wantSuffixes) {
		t.Fatalf("expected %d backend calls, got %v", len(wantSuffixes), seenPaths)
	}
	for i, suf := range wantSuffixes {
		if !strings.HasSuffix(seenPaths[i], suf) {
			t.Fatalf("call[%d]=%q, want suffix %q", i, seenPaths[i], suf)
		}
	}
}
