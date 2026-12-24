package codegen

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func loadMROCompiled(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	root := filepath.Clean(filepath.Join("..", ".."))
	dir := filepath.Join(root, "examples", "ontology")
	files, diags := spec.LoadFS(os.DirFS(dir), dir)
	ont, cdiags := spec.Compile(files)
	all := append(diags, cdiags...)
	if all.HasErrors(false) {
		t.Fatalf("compile examples/ontology: %v", all)
	}
	ont.Version = 3
	return ont
}

func TestSubsetTransitiveClosureAndLeastPrivilegeAcrossLanguages(t *testing.T) {
	ont := loadMROCompiled(t)

	// Request ONLY assignWorkOrder action — closure must pull in WorkOrder & Technician,
	// while strictly excluding Aircraft and other unselected actions!
	subSpec := &SubsetSpec{
		AppID:         "dispatch-mobile",
		SDKVersion:    "1.2.0",
		OAuthClientID: "mro-app",
		ActionTypes:   []string{"assignWorkOrder"},
	}

	sub, report, err := Subset(ont, subSpec)
	if err != nil {
		t.Fatalf("Subset: %v", err)
	}
	if len(report.Drift) != 0 {
		t.Fatalf("expected 0 drift issues, got %+v", report.Drift)
	}
	if sub.ActionTypes["assignWorkOrder"] == nil {
		t.Fatalf("missing selected action assignWorkOrder")
	}
	if len(sub.ActionTypes) != 1 {
		t.Fatalf("expected exactly 1 action, got %d", len(sub.ActionTypes))
	}
	if sub.ObjectTypes["WorkOrder"] == nil || sub.ObjectTypes["Technician"] == nil {
		t.Fatalf("expected closure to include WorkOrder & Technician, got %v", sortedKeys(sub.ObjectTypes))
	}
	if sub.ObjectTypes["Aircraft"] != nil {
		t.Fatalf("unselected Aircraft leaked into subset closure!")
	}
	if len(report.InferredObjectTypes) < 2 {
		t.Fatalf("expected inferred object types in report, got %+v", report)
	}

	// Verify unselected Aircraft and completeWorkOrder NEVER appear in TS, React, Python, Java, or Go outputs.
	opts := Options{Subset: subSpec}
	tsOut, err := TypeScript(ont, opts)
	if err != nil {
		t.Fatalf("TypeScript subset: %v", err)
	}
	for _, want := range []string{`APP_ID = "dispatch-mobile"`, `SDK_VERSION = "1.2.0"`, `OAUTH_CLIENT_ID = "mro-app"`, "WorkOrderProperties", "AssignWorkOrderParams"} {
		if !strings.Contains(string(tsOut), want) {
			t.Errorf("TypeScript output missing %q", want)
		}
	}
	for _, forbid := range []string{"AircraftProperties", "CompleteWorkOrderParams", "TypedAgentClient", "MediaSetsClient", "MediaSet", "mroCopilot"} {
		if strings.Contains(string(tsOut), forbid) {
			t.Errorf("TypeScript output leaked unselected symbol %q", forbid)
		}
	}

	pyOut, err := Python(ont, opts)
	if err != nil {
		t.Fatalf("Python subset: %v", err)
	}
	for _, forbid := range []string{"class Aircraft", "class TypedAgentClient", "class MediaSetsAPI", "mroCopilot"} {
		if strings.Contains(string(pyOut), forbid) {
			t.Errorf("Python subset leaked unselected symbol %q", forbid)
		}
	}

	javaOut, err := Java(ont, opts)
	if err != nil {
		t.Fatalf("Java subset: %v", err)
	}
	for _, forbid := range []string{"record Aircraft(", "class TypedAgentClient", "class MediaSetsApi", "mroCopilot"} {
		if strings.Contains(string(javaOut), forbid) {
			t.Errorf("Java subset leaked unselected symbol %q", forbid)
		}
	}

	goOut, err := Go(ont, opts)
	if err != nil {
		t.Fatalf("Go subset: %v", err)
	}
	for _, forbid := range []string{"type AircraftProperties struct", "type TypedAgentClient struct", "type MediaSetsClient struct", "mroCopilot"} {
		if strings.Contains(string(goOut), forbid) {
			t.Errorf("Go subset leaked unselected symbol %q", forbid)
		}
	}

	// Explicitly opting into mroCopilot + IncludeMediaSets must emit ONLY those AI/MediaSets symbols across all 5 languages.
	aiMediaSpec := &SubsetSpec{
		AppID:            "copilot-workbench",
		SDKVersion:       "1.3.0",
		AgentTypes:       []string{"mroCopilot"},
		IncludeMediaSets: true,
	}
	aiSub, aiReport, err := Subset(ont, aiMediaSpec)
	if err != nil {
		t.Fatalf("Subset AI/Media: %v", err)
	}
	if len(aiSub.ObjectTypes) != 0 || len(aiSub.AgentTypes) != 1 || aiSub.AgentTypes["mroCopilot"] == nil || !aiReport.IncludeMediaSets {
		t.Fatalf("unexpected AI/Media subset closure: %+v", aiReport)
	}
	aiOpts := Options{Subset: aiMediaSpec}
	if out, err := TypeScript(ont, aiOpts); err != nil || !strings.Contains(string(out), "mroCopilot: new TypedAgentClient") || !strings.Contains(string(out), "mediaSets,") {
		t.Fatalf("TS AI/Media subset failed: err=%v", err)
	}
	if out, err := React(ont, aiOpts); err != nil || !strings.Contains(string(out), "export function useMroCopilotAgent(") || !strings.Contains(string(out), "export function useMediaSetsSearch(") {
		t.Fatalf("React AI/Media subset failed: err=%v", err)
	}
	if out, err := Python(ont, aiOpts); err != nil || !strings.Contains(string(out), "self.mroCopilot = TypedAgentClient") || !strings.Contains(string(out), "self.media_sets = MediaSetsAPI") {
		t.Fatalf("Python AI/Media subset failed: err=%v", err)
	}
	if out, err := Java(ont, aiOpts); err != nil || !strings.Contains(string(out), "this.mroCopilot = new TypedAgentClient") || !strings.Contains(string(out), "this.mediaSets = new MediaSetsApi") {
		t.Fatalf("Java AI/Media subset failed: err=%v", err)
	}
	if out, err := Go(ont, aiOpts); err != nil || !strings.Contains(string(out), `MroCopilot: &TypedAgentClient{t: t, APIName: "mroCopilot"}`) || !strings.Contains(string(out), "MediaSets:") || !strings.Contains(string(out), "mediaSets := &MediaSetsClient{t: t}") {
		t.Fatalf("Go AI/Media subset failed: err=%v", err)
	}

	// Drift detection catches removed assets including agentTypes.
	drift := DetectDrift(ont, SubsetSpec{
		ObjectTypes: []string{"WorkOrder", "DeletedLegacyType"},
		ActionTypes: []string{"nonExistentAction"},
		AgentTypes:  []string{"retiredAgent"},
	})
	if len(drift) != 3 {
		t.Fatalf("expected 3 drift issues, got %+v", drift)
	}
}

