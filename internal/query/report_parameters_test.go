package query

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// reportParamStore is a graphTestStore that applies filters and object sets, so that tests can tell a filtered
// section from one that covers every object.
type reportParamStore struct {
	*graphTestStore
	flow *objstore.ProcessFlowResult // answer of AnalyzeProcessFlow
}

func (s *reportParamStore) matching(ont *spec.CompiledOntology, typ string, wheres ...*objstore.Where) (*graphTestStore, error) {
	out := &graphTestStore{objs: map[objstore.ObjectRef]*objstore.Object{}}
	for ref, o := range s.objs {
		keep := ref.Type == typ
		for _, w := range wheres {
			if !keep || w == nil {
				continue
			}
			ok, err := objstore.EvalWhere(ont.ObjectTypes[typ], o.Props, w)
			if err != nil {
				return nil, err
			}
			keep = ok
		}
		if keep {
			out.objs[ref] = o
		}
	}
	return out, nil
}

func (s *reportParamStore) Search(ctx context.Context, ont *spec.CompiledOntology, typ string, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	m, err := s.matching(ont, typ, q.Where)
	if err != nil {
		return nil, false, err
	}
	return m.Search(ctx, ont, typ, q)
}

func (s *reportParamStore) Aggregate(ctx context.Context, ont *spec.CompiledOntology, typ string, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	m, err := s.matching(ont, typ, q.Where)
	if err != nil {
		return nil, false, err
	}
	return m.Aggregate(ctx, ont, typ, q)
}

// setFilters splits a set made of filters on a base into the type of the base and the filters.
func setFilters(def *objstore.ObjectSetDef) (string, []*objstore.Where) {
	var wheres []*objstore.Where
	for def.Filter != nil {
		wheres = append(wheres, def.Filter.Where)
		def = &def.Filter.From
	}
	return def.Base.ObjectType, wheres
}

func (s *reportParamStore) ObjectSetSearch(ctx context.Context, ont *spec.CompiledOntology, q objstore.ObjectSetSearchQuery) ([]*objstore.Object, *objstore.Position, error) {
	typ, wheres := setFilters(q.Set)
	m, err := s.matching(ont, typ, wheres...)
	if err != nil {
		return nil, nil, err
	}
	objs, _, err := m.Search(ctx, ont, typ, objstore.SearchQuery{})
	return objs, nil, err
}

func (s *reportParamStore) ObjectSetAggregate(ctx context.Context, ont *spec.CompiledOntology, q objstore.ObjectSetAggQuery) ([]objstore.AggRow, bool, error) {
	typ, wheres := setFilters(q.Set)
	m, err := s.matching(ont, typ, wheres...)
	if err != nil {
		return nil, false, err
	}
	return m.Aggregate(ctx, ont, typ, objstore.AggQuery{GroupBy: q.GroupBy, Metrics: q.Metrics})
}

func (s *reportParamStore) GetManyScoped(ctx context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef, _ objstore.VisMap) (map[objstore.ObjectRef]*objstore.Object, error) {
	return s.GetMany(ctx, ont, refs)
}

func (s *reportParamStore) LinksScoped(ctx context.Context, ont *spec.CompiledOntology, from objstore.ObjectRef, nav string, limit int, _ objstore.VisMap) ([]*objstore.Object, error) {
	return s.Links(ctx, ont, from, nav, limit)
}

func (s *reportParamStore) InterfaceSearch(context.Context, *spec.CompiledOntology, string, objstore.InterfaceSearchQuery) ([]*objstore.Object, *objstore.Position, error) {
	return nil, nil, objstore.ErrUnsupported
}

func (s *reportParamStore) InterfaceAggregate(context.Context, *spec.CompiledOntology, string, objstore.InterfaceAggQuery) ([]objstore.AggRow, bool, error) {
	return nil, false, objstore.ErrUnsupported
}

func (s *reportParamStore) AnalyzeProcessFlow(_ context.Context, ont *spec.CompiledOntology, q objstore.ProcessFlowQuery) (*objstore.ProcessFlowResult, error) {
	typ, wheres := setFilters(q.Set)
	m, err := s.matching(ont, typ, wheres...)
	if err != nil {
		return nil, err
	}
	if s.flow != nil {
		return s.flow, nil
	}
	return &objstore.ProcessFlowResult{Summary: objstore.ProcessFlowSummary{TotalCases: int64(len(m.objs))}}, nil
}

var reportParamCaller = Caller{ID: "alice", OrgID: "default", Kind: "USER", Groups: []string{"admins"}, Roles: []string{"admin"}}

