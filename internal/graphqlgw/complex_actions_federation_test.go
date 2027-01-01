package graphqlgw

import (
	"testing"
	"testing/fstest"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/spec"
)

func TestGraphQLComplexActionParamsAndFederatedKineticSchema(t *testing.T) {
	compile := func(files map[string]string, up map[string]*spec.CompiledOntology) *spec.CompiledOntology {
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
    actionTypes: [escalateOrder]
    functionTypes: [calcRisk]
`,
		"objects.yaml": `objectTypes:
  - apiName: Order
    primaryKey: orderId
    titleProperty: title
    properties:
      orderId: { type: string, required: true }
      title: { type: string, required: true }
      priority: string
      amount: double
`,
		"actions.yaml": `actionTypes:
  - apiName: escalateOrder
    parameters:
      order: { type: "objectRef<Order>", required: true }
      priority: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{order}}"
          set:
            priority: "{{priority}}"
`,
		"functions.yaml": `functionTypes:
  - apiName: calcRisk
    parameters:
      order: { type: "objectRef<Order>", required: true }
    output: { type: double }
    expression: "order.amount * 0.1"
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
  - apiName: Site
    primaryKey: siteId
    titleProperty: name
    properties:
      siteId: { type: string, required: true }
      name: { type: string, required: true }
      coords: geopoint
      address:
        type: struct
        fields:
          city: { type: string, required: true }
      checkpoints:
        type: array<struct>
        fields:
          label: { type: string, required: true }
          point: geopoint
`,
		"actions.yaml": `actionTypes:
  - apiName: registerSite
    parameters:
      siteId: { type: string, required: true }
      name: { type: string, required: true }
      coords: { type: geopoint, required: true }
      address:
        type: struct
        required: true
        fields:
          city: { type: string, required: true }
      checkpoints:
        type: array<struct>
        fields:
          label: { type: string, required: true }
          point: geopoint
    rules:
      - createObject:
          objectType: Site
          set:
            siteId: "{{siteId}}"
            name: "{{name}}"
            coords: "{{coords}}"
            address: "{{address}}"
            checkpoints: "{{checkpoints}}"
`,
	}, map[string]*spec.CompiledOntology{"core_erp": provider})

	built, err := buildSchema(consumer, &fakeBackend{}, 50)
	if err != nil {
		t.Fatalf("buildSchema failed: %v", err)
	}
	mutFields := built.schema.MutationType().Fields()
	if mutFields["core_escalateOrder"] == nil {
		t.Fatal("expected federated mutation core_escalateOrder in GraphQL schema")
	}
	if mutFields["registerSite"] == nil {
		t.Fatal("expected registerSite mutation in GraphQL schema")
	}
	qFields := built.schema.QueryType().Fields()
	if qFields["core_calcRisk"] == nil {
		t.Fatal("expected federated query field core_calcRisk in GraphQL schema")
	}
	if built.schema.Type("RegisterSiteAddressInput") == nil {
		t.Fatal("expected strongly-typed RegisterSiteAddressInput GraphQL InputObject")
	}
	if built.schema.Type("RegisterSiteCheckpointsItemInput") == nil {
		t.Fatal("expected strongly-typed RegisterSiteCheckpointsItemInput GraphQL InputObject")
	}
}
