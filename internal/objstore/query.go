package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ErrInvalidQuery is returned for malformed filters, unknown fields and unsupported operators.
var ErrInvalidQuery = errors.New("invalid query")

// ErrFunctionDerivedNotQueryable is returned when a query filters, sorts, or groups by a function-derived property (OT044).
var ErrFunctionDerivedNotQueryable = errors.New("function derived property is not filterable, sortable, or groupable")

// ErrInvalidInterfaceNarrowing is returned when a narrowTo target does not implement or extend the source interface.
var ErrInvalidInterfaceNarrowing = errors.New("invalid interface narrowing")

// Query limits.
const (
	MaxLinkDepth    = 3
	MaxSearchLimit  = 10000
	DefaultAggLimit = 1000
	MaxAggLimit     = 10000
)

// Cmp compares a property with a value.
type Cmp struct {
	Field string `json:"field"`
	Value any    `json:"value"`
}

// InCmp matches a property against a list of values.
type InCmp struct {
	Field  string `json:"field"`
	Values []any  `json:"values"`
}

// FieldRef names a property.
type FieldRef struct {
	Field string `json:"field"`
}

// LinkCmp matches objects with at least one linked object satisfying Where.
type LinkCmp struct {
	Path  string `json:"path"`
	Where *Where `json:"where,omitempty"`
}

// ElemMatchCmp matches an array<struct> property where at least one element satisfies Where.
type ElemMatchCmp struct {
	Field string `json:"field"`
	Where *Where `json:"where"`
}

// Where is the object-set filter DSL (Spec §8.3). Exactly one operator must be set.
type Where struct {
	And               []Where               `json:"and,omitempty"`
	Or                []Where               `json:"or,omitempty"`
	Not               *Where                `json:"not,omitempty"`
	Eq                *Cmp                  `json:"eq,omitempty"`
	Gt                *Cmp                  `json:"gt,omitempty"`
	Gte               *Cmp                  `json:"gte,omitempty"`
	Lt                *Cmp                  `json:"lt,omitempty"`
	Lte               *Cmp                  `json:"lte,omitempty"`
	In                *InCmp                `json:"in,omitempty"`
	Contains          *Cmp                  `json:"contains,omitempty"`
	StartsWith        *Cmp                  `json:"startsWith,omitempty"`
	IsNull            *FieldRef             `json:"isNull,omitempty"`
	WithinDistance    *WithinDistanceCmp    `json:"withinDistance,omitempty"`
	WithinBoundingBox *WithinBoundingBoxCmp `json:"withinBoundingBox,omitempty"`
	WithinPolygon     *GeoShapeCmp          `json:"withinPolygon,omitempty"`
	Intersects        *GeoShapeCmp          `json:"intersects,omitempty"`
	GeoContains       *GeoShapeCmp          `json:"geoContains,omitempty"`
	Link              *LinkCmp              `json:"link,omitempty"`
	ElemMatch         *ElemMatchCmp         `json:"elemMatch,omitempty"`
}

func (w *Where) op() (string, error) {
	var ops []string
	add := func(set bool, name string) {
		if set {
			ops = append(ops, name)
		}
	}
	add(w.And != nil, "and")
	add(w.Or != nil, "or")
	add(w.Not != nil, "not")
	add(w.Eq != nil, "eq")
	add(w.Gt != nil, "gt")
	add(w.Gte != nil, "gte")
	add(w.Lt != nil, "lt")
	add(w.Lte != nil, "lte")
	add(w.In != nil, "in")
	add(w.Contains != nil, "contains")
	add(w.StartsWith != nil, "startsWith")
	add(w.IsNull != nil, "isNull")
	add(w.WithinDistance != nil, "withinDistance")
	add(w.WithinBoundingBox != nil, "withinBoundingBox")
	add(w.WithinPolygon != nil, "withinPolygon")
	add(w.Intersects != nil, "intersects")
	add(w.GeoContains != nil, "geoContains")
	add(w.Link != nil, "link")
	add(w.ElemMatch != nil, "elemMatch")
	if len(ops) != 1 {
		return "", fmt.Errorf("%w: each condition needs exactly one operator, got %v", ErrInvalidQuery, ops)
	}
	return ops[0], nil
}

// QueryField is a property referenced by a query (used for field-level permission and Cipher checks).
type QueryField struct {
	Type          string
	Field         string
	NullCheckOnly bool
}