// newFleetReportService has two aircraft and a report whose sections cover the object set parameter "fleet".
func newFleetReportService(t *testing.T, params ...LiveReportParameter) (*Service, *reportParamStore, *LiveReport) {
	t.Helper()
	svc, _ := newDossierTestService()
	svc.Ontologies.(quiverTestOntSource).ont.ObjectTypes["Aircraft"].Properties["status"].Constraints.Enum = []string{"ACTIVE", "MAINTENANCE"}
	store := &reportParamStore{graphTestStore: svc.Store.(*graphTestStore)}
	svc.Store = store
	if len(params) == 0 {
		params = []LiveReportParameter{{Name: "fleet", Kind: "objectSet", ObjectType: "Aircraft"}}
	}
	rpt, err := svc.CreateLiveReport(tenant.WithOrg(context.Background(), "default"), reportParamCaller, CreateLiveReportRequest{
		Title:      "Fleet review",
		Visibility: SavedVisibilityOrg,
		Parameters: params,
		Sections: []LiveReportSection{
			{ID: "count", Kind: "kpi", Title: "Aircraft", ObjectType: "Aircraft", ObjectSetParam: "fleet", Op: "count"},
			{ID: "byStatus", Kind: "chart", Title: "By status", ObjectType: "Aircraft", ObjectSetParam: "fleet", Op: "count", GroupBy: "status"},
			{ID: "byTail", Kind: "aggregation", Title: "By tail number", ObjectType: "Aircraft", ObjectSetParam: "fleet", Op: "count", GroupBy: "tailNumber"},
			{ID: "list", Kind: "table", Title: "List", ObjectType: "Aircraft", ObjectSetParam: "fleet", Columns: []string{"tailNumber"}},
			{ID: "flow", Kind: "process_summary", Title: "Flow", ObjectType: "Aircraft", ObjectSetParam: "fleet", StateProperty: "status"},
		},
	})
	if err != nil {
		t.Fatalf("CreateLiveReport: %v", err)
	}
	return svc, store, rpt
}

// sectionObjects says how many objects each section covers, or its error.
func sectionObjects(ev *EvaluatedLiveReport) map[string]any {
	out := map[string]any{}
	for _, sec := range ev.Sections {
		n := 0
		switch {
		case sec.Error != "":
			out[sec.ID] = "error: " + sec.Error
			continue
		case sec.MetricValue != nil:
			n = int(*sec.MetricValue)
		case sec.ProcessSummary != nil:
			n = sec.ProcessSummary.TotalCases
		case sec.Kind == "table":
			n = sec.RowCount
		default:
			for _, b := range sec.Buckets {
				n += int(b.Value)
			}
		}
		out[sec.ID] = n
	}
	return out
}

func TestReportSectionCoversOnlyTheGivenObjectSet(t *testing.T) {
	inService := map[string]any{"filter": map[string]any{
		"from":  map[string]any{"base": map[string]any{"objectType": "Aircraft"}},
		"where": map[string]any{"eq": map[string]any{"field": "status", "value": "ACTIVE"}},
	}}
	svc, _, rpt := newFleetReportService(t)
	ctx := tenant.WithOrg(context.Background(), "default")
	stored, err := svc.CreateObjectSet(ctx, reportParamCaller, CreateObjectSetRequest{ObjectSet: objstore.ObjectSetDef{
		Filter: &objstore.FilterObjectSet{
			From:  objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}},
			Where: &objstore.Where{Eq: &objstore.Cmp{Field: "status", Value: "ACTIVE"}},
		},
	}})
	if err != nil {
		t.Fatalf("CreateObjectSet: %v", err)
	}
	for name, tc := range map[string]struct {
		fleet any
		want  int
	}{
		"empty list":       {[]any{}, 0},
		"one key":          {[]any{"B-1002"}, 1},
		"unknown key":      {[]any{"B-9999"}, 0},
		"object set":       {inService, 1},
		"stored set (ref)": {map[string]any{"ref": map[string]any{"objectSetId": stored.ObjectSetID}}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			ev, err := svc.EvaluateLiveReportWithParams(ctx, reportParamCaller, rpt.ID, map[string]any{"fleet": tc.fleet})
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			for id, got := range sectionObjects(ev) {
				if got != tc.want {
					t.Errorf("section %s covers %v, want %d", id, got, tc.want)
				}
			}
		})
	}
}

