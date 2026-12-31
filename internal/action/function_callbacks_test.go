package action

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/pkg/functionsdk"
)

func compileCallbackTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: fleet\n")},
		"types.yaml": {Data: []byte(`objectTypes:
  - apiName: Aircraft
    primaryKey: tail
    titleProperty: tail
    properties:
      tail: { type: string, required: true }
      fleet: { type: string }
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: id
    requirePurpose: true
    allowedPurposes: [MRO_OPS]
    properties:
      id: { type: string, required: true }
      tail: { type: string }
      status: { type: string }
      cost: { type: double }
      secretNote: { type: string, sensitivity: RESTRICTED }
  - apiName: Invoice
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      number: { type: string }
      amount: { type: double }
      secretMargin: { type: double, sensitivity: RESTRICTED }
`)},
		"links.yaml": {Data: []byte(`linkTypes:
  - apiName: aircraftWorkOrders
    from: { objectType: Aircraft, apiName: workOrders, cardinality: MANY }
    to: { objectType: WorkOrder, apiName: aircraft, cardinality: ONE }
    foreignKey: { on: WorkOrder, property: tail }
`)},
		"actions.yaml": {Data: []byte(`actionTypes:
  - apiName: auditInvoices
    parameters:
      threshold: { type: double, required: true }
    function:
      runtime: go_cb
      ref: auditInvoices
      systemReader:
        principalId: svc-finance
        objectTypes:
          Invoice: [id, number, amount]
`)},
	}, "mem")
	ont, cd := spec.Compile(files)
	if ld.HasErrors(false) || cd.HasErrors(false) {
		t.Fatalf("compile failed: %v %v", ld, cd)
	}
	return ont
}

type stubCallbackLoader struct {
	objs map[string][]*objstore.Object
}

func (l *stubCallbackLoader) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, ref := range refs {
		for _, o := range l.objs[ref.Type] {
			if o.Ref == ref {
				out[ref] = o
			}
		}
	}
	return out, nil
}

func (l *stubCallbackLoader) Find(_ context.Context, _ *spec.CompiledOntology, typ string, _ objstore.Filter, _ objstore.Page) ([]*objstore.Object, string, error) {
	return l.objs[typ], "", nil
}

type stubSystemAccounts struct {
	profile *serviceprincipal.Profile
}

func (s stubSystemAccounts) ResolveGranted(_ context.Context, _, _ string) (*serviceprincipal.Profile, error) {
	return s.profile, nil
}

type captureReadAudit struct {
	events []audit.ReadAuditEvent
}

func (c *captureReadAudit) RecordRead(_ context.Context, ev audit.ReadAuditEvent) (*audit.ReadAuditEvent, error) {
	c.events = append(c.events, ev)
	return &ev, nil
}

func (c *captureReadAudit) ListReads(context.Context, audit.ReadAuditFilter) ([]audit.ReadAuditEvent, error) {
	return c.events, nil
}

type staticOntSource struct{ ont *spec.CompiledOntology }

func (s staticOntSource) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }
func (s staticOntSource) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestFunctionCallbacksSearchSearchAroundAggregateAndPurposeHeader(t *testing.T) {
	ont := compileCallbackTestOntology(t)

	var seenPurpose string
	var seenPaths []string
	mockOSDK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPurpose = r.Header.Get(auth.HeaderPurpose)
		seenPaths = append(seenPaths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/ontologies/fleet/objects/WorkOrder/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"type": "WorkOrder", "pk": "WO-1", "version": 3, "properties": map[string]any{"id": "WO-1", "status": "OPEN", "cost": 120.5}},
				},
				"nextPageToken": "page-2",
			})
		case "/api/v1/ontologies/fleet/objectSets/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"type": "WorkOrder", "pk": "WO-2", "version": 1, "properties": map[string]any{"id": "WO-2", "status": "OPEN", "cost": 80}},
				},
			})
		case "/api/v1/ontologies/fleet/objects/WorkOrder/aggregate":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"groups": []map[string]any{
					{"group": map[string]any{"status": "OPEN"}, "metrics": map[string]any{"count": 2, "sum_cost": 200.5}},
				},
				"truncated": false,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockOSDK.Close()

	cbs := NewFunctionCallbacks()
	cbs.OSDKBaseURL = mockOSDK.URL
	cbs.OSDKClient = mockOSDK.Client()
	cbSrv := httptest.NewServer(http.StripPrefix("/internal/function-reads", cbs.Handler()))
	defer cbSrv.Close()

	fnSrv := functionsdk.NewServer(functionsdk.Options{})
	fnSrv.RegisterQuery("inspectFleet", "test query", func(ctx context.Context, req *functionsdk.Request) (any, error) {
		page, err := req.Reader.Search(ctx, functionsdk.SearchRequest{
			Type:     "WorkOrder",
			Where:    map[string]any{"eq": map[string]any{"field": "status", "value": "OPEN"}},
			PageSize: 1,
		})
		if err != nil {
			return nil, err
		}
		around, err := req.Reader.SearchAround(ctx, functionsdk.SearchAroundRequest{
			Type: "Aircraft",
			PK:   "B-1234",
			Link: "workOrders",
		})
		if err != nil {
			return nil, err
		}
		agg, err := req.Reader.Aggregate(ctx, functionsdk.AggregateRequest{
			Type:    "WorkOrder",
			GroupBy: []string{"status"},
			Metrics: []map[string]any{{"op": "count"}, {"op": "sum", "field": "cost"}},
		})
		if err != nil {
			return nil, err
		}
		osdkAround, err := req.OSDK.SearchAround(ctx, functionsdk.SearchAroundRequest{
			Type: "Aircraft",
			Link: "workOrders",
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"searchPK":     page.Data[0].PK,
			"nextToken":    page.NextPageToken,
			"aroundPK":     around.Data[0].PK,
			"osdkAroundPK": osdkAround[0].PK,
			"aggGroups":    len(agg.Groups),
		}, nil
	})
	fnHTTP := httptest.NewServer(fnSrv.Handler())
	defer fnHTTP.Close()

	rt := &RemoteRuntime{
		Name:        "go_cb",
		URL:         fnHTTP.URL,
		CallbackURL: cbSrv.URL,
		Callbacks:   cbs,
		Client:      fnHTTP.Client(),
	}
	out, err := rt.CallQuery(context.Background(), ont, "inspectFleet", QueryInvokeInput{
		Ontology: "fleet",
		Actor: QueryActor{
			ID:                 "alice",
			Kind:               "USER",
			Purpose:            "MRO_OPS",
			AuthorizedPurposes: []string{"MRO_OPS"},
			RequestedPurpose:   "MRO_OPS",
		},
	})
	if err != nil {
		t.Fatalf("CallQuery failed: %v", err)
	}
	m, _ := out.(map[string]any)
	if m["searchPK"] != "WO-1" || m["nextToken"] != "page-2" || m["aroundPK"] != "WO-2" || m["osdkAroundPK"] != "WO-2" {
		t.Fatalf("unexpected query callback output: %#v", m)
	}
	if seenPurpose != "MRO_OPS" {
		t.Fatalf("expected X-Onto-Purpose=MRO_OPS forwarded to OSDK proxy, got %q", seenPurpose)
	}
	if len(seenPaths) < 4 {
		t.Fatalf("expected 4 OSDK proxy paths, got %v", seenPaths)
	}
}

