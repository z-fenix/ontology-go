package codegen

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func compileCellMaskingProvenanceHybridOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	fs := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: supply
  displayName: Supply Operations
`)},
		"value-types.yaml": {Data: []byte(`
valueTypes:
  - apiName: PressureKPa
    baseType: double
    dimension: pressure
    unit: kPa
`)},
		"iface.yaml": {Data: []byte(`
interfaceTypes:
  - apiName: TrackableItem
    displayName: Trackable Item
    properties:
      code:
        type: string
      entries:
        type: array<struct>
        fields:
          key:
            type: string
            required: true
          qty:
            type: integer
`)},
		"shipment.yaml": {Data: []byte(`
objectTypes:
  - apiName: Shipment
    displayName: Shipment
    primaryKey: shipmentId
    titleProperty: code
    implements:
      - TrackableItem
    search:
      enabled: true
      textFields: [code]
    properties:
      shipmentId:
        type: string
        required: true
      code:
        type: string
        required: true
      contactEmail:
        type: string
        maskingPolicy:
          combine: ANY
          maskMode: EMAIL
          bypassRoles: [security_admin]
          rules:
            - "region == actor.attributes.region"
      region:
        type: string
      pressure:
        type: double
        valueType: PressureKPa
      tags:
        type: array<string>
      entries:
        type: array<struct>
        fields:
          key:
            type: string
            required: true
          qty:
            type: integer
      notesEmbedding:
        type: vector(4)
`)},
		"fn.yaml": {Data: []byte(`
functionTypes:
  - apiName: summarizeEntries
    displayName: Summarize Entries
    parameters:
      items:
        type: array<struct>
        required: true
        fields:
          sku:
            type: string
            required: true
          count:
            type: integer
    output:
      type: array<struct>
      fields:
        sku:
          type: string
          required: true
        total:
          type: integer
    expression: "items"
