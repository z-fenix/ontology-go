package search

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// Sentinel errors returned by CompileWhere so callers can map them to stable HTTP error codes.
var (
	ErrUnsupportedFilter = errors.New("filter operator is not supported in search")
	ErrFieldNotIndexed   = errors.New("property is not indexed for search filtering")
)

// CompileWhere translates a scalar objstore.Where tree into an OpenSearch Query DSL filter clause,
// returning every referenced property as an objstore.QueryField so callers can run clearance checks
// BEFORE reporting whether a field is indexed or matched.
func CompileWhere(ot *spec.ObjectType, w *objstore.Where) (map[string]any, []objstore.QueryField, error) {
	if w == nil {
		return nil, nil, nil
	}
	texts := textFieldSet(ot)
	var fields []objstore.QueryField
	var unindexed []string

	recordProp := func(name string) (*spec.Property, string, error) {
		if head, tail, dotted := strings.Cut(name, "."); dotted {
			root := ot.Properties[head]
			if root == nil {
				return nil, "", fmt.Errorf("%w: unknown property %s.%s", objstore.ErrInvalidQuery, ot.APIName, head)
			}
			fields = append(fields, objstore.QueryField{Type: ot.APIName, Field: head})
			if root.Type.Base != spec.TStruct || len(root.Fields) == 0 {
				return nil, "", fmt.Errorf("%w: %s.%s is not a typed struct", objstore.ErrInvalidQuery, ot.APIName, head)
			}
			sf, ok := spec.LookupStructField(root.Fields, strings.Split(tail, "."))
			if !ok {
				return nil, "", fmt.Errorf("%w: unknown struct field %s.%s", objstore.ErrInvalidQuery, ot.APIName, name)
			}
			if !root.Indexable() || sf.Type.Base == spec.TArray || (sf.Type.Base == spec.TStruct && len(sf.Fields) == 0) {
				unindexed = append(unindexed, head)
			}
			synth := &spec.Property{APIName: name, Type: sf.Type, ValueType: sf.ValueType, Constraints: sf.Constraints}
			return synth, objstore.ColumnName(root) + "." + tail, nil
		}
		p := ot.Properties[name]
		if p == nil {
			return nil, "", fmt.Errorf("%w: unknown property %s.%s", objstore.ErrInvalidQuery, ot.APIName, name)
		}
		fields = append(fields, objstore.QueryField{Type: ot.APIName, Field: name})
		if !p.Indexable() || p.Type.Base == spec.TVector || p.Type.Base == spec.TArray || (p.Type.Base == spec.TStruct && len(p.Fields) == 0) {
			unindexed = append(unindexed, name)
		}
		col := objstore.ColumnName(p)
		if (p.Type.Base == spec.TString || p.Type.Base == spec.TAttachment) && texts[p.APIName] {
			col += ".keyword"
		}
		return p, col, nil
	}

	var walk func(cur *objstore.Where) (map[string]any, error)
	walk = func(cur *objstore.Where) (map[string]any, error) {
		var ops []string
		add := func(set bool, n string) {
			if set {
				ops = append(ops, n)
			}
		}
		add(cur.And != nil, "and")
		add(cur.Or != nil, "or")
		add(cur.Not != nil, "not")
		add(cur.Eq != nil, "eq")
		add(cur.Gt != nil, "gt")
		add(cur.Gte != nil, "gte")
		add(cur.Lt != nil, "lt")
		add(cur.Lte != nil, "lte")
		add(cur.In != nil, "in")
		add(cur.Contains != nil, "contains")
		add(cur.StartsWith != nil, "startsWith")
		add(cur.IsNull != nil, "isNull")
		add(cur.WithinDistance != nil, "withinDistance")
		add(cur.WithinBoundingBox != nil, "withinBoundingBox")
		add(cur.WithinPolygon != nil, "withinPolygon")
		add(cur.Intersects != nil, "intersects")
		add(cur.GeoContains != nil, "geoContains")
		add(cur.Link != nil, "link")
		if len(ops) != 1 {
			return nil, fmt.Errorf("%w: each condition needs exactly one operator, got %v", objstore.ErrInvalidQuery, ops)
		}

		switch ops[0] {
		case "link":
			return nil, fmt.Errorf("%w: link filters are not supported in text/semantic/hybrid search", ErrUnsupportedFilter)
		case "and":
			clauses := make([]any, 0, len(cur.And))
			for i := range cur.And {
				sub, err := walk(&cur.And[i])
				if err != nil {
					return nil, err
				}
				clauses = append(clauses, sub)
			}
			return map[string]any{"bool": map[string]any{"filter": clauses}}, nil
		case "or":
			if len(cur.Or) == 0 {
				return map[string]any{"ids": map[string]any{"values": []any{}}}, nil
			}
			clauses := make([]any, 0, len(cur.Or))
			for i := range cur.Or {
				sub, err := walk(&cur.Or[i])
				if err != nil {
					return nil, err
				}
				clauses = append(clauses, sub)
			}
			return map[string]any{"bool": map[string]any{"should": clauses, "minimum_should_match": 1}}, nil
		case "not":
			sub, err := walk(cur.Not)
			if err != nil {
				return nil, err
			}
			return map[string]any{"bool": map[string]any{"must_not": []any{sub}}}, nil
		case "isNull":
			_, col, err := recordProp(cur.IsNull.Field)
			if err != nil {
				return nil, err
			}
			return map[string]any{"bool": map[string]any{"must_not": map[string]any{"exists": map[string]any{"field": col}}}}, nil
		case "eq":
			p, col, err := recordProp(cur.Eq.Field)
			if err != nil {
				return nil, err
			}
			if cur.Eq.Value == nil {
				return map[string]any{"bool": map[string]any{"must_not": map[string]any{"exists": map[string]any{"field": col}}}}, nil
			}
			val, err := coerceSearchScalar(p, cur.Eq.Value)
			if err != nil {
				return nil, err
			}
			return map[string]any{"term": map[string]any{col: val}}, nil
		case "gt", "gte", "lt", "lte":
			var cmp *objstore.Cmp
			switch ops[0] {
			case "gt":
				cmp = cur.Gt
			case "gte":
				cmp = cur.Gte
			case "lt":
				cmp = cur.Lt
			case "lte":
				cmp = cur.Lte
			}
			p, col, err := recordProp(cmp.Field)
			if err != nil {
				return nil, err
			}
			if !p.Type.Base.IsNumeric() && !p.Type.Base.IsTemporal() && p.Type.Base != spec.TString {
				return nil, fmt.Errorf("%w: %s cannot be used on %s.%s", objstore.ErrInvalidQuery, ops[0], ot.APIName, p.APIName)
			}
			val, err := coerceSearchScalar(p, cmp.Value)
			if err != nil {
				return nil, err
			}
			return map[string]any{"range": map[string]any{col: map[string]any{ops[0]: val}}}, nil
		case "in":
			p, col, err := recordProp(cur.In.Field)
			if err != nil {
				return nil, err
			}
			if len(cur.In.Values) == 0 {
				return map[string]any{"ids": map[string]any{"values": []any{}}}, nil
			}
			vals := make([]any, 0, len(cur.In.Values))
			for _, raw := range cur.In.Values {
				val, err := coerceSearchScalar(p, raw)
				if err != nil {
					return nil, err
				}
				vals = append(vals, val)
			}
			return map[string]any{"terms": map[string]any{col: vals}}, nil
		case "startsWith":
			p, col, err := recordProp(cur.StartsWith.Field)
			if err != nil {
				return nil, err
			}
			if p.Type.Base != spec.TString && p.Type.Base != spec.TAttachment {
				return nil, fmt.Errorf("%w: startsWith requires a string property, got %s", objstore.ErrInvalidQuery, p.Type.Base)
			}
			s, ok := cur.StartsWith.Value.(string)
			if !ok {
				return nil, fmt.Errorf("%w: startsWith value for %s must be a string", objstore.ErrInvalidQuery, p.APIName)
			}
			return map[string]any{"prefix": map[string]any{col: s}}, nil
		case "contains":
			p, col, err := recordProp(cur.Contains.Field)
			if err != nil {
				return nil, err
			}
			if p.Type.Base != spec.TString && p.Type.Base != spec.TAttachment {
				return nil, fmt.Errorf("%w: contains in search requires a string property, got %s", ErrUnsupportedFilter, p.Type.Base)
			}
			s, ok := cur.Contains.Value.(string)
			if !ok {
				return nil, fmt.Errorf("%w: contains value for %s must be a string", objstore.ErrInvalidQuery, p.APIName)
			}
			return map[string]any{
				"wildcard": map[string]any{
					col: map[string]any{
						"value":            "*" + escapeWildcard(s) + "*",
						"case_insensitive": true,
					},
				},
			}, nil
		case "withinDistance":
			wd := cur.WithinDistance
			if err := wd.Center.Validate(); err != nil {
				return nil, fmt.Errorf("%w: withinDistance center: %v", objstore.ErrInvalidQuery, err)
			}
			if math.IsNaN(wd.DistanceMeters) || math.IsInf(wd.DistanceMeters, 0) || wd.DistanceMeters < 0 {
				return nil, fmt.Errorf("%w: withinDistance distanceMeters must be >= 0", objstore.ErrInvalidQuery)
			}
			p, col, err := recordProp(wd.Field)
			if err != nil {
				return nil, err
			}
			if p.Type.Base != spec.TGeoPoint {
				return nil, fmt.Errorf("%w: withinDistance requires a geopoint property, got %s", objstore.ErrInvalidQuery, p.Type.Base)
			}
			return map[string]any{
				"geo_distance": map[string]any{
					"distance": fmt.Sprintf("%gm", wd.DistanceMeters),
					col:        map[string]any{"lat": wd.Center.Lat, "lon": wd.Center.Lon},
				},
			}, nil
		case "withinBoundingBox":
			wb := cur.WithinBoundingBox
			if err := wb.TopLeft.Validate(); err != nil {
				return nil, fmt.Errorf("%w: withinBoundingBox topLeft: %v", objstore.ErrInvalidQuery, err)
			}
			if err := wb.BottomRight.Validate(); err != nil {
				return nil, fmt.Errorf("%w: withinBoundingBox bottomRight: %v", objstore.ErrInvalidQuery, err)
			}
			if wb.TopLeft.Lat < wb.BottomRight.Lat {
				return nil, fmt.Errorf("%w: withinBoundingBox topLeft.lat must be >= bottomRight.lat", objstore.ErrInvalidQuery)
			}
			p, col, err := recordProp(wb.Field)
			if err != nil {
				return nil, err
			}
			if p.Type.Base != spec.TGeoPoint {
				return nil, fmt.Errorf("%w: withinBoundingBox requires a geopoint property, got %s", objstore.ErrInvalidQuery, p.Type.Base)
			}
			return map[string]any{
				"geo_bounding_box": map[string]any{
					col: map[string]any{
						"top_left":     map[string]any{"lat": wb.TopLeft.Lat, "lon": wb.TopLeft.Lon},
						"bottom_right": map[string]any{"lat": wb.BottomRight.Lat, "lon": wb.BottomRight.Lon},
					},
				},
			}, nil
		case "withinPolygon", "intersects", "geoContains":
			var gc *objstore.GeoShapeCmp
			relation := "intersects"
			switch ops[0] {
			case "withinPolygon":
				gc, relation = cur.WithinPolygon, "within"
			case "intersects":
				gc, relation = cur.Intersects, "intersects"
			case "geoContains":
				gc, relation = cur.GeoContains, "contains"
			}
			shape, err := objstore.ParseGeoShapeValue(gc.Shape)
			if err != nil {
				return nil, fmt.Errorf("%w: %s shape: %v", objstore.ErrInvalidQuery, ops[0], err)
			}
			if ops[0] == "withinPolygon" && shape.Type != "Polygon" && shape.Type != "MultiPolygon" {
				return nil, fmt.Errorf("%w: withinPolygon requires a Polygon or MultiPolygon shape, got %s", objstore.ErrInvalidQuery, shape.Type)
			}
			p, col, err := recordProp(gc.Field)
			if err != nil {
				return nil, err
			}
			if p.Type.Base != spec.TGeoPoint && p.Type.Base != spec.TGeoShape {
				return nil, fmt.Errorf("%w: %s requires a geopoint or geoshape property, got %s", objstore.ErrInvalidQuery, ops[0], p.Type.Base)
			}
			if ops[0] == "geoContains" && p.Type.Base != spec.TGeoShape {
				return nil, fmt.Errorf("%w: geoContains requires a geoshape property, got %s", objstore.ErrInvalidQuery, p.Type.Base)
			}
			return map[string]any{
				"geo_shape": map[string]any{
					col: map[string]any{
						"shape":    shape.ToMap(),
						"relation": relation,
					},
				},
			}, nil
		}
		return nil, fmt.Errorf("%w: unsupported operator %s", objstore.ErrInvalidQuery, ops[0])
	}

	dsl, err := walk(w)
	if err != nil {
		return nil, fields, err
	}
	if len(unindexed) > 0 {
		return nil, fields, fmt.Errorf("%w: %s.%s", ErrFieldNotIndexed, ot.APIName, unindexed[0])
	}
	return dsl, fields, nil
}

