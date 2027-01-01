package query

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

type keysetTemporalStubStore struct {
	objs map[string][]*objstore.Object
}

func (s *keysetTemporalStubStore) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, r := range refs {
		for _, o := range s.objs[r.Type] {
			if o.Ref.PK == r.PK {
				out[r] = o
			}
		}
	}
	return out, nil
}

func (s *keysetTemporalStubStore) Links(_ context.Context, _ *spec.CompiledOntology, _ objstore.ObjectRef, _ string, _ int) ([]*objstore.Object, error) {
	return nil, nil
}

func (s *keysetTemporalStubStore) Search(_ context.Context, _ *spec.CompiledOntology, typ string, _ objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	return s.objs[typ], false, nil
}

func (s *keysetTemporalStubStore) Aggregate(_ context.Context, _ *spec.CompiledOntology, _ string, _ objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}

func (s *keysetTemporalStubStore) ReconstructObjectsAt(_ context.Context, _ *spec.CompiledOntology, _ string, _ time.Time, _ int) ([]*objstore.Object, error) {
	return nil, objstore.ErrAsOfScanLimitExceeded
}

func (s *keysetTemporalStubStore) ReconstructM2MLinksAt(_ context.Context, _ *spec.CompiledOntology, _ *spec.LinkType, _ time.Time) ([]objstore.TemporalLinkEdge, error) {
	return nil, nil
}

func (s *keysetTemporalStubStore) ReconstructObjectAt(_ context.Context, _ *spec.CompiledOntology, typ, pk string, _ time.Time) (*objstore.Object, error) {
	for _, o := range s.objs[typ] {
		if o.Ref.PK == pk {
			return o, nil
		}
	}
	return nil, nil
}

func (s *keysetTemporalStubStore) ReconstructObjectsBatchAt(_ context.Context, _ *spec.CompiledOntology, typ, afterPK string, _ time.Time, batchSize int) ([]*objstore.Object, string, bool, error) {
	all := s.objs[typ]
	var out []*objstore.Object
	var lastPK string
	more := false
	for _, o := range all {
		if afterPK != "" && o.Ref.PK <= afterPK {
			continue
		}
		if len(out) >= batchSize {
			more = true
			break
		}
		out = append(out, o)
		lastPK = o.Ref.PK
	}
	return out, lastPK, more, nil
}