func TestReportRefusesInvalidObjectSetParameter(t *testing.T) {
	svc, _, rpt := newFleetReportService(t)
	ctx := tenant.WithOrg(context.Background(), "default")
	aircraft := map[string]any{"base": map[string]any{"objectType": "Aircraft"}}
	for name, fleet := range map[string]any{
		"unknown operator":        map[string]any{"foo": 1},
		"empty object":            map[string]any{},
		"text":                    "B-1001",
		"number":                  7,
		"list of numbers":         []any{1, 2},
		"list with null":          []any{"B-1001", nil},
		"two operators":           map[string]any{"base": aircraft["base"], "union": []any{aircraft}},
		"unknown operator inside": map[string]any{"filter": map[string]any{"from": map[string]any{"foo": 1}, "where": map[string]any{"isNull": map[string]any{"field": "status"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			ev, err := svc.EvaluateLiveReportWithParams(ctx, reportParamCaller, rpt.ID, map[string]any{"fleet": fleet})
			if err == nil {
				t.Fatalf("no error; sections cover %v", sectionObjects(ev))
			}
			if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusBadRequest || ae.Code != "INVALID_REPORT_PARAMS" {
				t.Fatalf("error %v, want 400 INVALID_REPORT_PARAMS", err)
			}
		})
	}
}

func TestReportSectionWithoutItsObjectSetShowsAnError(t *testing.T) {
	ctx := tenant.WithOrg(context.Background(), "default")
	for name, tc := range map[string]struct {
		declared LiveReportParameter
		given    map[string]any
	}{
		"no parameters sent":                        {LiveReportParameter{Name: "fleet", Kind: "objectSet", ObjectType: "Aircraft"}, nil},
		"parameter not given":                       {LiveReportParameter{Name: "fleet", Kind: "objectSet", ObjectType: "Aircraft"}, map[string]any{"other": "x"}},
		"parameter not declared":                    {LiveReportParameter{Name: "other", Kind: "string"}, map[string]any{"fleet": []any{"B-1001"}}},
		"parameter of a kind that is no object set": {LiveReportParameter{Name: "fleet", Kind: "objectRef", ObjectType: "Aircraft"}, map[string]any{"fleet": "B-1001"}},
	} {
		t.Run(name, func(t *testing.T) {
			svc, _, rpt := newFleetReportService(t, tc.declared)
			ev, err := svc.EvaluateLiveReportWithParams(ctx, reportParamCaller, rpt.ID, tc.given)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			for id, got := range sectionObjects(ev) {
				if s, ok := got.(string); !ok || !strings.Contains(s, "fleet") {
					t.Errorf("section %s covers %v, want an error that names the parameter", id, got)
				}
			}
		})
	}
}

func TestReportEndpointsRefuseUndecodableBody(t *testing.T) {
	svc, _, rpt := newFleetReportService(t)
	h := &Handler{
		Service: svc, Ontology: "mro", AllowAnyOntology: true,
		Auth: staticTestAuth{p: auth.Principal{ID: "alice", OrgID: "default", Groups: []string{"admins"}, Roles: []string{"admin"}}},
	}
	router := h.Routes()
	for _, endpoint := range []string{"render", "export-pdf"} {
		for name, body := range map[string]string{
			"not JSON":         `not json`,
			"misspelled field": `{"paramters":{"fleet":["B-1001"]}}`,
			"wrong type":       `{"parameters":["B-1001"]}`,
		} {
			t.Run(endpoint+" "+name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/reports/"+rpt.ID+"/"+endpoint, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Onto-Checkpoint-Justification", "Quarterly fleet review")
				rr := httptest.NewRecorder()
				router.ServeHTTP(rr, req)
				if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "INVALID_BODY") {
					t.Fatalf("status %d, want 400 INVALID_BODY; body %.200s", rr.Code, rr.Body.String())
				}
			})
		}
	}
}

func TestReportProcessSummaryKeepsAverageMedianAndPercentileApart(t *testing.T) {
	svc, store, rpt := newFleetReportService(t)
	store.flow = &objstore.ProcessFlowResult{
		Edges: []objstore.ProcessFlowEdge{
			{FromState: "OPEN", ToState: "CLOSED", Count: 4, MedianTransitionSeconds: 100, AvgTransitionSeconds: 250, P90TransitionSeconds: 700, SLABreachCount: 1},
			{FromState: "OPEN", ToState: "HELD", Count: 2, MedianTransitionSeconds: 110, AvgTransitionSeconds: 110, P90TransitionSeconds: 118, SLABreachCount: 0},
		},
		Summary: objstore.ProcessFlowSummary{TotalCases: 4, MedianCycleSeconds: 120, AvgCycleSeconds: 300, ViolatedCases: 1},
	}
	ev, err := svc.EvaluateLiveReportWithParams(tenant.WithOrg(context.Background(), "default"), reportParamCaller, rpt.ID,
		map[string]any{"fleet": []any{"B-1001", "B-1002"}})
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	got := ev.Sections[4].ProcessSummary
	if got == nil {
		t.Fatalf("no process summary: %+v", ev.Sections[4])
	}
	if got.AvgCycleSeconds != 300 || got.SLABreachCases != 1 {
		t.Errorf("summary %+v, want an average cycle of 300 s and 1 breached case", got)
	}
	want := []EvaluatedProcessEdge{
		{From: "OPEN", To: "CLOSED", TransitionCount: 4, AvgSeconds: 250, P90Seconds: 700, SLABreachCount: 1},
		{From: "OPEN", To: "HELD", TransitionCount: 2, AvgSeconds: 110, P90Seconds: 118, SLABreachCount: 0},
	}
	if len(got.Bottlenecks) != 2 || got.Bottlenecks[0] != want[0] || got.Bottlenecks[1] != want[1] {
		t.Errorf("bottlenecks %+v, want %+v", got.Bottlenecks, want)
	}
	if _, err := renderLiveReportPDF(ev, "watermark", strings.Repeat("0", 64)); err != nil {
		t.Errorf("PDF: %v", err)
	}
}
