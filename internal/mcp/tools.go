package mcp

import (
	"fmt"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
)

// Tool names.
const (
	ToolDescribe                  = "ontology_describe"
	ToolGet                       = "objects_get"
	ToolObjectProvenance          = "get_object_provenance"
	ToolLinks                     = "objects_links"
	ToolSearch                    = "objects_search"
	ToolAggregate                 = "objects_aggregate"
	ToolContext                   = "objects_context"
	ToolMultiHybridSearch         = "multi_hybrid_search"
	ToolObjectSetCreate           = "object_sets_create"
	ToolObjectSetSearch           = "object_sets_search"
	ToolObjectSetAggregate        = "object_sets_aggregate"
	ToolInterfaceSearch           = "interfaces_search"
	ToolInterfaceAggregate        = "interfaces_aggregate"
	ToolTextSearch                = "objects_text_search"
	ToolSemanticSearch            = "objects_semantic_search"
	ToolHybridSearch              = "objects_hybrid_search"
	ToolScenarioCreate            = "scenario_create"
	ToolScenarioList              = "scenario_list"
	ToolScenarioApplyAction       = "scenario_apply_action"
	ToolScenarioDiff              = "scenario_diff"
	ToolScenarioPropose           = "scenario_propose"
	ToolScenarioUpgrade           = "scenario_upgrade"
	ToolScenarioDiscard           = "scenario_discard"
	ToolScenarioCompose           = "scenario_compose"
	ToolScenarioSweep             = "scenario_sweep"
	ToolScenarioSweepMaterialize  = "scenario_sweep_materialize"
	ToolTimeSeriesFormula         = "timeseries_formula"
	ToolTimeSeriesRollup          = "timeseries_rollup"
	ToolBatchTimeSeriesPoints     = "batch_timeseries_points"
	ToolSuggestObjects            = "suggest_objects"
	ToolTimeSeriesCorrelate       = "timeseries_correlate"
	ToolTimeSeriesEventsOverlay   = "timeseries_events_overlay"
	ToolProcessFlowAnalyze        = "process_flow_analyze"
	ToolGraphAnalytics            = "graph_analytics"
	ToolGraphMotifs               = "graph_motifs"
	ToolEntityDuplicatesScan      = "entity_duplicates_scan"
	ToolEntityDuplicateCandidates = "entity_duplicate_candidates"
	ToolEntityDuplicateDismiss    = "entity_duplicate_dismiss"
	ToolEntityMergePreview        = "entity_merge_preview"
	ToolMediaReferenceMeta        = "media_reference_meta"
	ToolWorkshopSavedViewsList    = "workshop_saved_views_list"
	ToolScheduledActionsList      = "scheduled_actions_list"
	ToolScheduledActionsCancel    = "scheduled_actions_cancel"
	ToolValidate                  = "action_validate"
	actionPrefix                  = "action_"
	functionPrefix                = "function_"
)

func readOnly(title string) map[string]any {
	return map[string]any{"title": title, "readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}
}

func typeEnum(ont *spec.CompiledOntology) []string {
	out := make([]string, 0, len(ont.ObjectTypes))
	for name := range ont.ObjectTypes {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// whereSchema describes the filter DSL; nested conditions are left open (JSON Schema recursion
// support varies across clients), the backend validates them.
func whereSchema() map[string]any {
	cmp := map[string]any{"type": "object", "properties": map[string]any{"field": map[string]any{"type": "string"}, "value": map[string]any{}},
		"required": []string{"field"}}
	geoPt := map[string]any{"type": "object", "properties": map[string]any{
		"lat": map[string]any{"type": "number"}, "lon": map[string]any{"type": "number"}},
		"required": []string{"lat", "lon"}}
	geoShapeCmp := map[string]any{"type": "object", "properties": map[string]any{
		"field": map[string]any{"type": "string"},
		"shape": map[string]any{"type": "object", "description": "GeoJSON geometry (Point, LineString, Polygon, MultiPolygon) in WGS84"}},
		"required": []string{"field", "shape"}}
	return map[string]any{
		"type": "object",
		"description": "Filter. Exactly one operator per condition: and/or (arrays of conditions), not (condition), " +
			"eq/gt/gte/lt/lte/contains/startsWith ({field, value}), in ({field, values}), isNull ({field}), " +
			"withinDistance ({field, center: {lat, lon}, distanceMeters}), " +
			"withinBoundingBox ({field, topLeft: {lat, lon}, bottomRight: {lat, lon}}), " +
			"withinPolygon/intersects/geoContains ({field, shape} GeoJSON geometry; contains with {field, shape} is also normalized to geoContains), " +
			"elemMatch ({field, where: <condition>} matching at least one element of an array<struct> property), " +
			"link ({path: <link name>, where: <condition>}, at most 3 levels). " +
			"field accepts dotted paths (up to depth 3) on typed struct properties.",
		"properties": map[string]any{
			"and": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			"or":  map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			"not": map[string]any{"type": "object"},
			"eq":  cmp, "gt": cmp, "gte": cmp, "lt": cmp, "lte": cmp, "contains": cmp, "startsWith": cmp,
			"in": map[string]any{"type": "object", "properties": map[string]any{"field": map[string]any{"type": "string"},
				"values": map[string]any{"type": "array"}}, "required": []string{"field", "values"}},
			"isNull": map[string]any{"type": "object", "properties": map[string]any{"field": map[string]any{"type": "string"}}, "required": []string{"field"}},
			"withinDistance": map[string]any{"type": "object", "properties": map[string]any{
				"field": map[string]any{"type": "string"}, "center": geoPt,
				"distanceMeters": map[string]any{"type": "number", "minimum": 0}},
				"required": []string{"field", "center", "distanceMeters"}},
			"withinBoundingBox": map[string]any{"type": "object", "properties": map[string]any{
				"field": map[string]any{"type": "string"}, "topLeft": geoPt, "bottomRight": geoPt},
				"required": []string{"field", "topLeft", "bottomRight"}},
			"withinPolygon": geoShapeCmp,
			"intersects":    geoShapeCmp,
			"geoContains":   geoShapeCmp,
			"elemMatch": map[string]any{"type": "object", "properties": map[string]any{
				"field": map[string]any{"type": "string"},
				"where": map[string]any{"type": "object"}}, "required": []string{"field", "where"}},
			"link": map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"},
				"where": map[string]any{"type": "object"}}, "required": []string{"path"}},
		},
	}
}

func schema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func objectSetSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"description": "Composable ObjectSet AST. Exactly one operator: base ({objectType} or {interfaceType}), " +
			"ref ({objectSetId}), filter ({from, where}), searchAround ({from, link}), " +
			"spatialSearchAround ({source, sourceField, targetType, targetField, predicate, distanceMeters?}), " +
			"narrowTo ({from, objectType} or {from, interfaceType}), " +
			"union ([set, ...]), intersect ([set, ...]), or subtract ({left, right}).",
		"properties": map[string]any{
			"base": map[string]any{"type": "object", "properties": map[string]any{
				"objectType":    map[string]any{"type": "string"},
				"interfaceType": map[string]any{"type": "string"},
			}},
			"ref": map[string]any{"type": "object", "properties": map[string]any{
				"objectSetId": map[string]any{"type": "string"},
			}, "required": []string{"objectSetId"}},
			"filter": map[string]any{"type": "object", "properties": map[string]any{
				"from":  map[string]any{"type": "object"},
				"where": whereSchema(),
			}, "required": []string{"from"}},
			"searchAround": map[string]any{"type": "object", "properties": map[string]any{
				"from": map[string]any{"type": "object"},
				"link": map[string]any{"type": "string"},
			}, "required": []string{"from", "link"}},
			"spatialSearchAround": map[string]any{"type": "object", "properties": map[string]any{
				"source":         map[string]any{"type": "object"},
				"sourceField":    map[string]any{"type": "string"},
				"targetType":     map[string]any{"type": "string"},
				"targetField":    map[string]any{"type": "string"},
				"predicate":      map[string]any{"type": "string", "enum": []string{"intersects", "within", "contains", "withinDistance"}},
				"distanceMeters": map[string]any{"type": "number", "minimum": 0, "maximum": 500000},
			}, "required": []string{"source", "sourceField", "targetType", "targetField", "predicate"}},
			"narrowTo": map[string]any{"type": "object", "properties": map[string]any{
				"from":          map[string]any{"type": "object"},
				"objectType":    map[string]any{"type": "string"},
				"interfaceType": map[string]any{"type": "string"},
			}, "required": []string{"from"}},
			"union":     map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			"intersect": map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
			"subtract": map[string]any{"type": "object", "properties": map[string]any{
				"left":  map[string]any{"type": "object"},
				"right": map[string]any{"type": "object"},
			}, "required": []string{"left", "right"}},
		},
	}
}

