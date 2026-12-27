package graphqlgw

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

type federatedBackend struct {
	fakeBackend
}

func (f *federatedBackend) GetObject(_ context.Context, _ http.Header, typ, pk string) (map[string]any, error) {
	if typ == "Warehouse" && pk == "WH-1" {
		return map[string]any{
			"type":       "Warehouse",
			"pk":         "WH-1",
			"rid":        "ri.supply_ops.Warehouse.WH-1",
			"version":    float64(1),
			"properties": map[string]any{"id": "WH-1", "name": "Shanghai Hub", "costCenterId": "CC-1001"},
		}, nil
	}
	return nil, nil
}

func (f *federatedBackend) LinksAt(ctx context.Context, h http.Header, typ, pk, link string, pageSize int, _ string) (map[string]any, error) {
	return f.Links(ctx, h, typ, pk, link, pageSize)
}

func (f *federatedBackend) Links(_ context.Context, _ http.Header, typ, pk, link string, _ int) (map[string]any, error) {
	if typ == "Warehouse" && pk == "WH-1" && link == "costCenter" {
		return map[string]any{
			"data": []any{
				map[string]any{
					"ontology":   "enterprise_core",
					"type":       "CostCenter",
					"pk":         "CC-1001",
					"rid":        "ri.enterprise_core.CostCenter.CC-1001",
					"version":    float64(2),
					"properties": map[string]any{"id": "CC-1001", "name": "APAC Logistics"},
				},
			},
			"ontologyVersion": float64(1),
		}, nil
	}
	return map[string]any{"data": []any{}}, nil
}

func TestGraphQLFederatedCrossOntologyLink(t *testing.T) {
	coreFiles, d1 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: enterprise_core\n  displayName: Core\n  exports:\n    objectTypes: [CostCenter]\n")},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: CostCenter
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
`)},
	}, "")
	coreOnt, d2 := spec.Compile(coreFiles)
	if append(d1, d2...).HasErrors(false) {
		t.Fatalf("core compile errors: %s", append(d1, d2...))
	}
	coreOnt.Version = 2

	opsFiles, d3 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: supply_ops\n  displayName: Supply Ops\n  imports:\n    - alias: core\n      ontology: enterprise_core\n      minVersion: 1\n")},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Warehouse
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      costCenterId: { type: string }
`)},
		"links.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: warehouseCostCenter
    targetOntology: core
    from: { objectType: Warehouse, apiName: costCenter, cardinality: ONE }
    to: { objectType: CostCenter }
    foreignKey: { on: from, property: costCenterId }
`)},
	}, "")
	opsOnt, d4 := spec.CompileWithOptions(opsFiles, spec.CompileOptions{
		Upstream: map[string]*spec.CompiledOntology{"enterprise_core": coreOnt},
	})
	if append(d3, d4...).HasErrors(false) {
		t.Fatalf("ops compile errors: %s", append(d3, d4...))
	}
	opsOnt.Version = 1

	g := &Gateway{
		Ontologies: fixedOnt{opsOnt},
		Backend:    &federatedBackend{},
		Auth:       auth.HeaderAuthenticator{},
	}

	// Verify schema introspection contains EnterpriseCore_CostCenter and query resolves cross-ontology link.
	qBody, _ := json.Marshal(map[string]any{
		"query": `query { __type(name: "EnterpriseCore_CostCenter") { name fields { name } } warehouse(pk: "WH-1") { pk name costCenter { ontology pk name } } }`,
	})
	req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(qBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Actor", "alice")
	rec := httptest.NewRecorder()
	g.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"EnterpriseCore_CostCenter"`) ||
		!strings.Contains(rec.Body.String(), `"enterprise_core"`) ||
		!strings.Contains(rec.Body.String(), `"APAC Logistics"`) {
		t.Fatalf("unexpected federated GraphQL response: %s", rec.Body.String())
	}
}
