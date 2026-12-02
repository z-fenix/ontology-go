package codegen

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/acme/ontology/internal/spec"
)

// OpenAPIOptions controls OpenAPI generation.
type OpenAPIOptions struct {
	// QueryURL and ActionURL are the server URLs of query-service and action-service.
	QueryURL  string
	ActionURL string
	// Header is added to info.description (e.g. the source commit).
	Header string
}

type m = map[string]any

func ref(name string) m { return m{"$ref": "#/components/schemas/" + name} }

var reComponent = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// component sanitizes a component name (OpenAPI allows ^[a-zA-Z0-9.\-_]+$).
func component(s string) string { return reComponent.ReplaceAllString(s, "_") }

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// valueSchema maps a property or parameter type to a JSON Schema (without null).
func valueSchema(ont *spec.CompiledOntology, t spec.TypeRef, c spec.Constraints, valueType string) m {
	if valueType != "" {
		if vt := ont.ValueTypes[valueType]; vt != nil {
			if len(c.Enum) == 0 {
				c.Enum = vt.Constraints.Enum
			}
			if c.Regex == nil {
				c.Regex = vt.Constraints.Regex
			}
			if c.Min == nil {
				c.Min = vt.Constraints.Min
			}
			if c.Max == nil {
				c.Max = vt.Constraints.Max
			}
		}
	}
	s := m{}
	switch t.Base {
	case spec.TString, spec.TAttachment:
		s["type"] = "string"
		if len(c.Enum) > 0 {
			s["enum"] = c.Enum
		}
		if c.Regex != nil {
			s["pattern"] = *c.Regex
		}
		if c.MinLen != nil {
			s["minLength"] = *c.MinLen
		}
		if c.MaxLen != nil {
			s["maxLength"] = *c.MaxLen
		}
	case spec.TInteger, spec.TLong:
		s["type"] = "integer"
		s["format"] = "int64"
		if t.Base == spec.TInteger {
			s["format"] = "int32"
		}
	case spec.TDouble:
		s["type"] = "number"
		s["format"] = "double"
	case spec.TDecimal:
		s["type"] = "string"
		s["format"] = "decimal"
		s["description"] = "Exact decimal as a string."
	case spec.TBoolean:
		s["type"] = "boolean"
	case spec.TDate:
		s["type"] = "string"
		s["format"] = "date"
	case spec.TTimestamp:
		s["type"] = "string"
		s["format"] = "date-time"
	case spec.TGeoPoint:
		s["type"] = "object"
		s["required"] = []string{"lat", "lon"}
		s["properties"] = m{"lat": m{"type": "number"}, "lon": m{"type": "number"}}
	case spec.TArray:
		s["type"] = "array"
		if t.Elem != nil {
			s["items"] = valueSchema(ont, *t.Elem, spec.Constraints{}, "")
		}
	case spec.TVector:
		s["type"] = "array"
		s["items"] = m{"type": "number"}
	default:
		s["type"] = "object"
	}
	if t.Base == spec.TInteger || t.Base == spec.TLong || t.Base == spec.TDouble {
		if c.Min != nil {
			s["minimum"] = *c.Min
		}
		if c.Max != nil {
			s["maximum"] = *c.Max
		}
	}
	return s
}

// nullable lets a schema also be null (properties are null when unset or hidden).
func nullable(s m) m {
	out := m{}
	for k, v := range s {
		out[k] = v
	}
	if t, ok := out["type"].(string); ok {
		out["type"] = []string{t, "null"}
	}
	if e, ok := out["enum"].([]string); ok {
		vals := make([]any, 0, len(e)+1)
		for _, v := range e {
			vals = append(vals, v)
		}
		out["enum"] = append(vals, nil)
	}
	return out
}

func errorResponse(desc string) m {
	return m{"description": desc, "content": m{"application/json": m{"schema": ref("Error")}}}
}

func jsonBody(schema m) m {
	return m{"required": true, "content": m{"application/json": m{"schema": schema}}}
}

func okResponse(desc string, schema m) m {
	return m{"description": desc, "content": m{"application/json": m{"schema": schema}}}
}