func metricArraySchema() map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
		"op":         map[string]any{"type": "string", "enum": []string{"count", "countDistinct", "sum", "avg", "min", "max", "percentile", "p50", "p90", "p95", "p99"}},
		"field":      map[string]any{"type": "string"},
		"name":       map[string]any{"type": "string"},
		"percentile": map[string]any{"type": "number", "minimum": 0.001, "maximum": 0.999, "description": "Quantile in (0, 1) when op is percentile"}},
		"required": []string{"op"}}}
}

func groupByBucketsSchema() map[string]any {
	return map[string]any{
		"type":        "array",
		"description": "Bucketed grouping dimensions supporting exact, dateHistogram (with IANA timeZone), numeric range, geohash (precision 1..8) spatial grid, and arrayUnnest element explosion buckets.",
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"field":     map[string]any{"type": "string"},
				"kind":      map[string]any{"type": "string", "enum": []string{"exact", "dateHistogram", "range", "geohash", "arrayUnnest"}},
				"name":      map[string]any{"type": "string"},
				"interval":  map[string]any{"type": "string", "enum": []string{"hour", "day", "week", "month", "quarter", "year"}},
				"timeZone":  map[string]any{"type": "string", "description": "IANA timezone for dateHistogram (default UTC)"},
				"precision": map[string]any{"type": "integer", "minimum": 1, "maximum": 8, "description": "Geohash grid precision 1..8 when kind is geohash"},
				"ranges": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"label": map[string]any{"type": "string"},
							"from":  map[string]any{"type": "number"},
							"to":    map[string]any{"type": "number"},
						},
					},
				},
			},
			"required": []string{"field"},
		},
	}
}

func asOfSchema() map[string]any {
	return map[string]any{
		"type":        "string",
		"description": "Optional RFC 3339 historical point-in-time timestamp for temporal queries.",
	}
}

func orderByArraySchema() map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
		"field": map[string]any{"type": "string"}, "direction": map[string]any{"type": "string", "enum": []string{"asc", "desc"}}},
		"required": []string{"field"}}}
}