type builder struct {
	ont                *spec.CompiledOntology
	mainOnt            *spec.CompiledOntology
	fedOnts            map[string]*spec.CompiledOntology
	fedMainOnts        map[string]*spec.CompiledOntology
	fedOverlays        map[string]*ScenarioOverlay
	vis                VisMap
	overlay            *ScenarioOverlay
	orgID              string
	markings           []string
	enforceMarkings    bool
	rvCompiler         RestrictedViewCompiler
	maskCompiler       PropertyMaskCompiler
	inPolicyExpr       bool
	args               []any
	n                  int
	fields             []QueryField
	linkedJoinAlias    map[string]string
	linkedJoinClauses  []string
	lateralJoinClauses []string
	spatialOverrides   map[*SpatialSearchAroundObjectSet][]string
}

func newBuilder(ctx context.Context, ont *spec.CompiledOntology, vis VisMap) *builder {
	markings, enforce := CallerMarkingsFrom(ctx)
	return &builder{
		ont:             ont,
		mainOnt:         MainCompiledFromContext(ctx),
		fedOnts:         FederatedOntologiesFromContext(ctx),
		fedMainOnts:     FederatedMainOntologiesFromContext(ctx),
		fedOverlays:     FederatedScenarioOverlaysFromContext(ctx),
		vis:             vis,
		overlay:         ScenarioOverlayFromContext(ctx),
		orgID:           tenant.OrgFrom(ctx),
		markings:        markings,
		enforceMarkings: enforce,
		rvCompiler:      RestrictedViewCompilerFrom(ctx),
		maskCompiler:    PropertyMaskCompilerFrom(ctx),
	}
}

func (b *builder) lateralJoinsSQL() string {
	if len(b.lateralJoinClauses) == 0 {
		return ""
	}
	return " " + strings.Join(b.lateralJoinClauses, " ")
}

func (b *builder) unmaskPredicateSQL(m *tableMeta, alias string, p *spec.Property) (string, bool, error) {
	if b.inPolicyExpr || b.maskCompiler == nil || m == nil || m.ot == nil || p == nil || p.MaskingPolicy == nil || len(p.MaskingPolicy.Rules) == 0 {
		return "TRUE", false, nil
	}
	b.inPolicyExpr = true
	defer func() { b.inPolicyExpr = false }()
	pred, err := b.maskCompiler(m.ot, p, func(propName string) (string, *spec.Property, error) {
		return b.propExpr(m, alias, propName)
	}, b.raw)
	if err != nil {
		return "", false, err
	}
	if pred == "" || pred == "TRUE" {
		return "TRUE", false, nil
	}
	return pred, true, nil
}

func (b *builder) maskedColSQL(m *tableMeta, alias string, p *spec.Property, rawExpr string) (string, error) {
	pred, active, err := b.unmaskPredicateSQL(m, alias, p)
	if err != nil || !active {
		return rawExpr, err
	}
	pgTyp, err := PGType(p.Type)
	if err != nil {
		return "", err
	}
	if pred == "FALSE" {
		return fmt.Sprintf("NULL::%s", pgTyp), nil
	}
	return fmt.Sprintf("(CASE WHEN (%s) THEN %s ELSE NULL::%s END)", pred, rawExpr, pgTyp), nil
}

func (b *builder) alias() string {
	b.n++
	return fmt.Sprintf("t%d", b.n)
}

func (b *builder) propExpr(m *tableMeta, alias, field string) (string, *spec.Property, error) {
	if m.jsonbElemCol != "" {
		return b.elemFieldExpr(m, field)
	}
	if head, tail, dotted := strings.Cut(field, "."); dotted {
		return b.structFieldExpr(m, alias, head, tail)
	}
	if c, ok := m.byProp[field]; ok {
		if !b.inPolicyExpr {
			b.fields = append(b.fields, QueryField{Type: m.ot.APIName, Field: field})
		}
		expr, err := b.maskedColSQL(m, alias, c.prop, ident(alias, c.name))
		if err != nil {
			return "", nil, err
		}
		return expr, c.prop, nil
	}
	if p := m.ot.Properties[field]; p != nil && p.IsFunctionDerived() {
		return "", nil, fmt.Errorf("%w: %s.%s", ErrFunctionDerivedNotQueryable, m.ot.APIName, field)
	}
	if p := m.ot.Properties[field]; p != nil && p.IsDerived() {
		b.fields = append(b.fields, QueryField{Type: m.ot.APIName, Field: field})
		refs, _ := b.ont.DerivedSources(m.ot.APIName, field)
		for _, r := range refs {
			b.fields = append(b.fields, QueryField{Type: r.Type, Field: r.Field})
		}
		expr, err := b.derivedExpr(m, alias, p, 0)
		if err != nil {
			return "", nil, err
		}
		return expr, p, nil
	}
	if _, exists := m.ot.Properties[field]; exists {
		return "", nil, fmt.Errorf("%w: property %s.%s cannot be queried", ErrInvalidQuery, m.ot.APIName, field)
	}
	return "", nil, fmt.Errorf("%w: unknown property %s.%s", ErrInvalidQuery, m.ot.APIName, field)
}

