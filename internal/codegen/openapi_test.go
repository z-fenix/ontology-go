package codegen

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"gopkg.in/yaml.v3"
)

func openapiDoc(t *testing.T) map[string]any {
	t.Helper()
	raw, err := OpenAPI(example(t), OpenAPIOptions{QueryURL: "https://q.example.com/", ActionURL: "https://a.example.com"}, "json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func dig(t *testing.T, v any, path ...string) any {
	t.Helper()
	for _, p := range path {
		mm, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("%v: not an object at %q", path, p)
		}
		v, ok = mm[p]
		if !ok {
			t.Fatalf("%v: missing %q", path, p)
		}
	}
	return v
}

func TestOpenAPIPathsAndSchemas(t *testing.T) {
	doc := openapiDoc(t)
	if doc["openapi"] != "3.1.0" {
		t.Errorf("openapi = %v", doc["openapi"])
	}
	paths := doc["paths"].(map[string]any)
	for _, p := range []string{
		"/api/v1/ontologies/mro/objects/WorkOrder/search",
		"/api/v1/ontologies/mro/objects/WorkOrder/aggregate",
		"/api/v1/ontologies/mro/objects/WorkOrder/{pk}",
		"/api/v1/ontologies/mro/objects/WorkOrder/{pk}/links/aircraft",
		"/api/v1/ontologies/mro/objects/Aircraft/{pk}/links/workOrders",
		"/api/v1/ontologies/mro/interfaces/StatusTracked/search",
		"/api/v1/ontologies/mro/interfaces/StatusTracked/aggregate",
		"/api/v1/ontologies/mro/objectSets",
		"/api/v1/ontologies/mro/objectSets/{objectSetId}",
		"/api/v1/ontologies/mro/objectSets/search",
		"/api/v1/ontologies/mro/objectSets/aggregate",
		"/api/v1/ontologies/mro/attachments/upload",
		"/api/v1/ontologies/mro/attachments/{attachmentId}",
		"/api/v1/ontologies/mro/attachments/{attachmentId}/download",
		"/api/v1/ontologies/mro/scenarios",
		"/api/v1/ontologies/mro/scenarios/{scenarioId}",
		"/api/v1/ontologies/mro/scenarios/{scenarioId}/propose",
		"/api/v1/ontologies/mro/scenarios/{scenarioId}/commit",
		"/api/v1/ontologies/mro/scenarios/{scenarioId}/discard",
		"/api/v1/ontologies/mro/actions/assignWorkOrder/apply",
		"/api/v1/ontologies/mro/actions/groundAircraft/validate",
	} {
		if _, ok := paths[p]; !ok {
			t.Errorf("missing path %s", p)
		}
	}
	// Links return the target type's page.
	linkResp := dig(t, paths, "/api/v1/ontologies/mro/objects/WorkOrder/{pk}/links/aircraft", "get", "responses", "200", "content", "application/json", "schema", "$ref")
	if linkResp != "#/components/schemas/AircraftPage" {
		t.Errorf("WorkOrder.aircraft returns %v", linkResp)
	}
	// Servers: object reads go to query-service, actions to action-service (no trailing slash).
	if srv := dig(t, paths, "/api/v1/ontologies/mro/actions/assignWorkOrder/apply", "servers").([]any); srv[0].(map[string]any)["url"] != "https://a.example.com" {
		t.Errorf("action servers = %v", srv)
	}
	if srv := dig(t, paths, "/api/v1/ontologies/mro/objects/WorkOrder/search", "servers").([]any); srv[0].(map[string]any)["url"] != "https://q.example.com" {
		t.Errorf("query servers = %v", srv)
	}

	schemas := dig(t, doc, "components", "schemas").(map[string]any)
	fields := dig(t, schemas, "WorkOrderField", "enum").([]any)
	joined := ""
	for _, f := range fields {
		joined += f.(string) + ","
	}
	if !strings.Contains(joined, "status,") || strings.Contains(joined, "descriptionEmbedding") {
		t.Errorf("WorkOrderField = %v (vectors must be excluded)", fields)
	}
	status := dig(t, schemas, "WorkOrderProperties", "properties", "status").(map[string]any)
	if enum := status["enum"].([]any); len(enum) != 5 || enum[4] != nil {
		t.Errorf("status enum = %v, want the value-type enum plus null", enum)
	}
	cost := dig(t, schemas, "WorkOrderProperties", "properties", "estimatedCost").(map[string]any)
	if cost["format"] != "decimal" || !strings.Contains(cost["description"].(string), "CONFIDENTIAL") {
		t.Errorf("estimatedCost = %v", cost)
	}
	if tail := dig(t, schemas, "AircraftProperties", "properties", "tailNumber", "pattern"); tail != "^[A-Z]-[A-Z0-9]{4}$" {
		t.Errorf("value-type regex not applied: %v", tail)
	}
	req := dig(t, schemas, "AssignWorkOrderParams", "required").([]any)
	if len(req) != 2 || req[0] != "workOrder" || req[1] != "technician" {
		t.Errorf("AssignWorkOrderParams.required = %v", req)
	}
	if ot := dig(t, schemas, "AssignWorkOrderParams", "properties", "workOrder", "x-object-type"); ot != "WorkOrder" {
		t.Errorf("x-object-type = %v", ot)
	}
	whereField := dig(t, schemas, "WorkOrderCmp", "properties", "field", "$ref")
	if whereField != "#/components/schemas/WorkOrderField" {
		t.Errorf("filters must be typed by field: %v", whereField)
	}
	if _, hasLink := dig(t, schemas, "Interface_StatusTrackedWhere", "properties").(map[string]any)["link"]; hasLink {
		t.Error("interface Where schema must not allow link traversal")
	}
	if _, hasGroupBy := dig(t, schemas, "Interface_StatusTrackedAggregateRequest", "properties").(map[string]any)["groupBy"]; !hasGroupBy {
		t.Error("interface AggregateRequest schema must support groupBy")
	}
	if _, hasOS := schemas["ObjectSetDef"]; !hasOS {
		t.Error("ObjectSetDef schema must be emitted")
	}
}