func escapeWildcard(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`)
	return r.Replace(s)
}

func coerceSearchScalar(p *spec.Property, v any) (any, error) {
	if v == nil {
		return nil, fmt.Errorf("%w: %s value must not be null", objstore.ErrInvalidQuery, p.APIName)
	}
	switch p.Type.Base {
	case spec.TString, spec.TUUID, spec.TAttachment:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%w: %s expects a string", objstore.ErrInvalidQuery, p.APIName)
		}
		return s, nil
	case spec.TBoolean:
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("%w: %s expects a boolean", objstore.ErrInvalidQuery, p.APIName)
		}
		return b, nil
	case spec.TInteger, spec.TLong:
		switch x := v.(type) {
		case int:
			return int64(x), nil
		case int64:
			return x, nil
		case float64:
			if x == math.Trunc(x) {
				return int64(x), nil
			}
		case json.Number:
			if n, err := x.Int64(); err == nil {
				return n, nil
			}
		}
		return nil, fmt.Errorf("%w: %s expects an integer", objstore.ErrInvalidQuery, p.APIName)
	case spec.TDouble, spec.TDecimal:
		switch x := v.(type) {
		case float64:
			return x, nil
		case int:
			return float64(x), nil
		case int64:
			return float64(x), nil
		case json.Number:
			if f, err := x.Float64(); err == nil {
				return f, nil
			}
		case string:
			if f, err := strconv.ParseFloat(x, 64); err == nil {
				return f, nil
			}
		}
		return nil, fmt.Errorf("%w: %s expects a number", objstore.ErrInvalidQuery, p.APIName)
	case spec.TDate:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%w: %s expects YYYY-MM-DD", objstore.ErrInvalidQuery, p.APIName)
		}
		if _, err := time.Parse(time.DateOnly, s); err != nil {
			return nil, fmt.Errorf("%w: %s expects YYYY-MM-DD", objstore.ErrInvalidQuery, p.APIName)
		}
		return s, nil
	case spec.TTimestamp:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%w: %s expects RFC 3339 timestamp", objstore.ErrInvalidQuery, p.APIName)
		}
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return nil, fmt.Errorf("%w: %s expects RFC 3339 timestamp", objstore.ErrInvalidQuery, p.APIName)
		}
		return t.UTC().Format(time.RFC3339Nano), nil
	}
	return nil, fmt.Errorf("%w: %s cannot be filtered in search", ErrFieldNotIndexed, p.APIName)
}