func (b *builder) column(m *tableMeta, field string) (column, error) {
	c, ok := m.byProp[field]
	if !ok {
		if p, exists := m.ot.Properties[field]; exists {
			if p != nil && p.IsFunctionDerived() {
				return column{}, fmt.Errorf("%w: %s.%s", ErrFunctionDerivedNotQueryable, m.ot.APIName, field)
			}
			return column{}, fmt.Errorf("%w: property %s.%s cannot be queried", ErrInvalidQuery, m.ot.APIName, field)
		}
		return column{}, fmt.Errorf("%w: unknown property %s.%s", ErrInvalidQuery, m.ot.APIName, field)
	}
	b.fields = append(b.fields, QueryField{Type: m.ot.APIName, Field: field})
	return c, nil
}

func (b *builder) bind(p *spec.Property, v any) (string, error) {
	enc, err := encodeValue(p, v)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidQuery, err)
	}
	b.args = append(b.args, enc)
	return placeholder(p, len(b.args)), nil
}

func (b *builder) raw(v any, cast string) string {
	b.args = append(b.args, v)
	return fmt.Sprintf("$%d%s", len(b.args), cast)
}

func orderable(t spec.BaseType) bool {
	switch t {
	case spec.TString, spec.TUUID, spec.TInteger, spec.TLong, spec.TDouble, spec.TDecimal, spec.TDate, spec.TTimestamp:
		return true
	}
	return false
}

