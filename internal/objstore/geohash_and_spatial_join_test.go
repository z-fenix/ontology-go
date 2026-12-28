package objstore

import (
	"errors"
	"math"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func TestGeohashEncodeDecodeAndCentroid(t *testing.T) {
	// Known standard Niemeyer geohash vectors matching PostGIS ST_GeoHash.
	cases := []struct {
		lat, lon float64
		prec     int
		want     string
	}{
		{31.2304, 121.4737, 5, "wtw3s"},
		{1.3521, 103.8198, 5, "w21zd"},
		{37.7749, -122.4194, 6, "9q8yyk"},
		{51.5074, -0.1278, 5, "gcpvj"},
		{-33.8688, 151.2093, 4, "r3gx"},
	}
	for _, tc := range cases {
		got, err := EncodeGeohash(tc.lat, tc.lon, tc.prec)
		if err != nil {
			t.Fatalf("EncodeGeohash(%v,%v,%d): %v", tc.lat, tc.lon, tc.prec, err)
		}
		if got != tc.want {
			t.Errorf("EncodeGeohash(%v,%v,%d) = %q, want %q", tc.lat, tc.lon, tc.prec, got, tc.want)
		}
		bbox, center, err := DecodeGeohashBounds(got)
		if err != nil {
			t.Fatalf("DecodeGeohashBounds(%q): %v", got, err)
		}
		if tc.lat < bbox.MinLat || tc.lat > bbox.MaxLat || tc.lon < bbox.MinLon || tc.lon > bbox.MaxLon {
			t.Errorf("point (%v,%v) outside decoded bbox %+v", tc.lat, tc.lon, bbox)
		}
		if center.Lat < bbox.MinLat || center.Lat > bbox.MaxLat || center.Lon < bbox.MinLon || center.Lon > bbox.MaxLon {
			t.Errorf("center %+v outside bbox %+v", center, bbox)
		}
	}

	if err := ValidateGeohashPrecision(0); !errors.Is(err, ErrInvalidQuery) {
		t.Fatalf("expected ErrInvalidQuery for precision=0, got %v", err)
	}
	if err := ValidateGeohashPrecision(9); !errors.Is(err, ErrInvalidQuery) {
		t.Fatalf("expected ErrInvalidQuery for precision=9, got %v", err)
	}

	// Polygon centroid should sit at exact geometric center (121.5, 31.5).
	poly, err := ParseGeoShapeValue(map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{121.0, 31.0}, {122.0, 31.0}, {122.0, 32.0}, {121.0, 32.0}, {121.0, 31.0},
		}},
	})
	if err != nil {
		t.Fatalf("ParseGeoShapeValue: %v", err)
	}
	c, err := GeoShapeCentroid(poly)
	if err != nil {
		t.Fatalf("GeoShapeCentroid: %v", err)
	}
	if math.Abs(c.Lat-31.5) > 1e-6 || math.Abs(c.Lon-121.5) > 1e-6 {
		t.Fatalf("unexpected polygon centroid: %+v", c)
	}
}

