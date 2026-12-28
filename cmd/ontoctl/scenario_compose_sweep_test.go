package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScenarioComposeAndSweepCLICommands(t *testing.T) {
	var lastPath string
	var lastBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		lastBody = nil
		_ = json.NewDecoder(r.Body).Decode(&lastBody)
		switch r.URL.Path {
		case "/api/v1/ontologies/mro/scenarios/compose":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"scenario":          map[string]any{"scenarioId": "ri.scenario.comp-1", "name": "Joint Plan", "status": "OPEN"},
				"sourceScenarioIds": []string{"sc-a", "sc-b"},
				"replayedSteps":     2,
				"resolvedConflicts": 0,
			})
		case "/api/v1/ontologies/mro/scenarios/sweep":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ontology":        "mro",
				"ontologyVersion": 1,
				"actionType":      "adjustPlan",
				"ephemeral":       true,
				"totalVariants":   3,
				"validVariants":   2,
				"variants": []map[string]any{
					{"variantIndex": 0, "name": "adjustPlan [budget=100]", "valid": true, "status": "EPHEMERAL", "isParetoOptimal": true,
						"metrics": []map[string]any{{"metricId": "Plan.cost.sum", "scenarioValue": 100, "delta": -20}}},
					{"variantIndex": 1, "name": "adjustPlan [budget=500]", "valid": false, "status": "INVALID", "violatedCode": "SUBMISSION_CRITERIA_FAILED"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. ontoctl scenario compose with cherry-pick actionRids
	var out bytes.Buffer
	cmd := newScenarioCmd(&out, &out)
	cmd.SetArgs([]string{
		"compose",
		"--action-url", srv.URL,
		"--ontology", "mro",
		"--actor", "alice",
		"--name", "Joint Plan",
		"--source", "sc-a",
		"--source", "sc-b:rid-1,rid-2",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("scenario compose failed: %v", err)
	}
	if lastPath != "/api/v1/ontologies/mro/scenarios/compose" {
		t.Fatalf("unexpected compose path: %s", lastPath)
	}
	srcs := lastBody["sources"].([]any)
	if len(srcs) != 2 || len(srcs[1].(map[string]any)["actionRids"].([]any)) != 2 {
		t.Fatalf("unexpected compose sources payload: %+v", lastBody)
	}
	if !strings.Contains(out.String(), "ri.scenario.comp-1") {
		t.Fatalf("expected composed scenario ID in output: %s", out.String())
	}

	// 2. ontoctl scenario sweep with fixed params, grid axis, metric objective, ephemeral default
	out.Reset()
	cmd2 := newScenarioCmd(&out, &out)
	cmd2.SetArgs([]string{
		"sweep",
		"--action-url", srv.URL,
		"--ontology", "mro",
		"--actor", "alice",
		"--action", "adjustPlan",
		"--param", "plan=P-1",
		"--grid", "budget=100,200,500",
		"--metric", "Plan.cost:sum:minimize",
	})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("scenario sweep failed: %v", err)
	}
	if lastPath != "/api/v1/ontologies/mro/scenarios/sweep" {
		t.Fatalf("unexpected sweep path: %s", lastPath)
	}
	if lastBody["ephemeral"] != true {
		t.Fatalf("expected ephemeral=true by default: %+v", lastBody)
	}
	if !strings.Contains(out.String(), "PARETO") || !strings.Contains(out.String(), "SUBMISSION_CRITERIA_FAILED") {
		t.Fatalf("expected PARETO and boundary status in sweep output:\n%s", out.String())
	}
}
