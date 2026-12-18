package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

func TestPackageExportInspectAndImportCLI(t *testing.T) {
	tmpDir := t.TempDir()
	pkgPath := filepath.Join(tmpDir, "mro-test.ontopkg.tar.gz")

	// 1. Export local example ontology directory to .ontopkg.tar.gz.
	var stdout, stderr bytes.Buffer
	root := newRootCmd(&stdout, &stderr)
	root.SetArgs([]string{
		"package", "export", "../../examples/ontology",
		"--out", pkgPath,
		"--name", "aviation-mro",
		"--version", "1.2.3",
	})
	if err := root.Execute(); err != nil {
		t.Fatalf("package export failed: %v stderr=%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "aviation-mro@1.2.3") {
		t.Fatalf("unexpected export stdout: %s", stdout.String())
	}

	// 2. Inspect generated archive and verify SHA-256 checksum & bindings.
	stdout.Reset()
	stderr.Reset()
	root2 := newRootCmd(&stdout, &stderr)
	root2.SetArgs([]string{"package", "inspect", pkgPath})
	if err := root2.Execute(); err != nil {
		t.Fatalf("package inspect failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "VERIFIED") || !strings.Contains(stdout.String(), "connector.mro_db.dsnRef") {
		t.Fatalf("unexpected inspect output:\n%s", stdout.String())
	}

	// 3. Import against a mock OMS HTTP endpoint verifying X-Org-Id, targetOntology, and bindings.
	var gotOrg, gotTarget string
	var gotBindings map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/packages/install" || r.Method != http.MethodPost {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotOrg = r.Header.Get(tenant.OrgHeader)
		var body struct {
			ArchiveBase64  string            `json:"archiveBase64"`
			TargetOntology string            `json:"targetOntology"`
			Bindings       map[string]string `json:"bindings"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if body.ArchiveBase64 == "" {
			t.Errorf("missing archiveBase64")
		}
		gotTarget = body.TargetOntology
		gotBindings = body.Bindings
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"install": map[string]any{
				"id":               "pkg_test123",
				"orgId":            gotOrg,
				"targetOntology":   gotTarget,
				"installedVersion": 1,
			},
			"publish": map[string]any{
				"version": 1,
				"status":  "ACTIVE",
			},
		})
	}))
	defer srv.Close()

	stdout.Reset()
	stderr.Reset()
	root3 := newRootCmd(&stdout, &stderr)
	root3.SetArgs([]string{
		"package", "import", pkgPath,
		"--oms", srv.URL,
		"--org", "tenant_demo",
		"--target-ontology", "mro_tenant_b",
		"--bind", "connector.mro_db.dsnRef=vault://tenant-b/mro",
		"--actor", "alice",
	})
	if err := root3.Execute(); err != nil {
		t.Fatalf("package import failed: %v stderr=%s", err, stderr.String())
	}
	if gotOrg != "tenant_demo" || gotTarget != "mro_tenant_b" || gotBindings["connector.mro_db.dsnRef"] != "vault://tenant-b/mro" {
		t.Fatalf("unexpected import payload: org=%q target=%q bindings=%+v", gotOrg, gotTarget, gotBindings)
	}
	if !strings.Contains(stdout.String(), "pkg_test123") {
		t.Fatalf("unexpected import stdout: %s", stdout.String())
	}
}