`)},
	}
	docs, ld := spec.LoadFS(fs, "supply")
	ont, cd := spec.Compile(docs)
	if diags := append(ld, cd...); diags.HasErrors(false) {
		t.Fatalf("Compile errors: %v", diags)
	}
	return ont
}

func TestFiveLanguageSDKArrayStructProvenanceAndPolymorphicHybridSearch(t *testing.T) {
	ont := compileCellMaskingProvenanceHybridOntology(t)

	ts, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	tsStr := string(ts)
	for _, want := range []string{
		"entries: ({ key: string; qty?: number | null })[] | null;",
		"highlights?: Record<string, string[]>",
		"highlight?: boolean",
		"{ elemMatch: { field: F; where: Where<string> } }",
		`"arrayUnnest"`,
		"PropertyProvenance",
		"ObjectProvenanceResponse",
		"getProvenance(",
		"multiObjectHybridSearch(",
		"/objects/search/hybrid",
		"/search/hybrid",
		`this.path(pk, "provenance")`,
	} {
		if !strings.Contains(tsStr, want) {
			t.Fatalf("TypeScript SDK missing %q", want)
		}
	}

	react, err := React(ont, Options{ClientImportPath: "./client"})
	if err != nil {
		t.Fatalf("React: %v", err)
	}
	if !strings.Contains(string(react), "createClient") {
		t.Fatalf("React SDK missing createClient import")
	}

	py, err := Python(ont, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	pyStr := string(py)
	for _, want := range []string{
		"class ShipmentEntriesItem(",
		"entries: Optional[List[ShipmentEntriesItem]] = None",
		"class TrackableItemEntriesItem(",
		"class Fn_SummarizeEntriesItemsItem(",
		"class Fn_SummarizeEntriesOutputItem(",
		"def elem_match(",
		"def array_unnest_bucket(",
		"class PropertyProvenance:",
		"class ObjectProvenanceResponse:",
		"def get_provenance(",
		"def multi_object_hybrid_search(",
		"highlights: Optional[Dict[str, List[str]]] = None",
	} {
		if !strings.Contains(pyStr, want) {
			t.Fatalf("Python SDK missing %q", want)
		}
	}

	goSrc, err := Go(ont, Options{})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	goStr := string(goSrc)
	for _, want := range []string{
		"type ShipmentEntriesItem struct",
		"[]ShipmentEntriesItem",
		"type TrackableItemEntriesItem struct",
		"[]TrackableItemEntriesItem",
		"ItemsItem struct",
		"OutputItem struct",
		"func ElemMatch(",
		"func ArrayUnnestGroupBucket(",
		"type PropertyProvenance struct",
		"type ObjectProvenanceResponse struct",
		"func (s *ObjectSet[P]) Provenance(",
		"func (s *InterfaceSet[P]) HybridSearch(",
		"func (c *Client) MultiObjectHybridSearch(",
		"Highlights map[string][]string",
	} {
		if !strings.Contains(goStr, want) {
			t.Fatalf("Go SDK missing %q", want)
		}
	}

	javaSrc, err := Java(ont, Options{})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	javaStr := string(javaSrc)
	for _, want := range []string{
		"public record ShipmentEntriesItem(",
		"List<ShipmentEntriesItem> entries",
		"Json.typedList(m.get(\"entries\"), ShipmentEntriesItem::fromJson)",
		"public record TrackableItemEntriesItem(",
		"public record Fn_SummarizeEntriesItemsItem(",
		"public record Fn_SummarizeEntriesOutputItem(",
		"public static <F extends Name> Where<F> elemMatch(",
		"public static <F extends Name> GroupBucket<F> arrayUnnest(",
		"public record PropertyProvenance(",
		"public record ObjectProvenanceResponse(",
		"public ObjectProvenanceResponse provenance(String pk)",
		"public SearchResultPage<Map<String, Object>> multiObjectHybridSearch(",
		"Map<String, List<String>> highlights",
	} {
		if !strings.Contains(javaStr, want) {
			t.Fatalf("Java SDK missing %q", want)
		}
	}

	oa, err := OpenAPI(ont, OpenAPIOptions{}, "json")
	if err != nil {
		t.Fatalf("OpenAPI: %v", err)
	}
	oaStr := string(oa)
	for _, want := range []string{
		"elemMatch",
		"\"entries\":",
	} {
		if !strings.Contains(oaStr, want) {
			t.Fatalf("OpenAPI missing %q", want)
		}
	}

	// Compile the generated Go SDK cleanly with `go vet` & `go build`.
	goDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(goDir, "go.mod"), []byte("module supplysdk\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goDir, "supply.go"), goSrc, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "vet", "./...")
	cmd.Dir = goDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated Go SDK `go vet` failed: %v\n%s", err, out)
	}
	cmd = exec.Command("go", "build", "./...")
	cmd.Dir = goDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated Go SDK `go build` failed: %v\n%s", err, out)
	}

	// Strictly compile generated Java 17 SDK when javac 17+ is available.
	javacBin := ""
	for _, cand := range []string{"/opt/homebrew/opt/openjdk@17/bin/javac", "javac"} {
		if p, err := exec.LookPath(cand); err == nil {
			if vOut, vErr := exec.Command(p, "-version").CombinedOutput(); vErr == nil && strings.Contains(string(vOut), "javac ") {
				javacBin = p
				break
			}
		}
	}
	if javacBin != "" {
		javaDir := t.TempDir()
		pkgDir := filepath.Join(javaDir, "com", "acme", "ontology", "supply")
		if err := os.MkdirAll(pkgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		javaFile := filepath.Join(pkgDir, JavaClassName(ont)+".java")
		if err := os.WriteFile(javaFile, javaSrc, 0o600); err != nil {
			t.Fatal(err)
		}
		jcmd := exec.Command(javacBin, "-encoding", "UTF-8", "-Xlint:all", "-Werror", javaFile)
		if out, err := jcmd.CombinedOutput(); err != nil {
			t.Fatalf("generated Java SDK `javac -Xlint:all -Werror` failed: %v\n%s", err, out)
		}
	}

	// Strictly check generated TypeScript SDK when tsc is available.
	tscBin := ""
	for _, cand := range []string{
		filepath.Join("..", "..", "web", "console", "node_modules", ".bin", "tsc"),
		"tsc",
	} {
		if _, err := os.Stat(cand); err == nil {
			tscBin = cand
			break
		}
		if p, err := exec.LookPath(cand); err == nil {
			tscBin = p
			break
		}
	}
	if tscBin != "" {
		tsDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(tsDir, "client.ts"), ts, 0o600); err != nil {
			t.Fatal(err)
		}
		tcmd := exec.Command(tscBin, "--noEmit", "--strict", "--target", "ES2022", "--moduleResolution", "bundler", "--lib", "ES2022,DOM", filepath.Join(tsDir, "client.ts"))
		if out, err := tcmd.CombinedOutput(); err != nil {
			t.Fatalf("generated TypeScript SDK `tsc --strict` failed: %v\n%s", err, out)
		}
	}

	// Strictly check generated Python SDK when mypy or uvx is available.
	if mypyBin, err := exec.LookPath("mypy"); err == nil {
		pyDir := t.TempDir()
		pyFile := filepath.Join(pyDir, "supply.py")
		if err := os.WriteFile(pyFile, py, 0o600); err != nil {
			t.Fatal(err)
		}
		pcmd := exec.Command(mypyBin, "--strict", pyFile)
		if out, err := pcmd.CombinedOutput(); err != nil {
			t.Fatalf("generated Python SDK `mypy --strict` failed: %v\n%s", err, out)
		}
	} else if uvxBin, err := exec.LookPath("uvx"); err == nil {
		pyDir := t.TempDir()
		pyFile := filepath.Join(pyDir, "supply.py")
		if err := os.WriteFile(pyFile, py, 0o600); err != nil {
			t.Fatal(err)
		}
		pcmd := exec.Command(uvxBin, "mypy", "--strict", pyFile)
		if out, err := pcmd.CombinedOutput(); err != nil {
			t.Fatalf("generated Python SDK `uvx mypy --strict` failed: %v\n%s", err, out)
		}
	}
}
