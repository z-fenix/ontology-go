package codegen

import (
	"os"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestScenarioComposeAndSweepAcrossAllFiveOSDKs(t *testing.T) {
	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatalf("compile example ontology: %v", d)
	}

	tsOut, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	for _, needle := range []string{
		"ComposeScenariosRequest",
		"ComposeScenariosResult",
		"ScenarioSweepRequest",
		"ScenarioSweepResult",
		"MaterializeScenarioSweepRequest",
		`"/scenarios/compose"`,
		`"/scenarios/sweep"`,
		`"/scenarios/sweep/materialize"`,
	} {
		if !strings.Contains(string(tsOut), needle) {
			t.Errorf("TypeScript OSDK missing %q", needle)
		}
	}

	reactOut, err := React(ont, Options{ClientImportPath: "./mro"})
	if err != nil {
		t.Fatalf("React: %v", err)
	}
	for _, needle := range []string{
		"export function useScenarioSweep(",
		"export function useScenarioCompose(",
		"ComposeScenariosRequest",
		"ScenarioSweepResult",
	} {
		if !strings.Contains(string(reactOut), needle) {
			t.Errorf("React OSDK missing %q", needle)
		}
	}

	pyOut, err := Python(ont, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	for _, needle := range []string{
		"class ComposeScenariosResult:",
		"class ScenarioSweepResult:",
		"def compose(",
		"def sweep(",
		"def materialize_sweep(",
		`"/scenarios/compose"`,
		`"/scenarios/sweep"`,
		`"/scenarios/sweep/materialize"`,
	} {
		if !strings.Contains(string(pyOut), needle) {
			t.Errorf("Python OSDK missing %q", needle)
		}
	}

	goOut, err := Go(ont, Options{})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	for _, needle := range []string{
		"type ComposeScenariosRequest struct",
		"type ScenarioSweepRequest struct",
		"type MaterializeScenarioSweepRequest struct",
		"func (c *ScenarioClient) Compose(",
		"func (c *ScenarioClient) Sweep(",
		"func (c *ScenarioClient) MaterializeSweep(",
	} {
		if !strings.Contains(string(goOut), needle) {
			t.Errorf("Go OSDK missing %q", needle)
		}
	}

	javaOut, err := Java(ont, Options{})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	for _, needle := range []string{
		"public record ComposeScenariosResult(",
		"public record ScenarioSweepResult(",
		"public ComposeScenariosResult compose(",
		"public ScenarioSweepResult sweep(",
		"public ScenarioDetail materializeSweep(",
	} {
		if !strings.Contains(string(javaOut), needle) {
			t.Errorf("Java OSDK missing %q", needle)
		}
	}
}
