package query

import (
	"context"
	"net/http"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

type multiOntMemSource struct {
	onts map[string]*spec.CompiledOntology
}

func (m multiOntMemSource) Active(ctx context.Context) (*spec.CompiledOntology, error) {
	name := omsclient.OntologyFromContext(ctx)
	if ont, ok := m.onts[name]; ok {
		return ont, nil
	}
	for _, ont := range m.onts {
		return ont, nil
	}
	return nil, apperr.NotFound("ontology not found")
}

func (m multiOntMemSource) Get(ctx context.Context, _ int64) (*spec.CompiledOntology, error) {
	return m.Active(ctx)
}

func TestFederatedFunctionExecutionRevocationAndLinkedScenarioOverlay(t *testing.T) {
	compile := func(files map[string]string, up map[string]*spec.CompiledOntology) *spec.CompiledOntology {
		t.Helper()
		fsys := fstest.MapFS{}
		for k, v := range files {
			fsys[k] = &fstest.MapFile{Data: []byte(v)}
		}
		loaded, ld := spec.LoadFS(fsys, ".")
		ont, cd := spec.CompileWithOptions(loaded, spec.CompileOptions{Upstream: up})
		all := append(ld, cd...)
		if all.HasErrors(false) {
			t.Fatalf("compile failed: %s", all)
		}
		ont.Version = 1
		return ont
	}

	provider := compile(map[string]string{
		"ontology.yaml": `ontology:
  apiName: core_erp
  exports:
    objectTypes: [Order]
    functionTypes: [calcOrderScore]
`,
		"objects.yaml": `objectTypes:
  - apiName: Order
    primaryKey: orderId
    titleProperty: title
    properties:
      orderId: { type: string, required: true }
      title: { type: string, required: true }
      amount: double
`,
		"functions.yaml": `functionTypes:
  - apiName: calcOrderScore
    parameters:
      order: { type: "objectRef<Order>", required: true }
    output: { type: double }
    expression: "order.amount * 2.0"
`,
	}, nil)

	consumer := compile(map[string]string{
		"ontology.yaml": `ontology:
  apiName: field_ops
  imports:
    - alias: core
      ontology: core_erp
      minVersion: 1
`,
		"objects.yaml": `objectTypes:
  - apiName: Dispatch
    primaryKey: dispatchId
    titleProperty: summary
    properties:
      dispatchId: { type: string, required: true }
      summary: { type: string, required: true }
`,
	}, map[string]*spec.CompiledOntology{"core_erp": provider})

	store := &fakeStore{objs: []*objstore.Object{{
		Ref:     objstore.ObjectRef{Type: "Order", PK: "ORD-1"},
		Version: 1,
		Props:   map[string]any{"orderId": "ORD-1", "title": "Main Order", "amount": 50.0},
	}}}
	scenarios := objstore.NewMemScenarioStore()
	ontMap := map[string]*spec.CompiledOntology{"core_erp": provider, "field_ops": consumer}
	svc := &Service{
		Ontologies: multiOntMemSource{onts: ontMap},
		Store:      store,
		Authz:      authz.AllowAll{},
		Scenarios:  scenarios,
	}
	caller := Caller{ID: "alice"}
	ctx := omsclient.WithOntology(context.Background(), "field_ops")

	// 1. Baseline federated function execution evaluates core_erp expression over core_erp Order.
	res, err := svc.ExecuteFunction(ctx, caller, "core.calcOrderScore", ExecuteFunctionRequest{
		Parameters: map[string]any{"order": "ORD-1"},
	})
	if err != nil {
		t.Fatalf("ExecuteFunction core.calcOrderScore failed: %v", err)
	}
	if res.Function != "core.calcOrderScore" || res.Output != 100.0 {
		t.Fatalf("unexpected federated function result: %+v", res)
	}

	// 2. Linked cross-ontology child scenario overlay flows automatically into federated function execution.
	parentMeta, err := scenarios.CreateScenario(ctx, objstore.ScenarioMeta{
		Ontology:        "field_ops",
		Name:            "Sim",
		BaseOntologyVer: 1,
		Status:          objstore.ScenarioOpen,
		CreatedBy:       "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	childRec, err := scenarios.EnsureCrossOntologyChildScenario(ctx, *parentMeta, "core_erp", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scenarios.AppendScenarioActionSerial(ctx, provider, childRec.Meta.ScenarioID, objstore.ScenarioActionEntry{
		ActionRID:  "act-sim-1",
		ActionType: "updateOrder",
		ActorID:    "alice",
		Edits: []objstore.Edit{{
			Op:      objstore.OpModify,
			Ref:     objstore.ObjectRef{Type: "Order", PK: "ORD-1"},
			Changes: map[string]any{"amount": 125.0},
		}},
	}, map[objstore.ObjectRef]*objstore.Object{
		{Type: "Order", PK: "ORD-1"}: {
			Ref:     objstore.ObjectRef{Type: "Order", PK: "ORD-1"},
			Version: 1,
			Props:   map[string]any{"orderId": "ORD-1", "title": "Main Order", "amount": 50.0},
		},
	}); err != nil {
		t.Fatal(err)
	}

	scCtx, err := svc.WithScenario(ctx, "field_ops", parentMeta.ScenarioID, caller)
	if err != nil {
		t.Fatalf("WithScenario failed: %v", err)
	}
	simRes, err := svc.ExecuteFunction(scCtx, caller, "core.calcOrderScore", ExecuteFunctionRequest{
		Parameters: map[string]any{"order": "ORD-1"},
	})
	if err != nil {
		t.Fatalf("ExecuteFunction under linked scenario failed: %v", err)
	}
	if simRes.Output != 250.0 {
		t.Fatalf("expected simulated federated output 250.0, got %v", simRes.Output)
	}

	// 3. Direct query on provider ontology using parent ScenarioID resolves the linked child overlay transparently.
	provCtx := omsclient.WithOntology(context.Background(), "core_erp")
	provScCtx, err := svc.WithScenario(provCtx, "core_erp", parentMeta.ScenarioID, caller)
	if err != nil {
		t.Fatalf("WithScenario on provider with parent scenarioId failed: %v", err)
	}
	view, _, err := svc.Get(provScCtx, caller, nil, "Order", "ORD-1")
	if err != nil || view.Properties["amount"] != 125.0 {
		t.Fatalf("expected simulated provider Order.amount=125.0, got view=%+v err=%v", view, err)
	}

	// 4. Live export revocation returns 403 FEDERATED_EXPORT_REVOKED.
	revoked := *provider
	revoked.Exports = &spec.OntologyExports{ObjectTypes: []string{"Order"}}
	ontMap["core_erp"] = &revoked
	_, err = svc.ExecuteFunction(ctx, caller, "core.calcOrderScore", ExecuteFunctionRequest{
		Parameters: map[string]any{"order": "ORD-1"},
	})
	if err == nil || apperr.As(err).HTTPStatus != http.StatusForbidden || apperr.As(err).Code != "FEDERATED_EXPORT_REVOKED" {
		t.Fatalf("expected 403 FEDERATED_EXPORT_REVOKED, got: %v", err)
	}
}