func readTools(ont *spec.CompiledOntology) []Tool {
	types := typeEnum(ont)
	objType := map[string]any{"type": "string", "enum": types, "description": "Object type apiName"}
	return []Tool{
		{Name: ToolDescribe, Title: "Describe the ontology",
			Description: "List object types with their properties and links, interfaces, and the actions you may run. Call this first to learn names.",
			InputSchema: schema(map[string]any{"objectType": map[string]any{"type": "string", "enum": types,
				"description": "Limit the description to one object type"}}),
			Annotations: readOnly("Describe the ontology")},
		{Name: ToolGet, Title: "Get an object",
			Description: "Read one object by primary key, optionally at a historical RFC 3339 asOf timestamp. Properties above your clearance are null and listed in __redacted.",
			InputSchema: schema(map[string]any{"objectType": objType, "pk": map[string]any{"type": "string"}, "asOf": asOfSchema()}, "objectType", "pk"),
			Annotations: readOnly("Get an object")},
		{Name: ToolObjectProvenance, Title: "Get cell-level property provenance",
			Description: "Return cell-level write lineage (sourceKind, sourceId, updatedAt, actorId, actionRid, syncJobId) for every property visible to the caller, omitting redacted, cell-masked, Cipher, and vector properties.",
			InputSchema: schema(map[string]any{"objectType": objType, "pk": map[string]any{"type": "string"}}, "objectType", "pk"),
			Annotations: readOnly("Get cell-level property provenance")},
		{Name: ToolMultiHybridSearch, Title: "Polymorphic multi-type hybrid search",
			Description: "Run global BM25/vector/hybrid RRF search across multiple objectTypes or all concrete implementations of an interfaceType, returning _objectType facets and redaction-safe <mark> highlights.",
			InputSchema: schema(map[string]any{
				"query":         map[string]any{"type": "string"},
				"objectTypes":   map[string]any{"type": "array", "items": objType},
				"interfaceType": map[string]any{"type": "string", "description": "Optional InterfaceType apiName to search across all implementing objectTypes"},
				"mode":          map[string]any{"type": "string", "enum": []string{"hybrid", "text", "semantic"}, "default": "hybrid"},
				"highlight":     map[string]any{"type": "boolean", "default": true},
				"k":             map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
				"pageSize":      map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 20},
				"pageToken":     map[string]any{"type": "string"},
				"textWeight":    map[string]any{"type": "number", "minimum": 0},
				"vectorWeight":  map[string]any{"type": "number", "minimum": 0},
			}, "query"),
			Annotations: readOnly("Polymorphic multi-type hybrid search")},
		{Name: ToolLinks, Title: "Follow a link",
			Description: "List the objects linked to an object through a link name (see ontology_describe), optionally at a historical asOf timestamp.",
			InputSchema: schema(map[string]any{"objectType": objType, "pk": map[string]any{"type": "string"},
				"link": map[string]any{"type": "string"}, "pageSize": map[string]any{"type": "integer", "minimum": 1, "maximum": 1000}, "asOf": asOfSchema()},
				"objectType", "pk", "link"),
			Annotations: readOnly("Follow a link")},
		{Name: ToolSearch, Title: "Search objects",
			Description: "Find objects of one type with a filter, sort, optional temporal asOf timestamp, and pagination. Pass nextPageToken back as pageToken for more.",
			InputSchema: schema(map[string]any{"objectType": objType, "where": whereSchema(),
				"orderBy":   orderByArraySchema(),
				"pageSize":  map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 20},
				"pageToken": map[string]any{"type": "string"},
				"asOf":      asOfSchema()}, "objectType"),
			Annotations: readOnly("Search objects")},
		{Name: ToolAggregate, Title: "Aggregate objects",
			Description: "Count, countDistinct, sum, avg, min, max, or percentile (p50/p90/p95/p99) over objects of one type, optionally grouped by properties or dateHistogram/range buckets.",
			InputSchema: schema(map[string]any{"objectType": objType, "where": whereSchema(),
				"groupBy":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"groupByBuckets": groupByBucketsSchema(),
				"metrics":        metricArraySchema(),
				"limit":          map[string]any{"type": "integer", "minimum": 1, "maximum": 1000},
				"asOf":           asOfSchema()},
				"objectType"),
			Annotations: readOnly("Aggregate objects")},
		{Name: ToolContext, Title: "Assemble a token-budgeted subgraph context",
			Description: "Deterministically expand a permission-filtered BFS subgraph around 1..32 anchor objects within maxTokens, returning properties, relationships, attachment excerpts, recent virtual [Log] entries, and exact RID citations.",
			InputSchema: schema(map[string]any{
				"seeds": map[string]any{
					"type": "array", "minItems": 1, "maxItems": 32,
					"items": schema(map[string]any{
						"type": objType,
						"pk":   map[string]any{"type": "string"},
					}, "type", "pk"),
					"description": "Anchor object references ({type, pk}) to expand from",
				},
				"maxHops":            map[string]any{"type": "integer", "minimum": 0, "maximum": 3, "default": 1},
				"maxTokens":          map[string]any{"type": "integer", "minimum": 32, "maximum": 32768, "default": 4000},
				"maxObjects":         map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 50},
				"includeLogs":        map[string]any{"type": "boolean", "default": true},
				"includeAttachments": map[string]any{"type": "boolean", "default": true},
			}, "seeds"),
			Annotations: readOnly("Assemble subgraph context")},
		{Name: ToolObjectSetCreate, Title: "Register an ObjectSet handle",
			Description: "Save a composable ObjectSet AST (base, filter, searchAround, narrowTo, union, intersect, subtract) as a 24h-TTL handle reusable via {ref: {objectSetId}}.",
			InputSchema: schema(map[string]any{"objectSet": objectSetSchema()}, "objectSet"),
			Annotations: readOnly("Register an ObjectSet handle")},
		{Name: ToolObjectSetSearch, Title: "Search an ObjectSet",
			Description: "Evaluate a composable ObjectSet AST (including multi-hop searchAround and set algebra) with sorting, optional asOf timestamp, and pagination.",
			InputSchema: schema(map[string]any{"objectSet": objectSetSchema(),
				"orderBy":   orderByArraySchema(),
				"pageSize":  map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 20},
				"pageToken": map[string]any{"type": "string"},
				"asOf":      asOfSchema()}, "objectSet"),
			Annotations: readOnly("Search an ObjectSet")},
		{Name: ToolObjectSetAggregate, Title: "Aggregate an ObjectSet",
			Description: "Count, countDistinct, sum, avg, min, max, or percentile over a composable ObjectSet AST, optionally grouped by properties or dateHistogram/range buckets.",
			InputSchema: schema(map[string]any{"objectSet": objectSetSchema(),
				"groupBy":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"groupByBuckets": groupByBucketsSchema(),
				"metrics":        metricArraySchema(),
				"limit":          map[string]any{"type": "integer", "minimum": 1, "maximum": 1000},
				"asOf":           asOfSchema()}, "objectSet"),
			Annotations: readOnly("Aggregate an ObjectSet")},
		{Name: ToolTimeSeriesFormula, Title: "Evaluate a timeseries formula pipeline",
			Description: "Run a deterministic multi-step timeseries formula pipeline (rollingMean, rollingStd, derivative, cumsum, shift, binaryOp, zscoreAnomaly, detectWindows, convertUnit, forecast) over authorized timeseries properties.",
			InputSchema: schema(map[string]any{
				"series": map[string]any{
					"type": "array", "minItems": 1,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"alias":      map[string]any{"type": "string"},
							"objectType": objType,
							"pk":         map[string]any{"type": "string"},
							"property":   map[string]any{"type": "string"},
							"interval":   map[string]any{"type": "string"},
							"agg":        map[string]any{"type": "string"},
						},
						"required": []string{"alias", "objectType", "pk", "property"},
					},
				},
				"steps": map[string]any{
					"type": "array", "minItems": 1,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"output":         map[string]any{"type": "string"},
							"op":             map[string]any{"type": "string"},
							"input":          map[string]any{"type": "string"},
							"left":           map[string]any{"type": "string"},
							"right":          map[string]any{"type": "string"},
							"binaryOp":       map[string]any{"type": "string"},
							"window":         map[string]any{"type": "integer"},
							"shift":          map[string]any{"type": "string"},
							"sigma":          map[string]any{"type": "number"},
							"thresholdOp":    map[string]any{"type": "string", "enum": []string{"gt", "gte", "lt", "lte"}},
							"thresholdValue": map[string]any{"type": "number"},
							"minDuration":    map[string]any{"type": "string"},
							"maxGap":         map[string]any{"type": "string"},
							"fromUnit":       map[string]any{"type": "string", "description": "Source physical unit when op is convertUnit"},
							"toUnit":         map[string]any{"type": "string", "description": "Target physical unit when op is convertUnit"},
							"method":         map[string]any{"type": "string", "enum": []string{"linear", "holt_winters"}, "description": "Forecast method when op is forecast"},
							"forecastMethod": map[string]any{"type": "string", "enum": []string{"linear", "holt_winters"}},
							"horizonSteps":   map[string]any{"type": "integer", "minimum": 1, "maximum": 365},
							"periodSteps":    map[string]any{"type": "integer", "minimum": 0, "maximum": 365},
							"damping":        map[string]any{"type": "number", "exclusiveMinimum": 0, "maximum": 1},
							"alpha":          map[string]any{"type": "number", "exclusiveMinimum": 0, "exclusiveMaximum": 1},
							"beta":           map[string]any{"type": "number", "exclusiveMinimum": 0, "exclusiveMaximum": 1},
							"gamma":          map[string]any{"type": "number", "exclusiveMinimum": 0, "exclusiveMaximum": 1},
						},
						"required": []string{"output", "op"},
					},
				},
				"from":  map[string]any{"type": "string"},
				"to":    map[string]any{"type": "string"},
				"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 5000},
			}, "series", "steps"),
			Annotations: readOnly("Evaluate timeseries formula")},
		{Name: ToolBatchTimeSeriesPoints, Title: "Batch fetch object timeseries points",
			Description: "Retrieve timeseries telemetry points for up to 100 authorized (objectType, pk, property) items in one vectorized call (supports hosted Iceberg datasets, SQL connectors, HTTP/Functions, and declarative derived formulas).",
			InputSchema: schema(map[string]any{
				"items": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"objectType": map[string]any{"type": "string"},
							"pk":         map[string]any{"type": "string"},
							"property":   map[string]any{"type": "string"},
							"from":       map[string]any{"type": "string"},
							"to":         map[string]any{"type": "string"},
							"interval":   map[string]any{"type": "string"},
							"agg":        map[string]any{"type": "string"},
							"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": 5000},
						},
						"required": []string{"objectType", "pk", "property"},
					},
				},
				"from":     map[string]any{"type": "string"},
				"to":       map[string]any{"type": "string"},
				"interval": map[string]any{"type": "string"},
				"agg":      map[string]any{"type": "string"},
				"limit":    map[string]any{"type": "integer", "minimum": 1, "maximum": 5000},
			}, "items"),
			Annotations: readOnly("Batch fetch timeseries points")},
		{Name: ToolSuggestObjects, Title: "Autocomplete suggest ontology objects",
			Description: "Security-trimmed prefix and fuzzy autocomplete across one or more authorized ObjectTypes or an InterfaceType (never leaks redacted or unpermitted fields).",
			InputSchema: schema(map[string]any{
				"prefix":        map[string]any{"type": "string", "description": "Non-empty search prefix"},
				"objectType":    map[string]any{"type": "string", "description": "Optional single ObjectType to scope suggestions"},
				"objectTypes":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"interfaceType": map[string]any{"type": "string"},
				"where":         map[string]any{"type": "object"},
				"fuzzy":         map[string]any{"type": "boolean"},
				"limit":         map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
			}, "prefix"),
			Annotations: readOnly("Suggest matching objects")},
		{Name: ToolTimeSeriesRollup, Title: "Roll up fleet timeseries over an ObjectSet",
			Description: "Compute zero-persistence federated fleet timeseries percentiles (mean, min, max, p50, p95, count) and optional groupBy cohort comparisons across an authorized ObjectSet (<= 200 visible objects).",
			InputSchema: schema(map[string]any{
				"objectSet":    objectSetSchema(),
				"property":     map[string]any{"type": "string", "description": "Target timeseries property apiName"},
				"from":         map[string]any{"type": "string", "description": "RFC3339 inclusive start timestamp"},
				"to":           map[string]any{"type": "string", "description": "RFC3339 exclusive end timestamp"},
				"interval":     map[string]any{"type": "string", "description": "Bucket interval between 1m and 1d (e.g. 5m, 15m, 1h, 1d)"},
				"perObjectAgg": map[string]any{"type": "string", "enum": []string{"avg", "min", "max", "sum", "last"}},
				"fleetMetrics": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"mean", "min", "max", "p50", "p95", "count"}}},
				"groupBy":      map[string]any{"type": "string", "description": "Optional scalar property apiName for cohort comparison"},
				"limit":        map[string]any{"type": "integer", "minimum": 1, "maximum": 5000},
			}, "objectSet", "property", "interval"),
			Annotations: readOnly("Roll up fleet timeseries")},
		{Name: ToolTimeSeriesCorrelate, Title: "Compute cross-series lead/lag correlation",
			Description: "Compute Pearson and Spearman cross-correlation curves over [-maxLagSteps, +maxLagSteps] (<= 120) between two authorized timeseries properties (same or cross-object).",
			InputSchema: schema(map[string]any{
				"left": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"alias":      map[string]any{"type": "string"},
						"objectType": objType,
						"pk":         map[string]any{"type": "string"},
						"property":   map[string]any{"type": "string"},
					},
					"required": []string{"objectType", "pk", "property"},
				},
				"right": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"alias":      map[string]any{"type": "string"},
						"objectType": objType,
						"pk":         map[string]any{"type": "string"},
						"property":   map[string]any{"type": "string"},
					},
					"required": []string{"objectType", "pk", "property"},
				},
				"from":        map[string]any{"type": "string"},
				"to":          map[string]any{"type": "string"},
				"interval":    map[string]any{"type": "string"},
				"agg":         map[string]any{"type": "string"},
				"maxLagSteps": map[string]any{"type": "integer", "minimum": 0, "maximum": 120},
				"limit":       map[string]any{"type": "integer", "minimum": 1, "maximum": 5000},
			}, "left", "right"),
			Annotations: readOnly("Correlate two timeseries")},
		{Name: ToolTimeSeriesEventsOverlay, Title: "Overlay ontology state transitions and actions on a time window",
			Description: "Fetch security-trimmed state transitions, property changes, and authorized [ActionLog] executions for an object in a time window.",
			InputSchema: schema(map[string]any{
				"objectType":     objType,
				"pk":             map[string]any{"type": "string"},
				"from":           map[string]any{"type": "string"},
				"to":             map[string]any{"type": "string"},
				"properties":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"includeActions": map[string]any{"type": "boolean"},
				"limit":          map[string]any{"type": "integer", "minimum": 1, "maximum": 500},
				"scenarioId":     map[string]any{"type": "string"},
			}, "objectType", "pk"),
			Annotations: readOnly("Overlay ontology events on timeseries")},
		{Name: ToolProcessFlowAnalyze, Title: "Analyze state-machine and interlinked multi-object process flow",
			Description: "Run SQL-pushed process mining over single or interlinked multi-object stages (up to 6 linked stages) to compute funnel conversion, cross-object wait bottlenecks, WIP, dwell percentiles, SLA breaches, rework loops, and root-cause Lift Ratio attributions.",
			InputSchema: schema(map[string]any{
				"objectType":    objType,
				"objectSet":     objectSetSchema(),
				"where":         whereSchema(),
				"stateProperty": map[string]any{"type": "string", "description": "Optional stored enum state property (defaults to objectType's stateMachine.property)"},
				"stages": map[string]any{
					"type": "array", "maxItems": 6,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"objectType":     objType,
							"stateProperty":  map[string]any{"type": "string"},
							"linkFromPrev":   map[string]any{"type": "string"},
							"terminalStates": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						},
						"required": []string{"objectType"},
					},
				},
				"rootCauseDimensions": map[string]any{"type": "array", "maxItems": 10, "items": map[string]any{"type": "string"}},
				"from":                map[string]any{"type": "string", "description": "Inclusive RFC3339 start timestamp (defaults to 90 days ago)"},
				"to":                  map[string]any{"type": "string", "description": "Inclusive RFC3339 end timestamp (defaults to now)"},
				"slaThresholdSeconds": map[string]any{"type": "number", "minimum": 0, "description": "Optional per-state dwell SLA threshold in seconds"},
				"topVariants":         map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "default": 10},
				"scenarioId":          map[string]any{"type": "string", "description": "Optional Copy-on-Write Scenario ID to overlay simulated state transitions"},
			}),
			Annotations: readOnly("Analyze process flow")},
		{Name: ToolGraphAnalytics, Title: "Run subgraph topology algorithms (PageRank, degree, betweenness, components)",
			Description: "Extract a security-trimmed subgraph (<= 10,000 nodes / 50,000 edges) around seed objects or an ObjectSet and compute PageRank, degree, Brandes betweenness centrality, weakly connected components, and CoW Scenario split deltas.",
			InputSchema: schema(map[string]any{
				"seeds": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"objectType": objType,
							"pk":         map[string]any{"type": "string"},
						},
						"required": []string{"objectType", "pk"},
					},
				},
				"objectSet":       objectSetSchema(),
				"linkTypes":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"maxHops":         map[string]any{"type": "integer", "minimum": 1, "maximum": 5},
				"algorithms":      map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"pagerank", "degree", "betweenness", "components"}}},
				"directed":        map[string]any{"type": "boolean"},
				"dampingFactor":   map[string]any{"type": "number"},
				"compareBaseline": map[string]any{"type": "boolean"},
				"includeEdges":    map[string]any{"type": "boolean"},
				"scenarioId":      map[string]any{"type": "string"},
			}),
			Annotations: readOnly("Analyze graph topology")},
		{Name: ToolGraphMotifs, Title: "Match typed multi-hop graph path motifs",
			Description: "Find all security-trimmed multi-hop instance paths matching an ordered typed motif pattern (1..5 hops) with optional nodeWhere/edgeWhere constraints.",
			InputSchema: schema(map[string]any{
				"seeds": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"objectType": objType,
							"pk":         map[string]any{"type": "string"},
						},
						"required": []string{"objectType", "pk"},
					},
				},
				"objectSet":   objectSetSchema(),
				"startWhere":  whereSchema(),
				"allowCycles": map[string]any{"type": "boolean"},
				"limit":       map[string]any{"type": "integer", "minimum": 1, "maximum": 1000},
				"scenarioId":  map[string]any{"type": "string"},
				"hops": map[string]any{
					"type": "array", "minItems": 1, "maxItems": 5,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"fromType":  objType,
							"link":      map[string]any{"type": "string"},
							"direction": map[string]any{"type": "string", "enum": []string{"OUTBOUND", "INBOUND", "ANY"}},
							"toType":    objType,
							"nodeWhere": whereSchema(),
							"edgeWhere": whereSchema(),
						},
						"required": []string{"fromType", "link", "toType"},
					},
				},
			}, "hops"),
			Annotations: readOnly("Match graph motifs")},
		{Name: ToolMediaReferenceMeta, Title: "Inspect a governed mediaReference property",
			Description: "Read governed Media Set document metadata and authorized text chunks referenced by an object's mediaReference property under dual object + mediaSet authorization.",
			InputSchema: schema(map[string]any{
				"objectType": objType,
				"pk":         map[string]any{"type": "string"},
				"property":   map[string]any{"type": "string", "description": "mediaReference property apiName"},
			}, "objectType", "pk", "property"),
			Annotations: readOnly("Inspect mediaReference metadata")},
		{Name: ToolWorkshopSavedViewsList, Title: "List Workshop saved filter views",
			Description: "List zero-cache Workshop saved views visible to the caller, optionally filtered by appName and pageId.",
			InputSchema: schema(map[string]any{
				"appName": map[string]any{"type": "string"},
				"pageId":  map[string]any{"type": "string"},
			}),
			Annotations: readOnly("List Workshop saved views")},
		{Name: ToolScheduledActionsList, Title: "List scheduled actions",
			Description: "List deferred/cancellable actions visible to the caller, optionally filtered by status.",
			InputSchema: schema(map[string]any{
				"status": map[string]any{"type": "string", "enum": []string{"PENDING_APPROVAL", "SCHEDULED", "EXECUTING", "COMMITTED", "CANCELLED", "FAILED_CONFLICT", "FAILED"}},
				"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 200},
			}),
			Annotations: readOnly("List scheduled actions")},
		{Name: ToolScheduledActionsCancel, Title: "Cancel a scheduled action",
			Description: "Cancel a pending scheduled action before execution. A human must confirm cancellation via MCP elicitation first.",
			InputSchema: schema(map[string]any{
				"id":     map[string]any{"type": "string", "description": "Scheduled action ID"},
				"reason": map[string]any{"type": "string", "description": "Cancellation rationale"},
			}, "id"),
			Annotations: map[string]any{"title": "Cancel scheduled action", "readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": false}},
		{Name: ToolEntityDuplicatesScan, Title: "Run scalable SQL-blocked duplicate scan",
			Description: "Trigger PostgreSQL blockingKeys (EXACT, NORMALIZED_PREFIX, pg_trgm TRIGRAM) incremental duplicate discovery on main and update the candidate triage ledger with pair_fingerprint suppression/reactivation.",
			InputSchema: schema(map[string]any{
				"objectType": objType,
				"maxObjects": map[string]any{"type": "integer", "minimum": 1, "maximum": 250000, "default": 100000},
				"minScore":   map[string]any{"type": "number", "exclusiveMinimum": 0, "maximum": 1},
			}, "objectType"),
			Annotations: map[string]any{"title": "Scan entity duplicates", "readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}},
		{Name: ToolEntityDuplicateCandidates, Title: "List duplicate candidate triage queue",
			Description: "List security-trimmed duplicate candidate pairs with dual-side live OpenFGA, RestrictedView, Markings, and property-redaction enforcement.",
			InputSchema: schema(map[string]any{
				"objectType": objType,
				"status":     map[string]any{"type": "string", "enum": []string{"PENDING_REVIEW", "DISMISSED", "MERGED", "ALL"}, "default": "PENDING_REVIEW"},
				"minScore":   map[string]any{"type": "number", "minimum": 0, "maximum": 1},
				"limit":      map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 50},
				"offset":     map[string]any{"type": "integer", "minimum": 0, "default": 0},
			}, "objectType"),
			Annotations: readOnly("List duplicate candidates")},
		{Name: ToolEntityDuplicateDismiss, Title: "Dismiss a duplicate candidate pair",
			Description: "Mark a caller-visible duplicate candidate pair DISMISSED and lock its SHA-256 pair_fingerprint until matched fields change.",
			InputSchema: schema(map[string]any{
				"objectType": objType,
				"leftPk":     map[string]any{"type": "string"},
				"rightPk":    map[string]any{"type": "string"},
				"reason":     map[string]any{"type": "string"},
			}, "objectType", "leftPk", "rightPk"),
			Annotations: map[string]any{"title": "Dismiss duplicate candidate", "readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}},
		{Name: ToolEntityMergePreview, Title: "Preview entity merge survivorship",
			Description: "Run a zero-write Dry-Run merge preview applying declarative entityResolution.survivorship rules without decrypting Cipher columns or exposing redacted properties.",
			InputSchema: schema(map[string]any{
				"objectType":       objType,
				"targetPk":         map[string]any{"type": "string"},
				"sourcePks":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": 20},
				"fieldResolutions": map[string]any{"type": "object", "additionalProperties": true},
				"fieldWinners":     map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
			}, "objectType", "targetPk", "sourcePks"),
			Annotations: readOnly("Preview entity merge survivorship")},
	}
}

// textSearchTypes returns object types with full-text search enabled (search.enabled && non-empty textFields).
func textSearchTypes(ont *spec.CompiledOntology) []string {
	var out []string
	for name, ot := range ont.ObjectTypes {
		if ot.Search != nil && ot.Search.Enabled && len(ot.Search.TextFields) > 0 {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// semanticSearchTypes returns the object types a vector (k-NN) query can target: search enabled
// and at least one vector(N)+derivedFrom property.
func semanticSearchTypes(ont *spec.CompiledOntology) []string {
	var out []string
	for name := range ont.ObjectTypes {
		ot := ont.ObjectTypes[name]
		if ot.Search != nil && ot.Search.Enabled && len(search.VectorProperties(ot)) > 0 {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// hybridSearchTypes returns object types supporting both full-text and vector search (RRF fusion).
func hybridSearchTypes(ont *spec.CompiledOntology) []string {
	var out []string
	for name, ot := range ont.ObjectTypes {
		if ot.Search != nil && ot.Search.Enabled && len(ot.Search.TextFields) > 0 && len(search.VectorProperties(ot)) > 0 {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func interfaceEnum(ont *spec.CompiledOntology) []string {
	var out []string
	for name := range ont.InterfaceTypes {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func interfaceSearchTool(ifaces []string) Tool {
	ifaceType := map[string]any{"type": "string", "enum": ifaces, "description": "Interface type apiName"}
	return Tool{Name: ToolInterfaceSearch, Title: "Search by interface",
		Description: "Find objects of any concrete type implementing an interface, filtered and sorted on the interface's shared properties, optionally spanning federated same-organization ontologies.",
		InputSchema: schema(map[string]any{"interfaceType": ifaceType, "where": whereSchema(),
			"orderBy":          orderByArraySchema(),
			"pageSize":         map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 20},
			"pageToken":        map[string]any{"type": "string"},
			"asOf":             asOfSchema(),
			"includeFederated": map[string]any{"type": "boolean", "description": "When true, include authorized implementing ObjectTypes across federated ontologies in the same organization."}}, "interfaceType"),
		Annotations: readOnly("Search by interface")}
}

func interfaceAggregateTool(ifaces []string) Tool {
	ifaceType := map[string]any{"type": "string", "enum": ifaces, "description": "Interface type apiName"}
	return Tool{Name: ToolInterfaceAggregate, Title: "Aggregate by interface",
		Description: "Count, countDistinct, sum, avg, min, max, or percentile across every concrete type implementing an interface, optionally grouped by interface properties or buckets and spanning federated ontologies.",
		InputSchema: schema(map[string]any{"interfaceType": ifaceType, "where": whereSchema(),
			"groupBy":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"groupByBuckets":   groupByBucketsSchema(),
			"metrics":          metricArraySchema(),
			"limit":            map[string]any{"type": "integer", "minimum": 1, "maximum": 1000},
			"asOf":             asOfSchema(),
			"includeFederated": map[string]any{"type": "boolean", "description": "When true, aggregate across authorized implementing ObjectTypes in federated ontologies within the same organization."}}, "interfaceType"),
		Annotations: readOnly("Aggregate by interface")}
}

func textSearchTool(types []string) Tool {
	objType := map[string]any{"type": "string", "enum": types, "description": "Object type apiName"}
	return Tool{Name: ToolTextSearch, Title: "Full-text search",
		Description: "Match keywords against an object type's indexed text fields (BM25), with an optional scalar where filter.",
		InputSchema: schema(map[string]any{"objectType": objType, "query": map[string]any{"type": "string"},
			"where":     whereSchema(),
			"highlight": map[string]any{"type": "boolean"},
			"pageSize":  map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 10}}, "objectType", "query"),
		Annotations: readOnly("Full-text search")}
}

func semanticSearchTool(types []string) Tool {
	objType := map[string]any{"type": "string", "enum": types, "description": "Object type apiName"}
	return Tool{Name: ToolSemanticSearch, Title: "Semantic search",
		Description: "Find objects of one type by meaning rather than exact words (embeds query, then a vector/k-NN search), with an optional scalar where filter.",
		InputSchema: schema(map[string]any{"objectType": objType, "query": map[string]any{"type": "string"},
			"where":     whereSchema(),
			"highlight": map[string]any{"type": "boolean"},
			"k":         map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 10}}, "objectType", "query"),
		Annotations: readOnly("Semantic search")}
}

func hybridSearchTool(types []string) Tool {
	objType := map[string]any{"type": "string", "enum": types, "description": "Object type apiName"}
	return Tool{Name: ToolHybridSearch, Title: "Hybrid full-text + semantic search",
		Description: "Combine BM25 keyword matching and vector similarity via Reciprocal Rank Fusion (RRF), with an optional scalar where filter.",
		InputSchema: schema(map[string]any{"objectType": objType, "query": map[string]any{"type": "string"},
			"where":        whereSchema(),
			"highlight":    map[string]any{"type": "boolean"},
			"pageSize":     map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 10},
			"textWeight":   map[string]any{"type": "number", "minimum": 0},
			"vectorWeight": map[string]any{"type": "number", "minimum": 0}}, "objectType", "query"),
		Annotations: readOnly("Hybrid search")}
}

// exposedFunctions returns the read-only FunctionTypes marked ai.exposeToAgents, sorted by name.
func exposedFunctions(ont *spec.CompiledOntology) []*spec.FunctionType {
	var out []*spec.FunctionType
	for _, ft := range ont.FunctionTypes {
		if ft.AI.ExposeToAgents {
			out = append(out, ft)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].APIName < out[j].APIName })
	return out
}

// exposedActions returns the actions marked ai.exposeToAgents, sorted by name.
func exposedActions(ont *spec.CompiledOntology) []*spec.ActionType {
	var out []*spec.ActionType
	for _, at := range ont.ActionTypes {
		if at.AI.ExposeToAgents {
			out = append(out, at)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].APIName < out[j].APIName })
	return out
}

func jsonType(b spec.BaseType) string {
	switch b {
	case spec.TInteger, spec.TLong:
		return "integer"
	case spec.TDouble:
		return "number"
	case spec.TBoolean:
		return "boolean"
	}
	return "string" // decimal (keeps precision), date, timestamp, string
}

func typeRefSchema(ont *spec.CompiledOntology, tr spec.TypeRef, valueType string, c spec.Constraints,
	fields map[string]*spec.StructField, fieldOrder []string) map[string]any {

	switch tr.Base {
	case spec.TGeoPoint:
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"lat": map[string]any{"type": "number", "minimum": -90, "maximum": 90},
				"lon": map[string]any{"type": "number", "minimum": -180, "maximum": 180},
			},
			"required":             []string{"lat", "lon"},
			"additionalProperties": false,
		}
	case spec.TGeoShape:
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"type":        map[string]any{"type": "string", "enum": []string{"Point", "LineString", "Polygon", "MultiPolygon"}},
				"coordinates": map[string]any{},
			},
			"required": []string{"type", "coordinates"},
		}
	case spec.TStruct:
		if len(fields) == 0 {
			return map[string]any{"type": "object"}
		}
		order := fieldOrder
		if len(order) == 0 {
			for k := range fields {
				order = append(order, k)
			}
			sort.Strings(order)
		}
		props := map[string]any{}
		var req []string
		for _, fn := range order {
			sf := fields[fn]
			if sf == nil {
				continue
			}
			props[fn] = typeRefSchema(ont, sf.Type, sf.ValueType, sf.Constraints, sf.Fields, sf.FieldOrder)
			if sf.Required {
				req = append(req, fn)
			}
		}
		return schema(props, req...)
	case spec.TArray:
		elem := map[string]any{}
		if tr.Elem != nil {
			if tr.Elem.Base == spec.TStruct && len(fields) > 0 {
				elem = typeRefSchema(ont, *tr.Elem, "", spec.Constraints{}, fields, fieldOrder)
			} else {
				elem = typeRefSchema(ont, *tr.Elem, "", spec.Constraints{}, nil, nil)
			}
		}
		return map[string]any{"type": "array", "items": elem}
	}

	s := map[string]any{"type": jsonType(tr.Base)}
	switch tr.Base {
	case spec.TTimestamp:
		s["format"] = "date-time"
	case spec.TDate:
		s["format"] = "date"
	case spec.TDecimal:
		s["description"] = "Decimal number as a string, e.g. \"12.50\""
	case spec.TAttachment:
		s["description"] = "Attachment ID"
	case spec.TMediaReference:
		return map[string]any{
			"type":        "object",
			"description": "Governed Media Set document reference envelope (mediaSet + documentId).",
			"required":    []string{"mediaSet", "documentId"},
			"properties": map[string]any{
				"mediaSet":   map[string]any{"type": "string"},
				"documentId": map[string]any{"type": "string"},
				"versionNum": map[string]any{"type": "integer"},
				"page":       map[string]any{"type": "integer"},
				"mimeType":   map[string]any{"type": "string"},
				"filename":   map[string]any{"type": "string"},
				"sha256":     map[string]any{"type": "string"},
				"locator":    map[string]any{"type": "string"},
				"bbox":       map[string]any{"type": "object", "additionalProperties": true},
			},
		}
	}
	if valueType != "" {
		if vt := ont.ValueTypes[valueType]; vt != nil && c.IsZero() {
			c = vt.Constraints
		}
	}
	if len(c.Enum) > 0 {
		s["enum"] = c.Enum
	}
	if c.Regex != nil {
		s["pattern"] = *c.Regex
	}
	if c.Min != nil {
		s["minimum"] = *c.Min
	}
	if c.Max != nil {
		s["maximum"] = *c.Max
	}
	if c.MinLen != nil {
		s["minLength"] = *c.MinLen
	}
	if c.MaxLen != nil {
		s["maxLength"] = *c.MaxLen
	}
	return s
}

func encodeKineticToolName(prefix, apiName string) string {
	return prefix + strings.ReplaceAll(apiName, ".", "__")
}

func paramSchema(ont *spec.CompiledOntology, p *spec.ActionParam) map[string]any {
	var s map[string]any
	switch p.Type.Kind {
	case spec.KindObjectRef:
		if p.Type.Interface != "" {
			s = map[string]any{
				"type": "object",
				"properties": map[string]any{
					"type": map[string]any{"type": "string", "description": "Concrete object type implementing @" + p.Type.Interface},
					"pk":   map[string]any{"type": "string"},
				},
				"required":             []string{"type", "pk"},
				"additionalProperties": false,
			}
		} else {
			s = map[string]any{"type": "string", "description": "Primary key of a " + p.Type.ObjectType}
		}
	case spec.KindObjectRefList:
		if p.Type.Interface != "" {
			s = map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"type": map[string]any{"type": "string"},
						"pk":   map[string]any{"type": "string"},
					},
					"required":             []string{"type", "pk"},
					"additionalProperties": false,
				},
				"description": "Object references implementing @" + p.Type.Interface,
			}
		} else {
			s = map[string]any{"type": "array", "items": map[string]any{"type": "string"},
				"description": "Primary keys of " + p.Type.ObjectType + " objects"}
		}
	case spec.KindObjectSet:
		s = objectSetSchema()
	default:
		s = typeRefSchema(ont, p.Type.ToTypeRef(), p.ValueType, p.Constraints, p.Fields, p.FieldOrder)
	}
	if p.Default != nil {
		s["default"] = p.Default
	}
	return s
}

