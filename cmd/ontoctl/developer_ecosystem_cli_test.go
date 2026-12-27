package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSDKGenerateOfflineAppSubsetAndReactPackage(t *testing.T) {
	tmp := t.TempDir()
	manifestPath := filepath.Join(tmp, "dispatch-app.yaml")
	manifest := `application:
  apiName: dispatch-mobile
  sdkVersion: 1.4.0
  oauthClientId: mro-app
  actionTypes: [assignWorkOrder]
`
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	exampleDir := filepath.Clean(filepath.Join("..", "..", "examples", "ontology"))

	// 1. Offline React Hooks single file with --app manifest.yaml.
	reactOut := filepath.Join(tmp, "dispatch-react.ts")
	var stdout, stderr bytes.Buffer
	cmd := newRootCmd(&stdout, &stderr)
	cmd.SetArgs([]string{"sdk", "generate", exampleDir, "--lang", "react", "--app", manifestPath, "-o", reactOut})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("ontoctl sdk generate --lang react: %v (stderr=%s)", err, stderr.String())
	}
	reactBytes, err := os.ReadFile(reactOut)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(reactBytes), "useAssignWorkOrder") || !strings.Contains(string(reactBytes), "useWorkOrderSearch") {
		t.Errorf("generated React SDK missing expected hooks")
	}
	if strings.Contains(string(reactBytes), "useAircraft") {
		t.Errorf("generated React SDK leaked unselected useAircraft")
	}

	// 2. Offline React npm .tar.gz package.
	pkgOut := filepath.Join(tmp, "dispatch-sdk.tar.gz")
	stdout.Reset()
	stderr.Reset()
	cmd2 := newRootCmd(&stdout, &stderr)
	cmd2.SetArgs([]string{"sdk", "generate", exampleDir, "--lang", "react-package", "--app", manifestPath, "-o", pkgOut})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("ontoctl sdk generate --lang react-package: %v", err)
	}
	info, err := os.Stat(pkgOut)
	if err != nil || info.Size() < 512 {
		t.Fatalf("expected non-empty react-package tarball, got info=%v err=%v", info, err)
	}
}