func TestAsOfKeysetCursorPaginationWithoutScanLimitExceeded(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: temporal_ks\n  displayName: Temporal Keyset\n")},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Asset
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      status: { type: string }
`)},
	}, ".")
	if ld.HasErrors(false) {
		t.Fatal(ld)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatal(diags)
	}
	ont.Version = 1

	// Create 1,250 historical objects (> MaxPageSize=1000) while ReconstructObjectsAt would fail with 422 ASOF_SCAN_LIMIT_EXCEEDED!
	objs := make([]*objstore.Object, 0, 1250)
	for i := 0; i < 1250; i++ {
		pk := fmt.Sprintf("A-%04d", i)
		status := "ACTIVE"
		if i%5 == 0 {
			status = "ARCHIVED"
		}
		objs = append(objs, &objstore.Object{
			Ref:   objstore.ObjectRef{Type: "Asset", PK: pk},
			RID:   "ri.temporal_ks.asset." + pk,
			Props: map[string]any{"id": pk, "name": "Asset " + pk, "status": status},
		})
	}
	svc := &Service{
		Ontologies: fakeOnt{o: ont},
		Store:      &keysetTemporalStubStore{objs: map[string][]*objstore.Object{"Asset": objs}},
	}
	asOf := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// 1. O(1) GetAt succeeds without touching full scan.
	v, _, err := svc.GetAt(context.Background(), Caller{ID: "u1"}, nil, "Asset", "A-0420", asOf)
	if err != nil || v == nil || v.PK != "A-0420" {
		t.Fatalf("GetAt O(1) failed: v=%+v err=%v", v, err)
	}

	// 2. Paginate all ACTIVE objects (1,000 matching out of 1,250) using zero-OFFSET asof_ks: cursor tokens.
	var collected []string
	token := ""
	pages := 0
	for {
		page, err := svc.Search(context.Background(), Caller{ID: "u1"}, "Asset", SearchRequest{
			Where:     &objstore.Where{Eq: &objstore.Cmp{Field: "status", Value: "ACTIVE"}},
			PageSize:  300,
			PageToken: token,
			AsOf:      asOf.Format(time.RFC3339),
		})
		if err != nil {
			t.Fatalf("page %d keyset asOf search failed: %v", pages, err)
		}
		pages++
		for _, item := range page.Data {
			collected = append(collected, item.PK)
		}
		if page.NextPageToken == "" {
			break
		}
		if !strings.HasPrefix(page.NextPageToken, asOfKeysetTokenPrefix) {
			t.Fatalf("expected asof_ks: keyset token, got %q", page.NextPageToken)
		}
		token = page.NextPageToken
	}
	if len(collected) != 1000 || pages != 4 {
		t.Fatalf("expected 1000 ACTIVE objects across 4 keyset pages, got %d across %d pages", len(collected), pages)
	}
}

func TestCrossStorageSpatialSearchAroundVirtualAndMaterialized(t *testing.T) {
	// Serve VirtualRadar over a local REST virtual table connector.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"id": "VR-SHA", "pos": map[string]any{"lat": 31.23, "lon": 121.47}},
			{"id": "VR-BJS", "pos": map[string]any{"lat": 39.90, "lon": 116.40}},
		})
	}))
	defer srv.Close()
	t.Setenv("TEST_RADAR_URL", srv.URL)

	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: cross_geo
  displayName: Cross Storage Spatial
  connectors:
    radarApi:
      kind: rest
      baseUrl: ` + srv.URL + `
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: VirtualRadar
    primaryKey: id
    titleProperty: id
    datasource:
      connector: radarApi
      endpoint: /radars
      mode: VIRTUAL
    properties:
      id: { type: string, required: true }
      pos: { type: geopoint }
  - apiName: StormZone
    primaryKey: zoneId
    titleProperty: zoneId
    properties:
      zoneId: { type: string, required: true }
      boundary:
        type: geoshape
        sensitivity: CONFIDENTIAL
`)},
	}, ".")
	if ld.HasErrors(false) {
		t.Fatal(ld)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatal(diags)
	}
	ont.Version = 1

	shanghaiPoly := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{121.0, 31.0}, {122.0, 31.0}, {122.0, 32.0}, {121.0, 32.0}, {121.0, 31.0},
		}},
	}
	store := &fakeStore{
		objs: []*objstore.Object{
			{
				Ref:   objstore.ObjectRef{Type: "StormZone", PK: "SZ-SHA"},
				RID:   "ri.cross_geo.storm_zone.SZ-SHA",
				Props: map[string]any{"zoneId": "SZ-SHA", "boundary": shanghaiPoly},
			},
		},
	}
	vexec := NewVirtualTableExecutor(nil, nil)
	vexec.HTTPClient = srv.Client()
	svc := &Service{
		Ontologies: fakeOnt{o: ont},
		Store:      store,
		Virtual:    vexec,
	}

	hq := Caller{ID: "hq", Clearance: "CONFIDENTIAL"}
	intern := Caller{ID: "intern", Clearance: "INTERNAL"}

	// 1. VIRTUAL -> MATERIALIZED: VirtualRadar intersects StormZone -> SZ-SHA.
	v2m := objstore.ObjectSetDef{
		SpatialSearchAround: &objstore.SpatialSearchAroundObjectSet{
			Source:      objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "VirtualRadar"}},
			SourceField: "pos",
			TargetType:  "StormZone",
			TargetField: "boundary",
			Predicate:   "intersects",
		},
	}
	page, err := svc.ObjectSetSearch(context.Background(), hq, ObjectSetSearchRequest{ObjectSet: v2m})
	if err != nil {
		t.Fatalf("VIRTUAL -> MATERIALIZED spatialSearchAround failed: %v", err)
	}
	if len(page.Data) != 1 || page.Data[0].PK != "SZ-SHA" {
		t.Fatalf("expected [SZ-SHA], got %+v", page.Data)
	}

	// 2. MATERIALIZED -> VIRTUAL: StormZone contains VirtualRadar -> VR-SHA only (VR-BJS excluded).
	m2v := objstore.ObjectSetDef{
		SpatialSearchAround: &objstore.SpatialSearchAroundObjectSet{
			Source:      objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "StormZone"}},
			SourceField: "boundary",
			TargetType:  "VirtualRadar",
			TargetField: "pos",
			Predicate:   "within",
		},
	}
	m2vPage, err := svc.ObjectSetSearch(context.Background(), hq, ObjectSetSearchRequest{ObjectSet: m2v})
	if err != nil {
		t.Fatalf("MATERIALIZED -> VIRTUAL spatialSearchAround failed: %v", err)
	}
	if len(m2vPage.Data) != 1 || m2vPage.Data[0].PK != "VR-SHA" {
		t.Fatalf("expected [VR-SHA], got %+v", m2vPage.Data)
	}

	// 3. Low-clearance caller gets 403 FIELD_NOT_PERMITTED on CONFIDENTIAL StormZone.boundary (zero side-channel leak!).
	if _, err := svc.ObjectSetSearch(context.Background(), intern, ObjectSetSearchRequest{ObjectSet: m2v}); err == nil {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED for intern on CONFIDENTIAL boundary")
	} else if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusForbidden || ae.Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED, got %v", err)
	}
}