func functionParamSchema(ont *spec.CompiledOntology, p *spec.FunctionParam) map[string]any {
	var s map[string]any
	switch p.Type.Kind {
	case spec.FKindObjectRef:
		if p.Type.Interface != "" {
			s = map[string]any{
				"type": "object",
				"properties": map[string]any{
					"type": map[string]any{"type": "string", "description": "Concrete object type implementing @" + p.Type.Interface},
					"pk":   map[string]any{"type": "string"},
				},
				"required":             []string{"type", "pk"},
				"additionalProperties": false,
			}
		} else {
			s = map[string]any{"type": "string", "description": "Primary key of a " + p.Type.ObjectType}
		}
	case spec.FKindObjectRefList:
		if p.Type.Interface != "" {
			s = map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"type": map[string]any{"type": "string"},
						"pk":   map[string]any{"type": "string"},
					},
					"required":             []string{"type", "pk"},
					"additionalProperties": false,
				},
				"description": "Object references implementing @" + p.Type.Interface,
			}
		} else {
			s = map[string]any{"type": "array", "items": map[string]any{"type": "string"},
				"description": "Primary keys of " + p.Type.ObjectType + " objects"}
		}
	case spec.FKindObjectSet:
		s = objectSetSchema()
	default:
		s = typeRefSchema(ont, p.Type.Value, p.ValueType, p.Constraints, p.Fields, p.FieldOrder)
	}
	if p.Default != nil {
		s["default"] = p.Default
	}
	return s
}

