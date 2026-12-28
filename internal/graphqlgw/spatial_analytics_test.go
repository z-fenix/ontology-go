package graphqlgw

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

type spatialMockBackend struct {
	fakeBackend
	lastAggBody map[string]any
	lastOSBody  map[string]any
}

func (b *spatialMockBackend) Aggregate(_ context.Context, _ http.Header, _ string, body map[string]any) (map[string]any, error) {
	b.lastAggBody = body
	return map[string]any{
		"groups": []any{
			map[string]any{
				"group":    map[string]any{"cell": "wtw3s"},
				"metrics":  map[string]any{"count": 3, "avgFuel": 72.5},
				"centroid": map[string]any{"lat": 31.2304, "lon": 121.4737},
				"bbox":     map[string]any{"minLat": 31.20117, "minLon": 121.46484, "maxLat": 31.24511, "maxLon": 121.50879},
			},
		},
		"truncated":       false,
		"ontologyVersion": 1,
		"visibility":      "none",
	}, nil
}

func (b *spatialMockBackend) ObjectSetSearch(_ context.Context, _ http.Header, body map[string]any) (map[string]any, error) {
	b.lastOSBody = body
	return map[string]any{
		"data": []any{
			map[string]any{
				"type": "Aircraft", "pk": "AC-1", "rid": "ri.object.Aircraft.AC-1", "version": 1,
				"properties": map[string]any{"tail": "AC-1"},
			},
		},
		"ontologyVersion": 1,
		"visibility":      "pushdown",
	}, nil
}

func TestGraphQLGeohashClusteringAndSpatialSearchAround(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: atlas_gql
  displayName: Atlas GQL
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Aircraft
    primaryKey: tail
    titleProperty: tail
    properties:
      tail: { type: string, required: true }
      currentPosition: { type: geopoint }
      fuelPct: { type: double }
  - apiName: StormZone
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      boundary: { type: geoshape }
`)},
	}, ".")
	if ld.HasErrors(false) {
		t.Fatal(ld)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatal(diags)
	}
	be := &spatialMockBackend{}
	h := &Gateway{
		Ontologies: fixedOnt{ont},
		Backend:    be,
		Auth:       auth.HeaderAuthenticator{},
	}

	exec := func(query string, vars map[string]any) map[string]any {
		t.Helper()
		payload := map[string]any{"query": query}
		if vars != nil {
			payload["variables"] = vars
		}
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", "alice")
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if errs, _ := resp["errors"].([]any); len(errs) > 0 {
			t.Fatalf("GraphQL errors: %+v", errs)
		}
		data, _ := resp["data"].(map[string]any)
		return data
	}

	d1 := exec(`query {
		aircraftAggregate(
			groupByBuckets: [{ field: "currentPosition", kind: GEOHASH, name: "cell", precision: 5 }],
			metrics: [{ op: AVG, field: "fuelPct", name: "avgFuel" }]
		) {
			truncated
			groups {
				group
				metrics
				centroid { lat lon }
				bbox { minLat minLon maxLat maxLon }
			}
		}
	}`, nil)
	agg := d1["aircraftAggregate"].(map[string]any)
	groups := agg["groups"].([]any)
	if len(groups) != 1 {
		t.Fatalf("expected 1 geohash group, got %v", groups)
	}
	g0 := groups[0].(map[string]any)
	if g0["centroid"].(map[string]any)["lat"].(float64) != 31.2304 {
		t.Fatalf("unexpected centroid: %+v", g0["centroid"])
	}
	if g0["bbox"].(map[string]any)["minLat"].(float64) != 31.20117 {
		t.Fatalf("unexpected bbox: %+v", g0["bbox"])
	}

	_ = exec(`query($os: JSON!) {
		objectSetSearch(objectSet: $os) {
			data { pk type object { ... on Aircraft { tail } } }
		}
	}`, map[string]any{
		"os": map[string]any{
			"spatialSearchAround": map[string]any{
				"source":         map[string]any{"base": map[string]any{"objectType": "StormZone"}},
				"sourceField":    "boundary",
				"targetType":     "Aircraft",
				"targetField":    "currentPosition",
				"predicate":      "withinDistance",
				"distanceMeters": 50000,
			},
		},
	})
	if be.lastOSBody == nil || be.lastOSBody["objectSet"] == nil {
		t.Fatalf("expected backend objectSetSearch payload")
	}
}
