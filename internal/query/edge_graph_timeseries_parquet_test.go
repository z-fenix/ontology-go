package query

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/parquet-go/parquet-go"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

type weightedEdgeRef struct {
	ref   objstore.ObjectRef
	props map[string]any
}

type weightedGraphStore struct {
	objs  map[objstore.ObjectRef]*objstore.Object
	links map[string][]weightedEdgeRef
}

func (s *weightedGraphStore) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := make(map[objstore.ObjectRef]*objstore.Object, len(refs))
	for _, r := range refs {
		if o, ok := s.objs[r]; ok {
			cp := *o
			out[r] = &cp
		}
	}
	return out, nil
}

func (s *weightedGraphStore) Links(_ context.Context, _ *spec.CompiledOntology, from objstore.ObjectRef, nav string, _ int) ([]*objstore.Object, error) {
	key := from.Type + ":" + from.PK + ":" + nav
	var out []*objstore.Object
	for _, er := range s.links[key] {
		if o, ok := s.objs[er.ref]; ok {
			cp := *o
			ep := make(map[string]any, len(er.props))
			for k, v := range er.props {
				ep[k] = v
			}
			cp.EdgeProps = ep
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (s *weightedGraphStore) Search(context.Context, *spec.CompiledOntology, string, objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	return nil, false, nil
}
func (s *weightedGraphStore) Aggregate(context.Context, *spec.CompiledOntology, string, objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}

func TestWeightedDijkstraShortestPathAndWeightedPageRank(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "logistics_net",
		Version: 1,
		ObjectTypes: map[string]*spec.ObjectType{
			"Hub": {
				APIName:       "Hub",
				PrimaryKey:    "id",
				TitleProperty: "name",
				PropertyOrder: []string{"id", "name"},
				Properties: map[string]*spec.Property{
					"id":   {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
					"name": {APIName: "name", Type: spec.TypeRef{Base: spec.TString}},
				},
			},
		},
		LinkTypes: map[string]*spec.LinkType{
			"route": {
				APIName:       "route",
				From:          spec.LinkSide{ObjectType: "Hub", APIName: "outbound", Cardinality: "MANY"},
				To:            spec.LinkSide{ObjectType: "Hub", APIName: "inbound", Cardinality: "MANY"},
				JoinTable:     &spec.JoinTable{Table: "obj.routes", FromColumn: "from_pk", ToColumn: "to_pk"},
				PropertyOrder: []string{"transitCost", "region", "secretMargin"},
				Properties: map[string]*spec.Property{
					"transitCost": {APIName: "transitCost", Type: spec.TypeRef{Base: spec.TDouble}},
					"region":      {APIName: "region", Type: spec.TypeRef{Base: spec.TString}},
					"secretMargin": {
						APIName:     "secretMargin",
						Type:        spec.TypeRef{Base: spec.TDouble},
						Sensitivity: spec.SensConfidential,
						MaskingPolicy: &spec.PropertyMaskingPolicy{
							Combine:  "ALL",
							MaskMode: "NULL",
							Rules:    []spec.RestrictedViewRule{{Expr: "'finance' IN actor.groups"}},
						},
					},
				},
			},
		},
	}

	mkHub := func(pk string) *objstore.Object {
		return &objstore.Object{
			Ref:   objstore.ObjectRef{Type: "Hub", PK: pk},
			Props: map[string]any{"id": pk, "name": "Hub-" + pk},
		}
	}

	// Graph: A -> C direct costs 10.0, but A -> B (2.0) -> C (3.0) costs 5.0!
	// Also C -> D has negative weight (-1.0) to test 422 NEGATIVE_EDGE_WEIGHT.
	st := &weightedGraphStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "Hub", PK: "A"}: mkHub("A"),
			{Type: "Hub", PK: "B"}: mkHub("B"),
			{Type: "Hub", PK: "C"}: mkHub("C"),
			{Type: "Hub", PK: "D"}: mkHub("D"),
		},
		links: map[string][]weightedEdgeRef{
			"Hub:A:outbound": {
				{ref: objstore.ObjectRef{Type: "Hub", PK: "C"}, props: map[string]any{"transitCost": 10.0, "region": "APAC", "secretMargin": 1.0}},
				{ref: objstore.ObjectRef{Type: "Hub", PK: "B"}, props: map[string]any{"transitCost": 2.0, "region": "APAC", "secretMargin": 1.0}},
			},
			"Hub:B:outbound": {
				{ref: objstore.ObjectRef{Type: "Hub", PK: "C"}, props: map[string]any{"transitCost": 3.0, "region": "APAC", "secretMargin": 1.0}},
			},
			"Hub:C:outbound": {
				{ref: objstore.ObjectRef{Type: "Hub", PK: "D"}, props: map[string]any{"transitCost": -1.0, "region": "APAC", "secretMargin": 1.0}},
			},
		},
	}

	clearances, _ := authz.ParseClearances("ops:INTERNAL,finance:CONFIDENTIAL")
	svc := &Service{
		Ontologies: quiverTestOntSource{ont: ont},
		Store:      st,
		Authz:      authz.AllowAll{},
		Clearances: clearances,
	}
	opsCaller := Caller{ID: "alice", Groups: []string{"ops"}, Clearance: "INTERNAL"}

	// 1. Weighted Dijkstra picks A -> B -> C (totalWeight=5.0) over direct 1-hop A -> C (10.0).
	res, err := svc.ShortestPath(context.Background(), opsCaller, ShortestPathRequest{
		From:           GraphNodeRef{ObjectType: "Hub", PK: "A"},
		To:             GraphNodeRef{ObjectType: "Hub", PK: "C"},
		LinkTypes:      []string{"outbound"},
		WeightProperty: "transitCost",
		MaxHops:        4,
	})
	if err != nil {
		t.Fatalf("weighted ShortestPath failed: %v", err)
	}
	if !res.Found || res.Hops != 2 || res.TotalWeight == nil || math.Abs(*res.TotalWeight-5.0) > 1e-9 {
		t.Fatalf("expected A->B->C totalWeight=5.0, got found=%v hops=%d totalWeight=%v", res.Found, res.Hops, res.TotalWeight)
	}
	if len(res.Path) != 3 || res.Path[1].PK != "B" {
		t.Fatalf("expected intermediate node B, got %+v", res.Path)
	}

	// 2. Negative edge weight returns 422 NEGATIVE_EDGE_WEIGHT.
	_, err = svc.ShortestPath(context.Background(), opsCaller, ShortestPathRequest{
		From:           GraphNodeRef{ObjectType: "Hub", PK: "C"},
		To:             GraphNodeRef{ObjectType: "Hub", PK: "D"},
		LinkTypes:      []string{"outbound"},
		WeightProperty: "transitCost",
	})
	var ae *apperr.Error
	if !asErr(err, &ae) || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "NEGATIVE_EDGE_WEIGHT" {
		t.Fatalf("expected 422 NEGATIVE_EDGE_WEIGHT, got %v", err)
	}

	// 3. CONFIDENTIAL/masked weightProperty returns 403 FIELD_NOT_PERMITTED for INTERNAL caller.
	_, err = svc.ShortestPath(context.Background(), opsCaller, ShortestPathRequest{
		From:           GraphNodeRef{ObjectType: "Hub", PK: "A"},
		To:             GraphNodeRef{ObjectType: "Hub", PK: "C"},
		LinkTypes:      []string{"outbound"},
		WeightProperty: "secretMargin",
	})
	if !asErr(err, &ae) || ae.HTTPStatus != http.StatusForbidden || ae.Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED on secretMargin, got %v", err)
	}

	// 4. Weighted PageRank shifts mass toward higher-weight target (C gets 10x weight from A vs B's 2x, plus B->C 3x).
	// Remove negative edge C->D for clean PageRank graph.
	delete(st.links, "Hub:C:outbound")
	prRes, err := svc.AnalyzeGraphTopology(context.Background(), opsCaller, GraphAnalyticsRequest{
		Seeds:          []GraphNodeRef{{ObjectType: "Hub", PK: "A"}},
		LinkTypes:      []string{"outbound"},
		Directed:       true,
		Algorithms:     []string{"pagerank"},
		WeightProperty: "transitCost",
		MaxHops:        3,
	})
	if err != nil {
		t.Fatalf("weighted AnalyzeGraphTopology failed: %v", err)
	}
	var prB, prC float64
	for _, n := range prRes.Nodes {
		if n.PK == "B" {
			prB = n.PageRank
		}
		if n.PK == "C" {
			prC = n.PageRank
		}
	}
	if !(prC > prB && prC > 0.3) {
		t.Fatalf("expected weighted PageRank C > B, got prB=%f prC=%f", prB, prC)
	}
}