func TestPureGoSpatialJoinPredicatesAndSegmentDistance(t *testing.T) {
	// Square zone [0..10] x [0..10]
	zone, err := ParseGeoShapeValue(map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{0, 0}, {10, 0}, {10, 10}, {0, 10}, {0, 0},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Point 0.1 deg (~11.1 km) south of the middle of the southern edge (5.0, -0.1)
	nearSouthEdge, err := ShapeFromPropertyValue(spec.TGeoPoint, GeoPoint{Lat: -0.1, Lon: 5.0})
	if err != nil {
		t.Fatal(err)
	}
	dist := GeoShapeDistanceMeters(zone, nearSouthEdge)
	if dist < 10500 || dist > 11600 {
		t.Fatalf("expected point-to-edge distance ~11.1 km, got %.1f m", dist)
	}
	ok, err := EvalSpatialJoinPredicate("withinDistance", 15000, zone, nearSouthEdge)
	if err != nil || !ok {
		t.Fatalf("expected withinDistance 15km to match, got ok=%v err=%v", ok, err)
	}
	ok, err = EvalSpatialJoinPredicate("withinDistance", 5000, zone, nearSouthEdge)
	if err != nil || ok {
		t.Fatalf("expected withinDistance 5km not to match, got ok=%v err=%v", ok, err)
	}

	insidePt, err := ShapeFromPropertyValue(spec.TGeoPoint, GeoPoint{Lat: 5.0, Lon: 5.0})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := EvalSpatialJoinPredicate("within", 0, zone, insidePt); err != nil || !ok {
		t.Fatalf("expected inside point to satisfy within(zone), got ok=%v err=%v", ok, err)
	}
	if ok, err := EvalSpatialJoinPredicate("intersects", 0, zone, insidePt); err != nil || !ok {
		t.Fatalf("expected inside point to satisfy intersects(zone), got ok=%v err=%v", ok, err)
	}
	if ok, err := EvalSpatialJoinPredicate("contains", 0, insidePt, zone); err != nil || !ok {
		t.Fatalf("expected zone to satisfy contains(insidePt), got ok=%v err=%v", ok, err)
	}
}

func TestSpatialSearchAroundAndGeohashSQLCompilation(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: atlas_sql
  displayName: Atlas SQL
  connectors:
    extPg:
      kind: postgres
      dsnRef: env://EXT_PG
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: StormZone
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      severity: { type: string }
      boundary: { type: geoshape }
  - apiName: Aircraft
    primaryKey: tail
    titleProperty: tail
    properties:
      tail: { type: string, required: true }
      currentPosition: { type: geopoint }
      fuelPct: { type: double }
  - apiName: VirtualSensor
    primaryKey: id
    titleProperty: id
    datasource:
      connector: extPg
      table: v_sensors
      mode: VIRTUAL
    properties:
      id: { type: string, required: true }
      pos: { type: geopoint }
`)},
	}, ".")
	if ld.HasErrors(false) {
		t.Fatal(ld)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatal(diags)
	}

	// 1. spatialSearchAround withinDistance SQL pushdown + InspectObjectSet dual-side fields.
	dist := 50000.0
	osDef := &ObjectSetDef{
		SpatialSearchAround: &SpatialSearchAroundObjectSet{
			Source: ObjectSetDef{
				Filter: &FilterObjectSet{
					From:  ObjectSetDef{Base: &BaseObjectSet{ObjectType: "StormZone"}},
					Where: &Where{Eq: &Cmp{Field: "severity", Value: "HIGH"}},
				},
			},
			SourceField:    "boundary",
			TargetType:     "Aircraft",
			TargetField:    "currentPosition",
			Predicate:      "withinDistance",
			DistanceMeters: &dist,
		},
	}
	plan, err := InspectObjectSet(ont, osDef, nil)
	if err != nil {
		t.Fatalf("InspectObjectSet: %v", err)
	}
	if plan.Target.Kind != SetTargetObject || plan.Target.Name != "Aircraft" {
		t.Fatalf("unexpected target: %+v", plan.Target)
	}
	hasSrcField, hasTgtField := false, false
	for _, f := range plan.Fields {
		if f.Type == "StormZone" && f.Field == "boundary" {
			hasSrcField = true
		}
		if f.Type == "Aircraft" && f.Field == "currentPosition" {
			hasTgtField = true
		}
	}
	if !hasSrcField || !hasTgtField {
		t.Fatalf("expected both StormZone.boundary and Aircraft.currentPosition in plan.Fields, got %+v", plan.Fields)
	}
	sql, _, _, _, err := CompileObjectSetSearchSQL(ont, ObjectSetSearchQuery{Set: osDef})
	if err != nil {
		t.Fatalf("CompileObjectSetSearchSQL: %v", err)
	}
	if !strings.Contains(sql, "ST_DWithin(") {
		t.Fatalf("expected ST_DWithin in compiled SQL, got:\n%s", sql)
	}

	// 2. Reject distanceMeters > 500,000m.
	tooFar := 500001.0
	osTooFar := &ObjectSetDef{
		SpatialSearchAround: &SpatialSearchAroundObjectSet{
			Source:         ObjectSetDef{Base: &BaseObjectSet{ObjectType: "StormZone"}},
			SourceField:    "boundary",
			TargetType:     "Aircraft",
			TargetField:    "currentPosition",
			Predicate:      "withinDistance",
			DistanceMeters: &tooFar,
		},
	}
	if _, err := InspectObjectSet(ont, osTooFar, nil); !errors.Is(err, ErrInvalidQuery) {
		t.Fatalf("expected ErrInvalidQuery for >500km distance, got %v", err)
	}

	// 3. Reject virtual source or virtual target with ErrVirtualSpatialJoinUnsupported.
	osVirtSrc := &ObjectSetDef{
		SpatialSearchAround: &SpatialSearchAroundObjectSet{
			Source:      ObjectSetDef{Base: &BaseObjectSet{ObjectType: "VirtualSensor"}},
			SourceField: "pos",
			TargetType:  "Aircraft",
			TargetField: "currentPosition",
			Predicate:   "intersects",
		},
	}
	if _, err := InspectObjectSet(ont, osVirtSrc, nil); !errors.Is(err, ErrVirtualSpatialJoinUnsupported) {
		t.Fatalf("expected ErrVirtualSpatialJoinUnsupported for virtual source, got %v", err)
	}
	osVirtTgt := &ObjectSetDef{
		SpatialSearchAround: &SpatialSearchAroundObjectSet{
			Source:      ObjectSetDef{Base: &BaseObjectSet{ObjectType: "StormZone"}},
			SourceField: "boundary",
			TargetType:  "VirtualSensor",
			TargetField: "pos",
			Predicate:   "intersects",
		},
	}
	if _, err := InspectObjectSet(ont, osVirtTgt, nil); !errors.Is(err, ErrVirtualSpatialJoinUnsupported) {
		t.Fatalf("expected ErrVirtualSpatialJoinUnsupported for virtual target, got %v", err)
	}

	// 4. Geohash aggregate SQL compilation (geopoint & geoshape ST_Centroid + auto count + centroid AVG).
	aggSQL, _, groups, metrics, limit, err := CompileAggregateSQL(ont, "Aircraft", AggQuery{
		GroupByBuckets: []GroupBucket{{Field: "currentPosition", Kind: "geohash", Name: "cell", Precision: 5}},
		Metrics:        []Metric{{Op: "avg", Field: "fuelPct", Name: "avgFuel"}},
	})
	if err != nil {
		t.Fatalf("CompileAggregateSQL geohash: %v", err)
	}
	if limit != MaxGeohashBuckets {
		t.Fatalf("expected default geohash limit %d, got %d", MaxGeohashBuckets, limit)
	}
	if len(groups) != 1 || !groups[0].isGeohash || len(metrics) != 2 || metrics[0].name != "count" {
		t.Fatalf("expected 1 geohash group + auto count + avgFuel metrics, got groups=%+v metrics=%+v", groups, metrics)
	}
	for _, want := range []string{"ST_GeoHash(", "AVG(ST_Y(", "AVG(ST_X(", "IS NOT NULL"} {
		if !strings.Contains(aggSQL, want) {
			t.Errorf("expected %q in geohash SQL:\n%s", want, aggSQL)
		}
	}

	shapeSQL, _, _, _, _, err := CompileAggregateSQL(ont, "StormZone", AggQuery{
		GroupByBuckets: []GroupBucket{{Field: "boundary", Kind: "geohash", Precision: 4}},
	})
	if err != nil {
		t.Fatalf("CompileAggregateSQL geoshape geohash: %v", err)
	}
	if !strings.Contains(shapeSQL, "ST_Centroid(") {
		t.Fatalf("expected ST_Centroid for geoshape geohash bucket, got:\n%s", shapeSQL)
	}

	// 5. Scenario CoW spatial normalization (JSON string geopoint/geoshape -> canonical maps) & persisted overlay SQL.
	dirty, _, nextOv, err := FoldScenarioEdits(ont, &ScenarioOverlay{ScenarioID: "ri.scenario.1"}, []Edit{
		{
			Op:      OpCreate,
			Ref:     ObjectRef{Type: "Aircraft", PK: "AC-SCEN"},
			Changes: map[string]any{"tail": "AC-SCEN", "currentPosition": `{"lat": 31.5, "lon": 121.5}`},
		},
		{
			Op:      OpCreate,
			Ref:     ObjectRef{Type: "StormZone", PK: "SZ-SCEN"},
			Changes: map[string]any{"id": "SZ-SCEN", "boundary": `{"type":"Polygon","coordinates":[[[121,31],[122,31],[122,32],[121,32],[121,31]]]}`},
		},
	}, nil)
	if err != nil {
		t.Fatalf("FoldScenarioEdits spatial string normalization: %v", err)
	}
	if len(dirty) != 2 {
		t.Fatalf("expected 2 dirty overlays, got %d", len(dirty))
	}
	posMap, ok := nextOv.Objects["Aircraft"]["AC-SCEN"].FullProps["currentPosition"].(map[string]any)
	if !ok || posMap["lat"] != 31.5 || posMap["lon"] != 121.5 {
		t.Fatalf("expected canonical {lat,lon} map in Scenario FullProps, got %#v", nextOv.Objects["Aircraft"]["AC-SCEN"].FullProps["currentPosition"])
	}
	bndMap, ok := nextOv.Objects["StormZone"]["SZ-SCEN"].FullProps["boundary"].(map[string]any)
	if !ok || bndMap["type"] != "Polygon" {
		t.Fatalf("expected canonical GeoJSON map in Scenario FullProps, got %#v", nextOv.Objects["StormZone"]["SZ-SCEN"].FullProps["boundary"])
	}
	ovSQL, _, _, _, err := CompileSearchSQLWithOverlay(ont, "Aircraft", SearchQuery{}, nextOv)
	if err != nil {
		t.Fatalf("CompileSearchSQLWithOverlay: %v", err)
	}
	if !strings.Contains(ovSQL, "jsonb_typeof(") || !strings.Contains(ovSQL, "ST_GeogFromText(") {
		t.Fatalf("expected persisted overlay spatial JSONB/string decoding SQL:\n%s", ovSQL)
	}
}
