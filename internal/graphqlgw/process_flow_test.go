package graphqlgw

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
)

func TestGraphQLProcessFlowQueryAndScenarioForwarding(t *testing.T) {
	ont := loadOntology(t)
	be := &fakeBackend{}
	h := &Gateway{
		Ontologies: fixedOnt{ont},
		Backend:    be,
		Auth:       auth.HeaderAuthenticator{},
	}

	gqlReq := map[string]any{
		"query": `query($sla: Float, $sc: String) {
			processFlow(objectType: "WorkOrder", stateProperty: "status", slaThresholdSeconds: $sla, scenarioId: $sc) {
				objectType
				stateProperty
				nodes { state enteredCount currentWipCount p95DwellSeconds isTerminal }
				edges { fromState toState count ratio isRework }
				topVariants { path caseCount share samplePks }
				summary { totalCases totalTransitions reworkRate medianCycleSeconds scenarioId }
			}
		}`,
		"variables": map[string]any{
			"sla": 3600,
			"sc":  "sc-gql-1",
		},
	}
	raw, _ := json.Marshal(gqlReq)
	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Actor", "alice")
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			ProcessFlow struct {
				ObjectType    string `json:"objectType"`
				StateProperty string `json:"stateProperty"`
				Nodes         []struct {
					State        string `json:"state"`
					EnteredCount int64  `json:"enteredCount"`
					IsTerminal   bool   `json:"isTerminal"`
				} `json:"nodes"`
				Edges []struct {
					FromState string `json:"fromState"`
					ToState   string `json:"toState"`
					Count     int64  `json:"count"`
				} `json:"edges"`
				TopVariants []struct {
					Path      []string `json:"path"`
					SamplePKs []string `json:"samplePks"`
				} `json:"topVariants"`
				Summary struct {
					TotalCases int64  `json:"totalCases"`
					ScenarioID string `json:"scenarioId"`
				} `json:"summary"`
			} `json:"processFlow"`
		} `json:"data"`
		Errors []any `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode graphql response: %v", err)
	}
	if len(resp.Errors) > 0 {
		t.Fatalf("unexpected GraphQL errors: %+v", resp.Errors)
	}
	pf := resp.Data.ProcessFlow
	if pf.ObjectType != "WorkOrder" || pf.StateProperty != "status" || pf.Summary.TotalCases != 4 {
		t.Fatalf("unexpected processFlow payload: %+v", pf)
	}
	if pf.Summary.ScenarioID != "sc-gql-1" {
		t.Fatalf("expected scenarioId=sc-gql-1, got %q", pf.Summary.ScenarioID)
	}
	if len(pf.Nodes) != 2 || len(pf.Edges) != 1 || len(pf.TopVariants) != 1 {
		t.Fatalf("unexpected graph structure: %+v", pf)
	}
	last, ok := be.lastOp("processFlow")
	if !ok || last.scenario != "sc-gql-1" {
		t.Fatalf("expected backend call with scenario=sc-gql-1, got %+v", last)
	}
}
