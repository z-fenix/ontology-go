package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/spec"
)

type mapOntSource map[string]*spec.CompiledOntology

func (m mapOntSource) Active(ctx context.Context) (*spec.CompiledOntology, error) {
	ont := omsclient.OntologyFromContext(ctx)
	if ont == "" {
		ont = "mro"
	}
	return m[ont], nil
}

func TestMultiOntologyMCPEndpoint(t *testing.T) {
	ontA := &spec.CompiledOntology{APIName: "alpha", Version: 1, ObjectTypes: map[string]*spec.ObjectType{"Widget": {APIName: "Widget", PrimaryKey: "id", Properties: map[string]*spec.Property{"id": {APIName: "id", Type: spec.TypeRef{Base: spec.TString}}}}}}
	ontB := &spec.CompiledOntology{APIName: "beta", Version: 1, ObjectTypes: map[string]*spec.ObjectType{"Gadget": {APIName: "Gadget", PrimaryKey: "id", Properties: map[string]*spec.Property{"id": {APIName: "id", Type: spec.TypeRef{Base: spec.TString}}}}}}

	var seenPath string
	querySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"Gadget","pk":"G-1","properties":{"id":"G-1"}}`))
	}))
	defer querySrv.Close()

	s := &Server{
		Ontologies: mapOntSource{"alpha": ontA, "beta": ontB},
		Backend:    &Backend{QueryURL: querySrv.URL, ActionURL: querySrv.URL, Ontology: "alpha", HTTP: querySrv.Client()},
		Auth:       auth.HeaderAuthenticator{},
	}
	h := s.Routes()

	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      ToolGet,
			"arguments": map[string]any{"objectType": "Gadget", "pk": "G-1"},
			"_meta":     map[string]any{MetaProtocolVersion: ProtocolVersion},
		},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/beta/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("MCP-Protocol-Version", ProtocolVersion)
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", ToolGet)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if seenPath != "/api/v1/ontologies/beta/objects/Gadget/G-1" {
		t.Fatalf("backend path = %q, want /api/v1/ontologies/beta/objects/Gadget/G-1", seenPath)
	}
}