func TestReactHooksAndPackageStrictTypeScriptCompile(t *testing.T) {
	ont := loadMROCompiled(t)
	subSpec := &SubsetSpec{
		AppID:         "mro-field-ops",
		SDKVersion:    "2.0.0",
		OAuthClientID: "mro-app",
		ObjectTypes:   []string{"WorkOrder", "Technician"},
		ActionTypes:   []string{"assignWorkOrder"},
		FunctionTypes: []string{"triageWorkOrderLogic"},
	}

	// 1. Standalone single-file React Hooks SDK.
	standalone, err := React(ont, Options{Subset: subSpec})
	if err != nil {
		t.Fatalf("React standalone: %v", err)
	}
	for _, want := range []string{
		"export function OntologyProvider(",
		"export function useWorkOrder(",
		"export function useWorkOrderSearch(",
		"export function useWorkOrderAggregate(",
		"export function useWorkOrderWatch(",
		"export function useAssignWorkOrder(",
		`clientId: "mro-app"`,
	} {
		if !strings.Contains(string(standalone), want) {
			t.Errorf("standalone react.ts missing %q", want)
		}
	}
	if strings.Contains(string(standalone), "useAircraft") {
		t.Errorf("standalone react.ts leaked unselected useAircraft hook")
	}

	// 2. Complete .tar.gz npm package bundle.
	tgz, err := ReactPackage(ont, Options{Subset: subSpec})
	if err != nil {
		t.Fatalf("ReactPackage: %v", err)
	}
	extracted := map[string][]byte{}
	gr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		body, _ := io.ReadAll(tr)
		extracted[hdr.Name] = body
	}
	for _, wantPath := range []string{
		"package/package.json",
		"package/tsconfig.json",
		"package/README.md",
		"package/src/index.ts",
		"package/src/client.ts",
		"package/src/react.ts",
	} {
		if len(extracted[wantPath]) == 0 {
			t.Fatalf("ReactPackage missing %s", wantPath)
		}
	}

	// 3. Real `tsc --strict --noEmit` verification using web/console's installed TypeScript + @types/react!
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("abs root: %v", err)
	}
	consoleNodeModules := filepath.Join(root, "web", "console", "node_modules")
	tscBin := filepath.Join(consoleNodeModules, ".bin", "tsc")
	if _, err := os.Stat(tscBin); err != nil {
		t.Skipf("tsc binary not installed at %s; skipping strict TS compile check", tscBin)
	}

	tmpDir := t.TempDir()
	// Symlink node_modules so tsc resolves `react` types cleanly without copying.
	if err := os.Symlink(consoleNodeModules, filepath.Join(tmpDir, "node_modules")); err != nil {
		t.Fatalf("symlink node_modules: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(tmpDir, "pkg", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, content := range extracted {
		dst := filepath.Join(tmpDir, "pkg", strings.TrimPrefix(rel, "package/"))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Also write standalone single-file react.ts into standalone.ts and compile both together under strict mode!
	if err := os.WriteFile(filepath.Join(tmpDir, "pkg", "src", "standalone.ts"), standalone, 0o644); err != nil {
		t.Fatal(err)
	}
	// Add a strict consumer file verifying real hook types & narrowing.
	consumer := []byte(`
import { createElement } from "react";
import { createClient, OntologyProvider, useWorkOrder, useWorkOrderSearch, useWorkOrderWatch, useAssignWorkOrder, useTriageWorkOrderLogic } from "./index";

export function Consumer() {
  const client = createClient({ queryUrl: "http://127.0.0.1:8082", actionUrl: "http://127.0.0.1:8081" });
  return createElement(OntologyProvider, { client, scenarioId: "scn_1", children: createElement(Inner) });
}

function Inner() {
  const one = useWorkOrder("WO-1");
  const list = useWorkOrderSearch({ pageSize: 10 });
  const live = useWorkOrderWatch({ eq: { field: "status", value: "OPEN" } });
  const assign = useAssignWorkOrder();
  const triage = useTriageWorkOrderLogic({ workOrder: "WO-1" });
  void one.data?.properties.summary;
  void list.data.length;
  void live.items.length;
  void assign.apply({ workOrder: "WO-1", technician: "T-1" });
  void triage.data;
  return null;
}
`)
	if err := os.WriteFile(filepath.Join(tmpDir, "pkg", "src", "consumer.ts"), consumer, 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(tscBin, "--noEmit", "-p", filepath.Join(tmpDir, "pkg", "tsconfig.json"))
	cmd.Dir = tmpDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("tsc --strict failed on generated React Hooks SDK (%v):\n%s", err, string(out))
	}

	// 4. Real Vitest + @testing-library/react runtime verification:
	// mounts <OntologyProvider>, verifies Scenario header propagation, SSE Watch delta merge,
	// and automatic query cache invalidation after useAssignWorkOrder().apply().
	vitestBin := filepath.Join(consoleNodeModules, ".bin", "vitest")
	if _, err := os.Stat(vitestBin); err != nil {
		t.Skipf("vitest binary not installed at %s; skipping React Hooks runtime mount test", vitestBin)
	}
	vitestCfg := []byte(`export default {
  test: {
    environment: "jsdom",
    include: ["hooks.runtime.test.ts"],
    poolOptions: { forks: { execArgv: ["--no-experimental-webstorage"] } },
  },
};
`)
	runtimeTest := []byte(`import { createElement } from "react";
import { describe, expect, it } from "vitest";
import { render, screen, waitFor, fireEvent } from "@testing-library/react";
import {
  createClient,
  OntologyProvider,
  useWorkOrder,
  useWorkOrderSearch,
  useWorkOrderWatch,
  useAssignWorkOrder,
} from "./src/index";

describe("generated React Hooks SDK runtime", () => {
  it("propagates scenarioId, merges live SSE watch deltas, and invalidates search cache after action apply", async () => {
    let searchCalls = 0;
    const seenHeaders: Array<Record<string, string>> = [];

    const mockFetch: typeof fetch = async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const hdrs: Record<string, string> = {};
      if (init?.headers) {
        const h = new Headers(init.headers);
        h.forEach((v, k) => { hdrs[k.toLowerCase()] = v; });
      }
      seenHeaders.push(hdrs);

      if (url.endsWith("/objects/WorkOrder/WO-1")) {
        return new Response(JSON.stringify({
          type: "WorkOrder", pk: "WO-1", rid: "ri.onto.object.WO-1", version: 1,
          properties: { workOrderId: "WO-1", summary: "Inspect flap", status: "OPEN", tailNumber: "B-1001" },
        }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (url.endsWith("/objects/WorkOrder/search")) {
        searchCalls += 1;
        const summary = searchCalls === 1 ? "Initial WO" : "Assigned WO";
        return new Response(JSON.stringify({
          data: [{
            type: "WorkOrder", pk: "WO-1", rid: "ri.onto.object.WO-1", version: searchCalls,
            properties: { workOrderId: "WO-1", summary, status: searchCalls === 1 ? "OPEN" : "ASSIGNED", tailNumber: "B-1001" },
          }],
          ontologyVersion: 3,
        }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (url.endsWith("/objectSets/watch")) {
        const enc = new TextEncoder();
        const stream = new ReadableStream({
          start(controller) {
            const ev1 = JSON.stringify({
              seq: 1, op: "CREATED", type: "WorkOrder", pk: "WO-2",
              object: {
                type: "WorkOrder", pk: "WO-2", rid: "ri.onto.object.WO-2", version: 1,
                properties: { workOrderId: "WO-2", summary: "Live Delta WO", status: "OPEN", tailNumber: "B-1002" },
              },
            });
            controller.enqueue(enc.encode("event: delta\nid: 1\ndata: " + ev1 + "\n\n"));
            controller.close();
          },
        });
        return new Response(stream, { status: 200, headers: { "Content-Type": "text/event-stream" } });
      }
      if (url.endsWith("/actions/assignWorkOrder/apply")) {
        return new Response(JSON.stringify({
          actionRid: "ri.onto.action.1",
          status: "SCENARIO_RECORDED",
          scenarioId: "scn_test",
          ontologyVersion: 3,
          validation: { result: "VALID", criteria: [] },
          edits: { created: [], modified: [{ type: "WorkOrder", pk: "WO-1" }], deleted: [], links: [] },
        }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      throw new Error("unexpected URL: " + url);
    };

    const client = createClient({
      queryUrl: "http://query.local",
      actionUrl: "http://action.local",
      fetch: mockFetch,
    });

    function Harness() {
      const one = useWorkOrder("WO-1");
      const list = useWorkOrderSearch({ pageSize: 10 });
      const live = useWorkOrderWatch();
      const assign = useAssignWorkOrder();
      return createElement("div", null,
        createElement("span", { "data-testid": "one" }, one.data?.properties.summary ?? "loading"),
        createElement("span", { "data-testid": "search" }, list.data[0]?.properties.summary ?? "empty"),
        createElement("span", { "data-testid": "watch-count" }, String(live.items.length)),
        createElement("button", {
          "data-testid": "assign-btn",
          onClick: () => { void assign.apply({ workOrder: "WO-1", technician: "T-1" }); },
        }, "Assign"),
      );
    }

    render(createElement(OntologyProvider, {
      client,
      scenarioId: "scn_test",
      children: createElement(Harness),
    }));

    await waitFor(() => {
      expect(screen.getByTestId("one").textContent).toBe("Inspect flap");
      expect(screen.getByTestId("search").textContent).toBe("Initial WO");
      // Initial snapshot (WO-1) + live SSE CREATED delta (WO-2) = 2 items
      expect(screen.getByTestId("watch-count").textContent).toBe("2");
    });

    // Every request inside <OntologyProvider scenarioId="scn_test"> must carry X-Onto-Scenario.
    expect(seenHeaders.length).toBeGreaterThan(0);
    for (const h of seenHeaders) {
      expect(h["x-onto-scenario"]).toBe("scn_test");
    }

    // Trigger action and confirm useWorkOrderSearch automatically invalidates & refetches.
    fireEvent.click(screen.getByTestId("assign-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("search").textContent).toBe("Assigned WO");
    });
    expect(searchCalls).toBeGreaterThanOrEqual(2);
  });
});
`)
	if err := os.WriteFile(filepath.Join(tmpDir, "pkg", "vitest.config.mjs"), vitestCfg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "pkg", "hooks.runtime.test.ts"), runtimeTest, 0o644); err != nil {
		t.Fatal(err)
	}
	vcmd := exec.Command(vitestBin, "run", "--config", filepath.Join(tmpDir, "pkg", "vitest.config.mjs"))
	vcmd.Dir = filepath.Join(tmpDir, "pkg")
	vout, err := vcmd.CombinedOutput()
	if err != nil {
		t.Fatalf("vitest React Hooks runtime test failed (%v):\n%s", err, string(vout))
	}
}
