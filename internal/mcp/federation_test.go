package mcp

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func TestDescribeIncludesFederationContracts(t *testing.T) {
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

	coreMeta, _ := Describe(coreOnt, "")
	if coreMeta["exports"] == nil {
		t.Fatalf("expected exports in core Describe output: %+v", coreMeta)
	}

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

	meta, text := Describe(opsOnt, "")
	if meta["imports"] == nil {
		t.Fatalf("expected imports in ops Describe output: %+v", meta)
	}
	if !strings.Contains(text, "enterprise_core.CostCenter (one, federated)") {
		t.Fatalf("expected federated link summary in Describe text:\n%s", text)
	}
	ots := meta["objectTypes"].([]map[string]any)
	links := ots[0]["links"].([]map[string]any)
	if len(links) != 1 || links[0]["targetOntology"] != "enterprise_core" {
		t.Fatalf("expected targetOntology=enterprise_core on link metadata, got %+v", links)
	}
}
