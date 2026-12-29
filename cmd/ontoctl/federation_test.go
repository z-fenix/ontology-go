package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/spec"
)

func TestValidateWithImportDirs(t *testing.T) {
	tmp := t.TempDir()
	coreDir := filepath.Join(tmp, "core")
	opsDir := filepath.Join(tmp, "ops")
	badOpsDir := filepath.Join(tmp, "bad_ops")
	for _, d := range []string{coreDir, opsDir, badOpsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(coreDir, "ontology.yaml"), []byte(`ontology:
  apiName: enterprise_core
  displayName: Enterprise Core
  exports:
    objectTypes: [CostCenter]
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coreDir, "objects.yaml"), []byte(`objectTypes:
  - apiName: CostCenter
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
  - apiName: PrivateNote
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
`), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(opsDir, "ontology.yaml"), []byte(`ontology:
  apiName: supply_ops
  displayName: Supply Ops
  imports:
    - alias: core
      ontology: enterprise_core
      minVersion: 1
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opsDir, "objects.yaml"), []byte(`objectTypes:
  - apiName: Warehouse
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      costCenterId: { type: string }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opsDir, "links.yaml"), []byte(`linkTypes:
  - apiName: warehouseCostCenter
    targetOntology: core
    from: { objectType: Warehouse, apiName: costCenter, cardinality: ONE }
    to: { objectType: CostCenter }
    foreignKey: { on: from, property: costCenterId }
`), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := run("validate", "--import", coreDir, opsDir)
	if err != nil {
		t.Fatalf("expected validate --import to pass, got %v:\n%s", err, out)
	}
	if !strings.Contains(out, "0 error(s)") {
		t.Fatalf("expected 0 errors, got: %s", out)
	}

	// Referencing unexported PrivateNote must fail with FD001.
	if err := os.WriteFile(filepath.Join(badOpsDir, "ontology.yaml"), []byte(`ontology:
  apiName: bad_ops
  imports:
    - alias: core
      ontology: enterprise_core
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badOpsDir, "objects.yaml"), []byte(`objectTypes:
  - apiName: Warehouse
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      noteId: { type: string }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badOpsDir, "links.yaml"), []byte(`linkTypes:
  - apiName: badNoteLink
    targetOntology: core
    from: { objectType: Warehouse, apiName: note, cardinality: ONE }
    to: { objectType: PrivateNote }
    foreignKey: { on: from, property: noteId }
`), 0o644); err != nil {
		t.Fatal(err)
	}

	badOut, badErr := run("validate", "--import", coreDir, badOpsDir)
	if !errors.Is(badErr, errFailed) || !strings.Contains(badOut, "FD001") {
		t.Fatalf("expected FD001 validation error, got err=%v out=%s", badErr, badOut)
	}
}

func TestFederationDependenciesCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/ontologies/enterprise_core/federation" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(oms.FederationDependenciesResponse{
			Ontology:          "enterprise_core",
			Version:           3,
			Exports:           &spec.OntologyExports{ObjectTypes: []string{"CostCenter"}, ValueTypes: []string{"CostCenterCode"}},
			UpstreamProviders: []oms.OntologyImportRef{},
			DownstreamConsumers: []oms.OntologyImportRef{
				{
					ConsumerOntology: "supply_ops",
					ConsumerVersion:  2,
					ProviderOntology: "enterprise_core",
					Alias:            "core",
					MinVersion:       1,
					ReferencedAssets: oms.ReferencedExportAssets{
						ObjectTypes:              []string{"CostCenter"},
						ReverseLinks:             []spec.ReverseFederationLink{{LinkType: "warehouseCostCenter", ConsumerOntology: "supply_ops", ConsumerObjectType: "Warehouse", ProviderObjectType: "CostCenter", ReverseNavName: "warehouses", Cardinality: spec.CardMany}},
						InterfaceImplementations: map[string][]string{"CostBearing": {"Warehouse"}},
						DerivedDependencies:      []spec.CrossOntologyDerivedRef{{LocalType: "Warehouse", LocalProperty: "ccName", TargetOntology: "enterprise_core", TargetType: "CostCenter", TargetField: "name"}},
					},
				},
			},
		})
	}))
	defer srv.Close()

	tableOut, err := run("federation", "dependencies", "--server", srv.URL, "--ontology", "enterprise_core", "--actor", "alice", "--format", "table")
	if err != nil {
		t.Fatalf("federation dependencies table: %v\n%s", err, tableOut)
	}
	for _, want := range []string{"enterprise_core", "CostCenter", "supply_ops", "objects=CostCenter", "reverseLinks=CostCenter.warehouses->Warehouse(MANY)", "impls=CostBearing:Warehouse", "derivedDeps=1"} {
		if !strings.Contains(tableOut, want) {
			t.Errorf("expected %q in table output:\n%s", want, tableOut)
		}
	}

	jsonOut, err := run("federation", "dependencies", "--server", srv.URL, "--ontology", "enterprise_core", "--actor", "alice", "--format", "json")
	if err != nil {
		t.Fatalf("federation dependencies json: %v\n%s", err, jsonOut)
	}
	var parsed oms.FederationDependenciesResponse
	if err := json.Unmarshal([]byte(jsonOut), &parsed); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, jsonOut)
	}
	if parsed.Version != 3 || len(parsed.DownstreamConsumers) != 1 || parsed.DownstreamConsumers[0].ConsumerOntology != "supply_ops" {
		t.Fatalf("unexpected parsed response: %+v", parsed)
	}

	// Verify ontoctl federation query-interface forwards includeFederated & X-Onto-Target-Branch.
	var gotBody map[string]any
	var gotBranch string
	qSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/ontologies/enterprise_core/interfaces/CostBearing/search" {
			http.NotFound(w, r)
			return
		}
		gotBranch = r.Header.Get("X-Onto-Target-Branch")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ontologyVersion": 3,
			"data": []map[string]any{
				{"ontology": "supply_ops", "type": "Warehouse", "pk": "WH-1", "properties": map[string]any{}},
			},
		})
	}))
	defer qSrv.Close()

	qOut, err := run("federation", "query-interface", "--query-url", qSrv.URL, "--ontology", "enterprise_core", "--interface", "CostBearing", "--target-branch", "supply_ops=feat/v2", "--actor", "alice", "--format", "table")
	if err != nil {
		t.Fatalf("federation query-interface: %v\n%s", err, qOut)
	}
	if gotBody["includeFederated"] != true || gotBranch != "supply_ops=feat/v2" {
		t.Fatalf("unexpected forwarded request: body=%+v branch=%q", gotBody, gotBranch)
	}
	if !strings.Contains(qOut, "supply_ops") || !strings.Contains(qOut, "WH-1") {
		t.Fatalf("unexpected query-interface output:\n%s", qOut)
	}
}