// functionTool turns an exposed read-only FunctionType into an MCP tool.
func functionTool(ont *spec.CompiledOntology, ft *spec.FunctionType) Tool {
	props := map[string]any{}
	var required []string
	for _, name := range ft.ParamOrder {
		p := ft.Parameters[name]
		props[name] = functionParamSchema(ont, p)
		if p.Required && p.Default == nil {
			required = append(required, name)
		}
	}
	desc := strings.TrimSpace(ft.Description)
	if desc == "" {
		desc = "Read-only Ontology FunctionType returning " + ft.Output.Type.String() + "."
	}
	if ft.AI.AgentHint != "" {
		desc += "\n\nGuidance: " + ft.AI.AgentHint
	}
	title := ft.DisplayName
	if title == "" {
		title = ft.APIName
	}
	ann := readOnly(title)
	if len(ft.AllowedWebhooks()) > 0 {
		ann["openWorldHint"] = true
	}
	return Tool{
		Name:        encodeKineticToolName(functionPrefix, ft.APIName),
		Title:       title,
		Description: desc,
		InputSchema: schema(props, required...),
		Annotations: ann,
	}
}

// actionTool turns an exposed action type into an MCP tool.
func actionTool(ont *spec.CompiledOntology, at *spec.ActionType) Tool {
	props := map[string]any{}
	var required []string
	for _, name := range at.ParamOrder {
		p := at.Parameters[name]
		props[name] = paramSchema(ont, p)
		if p.Required && p.Default == nil {
			required = append(required, name)
		}
	}
	if _, exists := props["returnEdits"]; !exists {
		props["returnEdits"] = map[string]any{
			"type":        "boolean",
			"default":     false,
			"description": "When true, return security-trimmed createdObjects, modifiedObjects, and deletedObjectKeys inline.",
		}
	}
	desc := strings.TrimSpace(at.Description)
	if at.AI.AgentHint != "" {
		desc += "\n\nGuidance: " + at.AI.AgentHint
	}
	if at.AI.RequireHumanConfirmation {
		desc += "\n\nA human must confirm this action before it runs; the call returns a confirmation request first."
	}
	for _, c := range at.SubmissionCriteria {
		if c.Message != "" {
			desc += "\nPrecondition: " + c.Message
		}
	}
	title := at.DisplayName
	if title == "" {
		title = at.APIName
	}
	return Tool{
		Name:        encodeKineticToolName(actionPrefix, at.APIName),
		Title:       title,
		Description: desc,
		InputSchema: schema(props, required...),
		Annotations: map[string]any{"title": title, "readOnlyHint": false, "destructiveHint": hasDelete(at),
			"idempotentHint": false, "openWorldHint": len(at.SideEffects) > 0},
	}
}

