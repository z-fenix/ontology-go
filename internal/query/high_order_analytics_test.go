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
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func compileHighOrderTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`
ontology:
  apiName: sc_ho
  displayName: Supply Chain High Order
  connectors:
    ts_http:
      kind: timeseries_http
      url: http://127.0.0.1:9999
`)},
		"types.yaml": {Data: []byte(`
objectTypes:
  - apiName: Supplier
    primaryKey: supplierId
    titleProperty: name
    properties:
      supplierId: { type: string, required: true }
      name: { type: string, required: true }
      country: { type: string }
      secretCost: { type: double, sensitivity: RESTRICTED }
  - apiName: Shipment
    primaryKey: shipmentId
    titleProperty: shipmentId
    properties:
      shipmentId: { type: string, required: true }
      orderId: { type: string }
      supplierId: { type: string }
      delayHours: { type: double }
      tempSeries:
        type: timeseries
        timeseries:
          connector: ts_http
          endpoint: /points
          defaultUnit: C
  - apiName: SupplyOrder
    primaryKey: orderId
    titleProperty: orderId
    properties:
      orderId: { type: string, required: true }
      shortageRiskScore: { type: double }
      status: { type: string }
      internalMargin: { type: double, sensitivity: RESTRICTED }
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: shipmentSupplier
    from: { objectType: Shipment, apiName: supplier, cardinality: ONE }
    to: { objectType: Supplier, apiName: shipments, cardinality: MANY }
    foreignKey: { on: Shipment, property: supplierId }
  - apiName: shipmentOrder
    from: { objectType: Shipment, apiName: order, cardinality: ONE }
    to: { objectType: SupplyOrder, apiName: shipments, cardinality: MANY }
    foreignKey: { on: Shipment, property: orderId }
`)},
	}
	files, diags := spec.LoadFS(fsys, ".")
	if diags.HasErrors(false) {
		t.Fatalf("LoadFS: %v", diags)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("Compile: %v", cdiags)
	}
	return ont
}