// sharedSchemas are the ontology-independent components.
func sharedSchemas() m {
	objRef := m{"type": "object", "required": []string{"type", "pk"}, "properties": m{"type": m{"type": "string"}, "pk": m{"type": "string"}}}
	return m{
		"Error": m{"type": "object", "required": []string{"errorCode", "message"}, "properties": m{
			"errorCode": m{"type": "string"}, "message": m{"type": "string"},
			"details": m{"type": "object", "additionalProperties": true}}},
		"ObjectRef":  objRef,
		"Visibility": m{"type": "string", "enum": []string{"none", "pushdown", "per_object"}},
		"Where": m{"type": "object", "description": "Untyped object-set filter (used inside link conditions).", "minProperties": 1, "maxProperties": 1,
			"additionalProperties": true},
		"CriterionResult": m{"type": "object", "required": []string{"index", "passed"}, "properties": m{
			"index": m{"type": "integer"}, "passed": m{"type": "boolean"}, "message": m{"type": "string"}}},
		"Validation": m{"type": "object", "required": []string{"result", "criteria"}, "properties": m{
			"result": m{"type": "string", "enum": []string{"VALID", "INVALID"}}, "criteria": m{"type": "array", "items": ref("CriterionResult")}}},
		"LinkEdit": m{"type": "object", "required": []string{"op", "linkType", "from", "to"}, "properties": m{
			"op": m{"type": "string", "enum": []string{"LINK", "UNLINK"}}, "linkType": m{"type": "string"}, "from": ref("ObjectRef"), "to": ref("ObjectRef")}},
		"EditSummary": m{"type": "object", "required": []string{"created", "modified", "deleted", "links"}, "properties": m{
			"created": m{"type": "array", "items": ref("ObjectRef")}, "modified": m{"type": "array", "items": ref("ObjectRef")},
			"deleted": m{"type": "array", "items": ref("ObjectRef")}, "links": m{"type": "array", "items": ref("LinkEdit")}}},
		"ApplyResult": m{"type": "object", "required": []string{"status", "ontologyVersion", "validation", "edits"}, "properties": m{
			"actionRid":        m{"type": "string"},
			"status":           m{"type": "string", "enum": []string{"VALID", "COMMITTED", "WRITEBACK_PENDING"}},
			"ontologyVersion":  m{"type": "integer", "format": "int64"},
			"validation":       ref("Validation"),
			"edits":            ref("EditSummary"),
			"consistencyToken": m{"type": "string"}}},
		"BatchItem": m{"type": "object", "required": []string{"index"}, "properties": m{
			"index": m{"type": "integer"}, "result": ref("ApplyResult"), "error": ref("Error")}},
		"BatchResponse": m{"type": "object", "required": []string{"results"}, "properties": m{"results": m{"type": "array", "items": ref("BatchItem")}}},
		"AggregateResult": m{"type": "object", "required": []string{"groups", "truncated", "ontologyVersion", "visibility"}, "properties": m{
			"groups": m{"type": "array", "items": m{"type": "object", "required": []string{"metrics"}, "properties": m{
				"group": m{"type": "object", "additionalProperties": true}, "metrics": m{"type": "object", "additionalProperties": true}}}},
			"truncated":       m{"type": "boolean"},
			"ontologyVersion": m{"type": "integer", "format": "int64"},
			"visibility":      ref("Visibility")}},
	}
}

// whereSchemas emits <T>Where and its operand schemas, with field names limited to <T>Field.
func whereSchemas(schemas m, tn string) {
	field := ref(tn + "Field")
	schemas[tn+"Cmp"] = m{"type": "object", "required": []string{"field", "value"}, "properties": m{"field": field, "value": m{}}}
	schemas[tn+"InCmp"] = m{"type": "object", "required": []string{"field", "values"}, "properties": m{"field": field, "values": m{"type": "array", "items": m{}}}}
	schemas[tn+"FieldRef"] = m{"type": "object", "required": []string{"field"}, "properties": m{"field": field}}
	cmp := ref(tn + "Cmp")
	self := ref(tn + "Where")
	schemas[tn+"Where"] = m{"type": "object", "minProperties": 1, "maxProperties": 1, "additionalProperties": false,
		"description": "Filter on " + tn + "; exactly one operator per object.",
		"properties": m{
			"and": m{"type": "array", "items": self}, "or": m{"type": "array", "items": self}, "not": self,
			"eq": cmp, "gt": cmp, "gte": cmp, "lt": cmp, "lte": cmp, "contains": cmp, "startsWith": cmp,
			"in": ref(tn + "InCmp"), "isNull": ref(tn + "FieldRef"),
			"link": m{"type": "object", "required": []string{"path"}, "properties": m{
				"path": m{"type": "string", "description": "Navigation name, or up to three joined with dots."}, "where": ref("Where")}},
		}}
}

