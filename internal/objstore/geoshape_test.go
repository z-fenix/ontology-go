package objstore

import (
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestParseGeoShapeValidationAndSelfIntersection(t *testing.T) {
	// Valid closed square polygon
	validPoly := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{103.8, 1.2}, {104.0, 1.2}, {104.0, 1.4}, {103.8, 1.4}, {103.8, 1.2},
		}},
	}
	gs, err := ParseGeoShapeValue(validPoly)
	if err != nil {
		t.Fatalf("ParseGeoShapeValue valid polygon: %v", err)
	}
	if gs.Type != "Polygon" {
		t.Fatalf("Type = %q, want Polygon", gs.Type)
	}

	// Reject self-intersecting bow-tie polygon (fails ST_IsValid)
	bowtie := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{0, 0}, {2, 2}, {2, 0}, {0, 2}, {0, 0},
		}},
	}
	if _, err := ParseGeoShapeValue(bowtie); err == nil || !strings.Contains(err.Error(), "self-intersects") {
		t.Fatalf("expected self-intersection rejection, got %v", err)
	}

	// Reject unclosed ring
	unclosed := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{0, 0}, {1, 0}, {1, 1}, {0, 1},
		}},
	}
	if _, err := ParseGeoShapeValue(unclosed); err == nil {
		t.Fatalf("expected unclosed ring error")
	}

	// Reject out-of-range WGS84 coordinates
	badCoords := map[string]any{
		"type":        "Point",
		"coordinates": []float64{200.0, 10.0},
	}
	if _, err := ParseGeoShapeValue(badCoords); err == nil {
		t.Fatalf("expected out-of-range coordinate error")
	}
}

func TestGeoShapeDDLAndEvalWhereCoW(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "geo_test",
		ObjectTypes: map[string]*spec.ObjectType{
			"Zone": {
				APIName:    "Zone",
				TableName:  "obj.geo_test__zone",
				PrimaryKey: "id",
				PropertyOrder: []string{
					"id", "center", "boundary",
				},
				Properties: map[string]*spec.Property{
					"id":       {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Column: "id"},
					"center":   {APIName: "center", Type: spec.TypeRef{Base: spec.TGeoPoint}, Column: "center"},
					"boundary": {APIName: "boundary", Type: spec.TypeRef{Base: spec.TGeoShape}, Column: "boundary"},
				},
			},
		},
	}
	stmts, err := GenerateDDL(ont)
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	joined := strings.Join(stmts, "\n")
	if !strings.Contains(joined, `"boundary" GEOMETRY(Geometry, 4326) CHECK ("boundary" IS NULL OR ST_IsValid("boundary"))`) {
		t.Errorf("expected native GEOMETRY(Geometry, 4326) + ST_IsValid CHECK in DDL:\n%s", joined)
	}
	if !strings.Contains(joined, `USING GIST ("boundary")`) {
		t.Errorf("expected GIST index on boundary:\n%s", joined)
	}

	// CoW EvalWhere spatial tests
	ot := ont.ObjectTypes["Zone"]
	fence := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{103.8, 1.2}, {104.0, 1.2}, {104.0, 1.4}, {103.8, 1.4}, {103.8, 1.2},
		}},
	}
	innerZone := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{103.85, 1.25}, {103.95, 1.25}, {103.95, 1.35}, {103.85, 1.35}, {103.85, 1.25},
		}},
	}
	overlappingZone := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{103.95, 1.35}, {104.1, 1.35}, {104.1, 1.5}, {103.95, 1.5}, {103.95, 1.35},
		}},
	}
	insideProps := map[string]any{
		"id":       "Z1",
		"center":   map[string]any{"lat": 1.30, "lon": 103.90},
		"boundary": innerZone,
	}
	overlapProps := map[string]any{
		"id":       "Z2",
		"center":   map[string]any{"lat": 1.45, "lon": 104.05},
		"boundary": overlappingZone,
	}

	// withinPolygon on geopoint & geoshape
	if ok, err := EvalWhere(ot, insideProps, &Where{WithinPolygon: &GeoShapeCmp{Field: "center", Shape: fence}}); err != nil || !ok {
		t.Fatalf("center withinPolygon = (%v, %v), want true", ok, err)
	}
	if ok, err := EvalWhere(ot, insideProps, &Where{WithinPolygon: &GeoShapeCmp{Field: "boundary", Shape: fence}}); err != nil || !ok {
		t.Fatalf("inner boundary withinPolygon = (%v, %v), want true", ok, err)
	}
	if ok, err := EvalWhere(ot, overlapProps, &Where{WithinPolygon: &GeoShapeCmp{Field: "boundary", Shape: fence}}); err != nil || ok {
		t.Fatalf("overlapping boundary withinPolygon = (%v, %v), want false", ok, err)
	}
	// intersects
	if ok, err := EvalWhere(ot, overlapProps, &Where{Intersects: &GeoShapeCmp{Field: "boundary", Shape: fence}}); err != nil || !ok {
		t.Fatalf("overlapping boundary intersects = (%v, %v), want true", ok, err)
	}
	// geoContains (innerZone contains point inside it)
	ptInInner := map[string]any{"type": "Point", "coordinates": []float64{103.90, 1.30}}
	if ok, err := EvalWhere(ot, insideProps, &Where{GeoContains: &GeoShapeCmp{Field: "boundary", Shape: ptInInner}}); err != nil || !ok {
		t.Fatalf("boundary geoContains point = (%v, %v), want true", ok, err)
	}
}
