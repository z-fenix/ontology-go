package query

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/notify"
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
		"base without a type":     map[string]any{"base": map[string]any{}},
		"union of nothing":        map[string]any{"union": []any{}},
		"unknown object type":     map[string]any{"base": map[string]any{"objectType": "Submarine"}},
		"another object type":     map[string]any{"base": map[string]any{"objectType": "WorkOrder"}},
		"unknown property":        map[string]any{"filter": map[string]any{"from": aircraft, "where": map[string]any{"isNull": map[string]any{"field": "wings"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			given := map[string]any{"fleet": fleet}
			ev, err := svc.EvaluateLiveReportWithParams(ctx, reportParamCaller, rpt.ID, given)
			if err == nil {
				t.Fatalf("no error; sections cover %v", sectionObjects(ev))
			}
			wantMissingParams(t, err, "fleet")
			_, err = svc.PreviewLiveReport(ctx, reportParamCaller, rpt.ID, given)
			wantMissingParams(t, err, "fleet")
			_, err = svc.CreateLiveReportSubscription(ctx, reportParamCaller, rpt.ID, CreateLiveReportSubscriptionRequest{
				Name: "Weekly", CronExpr: "0 8 * * 1", RecipientUsers: []string{"alice"}, Parameters: given,
			})
			wantMissingParams(t, err, "fleet")
			params := []LiveReportParameter{{Name: "fleet", Kind: "objectSet", ObjectType: "Aircraft", DefaultValue: fleet}}
			if _, err = svc.UpdateLiveReport(ctx, reportParamCaller, rpt.ID, UpdateLiveReportRequest{Parameters: &params}); apperr.As(err) == nil || apperr.As(err).Code != "INVALID_REPORT" {
				t.Errorf("saved as a default: error %v, want 400 INVALID_REPORT", err)
			}
		})
	}
}