func TestSystemReaderSearchAndAggregateAuditAndFailClosed(t *testing.T) {
	ont := compileCallbackTestOntology(t)
	loader := &stubCallbackLoader{
		objs: map[string][]*objstore.Object{
			"Invoice": {
				{Ref: objstore.ObjectRef{Type: "Invoice", PK: "INV-1"}, Version: 1, Props: map[string]any{"id": "INV-1", "number": "N-1", "amount": 100.0, "secretMargin": 99.0}},
				{Ref: objstore.ObjectRef{Type: "Invoice", PK: "INV-2"}, Version: 1, Props: map[string]any{"id": "INV-2", "number": "N-2", "amount": 250.0, "secretMargin": 88.0}},
			},
		},
	}
	readAudit := &captureReadAudit{}
	eng := &Engine{
		Ontologies:     staticOntSource{ont: ont},
		Clearances:     authz.Clearances{},
		SystemAccounts: stubSystemAccounts{profile: &serviceprincipal.Profile{Username: "svc-finance", OrgID: "default"}},
		ReadAudit:      readAudit,
	}
	sr := &systemReader{
		e:      eng,
		ont:    ont,
		at:     ont.ActionTypes["auditInvoices"],
		loader: loader,
		caller: Actor{ID: "bob", Kind: ActorUser},
	}

	// 1. Valid system search strips undeclared secretMargin and writes audit.read_log.
	page, err := sr.SearchCallback(context.Background(), CallbackSearchRequest{
		Type:    "Invoice",
		Where:   &objstore.Where{Gte: &objstore.Cmp{Field: "amount", Value: 100.0}},
		OrderBy: []objstore.OrderBy{{Field: "amount", Direction: "desc"}},
	})
	if err != nil {
		t.Fatalf("system SearchCallback: %v", err)
	}
	if len(page.Data) != 2 || page.Data[0].PK != "INV-2" {
		t.Fatalf("unexpected system search order/count: %+v", page.Data)
	}
	if _, leaked := page.Data[0].Props["secretMargin"]; leaked {
		t.Fatalf("undeclared property secretMargin leaked into system search result: %#v", page.Data[0].Props)
	}

	// 2. Valid system aggregate computes server-side sum/count over declared properties.
	agg, err := sr.AggregateCallback(context.Background(), CallbackAggregateRequest{
		Type:    "Invoice",
		Metrics: []objstore.Metric{{Op: "count"}, {Op: "sum", Field: "amount"}, {Op: "avg", Field: "amount"}},
	})
	if err != nil {
		t.Fatalf("system AggregateCallback: %v", err)
	}
	if len(agg.Groups) != 1 || agg.Groups[0].Metrics["sum_amount"] != 350.0 || agg.Groups[0].Metrics["avg_amount"] != 175.0 {
		t.Fatalf("unexpected system aggregate result: %+v", agg.Groups)
	}
	var ops []string
	for _, ev := range readAudit.events {
		ops = append(ops, ev.Operation)
	}
	if !slices.Equal(ops, []string{"SEARCH", "AGGREGATE"}) {
		t.Fatalf("expected audit operations [SEARCH AGGREGATE], got %v", ops)
	}

	// 3. Probing an undeclared property in Where or Metrics fails closed with SYSTEM_READ_NOT_DECLARED.
	if _, err := sr.AggregateCallback(context.Background(), CallbackAggregateRequest{
		Type:    "Invoice",
		Metrics: []objstore.Metric{{Op: "sum", Field: "secretMargin"}},
	}); err == nil {
		t.Fatalf("expected SYSTEM_READ_NOT_DECLARED for undeclared metric field secretMargin")
	}

	// 4. Exceeding MaxLinkDepth (3 hops) fails with MAX_LINK_DEPTH_EXCEEDED.
	if _, err := NormalizedSearchAroundHops(CallbackSearchAroundRequest{
		Type: "Aircraft",
		Hops: []CallbackSearchAroundHop{{Link: "a"}, {Link: "b"}, {Link: "c"}, {Link: "d"}},
	}); err == nil {
		t.Fatalf("expected MAX_LINK_DEPTH_EXCEEDED for 4 hops")
	}
}