func TestRunTimeSeriesFormulaPipelineAllOperators(t *testing.T) {
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	ptsA := []TimeSeriesPoint{
		{Timestamp: base, Value: 10},
		{Timestamp: base.Add(time.Minute), Value: 12},
		{Timestamp: base.Add(2 * time.Minute), Value: 11},
		{Timestamp: base.Add(3 * time.Minute), Value: 10},
		{Timestamp: base.Add(4 * time.Minute), Value: 100}, // sharp spike for zscoreAnomaly
	}
	ptsB := []TimeSeriesPoint{
		{Timestamp: base, Value: 2},
		{Timestamp: base.Add(time.Minute), Value: 4},
		{Timestamp: base.Add(2 * time.Minute), Value: 0}, // div-by-zero skipped cleanly
		{Timestamp: base.Add(3 * time.Minute), Value: 5},
		{Timestamp: base.Add(4 * time.Minute), Value: 10},
	}

	res, err := RunTimeSeriesFormulaPipeline(
		map[string][]TimeSeriesPoint{"a": ptsA, "b": ptsB},
		map[string]string{"a": "C", "b": "C"},
		[]TimeSeriesFormulaStep{
			{Output: "ma3", Op: "rollingMean", Input: "a", Window: 3},
			{Output: "std3", Op: "rollingStd", Input: "a", Window: 3},
			{Output: "min3", Op: "rollingMin", Input: "a", Window: 3},
			{Output: "max3", Op: "rollingMax", Input: "a", Window: 3},
			{Output: "deriv", Op: "derivative", Input: "a"},
			{Output: "cum", Op: "cumsum", Input: "a"},
			{Output: "shifted", Op: "shift", Input: "a", Shift: "1h"},
			{Output: "ratio", Op: "binaryOp", Left: "a", Right: "b", BinaryOp: "div"},
			{Output: "anom", Op: "zscoreAnomaly", Input: "a", Window: 5, Sigma: 1.8},
		},
	)
	if err != nil {
		t.Fatalf("RunTimeSeriesFormulaPipeline: %v", err)
	}
	byAlias := map[string]TimeSeriesFormulaSeries{}
	for _, s := range res {
		byAlias[s.Alias] = s
	}
	// rollingMean[2] = (10+12+11)/3 = 11
	if math.Abs(byAlias["ma3"].Points[2].Value-11.0) > 1e-6 {
		t.Fatalf("expected ma3[2]=11, got %v", byAlias["ma3"].Points[2].Value)
	}
	// rollingMax[4] = 100, rollingMin[4] = 10
	if byAlias["max3"].Points[4].Value != 100 || byAlias["min3"].Points[4].Value != 10 {
		t.Fatalf("unexpected min3/max3: %v / %v", byAlias["min3"].Points[4].Value, byAlias["max3"].Points[4].Value)
	}
	// cumsum[4] = 10+12+11+10+100 = 143
	if byAlias["cum"].Points[4].Value != 143 {
		t.Fatalf("expected cumsum[4]=143, got %v", byAlias["cum"].Points[4].Value)
	}
	// derivative[0] = (12-10)/60
	if math.Abs(byAlias["deriv"].Points[0].Value-(2.0/60.0)) > 1e-6 {
		t.Fatalf("unexpected derivative[0]: %v", byAlias["deriv"].Points[0].Value)
	}
	// shift +1h
	if !byAlias["shifted"].Points[0].Timestamp.Equal(base.Add(time.Hour)) {
		t.Fatalf("unexpected shifted timestamp: %v", byAlias["shifted"].Points[0].Timestamp)
	}
	// binaryOp div skipped b=0 -> 4 aligned points
	if len(byAlias["ratio"].Points) != 4 || byAlias["ratio"].Points[0].Value != 5.0 || byAlias["ratio"].Points[3].Value != 10.0 {
		t.Fatalf("unexpected binaryOp div points: %+v", byAlias["ratio"].Points)
	}
	// zscoreAnomaly detects spike at index 4
	if byAlias["anom"].AnomalyCount != 1 || !byAlias["anom"].Points[4].Anomaly {
		t.Fatalf("expected 1 anomaly at index 4, got count=%d pt4=%+v", byAlias["anom"].AnomalyCount, byAlias["anom"].Points[4])
	}
}

