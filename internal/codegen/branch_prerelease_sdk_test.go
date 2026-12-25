package codegen

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestBranchPreReleaseSemVerAcrossAllFiveLanguages(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "mro",
		Version: 4,
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {
				APIName:       "WorkOrder",
				PrimaryKey:    "id",
				PropertyOrder: []string{"id", "status"},
				Properties: map[string]*spec.Property{
					"id":     {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
					"status": {APIName: "status", Type: spec.TypeRef{Base: spec.TString}},
				},
			},
		},
	}

	preVer := "1.2.0-branch.feat-triage.v4"
	sub := &SubsetSpec{
		AppID:       "dispatch-portal",
		SDKVersion:  preVer,
		ObjectTypes: []string{"WorkOrder"},
	}
	opts := Options{Subset: sub}

	tsSrc, err := TypeScript(ont, opts)
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	if !strings.Contains(string(tsSrc), `export const SDK_VERSION = "`+preVer+`";`) {
		t.Fatalf("TypeScript missing pre-release SDK_VERSION %q", preVer)
	}

	reactSrc, err := React(ont, opts)
	if err != nil {
		t.Fatalf("React: %v", err)
	}
	if !strings.Contains(string(reactSrc), preVer) {
		t.Fatalf("React missing pre-release SDK_VERSION %q", preVer)
	}

	tarGz, err := ReactPackage(ont, opts)
	if err != nil {
		t.Fatalf("ReactPackage: %v", err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(tarGz))
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	foundPkg := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar: %v", err)
		}
		if strings.HasSuffix(hdr.Name, "package.json") {
			raw, _ := io.ReadAll(tr)
			var pkg struct {
				Version string `json:"version"`
			}
			if err := json.Unmarshal(raw, &pkg); err != nil {
				t.Fatalf("package.json: %v", err)
			}
			if pkg.Version != preVer {
				t.Fatalf("package.json version = %q, want %q", pkg.Version, preVer)
			}
			foundPkg = true
		}
	}
	if !foundPkg {
		t.Fatalf("ReactPackage tarball missing package.json")
	}

	pySrc, err := Python(ont, opts)
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	if !strings.Contains(string(pySrc), `SDK_VERSION = "`+preVer+`"`) {
		t.Fatalf("Python missing pre-release SDK_VERSION %q", preVer)
	}

	javaSrc, err := Java(ont, opts)
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	if !strings.Contains(string(javaSrc), `public static final String SDK_VERSION = "`+preVer+`";`) {
		t.Fatalf("Java missing pre-release SDK_VERSION %q", preVer)
	}

	goSrc, err := Go(ont, opts)
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	if !strings.Contains(string(goSrc), "SDKVersion") || !strings.Contains(string(goSrc), `"`+preVer+`"`) {
		t.Fatalf("Go missing pre-release SDK_VERSION %q", preVer)
	}
}
