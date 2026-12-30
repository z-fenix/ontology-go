package codegen

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func compileKineticSDKTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: kinetic_ops\n  displayName: Kinetic Ops\n")},
		"webhooks.yaml": {Data: []byte(`
webhooks:
  - name: erp_precommit
    method: POST
    url: https://erp.example.com/api/orders
    auth: { type: none }
    body:
      sku: "{{sku}}"
    timeoutMs: 3000
`)},
		"objects.yaml": {Data: []byte(`
objectType:
  apiName: WorkOrder
  displayName: Work Order
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
    status: { type: string, required: true }
    priority: { type: integer, required: true }
`)},
		"actions.yaml": {Data: []byte(`
actionType:
  apiName: bulkEscalateWorkOrders
  displayName: Bulk Escalate Work Orders
  parameters:
    targets: { type: objectSet<WorkOrder>, required: true }
    priority: { type: integer, required: true }
    sku: { type: string, default: "DEFAULT" }
  rules:
    - id: escalate
      modifyObject:
        object: "{{targets}}"
        set:
          priority: "{{priority}}"
  sideEffects:
    - webhook: erp_precommit
      mode: PRE_COMMIT
      responseMapping:
        erpRef: "$.orderId"
      sandboxMockResponse:
        orderId: "SIM-1"
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load ontology: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile ontology: %v", cd)
	}
	ont.Version = 3
	return ont
}

func TestFiveLanguageSDKKineticActionsObjectSetReturnEditsAndJobs(t *testing.T) {
	ont := compileKineticSDKTestOntology(t)

	// 1. OpenAPI
	doc, err := OpenAPIDocument(ont, OpenAPIOptions{})
	if err != nil {
		t.Fatalf("OpenAPIDocument: %v", err)
	}
	rawDoc, _ := json.Marshal(doc)
	docStr := string(rawDoc)
	for _, want := range []string{
		`"x-object-set-target":"WorkOrder"`,
		`"returnEdits"`,
		`"ReturnedObject"`,
		`"ActionJob"`,
		`/actionJobs`,
		`/actionJobs/{jobId}/errors.csv`,
		`/actionJobs/{jobId}/cancel`,
	} {
		if !strings.Contains(docStr, want) {
			t.Errorf("OpenAPI missing %s", want)
		}
	}

	// 2. TypeScript
	tsOut, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	tsStr := string(tsOut)
	for _, want := range []string{
		"targets: ObjectSetDef | ObjectSetExpr<any, any>;",
		"export interface ReturnedObject",
		"export type ApplyResultWithEdits",
		"applyWithEdits(",
		"submitJob(",
		"export class ActionJobsClient",
		"readonly actionJobs: ActionJobsClient;",
	} {
		if !strings.Contains(tsStr, want) {
			t.Errorf("TypeScript SDK missing %q", want)
		}
	}

	// 3. Go
	goOut, err := Go(ont, Options{GoPackage: "kineticops"})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	goStr := string(goOut)
	for _, want := range []string{
		"Targets  ObjectSetDef",
		"type ReturnedObject struct",
		"type ActionJob struct",
		"ApplyWithEdits(",
		"SubmitJob(",
		"type ActionJobsClient struct",
		"ActionJobs       *ActionJobsClient",
	} {
		if !strings.Contains(goStr, want) {
			t.Errorf("Go SDK missing %q", want)
		}
	}

	// 4. Python
	pyOut, err := Python(ont, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	pyStr := string(pyOut)
	for _, want := range []string{
		"targets: Union[ObjectSetExpr, JSONObject]",
		"isinstance(self.targets, ObjectSetExpr)",
		"class ReturnedObject:",
		"class ActionJob:",
		"class ActionJobsAPI:",
		"def apply_with_edits(",
		"def submit_job(",
		"self.action_jobs = ActionJobsAPI(t)",
	} {
		if !strings.Contains(pyStr, want) {
			t.Errorf("Python SDK missing %q", want)
		}
	}

	// 5. Java
	javaOut, err := Java(ont, Options{JavaPackage: "com.acme.kinetic", JavaClass: "KineticClient"})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	javaStr := string(javaOut)
	for _, want := range []string{
		"ObjectSetExpr targets",
		"targets.toJson()",
		"public record ReturnedObject(",
		"public record ActionJob(",
		"public static final class ActionJobsApi",
		"public ActionResult applyWithEdits(",
		"public ActionJob submitJob(",
		"public final ActionJobsApi actionJobs;",
	} {
		if !strings.Contains(javaStr, want) {
			t.Errorf("Java SDK missing %q", want)
		}
	}

	// Strict compiler checks when available on host (Gate 1 runs with mypy + Java 17).
	dir := t.TempDir()
	if mypy, err := exec.LookPath("mypy"); err == nil {
		pyFile := filepath.Join(dir, "kinetic_client.py")
		if err := os.WriteFile(pyFile, pyOut, 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(mypy, "--strict", "--no-incremental", "--cache-dir=/dev/null", pyFile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("mypy --strict failed:\n%s", out)
		}
	}
	if javac, err := exec.LookPath("javac"); err == nil {
		pkgDir := filepath.Join(dir, "com", "acme", "kinetic")
		if err := os.MkdirAll(pkgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		javaFile := filepath.Join(pkgDir, "KineticClient.java")
		if err := os.WriteFile(javaFile, javaOut, 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(javac, "-Xlint:all", "-Werror", javaFile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("javac -Xlint:all -Werror failed:\n%s", out)
		}
	}
}