func TestLinkedFieldPermissionsAndScenarioPropagation(t *testing.T) {
	ont := compileHighOrderTestOntology(t)
	mem := &graphTestStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "Supplier", PK: "SUP-1"}:   {Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-1"}, Props: map[string]any{"supplierId": "SUP-1", "name": "Acme", "country": "CN", "secretCost": 99.5}, Version: 1},
			{Type: "SupplyOrder", PK: "SO-1"}: {Ref: objstore.ObjectRef{Type: "SupplyOrder", PK: "SO-1"}, Props: map[string]any{"orderId": "SO-1", "shortageRiskScore": 20.0, "status": "ON_TRACK", "internalMargin": 0.42}, Version: 1},
			{Type: "Shipment", PK: "SH-1"}:    {Ref: objstore.ObjectRef{Type: "Shipment", PK: "SH-1"}, Props: map[string]any{"shipmentId": "SH-1", "orderId": "SO-1", "supplierId": "SUP-1", "delayHours": 4.0}, Version: 1},
		},
		links: map[string][]objstore.ObjectRef{
			"Shipment:SH-1:supplier": {{Type: "Supplier", PK: "SUP-1"}},
			"Shipment:SH-1:order":    {{Type: "SupplyOrder", PK: "SO-1"}},
		},
	}
	scStore := objstore.NewMemScenarioStore()
	scMeta, err := scStore.CreateScenario(context.Background(), objstore.ScenarioMeta{
		ScenarioID:      "scn_prop_1",
		Ontology:        "sc_ho",
		BaseOntologyVer: ont.Version,
		Name:            "Port Delay Simulation",
		Status:          objstore.ScenarioOpen,
		CreatedBy:       "bob",
	})
	if err != nil {
		t.Fatalf("CreateScenario: %v", err)
	}

	svc := &Service{
		Store:      mem,
		Ontologies: quiverTestOntSource{ont: ont},
		Authz:      authz.AllowAll{},
		Scenarios:  scStore,
	}
	bob := Caller{ID: "bob", Clearance: "INTERNAL"}

	// 1. Linked property groupBy on RESTRICTED target field -> 403 FIELD_NOT_PERMITTED.
	if _, err := svc.Aggregate(context.Background(), bob, "Shipment", AggregateRequest{
		GroupBy: []string{"supplier.secretCost"},
	}); err == nil {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED for RESTRICTED linked field")
	} else {
		if e, ok := err.(*apperr.Error); !ok || e.HTTPStatus != http.StatusForbidden || e.Code != "FIELD_NOT_PERMITTED" {
			t.Fatalf("expected 403 FIELD_NOT_PERMITTED, got %v", err)
		}
	}

	// 2. Multi-valued 1:N linked groupBy -> 400 INVALID_LINKED_FIELD.
	if _, err := svc.Aggregate(context.Background(), bob, "Supplier", AggregateRequest{
		GroupBy: []string{"shipments.delayHours"},
	}); err == nil {
		t.Fatalf("expected 400 INVALID_LINKED_FIELD for 1:N link")
	} else if e, ok := err.(*apperr.Error); !ok || e.HTTPStatus != http.StatusBadRequest || e.Code != "INVALID_LINKED_FIELD" {
		t.Fatalf("expected 400 INVALID_LINKED_FIELD, got %v", err)
	}

	// 3. CoW Scenario in-memory Aggregate supports 1-hop linked field supplier.country!
	scCtx, err := svc.WithScenario(context.Background(), "sc_ho", scMeta.ScenarioID, bob)
	if err != nil {
		t.Fatalf("WithScenario: %v", err)
	}
	aggRes, err := svc.Aggregate(scCtx, bob, "Shipment", AggregateRequest{
		GroupBy: []string{"supplier.country"},
		Metrics: []objstore.Metric{{Op: "sum", Field: "delayHours"}},
	})
	if err != nil {
		t.Fatalf("Scenario linked Aggregate: %v", err)
	}
	if len(aggRes.Groups) != 1 || aggRes.Groups[0].Group["supplier.country"] != "CN" {
		t.Fatalf("expected CN group in Scenario linked aggregate, got %+v", aggRes.Groups)
	}

	// 4. Graph Propagation without scenarioId -> 400 SCENARIO_REQUIRED.
	if _, err := svc.PropagateGraph(context.Background(), bob, GraphPropagateRequest{
		SeedOverrides: []PropagationSeedOverride{{ObjectType: "Shipment", PK: "SH-1", Overrides: map[string]any{"delayHours": 72.0}}},
		Rules:         []PropagationRule{{FromType: "Shipment", LinkNav: "order", SetExpressions: map[string]string{"shortageRiskScore": "target.shortageRiskScore + source.delayHours"}}},
	}); err == nil {
		t.Fatalf("expected 400 SCENARIO_REQUIRED without scenarioId")
	} else if e, ok := err.(*apperr.Error); !ok || e.Code != "SCENARIO_REQUIRED" {
		t.Fatalf("expected SCENARIO_REQUIRED, got %v", err)
	}

	// 5. Graph Propagation exceeding maxHops=5 -> 400 INVALID_PROPAGATION_LIMIT.
	if _, err := svc.PropagateGraph(context.Background(), bob, GraphPropagateRequest{
		ScenarioID:    scMeta.ScenarioID,
		MaxHops:       5,
		SeedOverrides: []PropagationSeedOverride{{ObjectType: "Shipment", PK: "SH-1", Overrides: map[string]any{"delayHours": 72.0}}},
		Rules:         []PropagationRule{{FromType: "Shipment", LinkNav: "order", SetExpressions: map[string]string{"shortageRiskScore": "90.0"}}},
	}); err == nil {
		t.Fatalf("expected 400 INVALID_PROPAGATION_LIMIT for maxHops=5")
	} else if e, ok := err.(*apperr.Error); !ok || e.Code != "INVALID_PROPAGATION_LIMIT" {
		t.Fatalf("expected INVALID_PROPAGATION_LIMIT, got %v", err)
	}

	// 6. Valid Graph Propagation with applyToScenario=true:
	//    - Cascades Shipment.delayHours=72 -> SupplyOrder.shortageRiskScore=92 & status='AT_RISK'
	//    - Keeps internalMargin redacted (never leaked in before/after/delta!)
	//    - Persists to CoW Scenario overlay while production main stays untouched (20.0)!
	propRes, err := svc.PropagateGraph(context.Background(), bob, GraphPropagateRequest{
		ScenarioID:      scMeta.ScenarioID,
		MaxHops:         2,
		ApplyToScenario: true,
		SeedOverrides: []PropagationSeedOverride{
			{ObjectType: "Shipment", PK: "SH-1", Overrides: map[string]any{"delayHours": 72.0}},
		},
		Rules: []PropagationRule{
			{
				FromType:  "Shipment",
				LinkNav:   "order",
				Condition: "source.delayHours >= 48.0",
				SetExpressions: map[string]string{
					"shortageRiskScore": "target.shortageRiskScore + source.delayHours",
					"status":            "'AT_RISK'",
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("PropagateGraph: %v", err)
	}
	if !propRes.AppliedToScenario || len(propRes.AffectedNodes) != 2 {
		t.Fatalf("expected 2 affected nodes applied to scenario, got %+v", propRes)
	}
	var orderImpact *PropagatedNodeImpact
	for i := range propRes.AffectedNodes {
		if propRes.AffectedNodes[i].ObjectType == "SupplyOrder" {
			orderImpact = &propRes.AffectedNodes[i]
		}
	}
	if orderImpact == nil || orderImpact.Hop != 1 || orderImpact.After["shortageRiskScore"] != 92.0 || orderImpact.After["status"] != "AT_RISK" {
		t.Fatalf("unexpected SupplyOrder propagation impact: %+v", orderImpact)
	}
	if _, leaked := orderImpact.After["internalMargin"]; leaked {
		t.Fatalf("RESTRICTED internalMargin leaked in propagation output: %+v", orderImpact)
	}

	// Main production SupplyOrder MUST remain untouched (20.0), while Scenario view sees 92.0!
	mainOrder, _, err := svc.Get(context.Background(), bob, nil, "SupplyOrder", "SO-1")
	if err != nil || mainOrder.Properties["shortageRiskScore"] != 20.0 {
		t.Fatalf("main production order must remain 20.0, got %+v err=%v", mainOrder, err)
	}
	scCtxAfter, err := svc.WithScenario(context.Background(), "sc_ho", scMeta.ScenarioID, bob)
	if err != nil {
		t.Fatalf("WithScenario after apply: %v", err)
	}
	simOrder, _, err := svc.Get(scCtxAfter, bob, nil, "SupplyOrder", "SO-1")
	if err != nil || simOrder.Properties["shortageRiskScore"] != 92.0 {
		t.Fatalf("scenario order must reflect propagated 92.0, got %+v err=%v", simOrder, err)
	}

	// Verify HTTP handler wiring on /graph/propagate and /timeseries/formula.
	h := &Handler{Service: svc, Ontology: "sc_ho", Auth: auth.HeaderAuthenticator{}}
	routes := h.Routes()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/sc_ho/graph/propagate", strings.NewReader(`{"seedOverrides":[],"rules":[]}`))
	req.Header.Set("X-Actor", "bob")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on HTTP /graph/propagate without scenarioId, got %d %s", rec.Code, rec.Body.String())
	}
	var errBody map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
	if errBody["errorCode"] != "SCENARIO_REQUIRED" {
		t.Fatalf("expected errorCode SCENARIO_REQUIRED, got %+v", errBody)
	}
}
