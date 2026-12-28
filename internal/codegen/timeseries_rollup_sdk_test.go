package codegen

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func TestTimeSeriesRollupAndDetectWindowsAcrossAllFiveOSDKs(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: quiver_sdk
  displayName: Quiver SDK
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Aircraft
    primaryKey: tail
    titleProperty: tail
    properties:
      tail: { type: string, required: true }
      fleet: { type: string }
      egt: { type: timeseries }
`)},
	}, ".")
	if ld.HasErrors(false) {
		t.Fatal(ld)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatal(diags)
	}

	tsOut, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"interface TimeWindow", "interface TimeSeriesRollupRequest", "interface TimeSeriesRollupResult", `rollup(req: TimeSeriesRollupRequest)`, `"detectWindows"`} {
		if !strings.Contains(string(tsOut), want) {
			t.Errorf("TypeScript OSDK missing %q", want)
		}
	}

	reactOut, err := React(ont, Options{ClientImportPath: "./client"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"export function useTimeSeriesRollup", "TimeSeriesRollupRequest", "TimeSeriesRollupResult", "TimeWindow"} {
		if !strings.Contains(string(reactOut), want) {
			t.Errorf("React OSDK missing %q", want)
		}
	}

	pyOut, err := Python(ont, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"class TimeWindow:", "class TimeSeriesRollupResult:", "def rollup(", "threshold_op: Optional[str] = None"} {
		if !strings.Contains(string(pyOut), want) {
			t.Errorf("Python OSDK missing %q", want)
		}
	}

	goOut, err := Go(ont, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"type TimeWindow struct", "type TimeSeriesRollupRequest struct", "type TimeSeriesRollupResult struct", "func (c *TimeSeriesClient) Rollup("} {
		if !strings.Contains(string(goOut), want) {
			t.Errorf("Go OSDK missing %q", want)
		}
	}

	javaOut, err := Java(ont, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"public record TimeWindow(", "public record TimeSeriesRollupRequest(", "public record TimeSeriesRollupResult(", "public TimeSeriesRollupResult rollup(", "public static TimeSeriesFormulaStep detectWindows("} {
		if !strings.Contains(string(javaOut), want) {
			t.Errorf("Java OSDK missing %q", want)
		}
	}
}
