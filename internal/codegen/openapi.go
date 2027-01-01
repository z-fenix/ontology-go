package codegen

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/acme/ontology/internal/search"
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

// appendFieldNames collects property names and (for typed struct properties) dotted sub-paths up to MaxStructDepth.
func appendFieldNames(dst []string, prefix string, fields map[string]*spec.StructField, order []string) []string {
	if len(fields) == 0 {
		return dst
	}
	keys := order
	if len(keys) == 0 {
		keys = sortedKeys(fields)
	}
	for _, k := range keys {
		sf := fields[k]
		if sf == nil {
			continue
		}
		path := prefix + "." + k
		dst = append(dst, path)
		if sf.Type.Base == spec.TStruct && len(sf.Fields) > 0 {
			dst = appendFieldNames(dst, path, sf.Fields, sf.FieldOrder)
		}
	}
	return dst
}

// valueSchema maps a property or parameter type to a JSON Schema (without null).
func valueSchema(ont *spec.CompiledOntology, t spec.TypeRef, c spec.Constraints, valueType string) m {
	return valueSchemaWithFields(ont, t, c, valueType, nil, nil)
}

func valueSchemaWithFields(ont *spec.CompiledOntology, t spec.TypeRef, c spec.Constraints, valueType string,
	fields map[string]*spec.StructField, fieldOrder []string) m {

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
	case spec.TUUID:
		s["type"] = "string"
		s["format"] = "uuid"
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
		return ref("GeoPoint")
	case spec.TMediaReference:
		return ref("MediaReference")
	case spec.TGeoShape:
		s["type"] = "object"
		s["properties"] = map[string]any{
			"type":        map[string]any{"type": "string", "enum": []string{"Point", "LineString", "Polygon", "MultiPolygon"}},
			"coordinates": map[string]any{},
		}
		s["required"] = []string{"type", "coordinates"}
	case spec.TStruct:
		s["type"] = "object"
		if len(fields) > 0 {
			order := fieldOrder
			if len(order) == 0 {
				order = sortedKeys(fields)
			}
			props := m{}
			var req []string
			for _, fn := range order {
				sf := fields[fn]
				if sf == nil {
					continue
				}
				props[fn] = valueSchemaWithFields(ont, sf.Type, sf.Constraints, sf.ValueType, sf.Fields, sf.FieldOrder)
				if sf.Required {
					req = append(req, fn)
				}
			}
			s["properties"] = props
			s["additionalProperties"] = false
			if len(req) > 0 {
				s["required"] = req
			}
		}
	case spec.TArray:
		s["type"] = "array"
		if t.Elem != nil {
			if t.Elem.Base == spec.TStruct && len(fields) > 0 {
				s["items"] = valueSchemaWithFields(ont, *t.Elem, spec.Constraints{}, "", fields, fieldOrder)
			} else {
				s["items"] = valueSchema(ont, *t.Elem, spec.Constraints{}, "")
			}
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
	if _, hasRef := s["$ref"]; hasRef {
		return m{"anyOf": []m{s, {"type": "null"}}}
	}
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
		"ObjectRef": objRef,
		"GeoPoint": m{"type": "object", "required": []string{"lat", "lon"}, "additionalProperties": false, "properties": m{
			"lat": m{"type": "number", "format": "double", "minimum": -90, "maximum": 90},
			"lon": m{"type": "number", "format": "double", "minimum": -180, "maximum": 180}}},
		"MediaReference": m{"type": "object", "required": []string{"mediaSet", "documentId"}, "properties": m{
			"mediaSet":   m{"type": "string"},
			"documentId": m{"type": "string"},
			"versionNum": m{"type": "integer"},
			"page":       m{"type": "integer"},
			"mimeType":   m{"type": "string"},
			"filename":   m{"type": "string"},
			"sha256":     m{"type": "string"},
			"locator":    m{"type": "string"},
			"bbox":       m{"type": "object", "additionalProperties": true},
			"_erased":    m{"type": "boolean"}}},
		"Visibility": m{"type": "string", "enum": []string{"none", "pushdown", "per_object", "scatter"}},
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
		"ReturnedObject": m{"type": "object", "required": []string{"type", "pk", "version", "properties"}, "properties": m{
			"ontology":   m{"type": "string"},
			"type":       m{"type": "string"},
			"pk":         m{"type": "string"},
			"version":    m{"type": "integer", "format": "int64"},
			"properties": m{"type": "object", "additionalProperties": true},
			"__redacted": m{"type": "array", "items": m{"type": "string"}},
		}},
		"ApplyResult": m{"type": "object", "required": []string{"status", "ontologyVersion", "validation", "edits"}, "properties": m{
			"actionRid":         m{"type": "string"},
			"scenarioId":        m{"type": "string"},
			"status":            m{"type": "string", "enum": []string{"VALID", "COMMITTED", "WRITEBACK_PENDING", "SCENARIO_RECORDED", "SCHEDULED", "PENDING_APPROVAL"}},
			"approvalId":        m{"type": "string", "description": "Approval request to decide when status is PENDING_APPROVAL; nothing is written before."},
			"ontologyVersion":   m{"type": "integer", "format": "int64"},
			"validation":        ref("Validation"),
			"edits":             ref("EditSummary"),
			"createdObjects":    m{"type": "array", "items": ref("ReturnedObject")},
			"modifiedObjects":   m{"type": "array", "items": ref("ReturnedObject")},
			"deletedObjectKeys": m{"type": "array", "items": ref("ObjectRef")},
			"hiddenEditCount":   m{"type": "integer"},
			"simulatedWebhook":  m{"type": "boolean"},
			"consistencyToken":  m{"type": "string"}}},
		"ActionJob": m{"type": "object", "required": []string{"id", "ontology", "actionType", "status", "totalItems", "processedItems", "succeededItems", "failedItems"}, "properties": m{
			"id":              m{"type": "string"},
			"orgId":           m{"type": "string"},
			"ontology":        m{"type": "string"},
			"branch":          m{"type": "string"},
			"actionType":      m{"type": "string"},
			"actorId":         m{"type": "string"},
			"mode":            m{"type": "string", "enum": []string{"CHUNKED", "ATOMIC"}},
			"chunkSize":       m{"type": "integer"},
			"status":          m{"type": "string", "enum": []string{"QUEUED", "RUNNING", "SUCCEEDED", "PARTIAL_FAILED", "FAILED", "CANCELLED"}},
			"totalItems":      m{"type": "integer"},
			"processedItems":  m{"type": "integer"},
			"succeededItems":  m{"type": "integer"},
			"failedItems":     m{"type": "integer"},
			"actionRids":      m{"type": "array", "items": m{"type": "string"}},
			"errorSummary":    m{"type": "string"},
			"notificationId":  m{"type": "string"},
			"cancelRequested": m{"type": "boolean"},
			"createdAt":       m{"type": "string", "format": "date-time"},
			"updatedAt":       m{"type": "string", "format": "date-time"},
			"startedAt":       m{"type": "string", "format": "date-time"},
			"finishedAt":      m{"type": "string", "format": "date-time"},
		}},
		"ActionJobList": m{"type": "object", "required": []string{"jobs"}, "properties": m{
			"jobs": m{"type": "array", "items": ref("ActionJob")},
		}},
		"SubmitActionJobRequest": m{"type": "object", "properties": m{
			"mode":             m{"type": "string", "enum": []string{"CHUNKED", "ATOMIC"}},
			"chunkSize":        m{"type": "integer"},
			"items":            m{"type": "array", "items": m{"type": "object", "additionalProperties": true}},
			"objectSetParam":   m{"type": "string"},
			"objectSet":        m{"type": "object", "additionalProperties": true},
			"parameters":       m{"type": "object", "additionalProperties": true},
			"ontologyVersion":  m{"type": "integer", "format": "int64"},
			"notifyOnComplete": m{"type": "boolean"},
		}},
		"BatchItem": m{"type": "object", "required": []string{"index"}, "properties": m{
			"index": m{"type": "integer"}, "result": ref("ApplyResult"), "error": ref("Error")}},
		"BatchResponse": m{"type": "object", "required": []string{"results"}, "properties": m{"results": m{"type": "array", "items": ref("BatchItem")}}},
		"AggregateResult": m{"type": "object", "required": []string{"groups", "truncated", "ontologyVersion", "visibility"}, "properties": m{
			"groups": m{"type": "array", "items": m{"type": "object", "required": []string{"metrics"}, "properties": m{
				"group": m{"type": "object", "additionalProperties": true}, "metrics": m{"type": "object", "additionalProperties": true}}}},
			"truncated":       m{"type": "boolean"},
			"ontologyVersion": m{"type": "integer", "format": "int64"},
			"visibility":      ref("Visibility")}},
		"ScenarioStatus": m{"type": "string", "enum": []string{"OPEN", "PENDING_APPROVAL", "COMMITTED", "DISCARDED", "SCHEMA_OUTDATED"}},
		"Scenario": m{"type": "object", "required": []string{"scenarioId", "ontology", "baseOntologyVersion", "name", "status", "createdBy", "createdAt", "updatedAt"},
			"properties": m{
				"scenarioId":          m{"type": "string"},
				"ontology":            m{"type": "string"},
				"baseOntologyVersion": m{"type": "integer", "format": "int64"},
				"name":                m{"type": "string"},
				"description":         m{"type": "string"},
				"status":              ref("ScenarioStatus"),
				"createdBy":           m{"type": "string"},
				"createdAt":           m{"type": "string", "format": "date-time"},
				"updatedAt":           m{"type": "string", "format": "date-time"},
				"committedAt":         m{"type": "string", "format": "date-time"},
				"editCount":           m{"type": "integer"},
				"actionCount":         m{"type": "integer"},
			}},
		"ScenarioCommitResult": m{"type": "object", "required": []string{"scenario", "commit"}, "properties": m{
			"scenario": ref("Scenario"), "commit": ref("ApplyResult")}},
		"ScenarioActionEntry": m{"type": "object", "required": []string{"seq", "actionType", "actor", "recordedAt"}, "properties": m{
			"seq":        m{"type": "integer"},
			"actionType": m{"type": "string"},
			"parameters": m{"type": "object", "additionalProperties": true},
			"actor":      m{"type": "string"},
			"recordedAt": m{"type": "string", "format": "date-time"},
		}},
		"ScenarioDetail": m{"allOf": []m{ref("Scenario"), {"type": "object", "properties": m{
			"edits":   ref("EditSummary"),
			"actions": m{"type": "array", "items": ref("ScenarioActionEntry")},
		}}}},
		"ScenarioList": m{"type": "object", "required": []string{"data"}, "properties": m{
			"data": m{"type": "array", "items": ref("Scenario")},
		}},
		"CreateScenarioRequest": m{"type": "object", "required": []string{"name"}, "additionalProperties": false, "properties": m{
			"name": m{"type": "string", "minLength": 1}, "description": m{"type": "string"},
		}},
		"Attachment": m{"type": "object", "required": []string{"attachmentId", "ontology", "filename", "contentType", "sizeBytes", "sha256", "status", "uploadedBy", "createdAt"},
			"properties": m{
				"attachmentId": m{"type": "string"},
				"ontology":     m{"type": "string"},
				"filename":     m{"type": "string"},
				"contentType":  m{"type": "string"},
				"sizeBytes":    m{"type": "integer", "format": "int64"},
				"sha256":       m{"type": "string"},
				"status":       m{"type": "string", "enum": []string{"STAGING", "BOUND"}},
				"objectType":   m{"type": "string"},
				"objectPk":     m{"type": "string"},
				"property":     m{"type": "string"},
				"uploadedBy":   m{"type": "string"},
				"createdAt":    m{"type": "string", "format": "date-time"},
				"expiresAt":    m{"type": "string", "format": "date-time"},
			}},
		"AttachmentDownload": m{"type": "object", "required": []string{"attachmentId", "filename", "contentType", "sizeBytes", "downloadUrl", "expiresAt"},
			"properties": m{
				"attachmentId": m{"type": "string"},
				"filename":     m{"type": "string"},
				"contentType":  m{"type": "string"},
				"sizeBytes":    m{"type": "integer", "format": "int64"},
				"downloadUrl":  m{"type": "string", "format": "uri"},
				"expiresAt":    m{"type": "string", "format": "date-time"},
			}},
	}
}

