package codegen

import (
	"strings"
	"testing"
)

func TestSpatialSearchAroundAndGeohashGeneratedAcrossAllFiveSDKs(t *testing.T) {
	ont := example(t)

	ts, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	for _, want := range []string{
		"export interface GeoBoundingBox",
		"spatialSearchAround<TT extends string = string",
		`kind?: "exact" | "dateHistogram" | "range" | "geohash"`,
		"geohashBucket<F extends string>",
		"centroid?: GeoPoint;",
		"bbox?: GeoBoundingBox;",
	} {
		if !strings.Contains(string(ts), want) {
			t.Errorf("TypeScript OSDK missing %q", want)
		}
	}

	py, err := Python(ont, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	for _, want := range []string{
		"class GeoBoundingBox(TypedDict):",
		"def spatial_search_around(",
		"def geohash_bucket(",
		"centroid: Optional[GeoPoint] = None",
		"bbox: Optional[GeoBoundingBox] = None",
	} {
		if !strings.Contains(string(py), want) {
			t.Errorf("Python OSDK missing %q", want)
		}
	}

	goSrc, err := Go(ont, Options{})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	for _, want := range []string{
		"type GeoBoundingBox struct",
		"type SpatialSearchAroundOptions struct",
		"func GeohashGroupBucket(",
		"func (e *ObjectSetExpr) SpatialSearchAround(",
		"Centroid *GeoPoint",
		"BBox     *GeoBoundingBox",
	} {
		if !strings.Contains(string(goSrc), want) {
			t.Errorf("Go OSDK missing %q", want)
		}
	}

	javaSrc, err := Java(ont, Options{})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	for _, want := range []string{
		"public record GeoBoundingBox(",
		"public static <F extends Name> GroupBucket<F> geohash(",
		"public ObjectSetExpr spatialSearchAround(",
		"GeoPoint centroid, GeoBoundingBox bbox",
	} {
		if !strings.Contains(string(javaSrc), want) {
			t.Errorf("Java OSDK missing %q", want)
		}
	}

	react, err := React(ont, Options{ClientImportPath: "./client"})
	if err != nil {
		t.Fatalf("React: %v", err)
	}
	if !strings.Contains(string(react), "AggregateResult") {
		t.Errorf("React OSDK missing AggregateResult")
	}
}