func hasDelete(at *spec.ActionType) bool {
	for _, r := range at.Rules {
		if r.Kind == spec.RuleDelete {
			return true
		}
	}
	return at.Function != nil // a function's edits are not known in advance
}

func validateTool(actions []*spec.ActionType) Tool {
	names := make([]string, len(actions))
	for i, at := range actions {
		names[i] = at.APIName
	}
	return Tool{Name: ToolValidate, Title: "Validate an action",
		Description: "Check an action's parameters, permissions and preconditions without changing anything. Use before running an action.",
		InputSchema: schema(map[string]any{"action": map[string]any{"type": "string", "enum": names},
			"parameters": map[string]any{"type": "object"}}, "action", "parameters"),
		Annotations: readOnly("Validate an action")}
}

func scenarioTools(actions []*spec.ActionType) []Tool {
	names := make([]string, len(actions))
	for i, at := range actions {
		names[i] = at.APIName
	}
	sandboxAnn := func(title string) map[string]any {
		return map[string]any{"title": title, "readOnlyHint": false, "destructiveHint": false, "idempotentHint": false, "openWorldHint": false}
	}
	return []Tool{
		{Name: ToolScenarioCreate, Title: "Create a Copy-on-Write Scenario sandbox",
			Description: "Open an isolated Copy-on-Write Scenario sandbox for multi-step what-if planning. Actions simulated inside a scenario never touch live objects or external webhooks until approved and committed.",
			InputSchema: schema(map[string]any{
				"name":        map[string]any{"type": "string", "description": "Short descriptive title for the scenario proposal"},
				"description": map[string]any{"type": "string", "description": "Rationale and goals of the multi-step plan"},
			}, "name"),
			Annotations: sandboxAnn("Create a Scenario sandbox")},
		{Name: ToolScenarioList, Title: "List Scenarios",
			Description: "List Copy-on-Write Scenarios visible to you, optionally filtered by status.",
			InputSchema: schema(map[string]any{
				"status": map[string]any{"type": "string", "enum": []string{"OPEN", "PENDING_APPROVAL", "COMMITTED", "DISCARDED", "SCHEMA_OUTDATED"}},
			}),
			Annotations: readOnly("List Scenarios")},
		{Name: ToolScenarioApplyAction, Title: "Simulate an action in a Scenario",
			Description: "Execute an exposed action inside an OPEN Copy-on-Write Scenario sandbox without triggering external writebacks or per-step human confirmation prompts.",
			InputSchema: schema(map[string]any{
				"scenarioId": map[string]any{"type": "string", "description": "Scenario ID returned by scenario_create"},
				"action":     map[string]any{"type": "string", "enum": names},
				"parameters": map[string]any{"type": "object"},
			}, "scenarioId", "action", "parameters"),
			Annotations: sandboxAnn("Simulate an action in a Scenario")},
		{Name: ToolScenarioDiff, Title: "Inspect Scenario diff and pending effects",
			Description: "Review all simulated steps, coalesced object/link deltas (created, modified, deleted, links), and intercepted external writeback side effects of a Scenario.",
			InputSchema: schema(map[string]any{
				"scenarioId": map[string]any{"type": "string"},
			}, "scenarioId"),
			Annotations: readOnly("Inspect Scenario diff")},
		{Name: ToolScenarioPropose, Title: "Propose or commit a Scenario for human approval",
			Description: "Submit an OPEN Scenario as PENDING_APPROVAL for asynchronous review in web/console. Set commitNow=true to request immediate aggregated human confirmation (via MCP elicitation) and commit atomically upon approval.",
			InputSchema: schema(map[string]any{
				"scenarioId": map[string]any{"type": "string"},
				"commitNow":  map[string]any{"type": "boolean", "default": false, "description": "When true, prompts the user once for aggregated confirmation and commits the scenario"},
			}, "scenarioId"),
			Annotations: map[string]any{"title": "Propose a Scenario", "readOnlyHint": false, "destructiveHint": true, "idempotentHint": false, "openWorldHint": true}},
		{Name: ToolScenarioUpgrade, Title: "Request human confirmation to adapt Scenario to active ontology version",
			Description: "When the ontology version has changed since a Scenario was created (409 SCENARIO_VERSION_CHANGED), ask the user via MCP elicitation whether to upgrade/adapt the Scenario to the active ontology version.",
			InputSchema: schema(map[string]any{
				"scenarioId": map[string]any{"type": "string"},
			}, "scenarioId"),
			Annotations: sandboxAnn("Upgrade Scenario ontology version")},
		{Name: ToolScenarioDiscard, Title: "Discard an uncommitted Scenario",
			Description: "Abandon an OPEN or PENDING_APPROVAL Scenario sandbox without changing live baseline data.",
			InputSchema: schema(map[string]any{
				"scenarioId": map[string]any{"type": "string"},
			}, "scenarioId"),
			Annotations: sandboxAnn("Discard a Scenario")},
		{Name: ToolScenarioCompose, Title: "Compose multiple Scenarios via deterministic replay",
			Description: "Compose 2..6 same-branch OPEN/PENDING_APPROVAL Scenarios (whole or step-level cherry-pick via actionRids) into a fresh OPEN Scenario with conflict detection (409 SCENARIO_COMPOSE_CONFLICT) and preserved four-eyes approval rules.",
			InputSchema: schema(map[string]any{
				"name":        map[string]any{"type": "string", "description": "Name of the newly composed Scenario"},
				"description": map[string]any{"type": "string"},
				"visibility":  map[string]any{"type": "string", "enum": []string{"PRIVATE", "SHARED", "ORG"}},
				"sources": map[string]any{
					"type": "array", "minItems": 2, "maxItems": 6,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"scenarioId": map[string]any{"type": "string"},
							"actionRids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						},
						"required": []string{"scenarioId"},
					},
				},
				"conflictResolutions": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"objectType":       map[string]any{"type": "string"},
							"pk":               map[string]any{"type": "string"},
							"property":         map[string]any{"type": "string"},
							"winnerScenarioId": map[string]any{"type": "string"},
						},
						"required": []string{"objectType", "pk", "winnerScenarioId"},
					},
				},
			}, "sources"),
			Annotations: sandboxAnn("Compose multiple Scenarios")},
		{Name: ToolScenarioSweep, Title: "Run What-If parameter grid sweep",
			Description: "Evaluate 1..3 parameter grid axes (<= 12 Cartesian combinations) in memory by default (ephemeral=true) and return a Pareto-optimal KPI comparison matrix without polluting persisted Scenario tables.",
			InputSchema: schema(map[string]any{
				"namePrefix":      map[string]any{"type": "string"},
				"baseScenarioId":  map[string]any{"type": "string"},
				"actionType":      map[string]any{"type": "string", "enum": names},
				"fixedParameters": map[string]any{"type": "object"},
				"gridParameters": map[string]any{
					"type": "array", "minItems": 1, "maxItems": 3,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"parameter": map[string]any{"type": "string"},
							"values":    map[string]any{"type": "array", "minItems": 1},
						},
						"required": []string{"parameter", "values"},
					},
				},
				"metrics":     map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				"objectives":  map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
				"ephemeral":   map[string]any{"type": "boolean", "default": true},
				"persistTopK": map[string]any{"type": "integer", "minimum": 0, "maximum": 12},
			}, "actionType", "gridParameters"),
			Annotations: readOnly("Run What-If parameter grid sweep")},
		{Name: ToolScenarioSweepMaterialize, Title: "Materialize an ephemeral sweep variant into an OPEN Scenario",
			Description: "Promote a selected parameter-sweep combination into a persisted OPEN Scenario sandbox for collaborative review and governed commit.",
			InputSchema: schema(map[string]any{
				"name":           map[string]any{"type": "string"},
				"description":    map[string]any{"type": "string"},
				"visibility":     map[string]any{"type": "string", "enum": []string{"PRIVATE", "SHARED", "ORG"}},
				"baseScenarioId": map[string]any{"type": "string"},
				"actionType":     map[string]any{"type": "string", "enum": names},
				"parameters":     map[string]any{"type": "object"},
			}, "actionType", "parameters"),
			Annotations: sandboxAnn("Materialize sweep variant to Scenario")},
	}
}

