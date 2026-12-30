package graphqlgw

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
)

func TestGraphQLTopologyProcessAndTimeSeriesQueries(t *testing.T) {
	ont := loadOntology(t)
	be := &fakeBackend{}
	gw := &Gateway{
		Ontologies: fixedOnt{ont},
		Backend:    be,
		Auth:       auth.HeaderAuthenticator{},
	}
	handler := gw.Routes()

	runQ := func(query string) map[string]any {
		t.Helper()
		payload, _ := json.Marshal(map[string]any{"query": query})
		req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(string(payload)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", "alice")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		var out struct {
			Data   map[string]any   `json:"data"`
			Errors []map[string]any `json:"errors"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(out.Errors) > 0 {
			t.Fatalf("graphql errors: %+v", out.Errors)
		}
		return out.Data
	}

	d1 := runQ(`{
		graphAnalytics(seeds: [{objectType: "Aircraft", pk: "B-1234"}], maxHops: 3, scenarioId: "scn-1") {
			nodeCount edgeCount componentCount baselineComponentCount componentSplitDelta
			nodes { objectType pk pageRank betweenness totalDegree componentId }
		}
		graphMotifs(hops: [{fromType: "Aircraft", link: "workOrders", toType: "WorkOrder"}], limit: 10) {
			matchCount exploredNodes exploredEdges paths { nodes edges }
		}
		timeseriesCorrelate(
			left: {alias: "a", objectType: "Aircraft", pk: "B-1234", property: "engineEgtSeries"}
			right: {alias: "b", objectType: "Aircraft", pk: "B-1234", property: "engineEgtSeries"}
			maxLagSteps: 6
		) {
			bestPearsonLag bestPearson bestSpearmanLag lags { lagSteps pearson spearman }
		}
		timeseriesEventsOverlay(objectType: "Aircraft", pk: "B-1234") {
			objectType pk events { ts kind property summary }
		}
		processFlow(
			stages: [{objectType: "WorkOrder", stateProperty: "status"}]
			rootCauseDimensions: ["region"]
		) {
			stageFunnel { stageIndex objectType reachedCases conversionFromStart }
			rootCauseAttributions { dimension value liftRatio }
			summary { totalCases p90CycleSeconds p95CycleSeconds violatedCases }
		}
	}`)

	ga := d1["graphAnalytics"].(map[string]any)
	if ga["componentSplitDelta"].(float64) != 1 {
		t.Fatalf("unexpected graphAnalytics: %+v", ga)
	}
	gm := d1["graphMotifs"].(map[string]any)
	if gm["matchCount"].(float64) != 1 {
		t.Fatalf("unexpected graphMotifs: %+v", gm)
	}
	tc := d1["timeseriesCorrelate"].(map[string]any)
	if tc["bestPearsonLag"].(float64) != 3 {
		t.Fatalf("unexpected timeseriesCorrelate: %+v", tc)
	}
	ov := d1["timeseriesEventsOverlay"].(map[string]any)
	if len(ov["events"].([]any)) != 1 {
		t.Fatalf("unexpected timeseriesEventsOverlay: %+v", ov)
	}
	pf := d1["processFlow"].(map[string]any)
	if len(pf["rootCauseAttributions"].([]any)) != 1 || len(pf["stageFunnel"].([]any)) != 1 {
		t.Fatalf("unexpected processFlow: %+v", pf)
	}
	if _, ok := be.lastOp("graphAnalytics"); !ok {
		t.Fatal("expected graphAnalytics backend call")
	}
	if _, ok := be.lastOp("timeseriesCorrelate"); !ok {
		t.Fatal("expected timeseriesCorrelate backend call")
	}
}
