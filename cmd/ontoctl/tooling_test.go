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

	"github.com/acme/ontology/internal/spec"
)

func TestValidateWithSchema(t *testing.T) {
	out, err := run("validate", "../../examples/ontology", "--schema")
	if err != nil || !strings.Contains(out, "0 error(s), 0 warning(s)") {
		t.Fatalf("validate --schema: %v\n%s", err, out)
	}
}

// writeOntology writes files into a temporary ontology directory.
func writeOntology(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const tinyOntology = "ontology:\n  apiName: mro\n  connectors: { db: { kind: postgres, dsnRef: \"env://DSN\" } }\n"

func TestValidateSARIF(t *testing.T) {
	dir := writeOntology(t, map[string]string{
		"ontology.yaml": tinyOntology,
		"wo.yaml": "objectType:\n  apiName: WorkOrder\n  primaryKey: id\n  titleProperty: nme\n  properties:\n    id: { type: string, required: true }\n" +
			"  datasource: { connector: db, table: wo }\n",
	})
	out, err := run("validate", dir, "--format", "sarif", "--schema")
	if !errors.Is(err, errFailed) {
		t.Fatalf("expected a failure, got %v", err)
	}
	var log sarifLog
	if err := json.Unmarshal([]byte(out), &log); err != nil {
		t.Fatalf("invalid SARIF: %v\n%s", err, out)
	}
	if log.Version != "2.1.0" || len(log.Runs) != 1 || log.Runs[0].Tool.Driver.Name != "ontoctl" {
		t.Fatalf("log = %+v", log)
	}
	run0 := log.Runs[0]
	var found bool
	for _, r := range run0.Results {
		if r.RuleID != "OT002" {
			continue
		}
		found = true
		loc := r.Locations[0].PhysicalLocation
		if !strings.HasSuffix(loc.ArtifactLocation.URI, "/wo.yaml") || loc.Region.StartLine < 1 || r.Level != "error" {
			t.Errorf("OT002 result = %+v", r)
		}
		if run0.Tool.Driver.Rules[r.RuleIndex].ID != "OT002" {
			t.Errorf("ruleIndex %d points at %s", r.RuleIndex, run0.Tool.Driver.Rules[r.RuleIndex].ID)
		}
	}
	if !found {
		t.Errorf("no OT002 result in %s", out)
	}
}

func TestSARIFFallbackLocation(t *testing.T) {
	log := buildSARIF(spec.Diagnostics{{Code: "G001", Severity: spec.SevError, Message: "missing"}}, "examples/ontology/ontology.yaml")
	loc := log.Runs[0].Results[0].Locations[0].PhysicalLocation
	if loc.ArtifactLocation.URI != "examples/ontology/ontology.yaml" || loc.Region.StartLine != 1 {
		t.Errorf("fallback location = %+v", loc)
	}
	if u := sarifURI("dir with space/a.yaml"); u != "dir%20with%20space/a.yaml" {
		t.Errorf("uri = %s", u)
	}
}

func TestDiffAgainstServer(t *testing.T) {
	isolate(t)
	t.Setenv("ONTO_TOKEN", "srv-token")
	compiled, err := run("export", "../../examples/ontology")
	if err != nil {
		t.Fatal(err)
	}
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(compiled))
	}))
	defer srv.Close()
	out, err := run("diff", "../../examples/ontology", "--against-server", srv.URL, "--version", "4")
	if err != nil {
		t.Fatalf("diff: %v\n%s", err, out)
	}
	if auth != "Bearer srv-token" || path != "/api/v1/ontologies/mro/compiled?version=4" {
		t.Errorf("request auth=%q path=%q", auth, path)
	}
	if strings.Contains(out, "[!]") {
		t.Errorf("identical ontologies must not differ:\n%s", out)
	}
}

