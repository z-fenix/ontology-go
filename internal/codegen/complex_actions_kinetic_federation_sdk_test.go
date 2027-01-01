package codegen

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/spec"
)

func compileComplexFederatedSDKTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	compile := func(files map[string]string, up map[string]*spec.CompiledOntology) *spec.CompiledOntology {
		fsys := fstest.MapFS{}
		for k, v := range files {
			fsys[k] = &fstest.MapFile{Data: []byte(v)}
		}
		loaded, ld := spec.LoadFS(fsys, ".")
		ont, cd := spec.CompileWithOptions(loaded, spec.CompileOptions{Upstream: up})
		all := append(ld, cd...)
		if all.HasErrors(false) {
			t.Fatalf("compile failed: %s", all)
		}
		ont.Version = 1
		return ont
	}

	provider := compile(map[string]string{
		"ontology.yaml": `ontology:
  apiName: core_erp
  exports:
    objectTypes: [Order]
    actionTypes: [escalateOrder]
    functionTypes: [calcRisk]
`,
		"objects.yaml": `objectTypes:
  - apiName: Order
    primaryKey: orderId
    titleProperty: title
    properties:
      orderId: { type: string, required: true }
      title: { type: string, required: true }
      priority: string
      amount: double
`,
		"actions.yaml": `actionTypes:
  - apiName: escalateOrder
    description: Escalate ERP order
    parameters:
      order: { type: "objectRef<Order>", required: true }
      priority: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            priority: "{{priority}}"
    ai: { exposeToAgents: true }
`,
		"functions.yaml": `functionTypes:
  - apiName: calcRisk
    description: Compute ERP order risk
    parameters:
      order: { type: "objectRef<Order>", required: true }
    output: { type: double }
    expression: "order.amount * 0.1"
    ai: { exposeToAgents: true }
`,
	}, nil)

	return compile(map[string]string{
		"ontology.yaml": `ontology:
  apiName: field_ops
  imports:
    - alias: core
      ontology: core_erp
      minVersion: 1
`,
		"objects.yaml": `objectTypes:
  - apiName: Site
    primaryKey: siteId
    titleProperty: name
    properties:
      siteId: { type: string, required: true }
      name: { type: string, required: true }
      coords: geopoint
      boundary: geoshape
      tags: array<string>
      address:
        type: struct
        fields:
          city: { type: string, required: true }
          geo:
            type: struct
            fields:
              zone: string
      checkpoints:
        type: array<struct>
        fields:
          label: { type: string, required: true }
          point: geopoint
`,
		"actions.yaml": `actionTypes:
  - apiName: registerSite
    description: Register field site with complex and spatial parameters
    parameters:
      siteId: { type: string, required: true }
      name: { type: string, required: true }
      coords: { type: geopoint, required: true }
      boundary: { type: geoshape }
      tags: { type: array<string> }
      address:
        type: struct
        required: true
        fields:
          city: { type: string, required: true }
          geo:
            type: struct
            fields:
              zone: string
      checkpoints:
        type: array<struct>
        fields:
          label: { type: string, required: true }
          point: geopoint
    rules:
      - createObject:
          objectType: Site
          set:
            siteId: "{{siteId}}"
            name: "{{name}}"
            coords: "{{coords}}"
            boundary: "{{boundary}}"
            tags: "{{tags}}"
            address: "{{address}}"
            checkpoints: "{{checkpoints}}"
    ai: { exposeToAgents: true }
`,
	}, map[string]*spec.CompiledOntology{"core_erp": provider})
}