func TestPackageExportWithDepsAndRemoteRegistryCLI(t *testing.T) {
	tmp := t.TempDir()
	exampleDir := filepath.Clean(filepath.Join("..", "..", "examples", "ontology"))
	pkgFile := filepath.Join(tmp, "mro-ext-1.0.0.ontopkg.tar.gz")

	// Export local ontology with --dep SemVer constraint.
	var stdout, stderr bytes.Buffer
	cmd := newRootCmd(&stdout, &stderr)
	cmd.SetArgs([]string{
		"package", "export", exampleDir,
		"--name", "mro-ext",
		"--version", "1.0.0",
		"--dep", "core-assets@^1.0.0",
		"-o", pkgFile,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("package export: %v (stderr=%s)", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "1 deps") {
		t.Errorf("expected 1 deps in export output, got %q", stdout.String())
	}

	// Inspect must print declared dependency.
	stdout.Reset()
	cmdInspect := newRootCmd(&stdout, &stderr)
	cmdInspect.SetArgs([]string{"package", "inspect", pkgFile})
	if err := cmdInspect.Execute(); err != nil {
		t.Fatalf("package inspect: %v", err)
	}
	if !strings.Contains(stdout.String(), "core-assets ^1.0.0") {
		t.Errorf("inspect output missing dependency line:\n%s", stdout.String())
	}

	// Online CLI smoke test against mock OMS server for publish, plan, upgrade, rollback, tree, and sdk apps.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/packages/releases":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "pkgrel_1", "packageName": "mro-ext", "packageVersion": "1.0.0", "checksumSha256": "0123456789abcdef"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/packages/plan":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"targetOntology": "plant_ops",
				"steps": []map[string]any{
					{"packageName": "core-assets", "version": "1.0.0", "action": "INSTALL", "source": "REGISTRY"},
					{"packageName": "mro-ext", "version": "1.0.0", "action": "INSTALL", "source": "ARCHIVE"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/packages/upgrade":
			_ = json.NewEncoder(w).Encode(map[string]any{"action": "UPGRADE", "packageName": "core-assets", "fromVersion": "1.0.0", "toVersion": "1.1.0", "targetOntology": "plant_ops"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/packages/rollback":
			_ = json.NewEncoder(w).Encode(map[string]any{"action": "ROLLBACK", "packageName": "core-assets", "fromVersion": "1.1.0", "toVersion": "1.0.0", "targetOntology": "plant_ops"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/packages":
			_ = json.NewEncoder(w).Encode(map[string]any{"packages": []map[string]any{
				{"packageName": "mro-ext", "packageVersion": "1.0.0", "targetOntology": "plant_ops", "status": "ACTIVE",
					"manifest": map[string]any{"dependencies": []map[string]any{{"name": "core-assets", "versionRange": "^1.0.0"}}}},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/ontologies/mro/sdkApps":
			_ = json.NewEncoder(w).Encode(map[string]any{"applications": []map[string]any{
				{"id": "sdkapp_1", "apiName": "dispatch-mobile", "displayName": "Dispatch Mobile", "latestSdkVersion": "1.0.0", "driftCount": 0, "oauthClientId": "mro-app"},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"package", "publish", pkgFile, "--oms", srv.URL}, "published mro-ext@1.0.0"},
		{[]string{"package", "plan", pkgFile, "--oms", srv.URL, "--target-ontology", "plant_ops"}, "core-assets@1.0.0"},
		{[]string{"package", "upgrade", "core-assets", "--oms", srv.URL, "--target-ontology", "plant_ops", "--version", "1.1.0"}, "UPGRADE core-assets: 1.0.0 -> 1.1.0"},
		{[]string{"package", "rollback", "core-assets", "--oms", srv.URL, "--target-ontology", "plant_ops"}, "ROLLBACK core-assets: 1.1.0 -> 1.0.0"},
		{[]string{"package", "tree", "--oms", srv.URL, "--target-ontology", "plant_ops"}, "core-assets ^1.0.0"},
		{[]string{"sdk", "apps", "list", "--oms", srv.URL, "--ontology", "mro"}, "dispatch-mobile"},
	} {
		stdout.Reset()
		stderr.Reset()
		c := newRootCmd(&stdout, &stderr)
		c.SetArgs(tc.args)
		if err := c.Execute(); err != nil {
			t.Fatalf("ontoctl %v failed: %v (stderr=%s)", tc.args, err, stderr.String())
		}
		if !strings.Contains(stdout.String(), tc.want) {
			t.Errorf("ontoctl %v output = %q, want %q", tc.args, stdout.String(), tc.want)
		}
	}
}

func TestOntoctlSDKGenerateWithBranchFlag(t *testing.T) {
	var gotBranchHdr, gotBodyBranch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBranchHdr = r.Header.Get("X-Onto-Branch")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotBodyBranch, _ = body["branch"].(string)
		w.Header().Set("Content-Type", "text/typescript; charset=utf-8")
		_, _ = w.Write([]byte(`export const SDK_VERSION = "1.2.0-branch.feat-osdk.v3";`))
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	c := newRootCmd(&stdout, &stderr)
	c.SetArgs([]string{
		"sdk", "generate",
		"--oms", srv.URL,
		"--ontology", "mro",
		"--app", "dispatch-portal",
		"--branch", "feat/osdk",
		"--lang", "ts",
	})
	if err := c.Execute(); err != nil {
		t.Fatalf("ontoctl sdk generate --branch failed: %v (stderr=%s)", err, stderr.String())
	}
	if gotBranchHdr != "feat/osdk" || gotBodyBranch != "feat/osdk" {
		t.Fatalf("expected branch feat/osdk in header & body, got hdr=%q body=%q", gotBranchHdr, gotBodyBranch)
	}
	if !strings.Contains(stdout.String(), "1.2.0-branch.feat-osdk.v3") {
		t.Fatalf("unexpected stdout: %s", stdout.String())
	}
}