func TestOpenAPISearchEndpointsWhenEnabled(t *testing.T) {
	ont := example(t)
	ont.ObjectTypes["WorkOrder"].Search = &spec.SearchConfig{
		Enabled:    true,
		TextFields: []string{"summary", "description"},
	}
	raw, err := OpenAPI(ont, OpenAPIOptions{}, "json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	paths := doc["paths"].(map[string]any)
	for _, p := range []string{
		"/api/v1/ontologies/mro/objects/WorkOrder/search/text",
		"/api/v1/ontologies/mro/objects/WorkOrder/search/semantic",
		"/api/v1/ontologies/mro/objects/WorkOrder/search/hybrid",
	} {
		if _, ok := paths[p]; !ok {
			t.Errorf("missing search path %s", p)
		}
	}
	// Aircraft has no search enabled, so search/text must not be emitted for it.
	if _, ok := paths["/api/v1/ontologies/mro/objects/Aircraft/search/text"]; ok {
		t.Error("Aircraft should not have /search/text when Search.Enabled is false")
	}
}

func TestOpenAPIYAMLAndDeterminism(t *testing.T) {
	a, err := OpenAPI(example(t), OpenAPIOptions{}, "yaml")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := OpenAPI(example(t), OpenAPIOptions{}, "yaml")
	if string(a) != string(b) {
		t.Error("generation must be deterministic")
	}
	var doc map[string]any
	if err := yaml.Unmarshal(a, &doc); err != nil || doc["openapi"] != "3.1.0" {
		t.Errorf("yaml output: %v, %v", doc["openapi"], err)
	}
	if _, err := OpenAPI(example(t), OpenAPIOptions{QueryURL: "not a url"}, "json"); err == nil {
		t.Error("an invalid server URL must be rejected")
	}
	if _, err := OpenAPI(example(t), OpenAPIOptions{}, "xml"); err == nil {
		t.Error("an unknown format must be rejected")
	}
}

func TestOpenAPIFunctionTypesStructAndSpatial(t *testing.T) {
	ont := example(t)
	ont.ObjectTypes["Aircraft"].Properties["location"] = &spec.Property{
		APIName:     "location",
		Type:        spec.TypeRef{Base: spec.TGeoPoint},
		Sensitivity: spec.SensInternal,
	}
	ont.ObjectTypes["Aircraft"].Properties["hangarSpec"] = &spec.Property{
		APIName:     "hangarSpec",
		Type:        spec.TypeRef{Base: spec.TStruct},
		Sensitivity: spec.SensInternal,
		FieldOrder:  []string{"bay"},
		Fields: map[string]*spec.StructField{
			"bay": {APIName: "bay", Type: spec.TypeRef{Base: spec.TString}, Required: true},
		},
	}
	ont.ObjectTypes["Aircraft"].PropertyOrder = append(ont.ObjectTypes["Aircraft"].PropertyOrder, "location", "hangarSpec")
	ont.FunctionTypes = map[string]*spec.FunctionType{
		"estimateCost": {
			APIName:    "estimateCost",
			ParamOrder: []string{"orders"},
			Parameters: map[string]*spec.FunctionParam{
				"orders": {APIName: "orders", Type: spec.FunctionDataType{Kind: spec.FKindObjectSet, ObjectType: "WorkOrder"}, Required: true},
			},
			Output: spec.FunctionOutput{
				Type:       spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TStruct}},
				FieldOrder: []string{"total"},
				Fields: map[string]*spec.StructField{
					"total": {APIName: "total", Type: spec.TypeRef{Base: spec.TDouble}, Required: true},
				},
			},
		},
	}
	doc, err := OpenAPIDocument(ont, OpenAPIOptions{})
	if err != nil {
		t.Fatal(err)
	}
	paths := doc["paths"].(map[string]any)
	if _, ok := paths["/api/v1/ontologies/mro/functions/estimateCost/execute"]; !ok {
		t.Fatal("missing function execute path")
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	whereProps := schemas["AircraftWhere"].(map[string]any)["properties"].(map[string]any)
	if whereProps["withinDistance"] == nil || whereProps["withinBoundingBox"] == nil {
		t.Errorf("AircraftWhere missing spatial operators: %v", whereProps)
	}
	fieldEnum := schemas["AircraftField"].(map[string]any)["enum"].([]string)
	var hasDotted bool
	for _, f := range fieldEnum {
		if f == "hangarSpec.bay" {
			hasDotted = true
		}
	}
	if !hasDotted {
		t.Errorf("AircraftField enum missing dotted struct path hangarSpec.bay: %v", fieldEnum)
	}
}
