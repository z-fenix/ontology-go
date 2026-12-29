package graphqlgw

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
)

func TestGraphQLFederatedPolymorphicInterfaceSearchAndAggregate(t *testing.T) {
	ont := loadOntology(t)
	be := &fakeBackend{}
	h := &Gateway{
		Ontologies: fixedOnt{ont},
		Backend:    be,
		Auth:       auth.HeaderAuthenticator{},
	}

	exec := func(query string) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"query": query})
		req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", "alice")
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if errs, _ := resp["errors"].([]any); len(errs) > 0 {
			t.Fatalf("GraphQL errors: %+v", errs)
		}
		data, _ := resp["data"].(map[string]any)
		return data
	}

	// Execute federated interface search & aggregate and confirm includeFederated is forwarded and ontology field is introspectable.
	_ = exec(`query {
		statusTrackedSearch(includeFederated: true, pageSize: 10) {
			data { ontology type pk }
		}
		statusTrackedAggregate(includeFederated: true, metrics: [{ op: COUNT, name: "total" }]) {
			groups { metrics }
		}
		osObj: __type(name: "ObjectSetObject") { fields { name } }
	}`)

	foundSearch := false
	foundAgg := false
	for _, call := range be.calls {
		if call.op == "interfaceSearch" && call.body["includeFederated"] == true {
			foundSearch = true
		}
		if call.op == "interfaceAggregate" && call.body["includeFederated"] == true {
			foundAgg = true
		}
	}
	if !foundSearch || !foundAgg {
		t.Fatalf("expected includeFederated: true forwarded to both interfaceSearch (%v) and interfaceAggregate (%v); calls=%+v",
			foundSearch, foundAgg, be.calls)
	}
}
