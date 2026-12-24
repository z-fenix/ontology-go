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

func TestPackageKeygenSignAndVerifyBothProfiles(t *testing.T) {
	tmpDir := t.TempDir()

	for _, tc := range []struct {
		alg        string
		envProfile string
	}{
		{alg: "ed25519"},
		{alg: "sm2-sm3"},
		{alg: "", envProfile: "gm"},
	} {
		name := tc.alg
		if name == "" {
			name = "default_" + tc.envProfile
		}
		t.Run(name, func(t *testing.T) {
			if tc.envProfile != "" {
				t.Setenv("ONTO_CRYPTO_PROFILE", tc.envProfile)
			}
			privPath := filepath.Join(tmpDir, name+".priv.pem")
			pubPath := filepath.Join(tmpDir, name+".pub.pem")
			otherPriv := filepath.Join(tmpDir, name+".other.priv.pem")
			otherPub := filepath.Join(tmpDir, name+".other.pub.pem")
			pkgPath := filepath.Join(tmpDir, name+".ontopkg.tar.gz")
			signedPath := filepath.Join(tmpDir, name+".signed.ontopkg.tar.gz")

			var stdout, stderr bytes.Buffer
			kg := newRootCmd(&stdout, &stderr)
			args := []string{"package", "keygen", "--out-priv", privPath, "--out-pub", pubPath, "--json"}
			if tc.alg != "" {
				args = append(args, "--alg", tc.alg)
			}
			kg.SetArgs(args)
			if err := kg.Execute(); err != nil {
				t.Fatalf("keygen failed: %v stderr=%s", err, stderr.String())
			}
			var kgMeta struct {
				Algorithm string `json:"algorithm"`
				KeyID     string `json:"keyId"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &kgMeta); err != nil {
				t.Fatalf("unmarshal keygen json: %v (%s)", err, stdout.String())
			}
			wantAlg := tc.alg
			if wantAlg == "" {
				wantAlg = "sm2-sm3"
			}
			if kgMeta.Algorithm != wantAlg || kgMeta.KeyID == "" {
				t.Fatalf("unexpected keygen metadata: %+v (want alg=%s)", kgMeta, wantAlg)
			}

			// Generate an unrelated keypair to verify untrusted rejection.
			stdout.Reset()
			stderr.Reset()
			kg2 := newRootCmd(&stdout, &stderr)
			kg2.SetArgs([]string{"package", "keygen", "--alg", wantAlg, "--out-priv", otherPriv, "--out-pub", otherPub})
			if err := kg2.Execute(); err != nil {
				t.Fatalf("other keygen failed: %v", err)
			}

			// Export unsigned archive then sign via `ontoctl package sign`.
			stdout.Reset()
			stderr.Reset()
			exp := newRootCmd(&stdout, &stderr)
			exp.SetArgs([]string{"package", "export", "../../examples/ontology", "--out", pkgPath, "--name", "mro-signed", "--version", "1.0.0"})
			if err := exp.Execute(); err != nil {
				t.Fatalf("export failed: %v stderr=%s", err, stderr.String())
			}

			stdout.Reset()
			stderr.Reset()
			signCmd := newRootCmd(&stdout, &stderr)
			signCmd.SetArgs([]string{"package", "sign", pkgPath, "--key", privPath, "--out", signedPath, "--signed-by", "release-bot"})
			if err := signCmd.Execute(); err != nil {
				t.Fatalf("sign failed: %v stderr=%s", err, stderr.String())
			}
			if !strings.Contains(stdout.String(), wantAlg) || !strings.Contains(stdout.String(), kgMeta.KeyID) {
				t.Fatalf("unexpected sign stdout: %s", stdout.String())
			}

			// Inspect should show signature algorithm and keyId.
			stdout.Reset()
			stderr.Reset()
			insp := newRootCmd(&stdout, &stderr)
			insp.SetArgs([]string{"package", "inspect", signedPath})
			if err := insp.Execute(); err != nil {
				t.Fatalf("inspect failed: %v", err)
			}
			if !strings.Contains(stdout.String(), wantAlg) || !strings.Contains(stdout.String(), kgMeta.KeyID) {
				t.Fatalf("inspect missing signature details:\n%s", stdout.String())
			}

			// Verify with pinned public key succeeds.
			stdout.Reset()
			stderr.Reset()
			ver := newRootCmd(&stdout, &stderr)
			ver.SetArgs([]string{"package", "verify", signedPath, "--pub", pubPath, "--json"})
			if err := ver.Execute(); err != nil {
				t.Fatalf("verify with matching pubkey failed: %v stderr=%s", err, stderr.String())
			}
			if !strings.Contains(stdout.String(), `"status": "VERIFIED"`) || !strings.Contains(stdout.String(), `"trusted": true`) {
				t.Fatalf("unexpected verify json: %s", stdout.String())
			}

			// Verify with unrelated public key fails closed.
			stdout.Reset()
			stderr.Reset()
			verWrong := newRootCmd(&stdout, &stderr)
			verWrong.SetArgs([]string{"package", "verify", signedPath, "--pub", otherPub})
			if err := verWrong.Execute(); err == nil {
				t.Fatalf("expected untrusted pubkey to fail verification, stdout=%s", stdout.String())
			}

			// Export with inline --sign-key also succeeds and verifies.
			inlineSigned := filepath.Join(tmpDir, name+".inline.ontopkg.tar.gz")
			stdout.Reset()
			stderr.Reset()
			expSigned := newRootCmd(&stdout, &stderr)
			expSigned.SetArgs([]string{"package", "export", "../../examples/ontology", "--out", inlineSigned, "--name", "mro-inline", "--version", "1.0.1", "--sign-key", privPath})
			if err := expSigned.Execute(); err != nil {
				t.Fatalf("export --sign-key failed: %v stderr=%s", err, stderr.String())
			}
			stdout.Reset()
			stderr.Reset()
			verInline := newRootCmd(&stdout, &stderr)
			verInline.SetArgs([]string{"package", "verify", inlineSigned, "--pub", pubPath})
			if err := verInline.Execute(); err != nil {
				t.Fatalf("verify inline-signed export failed: %v stderr=%s", err, stderr.String())
			}
		})
	}
}