func TestSensitivityOfAReportCountsTheTypesInItsObjectSet(t *testing.T) {
	svc, _, _ := newFleetReportService(t)
	ont := svc.Ontologies.(quiverTestOntSource).ont
	ont.InterfaceTypes = map[string]*spec.InterfaceType{"Asset": {APIName: "Asset"}}
	ont.ObjectTypes["Aircraft"].Implements = []string{"Asset"} // has restricted properties
	ont.ObjectTypes["WorkOrder"].Implements = []string{"Asset"}
	ctx := tenant.WithOrg(context.Background(), "default")
	rpt, err := svc.CreateLiveReport(ctx, reportParamCaller, CreateLiveReportRequest{
		Title: "Assets", Visibility: SavedVisibilityOrg,
		Parameters: []LiveReportParameter{{Name: "assets", Kind: "objectSet", InterfaceType: "Asset"}},
		Sections:   []LiveReportSection{{ID: "list", Kind: "table", Title: "List", ObjectType: "WorkOrder", ObjectSetParam: "assets"}},
	})
	if err != nil {
		t.Fatalf("CreateLiveReport: %v", err)
	}
	for typ, want := range map[string]string{"Aircraft": string(spec.SensRestricted), "WorkOrder": string(spec.SensInternal)} {
		ev, err := svc.EvaluateLiveReportWithParams(ctx, reportParamCaller, rpt.ID, map[string]any{"assets": map[string]any{"base": map[string]any{"objectType": typ}}})
		if err != nil || ev.Sensitivity != want {
			t.Errorf("a set of %s: %+v, error %v; want sensitivity %s", typ, ev, err, want)
		}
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

// newTailReportService has a report with a required object, a required text and an optional note.
func newTailReportService(t *testing.T) (*Service, *LiveReport) {
	t.Helper()
	svc, _ := newDossierTestService()
	svc.ReportBlobs = attachment.NewMemBlobStorage("http://s3.local/reports")
	rpt, err := svc.CreateLiveReport(tenant.WithOrg(context.Background(), "default"), reportParamCaller, CreateLiveReportRequest{
		Title:      "Dossier {{params.aircraft.tailNumber}}",
		Visibility: SavedVisibilityOrg,
		Parameters: []LiveReportParameter{
			{Name: "aircraft", Kind: "objectRef", ObjectType: "Aircraft", Required: true},
			{Name: "period", Kind: "string", Required: true},
			{Name: "note", Kind: "string"},
		},
		Sections: []LiveReportSection{{ID: "text", Kind: "markdown", Title: "Summary", Markdown: "Period {{params.period}}. Note:{{params.note}}."}},
	})
	if err != nil {
		t.Fatalf("CreateLiveReport: %v", err)
	}
	return svc, rpt
}

func TestRenderWithoutRequiredParametersIsAPreview(t *testing.T) {
	svc, rpt := newTailReportService(t)
	h := &Handler{
		Service: svc, Ontology: "mro", AllowAnyOntology: true,
		Auth: staticTestAuth{p: auth.Principal{ID: "alice", OrgID: "default", Groups: []string{"admins"}, Roles: []string{"admin"}}},
	}
	router := h.Routes()
	for name, tc := range map[string]struct {
		body        string
		missing     []string
		title, text string
	}{
		"no body":            {``, []string{"aircraft", "period"}, "Dossier {{params.aircraft.tailNumber}}", "Period {{params.period}}. Note:."},
		"no parameters":      {`{}`, []string{"aircraft", "period"}, "Dossier {{params.aircraft.tailNumber}}", "Period {{params.period}}. Note:."},
		"some parameters":    {`{"parameters":{"aircraft":"B-1001"}}`, []string{"period"}, "Dossier B-1001", "Period {{params.period}}. Note:."},
		"unusable parameter": {`{"parameters":{"aircraft":{"pk":""},"period":"Q3"}}`, []string{"aircraft"}, "Dossier {{params.aircraft.tailNumber}}", "Period Q3. Note:."},
		"all parameters":     {`{"parameters":{"aircraft":"B-1001","period":"Q3"}}`, nil, "Dossier B-1001", "Period Q3. Note:."},
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/reports/"+rpt.ID+"/render", strings.NewReader(tc.body))
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			var ev EvaluatedLiveReport
			if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &ev) != nil {
				t.Fatalf("status %d, body %s", rr.Code, rr.Body.String())
			}
			if ev.Preview != (len(tc.missing) > 0) || !slices.Equal(ev.MissingParameters, tc.missing) {
				t.Errorf("preview %v, missing %v; want missing %v", ev.Preview, ev.MissingParameters, tc.missing)
			}
			if ev.Title != tc.title || ev.Sections[0].Markdown != tc.text {
				t.Errorf("title %q, text %q; want %q and %q", ev.Title, ev.Sections[0].Markdown, tc.title, tc.text)
			}
		})
	}
}

func wantMissingParams(t *testing.T, err error, names ...string) {
	t.Helper()
	ae := apperr.As(err)
	if ae == nil || ae.HTTPStatus != http.StatusBadRequest || ae.Code != "INVALID_REPORT_PARAMS" {
		t.Fatalf("error %v, want 400 INVALID_REPORT_PARAMS", err)
	}
	for _, n := range names {
		if !strings.Contains(ae.Message, n) {
			t.Errorf("message %q does not name %q", ae.Message, n)
		}
	}
}

func TestReportPDFNeedsRequiredParameters(t *testing.T) {
	svc, rpt := newTailReportService(t)
	ctx := tenant.WithOrg(context.Background(), "default")
	_, err := svc.ExportLiveReportPDF(ctx, reportParamCaller, rpt.ID, "Quarterly review")
	wantMissingParams(t, err, "aircraft", "period")
	_, err = svc.ExportLiveReportPDFWithParams(ctx, reportParamCaller, rpt.ID, map[string]any{"period": "Q3"}, "Quarterly review")
	wantMissingParams(t, err, "aircraft")
	if _, err = svc.ExportLiveReportPDFWithParams(ctx, reportParamCaller, rpt.ID, map[string]any{"aircraft": "B-1001", "period": "Q3"}, "Quarterly review"); err != nil {
		t.Errorf("with all parameters: %v", err)
	}
}