func TestTimeSeriesUnitAwareArithmeticCorrelateAndDetectAnomalies(t *testing.T) {
	base := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	// 1. Unit-aware binaryOp sub: 100 C - 122 F (= 50 C) = 50 C!
	ptsC := []TimeSeriesPoint{
		{Timestamp: base, Value: 100.0},
		{Timestamp: base.Add(time.Hour), Value: 80.0},
	}
	ptsF := []TimeSeriesPoint{
		{Timestamp: base, Value: 122.0},               // 50 C
		{Timestamp: base.Add(time.Hour), Value: 86.0}, // 30 C
	}
	ptsBar := []TimeSeriesPoint{
		{Timestamp: base, Value: 2.5},
		{Timestamp: base.Add(time.Hour), Value: 2.7},
	}

	out, err := RunTimeSeriesFormulaPipelineWithUnits(
		map[string][]TimeSeriesPoint{"t1": ptsC, "t2": ptsF},
		map[string]string{"t1": "C", "t2": "F"},
		map[string]string{"t1": "temperature", "t2": "temperature"},
		nil,
		[]TimeSeriesFormulaStep{
			{Output: "deltaC", Op: "binaryOp", Left: "t1", Right: "t2", BinaryOp: "sub"},
		},
	)
	if err != nil {
		t.Fatalf("same-dimension unit-aware sub failed: %v", err)
	}
	delta := out[len(out)-1]
	if delta.Unit != "C" || delta.Dimension != "temperature" {
		t.Fatalf("expected unit=C dimension=temperature, got unit=%q dim=%q", delta.Unit, delta.Dimension)
	}
	if len(delta.Points) != 2 || math.Abs(delta.Points[0].Value-50.0) > 1e-6 || math.Abs(delta.Points[1].Value-50.0) > 1e-6 {
		t.Fatalf("expected [50, 50] C after auto-converting F -> C, got %+v", delta.Points)
	}

	// 2. Cross-dimension binaryOp add (temperature + pressure) -> 422 INCOMPATIBLE_PHYSICAL_UNITS!
	_, err = RunTimeSeriesFormulaPipelineWithUnits(
		map[string][]TimeSeriesPoint{"t1": ptsC, "p1": ptsBar},
		map[string]string{"t1": "C", "p1": "bar"},
		map[string]string{"t1": "temperature", "p1": "pressure"},
		nil,
		[]TimeSeriesFormulaStep{
			{Output: "bad", Op: "binaryOp", Left: "t1", Right: "p1", BinaryOp: "add"},
		},
	)
	var ae *apperr.Error
	if !asErr(err, &ae) || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "INCOMPATIBLE_PHYSICAL_UNITS" {
		t.Fatalf("expected 422 INCOMPATIBLE_PHYSICAL_UNITS for C + bar, got %v", err)
	}

	// 3. detectAnomalies with rolling_zscore and rolling_mad (robust against spikes)
	vals := []float64{10.1, 9.9, 10.2, 9.8, 10.0, 10.1, 9.9, 10.0, 10.2, 9.8, 45.0, 48.0, 10.0, 10.1}
	anomPts := make([]TimeSeriesPoint, len(vals))
	for i, v := range vals {
		anomPts[i] = TimeSeriesPoint{Timestamp: base.Add(time.Duration(i) * 5 * time.Minute), Value: v}
	}
	for _, method := range []string{"rolling_zscore", "rolling_mad"} {
		resA, err := RunTimeSeriesFormulaPipeline(
			map[string][]TimeSeriesPoint{"s": anomPts},
			map[string]string{"s": "C"},
			[]TimeSeriesFormulaStep{
				{Output: "anom", Op: "detectAnomalies", Input: "s", Method: method, Window: 10, Sigma: 2.5},
			},
		)
		if err != nil {
			t.Fatalf("detectAnomalies(%s) failed: %v", method, err)
		}
		sr := resA[len(resA)-1]
		if sr.AnomalyCount == 0 || len(sr.DetectedWindows) == 0 || len(sr.Windows) == 0 {
			t.Fatalf("detectAnomalies(%s) expected detected anomalies & windows, got count=%d wins=%+v", method, sr.AnomalyCount, sr.DetectedWindows)
		}
		if !sr.Points[10].Anomaly {
			t.Fatalf("detectAnomalies(%s) expected spike at index 10 to be flagged", method)
		}
	}

	// 4. CorrelateTimeSeries blocks cross-dimension (temperature vs pressure) unless allowCrossDimension=true,
	//    and auto-aligns same-dimension units (C vs F).
	tsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sid := r.URL.Query().Get("seriesId")
		pts := make([]map[string]any, 0, 10)
		for i := 0; i < 10; i++ {
			ts := base.Add(time.Duration(i) * time.Hour)
			val := 20.0 + float64(i)
			if sid == "TEMP-F" {
				val = val*9.0/5.0 + 32.0
			}
			pts = append(pts, map[string]any{"ts": ts.Format(time.RFC3339), "value": val})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"points": pts})
	}))
	defer tsSrv.Close()

	ont := &spec.CompiledOntology{
		APIName: "plant",
		Version: 1,
		Connectors: map[string]spec.Connector{
			"ts": {Kind: "timeseries_http", BaseURL: tsSrv.URL},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"Turbine": {
				APIName:       "Turbine",
				PrimaryKey:    "id",
				TitleProperty: "id",
				PropertyOrder: []string{"id", "tempC", "tempF", "pressureBar"},
				Properties: map[string]*spec.Property{
					"id": {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
					"tempC": {
						APIName:    "tempC",
						Type:       spec.TypeRef{Base: spec.TTimeSeries},
						TimeSeries: &spec.TimeSeriesConfig{Connector: "ts", Endpoint: "/pts", DefaultUnit: "C"},
					},
					"tempF": {
						APIName:    "tempF",
						Type:       spec.TypeRef{Base: spec.TTimeSeries},
						TimeSeries: &spec.TimeSeriesConfig{Connector: "ts", Endpoint: "/pts", DefaultUnit: "F"},
					},
					"pressureBar": {
						APIName:    "pressureBar",
						Type:       spec.TypeRef{Base: spec.TTimeSeries},
						TimeSeries: &spec.TimeSeriesConfig{Connector: "ts", Endpoint: "/pts", DefaultUnit: "bar"},
					},
				},
			},
		},
	}
	st := &weightedGraphStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "Turbine", PK: "T1"}: {
				Ref: objstore.ObjectRef{Type: "Turbine", PK: "T1"},
				Props: map[string]any{
					"id":          "T1",
					"tempC":       "TEMP-C",
					"tempF":       "TEMP-F",
					"pressureBar": "PRESS-BAR",
				},
			},
		},
	}
	svc := &Service{Ontologies: quiverTestOntSource{ont: ont}, Store: st, Authz: authz.AllowAll{}}
	caller := Caller{ID: "alice", Groups: []string{"ops"}}
	zeroLag := 1

	// Cross-dimension blocked by default
	_, err = svc.CorrelateTimeSeries(context.Background(), caller, TimeSeriesCorrelateRequest{
		Left:        TimeSeriesFormulaRef{ObjectType: "Turbine", PK: "T1", Property: "tempC"},
		Right:       TimeSeriesFormulaRef{ObjectType: "Turbine", PK: "T1", Property: "pressureBar"},
		From:        base.Format(time.RFC3339),
		To:          base.Add(10 * time.Hour).Format(time.RFC3339),
		Interval:    "1h",
		MaxLagSteps: &zeroLag,
	})
	if !asErr(err, &ae) || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "INCOMPATIBLE_PHYSICAL_UNITS" {
		t.Fatalf("expected 422 INCOMPATIBLE_PHYSICAL_UNITS on C vs bar correlate, got %v", err)
	}

	// Explicit opt-in allowCrossDimension=true succeeds
	crossRes, err := svc.CorrelateTimeSeries(context.Background(), caller, TimeSeriesCorrelateRequest{
		Left:                TimeSeriesFormulaRef{ObjectType: "Turbine", PK: "T1", Property: "tempC"},
		Right:               TimeSeriesFormulaRef{ObjectType: "Turbine", PK: "T1", Property: "pressureBar"},
		From:                base.Format(time.RFC3339),
		To:                  base.Add(10 * time.Hour).Format(time.RFC3339),
		Interval:            "1h",
		MaxLagSteps:         &zeroLag,
		AllowCrossDimension: true,
	})
	if err != nil || crossRes.AlignedPointCount < 2 {
		t.Fatalf("expected allowCrossDimension correlate to succeed, got err=%v res=%+v", err, crossRes)
	}

	// Same-dimension C vs F auto-converts and flags UnitConverted=true
	sameRes, err := svc.CorrelateTimeSeries(context.Background(), caller, TimeSeriesCorrelateRequest{
		Left:        TimeSeriesFormulaRef{ObjectType: "Turbine", PK: "T1", Property: "tempC"},
		Right:       TimeSeriesFormulaRef{ObjectType: "Turbine", PK: "T1", Property: "tempF"},
		From:        base.Format(time.RFC3339),
		To:          base.Add(10 * time.Hour).Format(time.RFC3339),
		Interval:    "1h",
		MaxLagSteps: &zeroLag,
	})
	if err != nil || !sameRes.UnitConverted || sameRes.Dimension != "temperature" || math.Abs(sameRes.BestPearson-1.0) > 1e-6 {
		t.Fatalf("expected C vs F auto-converted correlate with pearson=1.0, got err=%v res=%+v", err, sameRes)
	}
}