// OpenAPIDocument builds an OpenAPI 3.1 document for one ontology: typed object reads per object
// type (query-service) and typed parameters per action type (action-service).
func OpenAPIDocument(ont *spec.CompiledOntology, opts OpenAPIOptions) (m, error) {
	queryURL, actionURL := opts.QueryURL, opts.ActionURL
	if queryURL == "" {
		queryURL = "http://localhost:8082"
	}
	if actionURL == "" {
		actionURL = queryURL
	}
	for _, u := range []string{queryURL, actionURL} {
		if pu, err := url.Parse(u); err != nil || pu.Scheme == "" || pu.Host == "" {
			return nil, fmt.Errorf("invalid server URL %q", u)
		}
	}
	queryURL, actionURL = strings.TrimRight(queryURL, "/"), strings.TrimRight(actionURL, "/")
	querySrv := []m{{"url": queryURL, "description": "query-service"}}
	actionSrv := []m{{"url": actionURL, "description": "action-service"}}
	base := "/api/v1/ontologies/" + url.PathEscape(ont.APIName)

	schemas := sharedSchemas()
	paths := m{}
	stdErrors := func() m {
		return m{
			"400": errorResponse("Invalid request."),
			"401": errorResponse("UNAUTHENTICATED."),
			"404": errorResponse("Not found, or not visible to the caller."),
		}
	}
	pkParam := m{"name": "pk", "in": "path", "required": true, "description": "Primary key.", "schema": m{"type": "string"}}

	seen := map[string]string{}
	for _, name := range sortedKeys(ont.ObjectTypes) {
		tn := component(name)
		if prev, dup := seen[tn]; dup {
			return nil, fmt.Errorf("object types %q and %q map to the same component name %q", prev, name, tn)
		}
		seen[tn] = name
		ot := ont.ObjectTypes[name]
		props := m{}
		var fields []string
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p.Type.Base == spec.TVector {
				continue // not returned by the query service
			}
			s := nullable(valueSchema(ont, p.Type, p.Constraints, p.ValueType))
			if p.Sensitivity == spec.SensConfidential || p.Sensitivity == spec.SensRestricted {
				s["description"] = string(p.Sensitivity) + ": null (and listed in __redacted) when the caller's clearance is lower."
			}
			props[pn] = s
			fields = append(fields, pn)
		}
		schemas[tn+"Properties"] = m{"type": "object", "properties": props, "additionalProperties": false}
		schemas[tn+"Field"] = m{"type": "string", "enum": fields, "description": "A property of " + name + "."}
		schemas[tn] = m{"type": "object", "required": []string{"type", "pk", "rid", "version", "properties"},
			"description": strings.TrimSpace(ot.DisplayName + " (primary key " + ot.PrimaryKey + ")"),
			"properties": m{
				"type":       m{"type": "string", "const": name},
				"pk":         m{"type": "string"},
				"rid":        m{"type": "string"},
				"version":    m{"type": "integer", "format": "int64"},
				"properties": ref(tn + "Properties"),
				"__redacted": m{"type": "array", "items": ref(tn + "Field")},
			}}
		schemas[tn+"Page"] = m{"type": "object", "required": []string{"data", "ontologyVersion"}, "properties": m{
			"data":            m{"type": "array", "items": ref(tn)},
			"nextPageToken":   m{"type": "string"},
			"ontologyVersion": m{"type": "integer", "format": "int64"},
			"visibility":      ref("Visibility"),
			"scanLimited":     m{"type": "boolean"},
		}}
		whereSchemas(schemas, tn)
		schemas[tn+"OrderBy"] = m{"type": "object", "required": []string{"field"}, "properties": m{
			"field": ref(tn + "Field"), "direction": m{"type": "string", "enum": []string{"asc", "desc"}}}}
		schemas[tn+"SearchRequest"] = m{"type": "object", "additionalProperties": false, "properties": m{
			"where":           ref(tn + "Where"),
			"orderBy":         m{"type": "array", "items": ref(tn + "OrderBy")},
			"pageSize":        m{"type": "integer", "minimum": 1, "maximum": 1000},
			"pageToken":       m{"type": "string"},
			"ontologyVersion": m{"type": "integer", "format": "int64"},
		}}
		schemas[tn+"AggregateRequest"] = m{"type": "object", "additionalProperties": false, "properties": m{
			"where":   ref(tn + "Where"),
			"groupBy": m{"type": "array", "items": ref(tn + "Field")},
			"metrics": m{"type": "array", "items": m{"type": "object", "required": []string{"op"}, "properties": m{
				"op": m{"type": "string", "enum": []string{"count", "sum", "avg", "min", "max"}}, "field": ref(tn + "Field"), "name": m{"type": "string"}}}},
			"limit":           m{"type": "integer", "minimum": 1},
			"ontologyVersion": m{"type": "integer", "format": "int64"},
		}}

		objBase := base + "/objects/" + url.PathEscape(name)
		paths[objBase+"/search"] = m{"servers": querySrv, "post": m{
			"operationId": "search" + tn, "summary": "Search " + name, "tags": []string{name},
			"requestBody": jsonBody(ref(tn + "SearchRequest")),
			"responses":   mergeM(m{"200": okResponse("One page of "+name+" objects.", ref(tn+"Page"))}, stdErrors()),
		}}
		paths[objBase+"/aggregate"] = m{"servers": querySrv, "post": m{
			"operationId": "aggregate" + tn, "summary": "Aggregate " + name, "tags": []string{name},
			"requestBody": jsonBody(ref(tn + "AggregateRequest")),
			"responses":   mergeM(m{"200": okResponse("Aggregation result.", ref("AggregateResult"))}, stdErrors()),
		}}
		paths[objBase+"/{pk}"] = m{"servers": querySrv, "parameters": []m{pkParam}, "get": m{
			"operationId": "get" + tn, "summary": "Get one " + name, "tags": []string{name},
			"responses": mergeM(m{"200": okResponse("The object.", ref(tn))}, stdErrors()),
		}}
		for _, nav := range ont.NavigationNames(name) {
			n, ok := ont.Navigate(name, nav)
			if !ok {
				continue
			}
			paths[objBase+"/{pk}/links/"+url.PathEscape(nav)] = m{"servers": querySrv, "parameters": []m{pkParam}, "get": m{
				"operationId": component(strings.ToLower(tn[:1]) + tn[1:] + "Links" + upperFirst(nav)),
				"summary":     fmt.Sprintf("%s linked to a %s (%s)", n.Target, name, nav),
				"tags":        []string{name},
				"parameters":  []m{{"name": "pageSize", "in": "query", "required": false, "schema": m{"type": "integer", "minimum": 1, "maximum": 1000}}},
				"responses":   mergeM(m{"200": okResponse("Linked objects visible to the caller.", ref(component(n.Target)+"Page"))}, stdErrors()),
			}}
		}
	}

	for _, name := range sortedKeys(ont.ActionTypes) {
		at := ont.ActionTypes[name]
		an := component(upperFirst(name))
		if prev, dup := seen[an+"Params"]; dup {
			return nil, fmt.Errorf("action types %q and %q map to the same component name %q", prev, name, an)
		}
		seen[an+"Params"] = name
		props := m{}
		required := []string{}
		for _, pn := range at.ParamOrder {
			p := at.Parameters[pn]
			var s m
			switch p.Type.Kind {
			case spec.KindObjectRef:
				s = m{"type": "string", "description": "Primary key of a " + p.Type.ObjectType + ".", "x-object-type": p.Type.ObjectType}
			case spec.KindObjectRefList:
				s = m{"type": "array", "items": m{"type": "string"}, "description": "Primary keys of " + p.Type.ObjectType + " objects.", "x-object-type": p.Type.ObjectType}
			default:
				s = valueSchema(ont, spec.TypeRef{Base: p.Type.Base}, p.Constraints, p.ValueType)
			}
			if p.Default != nil {
				s["default"] = p.Default
			}
			props[pn] = s
			if p.Required && p.Default == nil {
				required = append(required, pn)
			}
		}
		params := m{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			params["required"] = required
		}
		desc := strings.TrimSpace(at.DisplayName + ". " + at.Description)
		for _, c := range at.SubmissionCriteria {
			if c.Message != "" {
				desc += "\nPrecondition: " + c.Message
			}
		}
		schemas[an+"Params"] = params
		schemas[an+"Request"] = m{"type": "object", "required": []string{"parameters"}, "additionalProperties": false, "properties": m{
			"parameters": ref(an + "Params"), "ontologyVersion": m{"type": "integer", "format": "int64"}}}
		schemas[an+"BatchRequest"] = m{"type": "object", "required": []string{"requests"}, "properties": m{
			"requests": m{"type": "array", "minItems": 1, "maxItems": 100, "items": ref(an + "Request")}}}
		actionErrors := mergeM(stdErrors(), m{
			"403": errorResponse("PERMISSION_DENIED."),
			"409": errorResponse("STALE_OBJECT or IDEMPOTENCY_KEY_REUSED."),
			"422": errorResponse("SUBMISSION_CRITERIA_FAILED or EDIT_VALIDATION_FAILED."),
			"429": errorResponse("RATE_LIMITED (see Retry-After)."),
		})
		actBase := base + "/actions/" + url.PathEscape(name)
		paths[actBase+"/validate"] = m{"servers": actionSrv, "post": m{
			"operationId": "validate" + an, "summary": "Validate " + name, "description": desc, "tags": []string{"actions"},
			"requestBody": jsonBody(ref(an + "Request")),
			"responses":   mergeM(m{"200": okResponse("Valid.", ref("ApplyResult"))}, actionErrors),
		}}
		paths[actBase+"/apply"] = m{"servers": actionSrv, "post": m{
			"operationId": "apply" + an, "summary": "Run " + name, "description": desc, "tags": []string{"actions"},
			"parameters":  []m{{"name": "Idempotency-Key", "in": "header", "required": false, "schema": m{"type": "string"}}},
			"requestBody": jsonBody(ref(an + "Request")),
			"responses":   mergeM(m{"200": okResponse("COMMITTED or WRITEBACK_PENDING.", ref("ApplyResult"))}, actionErrors),
		}}
		paths[actBase+"/applyBatch"] = m{"servers": actionSrv, "post": m{
			"operationId": "applyBatch" + an, "summary": "Run " + name + " for several parameter sets", "tags": []string{"actions"},
			"requestBody": jsonBody(ref(an + "BatchRequest")),
			"responses":   mergeM(m{"200": okResponse("One result or error per item.", ref("BatchResponse"))}, stdErrors()),
		}}
	}

	tags := []m{}
	for _, name := range sortedKeys(ont.ObjectTypes) {
		ot := ont.ObjectTypes[name]
		tags = append(tags, m{"name": name, "description": strings.TrimSpace(ot.DisplayName + " objects.")})
	}
	if len(ont.ActionTypes) > 0 {
		tags = append(tags, m{"name": "actions", "description": "Action types."})
	}
	description := fmt.Sprintf("Typed API of ontology %q, version %d (checksum %s). Generated by ontoctl openapi generate; do not edit.",
		ont.APIName, ont.Version, ont.Checksum)
	if opts.Header != "" {
		description += " " + strings.ReplaceAll(opts.Header, "\n", " ")
	}
	title := ont.DisplayName
	if title == "" {
		title = ont.APIName
	}
	return m{
		"openapi": "3.1.0",
		"info": m{"title": title + " ontology API", "version": fmt.Sprintf("%d", ont.Version), "description": description,
			"license": m{"name": "Proprietary", "identifier": "LicenseRef-Proprietary"}},
		"servers":  querySrv,
		"security": []m{{"bearerAuth": []string{}}},
		"tags":     tags,
		"paths":    paths,
		"components": m{
			"securitySchemes": m{"bearerAuth": m{"type": "http", "scheme": "bearer", "bearerFormat": "JWT"}},
			"schemas":         schemas,
		},
	}, nil
}

func mergeM(a, b m) m {
	out := m{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// OpenAPI renders OpenAPIDocument as "json" (default) or "yaml". Keys are sorted, so the output
// is deterministic.
func OpenAPI(ont *spec.CompiledOntology, opts OpenAPIOptions, format string) ([]byte, error) {
	doc, err := OpenAPIDocument(ont, opts)
	if err != nil {
		return nil, err
	}
	switch format {
	case "", "json":
		b, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(b, '\n'), nil
	case "yaml", "yml":
		// Round-trip through JSON so that every value is a plain map/slice/scalar for yaml.v3.
		raw, err := json.Marshal(doc)
		if err != nil {
			return nil, err
		}
		var plain any
		if err := json.Unmarshal(raw, &plain); err != nil {
			return nil, err
		}
		return yaml.Marshal(plain)
	}
	return nil, fmt.Errorf("unsupported format %q (json or yaml)", format)
}
