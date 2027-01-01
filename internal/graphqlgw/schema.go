// Package graphqlgw serves a GraphQL API whose schema is generated from the active ontology:
// one object type per ontology object type (with its links as fields), search and aggregate
// queries, and one mutation per action type. It holds no data and makes no access decisions:
// every resolver calls query-service or action-service with the caller's credentials, so the
// permissions, clearances and rate limits of those services apply unchanged.
package graphqlgw

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	gql "github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/language/ast"

	"github.com/acme/ontology/internal/mcp"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
)

// Backend is the subset of the query/action client the resolvers use (satisfied by *mcp.Backend).
type Backend interface {
	GetObject(ctx context.Context, h http.Header, typ, pk string) (map[string]any, error)
	GetObjectAt(ctx context.Context, h http.Header, typ, pk, asOf string) (map[string]any, error)
	Links(ctx context.Context, h http.Header, typ, pk, link string, pageSize int) (map[string]any, error)
	LinksAt(ctx context.Context, h http.Header, typ, pk, link string, pageSize int, asOf string) (map[string]any, error)
	Search(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error)
	Aggregate(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error)
	TextSearch(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error)
	SemanticSearch(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error)
	HybridSearch(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error)
	GetObjectProvenance(ctx context.Context, h http.Header, typ, pk string) (map[string]any, error)
	MultiObjectHybridSearch(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error)
	InterfaceSearch(ctx context.Context, h http.Header, iface string, body map[string]any) (map[string]any, error)
	InterfaceAggregate(ctx context.Context, h http.Header, iface string, body map[string]any) (map[string]any, error)
	GetObjectSet(ctx context.Context, h http.Header, id string) (map[string]any, error)
	ObjectSetSearch(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error)
	ObjectSetAggregate(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error)
	ListSavedObjectSets(ctx context.Context, h http.Header, q, kind, visibility, projectID string) (map[string]any, error)
	GetSavedObjectSet(ctx context.Context, h http.Header, id string) (map[string]any, error)
	SavedObjectSetSearch(ctx context.Context, h http.Header, id string, body map[string]any) (map[string]any, error)
	SavedObjectSetAggregate(ctx context.Context, h http.Header, id string, body map[string]any) (map[string]any, error)
	TimeSeriesFormula(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error)
	TimeSeriesRollup(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error)
	BatchTimeSeriesPoints(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error)
	SuggestObjects(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error)
	TimeSeriesCorrelate(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error)
	TimeSeriesEventsOverlay(ctx context.Context, h http.Header, body map[string]any, scenarioID string) (map[string]any, error)
	AnalyzeProcessFlow(ctx context.Context, h http.Header, body map[string]any, scenarioID string) (map[string]any, error)
	GraphAnalytics(ctx context.Context, h http.Header, body map[string]any, scenarioID string) (map[string]any, error)
	GraphMotifs(ctx context.Context, h http.Header, body map[string]any, scenarioID string) (map[string]any, error)
	ScanDuplicates(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error)
	ListDuplicateCandidates(ctx context.Context, h http.Header, typ, status string, minScore float64, limit, offset int) (map[string]any, error)
	DismissDuplicateCandidate(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error)
	PreviewEntityMerge(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error)
	GetObjectMediaReferenceMeta(ctx context.Context, h http.Header, typ, pk, prop string) (map[string]any, error)
	ListWorkshopSavedViews(ctx context.Context, h http.Header, appName, pageID string) (map[string]any, error)
	ListScheduledActions(ctx context.Context, h http.Header, status string, limit int) (map[string]any, error)
	CancelScheduledAction(ctx context.Context, h http.Header, id, reason string) (map[string]any, error)
	ComposeScenarios(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error)
	SweepScenarios(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error)
	MaterializeScenarioSweep(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error)
	ObjectsContext(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error)
	ExecuteFunction(ctx context.Context, h http.Header, fn string, params map[string]any) (map[string]any, error)
	Validate(ctx context.Context, h http.Header, action string, params map[string]any) (map[string]any, error)
	Apply(ctx context.Context, h http.Header, action string, params map[string]any, idemKey string) (map[string]any, error)
	ApplyWithOptions(ctx context.Context, h http.Header, action string, params map[string]any, idemKey string, returnEdits bool) (map[string]any, error)
	ApplyBatch(ctx context.Context, h http.Header, action string, requests []map[string]any, atomic bool) (map[string]any, error)
	ApplyHeterogeneousBatch(ctx context.Context, h http.Header, requests []map[string]any, atomic bool) (map[string]any, error)
	RenderReport(ctx context.Context, h http.Header, reportID string, body map[string]any) (map[string]any, error)
	GenerateReportDossiers(ctx context.Context, h http.Header, reportID string, body map[string]any) (map[string]any, error)
	ClarifyAgentSession(ctx context.Context, h http.Header, sessionID string, body map[string]any) (map[string]any, error)
	UndoAction(ctx context.Context, h http.Header, actionRID string, body map[string]any) (map[string]any, error)
	WatchObjectSet(ctx context.Context, h http.Header, body map[string]any, lastEventID string) (*http.Response, error)
}

var _ Backend = (*mcp.Backend)(nil)

type headersKey struct{}
type subHooksKey struct{}

type subHooks struct {
	once  sync.Once
	ready chan struct{}
}

func withSubHooks(ctx context.Context, hooks *subHooks) context.Context {
	return context.WithValue(ctx, subHooksKey{}, hooks)
}

func subHooksFrom(ctx context.Context) *subHooks {
	h, _ := ctx.Value(subHooksKey{}).(*subHooks)
	return h
}

func (h *subHooks) markReady() {
	if h != nil {
		h.once.Do(func() { close(h.ready) })
	}
}

// withHeaders stores the caller's request headers for the resolvers.
func withHeaders(ctx context.Context, h http.Header) context.Context {
	return context.WithValue(ctx, headersKey{}, h)
}

func headersFrom(ctx context.Context) http.Header {
	h, _ := ctx.Value(headersKey{}).(http.Header)
	if h == nil {
		h = http.Header{}
	}
	return h
}

// backendError carries a backend error code into the GraphQL error's extensions.
type backendError struct {
	msg    string
	code   string
	status int
}

func (e *backendError) Error() string { return e.msg }

func (e *backendError) Extensions() map[string]any {
	return map[string]any{"code": e.code, "status": e.status}
}

func toGraphQLError(err error) error {
	var be *mcp.BackendError
	if errors.As(err, &be) {
		code := be.Code
		if code == "" {
			code = "HTTP_" + strconv.Itoa(be.Status)
		}
		return &backendError{msg: be.Message, code: code, status: be.Status}
	}
	return &backendError{msg: err.Error(), code: "BACKEND_UNAVAILABLE", status: http.StatusBadGateway}
}

func isNotFound(err error) bool {
	var be *mcp.BackendError
	return errors.As(err, &be) && be.Status == http.StatusNotFound
}

var reGraphQLName = regexp.MustCompile(`^[_A-Za-z][_0-9A-Za-z]*$`)

func gqlName(s string) string {
	n := regexp.MustCompile(`[^_0-9A-Za-z]`).ReplaceAllString(s, "_")
	if n == "" || (n[0] >= '0' && n[0] <= '9') || strings.HasPrefix(n, "__") {
		n = "X" + n
	}
	return n
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func upperCamel(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '_' || r == '-' || r == '.' || r == ' '
	})
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(upperFirst(p))
	}
	return b.String()
}

func toInt64(v any) any {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case int64:
		return x
	case float64:
		if x != math.Trunc(x) || math.IsInf(x, 0) || math.IsNaN(x) {
			return nil
		}
		return int64(x)
	case string:
		if n, err := strconv.ParseInt(x, 10, 64); err == nil {
			return n
		}
	}
	return nil
}

// longScalar is a 64-bit integer (GraphQL Int is 32-bit).
var longScalar = gql.NewScalar(gql.ScalarConfig{
	Name:        "Long",
	Description: "A 64-bit integer.",
	Serialize:   toInt64,
	ParseValue:  toInt64,
	ParseLiteral: func(v ast.Value) any {
		if iv, ok := v.(*ast.IntValue); ok {
			if n, err := strconv.ParseInt(iv.Value, 10, 64); err == nil {
				return n
			}
		}
		return nil
	},
})

func literal(v ast.Value) any {
	switch x := v.(type) {
	case *ast.StringValue:
		return x.Value
	case *ast.BooleanValue:
		return x.Value
	case *ast.EnumValue:
		return x.Value
	case *ast.IntValue:
		if n, err := strconv.ParseInt(x.Value, 10, 64); err == nil {
			return n
		}
		f, _ := strconv.ParseFloat(x.Value, 64)
		return f
	case *ast.FloatValue:
		f, _ := strconv.ParseFloat(x.Value, 64)
		return f
	case *ast.ListValue:
		out := make([]any, 0, len(x.Values))
		for _, e := range x.Values {
			out = append(out, literal(e))
		}
		return out
	case *ast.ObjectValue:
		out := map[string]any{}
		for _, f := range x.Fields {
			out[f.Name.Value] = literal(f.Value)
		}
		return out
	}
	return nil // null, or a variable inside a JSON literal (pass the whole value as a variable instead)
}

// jsonScalar is any JSON value (filters, aggregation groups, edit summaries).
var jsonScalar = gql.NewScalar(gql.ScalarConfig{
	Name:         "JSON",
	Description:  "Any JSON value.",
	Serialize:    func(v any) any { return v },
	ParseValue:   func(v any) any { return v },
	ParseLiteral: literal,
})

// reserved type names: built-ins and the shared types below.
var reservedTypes = map[string]bool{
	"Query": true, "Mutation": true, "Subscription": true, "String": true, "Int": true, "Float": true, "Boolean": true,
	"ID": true, "JSON": true, "Long": true, "AggregateResult": true, "AggregateGroup": true, "MetricInput": true,
	"MetricOp": true, "SortDirection": true, "ActionResult": true, "Validation": true, "Criterion": true, "OntologyInfo": true,
	"ObjectSetObject": true, "ObjectSetPage": true, "ObjectSetOrderBy": true, "OntologyObject": true,
	"GeoPoint": true, "GeoPointInput": true, "MediaReference": true, "MediaReferenceMetadata": true, "InterfaceObjectRef": true, "InterfaceObjectRefInput": true,
	"WorkshopSavedView": true, "ScheduledAction": true,
	"ContextCitation": true, "ContextResult": true,
	"RangeBucketInput": true, "DateHistogramInterval": true, "GroupBucketKind": true, "GroupBucketInput": true, "GeoBoundingBox": true,
	"SavedObjectSet":            true,
	"TimeSeriesFormulaRefInput": true, "TimeSeriesFormulaStepInput": true,
	"TimeSeriesFormulaPoint": true, "TimeWindow": true, "TimeSeriesFormulaSeries": true, "TimeSeriesFormulaResult": true,
	"TimeSeriesRollupBucket": true, "TimeSeriesRollupGroup": true, "TimeSeriesRollupResult": true,
	"TimeSeriesBatchItemInput": true, "TimeSeriesBatchPoint": true, "TimeSeriesBatchPointsItem": true, "TimeSeriesBatchPointsResult": true,
	"ObjectSuggestion": true, "SuggestObjectsResult": true,
	"ProcessFlowNode": true, "ProcessFlowEdge": true, "ProcessFlowVariant": true, "ProcessFlowSummary": true, "ProcessFlowResult": true,
	"BatchActionError": true, "BatchActionItem": true, "BatchActionResult": true, "UndoActionResult": true,
	"PropertyProvenance": true, "ObjectProvenance": true, "PolymorphicSearchHit": true, "PolymorphicSearchPage": true,
	"ObjectChangeEvent": true, "ReturnedObject": true, "DeletedObjectKey": true,
}

// built is a generated schema plus what the query analyzer needs.
type built struct {
	schema gql.Schema
	// listFields are fields that return up to pageSize items (search fields, to-many links).
	listFields map[string]bool
}

type namer struct {
	used map[string]string
}