type polymorphicExportStore struct {
	objs []*objstore.Object
}

func (s *polymorphicExportStore) GetMany(context.Context, *spec.CompiledOntology, []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	return map[objstore.ObjectRef]*objstore.Object{}, nil
}
func (s *polymorphicExportStore) Links(context.Context, *spec.CompiledOntology, objstore.ObjectRef, string, int) ([]*objstore.Object, error) {
	return nil, nil
}
func (s *polymorphicExportStore) Search(context.Context, *spec.CompiledOntology, string, objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	return s.objs, false, nil
}
func (s *polymorphicExportStore) Aggregate(context.Context, *spec.CompiledOntology, string, objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}
func (s *polymorphicExportStore) GetManyScoped(context.Context, *spec.CompiledOntology, []objstore.ObjectRef, objstore.VisMap) (map[objstore.ObjectRef]*objstore.Object, error) {
	return map[objstore.ObjectRef]*objstore.Object{}, nil
}
func (s *polymorphicExportStore) LinksScoped(context.Context, *spec.CompiledOntology, objstore.ObjectRef, string, int, objstore.VisMap) ([]*objstore.Object, error) {
	return nil, nil
}
func (s *polymorphicExportStore) InterfaceSearch(context.Context, *spec.CompiledOntology, string, objstore.InterfaceSearchQuery) ([]*objstore.Object, *objstore.Position, error) {
	return s.objs, nil, nil
}
func (s *polymorphicExportStore) InterfaceAggregate(context.Context, *spec.CompiledOntology, string, objstore.InterfaceAggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}
func (s *polymorphicExportStore) ObjectSetSearch(context.Context, *spec.CompiledOntology, objstore.ObjectSetSearchQuery) ([]*objstore.Object, *objstore.Position, error) {
	return s.objs, nil, nil
}
func (s *polymorphicExportStore) ObjectSetAggregate(context.Context, *spec.CompiledOntology, objstore.ObjectSetAggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, nil
}

