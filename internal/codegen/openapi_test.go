package codegen

import (
	"encoding/json"
	"strings"
	"testing"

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