func (n *namer) take(name, owner string) error {
	if reservedTypes[name] {
		return fmt.Errorf("%s maps to the reserved GraphQL type name %q", owner, name)
	}
	if prev, dup := n.used[name]; dup {
		return fmt.Errorf("%s and %s map to the same GraphQL type name %q", prev, owner, name)
	}
	n.used[name] = owner
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// buildSchema generates the GraphQL schema of an ontology.
func buildSchema(ont *spec.CompiledOntology, be Backend, defaultPage int) (*built, error) {
	if defaultPage <= 0 {
		defaultPage = 20
	}
	names := &namer{used: map[string]string{}}
	res := &built{listFields: map[string]bool{}}

	sortDir := gql.NewEnum(gql.EnumConfig{Name: "SortDirection", Values: gql.EnumValueConfigMap{
		"ASC": &gql.EnumValueConfig{Value: "asc"}, "DESC": &gql.EnumValueConfig{Value: "desc"}}})
	metricOp := gql.NewEnum(gql.EnumConfig{Name: "MetricOp", Values: gql.EnumValueConfigMap{
		"COUNT":          &gql.EnumValueConfig{Value: "count"},
		"SUM":            &gql.EnumValueConfig{Value: "sum"},
		"AVG":            &gql.EnumValueConfig{Value: "avg"},
		"MIN":            &gql.EnumValueConfig{Value: "min"},
		"MAX":            &gql.EnumValueConfig{Value: "max"},
		"COUNT_DISTINCT": &gql.EnumValueConfig{Value: "countDistinct"},
		"PERCENTILE":     &gql.EnumValueConfig{Value: "percentile"},
		"P50":            &gql.EnumValueConfig{Value: "p50"},
		"P90":            &gql.EnumValueConfig{Value: "p90"},
		"P95":            &gql.EnumValueConfig{Value: "p95"},
		"P99":            &gql.EnumValueConfig{Value: "p99"},
	}})
	metricInput := gql.NewInputObject(gql.InputObjectConfig{Name: "MetricInput", Fields: gql.InputObjectConfigFieldMap{
		"op":         &gql.InputObjectFieldConfig{Type: gql.NewNonNull(metricOp)},
		"field":      &gql.InputObjectFieldConfig{Type: gql.String, Description: "Property apiName or 1-hop linked property (<link>.<property>) (all ops but COUNT)."},
		"name":       &gql.InputObjectFieldConfig{Type: gql.String, Description: "Result key."},
		"percentile": &gql.InputObjectFieldConfig{Type: gql.Float, Description: "Quantile in (0, 1) when op is PERCENTILE."},
	}})
	rangeBucketInput := gql.NewInputObject(gql.InputObjectConfig{Name: "RangeBucketInput", Fields: gql.InputObjectConfigFieldMap{
		"label": &gql.InputObjectFieldConfig{Type: gql.String, Description: "Optional display label for the interval [from, to)."},
		"from":  &gql.InputObjectFieldConfig{Type: gql.Float, Description: "Inclusive lower bound (omit for -infinity)."},
		"to":    &gql.InputObjectFieldConfig{Type: gql.Float, Description: "Exclusive upper bound (omit for +infinity)."},
	}})
	groupBucketKind := gql.NewEnum(gql.EnumConfig{Name: "GroupBucketKind", Values: gql.EnumValueConfigMap{
		"EXACT":          &gql.EnumValueConfig{Value: "exact"},
		"DATE_HISTOGRAM": &gql.EnumValueConfig{Value: "dateHistogram"},
		"RANGE":          &gql.EnumValueConfig{Value: "range"},
		"GEOHASH":        &gql.EnumValueConfig{Value: "geohash"},
		"ARRAY_UNNEST":   &gql.EnumValueConfig{Value: "arrayUnnest"},
	}})
	dateHistogramInterval := gql.NewEnum(gql.EnumConfig{Name: "DateHistogramInterval", Values: gql.EnumValueConfigMap{
		"HOUR":    &gql.EnumValueConfig{Value: "hour"},
		"DAY":     &gql.EnumValueConfig{Value: "day"},
		"WEEK":    &gql.EnumValueConfig{Value: "week"},
		"MONTH":   &gql.EnumValueConfig{Value: "month"},
		"QUARTER": &gql.EnumValueConfig{Value: "quarter"},
		"YEAR":    &gql.EnumValueConfig{Value: "year"},
	}})
	groupBucketInput := gql.NewInputObject(gql.InputObjectConfig{Name: "GroupBucketInput", Fields: gql.InputObjectConfigFieldMap{
		"field":     &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String), Description: "Property apiName or 1-hop linked property (<link>.<property>)."},
		"kind":      &gql.InputObjectFieldConfig{Type: groupBucketKind, Description: "EXACT (default), DATE_HISTOGRAM, RANGE, or GEOHASH."},
		"name":      &gql.InputObjectFieldConfig{Type: gql.String, Description: "Output group key (defaults to field)."},
		"interval":  &gql.InputObjectFieldConfig{Type: dateHistogramInterval, Description: "Time bucket interval for DATE_HISTOGRAM."},
		"timeZone":  &gql.InputObjectFieldConfig{Type: gql.String, Description: "IANA timezone for DATE_HISTOGRAM (default UTC)."},
		"ranges":    &gql.InputObjectFieldConfig{Type: gql.NewList(gql.NewNonNull(rangeBucketInput)), Description: "Half-open numeric intervals [from, to) for RANGE."},
		"precision": &gql.InputObjectFieldConfig{Type: gql.Int, Description: "WGS84 geohash grid precision 1..8 when kind is GEOHASH."},
	}})
	geoPointObj := gql.NewObject(gql.ObjectConfig{Name: "GeoPoint", Description: "WGS84 geographic coordinate.", Fields: gql.Fields{
		"lat": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("lat")},
		"lon": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("lon")},
	}})
	geoBBoxObj := gql.NewObject(gql.ObjectConfig{Name: "GeoBoundingBox", Description: "WGS84 axis-aligned bounding box for a spatial geohash bucket.", Fields: gql.Fields{
		"minLat": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("minLat")},
		"minLon": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("minLon")},
		"maxLat": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("maxLat")},
		"maxLon": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("maxLon")},
	}})
	aggGroup := gql.NewObject(gql.ObjectConfig{Name: "AggregateGroup", Fields: gql.Fields{
		"group":    &gql.Field{Type: jsonScalar},
		"metrics":  &gql.Field{Type: jsonScalar},
		"centroid": &gql.Field{Type: geoPointObj, Resolve: srcField("centroid")},
		"bbox":     &gql.Field{Type: geoBBoxObj, Resolve: srcField("bbox")},
	}})
	aggResult := gql.NewObject(gql.ObjectConfig{Name: "AggregateResult", Fields: gql.Fields{
		"groups":          &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(aggGroup)))},
		"truncated":       &gql.Field{Type: gql.Boolean},
		"ontologyVersion": &gql.Field{Type: longScalar},
		"visibility":      &gql.Field{Type: gql.String, Description: "none, pushdown or per_object."},
	}})
	criterion := gql.NewObject(gql.ObjectConfig{Name: "Criterion", Fields: gql.Fields{
		"index":   &gql.Field{Type: gql.Int},
		"passed":  &gql.Field{Type: gql.Boolean},
		"message": &gql.Field{Type: gql.String},
	}})
	validation := gql.NewObject(gql.ObjectConfig{Name: "Validation", Fields: gql.Fields{
		"result":   &gql.Field{Type: gql.String},
		"criteria": &gql.Field{Type: gql.NewList(gql.NewNonNull(criterion))},
	}})
	returnedObjectObj := gql.NewObject(gql.ObjectConfig{
		Name:        "ReturnedObject",
		Description: "Read-trimmed object snapshot returned inline when returnEdits is true.",
		Fields: gql.Fields{
			"ontology":   &gql.Field{Type: gql.String, Resolve: srcField("ontology")},
			"type":       &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("type")},
			"pk":         &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
			"version":    &gql.Field{Type: longScalar, Resolve: srcField("version")},
			"properties": &gql.Field{Type: jsonScalar, Resolve: srcField("properties")},
			"redacted":   &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(gql.String))), Resolve: redacted},
		},
	})
	deletedObjectKeyObj := gql.NewObject(gql.ObjectConfig{
		Name:        "DeletedObjectKey",
		Description: "Identifier of an object deleted by an action.",
		Fields: gql.Fields{
			"type": &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("type")},
			"pk":   &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
		},
	})
	actionResult := gql.NewObject(gql.ObjectConfig{Name: "ActionResult", Fields: gql.Fields{
		"actionRid":         &gql.Field{Type: gql.String},
		"status":            &gql.Field{Type: gql.String, Description: "VALID, COMMITTED, SCENARIO_RECORDED or WRITEBACK_PENDING."},
		"ontologyVersion":   &gql.Field{Type: longScalar},
		"validation":        &gql.Field{Type: validation},
		"edits":             &gql.Field{Type: jsonScalar, Description: "Created, modified and deleted objects and link edits."},
		"createdObjects":    &gql.Field{Type: gql.NewList(gql.NewNonNull(returnedObjectObj)), Resolve: srcField("createdObjects")},
		"modifiedObjects":   &gql.Field{Type: gql.NewList(gql.NewNonNull(returnedObjectObj)), Resolve: srcField("modifiedObjects")},
		"deletedObjectKeys": &gql.Field{Type: gql.NewList(gql.NewNonNull(deletedObjectKeyObj)), Resolve: srcField("deletedObjectKeys")},
		"hiddenEditCount":   &gql.Field{Type: gql.Int, Resolve: srcField("hiddenEditCount")},
		"simulatedWebhook":  &gql.Field{Type: gql.Boolean, Resolve: srcField("simulatedWebhook")},
		"consistencyToken":  &gql.Field{Type: gql.String},
	}})
	ontInfo := gql.NewObject(gql.ObjectConfig{Name: "OntologyInfo", Fields: gql.Fields{
		"apiName":  &gql.Field{Type: gql.String},
		"version":  &gql.Field{Type: longScalar},
		"checksum": &gql.Field{Type: gql.String},
	}})
	mediaReferenceObj := gql.NewObject(gql.ObjectConfig{Name: "MediaReference", Description: "Governed Media Set document reference envelope.", Fields: gql.Fields{
		"mediaSet":    &gql.Field{Type: gql.String, Resolve: srcField("mediaSet")},
		"documentId":  &gql.Field{Type: gql.String, Resolve: srcField("documentId")},
		"versionNum":  &gql.Field{Type: gql.Int, Resolve: srcField("versionNum")},
		"page":        &gql.Field{Type: gql.Int, Resolve: srcField("page")},
		"mimeType":    &gql.Field{Type: gql.String, Resolve: srcField("mimeType")},
		"contentType": &gql.Field{Type: gql.String, Resolve: srcField("contentType")},
		"filename":    &gql.Field{Type: gql.String, Resolve: srcField("filename")},
		"title":       &gql.Field{Type: gql.String, Resolve: srcField("title")},
		"sizeBytes":   &gql.Field{Type: longScalar, Resolve: srcField("sizeBytes")},
		"sha256":      &gql.Field{Type: gql.String, Resolve: srcField("sha256")},
		"locator":     &gql.Field{Type: gql.String, Resolve: srcField("locator")},
		"bbox":        &gql.Field{Type: jsonScalar, Resolve: srcField("bbox")},
		"markings":    &gql.Field{Type: gql.NewList(gql.NewNonNull(gql.String)), Resolve: srcField("markings")},
		"erased":      &gql.Field{Type: gql.Boolean, Resolve: srcField("_erased")},
	}})
	geoPointInput := gql.NewInputObject(gql.InputObjectConfig{Name: "GeoPointInput", Description: "WGS84 geographic coordinate.", Fields: gql.InputObjectConfigFieldMap{
		"lat": &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.Float)},
		"lon": &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.Float)},
	}})
	ifaceRefObj := gql.NewObject(gql.ObjectConfig{Name: "InterfaceObjectRef", Fields: gql.Fields{
		"type": &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("type")},
		"pk":   &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
	}})
	ifaceRefInput := gql.NewInputObject(gql.InputObjectConfig{Name: "InterfaceObjectRefInput", Fields: gql.InputObjectConfigFieldMap{
		"type": &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"pk":   &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.ID)},
	}})

	types := sortedKeys(ont.ObjectTypes)
	objects := map[string]*gql.Object{}
	typeName := map[string]string{}
	for _, name := range types {
		tn := gqlName(name)
		for _, n := range []string{tn, tn + "Page", tn + "Field", tn + "OrderBy"} {
			if err := names.take(n, "object type "+name); err != nil {
				return nil, err
			}
		}
		typeName[name] = tn
	}

	// Build read-only GraphQL Object types for imported cross-ontology target ObjectTypes (FD002).
	federatedObjects := map[string]*gql.Object{}
	for _, impKey := range sortedKeys(ont.ImportedObjectTypes) {
		imp := ont.ImportedObjectTypes[impKey]
		if imp == nil {
			continue
		}
		ftn := gqlName(upperCamel(imp.Ontology) + "_" + imp.APIName)
		if err := names.take(ftn, "imported object type "+impKey); err != nil {
			ftn = gqlName("Federated_" + upperCamel(imp.Ontology) + "_" + imp.APIName)
			_ = names.take(ftn, "imported object type "+impKey)
		}
		impCopy := imp
		federatedObjects[impKey] = gql.NewObject(gql.ObjectConfig{
			Name:        ftn,
			Description: fmt.Sprintf("Read-only federated %s.%s object (dual-side security trimmed).", impCopy.Ontology, impCopy.APIName),
			Fields: gql.FieldsThunk(func() gql.Fields {
				ff := gql.Fields{
					"ontology": &gql.Field{Type: gql.String, Resolve: srcField("ontology")},
					"pk":       &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
					"rid":      &gql.Field{Type: gql.String, Resolve: srcField("rid")},
					"version":  &gql.Field{Type: longScalar, Resolve: srcField("version")},
					"redacted": &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(gql.String))), Resolve: redacted},
				}
				for _, pn := range impCopy.PropertyOrder {
					p := impCopy.Properties[pn]
					if p == nil || p.Type.Base == spec.TVector {
						continue
					}
					fname := gqlName(pn)
					if _, clash := ff[fname]; clash {
						fname = "prop_" + fname
					}
					ff[fname] = &gql.Field{Type: propType(ont, ftn, pn, p, names, geoPointObj, mediaReferenceObj), Resolve: propField(pn)}
				}
				return ff
			}),
		})
	}

	// Object types are created first with thunked fields, so links can refer to any of them.
	for _, name := range types {
		name := name
		ot := ont.ObjectTypes[name]
		tn := typeName[name]
		fieldsThunk := gql.FieldsThunk(func() gql.Fields {
			fields := gql.Fields{
				"pk":      &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
				"rid":     &gql.Field{Type: gql.String, Resolve: srcField("rid")},
				"version": &gql.Field{Type: longScalar, Resolve: srcField("version")},
				"redacted": &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(gql.String))),
					Description: "Properties hidden by your clearance (their values are null).", Resolve: redacted},
				"linkProperties": &gql.Field{Type: jsonScalar,
					Description: "First-class edge properties when traversed across a joinTable link.", Resolve: srcField("linkProperties")},
			}
			for _, pn := range ot.PropertyOrder {
				p := ot.Properties[pn]
				if p.Type.Base == spec.TVector {
					continue
				}
				fname := gqlName(pn)
				if _, clash := fields[fname]; clash {
					fname = "prop_" + fname
				}
				desc := ""
				if p.Sensitivity == spec.SensConfidential || p.Sensitivity == spec.SensRestricted {
					desc = string(p.Sensitivity) + ": null when your clearance is lower."
				}
				fields[fname] = &gql.Field{Type: propType(ont, tn, pn, p, names, geoPointObj, mediaReferenceObj), Description: desc, Resolve: propField(pn)}
			}
			for _, nav := range ont.NavigationNames(name) {
				n, ok := ont.Navigate(name, nav)
				if !ok {
					continue
				}
				var target *gql.Object
				if n.TargetOntology != "" {
					target = federatedObjects[n.TargetOntology+"."+n.Target]
				} else {
					target = objects[n.Target]
				}
				if target == nil {
					continue
				}
				fname := gqlName(nav)
				if _, clash := fields[fname]; clash {
					fname = "link_" + fname
				}
				if n.Many {
					res.listFields[fname] = true
					fields[fname] = &gql.Field{
						Type:        gql.NewNonNull(gql.NewList(gql.NewNonNull(target))),
						Description: n.Target + " objects linked through " + nav + " (visible to you).",
						Args: gql.FieldConfigArgument{
							"pageSize":  &gql.ArgumentConfig{Type: gql.Int, DefaultValue: defaultPage},
							"asOf":      &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
							"edgeWhere": &gql.ArgumentConfig{Type: jsonScalar, Description: "Optional edge-property filter DSL evaluated on link edges during searchAround traversal."},
						},
						Resolve: linkResolver(be, name, ot.PrimaryKey, nav, true),
					}
				} else {
					fields[fname] = &gql.Field{
						Type:        target,
						Description: "The " + n.Target + " linked through " + nav + " (null when none is visible).",
						Args: gql.FieldConfigArgument{
							"asOf":      &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
							"edgeWhere": &gql.ArgumentConfig{Type: jsonScalar, Description: "Optional edge-property filter DSL evaluated on link edges during searchAround traversal."},
						},
						Resolve: linkResolver(be, name, ot.PrimaryKey, nav, false),
					}
				}
			}
			return fields
		})
		desc := strings.TrimSpace(ot.DisplayName + " (primary key " + ot.PrimaryKey + ")")
		objects[name] = gql.NewObject(gql.ObjectConfig{Name: tn, Description: desc, Fields: fieldsThunk})
	}

	query := gql.Fields{
		"ontology": &gql.Field{Type: ontInfo, Description: "The ontology version this schema was generated from.",
			Resolve: func(gql.ResolveParams) (any, error) {
				return map[string]any{"apiName": ont.APIName, "version": ont.Version, "checksum": ont.Checksum}, nil
			}},
	}
	for _, name := range types {
		name := name
		ot := ont.ObjectTypes[name]
		tn := typeName[name]
		obj := objects[name]
		fieldValues := gql.EnumValueConfigMap{}
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p.Type.Base == spec.TVector {
				continue
			}
			if ev := enumValueName(pn); ev != "" {
				fieldValues[ev] = &gql.EnumValueConfig{Value: pn}
			}
			if p.Type.Base == spec.TStruct && len(p.Fields) > 0 {
				addStructEnumValues(fieldValues, pn, p.Fields, p.FieldOrder)
			}
		}
		for _, lf := range linkedScalarFields(ont, name) {
			ev := gqlName(lf.navName) + "_" + gqlName(lf.propName)
			if _, taken := fieldValues[ev]; taken {
				ev = "link_" + ev
			}
			if valid := enumValueName(ev); valid != "" {
				fieldValues[valid] = &gql.EnumValueConfig{
					Value:       lf.navName + "." + lf.propName,
					Description: "1-hop linked property " + lf.navName + "." + lf.propName + " (" + lf.targetType + ").",
				}
			}
		}
		fieldEnum := gql.NewEnum(gql.EnumConfig{Name: tn + "Field", Values: fieldValues, Description: "Properties and 1-hop single-valued FK linked properties of " + name + "."})
		orderBy := gql.NewInputObject(gql.InputObjectConfig{Name: tn + "OrderBy", Fields: gql.InputObjectConfigFieldMap{
			"field":     &gql.InputObjectFieldConfig{Type: gql.NewNonNull(fieldEnum)},
			"direction": &gql.InputObjectFieldConfig{Type: sortDir, DefaultValue: "asc"},
		}})
		page := gql.NewObject(gql.ObjectConfig{Name: tn + "Page", Fields: gql.Fields{
			"data":            &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(obj)))},
			"nextPageToken":   &gql.Field{Type: gql.String},
			"ontologyVersion": &gql.Field{Type: longScalar},
			"visibility":      &gql.Field{Type: gql.String, Description: "none, pushdown or per_object."},
			"scanLimited":     &gql.Field{Type: gql.Boolean},
		}})
		base := lowerFirst(tn)
		for _, f := range []string{base, base + "Search", base + "Aggregate"} {
			if _, dup := query[f]; dup {
				return nil, fmt.Errorf("object type %s: query field %q is already taken", name, f)
			}
		}
		query[base] = &gql.Field{
			Type:        obj,
			Description: "One " + name + " by primary key (null when it does not exist or is not visible to you).",
			Args: gql.FieldConfigArgument{
				"pk":   &gql.ArgumentConfig{Type: gql.NewNonNull(gql.ID)},
				"asOf": &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				pk, _ := p.Args["pk"].(string)
				asOf, _ := p.Args["asOf"].(string)
				var (
					out map[string]any
					err error
				)
				if strings.TrimSpace(asOf) != "" {
					out, err = be.GetObjectAt(p.Context, headersFrom(p.Context), name, pk, asOf)
				} else {
					out, err = be.GetObject(p.Context, headersFrom(p.Context), name, pk)
				}
				if isNotFound(err) {
					return nil, nil
				}
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
		res.listFields[base+"Search"] = true
		query[base+"Search"] = &gql.Field{
			Type:        gql.NewNonNull(page),
			Description: "Search " + name + " objects. where uses the query service filter format.",
			Args: gql.FieldConfigArgument{
				"where":     &gql.ArgumentConfig{Type: jsonScalar},
				"orderBy":   &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(orderBy))},
				"pageSize":  &gql.ArgumentConfig{Type: gql.Int, DefaultValue: defaultPage},
				"pageToken": &gql.ArgumentConfig{Type: gql.String},
				"asOf":      &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{}
				if w := p.Args["where"]; w != nil {
					body["where"] = w
				}
				if ob, ok := p.Args["orderBy"].([]any); ok && len(ob) > 0 {
					body["orderBy"] = ob
				}
				if n, ok := p.Args["pageSize"].(int); ok && n > 0 {
					body["pageSize"] = n
				}
				if tok, ok := p.Args["pageToken"].(string); ok && tok != "" {
					body["pageToken"] = tok
				}
				if asOf, ok := p.Args["asOf"].(string); ok && strings.TrimSpace(asOf) != "" {
					body["asOf"] = strings.TrimSpace(asOf)
				}
				out, err := be.Search(p.Context, headersFrom(p.Context), name, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
		query[base+"Aggregate"] = &gql.Field{
			Type:        gql.NewNonNull(aggResult),
			Description: "Aggregate " + name + " objects (count, sum, avg, min, max, countDistinct, percentile), optionally grouped or bucketed.",
			Args: gql.FieldConfigArgument{
				"where":          &gql.ArgumentConfig{Type: jsonScalar},
				"groupBy":        &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(fieldEnum))},
				"groupByBuckets": &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(groupBucketInput))},
				"metrics":        &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(metricInput))},
				"limit":          &gql.ArgumentConfig{Type: gql.Int},
				"asOf":           &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{}
				if w := p.Args["where"]; w != nil {
					body["where"] = w
				}
				if g, ok := p.Args["groupBy"].([]any); ok && len(g) > 0 {
					body["groupBy"] = g
				}
				if b, ok := p.Args["groupByBuckets"].([]any); ok && len(b) > 0 {
					body["groupByBuckets"] = b
				}
				if ms, ok := p.Args["metrics"].([]any); ok && len(ms) > 0 {
					body["metrics"] = ms
				}
				if n, ok := p.Args["limit"].(int); ok && n > 0 {
					body["limit"] = n
				}
				if asOf, ok := p.Args["asOf"].(string); ok && strings.TrimSpace(asOf) != "" {
					body["asOf"] = strings.TrimSpace(asOf)
				}
				out, err := be.Aggregate(p.Context, headersFrom(p.Context), name, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}

		// OpenSearch full-text, semantic, and hybrid search queries (only exposed when enabled on the type).
		if ot.Search != nil && ot.Search.Enabled {
			hasText := len(ot.Search.TextFields) > 0
			hasVec := len(search.VectorProperties(ot)) > 0
			if hasText || hasVec {
				for _, n := range []string{tn + "SearchHit", tn + "SearchResultPage"} {
					if err := names.take(n, "object type "+name+" search"); err != nil {
						return nil, err
					}
				}
				hitObj := gql.NewObject(gql.ObjectConfig{Name: tn + "SearchHit", Fields: gql.Fields{
					"object":     &gql.Field{Type: gql.NewNonNull(obj), Resolve: func(p gql.ResolveParams) (any, error) { return p.Source, nil }},
					"score":      &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("score")},
					"highlights": &gql.Field{Type: jsonScalar, Resolve: srcField("highlights")},
				}})
				hitPage := gql.NewObject(gql.ObjectConfig{Name: tn + "SearchResultPage", Fields: gql.Fields{
					"data":            &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(hitObj)))},
					"ontologyVersion": &gql.Field{Type: longScalar},
					"visibility":      &gql.Field{Type: gql.String},
				}})
				if hasText {
					qf := base + "TextSearch"
					if _, dup := query[qf]; dup {
						return nil, fmt.Errorf("object type %s: query field %q is already taken", name, qf)
					}
					res.listFields[qf] = true
					query[qf] = &gql.Field{
						Type:        gql.NewNonNull(hitPage),
						Description: "Full-text BM25 search over " + name + " textFields.",
						Args: gql.FieldConfigArgument{
							"query":     &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
							"where":     &gql.ArgumentConfig{Type: jsonScalar},
							"highlight": &gql.ArgumentConfig{Type: gql.Boolean},
							"pageSize":  &gql.ArgumentConfig{Type: gql.Int, DefaultValue: 10},
						},
						Resolve: func(p gql.ResolveParams) (any, error) {
							body := map[string]any{"query": p.Args["query"]}
							if w := p.Args["where"]; w != nil {
								body["where"] = w
							}
							if hl, ok := p.Args["highlight"].(bool); ok && hl {
								body["highlight"] = true
							}
							if n, ok := p.Args["pageSize"].(int); ok && n > 0 {
								body["pageSize"] = n
							}
							out, err := be.TextSearch(p.Context, headersFrom(p.Context), name, body)
							if err != nil {
								return nil, toGraphQLError(err)
							}
							return out, nil
						},
					}
				}
				if hasVec {
					qf := base + "SemanticSearch"
					if _, dup := query[qf]; dup {
						return nil, fmt.Errorf("object type %s: query field %q is already taken", name, qf)
					}
					res.listFields[qf] = true
					query[qf] = &gql.Field{
						Type:        gql.NewNonNull(hitPage),
						Description: "Semantic vector (k-NN) search over " + name + ".",
						Args: gql.FieldConfigArgument{
							"query":     &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
							"where":     &gql.ArgumentConfig{Type: jsonScalar},
							"highlight": &gql.ArgumentConfig{Type: gql.Boolean},
							"k":         &gql.ArgumentConfig{Type: gql.Int, DefaultValue: 10},
						},
						Resolve: func(p gql.ResolveParams) (any, error) {
							body := map[string]any{"query": p.Args["query"]}
							if w := p.Args["where"]; w != nil {
								body["where"] = w
							}
							if hl, ok := p.Args["highlight"].(bool); ok && hl {
								body["highlight"] = true
							}
							if k, ok := p.Args["k"].(int); ok && k > 0 {
								body["k"] = k
							}
							out, err := be.SemanticSearch(p.Context, headersFrom(p.Context), name, body)
							if err != nil {
								return nil, toGraphQLError(err)
							}
							return out, nil
						},
					}
				}
				if hasText && hasVec {
					qf := base + "HybridSearch"
					if _, dup := query[qf]; dup {
						return nil, fmt.Errorf("object type %s: query field %q is already taken", name, qf)
					}
					res.listFields[qf] = true
					query[qf] = &gql.Field{
						Type:        gql.NewNonNull(hitPage),
						Description: "Hybrid full-text + vector RRF search over " + name + ".",
						Args: gql.FieldConfigArgument{
							"query":        &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
							"where":        &gql.ArgumentConfig{Type: jsonScalar},
							"highlight":    &gql.ArgumentConfig{Type: gql.Boolean},
							"pageSize":     &gql.ArgumentConfig{Type: gql.Int, DefaultValue: 10},
							"k":            &gql.ArgumentConfig{Type: gql.Int},
							"textWeight":   &gql.ArgumentConfig{Type: gql.Float},
							"vectorWeight": &gql.ArgumentConfig{Type: gql.Float},
						},
						Resolve: func(p gql.ResolveParams) (any, error) {
							body := map[string]any{"query": p.Args["query"]}
							for _, k := range []string{"where", "textWeight", "vectorWeight"} {
								if v := p.Args[k]; v != nil {
									body[k] = v
								}
							}
							if hl, ok := p.Args["highlight"].(bool); ok && hl {
								body["highlight"] = true
							}
							if n, ok := p.Args["pageSize"].(int); ok && n > 0 {
								body["pageSize"] = n
							}
							if k, ok := p.Args["k"].(int); ok && k > 0 {
								body["k"] = k
							}
							out, err := be.HybridSearch(p.Context, headersFrom(p.Context), name, body)
							if err != nil {
								return nil, toGraphQLError(err)
							}
							return out, nil
						},
					}
				}
			}
		}
	}

	// Interface queries: polymorphic search and aggregate over shared properties, plus a union
	// `object` field for inline fragments on concrete implementing types and polymorphic interface links.
	iobjs := map[string]*gql.Object{}
	for _, iname := range sortedKeys(ont.InterfaceTypes) {
		iname := iname
		it := ont.InterfaceTypes[iname]
		itn := gqlName(iname)
		for _, n := range []string{itn + "Object", itn + "Page", itn + "Field", itn + "OrderBy"} {
			if err := names.take(n, "interface type "+iname); err != nil {
				return nil, err
			}
		}
		var impls []*gql.Object
		for _, tname := range types {
			if ont.ObjectTypes[tname].ImplementsInterface(iname) && objects[tname] != nil {
				impls = append(impls, objects[tname])
			}
		}
		var memberUnion *gql.Union
		if len(impls) > 0 {
			if err := names.take(itn+"Member", "interface type "+iname); err != nil {
				return nil, err
			}
			memberUnion = gql.NewUnion(gql.UnionConfig{
				Name:  itn + "Member",
				Types: impls,
				ResolveType: func(p gql.ResolveTypeParams) *gql.Object {
					src, _ := p.Value.(map[string]any)
					if remoteOnt, _ := src["ontology"].(string); remoteOnt != "" && remoteOnt != ont.APIName {
						return nil
					}
					typ, _ := src["type"].(string)
					return objects[typ]
				},
			})
		}
		baseFields := gql.Fields{
			"ontology": &gql.Field{Type: gql.String, Resolve: srcField("ontology")},
			"type":     &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("type")},
			"pk":       &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
			"rid":      &gql.Field{Type: gql.String, Resolve: srcField("rid")},
			"version":  &gql.Field{Type: longScalar, Resolve: srcField("version")},
			"redacted": &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(gql.String))), Resolve: redacted},
		}
		if memberUnion != nil {
			baseFields["object"] = &gql.Field{
				Type:        memberUnion,
				Description: "Concrete implementing object (use inline fragments such as `... on WorkOrder`).",
				Resolve:     func(p gql.ResolveParams) (any, error) { return p.Source, nil },
			}
		}
		fieldValues := gql.EnumValueConfigMap{}
		for _, pn := range it.PropertyOrder {
			p := it.Properties[pn]
			fname := gqlName(pn)
			if _, clash := baseFields[fname]; clash {
				fname = "prop_" + fname
			}
			baseFields[fname] = &gql.Field{Type: propType(ont, itn, pn, p, names, geoPointObj, mediaReferenceObj), Resolve: propField(pn)}
			if ev := enumValueName(pn); ev != "" {
				fieldValues[ev] = &gql.EnumValueConfig{Value: pn}
			}
		}
		linksCopy := append([]spec.InterfaceLink(nil), it.Links...)
		iobj := gql.NewObject(gql.ObjectConfig{
			Name:        itn + "Object",
			Description: it.DisplayName,
			Fields: gql.FieldsThunk(func() gql.Fields {
				flds := gql.Fields{}
				for k, v := range baseFields {
					flds[k] = v
				}
				for _, il := range linksCopy {
					var targetOut gql.Output
					if strings.HasPrefix(il.Target, "@") {
						targetOut = iobjs[strings.TrimPrefix(il.Target, "@")]
					} else {
						targetOut = objects[il.Target]
					}
					if targetOut == nil {
						continue
					}
					fname := gqlName(il.APIName)
					if _, clash := flds[fname]; clash {
						fname = "link_" + fname
					}
					many := il.Cardinality != spec.CardOne
					if many {
						res.listFields[fname] = true
						flds[fname] = &gql.Field{
							Type:        gql.NewNonNull(gql.NewList(gql.NewNonNull(targetOut))),
							Description: il.Target + " objects linked through interface link " + il.APIName + " (visible to you).",
							Args: gql.FieldConfigArgument{
								"pageSize": &gql.ArgumentConfig{Type: gql.Int, DefaultValue: defaultPage},
								"asOf":     &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
							},
							Resolve: interfaceLinkResolver(be, il.APIName, true),
						}
					} else {
						flds[fname] = &gql.Field{
							Type:        targetOut,
							Description: "The " + il.Target + " linked through interface link " + il.APIName + " (null when none is visible).",
							Args: gql.FieldConfigArgument{
								"asOf": &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
							},
							Resolve: interfaceLinkResolver(be, il.APIName, false),
						}
					}
				}
				return flds
			}),
		})
		iobjs[iname] = iobj
		ipage := gql.NewObject(gql.ObjectConfig{Name: itn + "Page", Fields: gql.Fields{
			"data":            &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(iobj)))},
			"nextPageToken":   &gql.Field{Type: gql.String},
			"ontologyVersion": &gql.Field{Type: longScalar},
			"visibility":      &gql.Field{Type: gql.String},
			"scanLimited":     &gql.Field{Type: gql.Boolean},
		}})
		base := lowerFirst(itn)
		for _, qf := range []string{base + "Search", base + "Aggregate"} {
			if _, dup := query[qf]; dup {
				return nil, fmt.Errorf("interface type %s: query field %q is already taken", iname, qf)
			}
		}
		searchArgs := gql.FieldConfigArgument{
			"where":            &gql.ArgumentConfig{Type: jsonScalar},
			"pageSize":         &gql.ArgumentConfig{Type: gql.Int, DefaultValue: defaultPage},
			"pageToken":        &gql.ArgumentConfig{Type: gql.String},
			"asOf":             &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
			"includeFederated": &gql.ArgumentConfig{Type: gql.Boolean, Description: "Include authorized implementing types across federated ontologies."},
		}
		aggArgs := gql.FieldConfigArgument{
			"where":            &gql.ArgumentConfig{Type: jsonScalar},
			"groupByBuckets":   &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(groupBucketInput))},
			"metrics":          &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(metricInput))},
			"limit":            &gql.ArgumentConfig{Type: gql.Int},
			"asOf":             &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
			"includeFederated": &gql.ArgumentConfig{Type: gql.Boolean, Description: "Include authorized implementing types across federated ontologies."},
		}
		if len(fieldValues) > 0 {
			ifieldEnum := gql.NewEnum(gql.EnumConfig{Name: itn + "Field", Values: fieldValues})
			iorderBy := gql.NewInputObject(gql.InputObjectConfig{Name: itn + "OrderBy", Fields: gql.InputObjectConfigFieldMap{
				"field":     &gql.InputObjectFieldConfig{Type: gql.NewNonNull(ifieldEnum)},
				"direction": &gql.InputObjectFieldConfig{Type: sortDir, DefaultValue: "asc"},
			}})
			searchArgs["orderBy"] = &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(iorderBy))}
			aggArgs["groupBy"] = &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(ifieldEnum))}
		}
		res.listFields[base+"Search"] = true
		query[base+"Search"] = &gql.Field{
			Type:        gql.NewNonNull(ipage),
			Description: "Search across object types implementing interface " + iname + ".",
			Args:        searchArgs,
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{}
				if w := p.Args["where"]; w != nil {
					body["where"] = w
				}
				if ob, ok := p.Args["orderBy"].([]any); ok && len(ob) > 0 {
					body["orderBy"] = ob
				}
				if n, ok := p.Args["pageSize"].(int); ok && n > 0 {
					body["pageSize"] = n
				}
				if tok, ok := p.Args["pageToken"].(string); ok && tok != "" {
					body["pageToken"] = tok
				}
				if asOf, ok := p.Args["asOf"].(string); ok && strings.TrimSpace(asOf) != "" {
					body["asOf"] = strings.TrimSpace(asOf)
				}
				if incFed, ok := p.Args["includeFederated"].(bool); ok && incFed {
					body["includeFederated"] = true
				}
				out, err := be.InterfaceSearch(p.Context, headersFrom(p.Context), iname, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
		query[base+"Aggregate"] = &gql.Field{
			Type:        gql.NewNonNull(aggResult),
			Description: "Aggregate across object types implementing interface " + iname + ".",
			Args:        aggArgs,
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{}
				if w := p.Args["where"]; w != nil {
					body["where"] = w
				}
				if g, ok := p.Args["groupBy"].([]any); ok && len(g) > 0 {
					body["groupBy"] = g
				}
				if b, ok := p.Args["groupByBuckets"].([]any); ok && len(b) > 0 {
					body["groupByBuckets"] = b
				}
				if ms, ok := p.Args["metrics"].([]any); ok && len(ms) > 0 {
					body["metrics"] = ms
				}
				if n, ok := p.Args["limit"].(int); ok && n > 0 {
					body["limit"] = n
				}
				if asOf, ok := p.Args["asOf"].(string); ok && strings.TrimSpace(asOf) != "" {
					body["asOf"] = strings.TrimSpace(asOf)
				}
				if incFed, ok := p.Args["includeFederated"].(bool); ok && incFed {
					body["includeFederated"] = true
				}
				out, err := be.InterfaceAggregate(p.Context, headersFrom(p.Context), iname, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	// Composable ObjectSet queries: multi-hop searchAround, set algebra (union/intersect/subtract),
	// and reusable 24h-TTL handles ({ref: {objectSetId}}).
	var allImpls []*gql.Object
	for _, tname := range types {
		if objects[tname] != nil {
			allImpls = append(allImpls, objects[tname])
		}
	}
	var ontologyUnion *gql.Union
	if len(allImpls) > 0 {
		ontologyUnion = gql.NewUnion(gql.UnionConfig{
			Name:  "OntologyObject",
			Types: allImpls,
			ResolveType: func(p gql.ResolveTypeParams) *gql.Object {
				src, _ := p.Value.(map[string]any)
				typ, _ := src["type"].(string)
				if remoteOnt, _ := src["ontology"].(string); remoteOnt != "" && remoteOnt != ont.APIName {
					return federatedObjects[remoteOnt+"."+typ]
				}
				return objects[typ]
			},
		})
	}
	osOrderBy := gql.NewInputObject(gql.InputObjectConfig{Name: "ObjectSetOrderBy", Fields: gql.InputObjectConfigFieldMap{
		"field":     &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"direction": &gql.InputObjectFieldConfig{Type: sortDir, DefaultValue: "asc"},
	}})
	osObjFields := gql.Fields{
		"ontology":   &gql.Field{Type: gql.String, Resolve: srcField("ontology")},
		"type":       &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("type")},
		"pk":         &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
		"rid":        &gql.Field{Type: gql.String, Resolve: srcField("rid")},
		"version":    &gql.Field{Type: longScalar, Resolve: srcField("version")},
		"properties": &gql.Field{Type: jsonScalar, Resolve: srcField("properties")},
		"redacted":   &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(gql.String))), Resolve: redacted},
	}
	if ontologyUnion != nil {
		osObjFields["object"] = &gql.Field{
			Type:        ontologyUnion,
			Description: "Concrete object (use inline fragments such as `... on WorkOrder`).",
			Resolve:     func(p gql.ResolveParams) (any, error) { return p.Source, nil },
		}
	}
	osObj := gql.NewObject(gql.ObjectConfig{Name: "ObjectSetObject", Fields: osObjFields})
	osPage := gql.NewObject(gql.ObjectConfig{Name: "ObjectSetPage", Fields: gql.Fields{
		"data":            &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(osObj)))},
		"nextPageToken":   &gql.Field{Type: gql.String},
		"ontologyVersion": &gql.Field{Type: longScalar},
		"visibility":      &gql.Field{Type: gql.String},
		"scanLimited":     &gql.Field{Type: gql.Boolean},
	}})
	if _, dup := query["objectSet"]; !dup {
		query["objectSet"] = &gql.Field{
			Type:        jsonScalar,
			Description: "Read a registered 24h-TTL ObjectSet handle by ID (null when missing or expired).",
			Args:        gql.FieldConfigArgument{"id": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.ID)}},
			Resolve: func(p gql.ResolveParams) (any, error) {
				id, _ := p.Args["id"].(string)
				out, err := be.GetObjectSet(p.Context, headersFrom(p.Context), id)
				if err != nil {
					if isNotFound(err) {
						return nil, nil
					}
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := query["objectSetSearch"]; !dup {
		res.listFields["objectSetSearch"] = true
		query["objectSetSearch"] = &gql.Field{
			Type:        gql.NewNonNull(osPage),
			Description: "Search over a composable ObjectSet AST (base, ref, filter, searchAround, narrowTo, union, intersect, subtract).",
			Args: gql.FieldConfigArgument{
				"objectSet": &gql.ArgumentConfig{Type: gql.NewNonNull(jsonScalar)},
				"orderBy":   &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(osOrderBy))},
				"pageSize":  &gql.ArgumentConfig{Type: gql.Int, DefaultValue: defaultPage},
				"pageToken": &gql.ArgumentConfig{Type: gql.String},
				"asOf":      &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{"objectSet": p.Args["objectSet"]}
				if ob, ok := p.Args["orderBy"].([]any); ok && len(ob) > 0 {
					body["orderBy"] = ob
				}
				if n, ok := p.Args["pageSize"].(int); ok && n > 0 {
					body["pageSize"] = n
				}
				if tok, ok := p.Args["pageToken"].(string); ok && tok != "" {
					body["pageToken"] = tok
				}
				if asOf, ok := p.Args["asOf"].(string); ok && strings.TrimSpace(asOf) != "" {
					body["asOf"] = strings.TrimSpace(asOf)
				}
				out, err := be.ObjectSetSearch(p.Context, headersFrom(p.Context), body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := query["objectSetAggregate"]; !dup {
		query["objectSetAggregate"] = &gql.Field{
			Type:        gql.NewNonNull(aggResult),
			Description: "Aggregate over a composable ObjectSet AST.",
			Args: gql.FieldConfigArgument{
				"objectSet":      &gql.ArgumentConfig{Type: gql.NewNonNull(jsonScalar)},
				"groupBy":        &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(gql.String))},
				"groupByBuckets": &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(groupBucketInput))},
				"metrics":        &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(metricInput))},
				"limit":          &gql.ArgumentConfig{Type: gql.Int},
				"asOf":           &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{"objectSet": p.Args["objectSet"]}
				if g, ok := p.Args["groupBy"].([]any); ok && len(g) > 0 {
					body["groupBy"] = g
				}
				if b, ok := p.Args["groupByBuckets"].([]any); ok && len(b) > 0 {
					body["groupByBuckets"] = b
				}
				if ms, ok := p.Args["metrics"].([]any); ok && len(ms) > 0 {
					body["metrics"] = ms
				}
				if n, ok := p.Args["limit"].(int); ok && n > 0 {
					body["limit"] = n
				}
				if asOf, ok := p.Args["asOf"].(string); ok && strings.TrimSpace(asOf) != "" {
					body["asOf"] = strings.TrimSpace(asOf)
				}
				out, err := be.ObjectSetAggregate(p.Context, headersFrom(p.Context), body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	savedOSObj := gql.NewObject(gql.ObjectConfig{Name: "SavedObjectSet", Fields: gql.Fields{
		"objectSetId":      &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("objectSetId")},
		"ontology":         &gql.Field{Type: gql.String, Resolve: srcField("ontology")},
		"name":             &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("name")},
		"description":      &gql.Field{Type: gql.String, Resolve: srcField("description")},
		"tags":             &gql.Field{Type: gql.NewList(gql.NewNonNull(gql.String)), Resolve: srcField("tags")},
		"projectId":        &gql.Field{Type: gql.String, Resolve: srcField("projectId")},
		"kind":             &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("kind")},
		"objectSet":        &gql.Field{Type: jsonScalar, Resolve: srcField("objectSet")},
		"staticTargetType": &gql.Field{Type: gql.String, Resolve: srcField("staticTargetType")},
		"staticPks":        &gql.Field{Type: gql.NewList(gql.NewNonNull(gql.String)), Resolve: srcField("staticPks")},
		"staticCount":      &gql.Field{Type: gql.Int, Resolve: srcField("staticCount")},
		"resultKind":       &gql.Field{Type: gql.String, Resolve: srcField("resultKind")},
		"resultType":       &gql.Field{Type: gql.String, Resolve: srcField("resultType")},
		"visibility":       &gql.Field{Type: gql.String, Resolve: srcField("visibility")},
		"createdBy":        &gql.Field{Type: gql.String, Resolve: srcField("createdBy")},
		"updatedBy":        &gql.Field{Type: gql.String, Resolve: srcField("updatedBy")},
		"createdAt":        &gql.Field{Type: gql.String, Resolve: srcField("createdAt")},
		"updatedAt":        &gql.Field{Type: gql.String, Resolve: srcField("updatedAt")},
		"myRole":           &gql.Field{Type: gql.String, Resolve: srcField("myRole")},
	}})
	if _, dup := query["savedObjectSets"]; !dup {
		query["savedObjectSets"] = &gql.Field{
			Type:        gql.NewNonNull(gql.NewList(gql.NewNonNull(savedOSObj))),
			Description: "List permanent shareable SavedObjectSets visible to the caller.",
			Args: gql.FieldConfigArgument{
				"q":          &gql.ArgumentConfig{Type: gql.String},
				"kind":       &gql.ArgumentConfig{Type: gql.String, Description: "DYNAMIC or STATIC."},
				"visibility": &gql.ArgumentConfig{Type: gql.String, Description: "PRIVATE, SHARED, or ORG."},
				"projectId":  &gql.ArgumentConfig{Type: gql.String},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				qStr, _ := p.Args["q"].(string)
				kind, _ := p.Args["kind"].(string)
				vis, _ := p.Args["visibility"].(string)
				proj, _ := p.Args["projectId"].(string)
				out, err := be.ListSavedObjectSets(p.Context, headersFrom(p.Context), qStr, kind, vis, proj)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				if data, ok := out["data"].([]any); ok {
					return data, nil
				}
				return []any{}, nil
			},
		}
	}
	if _, dup := query["savedObjectSet"]; !dup {
		query["savedObjectSet"] = &gql.Field{
			Type:        savedOSObj,
			Description: "Read one SavedObjectSet by ID (null when missing or not visible).",
			Args:        gql.FieldConfigArgument{"id": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.ID)}},
			Resolve: func(p gql.ResolveParams) (any, error) {
				id, _ := p.Args["id"].(string)
				out, err := be.GetSavedObjectSet(p.Context, headersFrom(p.Context), id)
				if err != nil {
					if isNotFound(err) {
						return nil, nil
					}
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := query["savedObjectSetSearch"]; !dup {
		res.listFields["savedObjectSetSearch"] = true
		query["savedObjectSetSearch"] = &gql.Field{
			Type:        gql.NewNonNull(osPage),
			Description: "Search live objects matching a permanent SavedObjectSet under the caller's permissions.",
			Args: gql.FieldConfigArgument{
				"id":        &gql.ArgumentConfig{Type: gql.NewNonNull(gql.ID)},
				"orderBy":   &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(osOrderBy))},
				"pageSize":  &gql.ArgumentConfig{Type: gql.Int, DefaultValue: defaultPage},
				"pageToken": &gql.ArgumentConfig{Type: gql.String},
				"asOf":      &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				id, _ := p.Args["id"].(string)
				body := map[string]any{}
				if ob, ok := p.Args["orderBy"].([]any); ok && len(ob) > 0 {
					body["orderBy"] = ob
				}
				if n, ok := p.Args["pageSize"].(int); ok && n > 0 {
					body["pageSize"] = n
				}
				if tok, ok := p.Args["pageToken"].(string); ok && tok != "" {
					body["pageToken"] = tok
				}
				if asOf, ok := p.Args["asOf"].(string); ok && strings.TrimSpace(asOf) != "" {
					body["asOf"] = strings.TrimSpace(asOf)
				}
				out, err := be.SavedObjectSetSearch(p.Context, headersFrom(p.Context), id, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := query["savedObjectSetAggregate"]; !dup {
		query["savedObjectSetAggregate"] = &gql.Field{
			Type:        gql.NewNonNull(aggResult),
			Description: "Aggregate objects matching a permanent SavedObjectSet.",
			Args: gql.FieldConfigArgument{
				"id":             &gql.ArgumentConfig{Type: gql.NewNonNull(gql.ID)},
				"groupBy":        &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(gql.String))},
				"groupByBuckets": &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(groupBucketInput))},
				"metrics":        &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(metricInput))},
				"limit":          &gql.ArgumentConfig{Type: gql.Int},
				"asOf":           &gql.ArgumentConfig{Type: gql.String, Description: "RFC 3339 point-in-time timestamp."},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				id, _ := p.Args["id"].(string)
				body := map[string]any{}
				if g, ok := p.Args["groupBy"].([]any); ok && len(g) > 0 {
					body["groupBy"] = g
				}
				if b, ok := p.Args["groupByBuckets"].([]any); ok && len(b) > 0 {
					body["groupByBuckets"] = b
				}
				if ms, ok := p.Args["metrics"].([]any); ok && len(ms) > 0 {
					body["metrics"] = ms
				}
				if n, ok := p.Args["limit"].(int); ok && n > 0 {
					body["limit"] = n
				}
				if asOf, ok := p.Args["asOf"].(string); ok && strings.TrimSpace(asOf) != "" {
					body["asOf"] = strings.TrimSpace(asOf)
				}
				out, err := be.SavedObjectSetAggregate(p.Context, headersFrom(p.Context), id, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	tsRefInput := gql.NewInputObject(gql.InputObjectConfig{Name: "TimeSeriesFormulaRefInput", Fields: gql.InputObjectConfigFieldMap{
		"alias":      &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"objectType": &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"pk":         &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.ID)},
		"property":   &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"interval":   &gql.InputObjectFieldConfig{Type: gql.String},
		"agg":        &gql.InputObjectFieldConfig{Type: gql.String},
	}})
	tsStepInput := gql.NewInputObject(gql.InputObjectConfig{Name: "TimeSeriesFormulaStepInput", Fields: gql.InputObjectConfigFieldMap{
		"output":         &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"op":             &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String), Description: "rollingMean, rollingStd, rollingMin, rollingMax, derivative, cumsum, shift, binaryOp, zscoreAnomaly, detectWindows, convertUnit, or forecast."},
		"input":          &gql.InputObjectFieldConfig{Type: gql.String},
		"left":           &gql.InputObjectFieldConfig{Type: gql.String},
		"right":          &gql.InputObjectFieldConfig{Type: gql.String},
		"binaryOp":       &gql.InputObjectFieldConfig{Type: gql.String, Description: "add, sub, mul, or div."},
		"window":         &gql.InputObjectFieldConfig{Type: gql.Int},
		"shift":          &gql.InputObjectFieldConfig{Type: gql.String},
		"sigma":          &gql.InputObjectFieldConfig{Type: gql.Float},
		"thresholdOp":    &gql.InputObjectFieldConfig{Type: gql.String, Description: "detectWindows: gt, gte, lt, or lte."},
		"thresholdValue": &gql.InputObjectFieldConfig{Type: gql.Float},
		"minDuration":    &gql.InputObjectFieldConfig{Type: gql.String},
		"maxGap":         &gql.InputObjectFieldConfig{Type: gql.String},
		"fromUnit":       &gql.InputObjectFieldConfig{Type: gql.String, Description: "Source physical unit when op is convertUnit."},
		"toUnit":         &gql.InputObjectFieldConfig{Type: gql.String, Description: "Target physical unit when op is convertUnit."},
		"method":         &gql.InputObjectFieldConfig{Type: gql.String, Description: "Forecast method: linear or holt_winters."},
		"forecastMethod": &gql.InputObjectFieldConfig{Type: gql.String, Description: "Alias for method when op is forecast."},
		"horizonSteps":   &gql.InputObjectFieldConfig{Type: gql.Int, Description: "Future prediction steps (1..365) when op is forecast."},
		"periodSteps":    &gql.InputObjectFieldConfig{Type: gql.Int, Description: "Optional seasonal period (>=2) for holt_winters forecast."},
		"damping":        &gql.InputObjectFieldConfig{Type: gql.Float, Description: "Optional trend damping factor in (0, 1]."},
		"alpha":          &gql.InputObjectFieldConfig{Type: gql.Float},
		"beta":           &gql.InputObjectFieldConfig{Type: gql.Float},
		"gamma":          &gql.InputObjectFieldConfig{Type: gql.Float},
	}})
	tsFormulaPoint := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesFormulaPoint", Fields: gql.Fields{
		"ts":        &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("ts")},
		"value":     &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("value")},
		"mean":      &gql.Field{Type: gql.Float, Resolve: srcField("mean")},
		"upperBand": &gql.Field{Type: gql.Float, Resolve: srcField("upperBand")},
		"lowerBand": &gql.Field{Type: gql.Float, Resolve: srcField("lowerBand")},
		"zscore":    &gql.Field{Type: gql.Float, Resolve: srcField("zscore")},
		"anomaly":   &gql.Field{Type: gql.Boolean, Resolve: srcField("anomaly")},
		"forecast":  &gql.Field{Type: gql.Boolean, Resolve: srcField("forecast")},
		"lower80":   &gql.Field{Type: gql.Float, Resolve: srcField("lower80")},
		"upper80":   &gql.Field{Type: gql.Float, Resolve: srcField("upper80")},
		"lower95":   &gql.Field{Type: gql.Float, Resolve: srcField("lower95")},
		"upper95":   &gql.Field{Type: gql.Float, Resolve: srcField("upper95")},
	}})
	tsWindow := gql.NewObject(gql.ObjectConfig{Name: "TimeWindow", Fields: gql.Fields{
		"start":           &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("start")},
		"end":             &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("end")},
		"durationSeconds": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("durationSeconds")},
		"pointCount":      &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("pointCount")},
		"peakValue":       &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("peakValue")},
		"meanValue":       &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("meanValue")},
		"ongoing":         &gql.Field{Type: gql.NewNonNull(gql.Boolean), Resolve: srcField("ongoing")},
		"objectType":      &gql.Field{Type: gql.String, Resolve: srcField("objectType")},
		"pk":              &gql.Field{Type: gql.ID, Resolve: srcField("pk")},
	}})
	tsFormulaSeries := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesFormulaSeries", Fields: gql.Fields{
		"alias":            &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("alias")},
		"op":               &gql.Field{Type: gql.String, Resolve: srcField("op")},
		"unit":             &gql.Field{Type: gql.String, Resolve: srcField("unit")},
		"anomalyCount":     &gql.Field{Type: gql.Int, Resolve: srcField("anomalyCount")},
		"points":           &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(tsFormulaPoint))), Resolve: srcField("points")},
		"windows":          &gql.Field{Type: gql.NewList(gql.NewNonNull(tsWindow)), Resolve: srcField("windows")},
		"windowsTruncated": &gql.Field{Type: gql.Boolean, Resolve: srcField("windowsTruncated")},
	}})
	tsFormulaResult := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesFormulaResult", Fields: gql.Fields{
		"ontologyVersion": &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"series":          &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(tsFormulaSeries))), Resolve: srcField("series")},
	}})
	tsRollupBucket := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesRollupBucket", Fields: gql.Fields{
		"ts":      &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("ts")},
		"count":   &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("count")},
		"metrics": &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("metrics")},
	}})
	tsRollupGroup := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesRollupGroup", Fields: gql.Fields{
		"groupKey":         &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("groupKey")},
		"groupValue":       &gql.Field{Type: jsonScalar, Resolve: srcField("groupValue")},
		"objectCount":      &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("objectCount")},
		"seriesWithData":   &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("seriesWithData")},
		"emptySeriesCount": &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("emptySeriesCount")},
		"buckets":          &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(tsRollupBucket))), Resolve: srcField("buckets")},
		"truncated":        &gql.Field{Type: gql.Boolean, Resolve: srcField("truncated")},
	}})
	tsRollupResult := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesRollupResult", Fields: gql.Fields{
		"objectType":       &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"property":         &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("property")},
		"source":           &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("source")},
		"unit":             &gql.Field{Type: gql.String, Resolve: srcField("unit")},
		"interval":         &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("interval")},
		"perObjectAgg":     &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("perObjectAgg")},
		"fleetMetrics":     &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(gql.String))), Resolve: srcField("fleetMetrics")},
		"groupBy":          &gql.Field{Type: gql.String, Resolve: srcField("groupBy")},
		"evaluatedObjects": &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("evaluatedObjects")},
		"seriesWithData":   &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("seriesWithData")},
		"emptySeriesCount": &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("emptySeriesCount")},
		"ontologyVersion":  &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"buckets":          &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(tsRollupBucket))), Resolve: srcField("buckets")},
		"groups":           &gql.Field{Type: gql.NewList(gql.NewNonNull(tsRollupGroup)), Resolve: srcField("groups")},
		"truncated":        &gql.Field{Type: gql.Boolean, Resolve: srcField("truncated")},
	}})
	if _, dup := query["timeseriesFormula"]; !dup {
		query["timeseriesFormula"] = &gql.Field{
			Type:        gql.NewNonNull(tsFormulaResult),
			Description: "Evaluate a deterministic multi-step timeseries formula pipeline over authorized timeseries inputs.",
			Args: gql.FieldConfigArgument{
				"series": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(tsRefInput)))},
				"steps":  &gql.ArgumentConfig{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(tsStepInput)))},
				"from":   &gql.ArgumentConfig{Type: gql.String},
				"to":     &gql.ArgumentConfig{Type: gql.String},
				"limit":  &gql.ArgumentConfig{Type: gql.Int},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{
					"series": p.Args["series"],
					"steps":  p.Args["steps"],
				}
				if from, ok := p.Args["from"].(string); ok && from != "" {
					body["from"] = from
				}
				if to, ok := p.Args["to"].(string); ok && to != "" {
					body["to"] = to
				}
				if lim, ok := p.Args["limit"].(int); ok && lim > 0 {
					body["limit"] = lim
				}
				out, err := be.TimeSeriesFormula(p.Context, headersFrom(p.Context), body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := query["timeSeriesRollup"]; !dup {
		query["timeSeriesRollup"] = &gql.Field{
			Type:        gql.NewNonNull(tsRollupResult),
			Description: "Compute zero-persistence federated fleet timeseries percentiles and optional groupBy cohort curves over an authorized ObjectSet (<= 200 visible objects).",
			Args: gql.FieldConfigArgument{
				"objectSet":    &gql.ArgumentConfig{Type: gql.NewNonNull(jsonScalar)},
				"property":     &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"from":         &gql.ArgumentConfig{Type: gql.String},
				"to":           &gql.ArgumentConfig{Type: gql.String},
				"interval":     &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"perObjectAgg": &gql.ArgumentConfig{Type: gql.String},
				"fleetMetrics": &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(gql.String))},
				"groupBy":      &gql.ArgumentConfig{Type: gql.String},
				"limit":        &gql.ArgumentConfig{Type: gql.Int},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{
					"objectSet": p.Args["objectSet"],
					"property":  p.Args["property"],
					"interval":  p.Args["interval"],
				}
				if from, ok := p.Args["from"].(string); ok && from != "" {
					body["from"] = from
				}
				if to, ok := p.Args["to"].(string); ok && to != "" {
					body["to"] = to
				}
				if agg, ok := p.Args["perObjectAgg"].(string); ok && agg != "" {
					body["perObjectAgg"] = agg
				}
				if fm, ok := p.Args["fleetMetrics"].([]any); ok && len(fm) > 0 {
					body["fleetMetrics"] = fm
				}
				if gb, ok := p.Args["groupBy"].(string); ok && gb != "" {
					body["groupBy"] = gb
				}
				if lim, ok := p.Args["limit"].(int); ok && lim > 0 {
					body["limit"] = lim
				}
				out, err := be.TimeSeriesRollup(p.Context, headersFrom(p.Context), body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	tsBatchItemInput := gql.NewInputObject(gql.InputObjectConfig{Name: "TimeSeriesBatchItemInput", Fields: gql.InputObjectConfigFieldMap{
		"objectType": &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"pk":         &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"property":   &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"from":       &gql.InputObjectFieldConfig{Type: gql.String},
		"to":         &gql.InputObjectFieldConfig{Type: gql.String},
		"interval":   &gql.InputObjectFieldConfig{Type: gql.String},
		"agg":        &gql.InputObjectFieldConfig{Type: gql.String},
		"limit":      &gql.InputObjectFieldConfig{Type: gql.Int},
	}})
	tsBatchPoint := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesBatchPoint", Fields: gql.Fields{
		"ts":      &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("ts")},
		"value":   &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("value")},
		"quality": &gql.Field{Type: gql.String, Resolve: srcField("quality")},
	}})
	tsBatchItem := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesBatchPointsItem", Fields: gql.Fields{
		"objectType": &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"pk":         &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("pk")},
		"property":   &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("property")},
		"seriesId":   &gql.Field{Type: gql.String, Resolve: srcField("seriesId")},
		"source":     &gql.Field{Type: gql.String, Resolve: srcField("source")},
		"unit":       &gql.Field{Type: gql.String, Resolve: srcField("unit")},
		"dimension":  &gql.Field{Type: gql.String, Resolve: srcField("dimension")},
		"interval":   &gql.Field{Type: gql.String, Resolve: srcField("interval")},
		"agg":        &gql.Field{Type: gql.String, Resolve: srcField("agg")},
		"points":     &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(tsBatchPoint))), Resolve: srcField("points")},
		"truncated":  &gql.Field{Type: gql.Boolean, Resolve: srcField("truncated")},
		"errorCode":  &gql.Field{Type: gql.String, Resolve: srcField("errorCode")},
		"error":      &gql.Field{Type: gql.String, Resolve: srcField("error")},
	}})
	tsBatchResult := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesBatchPointsResult", Fields: gql.Fields{
		"ontologyVersion": &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("ontologyVersion")},
		"results":         &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(tsBatchItem))), Resolve: srcField("results")},
	}})
	if _, dup := query["batchTimeSeriesPoints"]; !dup {
		query["batchTimeSeriesPoints"] = &gql.Field{
			Type:        gql.NewNonNull(tsBatchResult),
			Description: "Vectorized batch retrieval of up to 100 authorized object timeseries properties.",
			Args: gql.FieldConfigArgument{
				"items":    &gql.ArgumentConfig{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(tsBatchItemInput)))},
				"from":     &gql.ArgumentConfig{Type: gql.String},
				"to":       &gql.ArgumentConfig{Type: gql.String},
				"interval": &gql.ArgumentConfig{Type: gql.String},
				"agg":      &gql.ArgumentConfig{Type: gql.String},
				"limit":    &gql.ArgumentConfig{Type: gql.Int},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{"items": p.Args["items"]}
				if v, ok := p.Args["from"].(string); ok && v != "" {
					body["from"] = v
				}
				if v, ok := p.Args["to"].(string); ok && v != "" {
					body["to"] = v
				}
				if v, ok := p.Args["interval"].(string); ok && v != "" {
					body["interval"] = v
				}
				if v, ok := p.Args["agg"].(string); ok && v != "" {
					body["agg"] = v
				}
				if lim, ok := p.Args["limit"].(int); ok && lim > 0 {
					body["limit"] = lim
				}
				out, err := be.BatchTimeSeriesPoints(p.Context, headersFrom(p.Context), body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	objectSuggestionObj := gql.NewObject(gql.ObjectConfig{Name: "ObjectSuggestion", Fields: gql.Fields{
		"objectType":   &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"pk":           &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("pk")},
		"rid":          &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("rid")},
		"title":        &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("title")},
		"subtitle":     &gql.Field{Type: gql.String, Resolve: srcField("subtitle")},
		"matchedField": &gql.Field{Type: gql.String, Resolve: srcField("matchedField")},
		"score":        &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("score")},
		"markings":     &gql.Field{Type: gql.NewList(gql.NewNonNull(gql.String)), Resolve: srcField("markings")},
	}})
	suggestObjectsResult := gql.NewObject(gql.ObjectConfig{Name: "SuggestObjectsResult", Fields: gql.Fields{
		"ontologyVersion": &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("ontologyVersion")},
		"suggestions":     &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(objectSuggestionObj))), Resolve: srcField("suggestions")},
	}})
	if _, dup := query["suggestObjects"]; !dup {
		query["suggestObjects"] = &gql.Field{
			Type:        gql.NewNonNull(suggestObjectsResult),
			Description: "Security-trimmed prefix and fuzzy autocomplete across authorized ObjectTypes or an InterfaceType.",
			Args: gql.FieldConfigArgument{
				"prefix":        &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"objectType":    &gql.ArgumentConfig{Type: gql.String},
				"objectTypes":   &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(gql.String))},
				"interfaceType": &gql.ArgumentConfig{Type: gql.String},
				"where":         &gql.ArgumentConfig{Type: jsonScalar},
				"fuzzy":         &gql.ArgumentConfig{Type: gql.Boolean},
				"limit":         &gql.ArgumentConfig{Type: gql.Int},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				typ, _ := p.Args["objectType"].(string)
				body := map[string]any{"prefix": p.Args["prefix"]}
				if v, ok := p.Args["objectTypes"].([]any); ok && len(v) > 0 {
					body["objectTypes"] = v
				}
				if v, ok := p.Args["interfaceType"].(string); ok && v != "" {
					body["interfaceType"] = v
				}
				if v, ok := p.Args["where"]; ok && v != nil {
					body["where"] = v
				}
				if v, ok := p.Args["fuzzy"].(bool); ok {
					body["fuzzy"] = v
				}
				if lim, ok := p.Args["limit"].(int); ok && lim > 0 {
					body["limit"] = lim
				}
				out, err := be.SuggestObjects(p.Context, headersFrom(p.Context), typ, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	tsLagCorrObj := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesLagCorrelation", Fields: gql.Fields{
		"lagSteps":         &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("lagSteps")},
		"lagOffsetSeconds": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("lagOffsetSeconds")},
		"overlapCount":     &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("overlapCount")},
		"pearson":          &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("pearson")},
		"spearman":         &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("spearman")},
	}})
	tsCorrelateResultObj := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesCorrelateResult", Fields: gql.Fields{
		"ontologyVersion":     &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"interval":            &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("interval")},
		"stepIntervalSeconds": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("stepIntervalSeconds")},
		"alignedPointCount":   &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("alignedPointCount")},
		"maxLagSteps":         &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("maxLagSteps")},
		"bestPearsonLag":      &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("bestPearsonLag")},
		"bestPearson":         &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("bestPearson")},
		"bestSpearmanLag":     &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("bestSpearmanLag")},
		"bestSpearman":        &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("bestSpearman")},
		"lags":                &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(tsLagCorrObj))), Resolve: srcField("lags")},
	}})
	if _, dup := query["timeseriesCorrelate"]; !dup {
		query["timeseriesCorrelate"] = &gql.Field{
			Type:        gql.NewNonNull(tsCorrelateResultObj),
			Description: "Compute Pearson and Spearman cross-correlation across [-maxLagSteps, +maxLagSteps] for two authorized timeseries.",
			Args: gql.FieldConfigArgument{
				"left":        &gql.ArgumentConfig{Type: gql.NewNonNull(tsRefInput)},
				"right":       &gql.ArgumentConfig{Type: gql.NewNonNull(tsRefInput)},
				"from":        &gql.ArgumentConfig{Type: gql.String},
				"to":          &gql.ArgumentConfig{Type: gql.String},
				"interval":    &gql.ArgumentConfig{Type: gql.String},
				"agg":         &gql.ArgumentConfig{Type: gql.String},
				"maxLagSteps": &gql.ArgumentConfig{Type: gql.Int},
				"limit":       &gql.ArgumentConfig{Type: gql.Int},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{"left": p.Args["left"], "right": p.Args["right"]}
				for _, k := range []string{"from", "to", "interval", "agg", "maxLagSteps", "limit"} {
					if v := p.Args[k]; v != nil {
						body[k] = v
					}
				}
				out, err := be.TimeSeriesCorrelate(p.Context, headersFrom(p.Context), body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	tsOverlayEventObj := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesOverlayEvent", Fields: gql.Fields{
		"ts":         &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("ts")},
		"kind":       &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("kind")},
		"objectType": &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"pk":         &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
		"property":   &gql.Field{Type: gql.String, Resolve: srcField("property")},
		"fromValue":  &gql.Field{Type: jsonScalar, Resolve: srcField("fromValue")},
		"toValue":    &gql.Field{Type: jsonScalar, Resolve: srcField("toValue")},
		"actionType": &gql.Field{Type: gql.String, Resolve: srcField("actionType")},
		"actionRid":  &gql.Field{Type: gql.String, Resolve: srcField("actionRid")},
		"actor":      &gql.Field{Type: gql.String, Resolve: srcField("actor")},
		"summary":    &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("summary")},
	}})
	tsOverlayResultObj := gql.NewObject(gql.ObjectConfig{Name: "TimeSeriesEventsOverlayResult", Fields: gql.Fields{
		"objectType":      &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"pk":              &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
		"from":            &gql.Field{Type: gql.String, Resolve: srcField("from")},
		"to":              &gql.Field{Type: gql.String, Resolve: srcField("to")},
		"ontologyVersion": &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"events":          &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(tsOverlayEventObj))), Resolve: srcField("events")},
	}})
	if _, dup := query["timeseriesEventsOverlay"]; !dup {
		query["timeseriesEventsOverlay"] = &gql.Field{
			Type:        gql.NewNonNull(tsOverlayResultObj),
			Description: "Extract security-trimmed ontology state transitions and executed action markers over a time window.",
			Args: gql.FieldConfigArgument{
				"objectType":     &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"pk":             &gql.ArgumentConfig{Type: gql.NewNonNull(gql.ID)},
				"from":           &gql.ArgumentConfig{Type: gql.String},
				"to":             &gql.ArgumentConfig{Type: gql.String},
				"properties":     &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(gql.String))},
				"includeActions": &gql.ArgumentConfig{Type: gql.Boolean},
				"limit":          &gql.ArgumentConfig{Type: gql.Int},
				"scenarioId":     &gql.ArgumentConfig{Type: gql.String},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{"objectType": p.Args["objectType"], "pk": p.Args["pk"]}
				for _, k := range []string{"from", "to", "properties", "includeActions", "limit"} {
					if v := p.Args[k]; v != nil {
						body[k] = v
					}
				}
				sc, _ := p.Args["scenarioId"].(string)
				out, err := be.TimeSeriesEventsOverlay(p.Context, headersFrom(p.Context), body, sc)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	graphNodeRefInput := gql.NewInputObject(gql.InputObjectConfig{Name: "GraphNodeRefInput", Fields: gql.InputObjectConfigFieldMap{
		"objectType": &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"pk":         &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.ID)},
	}})
	graphNodeRefObj := gql.NewObject(gql.ObjectConfig{Name: "GraphNodeRef", Fields: gql.Fields{
		"objectType": &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"pk":         &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
	}})
	graphNodeMetricsObj := gql.NewObject(gql.ObjectConfig{Name: "GraphNodeMetrics", Fields: gql.Fields{
		"objectType":          &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"pk":                  &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
		"title":               &gql.Field{Type: gql.String, Resolve: srcField("title")},
		"hop":                 &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("hop")},
		"inDegree":            &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("inDegree")},
		"outDegree":           &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("outDegree")},
		"totalDegree":         &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("totalDegree")},
		"degreeDelta":         &gql.Field{Type: gql.Int, Resolve: srcField("degreeDelta")},
		"pageRank":            &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("pageRank")},
		"pageRankDelta":       &gql.Field{Type: gql.Float, Resolve: srcField("pageRankDelta")},
		"betweenness":         &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("betweenness")},
		"betweennessDelta":    &gql.Field{Type: gql.Float, Resolve: srcField("betweennessDelta")},
		"componentId":         &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("componentId")},
		"componentSize":       &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("componentSize")},
		"baselineComponentId": &gql.Field{Type: gql.Int, Resolve: srcField("baselineComponentId")},
	}})
	graphComponentSummaryObj := gql.NewObject(gql.ObjectConfig{Name: "GraphComponentSummary", Fields: gql.Fields{
		"componentId": &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("componentId")},
		"size":        &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("size")},
		"sampleNodes": &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(graphNodeRefObj))), Resolve: srcField("sampleNodes")},
	}})
	graphAnalyticsResultObj := gql.NewObject(gql.ObjectConfig{Name: "GraphAnalyticsResult", Fields: gql.Fields{
		"ontologyVersion":        &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"scenarioId":             &gql.Field{Type: gql.String, Resolve: srcField("scenarioId")},
		"algorithms":             &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(gql.String))), Resolve: srcField("algorithms")},
		"nodeCount":              &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("nodeCount")},
		"edgeCount":              &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("edgeCount")},
		"componentCount":         &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("componentCount")},
		"baselineComponentCount": &gql.Field{Type: gql.Int, Resolve: srcField("baselineComponentCount")},
		"componentSplitDelta":    &gql.Field{Type: gql.Int, Resolve: srcField("componentSplitDelta")},
		"removedNodes":           &gql.Field{Type: gql.NewList(gql.NewNonNull(graphNodeRefObj)), Resolve: srcField("removedNodes")},
		"nodes":                  &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(graphNodeMetricsObj))), Resolve: srcField("nodes")},
		"components":             &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(graphComponentSummaryObj))), Resolve: srcField("components")},
		"edges":                  &gql.Field{Type: jsonScalar, Resolve: srcField("edges")},
	}})
	if _, dup := query["graphAnalytics"]; !dup {
		query["graphAnalytics"] = &gql.Field{
			Type:        gql.NewNonNull(graphAnalyticsResultObj),
			Description: "Run security-trimmed subgraph topology algorithms (PageRank, degree, Brandes betweenness, weakly connected components) with optional CoW Scenario delta comparison.",
			Args: gql.FieldConfigArgument{
				"seeds":           &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(graphNodeRefInput))},
				"objectSet":       &gql.ArgumentConfig{Type: jsonScalar},
				"linkTypes":       &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(gql.String))},
				"maxHops":         &gql.ArgumentConfig{Type: gql.Int},
				"algorithms":      &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(gql.String))},
				"directed":        &gql.ArgumentConfig{Type: gql.Boolean},
				"dampingFactor":   &gql.ArgumentConfig{Type: gql.Float},
				"compareBaseline": &gql.ArgumentConfig{Type: gql.Boolean},
				"includeEdges":    &gql.ArgumentConfig{Type: gql.Boolean},
				"scenarioId":      &gql.ArgumentConfig{Type: gql.String},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{}
				for _, k := range []string{"seeds", "objectSet", "linkTypes", "maxHops", "algorithms", "directed", "dampingFactor", "compareBaseline", "includeEdges"} {
					if v := p.Args[k]; v != nil {
						body[k] = v
					}
				}
				sc, _ := p.Args["scenarioId"].(string)
				out, err := be.GraphAnalytics(p.Context, headersFrom(p.Context), body, sc)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	graphMotifHopInput := gql.NewInputObject(gql.InputObjectConfig{Name: "GraphMotifHopInput", Fields: gql.InputObjectConfigFieldMap{
		"fromType":  &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"link":      &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"direction": &gql.InputObjectFieldConfig{Type: gql.String},
		"toType":    &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"nodeWhere": &gql.InputObjectFieldConfig{Type: jsonScalar},
		"edgeWhere": &gql.InputObjectFieldConfig{Type: jsonScalar},
	}})
	graphMotifMatchObj := gql.NewObject(gql.ObjectConfig{Name: "GraphMotifMatch", Fields: gql.Fields{
		"nodes": &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("nodes")},
		"edges": &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("edges")},
	}})
	graphMotifResultObj := gql.NewObject(gql.ObjectConfig{Name: "GraphMotifResult", Fields: gql.Fields{
		"ontologyVersion": &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"scenarioId":      &gql.Field{Type: gql.String, Resolve: srcField("scenarioId")},
		"matchCount":      &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("matchCount")},
		"truncated":       &gql.Field{Type: gql.Boolean, Resolve: srcField("truncated")},
		"exploredNodes":   &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("exploredNodes")},
		"exploredEdges":   &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("exploredEdges")},
		"paths":           &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(graphMotifMatchObj))), Resolve: srcField("paths")},
	}})
	if _, dup := query["graphMotifs"]; !dup {
		query["graphMotifs"] = &gql.Field{
			Type:        gql.NewNonNull(graphMotifResultObj),
			Description: "Find all security-trimmed multi-hop instance paths matching an ordered typed graph motif (1..5 hops).",
			Args: gql.FieldConfigArgument{
				"seeds":       &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(graphNodeRefInput))},
				"objectSet":   &gql.ArgumentConfig{Type: jsonScalar},
				"startWhere":  &gql.ArgumentConfig{Type: jsonScalar},
				"hops":        &gql.ArgumentConfig{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(graphMotifHopInput)))},
				"allowCycles": &gql.ArgumentConfig{Type: gql.Boolean},
				"limit":       &gql.ArgumentConfig{Type: gql.Int},
				"scenarioId":  &gql.ArgumentConfig{Type: gql.String},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{"hops": p.Args["hops"]}
				for _, k := range []string{"seeds", "objectSet", "startWhere", "allowCycles", "limit"} {
					if v := p.Args[k]; v != nil {
						body[k] = v
					}
				}
				sc, _ := p.Args["scenarioId"].(string)
				out, err := be.GraphMotifs(p.Context, headersFrom(p.Context), body, sc)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	ctxCitation := gql.NewObject(gql.ObjectConfig{Name: "ContextCitation", Fields: gql.Fields{
		"rid":   &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("rid")},
		"type":  &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("type")},
		"pk":    &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
		"hop":   &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("hop")},
		"title": &gql.Field{Type: gql.String, Resolve: srcField("title")},
	}})
	ctxResult := gql.NewObject(gql.ObjectConfig{Name: "ContextResult", Fields: gql.Fields{
		"nodes":           &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("nodes")},
		"edges":           &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("edges")},
		"citations":       &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(ctxCitation))), Resolve: srcField("citations")},
		"markdown":        &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("markdown")},
		"usedTokens":      &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("usedTokens")},
		"maxTokens":       &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("maxTokens")},
		"truncated":       &gql.Field{Type: gql.NewNonNull(gql.Boolean), Resolve: srcField("truncated")},
		"ontologyVersion": &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
	}})
	if _, dup := query["objectsContext"]; !dup {
		query["objectsContext"] = &gql.Field{
			Type:        gql.NewNonNull(ctxResult),
			Description: "Assemble a deterministic, permission-filtered, token-budgeted subgraph around anchor objects.",
			Args: gql.FieldConfigArgument{
				"seeds":              &gql.ArgumentConfig{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(ifaceRefInput)))},
				"maxHops":            &gql.ArgumentConfig{Type: gql.Int},
				"maxTokens":          &gql.ArgumentConfig{Type: gql.Int},
				"maxObjects":         &gql.ArgumentConfig{Type: gql.Int},
				"includeLogs":        &gql.ArgumentConfig{Type: gql.Boolean},
				"includeAttachments": &gql.ArgumentConfig{Type: gql.Boolean},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{"seeds": p.Args["seeds"]}
				for _, k := range []string{"maxHops", "maxTokens", "maxObjects", "includeLogs", "includeAttachments"} {
					if v := p.Args[k]; v != nil {
						body[k] = v
					}
				}
				out, err := be.ObjectsContext(p.Context, headersFrom(p.Context), body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	processFlowNodeObj := gql.NewObject(gql.ObjectConfig{Name: "ProcessFlowNode", Description: "Process mining state metrics (WIP, dwell percentiles, SLA breaches).", Fields: gql.Fields{
		"state":           &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("state")},
		"enteredCount":    &gql.Field{Type: gql.NewNonNull(longScalar), Resolve: srcField("enteredCount")},
		"currentWipCount": &gql.Field{Type: gql.NewNonNull(longScalar), Resolve: srcField("currentWipCount")},
		"avgDwellSeconds": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("avgDwellSeconds")},
		"p50DwellSeconds": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("p50DwellSeconds")},
		"p90DwellSeconds": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("p90DwellSeconds")},
		"p95DwellSeconds": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("p95DwellSeconds")},
		"slaBreachCount":  &gql.Field{Type: gql.NewNonNull(longScalar), Resolve: srcField("slaBreachCount")},
		"slaBreachRate":   &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("slaBreachRate")},
		"isTerminal":      &gql.Field{Type: gql.NewNonNull(gql.Boolean), Resolve: srcField("isTerminal")},
	}})
	processFlowEdgeObj := gql.NewObject(gql.ObjectConfig{Name: "ProcessFlowEdge", Description: "Directed state transition edge with dynamic rework and cross-object handoff detection.", Fields: gql.Fields{
		"fromState":               &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("fromState")},
		"toState":                 &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("toState")},
		"count":                   &gql.Field{Type: gql.NewNonNull(longScalar), Resolve: srcField("count")},
		"ratio":                   &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("ratio")},
		"medianTransitionSeconds": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("medianTransitionSeconds")},
		"isRework":                &gql.Field{Type: gql.NewNonNull(gql.Boolean), Resolve: srcField("isRework")},
		"isCrossObject":           &gql.Field{Type: gql.Boolean, Resolve: srcField("isCrossObject")},
	}})
	processFlowVariantObj := gql.NewObject(gql.ObjectConfig{Name: "ProcessFlowVariant", Description: "Frequent end-to-end state path variant with sample visible primary keys.", Fields: gql.Fields{
		"path":                  &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(gql.String))), Resolve: srcField("path")},
		"caseCount":             &gql.Field{Type: gql.NewNonNull(longScalar), Resolve: srcField("caseCount")},
		"share":                 &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("share")},
		"medianEndToEndSeconds": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("medianEndToEndSeconds")},
		"samplePks":             &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(gql.String))), Resolve: srcField("samplePks")},
	}})
	processStageFunnelObj := gql.NewObject(gql.ObjectConfig{Name: "ProcessStageFunnelStep", Description: "Interlinked multi-object process funnel conversion and handoff wait percentiles.", Fields: gql.Fields{
		"stageIndex":               &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("stageIndex")},
		"objectType":               &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"stateProperty":            &gql.Field{Type: gql.String, Resolve: srcField("stateProperty")},
		"linkFromPrev":             &gql.Field{Type: gql.String, Resolve: srcField("linkFromPrev")},
		"reachedCases":             &gql.Field{Type: gql.NewNonNull(longScalar), Resolve: srcField("reachedCases")},
		"conversionFromStart":      &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("conversionFromStart")},
		"conversionFromPrev":       &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("conversionFromPrev")},
		"medianHandoffWaitSeconds": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("medianHandoffWaitSeconds")},
		"p90HandoffWaitSeconds":    &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("p90HandoffWaitSeconds")},
		"p95HandoffWaitSeconds":    &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("p95HandoffWaitSeconds")},
		"medianStageDwellSeconds":  &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("medianStageDwellSeconds")},
	}})
	processRootCauseObj := gql.NewObject(gql.ObjectConfig{Name: "ProcessRootCauseAttribution", Description: "Root-cause Lift Ratio ranking for slow or non-compliant process variants.", Fields: gql.Fields{
		"dimension":             &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("dimension")},
		"value":                 &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("value")},
		"supportCount":          &gql.Field{Type: gql.NewNonNull(longScalar), Resolve: srcField("supportCount")},
		"supportShare":          &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("supportShare")},
		"violatedCount":         &gql.Field{Type: gql.NewNonNull(longScalar), Resolve: srcField("violatedCount")},
		"violationRate":         &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("violationRate")},
		"baselineViolationRate": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("baselineViolationRate")},
		"liftRatio":             &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("liftRatio")},
		"medianCycleSeconds":    &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("medianCycleSeconds")},
	}})
	processStageInput := gql.NewInputObject(gql.InputObjectConfig{Name: "ProcessStageSpecInput", Fields: gql.InputObjectConfigFieldMap{
		"objectType":     &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String)},
		"stateProperty":  &gql.InputObjectFieldConfig{Type: gql.String},
		"linkFromPrev":   &gql.InputObjectFieldConfig{Type: gql.String},
		"terminalStates": &gql.InputObjectFieldConfig{Type: gql.NewList(gql.NewNonNull(gql.String))},
	}})
	processFlowSummaryObj := gql.NewObject(gql.ObjectConfig{Name: "ProcessFlowSummary", Description: "Top-level process throughput, cycle time percentiles, and rework rate summary.", Fields: gql.Fields{
		"totalCases":         &gql.Field{Type: gql.NewNonNull(longScalar), Resolve: srcField("totalCases")},
		"totalTransitions":   &gql.Field{Type: gql.NewNonNull(longScalar), Resolve: srcField("totalTransitions")},
		"reworkRate":         &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("reworkRate")},
		"medianCycleSeconds": &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("medianCycleSeconds")},
		"p50CycleSeconds":    &gql.Field{Type: gql.Float, Resolve: srcField("p50CycleSeconds")},
		"p90CycleSeconds":    &gql.Field{Type: gql.Float, Resolve: srcField("p90CycleSeconds")},
		"p95CycleSeconds":    &gql.Field{Type: gql.Float, Resolve: srcField("p95CycleSeconds")},
		"violatedCases":      &gql.Field{Type: longScalar, Resolve: srcField("violatedCases")},
		"violationRate":      &gql.Field{Type: gql.Float, Resolve: srcField("violationRate")},
		"scenarioId":         &gql.Field{Type: gql.String, Resolve: srcField("scenarioId")},
	}})
	processFlowResultObj := gql.NewObject(gql.ObjectConfig{Name: "ProcessFlowResult", Description: "State-machine and interlinked multi-object process mining analysis result.", Fields: gql.Fields{
		"objectType":            &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"stateProperty":         &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("stateProperty")},
		"from":                  &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("from")},
		"to":                    &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("to")},
		"slaThresholdSeconds":   &gql.Field{Type: gql.Float, Resolve: srcField("slaThresholdSeconds")},
		"nodes":                 &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(processFlowNodeObj))), Resolve: srcField("nodes")},
		"edges":                 &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(processFlowEdgeObj))), Resolve: srcField("edges")},
		"topVariants":           &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(processFlowVariantObj))), Resolve: srcField("topVariants")},
		"stageFunnel":           &gql.Field{Type: gql.NewList(gql.NewNonNull(processStageFunnelObj)), Resolve: srcField("stageFunnel")},
		"rootCauseAttributions": &gql.Field{Type: gql.NewList(gql.NewNonNull(processRootCauseObj)), Resolve: srcField("rootCauseAttributions")},
		"summary":               &gql.Field{Type: gql.NewNonNull(processFlowSummaryObj), Resolve: srcField("summary")},
		"ontologyVersion":       &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"visibility":            &gql.Field{Type: gql.String, Resolve: srcField("visibility")},
	}})
	if _, dup := query["processFlow"]; !dup {
		query["processFlow"] = &gql.Field{
			Type:        gql.NewNonNull(processFlowResultObj),
			Description: "Analyze single-object or interlinked multi-object process stages, funnel conversion, cross-object waits, rework loops, and root-cause Lift Ratio attributions.",
			Args: gql.FieldConfigArgument{
				"objectType":          &gql.ArgumentConfig{Type: gql.String},
				"objectSet":           &gql.ArgumentConfig{Type: jsonScalar},
				"where":               &gql.ArgumentConfig{Type: jsonScalar},
				"stateProperty":       &gql.ArgumentConfig{Type: gql.String},
				"stages":              &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(processStageInput))},
				"rootCauseDimensions": &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(gql.String))},
				"from":                &gql.ArgumentConfig{Type: gql.String},
				"to":                  &gql.ArgumentConfig{Type: gql.String},
				"slaThresholdSeconds": &gql.ArgumentConfig{Type: gql.Float},
				"topVariants":         &gql.ArgumentConfig{Type: gql.Int},
				"scenarioId":          &gql.ArgumentConfig{Type: gql.String},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{}
				for _, k := range []string{"objectType", "objectSet", "where", "stateProperty", "stages", "rootCauseDimensions", "from", "to", "slaThresholdSeconds", "topVariants"} {
					if v := p.Args[k]; v != nil {
						body[k] = v
					}
				}
				scenarioID, _ := p.Args["scenarioId"].(string)
				out, err := be.AnalyzeProcessFlow(p.Context, headersFrom(p.Context), body, scenarioID)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	dupFieldScoreObj := gql.NewObject(gql.ObjectConfig{Name: "DuplicateFieldScore", Fields: gql.Fields{
		"property":   &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("property")},
		"matcher":    &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("matcher")},
		"weight":     &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("weight")},
		"score":      &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("score")},
		"leftValue":  &gql.Field{Type: jsonScalar, Resolve: srcField("leftValue")},
		"rightValue": &gql.Field{Type: jsonScalar, Resolve: srcField("rightValue")},
	}})
	dupCandidateRecordObj := gql.NewObject(gql.ObjectConfig{Name: "DuplicateCandidateRecord", Fields: gql.Fields{
		"left":            &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("left")},
		"right":           &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("right")},
		"score":           &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("score")},
		"fieldScores":     &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(dupFieldScoreObj))), Resolve: srcField("fieldScores")},
		"status":          &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("status")},
		"pairFingerprint": &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("pairFingerprint")},
		"decidedBy":       &gql.Field{Type: gql.String, Resolve: srcField("decidedBy")},
		"decidedAt":       &gql.Field{Type: gql.String, Resolve: srcField("decidedAt")},
		"decisionReason":  &gql.Field{Type: gql.String, Resolve: srcField("decisionReason")},
		"mergeId":         &gql.Field{Type: gql.String, Resolve: srcField("mergeId")},
		"scannedAt":       &gql.Field{Type: gql.String, Resolve: srcField("scannedAt")},
		"updatedAt":       &gql.Field{Type: gql.String, Resolve: srcField("updatedAt")},
	}})
	dupCandidateListObj := gql.NewObject(gql.ObjectConfig{Name: "DuplicateCandidateListResult", Fields: gql.Fields{
		"objectType":      &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"ontologyVersion": &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"status":          &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("status")},
		"candidates":      &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(dupCandidateRecordObj))), Resolve: srcField("candidates")},
		"nextOffset":      &gql.Field{Type: gql.Int, Resolve: srcField("nextOffset")},
	}})
	dupScanResultObj := gql.NewObject(gql.ObjectConfig{Name: "DuplicateScanResult", Fields: gql.Fields{
		"objectType":              &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"ontologyVersion":         &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"threshold":               &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("threshold")},
		"scannedObjects":          &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("scannedObjects")},
		"candidatePairsEvaluated": &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("candidatePairsEvaluated")},
		"matchedPairs":            &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("matchedPairs")},
		"newlyCreated":            &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("newlyCreated")},
		"updatedPending":          &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("updatedPending")},
		"reactivated":             &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("reactivated")},
		"suppressedDismissed":     &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("suppressedDismissed")},
		"skippedMerged":           &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("skippedMerged")},
		"prunedStale":             &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("prunedStale")},
		"truncated":               &gql.Field{Type: gql.Boolean, Resolve: srcField("truncated")},
	}})
	dupDismissResultObj := gql.NewObject(gql.ObjectConfig{Name: "DismissDuplicateCandidateResult", Fields: gql.Fields{
		"objectType":      &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"ontologyVersion": &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"leftPk":          &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("leftPk")},
		"rightPk":         &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("rightPk")},
		"status":          &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("status")},
		"pairFingerprint": &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("pairFingerprint")},
		"decidedBy":       &gql.Field{Type: gql.String, Resolve: srcField("decidedBy")},
		"decidedAt":       &gql.Field{Type: gql.String, Resolve: srcField("decidedAt")},
		"decisionReason":  &gql.Field{Type: gql.String, Resolve: srcField("decisionReason")},
	}})
	mergePreviewFieldObj := gql.NewObject(gql.ObjectConfig{Name: "MergePreviewField", Fields: gql.Fields{
		"property":      &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("property")},
		"strategy":      &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("strategy")},
		"winnerPk":      &gql.Field{Type: gql.String, Resolve: srcField("winnerPk")},
		"sourceId":      &gql.Field{Type: gql.String, Resolve: srcField("sourceId")},
		"resolvedValue": &gql.Field{Type: jsonScalar, Resolve: srcField("resolvedValue")},
		"cipher":        &gql.Field{Type: gql.Boolean, Resolve: srcField("cipher")},
		"redacted":      &gql.Field{Type: gql.Boolean, Resolve: srcField("redacted")},
		"explanation":   &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("explanation")},
	}})
	mergePreviewResultObj := gql.NewObject(gql.ObjectConfig{Name: "DuplicateMergePreviewResult", Fields: gql.Fields{
		"objectType":      &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"ontologyVersion": &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"target":          &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("target")},
		"sources":         &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(jsonScalar))), Resolve: srcField("sources")},
		"fields":          &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(mergePreviewFieldObj))), Resolve: srcField("fields")},
		"mergedMarkings":  &gql.Field{Type: gql.NewList(gql.NewNonNull(gql.String)), Resolve: srcField("mergedMarkings")},
		"warnings":        &gql.Field{Type: gql.NewList(gql.NewNonNull(gql.String)), Resolve: srcField("warnings")},
	}})
	if _, dup := query["duplicateCandidates"]; !dup {
		query["duplicateCandidates"] = &gql.Field{
			Type:        gql.NewNonNull(dupCandidateListObj),
			Description: "List security-trimmed duplicate candidate pairs from the triage ledger.",
			Args: gql.FieldConfigArgument{
				"objectType": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"status":     &gql.ArgumentConfig{Type: gql.String},
				"minScore":   &gql.ArgumentConfig{Type: gql.Float},
				"limit":      &gql.ArgumentConfig{Type: gql.Int},
				"offset":     &gql.ArgumentConfig{Type: gql.Int},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				typ, _ := p.Args["objectType"].(string)
				status, _ := p.Args["status"].(string)
				minScore, _ := p.Args["minScore"].(float64)
				limit, _ := p.Args["limit"].(int)
				offset, _ := p.Args["offset"].(int)
				out, err := be.ListDuplicateCandidates(p.Context, headersFrom(p.Context), typ, status, minScore, limit, offset)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := query["previewEntityMerge"]; !dup {
		query["previewEntityMerge"] = &gql.Field{
			Type:        gql.NewNonNull(mergePreviewResultObj),
			Description: "Dry-run merge preview applying declarative survivorship rules without writing.",
			Args: gql.FieldConfigArgument{
				"objectType":       &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"targetPk":         &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"sourcePks":        &gql.ArgumentConfig{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(gql.String)))},
				"fieldResolutions": &gql.ArgumentConfig{Type: jsonScalar},
				"fieldWinners":     &gql.ArgumentConfig{Type: jsonScalar},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				typ, _ := p.Args["objectType"].(string)
				body := map[string]any{
					"targetPk":  p.Args["targetPk"],
					"sourcePks": p.Args["sourcePks"],
				}
				if fr := p.Args["fieldResolutions"]; fr != nil {
					body["fieldResolutions"] = fr
				}
				if fw := p.Args["fieldWinners"]; fw != nil {
					body["fieldWinners"] = fw
				}
				out, err := be.PreviewEntityMerge(p.Context, headersFrom(p.Context), typ, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	objectProvenanceObj := gql.NewObject(gql.ObjectConfig{Name: "ObjectProvenance", Description: "Cell-level write provenance per readable property (omits redacted, cell-masked, Cipher, and vector fields).", Fields: gql.Fields{
		"ontology":        &gql.Field{Type: gql.String, Resolve: srcField("ontology")},
		"ontologyVersion": &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"objectType":      &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"pk":              &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
		"version":         &gql.Field{Type: longScalar, Resolve: srcField("version")},
		"properties":      &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("properties")},
	}})
	if _, dup := query["objectProvenance"]; !dup {
		query["objectProvenance"] = &gql.Field{
			Type:        objectProvenanceObj,
			Description: "Return cell-level write provenance for every property visible to the caller.",
			Args: gql.FieldConfigArgument{
				"objectType": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"pk":         &gql.ArgumentConfig{Type: gql.NewNonNull(gql.ID)},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				typ, _ := p.Args["objectType"].(string)
				pk, _ := p.Args["pk"].(string)
				out, err := be.GetObjectProvenance(p.Context, headersFrom(p.Context), typ, pk)
				if err != nil {
					if isNotFound(err) {
						return nil, nil
					}
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	polyHitObj := gql.NewObject(gql.ObjectConfig{Name: "PolymorphicSearchHit", Description: "Scored polymorphic hybrid search hit across multiple objectTypes.", Fields: gql.Fields{
		"type":       &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("type")},
		"pk":         &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
		"score":      &gql.Field{Type: gql.NewNonNull(gql.Float), Resolve: srcField("score")},
		"properties": &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("properties")},
		"highlights": &gql.Field{Type: jsonScalar, Resolve: srcField("highlights")},
	}})
	polyPageObj := gql.NewObject(gql.ObjectConfig{Name: "PolymorphicSearchPage", Description: "Paginated polymorphic cross-type hybrid search results.", Fields: gql.Fields{
		"data":            &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(polyHitObj))), Resolve: srcField("data")},
		"facets":          &gql.Field{Type: jsonScalar, Resolve: srcField("facets")},
		"nextPageToken":   &gql.Field{Type: gql.String, Resolve: srcField("nextPageToken")},
		"ontologyVersion": &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"visibility":      &gql.Field{Type: gql.String, Resolve: srcField("visibility")},
	}})
	if _, dup := query["multiObjectHybridSearch"]; !dup {
		res.listFields["multiObjectHybridSearch"] = true
		query["multiObjectHybridSearch"] = &gql.Field{
			Type:        gql.NewNonNull(polyPageObj),
			Description: "Cross-type or interface-scoped polymorphic hybrid search with _objectType facets and redaction-safe highlights.",
			Args: gql.FieldConfigArgument{
				"query":         &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"objectTypes":   &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(gql.String))},
				"interfaceType": &gql.ArgumentConfig{Type: gql.String},
				"mode":          &gql.ArgumentConfig{Type: gql.String},
				"highlight":     &gql.ArgumentConfig{Type: gql.Boolean},
				"k":             &gql.ArgumentConfig{Type: gql.Int},
				"pageSize":      &gql.ArgumentConfig{Type: gql.Int, DefaultValue: defaultPage},
				"pageToken":     &gql.ArgumentConfig{Type: gql.String},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{"query": p.Args["query"]}
				for _, k := range []string{"objectTypes", "interfaceType", "mode", "pageToken"} {
					if v := p.Args[k]; v != nil {
						body[k] = v
					}
				}
				if hl, ok := p.Args["highlight"].(bool); ok && hl {
					body["highlight"] = true
				}
				if k, ok := p.Args["k"].(int); ok && k > 0 {
					body["k"] = k
				}
				if n, ok := p.Args["pageSize"].(int); ok && n > 0 {
					body["pageSize"] = n
				}
				out, err := be.MultiObjectHybridSearch(p.Context, headersFrom(p.Context), body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	mediaRefMetaObj := gql.NewObject(gql.ObjectConfig{Name: "MediaReferenceMetadata", Description: "Governed Media Reference resolution metadata and authorized chunks.", Fields: gql.Fields{
		"objectType": &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("objectType")},
		"pk":         &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
		"property":   &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("property")},
		"reference":  &gql.Field{Type: mediaReferenceObj, Resolve: srcField("reference")},
		"mediaSet":   &gql.Field{Type: jsonScalar, Resolve: srcField("mediaSet")},
		"document":   &gql.Field{Type: jsonScalar, Resolve: srcField("document")},
		"chunks":     &gql.Field{Type: jsonScalar, Resolve: srcField("chunks")},
		"contentUrl": &gql.Field{Type: gql.String, Resolve: srcField("contentUrl")},
	}})
	if _, dup := query["mediaReference"]; !dup {
		query["mediaReference"] = &gql.Field{
			Type:        mediaRefMetaObj,
			Description: "Resolve governed metadata and authorized chunks for an object's mediaReference property.",
			Args: gql.FieldConfigArgument{
				"objectType": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"pk":         &gql.ArgumentConfig{Type: gql.NewNonNull(gql.ID)},
				"property":   &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				typ, _ := p.Args["objectType"].(string)
				pk, _ := p.Args["pk"].(string)
				prop, _ := p.Args["property"].(string)
				out, err := be.GetObjectMediaReferenceMeta(p.Context, headersFrom(p.Context), typ, pk, prop)
				if err != nil {
					if isNotFound(err) {
						return nil, nil
					}
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	savedViewObj := gql.NewObject(gql.ObjectConfig{Name: "WorkshopSavedView", Description: "Zero-cache declarative Workshop saved filter view.", Fields: gql.Fields{
		"viewId":                 &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("viewId")},
		"ontology":               &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("ontology")},
		"appName":                &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("appName")},
		"pageId":                 &gql.Field{Type: gql.String, Resolve: srcField("pageId")},
		"name":                   &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("name")},
		"description":            &gql.Field{Type: gql.String, Resolve: srcField("description")},
		"visibility":             &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("visibility")},
		"ownerId":                &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("ownerId")},
		"isDefault":              &gql.Field{Type: gql.Boolean, Resolve: srcField("isDefault")},
		"ontologyVersion":        &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"currentOntologyVersion": &gql.Field{Type: longScalar, Resolve: srcField("currentOntologyVersion")},
		"state":                  &gql.Field{Type: jsonScalar, Resolve: srcField("state")},
		"staleProperties":        &gql.Field{Type: gql.NewList(gql.NewNonNull(gql.String)), Resolve: srcField("staleProperties")},
		"schemaOutdated":         &gql.Field{Type: gql.Boolean, Resolve: srcField("schemaOutdated")},
		"myRole":                 &gql.Field{Type: gql.String, Resolve: srcField("myRole")},
		"createdAt":              &gql.Field{Type: gql.String, Resolve: srcField("createdAt")},
		"updatedAt":              &gql.Field{Type: gql.String, Resolve: srcField("updatedAt")},
	}})
	if _, dup := query["workshopSavedViews"]; !dup {
		query["workshopSavedViews"] = &gql.Field{
			Type:        gql.NewNonNull(gql.NewList(gql.NewNonNull(savedViewObj))),
			Description: "List zero-cache Workshop saved views visible to the caller.",
			Args: gql.FieldConfigArgument{
				"appName": &gql.ArgumentConfig{Type: gql.String},
				"pageId":  &gql.ArgumentConfig{Type: gql.String},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				appName, _ := p.Args["appName"].(string)
				pageID, _ := p.Args["pageId"].(string)
				out, err := be.ListWorkshopSavedViews(p.Context, headersFrom(p.Context), appName, pageID)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				if data, ok := out["data"].([]any); ok && data != nil {
					return data, nil
				}
				return []any{}, nil
			},
		}
	}

	scheduledActionObj := gql.NewObject(gql.ObjectConfig{Name: "ScheduledAction", Description: "Deferred cancellable action record.", Fields: gql.Fields{
		"id":           &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("id")},
		"ontology":     &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("ontology")},
		"actionType":   &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("actionType")},
		"parameters":   &gql.Field{Type: jsonScalar, Resolve: srcField("parameters")},
		"actorId":      &gql.Field{Type: gql.String, Resolve: srcField("actorId")},
		"actorKind":    &gql.Field{Type: gql.String, Resolve: srcField("actorKind")},
		"approvalId":   &gql.Field{Type: gql.String, Resolve: srcField("approvalId")},
		"scheduledAt":  &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("scheduledAt")},
		"status":       &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("status")},
		"cancelReason": &gql.Field{Type: gql.String, Resolve: srcField("cancelReason")},
		"cancelledBy":  &gql.Field{Type: gql.String, Resolve: srcField("cancelledBy")},
		"cancelledAt":  &gql.Field{Type: gql.String, Resolve: srcField("cancelledAt")},
		"actionRunId":  &gql.Field{Type: gql.String, Resolve: srcField("actionRunId")},
		"errorCode":    &gql.Field{Type: gql.String, Resolve: srcField("errorCode")},
		"errorMessage": &gql.Field{Type: gql.String, Resolve: srcField("errorMessage")},
		"createdAt":    &gql.Field{Type: gql.String, Resolve: srcField("createdAt")},
		"updatedAt":    &gql.Field{Type: gql.String, Resolve: srcField("updatedAt")},
	}})
	if _, dup := query["scheduledActions"]; !dup {
		query["scheduledActions"] = &gql.Field{
			Type:        gql.NewNonNull(gql.NewList(gql.NewNonNull(scheduledActionObj))),
			Description: "List deferred scheduled actions visible to the caller.",
			Args: gql.FieldConfigArgument{
				"status": &gql.ArgumentConfig{Type: gql.String},
				"limit":  &gql.ArgumentConfig{Type: gql.Int},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				status, _ := p.Args["status"].(string)
				limit, _ := p.Args["limit"].(int)
				out, err := be.ListScheduledActions(p.Context, headersFrom(p.Context), status, limit)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				if items, ok := out["scheduledActions"].([]any); ok && items != nil {
					return items, nil
				}
				return []any{}, nil
			},
		}
	}

	// Read-only FunctionTypes: exposed as typed Query fields.
	for _, fname := range sortedKeys(ont.FunctionTypes) {
		fname := fname
		ft := ont.FunctionTypes[fname]
		qf := lowerFirst(gqlName(fname))
		if _, dup := query[qf]; dup {
			qf = "fn_" + gqlName(fname)
			if _, dup2 := query[qf]; dup2 {
				return nil, fmt.Errorf("function type %s: query field %q is already taken", fname, qf)
			}
		}
		prefix := gqlName(upperFirst(fname))
		args := gql.FieldConfigArgument{}
		wireArgs := map[string]string{}
		for _, pn := range ft.ParamOrder {
			fp := ft.Parameters[pn]
			aname := gqlName(pn)
			wireArgs[aname] = pn
			inType, err := fnInputType(prefix+upperFirst(aname), fp.Type, fp.Fields, fp.FieldOrder, names, geoPointInput, ifaceRefInput)
			if err != nil {
				return nil, err
			}
			if fp.Required && fp.Default == nil {
				inType = gql.NewNonNull(inType)
			}
			args[aname] = &gql.ArgumentConfig{Type: inType, DefaultValue: fp.Default}
		}
		outType, err := fnOutputType(ont, prefix+"Output", ft.Output, names, geoPointObj, mediaReferenceObj, ifaceRefObj)
		if err != nil {
			return nil, err
		}
		desc := strings.TrimSpace(ft.DisplayName + ". " + ft.Description)
		query[qf] = &gql.Field{
			Type:        outType,
			Description: desc,
			Args:        args,
			Resolve: func(p gql.ResolveParams) (any, error) {
				params := map[string]any{}
				for k, v := range p.Args {
					if w, ok := wireArgs[k]; ok {
						params[w] = v
					}
				}
				out, err := be.ExecuteFunction(p.Context, headersFrom(p.Context), fname, params)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out["output"], nil
			},
		}
	}

	batchErrObj := gql.NewObject(gql.ObjectConfig{Name: "BatchActionError", Fields: gql.Fields{
		"errorCode": &gql.Field{Type: gql.String, Resolve: srcField("errorCode")},
		"message":   &gql.Field{Type: gql.String, Resolve: srcField("message")},
		"details":   &gql.Field{Type: jsonScalar, Resolve: srcField("details")},
	}})
	batchItemObj := gql.NewObject(gql.ObjectConfig{Name: "BatchActionItem", Fields: gql.Fields{
		"index":  &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("index")},
		"result": &gql.Field{Type: actionResult, Resolve: srcField("result")},
		"error":  &gql.Field{Type: batchErrObj, Resolve: srcField("error")},
	}})
	batchResultObj := gql.NewObject(gql.ObjectConfig{Name: "BatchActionResult", Fields: gql.Fields{
		"atomic":  &gql.Field{Type: gql.Boolean, Resolve: srcField("atomic")},
		"results": &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(batchItemObj))), Resolve: srcField("results")},
	}})
	undoResultObj := gql.NewObject(gql.ObjectConfig{Name: "UndoActionResult", Fields: gql.Fields{
		"undoActionRid":         &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("undoActionRid")},
		"revertedActionRid":     &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("revertedActionRid")},
		"status":                &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("status")},
		"ontologyVersion":       &gql.Field{Type: longScalar, Resolve: srcField("ontologyVersion")},
		"edits":                 &gql.Field{Type: jsonScalar, Resolve: srcField("edits")},
		"consistencyToken":      &gql.Field{Type: gql.String, Resolve: srcField("consistencyToken")},
		"compensatedWritebacks": &gql.Field{Type: gql.NewList(gql.NewNonNull(gql.String)), Resolve: srcField("compensatedWritebacks")},
		"notices":               &gql.Field{Type: gql.NewList(gql.NewNonNull(gql.String)), Resolve: srcField("notices")},
	}})

	cfg := gql.SchemaConfig{Query: gql.NewObject(gql.ObjectConfig{Name: "Query", Fields: query})}
	mutation := gql.Fields{}
	for _, name := range sortedKeys(ont.ActionTypes) {
		name := name
		at := ont.ActionTypes[name]
		fname := gqlName(name)
		if _, dup := mutation[fname]; dup {
			return nil, fmt.Errorf("action type %s: mutation %q is already taken", name, fname)
		}
		args := gql.FieldConfigArgument{
			"validateOnly":   &gql.ArgumentConfig{Type: gql.Boolean, DefaultValue: false, Description: "Check without writing anything."},
			"idempotencyKey": &gql.ArgumentConfig{Type: gql.String, Description: "Makes retries safe."},
			"returnEdits":    &gql.ArgumentConfig{Type: gql.Boolean, DefaultValue: false, Description: "When true, return security-trimmed createdObjects, modifiedObjects, and deletedObjectKeys inline."},
		}
		wireName := map[string]string{}
		var inObj *gql.InputObject
		if len(at.ParamOrder) > 0 {
			in := gqlName(upperFirst(name)) + "Input"
			if err := names.take(in, "action type "+name); err != nil {
				return nil, err
			}
			typePrefix := gqlName(upperFirst(name))
			fields := gql.InputObjectConfigFieldMap{}
			required := false
			for _, pn := range at.ParamOrder {
				p := at.Parameters[pn]
				f := gqlName(pn)
				wireName[f] = pn
				var t gql.Input
				var err error
				switch p.Type.Kind {
				case spec.KindObjectRef:
					if p.Type.Interface != "" {
						t = ifaceRefInput
					} else {
						t = gql.ID
					}
				case spec.KindObjectRefList:
					if p.Type.Interface != "" {
						t = gql.NewList(gql.NewNonNull(ifaceRefInput))
					} else {
						t = gql.NewList(gql.NewNonNull(gql.ID))
					}
				case spec.KindObjectSet:
					t = jsonScalar
				default:
					t, err = typeRefInput(typePrefix+upperFirst(f), p.Type.ToTypeRef(), p.Fields, p.FieldOrder, names, geoPointInput)
					if err != nil {
						return nil, err
					}
				}
				if p.Required && p.Default == nil {
					t = gql.NewNonNull(t)
					required = true
				}
				desc := ""
				if p.Type.Kind == spec.KindObjectSet {
					if p.Type.Interface != "" {
						desc = "Composable ObjectSet AST targeting interface @" + p.Type.Interface + "."
					} else {
						desc = "Composable ObjectSet AST targeting " + p.Type.ObjectType + "."
					}
				} else if p.Type.Interface != "" {
					desc = "Object reference implementing interface @" + p.Type.Interface + "."
				} else if p.Type.ObjectType != "" {
					desc = "Primary key of " + p.Type.ObjectType + "."
				}
				fields[f] = &gql.InputObjectFieldConfig{Type: t, Description: desc}
			}
			inObj = gql.NewInputObject(gql.InputObjectConfig{Name: in, Fields: fields})
			var pt gql.Input = inObj
			if required {
				pt = gql.NewNonNull(pt)
			}
			args["parameters"] = &gql.ArgumentConfig{Type: pt}
		}
		desc := strings.TrimSpace(at.DisplayName + ". " + at.Description)
		mutation[fname] = &gql.Field{
			Type:        gql.NewNonNull(actionResult),
			Description: desc,
			Args:        args,
			Resolve: func(p gql.ResolveParams) (any, error) {
				params := map[string]any{}
				if raw, ok := p.Args["parameters"].(map[string]any); ok {
					for k, v := range raw {
						if w, ok := wireName[k]; ok {
							params[w] = v
						}
					}
				}
				h := headersFrom(p.Context)
				var out map[string]any
				var err error
				if v, _ := p.Args["validateOnly"].(bool); v {
					out, err = be.Validate(p.Context, h, name, params)
				} else {
					idem, _ := p.Args["idempotencyKey"].(string)
					returnEdits, _ := p.Args["returnEdits"].(bool)
					out, err = be.ApplyWithOptions(p.Context, h, name, params, idem, returnEdits)
				}
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}

		batchField := fname + "Batch"
		if _, dup := mutation[batchField]; !dup {
			var inputElemType gql.Input = jsonScalar
			if inObj != nil {
				inputElemType = inObj
			}
			mutation[batchField] = &gql.Field{
				Type:        gql.NewNonNull(batchResultObj),
				Description: "Execute a batch of " + name + " invocations, optionally in a single atomic transaction.",
				Args: gql.FieldConfigArgument{
					"inputs": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(inputElemType)))},
					"atomic": &gql.ArgumentConfig{Type: gql.Boolean, DefaultValue: false, Description: "When true, commit all items in one atomic transaction or roll back entirely."},
				},
				Resolve: func(p gql.ResolveParams) (any, error) {
					rawInputs, _ := p.Args["inputs"].([]any)
					requests := make([]map[string]any, 0, len(rawInputs))
					for _, item := range rawInputs {
						params := map[string]any{}
						if rawMap, ok := item.(map[string]any); ok {
							if len(wireName) > 0 {
								for k, v := range rawMap {
									if w, ok := wireName[k]; ok {
										params[w] = v
									}
								}
							} else {
								for k, v := range rawMap {
									params[k] = v
								}
							}
						}
						requests = append(requests, map[string]any{"parameters": params})
					}
					atomic, _ := p.Args["atomic"].(bool)
					out, err := be.ApplyBatch(p.Context, headersFrom(p.Context), name, requests, atomic)
					if err != nil {
						return nil, toGraphQLError(err)
					}
					return out, nil
				},
			}
		}
	}
	if _, dup := mutation["undoAction"]; !dup {
		mutation["undoAction"] = &gql.Field{
			Type:        gql.NewNonNull(undoResultObj),
			Description: "Revert a previously committed action run by actionRid with optimistic concurrency checks.",
			Args: gql.FieldConfigArgument{
				"actionRid":     &gql.ArgumentConfig{Type: gql.NewNonNull(gql.ID)},
				"reason":        &gql.ArgumentConfig{Type: gql.String},
				"force":         &gql.ArgumentConfig{Type: gql.Boolean, Description: "Admin-only: override optimistic version conflict check."},
				"skipWriteback": &gql.ArgumentConfig{Type: gql.Boolean, Description: "Admin-only: skip external writeback compensation and revert local edits only."},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				rid, _ := p.Args["actionRid"].(string)
				body := map[string]any{}
				if reason, ok := p.Args["reason"].(string); ok && reason != "" {
					body["reason"] = reason
				}
				if force, ok := p.Args["force"].(bool); ok && force {
					body["force"] = true
				}
				if skipWB, ok := p.Args["skipWriteback"].(bool); ok && skipWB {
					body["skipWriteback"] = true
				}
				out, err := be.UndoAction(p.Context, headersFrom(p.Context), rid, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := mutation["cancelScheduledAction"]; !dup {
		mutation["cancelScheduledAction"] = &gql.Field{
			Type:        gql.NewNonNull(scheduledActionObj),
			Description: "Cancel a pending scheduled action before execution.",
			Args: gql.FieldConfigArgument{
				"id":     &gql.ArgumentConfig{Type: gql.NewNonNull(gql.ID)},
				"reason": &gql.ArgumentConfig{Type: gql.String},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				id, _ := p.Args["id"].(string)
				reason, _ := p.Args["reason"].(string)
				out, err := be.CancelScheduledAction(p.Context, headersFrom(p.Context), id, reason)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := mutation["scanEntityDuplicates"]; !dup {
		mutation["scanEntityDuplicates"] = &gql.Field{
			Type:        gql.NewNonNull(dupScanResultObj),
			Description: "Run SQL-blocked incremental duplicate scan and update candidate triage ledger.",
			Args: gql.FieldConfigArgument{
				"objectType": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"maxObjects": &gql.ArgumentConfig{Type: gql.Int},
				"minScore":   &gql.ArgumentConfig{Type: gql.Float},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				typ, _ := p.Args["objectType"].(string)
				body := map[string]any{}
				if v := p.Args["maxObjects"]; v != nil {
					body["maxObjects"] = v
				}
				if v := p.Args["minScore"]; v != nil {
					body["minScore"] = v
				}
				out, err := be.ScanDuplicates(p.Context, headersFrom(p.Context), typ, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := mutation["dismissDuplicateCandidate"]; !dup {
		mutation["dismissDuplicateCandidate"] = &gql.Field{
			Type:        gql.NewNonNull(dupDismissResultObj),
			Description: "Mark a visible duplicate candidate pair DISMISSED and lock its pair_fingerprint.",
			Args: gql.FieldConfigArgument{
				"objectType": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"leftPk":     &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"rightPk":    &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"reason":     &gql.ArgumentConfig{Type: gql.String},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				typ, _ := p.Args["objectType"].(string)
				body := map[string]any{
					"leftPk":  p.Args["leftPk"],
					"rightPk": p.Args["rightPk"],
				}
				if r, _ := p.Args["reason"].(string); r != "" {
					body["reason"] = r
				}
				out, err := be.DismissDuplicateCandidate(p.Context, headersFrom(p.Context), typ, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

	// Dynamic What-If: Cross-Scenario Composition & Parameter Grid Sensitivity Sweep.
	composeResultObj := gql.NewObject(gql.ObjectConfig{
		Name:        "ComposeScenariosResult",
		Description: "Result of composing 2..6 same-branch Scenarios via deterministic replay.",
		Fields: gql.Fields{
			"scenario":          &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("scenario")},
			"sourceScenarioIds": &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(gql.String))), Resolve: srcField("sourceScenarioIds")},
			"replayedSteps":     &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("replayedSteps")},
			"resolvedConflicts": &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("resolvedConflicts")},
		},
	})
	sweepVariantObj := gql.NewObject(gql.ObjectConfig{
		Name:        "ScenarioSweepVariant",
		Description: "One evaluated parameter combination in a What-If parameter grid sweep.",
		Fields: gql.Fields{
			"variantIndex":       &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("variantIndex")},
			"name":               &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("name")},
			"gridValues":         &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("gridValues")},
			"parameters":         &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("parameters")},
			"valid":              &gql.Field{Type: gql.NewNonNull(gql.Boolean), Resolve: srcField("valid")},
			"validation":         &gql.Field{Type: jsonScalar, Resolve: srcField("validation")},
			"violatedCode":       &gql.Field{Type: gql.String, Resolve: srcField("violatedCode")},
			"errorMessage":       &gql.Field{Type: gql.String, Resolve: srcField("errorMessage")},
			"scenarioId":         &gql.Field{Type: gql.String, Resolve: srcField("scenarioId")},
			"status":             &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("status")},
			"stepCount":          &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("stepCount")},
			"summary":            &gql.Field{Type: jsonScalar, Resolve: srcField("summary")},
			"impactedByType":     &gql.Field{Type: jsonScalar, Resolve: srcField("impactedByType")},
			"pendingEffectCount": &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("pendingEffectCount")},
			"metrics":            &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("metrics")},
			"isParetoOptimal":    &gql.Field{Type: gql.NewNonNull(gql.Boolean), Resolve: srcField("isParetoOptimal")},
		},
	})
	sweepResultObj := gql.NewObject(gql.ObjectConfig{
		Name:        "ScenarioSweepResult",
		Description: "Pareto-ranked KPI matrix and object diff result of a What-If parameter grid sweep.",
		Fields: gql.Fields{
			"ontology":        &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("ontology")},
			"ontologyVersion": &gql.Field{Type: gql.NewNonNull(longScalar), Resolve: srcField("ontologyVersion")},
			"baseScenarioId":  &gql.Field{Type: gql.String, Resolve: srcField("baseScenarioId")},
			"actionType":      &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("actionType")},
			"ephemeral":       &gql.Field{Type: gql.NewNonNull(gql.Boolean), Resolve: srcField("ephemeral")},
			"totalVariants":   &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("totalVariants")},
			"validVariants":   &gql.Field{Type: gql.NewNonNull(gql.Int), Resolve: srcField("validVariants")},
			"metrics":         &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("metrics")},
			"variants":        &gql.Field{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(sweepVariantObj))), Resolve: srcField("variants")},
			"scenarios":       &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("scenarios")},
			"objectDiffs":     &gql.Field{Type: gql.NewNonNull(jsonScalar), Resolve: srcField("objectDiffs")},
		},
	})
	sweepArgs := gql.FieldConfigArgument{
		"namePrefix":      &gql.ArgumentConfig{Type: gql.String},
		"baseScenarioId":  &gql.ArgumentConfig{Type: gql.String},
		"actionType":      &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
		"fixedParameters": &gql.ArgumentConfig{Type: jsonScalar},
		"gridParameters":  &gql.ArgumentConfig{Type: gql.NewNonNull(jsonScalar)},
		"metrics":         &gql.ArgumentConfig{Type: jsonScalar},
		"objectives":      &gql.ArgumentConfig{Type: jsonScalar},
		"ephemeral":       &gql.ArgumentConfig{Type: gql.Boolean},
		"persistTopK":     &gql.ArgumentConfig{Type: gql.Int},
	}
	resolveSweep := func(p gql.ResolveParams) (any, error) {
		body := map[string]any{
			"actionType":     p.Args["actionType"],
			"gridParameters": p.Args["gridParameters"],
		}
		for _, k := range []string{"namePrefix", "baseScenarioId", "fixedParameters", "metrics", "objectives", "ephemeral", "persistTopK"} {
			if v, ok := p.Args[k]; ok && v != nil {
				body[k] = v
			}
		}
		out, err := be.SweepScenarios(p.Context, headersFrom(p.Context), body)
		if err != nil {
			return nil, toGraphQLError(err)
		}
		return out, nil
	}
	if _, dup := query["scenarioSweep"]; !dup {
		query["scenarioSweep"] = &gql.Field{
			Type:        gql.NewNonNull(sweepResultObj),
			Description: "Run an ephemeral in-memory What-If parameter grid sweep (<= 12 variants) with Pareto KPI comparison.",
			Args:        sweepArgs,
			Resolve:     resolveSweep,
		}
	}
	if _, dup := mutation["composeScenarios"]; !dup {
		mutation["composeScenarios"] = &gql.Field{
			Type:        gql.NewNonNull(composeResultObj),
			Description: "Compose 2..6 same-branch Scenarios (whole or step-level cherry-pick) via deterministic replay.",
			Args: gql.FieldConfigArgument{
				"name":                &gql.ArgumentConfig{Type: gql.String},
				"description":         &gql.ArgumentConfig{Type: gql.String},
				"visibility":          &gql.ArgumentConfig{Type: gql.String},
				"sources":             &gql.ArgumentConfig{Type: gql.NewNonNull(jsonScalar)},
				"conflictResolutions": &gql.ArgumentConfig{Type: jsonScalar},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{"sources": p.Args["sources"]}
				for _, k := range []string{"name", "description", "visibility", "conflictResolutions"} {
					if v, ok := p.Args[k]; ok && v != nil {
						body[k] = v
					}
				}
				out, err := be.ComposeScenarios(p.Context, headersFrom(p.Context), body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := mutation["sweepScenarios"]; !dup {
		mutation["sweepScenarios"] = &gql.Field{
			Type:        gql.NewNonNull(sweepResultObj),
			Description: "Run a What-If parameter grid sweep with optional persistence of top Pareto variants.",
			Args:        sweepArgs,
			Resolve:     resolveSweep,
		}
	}
	if _, dup := mutation["materializeScenarioSweep"]; !dup {
		mutation["materializeScenarioSweep"] = &gql.Field{
			Type:        gql.NewNonNull(jsonScalar),
			Description: "Promote one ephemeral sweep parameter combination into a persisted OPEN Scenario.",
			Args: gql.FieldConfigArgument{
				"name":           &gql.ArgumentConfig{Type: gql.String},
				"description":    &gql.ArgumentConfig{Type: gql.String},
				"visibility":     &gql.ArgumentConfig{Type: gql.String},
				"baseScenarioId": &gql.ArgumentConfig{Type: gql.String},
				"actionType":     &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"parameters":     &gql.ArgumentConfig{Type: gql.NewNonNull(jsonScalar)},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{
					"actionType": p.Args["actionType"],
					"parameters": p.Args["parameters"],
				}
				for _, k := range []string{"name", "description", "visibility", "baseScenarioId"} {
					if v, ok := p.Args[k]; ok && v != nil {
						body[k] = v
					}
				}
				out, err := be.MaterializeScenarioSweep(p.Context, headersFrom(p.Context), body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := query["renderReport"]; !dup {
		query["renderReport"] = &gql.Field{
			Type:        gql.NewNonNull(jsonScalar),
			Description: "Evaluate a parameterized Live Report with caller-scoped security filtering and optional scenario overlay.",
			Args: gql.FieldConfigArgument{
				"reportId":   &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"parameters": &gql.ArgumentConfig{Type: jsonScalar},
				"scenarioId": &gql.ArgumentConfig{Type: gql.String},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				reportID, _ := p.Args["reportId"].(string)
				body := map[string]any{}
				if params, ok := p.Args["parameters"].(map[string]any); ok && len(params) > 0 {
					body["parameters"] = params
				}
				h := headersFrom(p.Context).Clone()
				if sid, _ := p.Args["scenarioId"].(string); strings.TrimSpace(sid) != "" {
					h.Set("X-Onto-Scenario", strings.TrimSpace(sid))
				}
				out, err := be.RenderReport(p.Context, h, reportID, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	batchStepInput := gql.NewInputObject(gql.InputObjectConfig{
		Name:        "BatchActionStepInput",
		Description: "One heterogeneous action step inside applyBatch; parameters may reference earlier steps via {{$batch.<stepId>}}.",
		Fields: gql.InputObjectConfigFieldMap{
			"stepId":      &gql.InputObjectFieldConfig{Type: gql.String, Description: "Optional step ID referenced by later steps via {{$batch.<stepId>}}."},
			"id":          &gql.InputObjectFieldConfig{Type: gql.String, Description: "Optional alias for stepId."},
			"actionType":  &gql.InputObjectFieldConfig{Type: gql.NewNonNull(gql.String), Description: "Target ActionType apiName."},
			"parameters":  &gql.InputObjectFieldConfig{Type: gql.NewNonNull(jsonScalar), Description: "Action parameters map (supports {{$batch.<stepId>}} symbolic refs)."},
			"returnEdits": &gql.InputObjectFieldConfig{Type: gql.Boolean},
		},
	})
	if _, dup := mutation["applyBatch"]; !dup {
		mutation["applyBatch"] = &gql.Field{
			Type:        gql.NewNonNull(jsonScalar),
			Description: "Execute a heterogeneous cross-action batch (POST /actions/applyBatch) with {{$batch.<stepId>}} step references and optional single-transaction atomicity.",
			Args: gql.FieldConfigArgument{
				"requests": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.NewList(gql.NewNonNull(batchStepInput)))},
				"atomic":   &gql.ArgumentConfig{Type: gql.Boolean, DefaultValue: true},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				rawList, _ := p.Args["requests"].([]any)
				reqs := make([]map[string]any, 0, len(rawList))
				for _, item := range rawList {
					m, _ := item.(map[string]any)
					if m == nil {
						continue
					}
					step := map[string]any{
						"actionType": m["actionType"],
						"parameters": m["parameters"],
					}
					sid, _ := m["stepId"].(string)
					if strings.TrimSpace(sid) == "" {
						sid, _ = m["id"].(string)
					}
					if strings.TrimSpace(sid) != "" {
						step["stepId"] = strings.TrimSpace(sid)
					}
					if re, ok := m["returnEdits"].(bool); ok && re {
						step["returnEdits"] = true
					}
					reqs = append(reqs, step)
				}
				atomic, _ := p.Args["atomic"].(bool)
				out, err := be.ApplyHeterogeneousBatch(p.Context, headersFrom(p.Context), reqs, atomic)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := mutation["generateDossiers"]; !dup {
		mutation["generateDossiers"] = &gql.Field{
			Type:        gql.NewNonNull(jsonScalar),
			Description: "Generate single or batch watermarked PDF/ZIP dossiers for a parameterized Live Report.",
			Args: gql.FieldConfigArgument{
				"reportId": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"input":    &gql.ArgumentConfig{Type: gql.NewNonNull(jsonScalar)},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				reportID, _ := p.Args["reportId"].(string)
				body, _ := p.Args["input"].(map[string]any)
				out, err := be.GenerateReportDossiers(p.Context, headersFrom(p.Context), reportID, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if _, dup := mutation["clarifyAgentSession"]; !dup {
		mutation["clarifyAgentSession"] = &gql.Field{
			Type:        gql.NewNonNull(jsonScalar),
			Description: "Submit structured clarification answers to resume a WAITING_CLARIFICATION agent session.",
			Args: gql.FieldConfigArgument{
				"sessionId":       &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"clarificationId": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String)},
				"answers":         &gql.ArgumentConfig{Type: gql.NewNonNull(jsonScalar)},
				"sync":            &gql.ArgumentConfig{Type: gql.Boolean, DefaultValue: true},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				sessionID, _ := p.Args["sessionId"].(string)
				body := map[string]any{
					"clarificationId": p.Args["clarificationId"],
					"answers":         p.Args["answers"],
					"sync":            p.Args["sync"],
				}
				out, err := be.ClarifyAgentSession(p.Context, headersFrom(p.Context), sessionID, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}
	if len(mutation) > 0 {
		cfg.Mutation = gql.NewObject(gql.ObjectConfig{Name: "Mutation", Fields: mutation})
	}
	objectChangeEventObj := gql.NewObject(gql.ObjectConfig{
		Name:        "ObjectChangeEvent",
		Description: "Live CREATED, UPDATED, or DELETED change event streamed from an ObjectSet watch.",
		Fields: gql.Fields{
			"seq":    &gql.Field{Type: gql.NewNonNull(longScalar), Resolve: srcField("seq")},
			"op":     &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("op")},
			"type":   &gql.Field{Type: gql.NewNonNull(gql.String), Resolve: srcField("type")},
			"pk":     &gql.Field{Type: gql.NewNonNull(gql.ID), Resolve: srcField("pk")},
			"object": &gql.Field{Type: jsonScalar, Resolve: srcField("object")},
		},
	})
	cfg.Subscription = gql.NewObject(gql.ObjectConfig{
		Name:        "Subscription",
		Description: "Real-time GraphQL-over-SSE subscriptions backed by query-service live ObjectSet watch.",
		Fields: gql.Fields{
			"watchObjectSet": &gql.Field{
				Type:        objectChangeEventObj,
				Description: "Stream live CREATED, UPDATED, and DELETED events matching an ObjectType (or @InterfaceType) and optional filter.",
				Args: gql.FieldConfigArgument{
					"objectType":  &gql.ArgumentConfig{Type: gql.NewNonNull(gql.String), Description: "Target ObjectType apiName, or @InterfaceType apiName."},
					"where":       &gql.ArgumentConfig{Type: jsonScalar, Description: "Optional filter DSL condition."},
					"scenarioId":  &gql.ArgumentConfig{Type: gql.String, Description: "Optional Copy-on-Write Scenario overlay ID."},
					"lastEventId": &gql.ArgumentConfig{Type: gql.String, Description: "Optional outbox cursor sequence ID to resume from."},
				},
				Subscribe: func(p gql.ResolveParams) (any, error) {
					rawType, _ := p.Args["objectType"].(string)
					rawType = strings.TrimSpace(rawType)
					if rawType == "" {
						return nil, &backendError{msg: "objectType is required", code: "INVALID_WATCH", status: http.StatusBadRequest}
					}
					var base map[string]any
					if strings.HasPrefix(rawType, "@") {
						base = map[string]any{"interfaceType": strings.TrimPrefix(rawType, "@")}
					} else if ont.ObjectTypes[rawType] == nil && ont.InterfaceTypes[rawType] != nil {
						base = map[string]any{"interfaceType": rawType}
					} else {
						base = map[string]any{"objectType": rawType}
					}
					osDef := map[string]any{"base": base}
					if where := p.Args["where"]; where != nil {
						osDef = map[string]any{"filter": map[string]any{"from": osDef, "where": where}}
					}
					h := headersFrom(p.Context).Clone()
					if scenarioID, _ := p.Args["scenarioId"].(string); strings.TrimSpace(scenarioID) != "" {
						h.Set("X-Onto-Scenario", strings.TrimSpace(scenarioID))
					}
					lastEventID, _ := p.Args["lastEventId"].(string)
					if strings.TrimSpace(lastEventID) == "" {
						lastEventID = strings.TrimSpace(h.Get("Last-Event-ID"))
					}
					body := map[string]any{"objectSet": osDef}
					resp, err := be.WatchObjectSet(p.Context, h, body, lastEventID)
					if err != nil {
						return nil, toGraphQLError(err)
					}
					subHooksFrom(p.Context).markReady()
					ch := make(chan any, 16)
					go func() {
						stopClose := context.AfterFunc(p.Context, func() { _ = resp.Body.Close() })
						defer stopClose()
						defer resp.Body.Close()
						defer close(ch)

						scanner := bufio.NewScanner(resp.Body)
						scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
						var evName string
						var dataLines []string
						dispatch := func() bool {
							if len(dataLines) == 0 {
								evName = ""
								return true
							}
							rawData := strings.Join(dataLines, "\n")
							curEv := evName
							evName = ""
							dataLines = dataLines[:0]
							if curEv == "ready" || curEv == "heartbeat" {
								return true
							}
							var payload map[string]any
							if err := json.Unmarshal([]byte(rawData), &payload); err != nil {
								return true
							}
							if curEv == "closed" {
								code, _ := payload["code"].(string)
								if code == "" {
									code = "STREAM_CLOSED"
								}
								msg, _ := payload["message"].(string)
								if msg == "" {
									msg = "subscription stream closed by server"
								}
								select {
								case ch <- &backendError{msg: msg, code: code, status: http.StatusUnauthorized}:
								case <-p.Context.Done():
								}
								return false
							}
							if _, hasOp := payload["op"]; !hasOp && curEv != "" {
								payload["op"] = curEv
							}
							select {
							case ch <- payload:
								return true
							case <-p.Context.Done():
								return false
							}
						}
						for scanner.Scan() {
							line := strings.TrimSuffix(scanner.Text(), "\r")
							if line == "" {
								if !dispatch() {
									return
								}
								continue
							}
							if strings.HasPrefix(line, ":") {
								continue
							}
							if strings.HasPrefix(line, "event:") {
								evName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
							} else if strings.HasPrefix(line, "data:") {
								val := strings.TrimPrefix(line, "data:")
								if strings.HasPrefix(val, " ") {
									val = val[1:]
								}
								dataLines = append(dataLines, val)
							}
						}
						_ = dispatch()
					}()
					return ch, nil
				},
				Resolve: func(p gql.ResolveParams) (any, error) {
					if err, ok := p.Source.(error); ok {
						return nil, err
					}
					return p.Source, nil
				},
			},
		},
	})
	schema, err := gql.NewSchema(cfg)
	if err != nil {
		return nil, err
	}
	res.schema = schema
	return res, nil
}

// enumValueName returns a valid GraphQL enum value for s, or "" when there is none.
func enumValueName(s string) string {
	if !reGraphQLName.MatchString(s) || s == "true" || s == "false" || s == "null" {
		return ""
	}
	return s
}

func scalarFor(b spec.BaseType) gql.Input {
	switch b {
	case spec.TInteger:
		return gql.Int
	case spec.TLong:
		return longScalar
	case spec.TDouble:
		return gql.Float
	case spec.TBoolean:
		return gql.Boolean
	case spec.TString, spec.TUUID, spec.TAttachment, spec.TDecimal, spec.TDate, spec.TTimestamp:
		return gql.String
	}
	return jsonScalar
}

// propType maps a property to an output type; string enums become GraphQL enums, geopoints become GeoPoint,
// and typed structs (with declared fields) become strongly-typed GraphQL Objects.
func propType(ont *spec.CompiledOntology, tn, pn string, p *spec.Property, names *namer, geoPointObj, mediaReferenceObj *gql.Object) gql.Output {
	return typeRefOutput(ont, tn+upperFirst(gqlName(pn)), p.Type, p.ValueType, p.Constraints, p.Fields, p.FieldOrder, names, geoPointObj, mediaReferenceObj)
}

func typeRefOutput(ont *spec.CompiledOntology, typePrefix string, tr spec.TypeRef, valueType string, c spec.Constraints,
	fields map[string]*spec.StructField, fieldOrder []string, names *namer, geoPointObj, mediaReferenceObj *gql.Object) gql.Output {

	switch tr.Base {
	case spec.TGeoPoint:
		return geoPointObj
	case spec.TMediaReference:
		return mediaReferenceObj
	case spec.TGeoShape:
		return jsonScalar
	case spec.TStruct:
		if len(fields) == 0 {
			return jsonScalar
		}
		if names.take(typePrefix, typePrefix) != nil {
			return jsonScalar
		}
		order := fieldOrder
		if len(order) == 0 {
			order = sortedKeys(fields)
		}
		gfields := gql.Fields{}
		for _, fn := range order {
			sf := fields[fn]
			if sf == nil {
				continue
			}
			gname := gqlName(fn)
			if _, clash := gfields[gname]; clash {
				gname = "field_" + gname
			}
			ft := typeRefOutput(ont, typePrefix+upperFirst(gname), sf.Type, sf.ValueType, sf.Constraints, sf.Fields, sf.FieldOrder, names, geoPointObj, mediaReferenceObj)
			if sf.Required {
				ft = gql.NewNonNull(ft)
			}
			gfields[gname] = &gql.Field{Type: ft, Resolve: structSubField(fn)}
		}
		return gql.NewObject(gql.ObjectConfig{Name: typePrefix, Fields: gfields})
	case spec.TString:
		enum := c.Enum
		if len(enum) == 0 && valueType != "" {
			if vt := ont.ValueTypes[valueType]; vt != nil {
				enum = vt.Constraints.Enum
			}
		}
		if len(enum) > 0 {
			values := gql.EnumValueConfigMap{}
			for _, v := range enum {
				ev := enumValueName(v)
				if ev == "" {
					return gql.String // not representable as a GraphQL enum
				}
				values[ev] = &gql.EnumValueConfig{Value: v}
			}
			if names.take(typePrefix, typePrefix) == nil {
				return gql.NewEnum(gql.EnumConfig{Name: typePrefix, Values: values})
			}
		}
		return gql.String
	case spec.TArray:
		if tr.Elem != nil {
			var elem gql.Output
			if tr.Elem.Base == spec.TStruct && len(fields) > 0 {
				elem = typeRefOutput(ont, typePrefix+"Item", *tr.Elem, "", spec.Constraints{}, fields, fieldOrder, names, geoPointObj, mediaReferenceObj)
			} else {
				elem = typeRefOutput(ont, typePrefix+"Item", *tr.Elem, "", spec.Constraints{}, nil, nil, names, geoPointObj, mediaReferenceObj)
			}
			return gql.NewList(elem)
		}
		return jsonScalar
	}
	if t, ok := scalarFor(tr.Base).(gql.Output); ok {
		return t
	}
	return jsonScalar
}

func structSubField(wireKey string) gql.FieldResolveFn {
	return func(p gql.ResolveParams) (any, error) {
		src, _ := p.Source.(map[string]any)
		if src == nil {
			return nil, nil
		}
		return src[wireKey], nil
	}
}

func fnInputType(typePrefix string, dt spec.FunctionDataType, fields map[string]*spec.StructField, fieldOrder []string,
	names *namer, geoPointInput, ifaceRefInput *gql.InputObject) (gql.Input, error) {

	switch dt.Kind {
	case spec.FKindObjectRef:
		if dt.Interface != "" {
			return ifaceRefInput, nil
		}
		return gql.ID, nil
	case spec.FKindObjectRefList:
		if dt.Interface != "" {
			return gql.NewList(gql.NewNonNull(ifaceRefInput)), nil
		}
		return gql.NewList(gql.NewNonNull(gql.ID)), nil
	case spec.FKindObjectSet:
		return jsonScalar, nil
	default:
		return typeRefInput(typePrefix, dt.Value, fields, fieldOrder, names, geoPointInput)
	}
}

func typeRefInput(typePrefix string, tr spec.TypeRef, fields map[string]*spec.StructField, fieldOrder []string,
	names *namer, geoPointInput *gql.InputObject) (gql.Input, error) {

	switch tr.Base {
	case spec.TGeoPoint:
		return geoPointInput, nil
	case spec.TGeoShape:
		return jsonScalar, nil
	case spec.TStruct:
		if len(fields) == 0 {
			return jsonScalar, nil
		}
		inName := typePrefix + "Input"
		if err := names.take(inName, "function struct input "+inName); err != nil {
			return nil, err
		}
		order := fieldOrder
		if len(order) == 0 {
			order = sortedKeys(fields)
		}
		ifields := gql.InputObjectConfigFieldMap{}
		for _, fn := range order {
			sf := fields[fn]
			if sf == nil {
				continue
			}
			gname := gqlName(fn)
			ft, err := typeRefInput(typePrefix+upperFirst(gname), sf.Type, sf.Fields, sf.FieldOrder, names, geoPointInput)
			if err != nil {
				return nil, err
			}
			if sf.Required {
				ft = gql.NewNonNull(ft)
			}
			ifields[gname] = &gql.InputObjectFieldConfig{Type: ft}
		}
		return gql.NewInputObject(gql.InputObjectConfig{Name: inName, Fields: ifields}), nil
	case spec.TArray:
		if tr.Elem != nil {
			var (
				elem gql.Input
				err  error
			)
			if tr.Elem.Base == spec.TStruct && len(fields) > 0 {
				elem, err = typeRefInput(typePrefix+"Item", *tr.Elem, fields, fieldOrder, names, geoPointInput)
			} else {
				elem, err = typeRefInput(typePrefix+"Item", *tr.Elem, nil, nil, names, geoPointInput)
			}
			if err != nil {
				return nil, err
			}
			return gql.NewList(gql.NewNonNull(elem)), nil
		}
		return jsonScalar, nil
	}
	return scalarFor(tr.Base), nil
}

func fnOutputType(ont *spec.CompiledOntology, typePrefix string, out spec.FunctionOutput,
	names *namer, geoPointObj, mediaReferenceObj, ifaceRefObj *gql.Object) (gql.Output, error) {

	switch out.Type.Kind {
	case spec.FKindObjectRef:
		if out.Type.Interface != "" {
			return gql.NewNonNull(ifaceRefObj), nil
		}
		return gql.NewNonNull(gql.ID), nil
	case spec.FKindObjectRefList:
		if out.Type.Interface != "" {
			return gql.NewNonNull(gql.NewList(gql.NewNonNull(ifaceRefObj))), nil
		}
		return gql.NewNonNull(gql.NewList(gql.NewNonNull(gql.ID))), nil
	default:
		t := typeRefOutput(ont, typePrefix, out.Type.Value, "", spec.Constraints{}, out.Fields, out.FieldOrder, names, geoPointObj, mediaReferenceObj)
		return gql.NewNonNull(t), nil
	}
}

func srcField(key string) gql.FieldResolveFn {
	return func(p gql.ResolveParams) (any, error) {
		src, _ := p.Source.(map[string]any)
		return src[key], nil
	}
}

func redacted(p gql.ResolveParams) (any, error) {
	src, _ := p.Source.(map[string]any)
	if r, ok := src["__redacted"].([]any); ok {
		return r, nil
	}
	return []any{}, nil
}

func propField(apiName string) gql.FieldResolveFn {
	return func(p gql.ResolveParams) (any, error) {
		src, _ := p.Source.(map[string]any)
		props, _ := src["properties"].(map[string]any)
		return props[apiName], nil
	}
}

func interfaceLinkResolver(be Backend, nav string, many bool) gql.FieldResolveFn {
	return func(p gql.ResolveParams) (any, error) {
		src, _ := p.Source.(map[string]any)
		typ, _ := src["type"].(string)
		pk, _ := src["pk"].(string)
		if typ == "" || pk == "" {
			if many {
				return []any{}, nil
			}
			return nil, nil
		}
		size := 1
		if many {
			size, _ = p.Args["pageSize"].(int)
		}
		asOf, _ := p.Args["asOf"].(string)
		out, err := be.LinksAt(p.Context, headersFrom(p.Context), typ, pk, nav, size, asOf)
		if err != nil {
			return nil, toGraphQLError(err)
		}
		data, _ := out["data"].([]any)
		if !many {
			if len(data) == 0 {
				return nil, nil
			}
			return data[0], nil
		}
		if data == nil {
			data = []any{}
		}
		return data, nil
	}
}

func linkResolver(be Backend, typ, pkField, nav string, many bool) gql.FieldResolveFn {
	return func(p gql.ResolveParams) (any, error) {
		src, _ := p.Source.(map[string]any)
		pk, _ := src["pk"].(string)
		size := 1
		if many {
			size, _ = p.Args["pageSize"].(int)
		}
		asOf, _ := p.Args["asOf"].(string)
		if edgeWhere := p.Args["edgeWhere"]; edgeWhere != nil {
			h := headersFrom(p.Context).Clone()
			if strings.TrimSpace(asOf) != "" {
				h.Set("X-Onto-As-Of", strings.TrimSpace(asOf))
			}
			body := map[string]any{
				"objectSet": map[string]any{
					"searchAround": map[string]any{
						"from": map[string]any{
							"filter": map[string]any{
								"from":  map[string]any{"base": map[string]any{"objectType": typ}},
								"where": map[string]any{"eq": map[string]any{"field": pkField, "value": pk}},
							},
						},
						"link":      nav,
						"edgeWhere": edgeWhere,
					},
				},
			}
			if size > 0 {
				body["pageSize"] = size
			}
			out, err := be.ObjectSetSearch(p.Context, h, body)
			if err != nil {
				return nil, toGraphQLError(err)
			}
			data, _ := out["data"].([]any)
			if !many {
				if len(data) == 0 {
					return nil, nil
				}
				return data[0], nil
			}
			if data == nil {
				data = []any{}
			}
			return data, nil
		}
		out, err := be.LinksAt(p.Context, headersFrom(p.Context), typ, pk, nav, size, asOf)
		if err != nil {
			return nil, toGraphQLError(err)
		}
		data, _ := out["data"].([]any)
		if !many {
			if len(data) == 0 {
				return nil, nil
			}
			return data[0], nil
		}
		if data == nil {
			data = []any{}
		}
		return data, nil
	}
}

type linkedFieldEntry struct {
	navName    string
	targetType string
	propName   string
}

func isLinkedScalarBase(b spec.BaseType) bool {
	switch b {
	case spec.TString, spec.TUUID, spec.TInteger, spec.TLong, spec.TDouble, spec.TDecimal,
		spec.TBoolean, spec.TDate, spec.TTimestamp:
		return true
	default:
		return false
	}
}

// linkedScalarFields returns deterministic 1-hop single-valued FK scalar properties on rootType,
// matching objstore.ResolveLinkedField semantics.
func linkedScalarFields(ont *spec.CompiledOntology, rootType string) []linkedFieldEntry {
	ot := ont.ObjectTypes[rootType]
	if ot == nil {
		return nil
	}
	var out []linkedFieldEntry
	for _, navName := range ont.NavigationNames(rootType) {
		if p := ot.Properties[navName]; p != nil && p.Type.Base == spec.TStruct {
			continue
		}
		nav, ok := ont.Navigate(rootType, navName)
		if !ok || nav.Many || nav.TargetOntology != "" || nav.Link == nil || nav.Link.ForeignKey == nil || nav.Link.IsVirtual() || nav.Link.ViaObjectType != nil {
			continue
		}
		tgtOT := ont.ObjectTypes[nav.Target]
		if tgtOT == nil {
			continue
		}
		for _, pn := range tgtOT.PropertyOrder {
			tp := tgtOT.Properties[pn]
			if tp == nil || tp.IsDerived() || !isLinkedScalarBase(tp.Type.Base) {
				continue
			}
			out = append(out, linkedFieldEntry{navName: navName, targetType: nav.Target, propName: pn})
		}
	}
	return out
}

func addStructEnumValues(dst gql.EnumValueConfigMap, prefix string, fields map[string]*spec.StructField, order []string) {
	keys := order
	if len(keys) == 0 {
		keys = sortedKeys(fields)
	}
	for _, k := range keys {
		sf := fields[k]
		if sf == nil {
			continue
		}
		wire := prefix + "." + k
		ev := gqlName(strings.ReplaceAll(wire, ".", "_"))
		if _, taken := dst[ev]; !taken {
			if valid := enumValueName(ev); valid != "" {
				dst[valid] = &gql.EnumValueConfig{Value: wire}
			}
		}
		if sf.Type.Base == spec.TStruct && len(sf.Fields) > 0 {
			addStructEnumValues(dst, wire, sf.Fields, sf.FieldOrder)
		}
	}
}
