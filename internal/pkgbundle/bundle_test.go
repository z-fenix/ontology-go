package pkgbundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
)

func TestBuildVerifyAndRenderBindings(t *testing.T) {
	files := []FileEntry{
		{
			Path: "ontology.yaml",
			Content: `ontology:
  apiName: supply_chain
  displayName: Supply Chain
  connectors:
    erp_db: { kind: postgres, dsnRef: "vault://erp/prod" }
    telemetry_api: { kind: timeseries_http, baseUrl: "http://telemetry:9100" }
`,
		},
		{
			Path: "objects/order.yaml",
			Content: `objectType:
  apiName: SupplyOrder
  primaryKey: orderId
  properties:
    orderId: { type: string, required: true }
    approverGroup: { type: string, default: "{{binding.approver.leadGroup}}" }
`,
		},
	}

	archive, manifest, err := BuildArchive(BuildOptions{
		Name:      "supply-chain-starter",
		Version:   "2.1.0",
		CreatedBy: "alice",
		Runtimes:  []RuntimeSlot{{Name: "sc_fn", Endpoint: "http://sc-functions:9102"}},
	}, files)
	if err != nil {
		t.Fatalf("BuildArchive: %v", err)
	}
	if manifest.ChecksumSHA256 == "" || len(manifest.Files) != 2 {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}

	// Verify round-trip and SHA-256 verification.
	parsed, err := ReadAndVerifyArchive(archive)
	if err != nil {
		t.Fatalf("ReadAndVerifyArchive: %v", err)
	}
	if parsed.Manifest.Name != "supply-chain-starter" || parsed.Manifest.SourceOntology != "supply_chain" {
		t.Fatalf("unexpected parsed manifest: %+v", parsed.Manifest)
	}

	// Missing required template binding must fail.
	if _, err := RenderBindings(parsed, "tenant_sc", nil); err == nil || !strings.Contains(err.Error(), "approver.leadGroup") {
		t.Fatalf("expected missing required binding error, got %v", err)
	}

	// Render with targetOntology rename + binding overrides.
	rendered, err := RenderBindings(parsed, "tenant_sc", map[string]string{
		"approver.leadGroup":              "ops_reviewers",
		"connector.erp_db.dsnRef":         "vault://tenant-b/erp",
		"connector.telemetry_api.baseUrl": "https://telemetry.tenant-b.internal",
	})
	if err != nil {
		t.Fatalf("RenderBindings: %v", err)
	}
	byPath := map[string]string{}
	for _, f := range rendered {
		byPath[f.Path] = f.Content
	}
	if !strings.Contains(byPath["ontology.yaml"], "apiName: tenant_sc") {
		t.Errorf("expected renamed apiName in ontology.yaml:\n%s", byPath["ontology.yaml"])
	}
	if !strings.Contains(byPath["ontology.yaml"], "vault://tenant-b/erp") {
		t.Errorf("expected overridden connector dsnRef in ontology.yaml:\n%s", byPath["ontology.yaml"])
	}
	if !strings.Contains(byPath["objects/order.yaml"], "ops_reviewers") {
		t.Errorf("expected substituted binding placeholder:\n%s", byPath["objects/order.yaml"])
	}
}

func TestReadAndVerifyRejectsTamperedChecksumAndPathTraversal(t *testing.T) {
	// 1. Path traversal archive must be rejected.
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	_ = tw.WriteHeader(&tar.Header{Name: "../evil.yaml", Mode: 0o644, Size: 3})
	_, _ = tw.Write([]byte("bad"))
	_ = tw.Close()
	_ = gw.Close()
	if _, err := ReadAndVerifyArchive(buf.Bytes()); err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Fatalf("expected path traversal rejection, got %v", err)
	}

	// 2. Tampered file contents after build must fail SHA-256 check.
	archive, _, err := BuildArchive(BuildOptions{Name: "mro-pkg", Version: "1.0.0"}, []FileEntry{
		{Path: "ontology.yaml", Content: "ontology:\n  apiName: mro\n"},
	})
	if err != nil {
		t.Fatalf("BuildArchive: %v", err)
	}
	// Corrupt one entry inside the tar while keeping manifest unchanged.
	gr, _ := gzip.NewReader(bytes.NewReader(archive))
	tr := tar.NewReader(gr)
	var tampered bytes.Buffer
	gw2 := gzip.NewWriter(&tampered)
	tw2 := tar.NewWriter(gw2)
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		var b bytes.Buffer
		_, _ = b.ReadFrom(tr)
		body := b.Bytes()
		if hdr.Name == "files/ontology.yaml" {
			body = []byte("ontology:\n  apiName: hacked\n")
		}
		_ = tw2.WriteHeader(&tar.Header{Name: hdr.Name, Mode: 0o644, Size: int64(len(body))})
		_, _ = tw2.Write(body)
	}
	_ = tw2.Close()
	_ = gw2.Close()
	if _, err := ReadAndVerifyArchive(tampered.Bytes()); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch error, got %v", err)
	}
}
