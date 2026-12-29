package graphqlgw

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

func TestGraphQLProvenancePolymorphicSearchArrayStructAndArrayUnnest(t *testing.T) {
	ont := loadOntology(t)
	// Add an array<struct> property onto WorkOrder to verify strongly typed GraphQL list element object generation.
	ont.ObjectTypes["WorkOrder"].Properties["lineItems"] = &spec.Property{
		APIName: "lineItems",
		Type:    spec.TypeRef{Base: spec.TArray, Elem: &spec.TypeRef{Base: spec.TStruct}},
		Fields: map[string]*spec.StructField{
			"partCode": {APIName: "partCode", Type: spec.TypeRef{Base: spec.TString}, Required: true},
			"qty":      {APIName: "qty", Type: spec.TypeRef{Base: spec.TInteger}},
		},
		FieldOrder: []string{"partCode", "qty"},
	}
	ont.ObjectTypes["WorkOrder"].PropertyOrder = append(ont.ObjectTypes["WorkOrder"].PropertyOrder, "lineItems")

	be := &fakeBackend{}
	h := &Gateway{
		Ontologies: fixedOnt{ont},
		Backend:    be,
		Auth:       auth.HeaderAuthenticator{},
	}

	exec := func(query string) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"query": query})
		req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", "alice")
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
		}
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if errs, _ := resp["errors"].([]any); len(errs) > 0 {
			t.Fatalf("GraphQL errors: %+v", errs)
		}
		data, _ := resp["data"].(map[string]any)
		return data
	}

	// Introspect GroupBucketKind for ARRAY_UNNEST and WorkOrder.lineItems typed struct element.
	intro := exec(`query {
		bucketEnum: __type(name: "GroupBucketKind") { enumValues { name } }
		lineItemType: __type(name: "WorkOrderLineItemsItem") { name fields { name } }
		stepInput: __type(name: "TimeSeriesFormulaStepInput") { inputFields { name } }
	}`)
	enumVals := intro["bucketEnum"].(map[string]any)["enumValues"].([]any)
	foundUnnest := false
	for _, ev := range enumVals {
		if ev.(map[string]any)["name"] == "ARRAY_UNNEST" {
			foundUnnest = true
		}
	}
	if !foundUnnest {
		t.Fatalf("GroupBucketKind missing ARRAY_UNNEST: %+v", enumVals)
	}
	if intro["lineItemType"] == nil {
		t.Fatalf("expected strongly-typed WorkOrderLineItemsItem GraphQL type for array<struct>")
	}
	stepFields := intro["stepInput"].(map[string]any)["inputFields"].([]any)
	foundFrom, foundTo := false, false
	for _, f := range stepFields {
		switch f.(map[string]any)["name"] {
		case "fromUnit":
			foundFrom = true
		case "toUnit":
			foundTo = true
		}
	}
	if !foundFrom || !foundTo {
		t.Fatalf("TimeSeriesFormulaStepInput missing fromUnit/toUnit: %+v", stepFields)
	}

	// Query objectProvenance.
	d1 := exec(`query { objectProvenance(objectType: "WorkOrder", pk: "WO-1") { ontology ontologyVersion objectType pk version properties } }`)
	prov := d1["objectProvenance"].(map[string]any)
	if prov["pk"] != "WO-1" || prov["objectType"] != "WorkOrder" {
		t.Fatalf("unexpected objectProvenance: %+v", prov)
	}

	// Query multiObjectHybridSearch with highlight=true.
	d2 := exec(`query { multiObjectHybridSearch(query: "hydraulic valve", objectTypes: ["WorkOrder"], mode: "hybrid", highlight: true, pageSize: 5) { ontologyVersion visibility facets data { type pk score properties highlights } } }`)
	res := d2["multiObjectHybridSearch"].(map[string]any)
	hits := res["data"].([]any)
	if len(hits) != 1 || hits[0].(map[string]any)["pk"] != "WO-1" {
		t.Fatalf("unexpected multiObjectHybridSearch: %+v", res)
	}
	if hits[0].(map[string]any)["highlights"] == nil {
		t.Fatalf("expected highlights in multiObjectHybridSearch hit: %+v", hits[0])
	}
}