func numeric(t spec.BaseType) bool {
	switch t {
	case spec.TInteger, spec.TLong, spec.TDouble, spec.TDecimal:
		return true
	}
	return false
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func (b *builder) cond(m *tableMeta, alias string, w *Where, depth int) (string, error) {
	if w == nil {
		return "TRUE", nil
	}
	op, err := w.op()
	if err != nil {
		return "", err
	}
	switch op {
	case "and", "or":
		list, joiner, empty := w.And, " AND ", "TRUE"
		if op == "or" {
			list, joiner, empty = w.Or, " OR ", "FALSE"
		}
		if len(list) == 0 {
			return empty, nil
		}
		parts := make([]string, 0, len(list))
		for i := range list {
			s, err := b.cond(m, alias, &list[i], depth)
			if err != nil {
				return "", err
			}
			parts = append(parts, "("+s+")")
		}
		return strings.Join(parts, joiner), nil
	case "not":
		s, err := b.cond(m, alias, w.Not, depth)
		if err != nil {
			return "", err
		}
		return "NOT COALESCE((" + s + "), FALSE)", nil // NULL comparisons count as "not matching"
	case "isNull":
		startIdx := len(b.fields)
		if m.jsonbElemCol == "" && !b.inPolicyExpr && b.maskCompiler != nil {
			if c, ok := m.byProp[w.IsNull.Field]; ok && c.prop.MaskingPolicy != nil && len(c.prop.MaskingPolicy.Rules) > 0 {
				b.fields = append(b.fields, QueryField{Type: m.ot.APIName, Field: w.IsNull.Field, NullCheckOnly: true})
				pred, active, err := b.unmaskPredicateSQL(m, alias, c.prop)
				if err != nil {
					return "", err
				}
				if active {
					if pred == "FALSE" {
						return "FALSE", nil
					}
					return fmt.Sprintf("((%s) AND (%s IS NULL))", pred, ident(alias, c.name)), nil
				}
				return ident(alias, c.name) + " IS NULL", nil
			}
		}
		col, _, err := b.propExpr(m, alias, w.IsNull.Field)
		if err != nil {
			return "", err
		}
		for i := startIdx; i < len(b.fields); i++ {
			b.fields[i].NullCheckOnly = true
		}
		return col + " IS NULL", nil
	case "in":
		col, prop, err := b.propExpr(m, alias, w.In.Field)
		if err != nil {
			return "", err
		}
		if len(w.In.Values) == 0 {
			return "FALSE", nil
		}
		phs := make([]string, 0, len(w.In.Values))
		for _, v := range w.In.Values {
			if v == nil {
				return "", fmt.Errorf("%w: in() values must not be null (use isNull)", ErrInvalidQuery)
			}
			ph, err := b.bind(prop, v)
			if err != nil {
				return "", err
			}
			phs = append(phs, ph)
		}
		return col + " IN (" + strings.Join(phs, ", ") + ")", nil
	case "link":
		if m.jsonbElemCol != "" {
			return "", fmt.Errorf("%w: link predicates cannot be used inside elemMatch", ErrInvalidQuery)
		}
		return b.link(m, alias, w.Link, depth)
	case "elemMatch":
		return b.elemMatchSQL(m, alias, w.ElemMatch, depth)
	case "withinDistance":
		return b.geoWithinDistanceSQL(m, alias, w.WithinDistance)
	case "withinBoundingBox":
		return b.geoWithinBoundingBoxSQL(m, alias, w.WithinBoundingBox)
	case "withinPolygon":
		return b.geoShapePredicateSQL(m, alias, "withinPolygon", w.WithinPolygon)
	case "intersects":
		return b.geoShapePredicateSQL(m, alias, "intersects", w.Intersects)
	case "geoContains":
		return b.geoShapePredicateSQL(m, alias, "geoContains", w.GeoContains)
	}

	var cmp *Cmp
	sqlOp := ""
	switch op {
	case "eq":
		cmp, sqlOp = w.Eq, "="
	case "gt":
		cmp, sqlOp = w.Gt, ">"
	case "gte":
		cmp, sqlOp = w.Gte, ">="
	case "lt":
		cmp, sqlOp = w.Lt, "<"
	case "lte":
		cmp, sqlOp = w.Lte, "<="
	case "contains":
		cmp = w.Contains
	case "startsWith":
		cmp = w.StartsWith
	}
	col, prop, err := b.propExpr(m, alias, cmp.Field)
	if err != nil {
		return "", err
	}
	base := prop.Type.Base
	switch op {
	case "eq":
		if cmp.Value == nil {
			return col + " IS NULL", nil
		}
		ph, err := b.bind(prop, cmp.Value)
		if err != nil {
			return "", err
		}
		return col + " = " + ph, nil
	case "contains":
		switch base {
		case spec.TString:
			s, ok := cmp.Value.(string)
			if !ok {
				return "", fmt.Errorf("%w: contains on %s needs a string", ErrInvalidQuery, cmp.Field)
			}
			return col + " ILIKE " + b.raw("%"+likeEscaper.Replace(s)+"%", "") + ` ESCAPE '\'`, nil
		case spec.TArray:
			if cmp.Value == nil {
				return "", fmt.Errorf("%w: contains needs a value", ErrInvalidQuery)
			}
			enc, err := json.Marshal([]any{cmp.Value})
			if err != nil {
				return "", fmt.Errorf("%w: %v", ErrInvalidQuery, err)
			}
			return col + " @> " + b.raw(string(enc), "::text::jsonb"), nil
		}
		return "", fmt.Errorf("%w: contains is only supported on string and array properties", ErrInvalidQuery)
	case "startsWith":
		s, ok := cmp.Value.(string)
		if base != spec.TString || !ok {
			return "", fmt.Errorf("%w: startsWith needs a string property and a string value", ErrInvalidQuery)
		}
		return col + " LIKE " + b.raw(likeEscaper.Replace(s)+"%", "") + ` ESCAPE '\'`, nil
	}
	if !orderable(base) {
		return "", fmt.Errorf("%w: %s is not supported on %s (%s)", ErrInvalidQuery, op, cmp.Field, prop.Type)
	}
	if cmp.Value == nil {
		return "", fmt.Errorf("%w: %s needs a value", ErrInvalidQuery, op)
	}
	ph, err := b.bind(prop, cmp.Value)
	if err != nil {
		return "", err
	}
	return col + " " + sqlOp + " " + ph, nil
}

func (b *builder) link(m *tableMeta, alias string, l *LinkCmp, depth int) (string, error) {
	if depth >= MaxLinkDepth {
		return "", fmt.Errorf("%w: link filters may be nested at most %d deep", ErrInvalidQuery, MaxLinkDepth)
	}
	// Support multi-hop dotted paths up to MaxLinkDepth (e.g. "aircraft.parts").
	if head, tail, dotted := strings.Cut(l.Path, "."); dotted {
		nested := &Where{Link: &LinkCmp{Path: tail, Where: l.Where}}
		return b.link(m, alias, &LinkCmp{Path: head, Where: nested}, depth+1)
	}
	rl, err := resolveLink(b.ont, m.ot.APIName, l.Path)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidQuery, err)
	}
	tm, err := meta(b.ont, rl.target)
	if err != nil {
		return "", err
	}
	t := b.alias()
	sub, err := b.cond(tm, t, l.Where, depth+1)
	if err != nil {
		return "", err
	}
	access, err := b.accessCond(tm, t)
	if err != nil {
		return "", err
	}
	if access != "TRUE" {
		sub = "(" + sub + ") AND (" + access + ")"
	}
	return b.linkExistsSQL(m, alias, rl, tm, t, sub)
}

