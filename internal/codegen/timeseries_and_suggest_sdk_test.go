package codegen

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func TestTimeSeriesBatchAndSuggestAcrossAllFiveOSDKsAndOpenAPI(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: fleet_sdk\n  displayName: Fleet SDK\n")},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Turbine
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      temp:
        type: timeseries
        timeseries:
          dataset: turbine_ts
`)},
	}, ".")
	if ld.HasErrors(false) {
		t.Fatal(ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatal(cd)
	}
	ont.Version = 1

	oa, err := OpenAPI(ont, OpenAPIOptions{}, "yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/objects/suggest", "/timeseries/batch-points"} {
		if !strings.Contains(string(oa), want) {
			t.Errorf("OpenAPI codegen missing %q", want)
		}
	}

	tsOut, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"interface TimeSeriesBatchPointsRequest", "batchPoints(req: TimeSeriesBatchPointsRequest)", "interface SuggestObjectsResult", "suggestObjects(req: SuggestObjectsRequest"} {
		if !strings.Contains(string(tsOut), want) {
			t.Errorf("TypeScript OSDK missing %q", want)
		}
	}

	reactOut, err := React(ont, Options{ClientImportPath: "./client"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"export function useBatchTimeSeriesPoints", "export function useObjectSuggest", "SuggestObjectsResult", "TimeSeriesBatchPointsResult"} {
		if !strings.Contains(string(reactOut), want) {
			t.Errorf("React OSDK missing %q", want)
		}
	}

	pyOut, err := Python(ont, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"class TimeSeriesBatchPointsResult:", "def batch_points(", "class SuggestObjectsResult:", "def suggest_objects("} {
		if !strings.Contains(string(pyOut), want) {
			t.Errorf("Python OSDK missing %q", want)
		}
	}

	javaOut, err := Java(ont, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"record TimeSeriesBatchPointsResult(", "batchPoints(TimeSeriesBatchPointsRequest req)", "record SuggestObjectsResult(", "suggestObjects(String prefix"} {
		if !strings.Contains(string(javaOut), want) {
			t.Errorf("Java OSDK missing %q", want)
		}
	}

	goOut, err := Go(ont, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"type TimeSeriesBatchPointsResult struct", "func (c *TimeSeriesClient) BatchPoints(", "type SuggestObjectsResult struct", "func (c *Client) SuggestObjects("} {
		if !strings.Contains(string(goOut), want) {
			t.Errorf("Go OSDK missing %q", want)
		}
	}
}