func TestReportSubscriptionNeedsRequiredParameters(t *testing.T) {
	svc, rpt := newTailReportService(t)
	inbox := notify.NewMemStore()
	svc.Notify = notify.NewService(inbox, nil, nil, nil)
	ctx := tenant.WithOrg(context.Background(), "default")
	addGroupChannels(t, ctx, svc.Notify)
	create := CreateLiveReportSubscriptionRequest{Name: "Weekly", CronExpr: "0 8 * * 1", RecipientUsers: []string{"bob"}}
	_, err := svc.CreateLiveReportSubscription(ctx, reportParamCaller, rpt.ID, create)
	wantMissingParams(t, err, "aircraft", "period")

	create.Parameters = map[string]any{"aircraft": "B-1001", "period": "Q3"}
	sub, err := svc.CreateLiveReportSubscription(ctx, reportParamCaller, rpt.ID, create)
	if err != nil {
		t.Fatalf("create with all parameters: %v", err)
	}
	if _, err := svc.UpdateLiveReportSubscription(ctx, reportParamCaller, rpt.ID, sub.ID, UpdateLiveReportSubscriptionRequest{Parameters: &map[string]any{}}); err == nil {
		t.Error("the parameters of an enabled subscription can be removed")
	} else {
		wantMissingParams(t, err, "aircraft", "period")
	}

	// The report gets another required parameter after the subscription was made.
	params := append(slices.Clone(rpt.Parameters), LiveReportParameter{Name: "region", Kind: "string", Required: true})
	if _, err := svc.UpdateLiveReport(ctx, reportParamCaller, rpt.ID, UpdateLiveReportRequest{Parameters: &params}); err != nil {
		t.Fatalf("UpdateLiveReport: %v", err)
	}
	_, err = svc.TriggerLiveReportSubscriptionNow(ctx, reportParamCaller, rpt.ID, sub.ID)
	wantMissingParams(t, err, "region")

	now := sub.NextRunAt.Add(time.Second)
	for range 2 { // the second round finds nothing due: a refused run must not come back every minute
		if n, _, err := svc.DispatchDueReportSubscriptions(ctx, now); err != nil || n != 0 {
			t.Fatalf("dispatched %d, error %v; want none", n, err)
		}
		now = now.Add(time.Minute)
	}
	if snaps, _ := svc.ListMyReportSnapshots(ctx, Caller{ID: "bob", OrgID: "default"}, rpt.ID); len(snaps) != 0 {
		t.Errorf("bob got %d snapshots of an incomplete report", len(snaps))
	}
	items, _, err := inbox.ListInbox(ctx, reportParamCaller.ID, notify.InboxFilter{Limit: 10})
	if err != nil || len(items) != 1 || !strings.Contains(items[0].Body, "region") {
		t.Errorf("inbox of the subscription's creator %+v, error %v; want one message that names the missing parameter", items, err)
	}
	if msgs := groupMessages(t, ctx, inbox); len(msgs) != 0 {
		t.Errorf("the message to the creator went to a group, too: %+v", msgs)
	}
	stored, err := svc.reportSubStore().GetReportSubscription(ctx, "mro", sub.ID)
	if err != nil || !stored.NextRunAt.After(now) {
		t.Errorf("next run %v is not after %v (error %v)", stored.NextRunAt, now, err)
	}
	disabled, enabled := false, true
	if _, err := svc.UpdateLiveReportSubscription(ctx, reportParamCaller, rpt.ID, sub.ID, UpdateLiveReportSubscriptionRequest{Enabled: &disabled}); err != nil {
		t.Errorf("an incomplete subscription cannot be disabled: %v", err)
	}
	_, err = svc.UpdateLiveReportSubscription(ctx, reportParamCaller, rpt.ID, sub.ID, UpdateLiveReportSubscriptionRequest{Enabled: &enabled})
	wantMissingParams(t, err, "region")
}