// whereSchemas emits <T>Where and its operand schemas, with field names limited to <T>Field.
func whereSchemas(schemas m, tn string) {
	field := ref(tn + "Field")
	schemas[tn+"Cmp"] = m{"type": "object", "required": []string{"field", "value"}, "properties": m{"field": field, "value": m{}}}
	schemas[tn+"InCmp"] = m{"type": "object", "required": []string{"field", "values"}, "properties": m{"field": field, "values": m{"type": "array", "items": m{}}}}
	schemas[tn+"FieldRef"] = m{"type": "object", "required": []string{"field"}, "properties": m{"field": field}}
	schemas[tn+"WithinDistanceCmp"] = m{"type": "object", "required": []string{"field", "center", "distanceMeters"}, "additionalProperties": false,
		"properties": m{"field": field, "center": ref("GeoPoint"), "distanceMeters": m{"type": "number", "format": "double", "minimum": 0}}}
	schemas[tn+"WithinBoundingBoxCmp"] = m{"type": "object", "required": []string{"field", "topLeft", "bottomRight"}, "additionalProperties": false,
		"properties": m{"field": field, "topLeft": ref("GeoPoint"), "bottomRight": ref("GeoPoint")}}
	cmp := ref(tn + "Cmp")
	self := ref(tn + "Where")
	schemas[tn+"Where"] = m{"type": "object", "minProperties": 1, "maxProperties": 1, "additionalProperties": false,
		"description": "Filter on " + tn + "; exactly one operator per object.",
		"properties": m{
			"and": m{"type": "array", "items": self}, "or": m{"type": "array", "items": self}, "not": self,
			"eq": cmp, "gt": cmp, "gte": cmp, "lt": cmp, "lte": cmp, "contains": cmp, "startsWith": cmp,
			"in": ref(tn + "InCmp"), "isNull": ref(tn + "FieldRef"),
			"withinDistance":    ref(tn + "WithinDistanceCmp"),
			"withinBoundingBox": ref(tn + "WithinBoundingBoxCmp"),
			"link": m{"type": "object", "required": []string{"path"}, "properties": m{
				"path": m{"type": "string", "description": "Navigation name, or up to three joined with dots."}, "where": ref("Where")}},
			"elemMatch": m{"type": "object", "required": []string{"field", "where"}, "properties": m{
				"field": field, "where": ref("Where")}},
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
			s := nullable(valueSchemaWithFields(ont, p.Type, p.Constraints, p.ValueType, p.Fields, p.FieldOrder))
			if p.Sensitivity == spec.SensConfidential || p.Sensitivity == spec.SensRestricted {
				s["description"] = string(p.Sensitivity) + ": null (and listed in __redacted) when the caller's clearance is lower."
			}
			if p.Status == spec.StatusDeprecated {
				s["deprecated"] = true
				if p.SunsetAt != "" {
					s["x-sunset-at"] = p.SunsetAt
				}
			}
			props[pn] = s
			fields = append(fields, pn)
			fields = appendFieldNames(fields, pn, p.Fields, p.FieldOrder)
		}
		schemas[tn+"Properties"] = m{"type": "object", "properties": props, "additionalProperties": false}
		schemas[tn+"Field"] = m{"type": "string", "enum": fields, "description": "A property of " + name + "."}
		objSchema := m{"type": "object", "required": []string{"type", "pk", "rid", "version", "properties"},
			"description": strings.TrimSpace(ot.DisplayName + " (primary key " + ot.PrimaryKey + ")"),
			"properties": m{
				"type":       m{"type": "string", "const": name},
				"pk":         m{"type": "string"},
				"rid":        m{"type": "string"},
				"version":    m{"type": "integer", "format": "int64"},
				"properties": ref(tn + "Properties"),
				"__redacted": m{"type": "array", "items": ref(tn + "Field")},
			}}
		if ot.StateMachine != nil {
			objSchema["x-ontology-state-machine"] = ot.StateMachine
		}
		if ot.Status == spec.StatusDeprecated {
			objSchema["deprecated"] = true
			if ot.SunsetAt != "" {
				objSchema["x-sunset-at"] = ot.SunsetAt
			}
		}
		schemas[tn] = objSchema
		schemas[tn+"Page"] = m{"type": "object", "required": []string{"data", "ontologyVersion"}, "properties": m{
			"data":            m{"type": "array", "items": ref(tn)},
			"nextPageToken":   m{"type": "string"},
			"ontologyVersion": m{"type": "integer", "format": "int64"},
			"visibility":      ref("Visibility"),
			"scanLimited":     m{"type": "boolean"},
			"indexIncomplete": m{"type": "boolean"},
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
			"where":          ref(tn + "Where"),
			"groupBy":        m{"type": "array", "items": ref(tn + "Field")},
			"groupByBuckets": m{"type": "array", "items": ref("GroupBucket")},
			"metrics": m{"type": "array", "items": m{"type": "object", "required": []string{"op"}, "properties": m{
				"op":         m{"type": "string", "enum": []string{"count", "sum", "avg", "min", "max", "countDistinct", "distinct_count", "percentile", "p50", "p90", "p95", "p99"}},
				"field":      ref(tn + "Field"),
				"name":       m{"type": "string"},
				"percentile": m{"type": "number", "format": "double", "exclusiveMinimum": 0, "exclusiveMaximum": 1},
			}}},
			"limit":           m{"type": "integer", "minimum": 1},
			"ontologyVersion": m{"type": "integer", "format": "int64"},
		}}

		objBase := base + "/objects/" + url.PathEscape(name)
		searchOp := m{
			"operationId": "search" + tn, "summary": "Search " + name, "tags": []string{name},
			"requestBody": jsonBody(ref(tn + "SearchRequest")),
			"responses":   mergeM(m{"200": okResponse("One page of "+name+" objects.", ref(tn+"Page"))}, stdErrors()),
		}
		aggOp := m{
			"operationId": "aggregate" + tn, "summary": "Aggregate " + name, "tags": []string{name},
			"requestBody": jsonBody(ref(tn + "AggregateRequest")),
			"responses":   mergeM(m{"200": okResponse("Aggregation result.", ref("AggregateResult"))}, stdErrors()),
		}
		getOp := m{
			"operationId": "get" + tn, "summary": "Get one " + name, "tags": []string{name},
			"responses": mergeM(m{"200": okResponse("The object.", ref(tn))}, stdErrors()),
		}
		if ot.Status == spec.StatusDeprecated {
			for _, op := range []m{searchOp, aggOp, getOp} {
				op["deprecated"] = true
				if ot.SunsetAt != "" {
					op["x-sunset-at"] = ot.SunsetAt
				}
			}
		}
		paths[objBase+"/search"] = m{"servers": querySrv, "post": searchOp}
		paths[objBase+"/aggregate"] = m{"servers": querySrv, "post": aggOp}
		paths[objBase+"/{pk}"] = m{"servers": querySrv, "parameters": []m{pkParam}, "get": getOp}
		for _, nav := range ont.NavigationNames(name) {
			n, ok := ont.Navigate(name, nav)
			if !ok {
				continue
			}
			respSchema := ref(component(n.Target) + "Page")
			summary := fmt.Sprintf("%s linked to a %s (%s)", n.Target, name, nav)
			if n.TargetOntology != "" {
				respSchema = m{
					"type": "object",
					"properties": m{
						"data":            m{"type": "array", "items": m{"type": "object"}},
						"ontologyVersion": m{"type": "integer", "format": "int64"},
					},
				}
				summary = fmt.Sprintf("Federated %s.%s linked to a %s (%s)", n.TargetOntology, n.Target, name, nav)
			}
			linkOp := m{
				"operationId": component(strings.ToLower(tn[:1]) + tn[1:] + "Links" + upperFirst(nav)),
				"summary":     summary,
				"tags":        []string{name},
				"parameters":  []m{{"name": "pageSize", "in": "query", "required": false, "schema": m{"type": "integer", "minimum": 1, "maximum": 1000}}},
				"responses":   mergeM(m{"200": okResponse("Linked objects visible to the caller.", respSchema)}, stdErrors()),
			}
			if (n.Link != nil && n.Link.Status == spec.StatusDeprecated) || ot.Status == spec.StatusDeprecated {
				linkOp["deprecated"] = true
				if n.Link != nil && n.Link.SunsetAt != "" {
					linkOp["x-sunset-at"] = n.Link.SunsetAt
				} else if ot.SunsetAt != "" {
					linkOp["x-sunset-at"] = ot.SunsetAt
				}
			}
			paths[objBase+"/{pk}/links/"+url.PathEscape(nav)] = m{"servers": querySrv, "parameters": []m{pkParam}, "get": linkOp}
		}
		if ot.Search != nil && ot.Search.Enabled {
			hasText := len(ot.Search.TextFields) > 0
			hasVec := len(search.VectorProperties(ot)) > 0
			if hasText || hasVec {
				schemas[tn+"SearchHit"] = m{"type": "object", "required": []string{"type", "pk", "rid", "version", "properties", "score"},
					"properties": m{
						"type": m{"type": "string", "const": name}, "pk": m{"type": "string"}, "rid": m{"type": "string"},
						"version": m{"type": "integer", "format": "int64"}, "properties": ref(tn + "Properties"),
						"__redacted": m{"type": "array", "items": ref(tn + "Field")},
						"score":      m{"type": "number", "format": "double"},
					}}
				schemas[tn+"SearchResultPage"] = m{"type": "object", "required": []string{"data", "ontologyVersion"}, "properties": m{
					"data":            m{"type": "array", "items": ref(tn + "SearchHit")},
					"nextPageToken":   m{"type": "string"},
					"totalCount":      m{"type": "integer"},
					"facets":          m{"type": "object", "additionalProperties": m{"type": "array", "items": ref("FacetBucket")}},
					"reranked":        m{"type": "boolean"},
					"ontologyVersion": m{"type": "integer", "format": "int64"},
					"visibility":      ref("Visibility"),
				}}
			}
			searchErrors := mergeM(stdErrors(), m{"403": errorResponse("FIELD_NOT_PERMITTED."), "501": errorResponse("SEARCH_UNAVAILABLE."), "502": errorResponse("SEARCH_FAILED."), "503": errorResponse("RERANK_NOT_CONFIGURED.")})
			if hasText {
				schemas[tn+"TextSearchRequest"] = m{"type": "object", "required": []string{"query"}, "additionalProperties": false, "properties": m{
					"query": m{"type": "string"}, "where": ref(tn + "Where"),
					"pageSize": m{"type": "integer", "minimum": 1, "maximum": 500}, "pageToken": m{"type": "string"},
					"facets": m{"type": "array", "items": ref("FacetRequest")}, "rerank": m{"type": "boolean"},
					"rerankTopN":      m{"type": "integer", "minimum": 1, "maximum": 50},
					"ontologyVersion": m{"type": "integer", "format": "int64"},
				}}
				paths[objBase+"/search/text"] = m{"servers": querySrv, "post": m{
					"operationId": "textSearch" + tn, "summary": "Full-text search " + name, "tags": []string{name},
					"requestBody": jsonBody(ref(tn + "TextSearchRequest")),
					"responses":   mergeM(m{"200": okResponse("Full-text hits.", ref(tn+"SearchResultPage"))}, searchErrors),
				}}
			}
			if hasVec {
				schemas[tn+"SemanticSearchRequest"] = m{"type": "object", "required": []string{"query"}, "additionalProperties": false, "properties": m{
					"query": m{"type": "string"}, "where": ref(tn + "Where"),
					"k": m{"type": "integer", "minimum": 1, "maximum": 500}, "pageSize": m{"type": "integer", "minimum": 1, "maximum": 500},
					"pageToken": m{"type": "string"}, "facets": m{"type": "array", "items": ref("FacetRequest")},
					"rerank": m{"type": "boolean"}, "rerankTopN": m{"type": "integer", "minimum": 1, "maximum": 50},
					"ontologyVersion": m{"type": "integer", "format": "int64"},
				}}
				paths[objBase+"/search/semantic"] = m{"servers": querySrv, "post": m{
					"operationId": "semanticSearch" + tn, "summary": "Semantic search " + name, "tags": []string{name},
					"requestBody": jsonBody(ref(tn + "SemanticSearchRequest")),
					"responses":   mergeM(m{"200": okResponse("Semantic hits.", ref(tn+"SearchResultPage"))}, searchErrors),
				}}
			}
			if hasText && hasVec {
				schemas[tn+"HybridSearchRequest"] = m{"type": "object", "required": []string{"query"}, "additionalProperties": false, "properties": m{
					"query": m{"type": "string"}, "where": ref(tn + "Where"),
					"pageSize": m{"type": "integer", "minimum": 1, "maximum": 500}, "pageToken": m{"type": "string"},
					"k":          m{"type": "integer", "minimum": 1, "maximum": 500},
					"textWeight": m{"type": "number", "format": "double"}, "vectorWeight": m{"type": "number", "format": "double"},
					"facets": m{"type": "array", "items": ref("FacetRequest")}, "rerank": m{"type": "boolean"},
					"rerankTopN":      m{"type": "integer", "minimum": 1, "maximum": 50},
					"ontologyVersion": m{"type": "integer", "format": "int64"},
				}}
				paths[objBase+"/search/hybrid"] = m{"servers": querySrv, "post": m{
					"operationId": "hybridSearch" + tn, "summary": "Hybrid RRF search " + name, "tags": []string{name},
					"requestBody": jsonBody(ref(tn + "HybridSearchRequest")),
					"responses":   mergeM(m{"200": okResponse("Hybrid RRF hits.", ref(tn+"SearchResultPage"))}, searchErrors),
				}}
			}
		}
	}

	for _, iname := range sortedKeys(ont.InterfaceTypes) {
		it := ont.InterfaceTypes[iname]
		itn := component("Interface_" + iname)
		props := m{}
		var fields []string
		for _, pn := range it.PropertyOrder {
			p := it.Properties[pn]
			props[pn] = nullable(valueSchemaWithFields(ont, p.Type, p.Constraints, p.ValueType, p.Fields, p.FieldOrder))
			fields = append(fields, pn)
			fields = appendFieldNames(fields, pn, p.Fields, p.FieldOrder)
		}
		schemas[itn+"Properties"] = m{"type": "object", "properties": props, "additionalProperties": true}
		schemas[itn+"Field"] = m{"type": "string", "enum": fields, "description": "A property of interface " + iname + "."}
		schemas[itn+"Object"] = m{"type": "object", "required": []string{"type", "pk", "rid", "version", "properties"},
			"properties": m{
				"ontology": m{"type": "string", "description": "Owning ontology apiName when returned from a federated cross-ontology interface query."},
				"type":     m{"type": "string"}, "pk": m{"type": "string"}, "rid": m{"type": "string"},
				"version": m{"type": "integer", "format": "int64"}, "properties": ref(itn + "Properties"),
				"__redacted": m{"type": "array", "items": m{"type": "string"}},
			}}
		schemas[itn+"Page"] = m{"type": "object", "required": []string{"data", "ontologyVersion"}, "properties": m{
			"data": m{"type": "array", "items": ref(itn + "Object")}, "nextPageToken": m{"type": "string"},
			"ontologyVersion": m{"type": "integer", "format": "int64"}, "visibility": ref("Visibility"), "scanLimited": m{"type": "boolean"},
			"indexIncomplete": m{"type": "boolean"},
		}}
		whereSchemas(schemas, itn)
		delete(schemas[itn+"Where"].(m)["properties"].(m), "link")
		schemas[itn+"OrderBy"] = m{"type": "object", "required": []string{"field"}, "properties": m{
			"field": ref(itn + "Field"), "direction": m{"type": "string", "enum": []string{"asc", "desc"}}}}
		schemas[itn+"SearchRequest"] = m{"type": "object", "additionalProperties": false, "properties": m{
			"where": ref(itn + "Where"), "orderBy": m{"type": "array", "items": ref(itn + "OrderBy")},
			"pageSize": m{"type": "integer", "minimum": 1, "maximum": 1000}, "pageToken": m{"type": "string"},
			"ontologyVersion":  m{"type": "integer", "format": "int64"},
			"includeFederated": m{"type": "boolean", "description": "Include authorized implementing types across federated same-organization ontologies."},
		}}
		schemas[itn+"AggregateRequest"] = m{"type": "object", "additionalProperties": false, "properties": m{
			"where":          ref(itn + "Where"),
			"groupBy":        m{"type": "array", "items": ref(itn + "Field")},
			"groupByBuckets": m{"type": "array", "items": ref("GroupBucket")},
			"metrics": m{"type": "array", "items": m{"type": "object", "required": []string{"op"}, "properties": m{
				"op":         m{"type": "string", "enum": []string{"count", "sum", "avg", "min", "max", "countDistinct", "distinct_count", "percentile", "p50", "p90", "p95", "p99"}},
				"field":      ref(itn + "Field"),
				"name":       m{"type": "string"},
				"percentile": m{"type": "number", "format": "double", "exclusiveMinimum": 0, "exclusiveMaximum": 1},
			}}},
			"limit":            m{"type": "integer", "minimum": 1},
			"ontologyVersion":  m{"type": "integer", "format": "int64"},
			"includeFederated": m{"type": "boolean", "description": "Include authorized implementing types across federated same-organization ontologies."},
		}}
		ifBase := base + "/interfaces/" + url.PathEscape(iname)
		ifSearchOp := m{
			"operationId": "searchInterface" + component(iname), "summary": "Search interface " + iname, "tags": []string{"interfaces"},
			"requestBody": jsonBody(ref(itn + "SearchRequest")),
			"responses":   mergeM(m{"200": okResponse("One page of objects implementing "+iname+".", ref(itn+"Page"))}, stdErrors()),
		}
		ifAggOp := m{
			"operationId": "aggregateInterface" + component(iname), "summary": "Aggregate interface " + iname, "tags": []string{"interfaces"},
			"requestBody": jsonBody(ref(itn + "AggregateRequest")),
			"responses":   mergeM(m{"200": okResponse("Merged aggregation across implementing types.", ref("AggregateResult"))}, stdErrors()),
		}
		if it.Status == spec.StatusDeprecated {
			schemas[itn+"Object"].(m)["deprecated"] = true
			for _, op := range []m{ifSearchOp, ifAggOp} {
				op["deprecated"] = true
				if it.SunsetAt != "" {
					op["x-sunset-at"] = it.SunsetAt
				}
			}
		}
		paths[ifBase+"/search"] = m{"servers": querySrv, "post": ifSearchOp}
		paths[ifBase+"/aggregate"] = m{"servers": querySrv, "post": ifAggOp}
	}

	schemas["ObjectSetDef"] = m{"type": "object", "minProperties": 1, "maxProperties": 1, "additionalProperties": false,
		"description": "Composable ObjectSet AST node; set exactly one operator.",
		"properties": m{
			"base": m{"type": "object", "minProperties": 1, "maxProperties": 1, "additionalProperties": false, "properties": m{
				"objectType": m{"type": "string"}, "interfaceType": m{"type": "string"},
			}},
			"ref": m{"type": "object", "required": []string{"objectSetId"}, "additionalProperties": false, "properties": m{
				"objectSetId": m{"type": "string"},
			}},
			"filter": m{"type": "object", "required": []string{"from"}, "additionalProperties": false, "properties": m{
				"from": ref("ObjectSetDef"), "where": ref("Where"),
			}},
			"searchAround": m{"type": "object", "required": []string{"from", "link"}, "additionalProperties": false, "properties": m{
				"from": ref("ObjectSetDef"), "link": m{"type": "string"},
			}},
			"spatialSearchAround": m{"type": "object",
				"required":             []string{"source", "sourceField", "targetType", "targetField", "predicate"},
				"additionalProperties": false,
				"description":          "Cross-object zero-foreign-key spatial join (enforces dual-side authorization, <= 5,000 visible source objects, and distanceMeters <= 500,000).",
				"properties": m{
					"source":         ref("ObjectSetDef"),
					"sourceField":    m{"type": "string"},
					"targetType":     m{"type": "string"},
					"targetField":    m{"type": "string"},
					"predicate":      m{"type": "string", "enum": []string{"intersects", "within", "contains", "withinDistance"}},
					"distanceMeters": m{"type": "number", "format": "double", "minimum": 0, "maximum": 500000},
				}},
			"narrowTo": m{"type": "object", "required": []string{"from"}, "additionalProperties": false,
				"description": "Narrow an interface ObjectSet to an implementing ObjectType or sub-InterfaceType (400 INVALID_INTERFACE_NARROWING on invalid target).",
				"properties": m{
					"from": ref("ObjectSetDef"), "objectType": m{"type": "string"}, "interfaceType": m{"type": "string"},
				}},
			"union":     m{"type": "array", "minItems": 2, "maxItems": 16, "items": ref("ObjectSetDef")},
			"intersect": m{"type": "array", "minItems": 2, "maxItems": 16, "items": ref("ObjectSetDef")},
			"subtract": m{"type": "object", "required": []string{"left", "right"}, "additionalProperties": false, "properties": m{
				"left": ref("ObjectSetDef"), "right": ref("ObjectSetDef"),
			}},
		}}
	schemas["ObjectSetHandle"] = m{"type": "object", "required": []string{"objectSetId", "expiresAt"}, "properties": m{
		"objectSetId": m{"type": "string"}, "objectType": m{"type": "string"}, "interfaceType": m{"type": "string"},
		"objectSet": ref("ObjectSetDef"), "ontologyVersion": m{"type": "integer", "format": "int64"},
		"expiresAt": m{"type": "string", "format": "date-time"},
	}}
	schemas["CreateObjectSetRequest"] = m{"type": "object", "required": []string{"objectSet"}, "additionalProperties": false, "properties": m{
		"objectSet": ref("ObjectSetDef"), "ontologyVersion": m{"type": "integer", "format": "int64"},
	}}
	schemas["ObjectSetSearchRequest"] = m{"type": "object", "required": []string{"objectSet"}, "additionalProperties": false, "properties": m{
		"objectSet": ref("ObjectSetDef"),
		"orderBy": m{"type": "array", "items": m{"type": "object", "required": []string{"field"}, "properties": m{
			"field": m{"type": "string"}, "direction": m{"type": "string", "enum": []string{"asc", "desc"}},
		}}},
		"pageSize": m{"type": "integer", "minimum": 1, "maximum": 1000}, "pageToken": m{"type": "string"},
		"ontologyVersion": m{"type": "integer", "format": "int64"},
	}}
	schemas["RangeBucket"] = m{"type": "object", "properties": m{
		"label": m{"type": "string"}, "from": m{"type": "number", "format": "double"}, "to": m{"type": "number", "format": "double"},
	}}
	schemas["GeoBoundingBox"] = m{"type": "object", "required": []string{"minLat", "minLon", "maxLat", "maxLon"}, "properties": m{
		"minLat": m{"type": "number", "format": "double"},
		"minLon": m{"type": "number", "format": "double"},
		"maxLat": m{"type": "number", "format": "double"},
		"maxLon": m{"type": "number", "format": "double"},
	}}
	schemas["GroupBucket"] = m{"type": "object", "required": []string{"field"}, "properties": m{
		"field": m{"type": "string"}, "kind": m{"type": "string", "enum": []string{"exact", "dateHistogram", "range", "geohash"}},
		"name": m{"type": "string"}, "interval": m{"type": "string", "enum": []string{"hour", "day", "week", "month", "quarter", "year"}},
		"timeZone": m{"type": "string"}, "ranges": m{"type": "array", "items": ref("RangeBucket")},
		"precision": m{"type": "integer", "minimum": 1, "maximum": 8},
	}}
	schemas["FacetRequest"] = m{"type": "object", "required": []string{"field"}, "properties": m{
		"field": m{"type": "string"}, "size": m{"type": "integer", "minimum": 1, "maximum": 100},
		"ranges": m{"type": "array", "items": ref("RangeBucket")},
	}}
	schemas["FacetBucket"] = m{"type": "object", "required": []string{"value", "count"}, "properties": m{
		"value": m{"type": "string"}, "count": m{"type": "integer", "format": "int64"},
	}}
	schemas["ObjectSetAggregateRequest"] = m{"type": "object", "required": []string{"objectSet"}, "additionalProperties": false, "properties": m{
		"objectSet":      ref("ObjectSetDef"),
		"groupBy":        m{"type": "array", "items": m{"type": "string"}},
		"groupByBuckets": m{"type": "array", "items": ref("GroupBucket")},
		"metrics": m{"type": "array", "items": m{"type": "object", "required": []string{"op"}, "properties": m{
			"op":         m{"type": "string", "enum": []string{"count", "sum", "avg", "min", "max", "countDistinct", "distinct_count", "percentile", "p50", "p90", "p95", "p99"}},
			"field":      m{"type": "string"},
			"name":       m{"type": "string"},
			"percentile": m{"type": "number", "format": "double", "exclusiveMinimum": 0, "exclusiveMaximum": 1},
		}}},
		"limit": m{"type": "integer", "minimum": 1}, "ontologyVersion": m{"type": "integer", "format": "int64"},
	}}
	schemas["GenericObject"] = m{"type": "object", "required": []string{"type", "pk", "rid", "version", "properties"}, "properties": m{
		"type": m{"type": "string"}, "pk": m{"type": "string"}, "rid": m{"type": "string"},
		"version": m{"type": "integer", "format": "int64"}, "properties": m{"type": "object", "additionalProperties": true},
		"__redacted": m{"type": "array", "items": m{"type": "string"}},
	}}
	schemas["GenericPage"] = m{"type": "object", "required": []string{"data", "ontologyVersion"}, "properties": m{
		"data": m{"type": "array", "items": ref("GenericObject")}, "nextPageToken": m{"type": "string"},
		"ontologyVersion": m{"type": "integer", "format": "int64"}, "visibility": ref("Visibility"), "scanLimited": m{"type": "boolean"},
		"indexIncomplete": m{"type": "boolean"},
	}}
	paths[base+"/objectSets"] = m{"servers": querySrv, "post": m{
		"operationId": "createObjectSet", "summary": "Register a temporary 24h-TTL ObjectSet handle", "tags": []string{"objectSets"},
		"requestBody": jsonBody(ref("CreateObjectSetRequest")),
		"responses":   mergeM(m{"201": okResponse("Registered ObjectSet handle.", ref("ObjectSetHandle"))}, stdErrors()),
	}}
	paths[base+"/objectSets/{objectSetId}"] = m{"servers": querySrv, "get": m{
		"operationId": "getObjectSet", "summary": "Read a registered 24h-TTL ObjectSet handle", "tags": []string{"objectSets"},
		"parameters": []m{{"name": "objectSetId", "in": "path", "required": true, "schema": m{"type": "string"}}},
		"responses": mergeM(m{
			"200": okResponse("Registered ObjectSet handle.", ref("ObjectSetHandle")),
			"404": errorResponse("OBJECT_SET_NOT_FOUND (missing, expired, or owned by another principal)."),
		}, stdErrors()),
	}}
	paths[base+"/objectSets/search"] = m{"servers": querySrv, "post": m{
		"operationId": "searchObjectSet", "summary": "Search a composable ObjectSet AST", "tags": []string{"objectSets"},
		"requestBody": jsonBody(ref("ObjectSetSearchRequest")),
		"responses":   mergeM(m{"200": okResponse("One page of matching objects.", ref("GenericPage"))}, stdErrors()),
	}}
	paths[base+"/objectSets/aggregate"] = m{"servers": querySrv, "post": m{
		"operationId": "aggregateObjectSet", "summary": "Aggregate a composable ObjectSet AST", "tags": []string{"objectSets"},
		"requestBody": jsonBody(ref("ObjectSetAggregateRequest")),
		"responses":   mergeM(m{"200": okResponse("Aggregation result.", ref("AggregateResult"))}, stdErrors()),
	}}

	// Deterministic Token-Budgeted Subgraph Context Assembly.
	schemas["ContextRequest"] = m{"type": "object", "required": []string{"seeds"}, "additionalProperties": false, "properties": m{
		"seeds":              m{"type": "array", "minItems": 1, "maxItems": 32, "items": ref("ObjectRef")},
		"maxHops":            m{"type": "integer", "minimum": 0, "maximum": 3, "default": 1},
		"maxTokens":          m{"type": "integer", "minimum": 32, "maximum": 32768, "default": 4000},
		"maxObjects":         m{"type": "integer", "minimum": 1, "maximum": 200, "default": 50},
		"includeLogs":        m{"type": "boolean", "default": true},
		"includeAttachments": m{"type": "boolean", "default": true},
		"ontologyVersion":    m{"type": "integer", "format": "int64"},
	}}
	schemas["ContextResult"] = m{"type": "object", "required": []string{"nodes", "edges", "citations", "markdown", "usedTokens", "maxTokens", "truncated", "ontologyVersion"},
		"properties": m{
			"nodes": m{"type": "array", "items": m{"type": "object", "required": []string{"type", "pk", "rid", "version", "hop", "properties"}, "properties": m{
				"type": m{"type": "string"}, "pk": m{"type": "string"}, "rid": m{"type": "string"},
				"version": m{"type": "integer", "format": "int64"}, "hop": m{"type": "integer"}, "title": m{"type": "string"},
				"properties":  m{"type": "object", "additionalProperties": true},
				"__redacted":  m{"type": "array", "items": m{"type": "string"}},
				"logs":        m{"type": "array", "items": m{"type": "object", "additionalProperties": true}},
				"attachments": m{"type": "array", "items": m{"type": "object", "additionalProperties": true}},
			}}},
			"edges": m{"type": "array", "items": m{"type": "object", "required": []string{"from", "link", "to"}, "properties": m{
				"from": ref("ObjectRef"), "link": m{"type": "string"}, "to": ref("ObjectRef"),
			}}},
			"citations": m{"type": "array", "items": m{"type": "object", "required": []string{"rid", "type", "pk", "hop"}, "properties": m{
				"rid": m{"type": "string"}, "type": m{"type": "string"}, "pk": m{"type": "string"},
				"hop": m{"type": "integer"}, "title": m{"type": "string"},
			}}},
			"markdown":        m{"type": "string"},
			"usedTokens":      m{"type": "integer"},
			"maxTokens":       m{"type": "integer"},
			"truncated":       m{"type": "boolean"},
			"ontologyVersion": m{"type": "integer", "format": "int64"},
		}}
	paths[base+"/objects/context"] = m{"servers": querySrv, "post": m{
		"operationId": "objectsContext", "summary": "Assemble a deterministic token-budgeted subgraph around anchor objects", "tags": []string{"objectSets"},
		"parameters":  []m{{"name": "X-Onto-Scenario", "in": "header", "required": false, "schema": m{"type": "string"}}},
		"requestBody": jsonBody(ref("ContextRequest")),
		"responses":   mergeM(m{"200": okResponse("Subgraph context package.", ref("ContextResult"))}, stdErrors()),
	}}
	paths[base+"/objects/suggest"] = m{"servers": querySrv, "post": m{
		"operationId": "suggestObjects", "summary": "Security-trimmed prefix and fuzzy autocomplete across authorized object types", "tags": []string{"objectSets"},
		"requestBody": jsonBody(m{"type": "object", "required": []string{"prefix"}, "properties": m{"prefix": m{"type": "string"}, "objectTypes": m{"type": "array", "items": m{"type": "string"}}, "interfaceType": m{"type": "string"}, "fuzzy": m{"type": "boolean"}, "limit": m{"type": "integer"}}}),
		"responses":   mergeM(m{"200": okResponse("Autocomplete suggestions.", m{"type": "object", "additionalProperties": true})}, stdErrors()),
	}}
	paths[base+"/timeseries/batch-points"] = m{"servers": querySrv, "post": m{
		"operationId": "batchTimeSeriesPoints", "summary": "Vectorized batch retrieval of up to 100 authorized object timeseries properties", "tags": []string{"objectSets"},
		"requestBody": jsonBody(m{"type": "object", "required": []string{"items"}, "properties": m{"items": m{"type": "array", "items": m{"type": "object"}}, "from": m{"type": "string"}, "to": m{"type": "string"}, "interval": m{"type": "string"}, "agg": m{"type": "string"}, "limit": m{"type": "integer"}}}),
		"responses":   mergeM(m{"200": okResponse("Ordered batch timeseries points.", m{"type": "object", "additionalProperties": true})}, stdErrors()),
	}}

	// S3 Attachments.
	attIDParam := m{"name": "attachmentId", "in": "path", "required": true, "schema": m{"type": "string"}}
	paths[base+"/attachments/upload"] = m{"servers": querySrv, "post": m{
		"operationId": "uploadAttachment", "summary": "Stage a binary attachment in S3", "tags": []string{"attachments"},
		"parameters": []m{
			{"name": "X-Attachment-Filename", "in": "header", "required": false, "schema": m{"type": "string"}},
		},
		"requestBody": m{"required": true, "content": m{"application/octet-stream": m{"schema": m{"type": "string", "format": "binary"}}}},
		"responses":   mergeM(m{"201": okResponse("Staged attachment metadata.", ref("Attachment"))}, stdErrors()),
	}}
	paths[base+"/attachments/{attachmentId}"] = m{"servers": querySrv, "parameters": []m{attIDParam}, "get": m{
		"operationId": "getAttachment", "summary": "Get attachment metadata", "tags": []string{"attachments"},
		"responses": mergeM(m{"200": okResponse("Attachment metadata.", ref("Attachment"))}, stdErrors()),
	}}
	paths[base+"/attachments/{attachmentId}/download"] = m{"servers": querySrv, "parameters": []m{attIDParam}, "get": m{
		"operationId": "downloadAttachment", "summary": "Get a presigned S3 download URL", "tags": []string{"attachments"},
		"responses": mergeM(m{
			"200": okResponse("Presigned download URL.", ref("AttachmentDownload")),
			"403": errorResponse("PERMISSION_DENIED or PROPERTY_REDACTED."),
		}, stdErrors()),
	}}

	// Copy-on-Write Scenarios.
	scnIDParam := m{"name": "scenarioId", "in": "path", "required": true, "schema": m{"type": "string"}}
	paths[base+"/scenarios"] = m{"servers": actionSrv,
		"post": m{
			"operationId": "createScenario", "summary": "Open a Copy-on-Write sandbox scenario", "tags": []string{"scenarios"},
			"requestBody": jsonBody(ref("CreateScenarioRequest")),
			"responses":   mergeM(m{"201": okResponse("Created scenario.", ref("Scenario"))}, stdErrors()),
		},
		"get": m{
			"operationId": "listScenarios", "summary": "List Copy-on-Write scenarios", "tags": []string{"scenarios"},
			"parameters": []m{{"name": "status", "in": "query", "required": false, "schema": ref("ScenarioStatus")}},
			"responses":  mergeM(m{"200": okResponse("Visible scenarios.", ref("ScenarioList"))}, stdErrors()),
		},
	}
	paths[base+"/scenarios/{scenarioId}"] = m{"servers": actionSrv, "parameters": []m{scnIDParam}, "get": m{
		"operationId": "getScenario", "summary": "Get scenario metadata, edits, and recorded actions", "tags": []string{"scenarios"},
		"responses": mergeM(m{"200": okResponse("Scenario detail.", ref("ScenarioDetail"))}, stdErrors()),
	}}
	paths[base+"/scenarios/{scenarioId}/propose"] = m{"servers": actionSrv, "parameters": []m{scnIDParam}, "post": m{
		"operationId": "proposeScenario", "summary": "Submit an OPEN scenario for approval", "tags": []string{"scenarios"},
		"responses": mergeM(m{
			"200": okResponse("Pending approval.", ref("Scenario")),
			"409": errorResponse("SCENARIO_NOT_OPEN."),
		}, stdErrors()),
	}}
	paths[base+"/scenarios/{scenarioId}/commit"] = m{"servers": actionSrv, "parameters": []m{scnIDParam}, "post": m{
		"operationId": "commitScenario", "summary": "Commit a scenario into the base store and replay side effects", "tags": []string{"scenarios"},
		"responses": mergeM(m{
			"200": okResponse("Committed scenario.", ref("ScenarioCommitResult")),
			"202": okResponse("A staged action needs approval: commit.approvalId names the request, and the scenario commits once it is approved.", ref("ScenarioCommitResult")),
			"403": errorResponse("PERMISSION_DENIED."),
			"409": errorResponse("STALE_OBJECT, SCENARIO_VERSION_CHANGED, or SCENARIO_SCHEMA_OUTDATED."),
		}, stdErrors()),
	}}
	paths[base+"/scenarios/{scenarioId}/upgrade"] = m{"servers": actionSrv, "parameters": []m{scnIDParam}, "post": m{
		"operationId": "upgradeScenario", "summary": "Explicitly confirm adapting a scenario to the active ontology version", "tags": []string{"scenarios"},
		"responses": mergeM(m{
			"200": okResponse("Upgraded scenario.", ref("Scenario")),
			"403": errorResponse("AGENT_UPGRADE_FORBIDDEN."),
			"409": errorResponse("SCENARIO_SCHEMA_OUTDATED or SCENARIO_STATE_CONFLICT."),
		}, stdErrors()),
	}}
	paths[base+"/scenarios/{scenarioId}/discard"] = m{"servers": actionSrv, "parameters": []m{scnIDParam}, "post": m{
		"operationId": "discardScenario", "summary": "Discard an uncommitted scenario", "tags": []string{"scenarios"},
		"responses": mergeM(m{
			"200": okResponse("Discarded scenario.", ref("Scenario")),
			"409": errorResponse("SCENARIO_ALREADY_FINAL."),
		}, stdErrors()),
	}}

	// Read-only FunctionTypes.
	for _, fname := range sortedKeys(ont.FunctionTypes) {
		ft := ont.FunctionTypes[fname]
		fnComp := component("Function_" + upperFirst(fname))
		if prev, dup := seen[fnComp+"Params"]; dup {
			return nil, fmt.Errorf("function types %q and %q map to the same component name %q", prev, fname, fnComp)
		}
		seen[fnComp+"Params"] = fname
		props := m{}
		var required []string
		for _, pn := range ft.ParamOrder {
			fp := ft.Parameters[pn]
			s := functionDataSchema(ont, fp.Type, fp.Constraints, fp.ValueType, fp.Fields, fp.FieldOrder)
			if fp.Default != nil {
				s["default"] = fp.Default
			}
			props[pn] = s
			if fp.Required && fp.Default == nil {
				required = append(required, pn)
			}
		}
		pSchema := m{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			pSchema["required"] = required
		}
		schemas[fnComp+"Params"] = pSchema
		schemas[fnComp+"Request"] = m{"type": "object", "required": []string{"parameters"}, "additionalProperties": false, "properties": m{
			"parameters": ref(fnComp + "Params"), "ontologyVersion": m{"type": "integer", "format": "int64"},
		}}
		schemas[fnComp+"Response"] = m{"type": "object", "required": []string{"function", "output", "ontologyVersion"}, "properties": m{
			"function":        m{"type": "string", "const": fname},
			"output":          functionDataSchema(ont, ft.Output.Type, spec.Constraints{}, "", ft.Output.Fields, ft.Output.FieldOrder),
			"ontologyVersion": m{"type": "integer", "format": "int64"},
		}}
		fnBase := base + "/functions/" + url.PathEscape(fname) + "/execute"
		fnOp := m{
			"operationId": "execute" + component(upperFirst(fname)),
			"summary":     "Execute read-only function " + fname,
			"description": strings.TrimSpace(ft.DisplayName + ". " + ft.Description),
			"tags":        []string{"functions"},
			"parameters":  []m{{"name": "X-Onto-Scenario", "in": "header", "required": false, "schema": m{"type": "string"}}},
			"requestBody": jsonBody(ref(fnComp + "Request")),
			"responses": mergeM(m{
				"200": okResponse("Function result.", ref(fnComp+"Response")),
				"403": errorResponse("WEBHOOK_NOT_DECLARED or PERMISSION_DENIED."),
			}, stdErrors()),
		}
		if ft.Status == spec.StatusDeprecated {
			fnOp["deprecated"] = true
			if ft.SunsetAt != "" {
				fnOp["x-sunset-at"] = ft.SunsetAt
			}
		}
		paths[fnBase] = m{"servers": querySrv, "post": fnOp}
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
				if p.Type.Interface != "" {
					s = m{"type": "object", "required": []string{"type", "pk"}, "additionalProperties": false,
						"properties":  m{"type": m{"type": "string"}, "pk": m{"type": "string"}},
						"description": "Object reference implementing @" + p.Type.Interface + ".", "x-interface-type": p.Type.Interface}
				} else {
					s = m{"type": "string", "description": "Primary key of a " + p.Type.ObjectType + ".", "x-object-type": p.Type.ObjectType}
				}
			case spec.KindObjectRefList:
				if p.Type.Interface != "" {
					s = m{"type": "array", "items": m{"type": "object", "required": []string{"type", "pk"}, "additionalProperties": false,
						"properties": m{"type": "string", "pk": m{"type": "string"}}},
						"description": "Object references implementing @" + p.Type.Interface + ".", "x-interface-type": p.Type.Interface}
				} else {
					s = m{"type": "array", "items": m{"type": "string"}, "description": "Primary keys of " + p.Type.ObjectType + " objects.", "x-object-type": p.Type.ObjectType}
				}
			case spec.KindObjectSet:
				target := p.Type.ObjectType
				if p.Type.Interface != "" {
					target = "@" + p.Type.Interface
				}
				s = m{"type": "object", "additionalProperties": true, "description": "Composable ObjectSet AST targeting " + target + ".", "x-object-set-target": target}
			default:
				s = valueSchemaWithFields(ont, p.Type.ToTypeRef(), p.Constraints, p.ValueType, p.Fields, p.FieldOrder)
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
			"parameters": ref(an + "Params"), "ontologyVersion": m{"type": "integer", "format": "int64"}, "returnEdits": m{"type": "boolean"}}}
		schemas[an+"BatchRequest"] = m{"type": "object", "required": []string{"requests"}, "properties": m{
			"requests": m{"type": "array", "minItems": 1, "maxItems": 1000, "items": ref(an + "Request")}}}
		actionErrors := mergeM(stdErrors(), m{
			"403": errorResponse("PERMISSION_DENIED."),
			"409": errorResponse("STALE_OBJECT or IDEMPOTENCY_KEY_REUSED."),
			"422": errorResponse("SUBMISSION_CRITERIA_FAILED or EDIT_VALIDATION_FAILED."),
			"429": errorResponse("RATE_LIMITED (see Retry-After)."),
		})
		actBase := base + "/actions/" + url.PathEscape(name)
		valOp := m{
			"operationId": "validate" + an, "summary": "Validate " + name, "description": desc, "tags": []string{"actions"},
			"requestBody": jsonBody(ref(an + "Request")),
			"responses":   mergeM(m{"200": okResponse("Valid.", ref("ApplyResult"))}, actionErrors),
		}
		applyOp := m{
			"operationId": "apply" + an, "summary": "Run " + name, "description": desc, "tags": []string{"actions"},
			"parameters": []m{
				{"name": "Idempotency-Key", "in": "header", "required": false, "schema": m{"type": "string"}},
				{"name": "X-Onto-Scenario", "in": "header", "required": false, "schema": m{"type": "string"}},
			},
			"requestBody": jsonBody(ref(an + "Request")),
			"responses":   mergeM(m{"200": okResponse("COMMITTED, WRITEBACK_PENDING, or SCENARIO_RECORDED.", ref("ApplyResult"))}, actionErrors),
		}
		batchOp := m{
			"operationId": "applyBatch" + an, "summary": "Run " + name + " for several parameter sets", "tags": []string{"actions"},
			"requestBody": jsonBody(ref(an + "BatchRequest")),
			"responses":   mergeM(m{"200": okResponse("One result or error per item.", ref("BatchResponse"))}, stdErrors()),
		}
		if at.Status == spec.StatusDeprecated {
			for _, op := range []m{valOp, applyOp, batchOp} {
				op["deprecated"] = true
				if at.SunsetAt != "" {
					op["x-sunset-at"] = at.SunsetAt
				}
			}
		}
		paths[actBase+"/validate"] = m{"servers": actionSrv, "post": valOp}
		paths[actBase+"/apply"] = m{"servers": actionSrv, "post": applyOp}
		paths[actBase+"/applyBatch"] = m{"servers": actionSrv, "post": batchOp}
		paths[actBase+"/jobs"] = m{
			"servers": actionSrv,
			"post": m{
				"operationId": "submitActionJob" + an,
				"summary":     "Submit an asynchronous bulk job for " + name,
				"tags":        []string{"actions"},
				"requestBody": jsonBody(ref("SubmitActionJobRequest")),
				"responses":   mergeM(m{"202": okResponse("Bulk action job accepted.", ref("ActionJob"))}, stdErrors()),
			},
		}
	}

	if len(ont.ActionTypes) > 0 {
		jobIDParam := m{"name": "jobId", "in": "path", "required": true, "schema": m{"type": "string"}}
		paths[base+"/actionJobs"] = m{
			"servers": actionSrv,
			"get": m{
				"operationId": "listActionJobs",
				"summary":     "List asynchronous bulk action jobs",
				"tags":        []string{"actions"},
				"parameters": []m{
					{"name": "status", "in": "query", "required": false, "schema": m{"type": "string"}},
					{"name": "limit", "in": "query", "required": false, "schema": m{"type": "integer"}},
				},
				"responses": mergeM(m{"200": okResponse("Bulk action jobs visible to the caller.", ref("ActionJobList"))}, stdErrors()),
			},
		}
		paths[base+"/actionJobs/{jobId}"] = m{
			"servers": actionSrv,
			"get": m{
				"operationId": "getActionJob",
				"summary":     "Get asynchronous bulk action job status and progress",
				"tags":        []string{"actions"},
				"parameters":  []m{jobIDParam},
				"responses":   mergeM(m{"200": okResponse("Bulk action job record.", ref("ActionJob"))}, stdErrors()),
			},
		}
		paths[base+"/actionJobs/{jobId}/errors.csv"] = m{
			"servers": actionSrv,
			"get": m{
				"operationId": "getActionJobErrorsCsv",
				"summary":     "Download row-level errors CSV for an async bulk action job",
				"tags":        []string{"actions"},
				"parameters":  []m{jobIDParam},
				"responses": mergeM(m{
					"200": m{"description": "CSV report of failed items.", "content": m{"text/csv": m{"schema": m{"type": "string"}}}},
				}, stdErrors()),
			},
		}
		paths[base+"/actionJobs/{jobId}/cancel"] = m{
			"servers": actionSrv,
			"post": m{
				"operationId": "cancelActionJob",
				"summary":     "Cancel a queued or running async bulk action job",
				"tags":        []string{"actions"},
				"parameters":  []m{jobIDParam},
				"responses":   mergeM(m{"200": okResponse("Updated bulk action job.", ref("ActionJob"))}, stdErrors()),
			},
		}
	}

	tags := []m{}
	for _, name := range sortedKeys(ont.ObjectTypes) {
		ot := ont.ObjectTypes[name]
		tags = append(tags, m{"name": name, "description": strings.TrimSpace(ot.DisplayName + " objects.")})
	}
	if len(ont.InterfaceTypes) > 0 {
		tags = append(tags, m{"name": "interfaces", "description": "Polymorphic interface queries."})
	}
	tags = append(tags, m{"name": "objectSets", "description": "Composable ObjectSet algebra and 24h-TTL handles."})
	tags = append(tags, m{"name": "attachments", "description": "Two-phase S3 attachments with parent-object ACL gating."})
	tags = append(tags, m{"name": "scenarios", "description": "Copy-on-Write sandbox scenarios."})
	if len(ont.FunctionTypes) > 0 {
		tags = append(tags, m{"name": "functions", "description": "Read-only FunctionTypes."})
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

func functionDataSchema(ont *spec.CompiledOntology, dt spec.FunctionDataType, c spec.Constraints, valueType string,
	fields map[string]*spec.StructField, fieldOrder []string) m {

	switch dt.Kind {
	case spec.FKindObjectRef:
		if dt.Interface != "" {
			return ref("ObjectRef")
		}
		return m{"type": "string", "description": "Primary key of a " + dt.ObjectType + ".", "x-object-type": dt.ObjectType}
	case spec.FKindObjectRefList:
		if dt.Interface != "" {
			return m{"type": "array", "items": ref("ObjectRef")}
		}
		return m{"type": "array", "items": m{"type": "string"}, "description": "Primary keys of " + dt.ObjectType + " objects.", "x-object-type": dt.ObjectType}
	case spec.FKindObjectSet:
		return ref("ObjectSetDef")
	default:
		return valueSchemaWithFields(ont, dt.Value, c, valueType, fields, fieldOrder)
	}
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