func TestGovernedParquetExportAndPolymorphicObjectSet(t *testing.T) {
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mro\n  displayName: MRO\n")},
		"iface.yaml": {Data: []byte(`
interfaceTypes:
  - apiName: Asset
    displayName: Asset
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      hours: { type: double }
      active: { type: boolean }
`)},
		"types.yaml": {Data: []byte(`
objectTypes:
  - apiName: Aircraft
    displayName: Aircraft
    implements: [Asset]
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      hours: { type: double }
      active: { type: boolean }
      secretCost:
        type: double
        sensitivity: CONFIDENTIAL
  - apiName: Engine
    displayName: Engine
    implements: [Asset]
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      hours: { type: double }
      active: { type: boolean }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}

	st := &polymorphicExportStore{
		objs: []*objstore.Object{
			{
				Ref: objstore.ObjectRef{Type: "Aircraft", PK: "AC-1"},
				Props: map[string]any{
					"id": "AC-1", "name": "B-1001", "hours": 1245.5, "active": true, "secretCost": 99999.0,
				},
			},
			{
				Ref: objstore.ObjectRef{Type: "Engine", PK: "ENG-9"},
				Props: map[string]any{
					"id": "ENG-9", "name": "CFM56-9", "hours": 420.0, "active": false,
				},
			},
		},
	}

	clearances, _ := authz.ParseClearances("engineers:INTERNAL,sys_admin:RESTRICTED")
	svc := &Service{
		Ontologies: exportStaticOntSource{ont: ont},
		Store:      st,
		Authz:      authz.AllowAll{},
		Clearances: clearances,
		Exports:    NewMemExportStore(),
	}
	caller := Caller{ID: "bob", OrgID: "default", Groups: []string{"engineers"}, Clearance: "INTERNAL"}

	// 1. Sensitive Aircraft in polymorphic @Asset ObjectSet requires 428 justification!
	_, err := svc.ExportObjects(context.Background(), caller, ExportRequest{
		ObjectSet: &objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{InterfaceType: "Asset"}},
		Format:    "parquet",
	})
	var ae *apperr.Error
	if !asErr(err, &ae) || ae.HTTPStatus != http.StatusPreconditionRequired || ae.Code != "EXPORT_JUSTIFICATION_REQUIRED" {
		t.Fatalf("expected 428 EXPORT_JUSTIFICATION_REQUIRED for polymorphic parquet export, got %v", err)
	}

	// 2. With valid justification, Apache Parquet binary is generated with Footer KeyValueMetadata watermarks & typed columns!
	out, err := svc.ExportObjects(context.Background(), caller, ExportRequest{
		ObjectSet:     &objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{InterfaceType: "Asset"}},
		Format:        "parquet",
		Justification: "Quarterly fleet reliability audit",
	})
	if err != nil {
		t.Fatalf("parquet export failed: %v", err)
	}
	if out.ContentType != "application/vnd.apache.parquet" || !strings.HasSuffix(out.Filename, ".parquet") {
		t.Fatalf("unexpected contentType/filename: %q / %q", out.ContentType, out.Filename)
	}

	// 3. Round-trip verify with parquet-go reader: check Footer KeyValueMetadata + rows!
	pf, err := parquet.OpenFile(bytes.NewReader(out.Data), int64(len(out.Data)))
	if err != nil {
		t.Fatalf("parquet.OpenFile failed: %v", err)
	}
	kv := map[string]string{}
	for _, entry := range pf.Metadata().KeyValueMetadata {
		kv[entry.Key] = entry.Value
	}
	if kv[HeaderExportWatermark] != out.Watermark || kv[HeaderExportID] != out.Job.ID || kv["X-Onto-Actor"] != "bob" || kv[HeaderExportRowCount] != "2" || kv[HeaderExportRedacted] != "secretCost" || kv["X-Onto-Object-Type"] != "@Asset" {
		t.Fatalf("unexpected parquet footer watermark metadata: %+v", kv)
	}
	if _, leaked := pf.Schema().Lookup("secretCost"); leaked {
		t.Fatalf("CONFIDENTIAL column secretCost leaked into Parquet schema")
	}

	reader := parquet.NewReader(pf)
	defer func() { _ = reader.Close() }()
	readRows := []map[string]any{}
	for {
		m := map[string]any{}
		if err := reader.Read(&m); err != nil {
			if err == io.EOF {
				break
			}
			t.Fatalf("parquet reader.Read failed: %v", err)
		}
		readRows = append(readRows, m)
	}
	if len(readRows) != 2 {
		t.Fatalf("expected 2 parquet rows, got %d (%+v)", len(readRows), readRows)
	}
	if readRows[0]["_objectType"] != "Aircraft" || readRows[0]["_pk"] != "AC-1" || readRows[0]["active"] != true {
		t.Fatalf("unexpected row 0: %+v", readRows[0])
	}
	if readRows[1]["_objectType"] != "Engine" || readRows[1]["_pk"] != "ENG-9" || readRows[1]["active"] != false {
		t.Fatalf("unexpected row 1: %+v", readRows[1])
	}
}
