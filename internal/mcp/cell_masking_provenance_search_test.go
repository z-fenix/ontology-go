package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

func TestMCPProvenancePolymorphicSearchArrayStructAndWhereSchema(t *testing.T) {
	ont := loadOntology(t)
	// Attach an array<struct> function parameter schema check as well.
	tools := BuildTools(ont)
	byName := map[string]Tool{}
	for _, tl := range tools {
		byName[tl.Name] = tl
	}
	for _, reqName := range []string{ToolObjectProvenance, ToolMultiHybridSearch} {
		if _, ok := byName[reqName]; !ok {
			t.Fatalf("expected MCP tool %q in BuildTools", reqName)
		}
	}
	// Verify elemMatch in whereSchema and arrayUnnest in groupByBucketsSchema.
	whereRaw, _ := json.Marshal(whereSchema())
	if !strings.Contains(string(whereRaw), `"elemMatch"`) {
		t.Fatalf("whereSchema missing elemMatch: %s", whereRaw)
	}
	bucketsRaw, _ := json.Marshal(groupByBucketsSchema())
	if !strings.Contains(string(bucketsRaw), `"arrayUnnest"`) {
		t.Fatalf("groupByBucketsSchema missing arrayUnnest: %s", bucketsRaw)
	}
	// Verify array<struct> typeRefSchema emits typed object items.
	arrSchema := typeRefSchema(ont, spec.TypeRef{Base: spec.TArray, Elem: &spec.TypeRef{Base: spec.TStruct}}, "", spec.Constraints{}, map[string]*spec.StructField{
		"sku": {APIName: "sku", Type: spec.TypeRef{Base: spec.TString}, Required: true},
		"qty": {APIName: "qty", Type: spec.TypeRef{Base: spec.TInteger}},
	}, []string{"sku", "qty"})
	arrRaw, _ := json.Marshal(arrSchema)
	if !strings.Contains(string(arrRaw), `"sku"`) || !strings.Contains(string(arrRaw), `"qty"`) {
		t.Fatalf("array<struct> typeRefSchema missing item fields: %s", arrRaw)
	}

	var calls []string
	var lastBody map[string]any
	qSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&lastBody)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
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

	if _, perr := srv.callTool(req, ont, p, ToolObjectProvenance, map[string]any{"objectType": "WorkOrder", "pk": "WO-1"}, nil, "", nil); perr != nil {
		t.Fatalf("get_object_provenance failed: %+v", perr)
	}
	if _, perr := srv.callTool(req, ont, p, ToolMultiHybridSearch, map[string]any{
		"query":       "hydraulic valve",
		"objectTypes": []any{"WorkOrder"},
		"mode":        "hybrid",
		"highlight":   true,
		"pageSize":    5,
	}, nil, "", nil); perr != nil {
		t.Fatalf("multi_hybrid_search failed: %+v", perr)
	}

	if len(calls) != 2 ||
		!strings.HasSuffix(calls[0], "/objects/WorkOrder/WO-1/provenance") ||
		!strings.HasSuffix(calls[1], "/objects/search/hybrid") {
		t.Fatalf("unexpected backend calls: %v", calls)
	}
	if hl, _ := lastBody["highlight"].(bool); !hl {
		t.Fatalf("expected highlight=true forwarded, got %+v", lastBody)
	}
}