func TestDiffAgainstServerWithoutActiveVersion(t *testing.T) {
	isolate(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"errorCode":"NOT_FOUND"}`, http.StatusNotFound)
	}))
	defer srv.Close()
	out, err := run("diff", "../../examples/ontology", "--against-server", srv.URL)
	if err != nil || !strings.Contains(out, "no active version") || !strings.Contains(out, "add_object_type") {
		t.Errorf("diff: %v\n%s", err, out)
	}
}

func TestDiffChecksMigrations(t *testing.T) {
	v1 := writeOntology(t, map[string]string{"ontology.yaml": tinyOntology,
		"wo.yaml": "objectType:\n  apiName: WorkOrder\n  primaryKey: id\n  titleProperty: id\n  properties:\n    id: { type: string, required: true }\n" +
			"    tailNo: string\n  datasource: { connector: db, table: wo }\n"})
	baseline := filepath.Join(t.TempDir(), "v1.json")
	exported, err := run("export", v1)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(baseline, []byte(exported), 0o644); err != nil {
		t.Fatal(err)
	}
	renamed := "objectType:\n  apiName: WorkOrder\n  primaryKey: id\n  titleProperty: id\n  properties:\n    id: { type: string, required: true }\n" +
		"    tailNumber: string\n  datasource: { connector: db, table: wo, columnMapping: { tailNumber: tail_no } }\n"
	v2 := writeOntology(t, map[string]string{"ontology.yaml": tinyOntology, "wo.yaml": renamed,
		"migrations.yaml": "migrations:\n  - { type: renameProperty, objectType: WorkOrder, from: tailNo, to: tailNumber }\n"})
	out, err := run("diff", v2, "--against", baseline)
	if err != nil || !strings.Contains(out, "renameProperty WorkOrder.tailNo -> tailNumber") {
		t.Fatalf("diff with rename: %v\n%s", err, out)
	}

	// A migration that does not match the baseline fails the command (MG001).
	wrong := writeOntology(t, map[string]string{"ontology.yaml": tinyOntology, "wo.yaml": renamed,
		"migrations.yaml": "migrations:\n  - { type: renameProperty, objectType: WorkOrder, from: tailNum, to: tailNumber }\n" +
			"  - { type: dropProperty, objectType: WorkOrder, property: tailNo }\n"})
	out, err = run("diff", wrong, "--against", baseline)
	if !errors.Is(err, errFailed) || !strings.Contains(out, "MG001") {
		t.Errorf("mismatched migration: %v\n%s", err, out)
	}
}

func TestPublishConfirmsDropAllEdits(t *testing.T) {
	isolate(t)
	srv, c := fakeOMS(t, http.StatusCreated, map[string]any{"version": 5, "status": "ACTIVE",
		"migrations": []map[string]any{{"key": "id:reset", "type": "dropAllEdits", "objectType": "WorkOrder", "status": "APPLIED",
			"details": map[string]any{"deleted": 3, "reverted": 7}}}})
	out, err := run("publish", "../../examples/ontology", "--oms", srv.URL, "--git-commit", "abc",
		"--confirm-drop-all-edits", "WorkOrder,Aircraft")
	if err != nil {
		t.Fatalf("publish: %v\n%s", err, out)
	}
	if got := strings.Join(c.body.ConfirmDropAllEdits, ","); got != "WorkOrder,Aircraft" {
		t.Errorf("confirmDropAllEdits = %q", got)
	}
	if !strings.Contains(out, "APPLIED") || !strings.Contains(out, "deleted=3 reverted=7") {
		t.Errorf("output: %s", out)
	}
}

func TestPublishExplainsMissingConfirmation(t *testing.T) {
	isolate(t)
	srv, _ := fakeOMS(t, http.StatusConflict, map[string]any{"errorCode": "MIGRATION_CONFIRMATION_REQUIRED",
		"message": "dropAllEdits permanently discards the user edits of [WorkOrder]",
		"details": map[string]any{"dropAllEdits": []string{"WorkOrder"}}})
	out, err := run("publish", "../../examples/ontology", "--oms", srv.URL, "--git-commit", "abc")
	if !errors.Is(err, errFailed) || !strings.Contains(out, "--confirm-drop-all-edits WorkOrder") {
		t.Errorf("publish: %v\n%s", err, out)
	}
}
