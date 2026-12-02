// Package graphqlgw serves a GraphQL API whose schema is generated from the active ontology:
// one object type per ontology object type (with its links as fields), search and aggregate
// queries, and one mutation per action type. It holds no data and makes no access decisions:
// every resolver calls query-service or action-service with the caller's credentials, so the
// permissions, clearances and rate limits of those services apply unchanged.
package graphqlgw

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	gql "github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/language/ast"

	"github.com/acme/ontology/internal/mcp"
	"github.com/acme/ontology/internal/spec"
)

// Backend is the subset of the query/action client the resolvers use (satisfied by *mcp.Backend).
type Backend interface {
	GetObject(ctx context.Context, h http.Header, typ, pk string) (map[string]any, error)
	Links(ctx context.Context, h http.Header, typ, pk, link string, pageSize int) (map[string]any, error)
	Search(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error)
	Aggregate(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error)
	Validate(ctx context.Context, h http.Header, action string, params map[string]any) (map[string]any, error)
	Apply(ctx context.Context, h http.Header, action string, params map[string]any, idemKey string) (map[string]any, error)
}

var _ Backend = (*mcp.Backend)(nil)

type headersKey struct{}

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
		"COUNT": &gql.EnumValueConfig{Value: "count"}, "SUM": &gql.EnumValueConfig{Value: "sum"},
		"AVG": &gql.EnumValueConfig{Value: "avg"}, "MIN": &gql.EnumValueConfig{Value: "min"},
		"MAX": &gql.EnumValueConfig{Value: "max"}}})
	metricInput := gql.NewInputObject(gql.InputObjectConfig{Name: "MetricInput", Fields: gql.InputObjectConfigFieldMap{
		"op":    &gql.InputObjectFieldConfig{Type: gql.NewNonNull(metricOp)},
		"field": &gql.InputObjectFieldConfig{Type: gql.String, Description: "Property apiName (all ops but COUNT)."},
		"name":  &gql.InputObjectFieldConfig{Type: gql.String, Description: "Result key."},
	}})
	aggGroup := gql.NewObject(gql.ObjectConfig{Name: "AggregateGroup", Fields: gql.Fields{
		"group":   &gql.Field{Type: jsonScalar},
		"metrics": &gql.Field{Type: jsonScalar},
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
	actionResult := gql.NewObject(gql.ObjectConfig{Name: "ActionResult", Fields: gql.Fields{
		"actionRid":        &gql.Field{Type: gql.String},
		"status":           &gql.Field{Type: gql.String, Description: "VALID, COMMITTED or WRITEBACK_PENDING."},
		"ontologyVersion":  &gql.Field{Type: longScalar},
		"validation":       &gql.Field{Type: validation},
		"edits":            &gql.Field{Type: jsonScalar, Description: "Created, modified and deleted objects and link edits."},
		"consistencyToken": &gql.Field{Type: gql.String},
	}})
	ontInfo := gql.NewObject(gql.ObjectConfig{Name: "OntologyInfo", Fields: gql.Fields{
		"apiName":  &gql.Field{Type: gql.String},
		"version":  &gql.Field{Type: longScalar},
		"checksum": &gql.Field{Type: gql.String},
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
				fields[fname] = &gql.Field{Type: propType(ont, tn, pn, p, names), Description: desc, Resolve: propField(pn)}
			}
			for _, nav := range ont.NavigationNames(name) {
				n, ok := ont.Navigate(name, nav)
				if !ok || objects[n.Target] == nil {
					continue
				}
				fname := gqlName(nav)
				if _, clash := fields[fname]; clash {
					fname = "link_" + fname
				}
				target := objects[n.Target]
				if n.Many {
					res.listFields[fname] = true
					fields[fname] = &gql.Field{
						Type:        gql.NewNonNull(gql.NewList(gql.NewNonNull(target))),
						Description: n.Target + " objects linked through " + nav + " (visible to you).",
						Args:        gql.FieldConfigArgument{"pageSize": &gql.ArgumentConfig{Type: gql.Int, DefaultValue: defaultPage}},
						Resolve:     linkResolver(be, name, nav, true),
					}
				} else {
					fields[fname] = &gql.Field{
						Type:        target,
						Description: "The " + n.Target + " linked through " + nav + " (null when none is visible).",
						Resolve:     linkResolver(be, name, nav, false),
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
			if ot.Properties[pn].Type.Base == spec.TVector {
				continue
			}
			if ev := enumValueName(pn); ev != "" {
				fieldValues[ev] = &gql.EnumValueConfig{Value: pn}
			}
		}
		fieldEnum := gql.NewEnum(gql.EnumConfig{Name: tn + "Field", Values: fieldValues, Description: "Properties of " + name + "."})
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
			Args:        gql.FieldConfigArgument{"pk": &gql.ArgumentConfig{Type: gql.NewNonNull(gql.ID)}},
			Resolve: func(p gql.ResolveParams) (any, error) {
				pk, _ := p.Args["pk"].(string)
				out, err := be.GetObject(p.Context, headersFrom(p.Context), name, pk)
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
				out, err := be.Search(p.Context, headersFrom(p.Context), name, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
		query[base+"Aggregate"] = &gql.Field{
			Type:        gql.NewNonNull(aggResult),
			Description: "Aggregate " + name + " objects (count, sum, avg, min, max), optionally grouped.",
			Args: gql.FieldConfigArgument{
				"where":   &gql.ArgumentConfig{Type: jsonScalar},
				"groupBy": &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(fieldEnum))},
				"metrics": &gql.ArgumentConfig{Type: gql.NewList(gql.NewNonNull(metricInput))},
				"limit":   &gql.ArgumentConfig{Type: gql.Int},
			},
			Resolve: func(p gql.ResolveParams) (any, error) {
				body := map[string]any{}
				if w := p.Args["where"]; w != nil {
					body["where"] = w
				}
				if g, ok := p.Args["groupBy"].([]any); ok && len(g) > 0 {
					body["groupBy"] = g
				}
				if ms, ok := p.Args["metrics"].([]any); ok && len(ms) > 0 {
					body["metrics"] = ms
				}
				if n, ok := p.Args["limit"].(int); ok && n > 0 {
					body["limit"] = n
				}
				out, err := be.Aggregate(p.Context, headersFrom(p.Context), name, body)
				if err != nil {
					return nil, toGraphQLError(err)
				}
				return out, nil
			},
		}
	}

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
		}
		wireName := map[string]string{}
		if len(at.ParamOrder) > 0 {
			in := gqlName(upperFirst(name)) + "Input"
			if err := names.take(in, "action type "+name); err != nil {
				return nil, err
			}
			fields := gql.InputObjectConfigFieldMap{}
			required := false
			for _, pn := range at.ParamOrder {
				p := at.Parameters[pn]
				f := gqlName(pn)
				wireName[f] = pn
				var t gql.Input
				switch p.Type.Kind {
				case spec.KindObjectRef:
					t = gql.ID
				case spec.KindObjectRefList:
					t = gql.NewList(gql.NewNonNull(gql.ID))
				default:
					t = scalarFor(p.Type.Base)
				}
				if p.Required && p.Default == nil {
					t = gql.NewNonNull(t)
					required = true
				}
				desc := ""
				if p.Type.ObjectType != "" {
					desc = "Primary key of " + p.Type.ObjectType + "."
				}
				fields[f] = &gql.InputObjectFieldConfig{Type: t, Description: desc}
			}
			var pt gql.Input = gql.NewInputObject(gql.InputObjectConfig{Name: in, Fields: fields})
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
					out, err = be.Apply(p.Context, h, name, params, idem)
				}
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
	case spec.TString, spec.TAttachment, spec.TDecimal, spec.TDate, spec.TTimestamp:
		return gql.String
	}
	return jsonScalar
}

// propType maps a property to an output type; string enums become GraphQL enums.
func propType(ont *spec.CompiledOntology, tn, pn string, p *spec.Property, names *namer) gql.Output {
	switch p.Type.Base {
	case spec.TString:
		enum := p.Constraints.Enum
		if len(enum) == 0 && p.ValueType != "" {
			if vt := ont.ValueTypes[p.ValueType]; vt != nil {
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
			name := tn + upperFirst(gqlName(pn))
			if names.take(name, tn+"."+pn) == nil {
				return gql.NewEnum(gql.EnumConfig{Name: name, Values: values})
			}
		}
		return gql.String
	case spec.TArray:
		if p.Type.Elem != nil {
			if t, ok := scalarFor(p.Type.Elem.Base).(gql.Output); ok {
				return gql.NewList(t)
			}
		}
		return jsonScalar
	}
	if t, ok := scalarFor(p.Type.Base).(gql.Output); ok {
		return t
	}
	return jsonScalar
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

func linkResolver(be Backend, typ, nav string, many bool) gql.FieldResolveFn {
	return func(p gql.ResolveParams) (any, error) {
		src, _ := p.Source.(map[string]any)
		pk, _ := src["pk"].(string)
		size := 1
		if many {
			size, _ = p.Args["pageSize"].(int)
		}
		out, err := be.Links(p.Context, headersFrom(p.Context), typ, pk, nav, size)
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
