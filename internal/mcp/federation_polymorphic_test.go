package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
)

func TestMCPFederatedInterfaceSearchAndAggregateForwardIncludeFederated(t *testing.T) {
	ont := loadOntology(t)
	tools := BuildTools(ont)
	byName := map[string]Tool{}
	for _, tl := range tools {
		byName[tl.Name] = tl
	}
	for _, name := range []string{ToolInterfaceSearch, ToolInterfaceAggregate} {
		raw, _ := json.Marshal(byName[name].InputSchema)
		if !strings.Contains(string(raw), `"includeFederated"`) {
			t.Fatalf("MCP tool %q InputSchema missing includeFederated: %s", name, raw)
		}
	}

	var bodies []map[string]any
	qSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[],"groups":[],"ontologyVersion":1}`))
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

	if _, perr := srv.callTool(req, ont, p, ToolInterfaceSearch, map[string]any{
		"interfaceType":    "StatusTracked",
		"includeFederated": true,
	}, nil, "", nil); perr != nil {
		t.Fatalf("interfaces_search failed: %+v", perr)
	}
	if _, perr := srv.callTool(req, ont, p, ToolInterfaceAggregate, map[string]any{
		"interfaceType":    "StatusTracked",
		"includeFederated": true,
		"metrics":          []any{map[string]any{"op": "count"}},
	}, nil, "", nil); perr != nil {
		t.Fatalf("interfaces_aggregate failed: %+v", perr)
	}
	if len(bodies) != 2 || bodies[0]["includeFederated"] != true || bodies[1]["includeFederated"] != true {
		t.Fatalf("expected includeFederated=true forwarded to both backend calls, got %+v", bodies)
	}
}
