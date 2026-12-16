package objstore

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func spatialStructOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mro\n")},
		"hangar.yaml": {Data: []byte(`
objectType:
  apiName: HangarAsset
  primaryKey: assetId
  titleProperty: assetId
  properties:
    assetId: { type: string, required: true }
    coords: geopoint
    meta:
      type: struct
      fields:
        airport: { type: string, required: true }
        bay: integer
        gateCoords: geopoint
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}
	return ont
}

func TestStructValidationSpatialSQLAndEvalWhere(t *testing.T) {
	ont := spatialStructOntology(t)
	ot := ont.ObjectTypes["HangarAsset"]

	// 1. ValidateStructValue & ParseGeoPointValue
	if _, err := ValidateStructValue(ont, ot.Properties["meta"].Fields, map[string]any{"bay": 3}); err == nil {
		t.Fatal("missing required struct field 'airport' must be rejected")
	}
	if _, err := ValidateStructValue(ont, ot.Properties["meta"].Fields, map[string]any{"airport": "SIN", "unknown": 1}); err == nil {
		t.Fatal("unknown struct field must be rejected")
	}
	if _, err := ParseGeoPointValue(map[string]any{"lat": 95.0, "lon": 103.9}); err == nil {
		t.Fatal("out-of-range latitude must be rejected")
	}
	if gp, err := ParseGeoPointValue("SRID=4326;POINT(103.9915 1.3644)"); err != nil || gp.Lat != 1.3644 || gp.Lon != 103.9915 {
		t.Fatalf("ParseGeoPointValue(EWKT) = %+v, err=%v", gp, err)
	}
	if gp, err := ParseGeoPointValue(`{"type":"Point","coordinates":[103.9915,1.3644]}`); err != nil || gp.Lat != 1.3644 || gp.Lon != 103.9915 {
		t.Fatalf("ParseGeoPointValue(GeoJSON) = %+v, err=%v", gp, err)
	}

	// 2. CompileSearchSQL with dotted struct subfield + native PostGIS ST_DWithin & ST_MakeEnvelope
	w := &Where{
		And: []Where{
			{Eq: &Cmp{Field: "meta.airport", Value: "SIN"}},
			{Gte: &Cmp{Field: "meta.bay", Value: 2}},
			{WithinDistance: &WithinDistanceCmp{
				Field:          "coords",
				Center:         GeoPoint{Lat: 1.3644, Lon: 103.9915}, // Changi Airport
				DistanceMeters: 5000,
			}},
			{WithinBoundingBox: &WithinBoundingBoxCmp{
				Field:       "meta.gateCoords",
				TopLeft:     GeoPoint{Lat: 1.50, Lon: 103.80},
				BottomRight: GeoPoint{Lat: 1.20, Lon: 104.10},
			}},
		},
	}

	q := SearchQuery{
		Where:   w,
		OrderBy: []OrderBy{{Field: "meta.bay", Direction: "desc"}},
		Limit:   10,
	}
	sqlPostGIS, _, _, _, err := CompileSearchSQL(ont, "HangarAsset", q)
	if err != nil {
		t.Fatalf("CompileSearchSQL: %v", err)
	}
	if !strings.Contains(sqlPostGIS, `ST_DWithin("t0"."coords"`) || !strings.Contains(sqlPostGIS, "ST_MakeEnvelope(") {
		t.Errorf("expected native PostGIS ST_DWithin & ST_MakeEnvelope SQL, got:\n%s", sqlPostGIS)
	}
	fields, err := QueryFields(ont, "HangarAsset", w, []string{"meta.bay"})
	if err != nil {
		t.Fatalf("QueryFields: %v", err)
	}
	// Field tracking records parent struct property "meta" and "coords".
	var sawMeta, sawCoords bool
	for _, f := range fields {
		if f.Field == "meta" {
			sawMeta = true
		}
		if f.Field == "coords" {
			sawCoords = true
		}
	}
	if !sawMeta || !sawCoords {
		t.Errorf("tracked fields = %+v", fields)
	}

	// 3. In-memory EvalWhere matches Changi (~0m) and rejects Kuala Lumpur (~300km).
	changiProps := map[string]any{
		"assetId": "H-1",
		"coords":  map[string]any{"lat": 1.3650, "lon": 103.9920},
		"meta": map[string]any{
			"airport":    "SIN",
			"bay":        4,
			"gateCoords": map[string]any{"lat": 1.3645, "lon": 103.9910},
		},
	}
	if ok, err := EvalWhere(ot, changiProps, w); err != nil || !ok {
		t.Fatalf("EvalWhere(Changi) = %v, err=%v", ok, err)
	}
	klProps := map[string]any{
		"assetId": "H-2",
		"coords":  map[string]any{"lat": 2.7456, "lon": 101.7072}, // KUL
		"meta": map[string]any{
			"airport":    "SIN",
			"bay":        4,
			"gateCoords": map[string]any{"lat": 1.3645, "lon": 103.9910},
		},
	}
	if ok, err := EvalWhere(ot, klProps, w); err != nil || ok {
		t.Fatalf("EvalWhere(KUL) = %v, err=%v (must be false)", ok, err)
	}
}

func TestScenarioOverlaySQLRewriteAndFolding(t *testing.T) {
	ont := spatialStructOntology(t)
	baseRef := ObjectRef{Type: "HangarAsset", PK: "H-1"}
	delRef := ObjectRef{Type: "HangarAsset", PK: "H-2"}
	newRef := ObjectRef{Type: "HangarAsset", PK: "H-3"}
	baseline := map[ObjectRef]*Object{
		baseRef: {Ref: baseRef, Version: 4, Props: map[string]any{"assetId": "H-1", "meta": map[string]any{"airport": "SIN", "bay": 1}}},
		delRef:  {Ref: delRef, Version: 2, Props: map[string]any{"assetId": "H-2", "meta": map[string]any{"airport": "SIN", "bay": 2}}},
	}
	dirtyObjs, _, ov, err := FoldScenarioEdits(ont, nil, []Edit{
		{Op: OpModify, Ref: baseRef, Changes: map[string]any{"meta": map[string]any{"airport": "SIN", "bay": 9}}},
		{Op: OpDelete, Ref: delRef},
		{Op: OpCreate, Ref: newRef, Changes: map[string]any{"meta": map[string]any{"airport": "HKG", "bay": 5}}},
	}, baseline)
	if err != nil {
		t.Fatalf("FoldScenarioEdits: %v", err)
	}
	if len(dirtyObjs) != 3 {
		t.Fatalf("dirtyObjs = %d, want 3", len(dirtyObjs))
	}
	// Chain a second edit on H-1 and confirm BaseVersion remains 4 while SimVersion advances to 6.
	_, _, ov, err = FoldScenarioEdits(ont, ov, []Edit{
		{Op: OpModify, Ref: baseRef, Changes: map[string]any{"coords": map[string]any{"lat": 1.36, "lon": 103.99}}},
	}, baseline)
	if err != nil {
		t.Fatalf("FoldScenarioEdits step 2: %v", err)
	}
	if got := ov.Objects["HangarAsset"]["H-1"]; got.BaseVersion != 4 || got.SimVersion != 6 {
		t.Fatalf("H-1 overlay versions = base:%d sim:%d, want base:4 sim:6", got.BaseVersion, got.SimVersion)
	}

	sql, args, _, _, err := CompileSearchSQLWithOverlay(ont, "HangarAsset", SearchQuery{
		Where: &Where{Eq: &Cmp{Field: "meta.airport", Value: "SIN"}},
		Limit: 10,
	}, ov)
	if err != nil {
		t.Fatalf("CompileSearchSQLWithOpts: %v", err)
	}
	if !strings.Contains(sql, "UNION ALL") || !strings.Contains(sql, "NOT (") || len(args) == 0 {
		t.Fatalf("expected UNION ALL overlay rewrite SQL, got:\n%s", sql)
	}

	coalesced := CoalesceScenarioEdits(ont, ov)
	if len(coalesced) != 3 {
		t.Fatalf("CoalesceScenarioEdits = %+v, want 3 edits (CREATE H-3, MODIFY H-1, DELETE H-2)", coalesced)
	}
}