func TestScheduledRunWithAnObjectSetThatBecameInvalidIsRefused(t *testing.T) {
	svc, _, rpt := newFleetReportService(t)
	inbox := notify.NewMemStore()
	svc.Notify = notify.NewService(inbox, nil, nil, nil)
	svc.ReportBlobs = attachment.NewMemBlobStorage("http://s3.local/reports")
	ctx := tenant.WithOrg(context.Background(), "default")
	sub, err := svc.CreateLiveReportSubscription(ctx, reportParamCaller, rpt.ID, CreateLiveReportSubscriptionRequest{
		Name: "Weekly", CronExpr: "0 8 * * 1", RecipientUsers: []string{"bob"},
		Parameters: map[string]any{"fleet": map[string]any{"base": map[string]any{"objectType": "Aircraft"}}},
	})
	if err != nil {
		t.Fatalf("CreateLiveReportSubscription: %v", err)
	}
	// The report now takes a set of another type.
	params := []LiveReportParameter{{Name: "fleet", Kind: "objectSet", ObjectType: "WorkOrder"}}
	if _, err := svc.UpdateLiveReport(ctx, reportParamCaller, rpt.ID, UpdateLiveReportRequest{Parameters: &params}); err != nil {
		t.Fatalf("UpdateLiveReport: %v", err)
	}
	if n, _, err := svc.DispatchDueReportSubscriptions(ctx, sub.NextRunAt.Add(time.Second)); err != nil || n != 0 {
		t.Errorf("dispatched %d, error %v; want none", n, err)
	}
	items, _, err := inbox.ListInbox(ctx, reportParamCaller.ID, notify.InboxFilter{Limit: 10})
	if err != nil || len(items) != 1 || !strings.Contains(items[0].Body, "fleet") || !strings.HasPrefix(items[0].DeepLink, "?page=reports&") {
		t.Errorf("inbox of the subscription's creator %+v, error %v; want one message that names the parameter", items, err)
	}
}

// groupMessages returns what was queued for the group channels of the organization.
func groupMessages(t *testing.T, ctx context.Context, store *notify.MemStore) []notify.Delivery {
	t.Helper()
	all, err := store.ListDeliveries(ctx, notify.DeliveryFilter{Limit: 100})
	if err != nil {
		t.Fatalf("ListDeliveries: %v", err)
	}
	return slices.DeleteFunc(all, func(d notify.Delivery) bool { return d.ChannelKind == notify.ChannelEmailSMTP })
}

// groupChannels are the kinds of channels whose readers are not known.
var groupChannels = map[string]string{
	notify.ChannelFeishu:   "https://open.feishu.cn/open-apis/bot/v2/hook/test",
	notify.ChannelDingTalk: "https://oapi.dingtalk.com/robot/send?access_token=test",
	notify.ChannelWeCom:    "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=test",
	notify.ChannelWebhook:  "https://hooks.customer.example/reports",
}

func addGroupChannels(t *testing.T, ctx context.Context, svc *notify.Service) {
	t.Helper()
	for kind, url := range groupChannels {
		if _, err := svc.CreateChannel(ctx, "admin", notify.ChannelInput{Name: "ops-" + kind, Kind: kind, Config: map[string]any{"webhookUrl": url}}); err != nil {
			t.Fatalf("CreateChannel %s: %v", kind, err)
		}
	}
}

