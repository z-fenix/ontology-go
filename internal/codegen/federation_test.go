package codegen

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func TestFiveLanguageAndOpenAPICrossOntologyFederation(t *testing.T) {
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

	tsBytes, err := TypeScript(opsOnt, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	if !strings.Contains(string(tsBytes), `export type WarehouseLink = "costCenter";`) {
		t.Errorf("TypeScript SDK missing federated WarehouseLink costCenter entry")
	}

	if _, err := React(opsOnt, Options{}); err != nil {
		t.Fatalf("React: %v", err)
	}

	pyBytes, err := Python(opsOnt, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	if !strings.Contains(string(pyBytes), "links_costCenter") {
		t.Errorf("Python SDK missing federated links_costCenter helper")
	}

	goBytes, err := Go(opsOnt, Options{})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	if !strings.Contains(string(goBytes), "LinksCostCenter") {
		t.Errorf("Go SDK missing federated LinksCostCenter helper")
	}

	javaBytes, err := Java(opsOnt, Options{})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	if !strings.Contains(string(javaBytes), "linksCostCenter") {
		t.Errorf("Java SDK missing federated linksCostCenter helper")
	}

	oapiBytes, err := OpenAPI(opsOnt, OpenAPIOptions{}, "yaml")
	if err != nil {
		t.Fatalf("OpenAPI: %v", err)
	}
	if !strings.Contains(string(oapiBytes), "enterprise_core.CostCenter") {
		t.Errorf("OpenAPI spec missing enterprise_core.CostCenter federated link description")
	}

	// Verify includeFederated & ontology fields across all 5 language OSDK runtimes.
	if !strings.Contains(string(tsBytes), "includeFederated?: boolean") || !strings.Contains(string(tsBytes), "ontology?: string") {
		t.Errorf("TypeScript SDK missing includeFederated or ontology field")
	}
	if !strings.Contains(string(pyBytes), "include_federated: Optional[bool] = None") || !strings.Contains(string(pyBytes), "ontology: Optional[str] = None") {
		t.Errorf("Python SDK missing include_federated or ontology field")
	}
	if !strings.Contains(string(goBytes), `IncludeFederated bool`) || !strings.Contains(string(goBytes), `Ontology       string`) {
		t.Errorf("Go SDK missing IncludeFederated or Ontology field")
	}
	if !strings.Contains(string(javaBytes), "Boolean includeFederated") || !strings.Contains(string(javaBytes), "String ontology") {
		t.Errorf("Java SDK missing includeFederated or ontology field")
	}
}
