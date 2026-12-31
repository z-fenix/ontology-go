package query

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
)

type stubProvenanceHistoryStore struct {
	*fakeStore
	history map[string][]objstore.ObjectSnapshot
	meta    map[string]*objstore.ObjectRowProvenanceMeta
}

func (s *stubProvenanceHistoryStore) ListObjectHistory(_ context.Context, _, objectType, pk string, _ int) ([]objstore.ObjectSnapshot, error) {
	return s.history[objectType+"/"+pk], nil
}

func (s *stubProvenanceHistoryStore) GetObjectAtTimestamp(_ context.Context, _ *spec.CompiledOntology, _, _ string, _ time.Time) (*objstore.Object, *objstore.ObjectSnapshot, error) {
	return nil, nil, nil
}

func (s *stubProvenanceHistoryStore) GetObjectRowProvenanceMeta(_ context.Context, _ *spec.CompiledOntology, typ, pk string) (*objstore.ObjectRowProvenanceMeta, error) {
	return s.meta[typ+"/"+pk], nil
}

type stubTestEmbedder struct{}

func (stubTestEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{0.6, 0.8}
	}
	return out, nil
}

func (stubTestEmbedder) Dimensions() int { return 2 }

func TestCellMaskingProvenanceHighlightsPolymorphicSearchAndUnits(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: logistics\n  displayName: Logistics\n")},
		"value-types.yaml": {Data: []byte(`
valueTypes:
  - apiName: TempC
    baseType: double
    dimension: temperature
    unit: C
`)},
		"interface-types.yaml": {Data: []byte(`
interfaceTypes:
  - apiName: TrackableAsset
    displayName: Trackable Asset
    properties:
      name: { type: string, required: true }
      region: { type: string, required: true }
`)},
		"object-types.yaml": {Data: []byte(`
objectTypes:
  - apiName: Shipment
    displayName: Shipment
    primaryKey: id
    titleProperty: name
    implements: [TrackableAsset]
    search:
      enabled: true
      textFields: [name]
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      region: { type: string, required: true }
      unitCost:
        type: double
        maskingPolicy:
          combine: ANY
          maskMode: NULL
          bypassRoles: [finance_admin]
          rules:
            - "region == actor.attributes.region"
      contactPhone:
        type: string
        maskingPolicy:
          maskMode: LAST4
          rules:
            - "region == actor.attributes.region"
      secretNote:
        type: string
        sensitivity: CONFIDENTIAL
      emb:
        type: vector(2)
        derivedFrom: name
  - apiName: Container
    displayName: Container
    primaryKey: id
    titleProperty: name
    implements: [TrackableAsset]
    search:
      enabled: true
      textFields: [name]
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      region: { type: string, required: true }
      emb:
        type: vector(2)
        derivedFrom: name
`)},
	}, ".")
	ont, cd := spec.Compile(files)
	if diags := append(ld, cd...); diags.HasErrors(false) {
		t.Fatalf("compile failed: %v", diags)
	}
	ont.Version = 1

	now := time.Now().UTC().Truncate(time.Second)
	fs := &fakeStore{objs: []*objstore.Object{
		{
			Ref: objstore.ObjectRef{Type: "Shipment", PK: "S-CN"}, RID: "ri.o.Shipment.S-CN", Version: 3,
			Props: map[string]any{
				"id": "S-CN", "name": "Turbine Blade Express <Urgent>", "region": "CN",
				"unitCost": 950.0, "contactPhone": "13800138888", "secretNote": "Turbine confidential margin",
			},
		},
		{
			Ref: objstore.ObjectRef{Type: "Container", PK: "C-1"}, RID: "ri.o.Container.C-1", Version: 1,
			Props: map[string]any{"id": "C-1", "name": "Turbine Shipping Container", "region": "CN"},
		},
	}}
	store := &stubProvenanceHistoryStore{
		fakeStore: fs,
		history: map[string][]objstore.ObjectSnapshot{
			"Shipment/S-CN": {
				{
					Version: 3, Op: "MODIFY", Source: "ACTION", Actor: "user:alice", ActionRID: "ri.act.1",
					ChangedFields: []string{"name", "unitCost", "contactPhone"}, RecordedAt: now,
				},
				{
					Version: 1, Op: "SYNC", Source: "DATASOURCE", Actor: "datasource:erp_pg",
					ChangedFields: []string{"id", "region", "secretNote"}, RecordedAt: now.Add(-time.Hour),
				},
			},
		},
	}

	osSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var id string
		var score float64
		if strings.Contains(r.URL.Path, "shipment") {
			id, score = "S-CN", 5.2
		} else {
			id, score = "C-1", 4.1
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"hits": map[string]any{
				"total": map[string]any{"value": 1},
				"hits":  []map[string]any{{"_id": id, "_score": score}},
			},
		})
	}))
	defer osSrv.Close()

	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      store,
		Authz:      authz.AllowAll{},
		Clearances: authz.Clearances{"finance": spec.SensConfidential},
		OpenSearch: &search.Client{URL: osSrv.URL},
		Embedder:   stubTestEmbedder{},
	}

	euCaller := Caller{ID: "bob", Attributes: map[string]any{"region": "EU"}}
	cnCaller := Caller{ID: "alice", Groups: []string{"finance"}, Attributes: map[string]any{"region": "CN"}}

	// 1. Cell masking on read + Layer 8 explain.
	viewEU, _, err := svc.Get(context.Background(), euCaller, nil, "Shipment", "S-CN")
	if err != nil {
		t.Fatalf("Get EU: %v", err)
	}
	if viewEU.Properties["unitCost"] != nil {
		t.Fatalf("expected unitCost masked to nil for EU caller, got %v", viewEU.Properties["unitCost"])
	}
	if viewEU.Properties["contactPhone"] != "****8888" {
		t.Fatalf("expected contactPhone LAST4 ****8888, got %v", viewEU.Properties["contactPhone"])
	}
	explainEU, err := svc.ExplainObjectSecurity(context.Background(), euCaller, SecurityExplainRequest{ObjectType: "Shipment", PK: "S-CN"})
	if err != nil {
		t.Fatalf("Explain EU: %v", err)
	}
	if len(explainEU.Layers) != 9 || explainEU.Layers[7].Layer != "L8_CELL_MASKING" || explainEU.Layers[7].Status != LayerStatusPartial || explainEU.Layers[8].Layer != "L9_PURPOSE_BINDING" {
		t.Fatalf("expected Layer 8 L8_CELL_MASKING PARTIAL and Layer 9 L9_PURPOSE_BINDING, got %+v", explainEU.Layers)
	}

	// 2. Cell provenance strips masked & redacted fields for EU caller, shows all for CN+finance caller.
	provEU, err := svc.GetObjectProvenance(context.Background(), euCaller, nil, "Shipment", "S-CN")
	if err != nil {
		t.Fatalf("GetObjectProvenance EU: %v", err)
	}
	if _, leaked := provEU.Properties["unitCost"]; leaked {
		t.Fatalf("masked property unitCost leaked into provenance!")
	}
	if _, leaked := provEU.Properties["contactPhone"]; leaked {
		t.Fatalf("LAST4-masked property contactPhone leaked into provenance!")
	}
	if _, leaked := provEU.Properties["secretNote"]; leaked {
		t.Fatalf("redacted secretNote leaked into provenance!")
	}
	if p := provEU.Properties["name"]; p.Source != "ACTION" || p.ActionRID != "ri.act.1" || p.Actor != "user:alice" {
		t.Fatalf("unexpected provenance for name: %+v", p)
	}
	if p := provEU.Properties["region"]; p.Source != "DATASOURCE" || p.SourceID != "erp_pg" {
		t.Fatalf("unexpected provenance for region: %+v", p)
	}
	provCN, err := svc.GetObjectProvenance(context.Background(), cnCaller, nil, "Shipment", "S-CN")
	if err != nil {
		t.Fatalf("GetObjectProvenance CN: %v", err)
	}
	if provCN.Properties["unitCost"].Source != "ACTION" || provCN.Properties["secretNote"].Source != "DATASOURCE" {
		t.Fatalf("expected unmasked provenance for CN finance caller, got %+v", provCN.Properties)
	}

	// 3. Polymorphic Interface Hybrid Search & Multi-Type Hybrid Search + redaction-safe XSS-escaped highlights + _objectType facet.
	ifacePage, err := svc.InterfaceHybridSearch(context.Background(), euCaller, "TrackableAsset", HybridSearchRequest{
		Query:     "Turbine",
		Highlight: true,
		Facets:    []FacetRequest{{Field: "_objectType"}},
	})
	if err != nil {
		t.Fatalf("InterfaceHybridSearch: %v", err)
	}
	if len(ifacePage.Data) != 2 {
		t.Fatalf("expected 2 polymorphic hits (Shipment + Container), got %d", len(ifacePage.Data))
	}
	if len(ifacePage.Facets["_objectType"]) != 2 {
		t.Fatalf("expected _objectType facet buckets for 2 types, got %+v", ifacePage.Facets)
	}
	for _, h := range ifacePage.Data {
		if _, leaked := h.Highlights["secretNote"]; leaked {
			t.Fatalf("redacted secretNote leaked in highlights: %+v", h.Highlights)
		}
		if h.Type == "Shipment" {
			snips := h.Highlights["name"]
			if len(snips) == 0 || !strings.Contains(snips[0], "<mark>Turbine</mark>") || !strings.Contains(snips[0], "&lt;Urgent&gt;") {
				t.Fatalf("expected XSS-safe highlighted snippet, got %v", snips)
			}
		}
	}

	multiPage, err := svc.MultiObjectHybridSearch(context.Background(), euCaller, MultiObjectHybridSearchRequest{
		Query:     "Turbine",
		Highlight: true,
		Facets:    []FacetRequest{{Field: "_objectType"}},
	})
	if err != nil || len(multiPage.Data) != 2 {
		t.Fatalf("MultiObjectHybridSearch: len=%d err=%v", len(multiPage.Data), err)
	}

	// 4. HTTP route routing check (no chi collision between /objects/search/hybrid and /objects/{type}/...).
	h := &Handler{Service: svc, Ontology: "logistics", Auth: auth.HeaderAuthenticator{}}
	router := h.Routes()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/logistics/objects/search/hybrid", strings.NewReader(`{"query":"Turbine","highlight":true}`))
	req.Header.Set("X-Actor", "user:bob")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /objects/search/hybrid expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	reqProv := httptest.NewRequest(http.MethodGet, "/api/v1/ontologies/logistics/objects/Shipment/S-CN/provenance", nil)
	reqProv.Header.Set("X-Actor", "user:bob")
	recProv := httptest.NewRecorder()
	router.ServeHTTP(recProv, reqProv)
	if recProv.Code != http.StatusOK {
		t.Fatalf("GET /objects/Shipment/S-CN/provenance expected 200, got %d: %s", recProv.Code, recProv.Body.String())
	}

	// 5. Quiver TimeSeries formula convertUnit step.
	series, err := RunTimeSeriesFormulaPipeline(
		map[string][]TimeSeriesPoint{"temp": {{Timestamp: now, Value: 0}, {Timestamp: now.Add(time.Minute), Value: 100}}},
		map[string]string{"temp": "C"},
		[]TimeSeriesFormulaStep{{Output: "tempF", Op: "convertUnit", Input: "temp", ToUnit: "F"}},
	)
	if err != nil {
		t.Fatalf("convertUnit formula: %v", err)
	}
	last := series[len(series)-1]
	if last.Unit != "F" || math.Abs(last.Points[0].Value-32) > 1e-6 || math.Abs(last.Points[1].Value-212) > 1e-6 {
		t.Fatalf("unexpected convertUnit formula output: %+v", last)
	}
}
