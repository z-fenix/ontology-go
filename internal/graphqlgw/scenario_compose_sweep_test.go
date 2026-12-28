package graphqlgw

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGraphQLScenarioComposeSweepAndMaterialize(t *testing.T) {
	ont := loadOntology(t)
	be := &fakeBackend{}
	gw := &Gateway{Ontologies: fixedOnt{ont}, Backend: be}
	handler := gw.Routes()

	exec := func(q string, vars map[string]any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"query": q, "variables": vars})
		req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-token")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if errs, ok := out["errors"].([]any); ok && len(errs) > 0 {
			t.Fatalf("GraphQL errors: %+v", errs)
		}
		return out["data"].(map[string]any)
	}

	d1 := exec(`mutation($sources: JSON!, $res: JSON) {
		composeScenarios(name: "Joint Plan", sources: $sources, conflictResolutions: $res) {
			replayedSteps
			resolvedConflicts
			sourceScenarioIds
			scenario
		}
	}`, map[string]any{
		"sources": []any{
			map[string]any{"scenarioId": "sc-1"},
			map[string]any{"scenarioId": "sc-2", "actionRids": []any{"ri.action.1"}},
		},
		"res": []any{map[string]any{"objectType": "WorkOrder", "pk": "WO-1", "property": "priority", "winnerScenarioId": "sc-2"}},
	})
	comp := d1["composeScenarios"].(map[string]any)
	if comp["replayedSteps"].(float64) != 2 || comp["resolvedConflicts"].(float64) != 1 {
		t.Fatalf("unexpected composeScenarios response: %+v", comp)
	}

	d2 := exec(`query($grid: JSON!) {
		scenarioSweep(actionType: "assignWorkOrder", gridParameters: $grid, ephemeral: true) {
			actionType
			ephemeral
			totalVariants
			validVariants
			variants { variantIndex valid status isParetoOptimal }
		}
	}`, map[string]any{
		"grid": []any{map[string]any{"parameter": "priority", "values": []any{1, 2}}},
	})
	sw := d2["scenarioSweep"].(map[string]any)
	if sw["ephemeral"] != true || sw["totalVariants"].(float64) != 2 {
		t.Fatalf("unexpected scenarioSweep response: %+v", sw)
	}

	d3 := exec(`mutation($params: JSON!) {
		materializeScenarioSweep(name: "Best Variant", actionType: "assignWorkOrder", parameters: $params)
	}`, map[string]any{
		"params": map[string]any{"workOrder": "WO-1", "priority": 1},
	})
	mat := d3["materializeScenarioSweep"].(map[string]any)
	if mat["scenarioId"] != "ri.scenario.swept-1" {
		t.Fatalf("unexpected materializeScenarioSweep response: %+v", mat)
	}
}