// OrderBy sorts search results.
type OrderBy struct {
	Field     string `json:"field"`
	Direction string `json:"direction,omitempty"` // asc (default) | desc
}

// QueryFields validates a filter (plus extra root-type fields) and lists every property it reads,
// including properties of linked object types and underlying sources of derived properties.
func QueryFields(ont *spec.CompiledOntology, typ string, w *Where, extra []string) ([]QueryField, error) {
	m, err := meta(ont, typ)
	if err != nil {
		return nil, err
	}
	b := &builder{ont: ont}
	if _, err := b.cond(m, "t0", w, 0); err != nil {
		return nil, err
	}
	for _, f := range extra {
		if _, _, err := b.propOrLinkedExpr(m, "t0", f); err != nil {
			return nil, err
		}
	}
	return b.fields, nil
}

// SearchQuery is one page of an object-set search.
type SearchQuery struct {
	Where   *Where
	OrderBy []OrderBy
	// After continues a search behind the object at this position (Object.Position); nil starts at the beginning.
	After *Position
	Limit int
	// RestrictPKs, when non-nil, limits the search to those primary keys (1-phase push-down).
	RestrictPKs []string
	// Scope, when non-nil, limits the search by a 2-phase relational scope predicate.
	Scope *RowScope
	// Vis carries row-level visibility for any linked types referenced by derived properties or link filters.
	Vis VisMap
}