// BuildTools returns the tool list in deterministic order: core read tools, optional interface /
// full-text / semantic / hybrid search tools (only when supported by the active ontology), then
// action_validate and one tool per exposed action.
func BuildTools(ont *spec.CompiledOntology) []Tool {
	tools := readTools(ont)
	if ifaces := interfaceEnum(ont); len(ifaces) > 0 {
		tools = append(tools, interfaceSearchTool(ifaces), interfaceAggregateTool(ifaces))
	}
	if types := textSearchTypes(ont); len(types) > 0 {
		tools = append(tools, textSearchTool(types))
	}
	if types := semanticSearchTypes(ont); len(types) > 0 {
		tools = append(tools, semanticSearchTool(types))
	}
	if types := hybridSearchTypes(ont); len(types) > 0 {
		tools = append(tools, hybridSearchTool(types))
	}
	for _, ft := range exposedFunctions(ont) {
		tools = append(tools, functionTool(ont, ft))
	}
	actions := exposedActions(ont)
	if len(actions) > 0 {
		tools = append(tools, scenarioTools(actions)...)
		tools = append(tools, validateTool(actions))
	}
	for _, at := range actions {
		tools = append(tools, actionTool(ont, at))
	}
	return tools
}

// Describe renders the ontology for an agent: types, properties (with sensitivity & derived info),
// links, interfaces, and exposed actions. It contains schema only, never data.
func Describe(ont *spec.CompiledOntology, only string) (map[string]any, string) {
	var b strings.Builder
	types := []map[string]any{}
	for _, name := range typeEnum(ont) {
		if only != "" && name != only {
			continue
		}
		ot := ont.ObjectTypes[name]
		props := []map[string]any{}
		fmt.Fprintf(&b, "%s (%s), primary key %s", name, ot.DisplayName, ot.PrimaryKey)
		if ot.Virtual != nil {
			fmt.Fprintf(&b, " [virtual: %s]", ot.Virtual.Kind)
		}
		b.WriteString("\n")
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			entry := map[string]any{"name": pn, "type": p.Type.String(), "required": p.Required, "sensitivity": string(p.Sensitivity)}
			if p.Derived != nil {
				entry["derived"] = true
				entry["readOnly"] = true
			}
			if p.VisibleToRelation != "" {
				entry["visibleToRelation"] = p.VisibleToRelation
			}
			if len(p.Constraints.Enum) > 0 {
				entry["enum"] = p.Constraints.Enum
			} else if vt := ont.ValueTypes[p.ValueType]; vt != nil && len(vt.Constraints.Enum) > 0 {
				entry["enum"] = vt.Constraints.Enum
			}
			if len(p.Fields) > 0 {
				entry["fields"] = describeStructFields(p.Fields, p.FieldOrder)
			}
			props = append(props, entry)
			fmt.Fprintf(&b, "  - %s: %s", pn, p.Type.String())
			if p.Derived != nil {
				b.WriteString(" (derived)")
			}
			if e, ok := entry["enum"]; ok {
				fmt.Fprintf(&b, " %v", e)
			}
			b.WriteString("\n")
		}
		links := []map[string]any{}
		for _, nav := range ont.NavigationNames(name) {
			n, _ := ont.Navigate(name, nav)
			le := map[string]any{"name": nav, "target": n.Target, "many": n.Many}
			if n.TargetOntology != "" {
				le["targetOntology"] = n.TargetOntology
			}
			links = append(links, le)
			card := "one"
			if n.Many {
				card = "many"
			}
			if n.TargetOntology != "" {
				fmt.Fprintf(&b, "  → %s: %s.%s (%s, federated)\n", nav, n.TargetOntology, n.Target, card)
			} else {
				fmt.Fprintf(&b, "  → %s: %s (%s)\n", nav, n.Target, card)
			}
		}
		tEntry := map[string]any{"name": name, "displayName": ot.DisplayName, "primaryKey": ot.PrimaryKey,
			"properties": props, "links": links}
		if ot.Virtual != nil {
			tEntry["virtual"] = string(ot.Virtual.Kind)
		}
		if len(ot.Implements) > 0 {
			tEntry["implements"] = ot.Implements
		}
		types = append(types, tEntry)
	}
	ifaces := []map[string]any{}
	functions := []map[string]any{}
	actions := []map[string]any{}
	if only == "" {
		for _, iname := range interfaceEnum(ont) {
			it := ont.InterfaceTypes[iname]
			iprops := []map[string]any{}
			for _, pn := range it.PropertyOrder {
				p := it.Properties[pn]
				iprops = append(iprops, map[string]any{"name": pn, "type": p.Type.String(), "required": p.Required})
			}
			ilinks := []map[string]any{}
			for _, l := range it.Links {
				ilinks = append(ilinks, map[string]any{"name": l.APIName, "target": l.Target, "cardinality": string(l.Cardinality)})
			}
			ifaces = append(ifaces, map[string]any{"name": iname, "displayName": it.DisplayName, "properties": iprops, "links": ilinks})
		}
		for _, ft := range exposedFunctions(ont) {
			fnToolName := encodeKineticToolName(functionPrefix, ft.APIName)
			functions = append(functions, map[string]any{
				"tool":        fnToolName,
				"description": ft.Description,
				"output":      ft.Output.Type.String(),
			})
			fmt.Fprintf(&b, "function %s -> %s: %s\n", fnToolName, ft.Output.Type.String(), ft.Description)
		}
		for _, at := range exposedActions(ont) {
			actToolName := encodeKineticToolName(actionPrefix, at.APIName)
			actions = append(actions, map[string]any{"tool": actToolName, "description": at.Description,
				"requiresConfirmation": at.AI.RequireHumanConfirmation})
			fmt.Fprintf(&b, "action %s: %s\n", actToolName, at.Description)
		}
	}
	res := map[string]any{"ontology": ont.APIName, "version": ont.Version, "objectTypes": types, "actions": actions}
	if len(ifaces) > 0 {
		res["interfaces"] = ifaces
	}
	if len(functions) > 0 {
		res["functions"] = functions
	}
	if ont.Exports != nil && (!ont.Exports.IsEmpty()) {
		res["exports"] = ont.Exports
	}
	if len(ont.Imports) > 0 {
		res["imports"] = ont.Imports
	}
	return res, b.String()
}

func describeStructFields(fields map[string]*spec.StructField, order []string) []map[string]any {
	if len(order) == 0 {
		for k := range fields {
			order = append(order, k)
		}
		sort.Strings(order)
	}
	out := make([]map[string]any, 0, len(order))
	for _, k := range order {
		sf := fields[k]
		if sf == nil {
			continue
		}
		e := map[string]any{"name": sf.APIName, "type": sf.Type.String(), "required": sf.Required}
		if len(sf.Fields) > 0 {
			e["fields"] = describeStructFields(sf.Fields, sf.FieldOrder)
		}
		out = append(out, e)
	}
	return out
}