func TestComplexParamsAndKineticFederationFiveOSDKParity(t *testing.T) {
	ont := compileComplexFederatedSDKTestOntology(t)

	// 1. OpenAPI
	oasBytes, err := OpenAPI(ont, OpenAPIOptions{}, "yaml")
	if err != nil {
		t.Fatalf("OpenAPI: %v", err)
	}
	oas := string(oasBytes)
	for _, want := range []string{"maxItems: 1000", "core.escalateOrder", "core.calcRisk", "checkpoints:", "boundary:"} {
		if !strings.Contains(oas, want) {
			t.Fatalf("OpenAPI missing %q", want)
		}
	}

	// 2. TypeScript + React (bracket access for dotted federated names)
	tsBytes, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	ts := string(tsBytes)
	for _, want := range []string{"GeoPoint", "GeoShape", `"core.escalateOrder"`, `"core.calcRisk"`, "city: string"} {
		if !strings.Contains(ts, want) {
			t.Fatalf("TypeScript OSDK missing %q", want)
		}
	}
	reactBytes, err := React(ont, Options{})
	if err != nil {
		t.Fatalf("React: %v", err)
	}
	reactSrc := string(reactBytes)
	if strings.Contains(reactSrc, `c.actions."core.escalateOrder"`) || strings.Contains(reactSrc, `c.functions."core.calcRisk"`) {
		t.Fatalf("React OSDK emitted invalid dotted quoted access")
	}
	if !strings.Contains(reactSrc, `c.actions["core.escalateOrder"]`) || !strings.Contains(reactSrc, `c.functions["core.calcRisk"]`) {
		t.Fatalf("React OSDK missing bracket property access for federated names")
	}

	// 2b. Strict tsc --noEmit on React + TS package when web/console/node_modules/.bin/tsc is installed.
	if root, err := filepath.Abs(filepath.Join("..", "..")); err == nil {
		consoleNodeModules := filepath.Join(root, "web", "console", "node_modules")
		tscBin := filepath.Join(consoleNodeModules, ".bin", "tsc")
		if _, err := os.Stat(tscBin); err == nil {
			tsDir := t.TempDir()
			if err := os.Symlink(consoleNodeModules, filepath.Join(tsDir, "node_modules")); err != nil {
				t.Fatalf("symlink node_modules: %v", err)
			}
			if err := os.MkdirAll(filepath.Join(tsDir, "src"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tsDir, "src", "client.ts"), tsBytes, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tsDir, "src", "react.ts"), reactBytes, 0o600); err != nil {
				t.Fatal(err)
			}
			tsconfig := []byte(`{"compilerOptions":{"target":"ES2022","module":"ESNext","moduleResolution":"Bundler","strict":true,"noEmit":true,"skipLibCheck":true,"jsx":"react-jsx"},"include":["src"]}`)
			if err := os.WriteFile(filepath.Join(tsDir, "tsconfig.json"), tsconfig, 0o600); err != nil {
				t.Fatal(err)
			}
			tsCmd := exec.Command(tscBin, "--noEmit", "-p", filepath.Join(tsDir, "tsconfig.json"))
			tsCmd.Dir = tsDir
			if out, err := tsCmd.CombinedOutput(); err != nil {
				t.Fatalf("TS/React OSDK failed strict tsc:\n%s\n%v", out, err)
			}
		}
	}

	// 3. Python (syntax + mypy --strict when available)
	pyBytes, err := Python(ont, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	py := string(pyBytes)
	for _, want := range []string{"GeoPoint", "GeoShape", "RegisterSiteAddress", "RegisterSiteCheckpointsItem", `"core.escalateOrder"`} {
		if !strings.Contains(py, want) {
			t.Fatalf("Python OSDK missing %q", want)
		}
	}
	pyDir := t.TempDir()
	pyFile := filepath.Join(pyDir, "field_ops.py")
	if err := os.WriteFile(pyFile, pyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if pyBin, err := exec.LookPath("python3"); err == nil {
		astCmd := exec.Command(pyBin, "-c", "import ast, sys; ast.parse(open(sys.argv[1], encoding='utf-8').read())", pyFile)
		if out, err := astCmd.CombinedOutput(); err != nil {
			t.Fatalf("Python OSDK syntax parse failed:\n%s\n%v", out, err)
		}
	}
	if mypyBin, err := exec.LookPath("mypy"); err == nil {
		mypyCmd := exec.Command(mypyBin, "--strict", pyFile)
		if out, err := mypyCmd.CombinedOutput(); err != nil {
			t.Fatalf("Python OSDK failed mypy --strict:\n%s\n%v", out, err)
		}
	}

	// 4. Go — compile with `go build`!
	goBytes, err := Go(ont, Options{GoPackage: "fieldops"})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	goSrc := string(goBytes)
	for _, want := range []string{"GeoPoint", "GeoShape", "RegisterSiteAddress", "RegisterSiteCheckpointsItem", `"core.escalateOrder"`, `"core.calcRisk"`} {
		if !strings.Contains(goSrc, want) {
			t.Fatalf("Go OSDK missing %q", want)
		}
	}
	goDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(goDir, "go.mod"), []byte("module example.com/fieldops\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goDir, "client.go"), goBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "./...")
	cmd.Dir = goDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Go OSDK failed to compile:\n%s\n%v", out, err)
	}

	// 5. Java — compile with `javac -Xlint:all -Werror` if available!
	javaBytes, err := Java(ont, Options{JavaClass: "FieldOpsOntology"})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	javaSrc := string(javaBytes)
	for _, want := range []string{"GeoPoint", "GeoShape", "RegisterSiteAddress", "RegisterSiteCheckpointsItem", `"core.escalateOrder"`, `"core.calcRisk"`} {
		if !strings.Contains(javaSrc, want) {
			t.Fatalf("Java OSDK missing %q", want)
		}
	}
	if javac, err := exec.LookPath("javac"); err == nil {
		jDir := t.TempDir()
		jFile := filepath.Join(jDir, "FieldOpsOntology.java")
		if err := os.WriteFile(jFile, javaBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		jCmd := exec.Command(javac, "-Xlint:all", "-Werror", jFile)
		if out, err := jCmd.CombinedOutput(); err != nil {
			t.Fatalf("Java OSDK failed strict javac:\n%s\n%v", out, err)
		}
	}
}