// Search returns live objects matching q, with their positions, and whether more rows follow.
func (s *Store) Search(ctx context.Context, ont *spec.CompiledOntology, typ string, q SearchQuery) ([]*Object, bool, error) {
	limit := searchLimit(q.Limit)
	var out []*Object
	err := s.withQueryDB(ctx, func(db DB) error {
		if err := rootByKeys(ctx, db, ont, typ, q.RestrictPKs, &q.Scope, &q.Vis); err != nil {
			return fmt.Errorf("search %s: %w", typ, err)
		}
		for _, r := range q.After.Ranges(false, nil) {
			sql, args, scan, err := compileSearchSQL(ctx, ont, typ, q, r, limit+1-len(out), ScenarioOverlayFromContext(ctx))
			if err != nil {
				return err
			}
			rows, err := db.Query(ctx, sql, args...)
			if err != nil {
				return fmt.Errorf("search %s: %w", typ, err)
			}
			found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*Object, error) { return scan(row.Scan) })
			if err != nil {
				return fmt.Errorf("search %s: %w", typ, err)
			}
			if out = append(out, found...); len(out) > limit {
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, nil
}

// Metric is one aggregate (count, countDistinct, sum, avg, min, max, percentile/p50/p90/p95/p99).
type Metric struct {
	Op         string   `json:"op"`
	Field      string   `json:"field,omitempty"`
	Name       string   `json:"name,omitempty"`
	Percentile *float64 `json:"percentile,omitempty"`
}

// MetricName is the key a metric's value is reported under.
func MetricName(mt Metric) string {
	if mt.Name != "" {
		return mt.Name
	}
	op := strings.ToLower(strings.TrimSpace(mt.Op))
	if op == "percentile" && mt.Percentile != nil {
		pct := *mt.Percentile * 100
		label := fmt.Sprintf("p%g", pct)
		if mt.Field == "" {
			return label
		}
		return label + "_" + mt.Field
	}
	if op == "distinct_count" || op == "count_distinct" || op == "countdistinct" {
		op = "countDistinct"
	}
	if mt.Field == "" {
		return op
	}
	return op + "_" + mt.Field
}

// AggQuery aggregates live objects matching Where.
type AggQuery struct {
	Where          *Where
	GroupBy        []string
	GroupByBuckets []GroupBucket
	Metrics        []Metric
	Limit          int
	RestrictPKs    []string
	Scope          *RowScope
	Vis            VisMap
}

// AggRow is one aggregation group. When grouping by a geohash bucket, Centroid and BBox carry
// the cluster point centroid and WGS84 geohash cell envelope.
type AggRow struct {
	Group    map[string]any  `json:"group,omitempty"`
	Metrics  map[string]any  `json:"metrics"`
	Centroid *GeoPoint       `json:"centroid,omitempty"`
	BBox     *GeoBoundingBox `json:"bbox,omitempty"`
}

func exprCastForRead(expr string, p *spec.Property) string {
	switch {
	case p.Type.Base == spec.TGeoPoint:
		return fmt.Sprintf("CASE WHEN (%[1]s) IS NULL THEN NULL ELSE jsonb_build_object('lat', ST_Y((%[1]s)::geometry), 'lon', ST_X((%[1]s)::geometry))::text END", expr)
	case p.Type.Base == spec.TGeoShape:
		return fmt.Sprintf("CASE WHEN (%[1]s) IS NULL THEN NULL ELSE ST_AsGeoJSON(%[1]s) END", expr)
	case p.Type.Base == spec.TUUID, p.Type.Base == spec.TDecimal, p.Type.Base == spec.TDate, isJSONType(p.Type):
		return "(" + expr + ")::text"
	}
	return expr
}

func valueExpr(alias string, c column) string {
	return exprCastForRead(ident(alias, c.name), c.prop)
}

type metricCol struct {
	name string
	op   string
	prop *spec.Property
}

// Aggregate computes metrics per group; the bool reports that more groups than Limit exist.
func (s *Store) Aggregate(ctx context.Context, ont *spec.CompiledOntology, typ string, q AggQuery) ([]AggRow, bool, error) {
	res, more, err := s.aggregate(ctx, func(db DB) (string, []any, []groupCol, []metricCol, int, error) {
		if err := rootByKeys(ctx, db, ont, typ, q.RestrictPKs, &q.Scope, &q.Vis); err != nil {
			return "", nil, nil, nil, 0, err
		}
		return compileAggregateSQL(ctx, ont, typ, q, ScenarioOverlayFromContext(ctx))
	})
	if err != nil {
		return nil, false, fmt.Errorf("aggregate %s: %w", typ, err)
	}
	return res, more, nil
}

func scanAggRows(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}, groups []groupCol, metrics []metricCol, limit int) ([]AggRow, bool, error) {
	ghIdx := geohashGroupIndex(groups)
	extraCentroidCols := 0
	if ghIdx >= 0 {
		extraCentroidCols = 2
	}
	nCols := len(groups) + len(metrics) + extraCentroidCols
	var out []AggRow
	for rows.Next() {
		vals := make([]any, nCols)
		dest := make([]any, nCols)
		for i := range vals {
			dest[i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, false, err
		}
		row := AggRow{Metrics: make(map[string]any, len(metrics))}
		if len(groups) > 0 {
			row.Group = make(map[string]any, len(groups))
			for i, g := range groups {
				if g.prop != nil {
					row.Group[g.key] = decodeValue(g.prop, vals[i])
				} else {
					row.Group[g.key] = vals[i]
				}
			}
		}
		for j, mc := range metrics {
			v := vals[len(groups)+j]
			if mc.prop != nil && (mc.op == "min" || mc.op == "max") {
				v = decodeValue(mc.prop, v)
			}
			row.Metrics[mc.name] = v
		}
		if ghIdx >= 0 {
			latVal := vals[len(groups)+len(metrics)]
			lonVal := vals[len(groups)+len(metrics)+1]
			if lat, ok1 := toFloat64(latVal); ok1 {
				if lon, ok2 := toFloat64(lonVal); ok2 {
					row.Centroid = &GeoPoint{Lat: lat, Lon: lon}
				}
			}
			if hashStr, ok := row.Group[groups[ghIdx].key].(string); ok && hashStr != "" {
				if bbox, center, err := DecodeGeohashBounds(hashStr); err == nil {
					row.BBox = &bbox
					if row.Centroid == nil {
						row.Centroid = &center
					}
				}
			}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, nil
}