func TestGroupMessageHoldsNoReportData(t *testing.T) {
	for name, tc := range map[string]struct {
		title, want string
		recipients  []string
	}{
		"privileged recipient last":  {"Budget {{params.aircraft.secretBudget}} of {{params.aircraft}}", "[Scheduled Report] Budget … of …", []string{"bob", "alice"}},
		"privileged recipient first": {"Budget {{params.aircraft.secretBudget}} of {{params.aircraft}}", "[Scheduled Report] Budget … of …", []string{"alice", "bob"}},
		"nothing but data":           {"{{params.aircraft.secretBudget}}", "[Scheduled Report] Weekly", []string{"alice"}},
		"no data":                    {"Fleet budget", "[Scheduled Report] Fleet budget", []string{"alice"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDossierDelivery(t)
			addGroupChannels(t, f.ctx, f.svc.Notify)
			if _, err := f.svc.UpdateLiveReport(f.ctx, reportParamCaller, f.report.ID, UpdateLiveReportRequest{Title: &tc.title}); err != nil {
				t.Fatalf("UpdateLiveReport: %v", err)
			}
			sub, err := f.svc.CreateLiveReportSubscription(f.ctx, reportParamCaller, f.report.ID, CreateLiveReportSubscriptionRequest{
				Name: "Weekly", CronExpr: "0 8 * * 1", RecipientUsers: tc.recipients, Parameters: map[string]any{"aircraft": "B-1001"},
			})
			if err != nil {
				t.Fatalf("CreateLiveReportSubscription: %v", err)
			}
			res, err := f.svc.TriggerLiveReportSubscriptionNow(f.ctx, reportParamCaller, f.report.ID, sub.ID)
			if err != nil || res.SnapshotsCreated != len(tc.recipients) {
				t.Fatalf("run %+v, error %v", res, err)
			}
			msgs := groupMessages(t, f.ctx, f.inbox)
			if len(msgs) != len(groupChannels) {
				t.Fatalf("%d group messages, want one for each of the %d channels", len(msgs), len(groupChannels))
			}
			for _, msg := range msgs {
				payload, err := json.Marshal(msg.Payload)
				if err != nil {
					t.Fatal(err)
				}
				if msg.Subject != tc.want {
					t.Errorf("%s: subject %q, want %q", msg.ChannelKind, msg.Subject, tc.want)
				}
				for _, data := range []string{"990000", "9.9e", "B-1001", "REDACTED"} {
					if strings.Contains(string(payload), data) {
						t.Errorf("the %s message holds %q: %s", msg.ChannelKind, data, payload)
					}
				}
			}
			if tc.title != "Fleet budget" {
				if own := f.messages(t, "alice"); len(own) != 1 || !strings.Contains(own[0].Title, "990000") {
					t.Errorf("alice is told %+v, want the title with the budget she may see", own)
				}
			}
		})
	}
}

