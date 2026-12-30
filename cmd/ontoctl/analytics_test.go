package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGraphProcessAndQuiverAnalyticsCLICommands(t *testing.T) {
	var seenScenarioHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if sc := r.Header.Get("X-Onto-Scenario"); sc != "" {
			seenScenarioHeader = sc
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/graph/analytics":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontologyVersion":        1,
				"algorithms":             []string{"pagerank", "degree", "betweenness", "components"},
				"nodeCount":              3,
				"edgeCount":              2,
				"componentCount":         2,
				"baselineComponentCount": 1,
				"componentSplitDelta":    1,
				"nodes": []map[string]any{
					{"objectType": "Aircraft", "pk": "A-1", "title": "A-1", "totalDegree": 2, "pageRank": 0.5, "betweenness": 1.0, "componentId": 1, "componentSize": 2},
				},
				"components": []map[string]any{{"componentId": 1, "size": 2}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/graph/motifs":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontologyVersion": 1,
				"matchCount":      1,
				"exploredNodes":   4,
				"exploredEdges":   3,
				"paths": []map[string]any{
					{
						"nodes": []map[string]any{
							{"objectType": "Aircraft", "pk": "A-1", "title": "A-1"},
							{"objectType": "WorkOrder", "pk": "WO-1", "title": "WO-1"},
						},
						"edges": []map[string]any{
							{"fromObjectType": "Aircraft", "fromPk": "A-1", "toObjectType": "WorkOrder", "toPk": "WO-1", "linkType": "AircraftWorkOrder", "navName": "workOrders"},
						},
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/process/analyze":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"objectType":      "SalesOrder",
				"stateProperty":   "status",
				"ontologyVersion": 1,
				"summary":         map[string]any{"totalCases": 10, "totalTransitions": 24, "medianCycleSeconds": 3600, "reworkRate": 0.1},
				"stageFunnel": []map[string]any{
					{"stageIndex": 0, "objectType": "SalesOrder", "reachedCases": 10, "conversionFromStart": 1.0, "medianHandoffWaitSeconds": 0},
					{"stageIndex": 1, "objectType": "WorkOrder", "reachedCases": 8, "conversionFromStart": 0.8, "medianHandoffWaitSeconds": 1200},
				},
				"rootCauseAttributions": []map[string]any{
					{"dimension": "region", "value": "APAC", "supportCount": 4, "violationRate": 0.75, "baselineViolationRate": 0.3, "liftRatio": 2.5},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/timeseries/correlate":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontologyVersion":   1,
				"interval":          "1h",
				"alignedPointCount": 48,
				"bestPearsonLag":    2,
				"bestPearson":       0.94,
				"bestSpearmanLag":   2,
				"bestSpearman":      0.91,
				"lags":              []map[string]any{{"lagSteps": 2, "pearson": 0.94, "spearman": 0.91, "overlapCount": 46}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/timeseries/formula":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontologyVersion": 1,
				"series": []map[string]any{
					{
						"alias": "forecast",
						"op":    "forecast",
						"points": []map[string]any{
							{"ts": "2026-06-01T01:00:00Z", "value": 42.5, "forecast": true, "lower95": 39.0, "upper95": 46.0},
						},
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/ontologies/mro/timeseries/events-overlay":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"objectType":      "Aircraft",
				"pk":              "A-1",
				"ontologyVersion": 1,
				"events": []map[string]any{
					{"ts": "2026-06-01T00:30:00Z", "kind": "STATE_TRANSITION", "actor": "alice", "summary": "status: ACTIVE -> AOG"},
				},
			})
		default:
			http.Error(w, "unexpected route: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	run := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		cmd := newRootCmd(&out, &errBuf)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("ontoctl %v failed: %v (stderr=%s)", args, err, errBuf.String())
		}
		return out.String()
	}

	gOut := run("graph", "analytics", "mro", "--query", srv.URL, "--seed", "Aircraft:A-1", "--scenario", "sc_split")
	if !strings.Contains(gOut, "splitDelta=+1") || !strings.Contains(gOut, "A-1") {
		t.Fatalf("unexpected graph analytics output:\n%s", gOut)
	}
	if seenScenarioHeader != "sc_split" {
		t.Fatalf("expected X-Onto-Scenario=sc_split, got %q", seenScenarioHeader)
	}

	mOut := run("graph", "motifs", "mro", "--query", srv.URL, "--hop", "Aircraft:workOrders:WorkOrder")
	if !strings.Contains(mOut, "Aircraft:A-1 -> WorkOrder:WO-1") {
		t.Fatalf("unexpected graph motifs output:\n%s", mOut)
	}

	pOut := run("process", "analyze", "mro", "--query", srv.URL,
		"--stage", "SalesOrder:status",
		"--stage", "WorkOrder:status:workOrders",
		"--root-cause", "region", "--sla-seconds", "3600")
	if !strings.Contains(pOut, "WorkOrder") || !strings.Contains(pOut, "2.50x") {
		t.Fatalf("unexpected process analyze output:\n%s", pOut)
	}

	cOut := run("quiver", "correlate", "mro", "--query", srv.URL,
		"--left", "Aircraft:A-1:temp", "--right", "Aircraft:A-1:vib", "--max-lag", "6")
	if !strings.Contains(cOut, "bestPearson=0.9400") || !strings.Contains(cOut, "lag=2") {
		t.Fatalf("unexpected quiver correlate output:\n%s", cOut)
	}

	fOut := run("quiver", "forecast", "mro", "--query", srv.URL,
		"--series", "Aircraft:A-1:temp", "--method", "holt_winters", "--horizon", "6")
	if !strings.Contains(fOut, "42.50") || !strings.Contains(fOut, "39.00") {
		t.Fatalf("unexpected quiver forecast output:\n%s", fOut)
	}

	eOut := run("quiver", "events-overlay", "mro", "--query", srv.URL,
		"--object-type", "Aircraft", "--pk", "A-1")
	if !strings.Contains(eOut, "STATE_TRANSITION") || !strings.Contains(eOut, "ACTIVE -> AOG") {
		t.Fatalf("unexpected quiver events-overlay output:\n%s", eOut)
	}
}
