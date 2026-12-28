package graphqlgw

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

type rollupMockBackend struct {
	fakeBackend
	lastRollupBody  map[string]any
	lastFormulaBody map[string]any
}

func (m *rollupMockBackend) TimeSeriesRollup(_ context.Context, _ http.Header, body map[string]any) (map[string]any, error) {
	m.lastRollupBody = body
	return map[string]any{
		"objectType":       "Aircraft",
		"property":         "engineEgtSeries",
		"source":           "telemetry_api",
		"unit":             "degC",
		"interval":         "15m",
		"perObjectAgg":     "avg",
		"fleetMetrics":     []any{"mean", "min", "max", "p50", "p95", "count"},
		"groupBy":          "fleet",
		"evaluatedObjects": 4,
		"seriesWithData":   3,
		"emptySeriesCount": 1,
		"ontologyVersion":  7,
		"buckets": []any{
			map[string]any{
				"ts":      "2026-12-20T10:00:00Z",
				"count":   3,
				"metrics": map[string]any{"mean": 650.0, "p50": 640.0, "p95": 695.0, "min": 610.0, "max": 700.0, "count": 3.0},
			},
		},
		"groups": []any{
			map[string]any{
				"groupKey":         "A350",
				"groupValue":       "A350",
				"objectCount":      2,
				"seriesWithData":   2,
				"emptySeriesCount": 0,
				"buckets": []any{
					map[string]any{"ts": "2026-12-20T10:00:00Z", "count": 2, "metrics": map[string]any{"mean": 630.0}},
				},
			},
		},
	}, nil
}

func (m *rollupMockBackend) TimeSeriesFormula(_ context.Context, _ http.Header, body map[string]any) (map[string]any, error) {
	m.lastFormulaBody = body
	return map[string]any{
		"ontologyVersion": 7,
		"series": []any{
			map[string]any{
				"alias":            "overheat",
				"op":               "detectWindows",
				"unit":             "degC",
				"anomalyCount":     3,
				"points":           []any{map[string]any{"ts": "2026-12-20T10:00:00Z", "value": 720.0, "anomaly": true}},
				"windowsTruncated": false,
				"windows": []any{
					map[string]any{
						"start":           "2026-12-20T10:00:00Z",
						"end":             "2026-12-20T10:15:00Z",
						"durationSeconds": 900.0,
						"pointCount":      3,
						"peakValue":       780.0,
						"meanValue":       750.0,
						"ongoing":         true,
						"objectType":      "Aircraft",
						"pk":              "AC-1",
					},
				},
			},
		},
	}, nil
}

func TestGraphQLTimeSeriesRollupAndDetectWindows(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: quiver_gql
  displayName: Quiver GQL
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Aircraft
    primaryKey: tail
    titleProperty: tail
    properties:
      tail: { type: string, required: true }
      fleet: { type: string }
      engineEgtSeries: { type: timeseries }
`)},
	}, ".")
	if ld.HasErrors(false) {
		t.Fatal(ld)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatal(diags)
	}
	be := &rollupMockBackend{}
	gw := &Gateway{
		Ontologies: fixedOnt{ont},
		Backend:    be,
	}

	handler := gw.Routes()

	exec := func(q string, vars map[string]any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"query": q, "variables": vars})
		req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer user-token")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if errs, ok := out["errors"].([]any); ok && len(errs) > 0 {
			t.Fatalf("GraphQL errors: %+v", errs)
		}
		return out["data"].(map[string]any)
	}

	d1 := exec(`query($os: JSON!) {
		timeSeriesRollup(objectSet: $os, property: "engineEgtSeries", interval: "15m", perObjectAgg: "avg", groupBy: "fleet") {
			objectType
			evaluatedObjects
			seriesWithData
			emptySeriesCount
			buckets { ts count metrics }
			groups { groupKey objectCount seriesWithData emptySeriesCount buckets { ts metrics } }
		}
	}`, map[string]any{
		"os": map[string]any{"base": map[string]any{"objectType": "Aircraft"}},
	})
	roll := d1["timeSeriesRollup"].(map[string]any)
	if roll["evaluatedObjects"].(float64) != 4 || roll["emptySeriesCount"].(float64) != 1 {
		t.Fatalf("unexpected timeSeriesRollup response: %+v", roll)
	}

	d2 := exec(`query {
		timeseriesFormula(
			series: [{ alias: "egt", objectType: "Aircraft", pk: "AC-1", property: "engineEgtSeries" }]
			steps: [{ output: "overheat", op: "detectWindows", input: "egt", thresholdOp: "gt", thresholdValue: 700, minDuration: "10m", maxGap: "5m" }]
		) {
			series {
				alias
				windowsTruncated
				windows { start end durationSeconds pointCount peakValue meanValue ongoing objectType pk }
			}
		}
	}`, nil)
	sr := d2["timeseriesFormula"].(map[string]any)["series"].([]any)[0].(map[string]any)
	wins := sr["windows"].([]any)
	if len(wins) != 1 || wins[0].(map[string]any)["ongoing"] != true || wins[0].(map[string]any)["pk"] != "AC-1" {
		t.Fatalf("unexpected detectWindows GraphQL response: %+v", sr)
	}
}
