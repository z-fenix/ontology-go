package query

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func buildFunctionDerivedOntology(timeoutMs int) *spec.CompiledOntology {
	return &spec.CompiledOntology{
		APIName: "mro",
		Version: 4,
		FunctionTypes: map[string]*spec.FunctionType{
			"computeOrderRiskBatch": {
				APIName:  "computeOrderRiskBatch",
				Function: spec.ActionFunction{Runtime: "python", Ref: "compute_order_risk_batch"},
			},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {
				APIName:       "WorkOrder",
				PrimaryKey:    "id",
				TitleProperty: "title",
				PropertyOrder: []string{"id", "title", "priority", "estimatedHours", "riskScore"},
				Properties: map[string]*spec.Property{
					"id":             {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
					"title":          {APIName: "title", Type: spec.TypeRef{Base: spec.TString}},
					"priority":       {APIName: "priority", Type: spec.TypeRef{Base: spec.TInteger}, Sensitivity: spec.SensPublic},
					"estimatedHours": {APIName: "estimatedHours", Type: spec.TypeRef{Base: spec.TDouble}, Sensitivity: spec.SensConfidential},
					"riskScore": {
						APIName:     "riskScore",
						Type:        spec.TypeRef{Base: spec.TDouble},
						Sensitivity: spec.SensPublic,
						Derived: &spec.DerivedSpec{
							Function: &spec.DerivedFunction{
								Ref:             "computeOrderRiskBatch",
								InputProperties: []string{"priority", "estimatedHours"},
								TimeoutMs:       timeoutMs,
							},
						},
					},
				},
			},
		},
	}
}

func TestFunctionDerivedBatchComputeVisibilityScopedCacheAndFaultMarker(t *testing.T) {
	ont := buildFunctionDerivedOntology(1500)
	var calls atomic.Int32
	var lastBatchSize atomic.Int32

	cbs := action.NewFunctionCallbacks()
	cbSrv := httptest.NewServer(http.StripPrefix("/internal/function-reads", cbs.Handler()))
	t.Cleanup(cbSrv.Close)

	rtSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Params struct {
				Rows []struct {
					PK         string         `json:"pk"`
					Properties map[string]any `json:"properties"`
				} `json:"rows"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		lastBatchSize.Store(int32(len(req.Params.Rows)))
		vals := map[string]any{}
		for _, row := range req.Params.Rows {
			p, _ := row.Properties["priority"].(float64)
			h, _ := row.Properties["estimatedHours"].(float64)
			vals[row.PK] = p*10 + h
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"output": map[string]any{"values": vals}})
	}))
	t.Cleanup(rtSrv.Close)

	store := &fakeStore{
		objs: []*objstore.Object{
			{
				Ref:     objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
				Version: 1,
				Props:   map[string]any{"id": "WO-1", "title": "Engine", "priority": 2, "estimatedHours": 5.5},
			},
			{
				Ref:     objstore.ObjectRef{Type: "WorkOrder", PK: "WO-2"},
				Version: 1,
				Props:   map[string]any{"id": "WO-2", "title": "Landing Gear", "priority": 1, "estimatedHours": 8.0},
			},
		},
	}

	svc := &Service{
		Ontologies: wbStaticOnt{ont},
		Store:      store,
		Authz:      authz.AllowAll{},
		Runtimes: map[string]*action.RemoteRuntime{
			"python": {
				Name:        "python",
				URL:         rtSrv.URL,
				CallbackURL: cbSrv.URL,
				Callbacks:   cbs,
				Timeout:     3 * time.Second,
			},
		},
	}

	ctx := tenant.WithOrg(context.Background(), "org-fn-derived")
	highClearance := Caller{ID: "alice", OrgID: "org-fn-derived", Kind: "USER", Clearance: string(spec.SensConfidential)}
	lowClearance := Caller{ID: "bob", OrgID: "org-fn-derived", Kind: "USER", Clearance: string(spec.SensPublic)}

	// 1. High-clearance caller triggers ONE single batch call for both rows (vectorized!)
	page1, err := svc.Search(ctx, highClearance, "WorkOrder", SearchRequest{PageSize: 10})
	if err != nil {
		t.Fatalf("search high clearance: %v", err)
	}
	if calls.Load() != 1 || lastBatchSize.Load() != 2 {
		t.Fatalf("expected 1 vectorized batch call of 2 rows, got calls=%d size=%d", calls.Load(), lastBatchSize.Load())
	}
	if len(page1.Data) != 2 || page1.Data[0].Properties["riskScore"] == nil {
		t.Fatalf("expected riskScore computed on page rows, got %+v", page1.Data)
	}

	// 2. Immediate repeat by same visibility hits 15s cache (still 1 call total!)
	if _, err := svc.Search(ctx, highClearance, "WorkOrder", SearchRequest{PageSize: 10}); err != nil {
		t.Fatalf("cached search: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 15s cache hit (calls=1), got calls=%d", calls.Load())
	}

	// 3. Low-clearance caller cannot read confidential inputProperty estimatedHours -> riskScore is security-trimmed/redacted
	// and NEVER receives alice's cached riskScore!
	pageLow, err := svc.Search(ctx, lowClearance, "WorkOrder", SearchRequest{PageSize: 10})
	if err != nil {
		t.Fatalf("search low clearance: %v", err)
	}
	if pageLow.Data[0].Properties["riskScore"] != nil {
		t.Fatalf("expected riskScore redacted for low clearance caller, got %+v", pageLow.Data[0])
	}

	// 4. Filter/Sort/Aggregate on function-derived property strictly returns 400 FUNCTION_DERIVED_NOT_FILTERABLE
	_, err = svc.Search(ctx, highClearance, "WorkOrder", SearchRequest{
		Where: &objstore.Where{Gt: &objstore.Cmp{Field: "riskScore", Value: 10}},
	})
	if ae := apperr.As(err); ae.HTTPStatus != http.StatusBadRequest || ae.Code != "FUNCTION_DERIVED_NOT_FILTERABLE" {
		t.Fatalf("expected 400 FUNCTION_DERIVED_NOT_FILTERABLE on where, got %+v", ae)
	}
	_, err = svc.Search(ctx, highClearance, "WorkOrder", SearchRequest{
		OrderBy: []objstore.OrderBy{{Field: "riskScore", Direction: "desc"}},
	})
	if ae := apperr.As(err); ae.HTTPStatus != http.StatusBadRequest || ae.Code != "FUNCTION_DERIVED_NOT_FILTERABLE" {
		t.Fatalf("expected 400 FUNCTION_DERIVED_NOT_FILTERABLE on orderBy, got %+v", ae)
	}
	_, err = svc.Aggregate(ctx, highClearance, "WorkOrder", AggregateRequest{
		GroupBy: []string{"riskScore"},
		Metrics: []objstore.Metric{{Op: "count"}},
	})
	if ae := apperr.As(err); ae.HTTPStatus != http.StatusBadRequest || ae.Code != "FUNCTION_DERIVED_NOT_FILTERABLE" {
		t.Fatalf("expected 400 FUNCTION_DERIVED_NOT_FILTERABLE on groupBy, got %+v", ae)
	}

	// 5. Runtime unavailable / timeout keeps main object row intact with non-silent __computeErrors marker
	svcBroken := &Service{
		Ontologies: wbStaticOnt{ont},
		Store:      store,
		Authz:      authz.AllowAll{},
		Runtimes:   nil,
	}
	pageBroken, err := svcBroken.Search(ctx, highClearance, "WorkOrder", SearchRequest{PageSize: 10})
	if err != nil {
		t.Fatalf("expected non-fatal search on derived function failure, got err=%v", err)
	}
	if len(pageBroken.Data) != 2 {
		t.Fatalf("expected main rows returned intact, got %d", len(pageBroken.Data))
	}
	if pageBroken.Data[0].Properties["title"] == "" {
		t.Fatalf("expected main row properties intact: %+v", pageBroken.Data[0])
	}
	if pageBroken.Data[0].Properties["riskScore"] != nil || pageBroken.Data[0].ComputeErrors["riskScore"] != ComputeErrorFunctionUnavailable {
		t.Fatalf("expected non-silent __computeErrors[riskScore]=FUNCTION_UNAVAILABLE, got %+v", pageBroken.Data[0])
	}
}
