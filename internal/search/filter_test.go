package search

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func TestCompileWhereUsesKeywordSubfieldForTextAndConfidentialFailsAfterRecordingField(t *testing.T) {
	ot := fixtureType()
	w := &objstore.Where{
		And: []objstore.Where{
			{Eq: &objstore.Cmp{Field: "summary", Value: "brakes"}},
			{Gte: &objstore.Cmp{Field: "priority", Value: 2}},
		},
	}
	dsl, fields, err := CompileWhere(ot, w)
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) != 2 {
		t.Fatalf("fields = %v", fields)
	}
	raw, _ := json.Marshal(dsl)
	s := string(raw)
	// summary is in TextFields -> must target summary.keyword for exact term filter.
	if want := `"summary.keyword":"brakes"`; !containsStr(s, want) {
		t.Errorf("expected %s in %s", want, s)
	}
	if want := `"priority":{"gte":2}`; !containsStr(s, want) {
		t.Errorf("expected %s in %s", want, s)
	}

	// Confidential field: still returned in fields (so query-service can return 403 FIELD_NOT_PERMITTED
	// for callers without clearance) while returning ErrFieldNotIndexed.
	_, secretFields, err := CompileWhere(ot, &objstore.Where{Eq: &objstore.Cmp{Field: "secretNote", Value: "x"}})
	if !errors.Is(err, ErrFieldNotIndexed) || len(secretFields) != 1 || secretFields[0].Field != "secretNote" {
		t.Fatalf("confidential field: fields=%v err=%v", secretFields, err)
	}

	// Link filter is rejected with ErrUnsupportedFilter.
	_, _, err = CompileWhere(ot, &objstore.Where{Link: &objstore.LinkCmp{Path: "aircraft"}})
	if !errors.Is(err, ErrUnsupportedFilter) {
		t.Fatalf("link filter err = %v", err)
	}
}

func TestMappingHashAndSwapAlias(t *testing.T) {
	s1, m1, err := BuildMapping(fixtureType(), 8)
	if err != nil {
		t.Fatal(err)
	}
	h1, err := MappingHash(s1, m1)
	if err != nil || len(h1) != 64 {
		t.Fatalf("hash = %q, %v", h1, err)
	}
	ot2 := fixtureType()
	ot2.Search.Analyzer = "english"
	s2, m2, _ := BuildMapping(ot2, 8)
	h2, _ := MappingHash(s2, m2)
	if h1 == h2 {
		t.Fatal("different analyzers must produce different mapping hashes")
	}

	var deleted []string
	var aliasBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/_alias/onto-mro-work_order":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodHead && r.URL.Path == "/onto-mro-work_order":
			w.WriteHeader(http.StatusOK) // bare index exists
		case r.Method == http.MethodDelete:
			deleted = append(deleted, r.URL.Path)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/_aliases":
			_ = json.NewDecoder(r.Body).Decode(&aliasBody)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL}
	targets, bare, err := c.AliasTargets(context.Background(), "onto-mro-work_order")
	if err != nil || !bare || len(targets) != 0 {
		t.Fatalf("AliasTargets = %v, bare=%v, err=%v", targets, bare, err)
	}
	phys := PhysicalIndexName("onto-mro-work_order", h2)
	if err := c.SwapAlias(context.Background(), "onto-mro-work_order", phys, targets, bare); err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 1 || deleted[0] != "/onto-mro-work_order" || aliasBody["actions"] == nil {
		t.Fatalf("deleted=%v aliasBody=%v", deleted, aliasBody)
	}
}

func TestCompileWhereSpatialAndTypedStruct(t *testing.T) {
	ot := fixtureType()
	ot.Properties["location"] = &spec.Property{APIName: "location", Type: spec.TypeRef{Base: spec.TGeoPoint}, Sensitivity: spec.SensInternal}
	ot.Properties["hangarMeta"] = &spec.Property{
		APIName: "hangarMeta", Type: spec.TypeRef{Base: spec.TStruct}, Sensitivity: spec.SensInternal,
		Fields: map[string]*spec.StructField{
			"airport": {APIName: "airport", Type: spec.TypeRef{Base: spec.TString}},
			"coords":  {APIName: "coords", Type: spec.TypeRef{Base: spec.TGeoPoint}},
		},
	}
	ot.PropertyOrder = append(ot.PropertyOrder, "location", "hangarMeta")

	_, mappings, err := BuildMapping(ot, 8)
	if err != nil {
		t.Fatal(err)
	}
	rawMap, _ := json.Marshal(mappings)
	if !containsStr(string(rawMap), `"hangar_meta":{"dynamic":false`) || !containsStr(string(rawMap), `"geo_point"`) {
		t.Errorf("mappings = %s", rawMap)
	}

	w := &objstore.Where{
		And: []objstore.Where{
			{Eq: &objstore.Cmp{Field: "hangarMeta.airport", Value: "SIN"}},
			{WithinDistance: &objstore.WithinDistanceCmp{
				Field:          "location",
				Center:         objstore.GeoPoint{Lat: 1.3644, Lon: 103.9915},
				DistanceMeters: 2500,
			}},
			{WithinBoundingBox: &objstore.WithinBoundingBoxCmp{
				Field:       "hangarMeta.coords",
				TopLeft:     objstore.GeoPoint{Lat: 1.5, Lon: 103.5},
				BottomRight: objstore.GeoPoint{Lat: 1.2, Lon: 104.2},
			}},
		},
	}
	dsl, fields, err := CompileWhere(ot, w)
	if err != nil {
		t.Fatalf("CompileWhere: %v", err)
	}
	rawDSL, _ := json.Marshal(dsl)
	s := string(rawDSL)
	if !containsStr(s, `"hangar_meta.airport":"SIN"`) || !containsStr(s, `"geo_distance"`) || !containsStr(s, `"geo_bounding_box"`) {
		t.Errorf("DSL = %s", s)
	}
	if len(fields) != 3 {
		t.Errorf("fields = %+v", fields)
	}
}

func containsStr(haystack, needle string) bool {
	return len(needle) <= len(haystack) && (haystack == needle || indexOf(haystack, needle) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