func TestStoredObjectSetsInReportParameters(t *testing.T) {
	svc, _, rpt := newFleetReportService(t)
	inbox := notify.NewMemStore()
	svc.Notify = notify.NewService(inbox, nil, nil, nil)
	svc.ReportBlobs = attachment.NewMemBlobStorage("http://s3.local/reports")
	ctx := tenant.WithOrg(context.Background(), "default")
	aircraft := objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Aircraft"}}
	temporary, err := svc.CreateObjectSet(ctx, reportParamCaller, CreateObjectSetRequest{ObjectSet: aircraft})
	if err != nil {
		t.Fatalf("CreateObjectSet: %v", err)
	}
	private, err := svc.CreateSavedObjectSet(ctx, reportParamCaller, CreateSavedObjectSetRequest{Name: "My fleet", ObjectSet: &aircraft})
	if err != nil {
		t.Fatalf("CreateSavedObjectSet: %v", err)
	}
	ref := func(id string) map[string]any { return map[string]any{"ref": map[string]any{"objectSetId": id}} }
	subscribe := func(fleet any, users ...string) (*LiveReportSubscription, error) {
		return svc.CreateLiveReportSubscription(ctx, reportParamCaller, rpt.ID, CreateLiveReportSubscriptionRequest{
			Name: "Weekly", CronExpr: "0 8 * * 1", RecipientUsers: users, Parameters: map[string]any{"fleet": fleet},
		})
	}
	withDefault := func(fleet any) *[]LiveReportParameter {
		return &[]LiveReportParameter{{Name: "fleet", Kind: "objectSet", ObjectType: "Aircraft", DefaultValue: fleet}}
	}

	// A set that is gone after a day does not fit something that lasts.
	nested := map[string]any{"filter": map[string]any{"from": ref(temporary.ObjectSetID), "where": map[string]any{"isNull": map[string]any{"field": "status"}}}}
	for name, fleet := range map[string]any{"handle": ref(temporary.ObjectSetID), "handle inside": nested} {
		_, err := subscribe(fleet, "alice")
		wantMissingParams(t, err, "fleet", "temporary")
		if _, err := svc.UpdateLiveReport(ctx, reportParamCaller, rpt.ID, UpdateLiveReportRequest{Parameters: withDefault(fleet)}); apperr.As(err) == nil || apperr.As(err).Code != "INVALID_REPORT" {
			t.Errorf("%s as a default: error %v, want 400 INVALID_REPORT", name, err)
		}
	}

	// bob may not read the set of alice. If nobody gets the report, its creator has to know why.
	forBoth, err := subscribe(ref(private.ID), "alice", "bob")
	if err != nil {
		t.Fatalf("subscribe with a saved set: %v", err)
	}
	if res, err := svc.TriggerLiveReportSubscriptionNow(ctx, reportParamCaller, rpt.ID, forBoth.ID); err != nil || res.SnapshotsCreated != 1 || res.SkippedUnauthorized != 1 {
		t.Errorf("run for alice and bob: %+v, error %v; want one snapshot and one skipped", res, err)
	}
	if err := svc.DeleteLiveReportSubscription(ctx, reportParamCaller, rpt.ID, forBoth.ID); err != nil {
		t.Fatal(err)
	}
	forBob, err := subscribe(ref(private.ID), "bob")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.TriggerLiveReportSubscriptionNow(ctx, reportParamCaller, rpt.ID, forBob.ID); err == nil || !strings.Contains(err.Error(), private.ID) {
		t.Errorf("run for bob alone: error %v, want one that names the set", err)
	}
	if n, _, err := svc.DispatchDueReportSubscriptions(ctx, forBob.NextRunAt.Add(time.Second)); err != nil || n != 0 {
		t.Errorf("dispatched %d, error %v; want none", n, err)
	}
	items, _, err := inbox.ListInbox(ctx, reportParamCaller.ID, notify.InboxFilter{Limit: 10})
	if err != nil || !slices.ContainsFunc(items, func(it notify.InboxItem) bool {
		return strings.Contains(it.Title, "was not sent") && strings.Contains(it.Body, private.ID)
	}) {
		t.Errorf("inbox of the subscription's creator %+v, error %v; want a message that names the set", items, err)
	}

	// Another editor, who cannot read the set either, can still rename the subscription.
	editor, name := Caller{ID: "erin", OrgID: "default", Kind: "USER", Groups: []string{"ops"}}, "Monday"
	if _, err := svc.ReplaceLiveReportShares(ctx, reportParamCaller, rpt.ID, []LiveReportShare{{PrincipalKind: SharePrincipalUser, PrincipalID: "erin", Role: ShareRoleEditor}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateLiveReportSubscription(ctx, editor, rpt.ID, forBob.ID, UpdateLiveReportSubscriptionRequest{Name: &name}); err != nil {
		t.Errorf("rename by another editor: %v", err)
	}

	// With the set as the default, others still open the report; only what needs the set shows an error.
	if _, err := svc.UpdateLiveReport(ctx, reportParamCaller, rpt.ID, UpdateLiveReportRequest{Parameters: withDefault(ref(private.ID))}); err != nil {
		t.Fatalf("a saved set as the default: %v", err)
	}
	ev, err := svc.PreviewLiveReport(ctx, Caller{ID: "bob", OrgID: "default", Kind: "USER", Groups: []string{"ops"}}, rpt.ID, nil)
	if err != nil {
		t.Fatalf("bob cannot open the report: %v", err)
	}
	for id, got := range sectionObjects(ev) {
		if msg, ok := got.(string); !ok || !strings.Contains(msg, private.ID) {
			t.Errorf("section %s covers %v for bob, want an error that names the set", id, got)
		}
	}
	if _, err := svc.ExportLiveReportPDF(ctx, Caller{ID: "bob", OrgID: "default", Kind: "USER", Groups: []string{"ops"}}, rpt.ID, "Quarterly review"); err == nil {
		t.Error("bob gets a PDF without the data of any section")
	}
}
