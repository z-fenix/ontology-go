package objstore

import (
	"fmt"
	"strings"
	"time"

	"github.com/acme/ontology/internal/spec"
)

// EvalWhere evaluates a scalar/spatial/struct/elemMatch Where predicate in memory against an object's property map.
// Used for Scenario Overlay fusion in full-text / semantic / hybrid search.
// Link predicates cannot be evaluated purely from a single row's props and return (false, ErrInvalidQuery).
func EvalWhere(ot *spec.ObjectType, props map[string]any, w *Where) (bool, error) {
	return EvalWhereWithMask(ot, props, w, nil)
}

// EvalWhereWithMask evaluates w in memory while treating any property where isMasked(rootProp) returns true
// as inaccessible (zero filter side-channel, including isNull returning false on masked cells).
func EvalWhereWithMask(ot *spec.ObjectType, props map[string]any, w *Where, isMasked func(propName string) (bool, error)) (bool, error) {
	if w == nil {
		return true, nil
	}
	op, err := w.op()
	if err != nil {
		return false, err
	}
	checkMasked := func(field string) (bool, error) {
		if isMasked == nil {
			return false, nil
		}
		root := field
		if head, _, dotted := strings.Cut(field, "."); dotted {
			root = head
		}
		return isMasked(root)
	}
	switch op {
	case "and":
		for i := range w.And {
			ok, err := EvalWhereWithMask(ot, props, &w.And[i], isMasked)
			if err != nil || !ok {
				return false, err
			}
		}
		return true, nil
	case "or":
		for i := range w.Or {
			ok, err := EvalWhereWithMask(ot, props, &w.Or[i], isMasked)
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
		}
		return false, nil
	case "not":
		ok, err := EvalWhereWithMask(ot, props, w.Not, isMasked)
		if err != nil {
			return false, err
		}
		return !ok, nil
	case "link":
		return false, fmt.Errorf("%w: link predicates cannot be evaluated in memory", ErrInvalidQuery)
	case "elemMatch":
		if w.ElemMatch == nil || strings.TrimSpace(w.ElemMatch.Field) == "" || w.ElemMatch.Where == nil {
			return false, fmt.Errorf("%w: elemMatch requires field and where", ErrInvalidQuery)
		}
		if masked, merr := checkMasked(w.ElemMatch.Field); merr != nil || masked {
			return false, merr
		}
		val, t, fields, err := lookupEvalPropFull(ot, props, w.ElemMatch.Field)
		if err != nil {
			return false, err
		}
		if t.Base != spec.TArray || t.Elem == nil || t.Elem.Base != spec.TStruct || len(fields) == 0 {
			return false, fmt.Errorf("%w: elemMatch requires typed array<struct> property %s", ErrInvalidQuery, w.ElemMatch.Field)
		}
		list, ok := val.([]any)
		if !ok {
			return false, nil
		}
		elemOT := &spec.ObjectType{APIName: ot.APIName + "." + w.ElemMatch.Field, Properties: make(map[string]*spec.Property, len(fields))}
		for fn, sf := range fields {
			elemOT.Properties[fn] = &spec.Property{
				APIName:     fn,
				Type:        sf.Type,
				Required:    sf.Required,
				ValueType:   sf.ValueType,
				Constraints: sf.Constraints,
				Fields:      sf.Fields,
				FieldOrder:  sf.FieldOrder,
			}
		}
		for _, item := range list {
			em, ok := item.(map[string]any)
			if !ok || em == nil {
				continue
			}
			matched, err := EvalWhereWithMask(elemOT, em, w.ElemMatch.Where, nil)
			if err != nil {
				return false, err
			}
			if matched {
				return true, nil
			}
		}
		return false, nil
	case "isNull":
		if masked, merr := checkMasked(w.IsNull.Field); merr != nil || masked {
			return false, merr
		}
		val, _, err := lookupEvalProp(ot, props, w.IsNull.Field)
		if err != nil {
			return false, err
		}
		return val == nil, nil
	case "in":
		if masked, merr := checkMasked(w.In.Field); merr != nil || masked {
			return false, merr
		}
		val, t, err := lookupEvalProp(ot, props, w.In.Field)
		if err != nil || val == nil {
			return false, err
		}
		for _, item := range w.In.Values {
			if cmpValues(t.Base, val, item) == 0 {
				return true, nil
			}
		}
		return false, nil
	case "withinDistance":
		val, t, err := lookupEvalProp(ot, props, w.WithinDistance.Field)
		if err != nil || val == nil {
			return false, err
		}
		switch t.Base {
		case spec.TGeoPoint:
			gp, err := ParseGeoPointValue(val)
			if err != nil {
				return false, nil
			}
			return HaversineMeters(gp, w.WithinDistance.Center) <= w.WithinDistance.DistanceMeters, nil
		case spec.TGeoShape:
			gs, err := ParseGeoShapeValue(val)
			if err != nil {
				return false, nil
			}
			return GeoShapeMinDistanceMeters(gs, w.WithinDistance.Center) <= w.WithinDistance.DistanceMeters, nil
		default:
			return false, fmt.Errorf("%w: %s is not geopoint or geoshape", ErrInvalidQuery, w.WithinDistance.Field)
		}
	case "withinBoundingBox":
		val, t, err := lookupEvalProp(ot, props, w.WithinBoundingBox.Field)
		if err != nil || val == nil {
			return false, err
		}
		if t.Base == spec.TGeoPoint {
			gp, err := ParseGeoPointValue(val)
			if err != nil {
				return false, nil
			}
			return InBoundingBox(gp, w.WithinBoundingBox.TopLeft, w.WithinBoundingBox.BottomRight), nil
		}
		if t.Base == spec.TGeoShape {
			gs, err := ParseGeoShapeValue(val)
			if err != nil {
				return false, nil
			}
			bboxPoly, err := ParseGeoShapeValue(map[string]any{
				"type": "Polygon",
				"coordinates": [][][]float64{{
					{w.WithinBoundingBox.TopLeft.Lon, w.WithinBoundingBox.BottomRight.Lat},
					{w.WithinBoundingBox.BottomRight.Lon, w.WithinBoundingBox.BottomRight.Lat},
					{w.WithinBoundingBox.BottomRight.Lon, w.WithinBoundingBox.TopLeft.Lat},
					{w.WithinBoundingBox.TopLeft.Lon, w.WithinBoundingBox.TopLeft.Lat},
					{w.WithinBoundingBox.TopLeft.Lon, w.WithinBoundingBox.BottomRight.Lat},
				}},
			})
			if err != nil {
				return false, nil
			}
			return GeoShapeIntersects(gs, bboxPoly), nil
		}
		return false, fmt.Errorf("%w: %s is not geopoint or geoshape", ErrInvalidQuery, w.WithinBoundingBox.Field)
	case "withinPolygon":
		poly, err := ParseGeoShapeValue(w.WithinPolygon.Shape)
		if err != nil {
			return false, fmt.Errorf("%w: withinPolygon shape: %v", ErrInvalidQuery, err)
		}
		val, t, err := lookupEvalProp(ot, props, w.WithinPolygon.Field)
		if err != nil || val == nil {
			return false, err
		}
		if t.Base != spec.TGeoPoint && t.Base != spec.TGeoShape {
			return false, fmt.Errorf("%w: %s is not geopoint or geoshape", ErrInvalidQuery, w.WithinPolygon.Field)
		}
		cand, err := shapeFromValue(t.Base, val)
		if err != nil {
			return false, nil
		}
		return GeoShapeContains(poly, cand), nil
	case "intersects":
		target, err := ParseGeoShapeValue(w.Intersects.Shape)
		if err != nil {
			return false, fmt.Errorf("%w: intersects shape: %v", ErrInvalidQuery, err)
		}
		val, t, err := lookupEvalProp(ot, props, w.Intersects.Field)
		if err != nil || val == nil {
			return false, err
		}
		if t.Base != spec.TGeoPoint && t.Base != spec.TGeoShape {
			return false, fmt.Errorf("%w: %s is not geopoint or geoshape", ErrInvalidQuery, w.Intersects.Field)
		}
		cand, err := shapeFromValue(t.Base, val)
		if err != nil {
			return false, nil
		}
		return GeoShapeIntersects(cand, target), nil
	case "geoContains":
		target, err := ParseGeoShapeValue(w.GeoContains.Shape)
		if err != nil {
			return false, fmt.Errorf("%w: geoContains shape: %v", ErrInvalidQuery, err)
		}
		val, t, err := lookupEvalProp(ot, props, w.GeoContains.Field)
		if err != nil || val == nil {
			return false, err
		}
		if t.Base != spec.TGeoShape {
			return false, fmt.Errorf("%w: %s is not geoshape", ErrInvalidQuery, w.GeoContains.Field)
		}
		cand, err := ParseGeoShapeValue(val)
		if err != nil {
			return false, nil
		}
		return GeoShapeContains(cand, target), nil
	}

	var cmp *Cmp
	switch op {
	case "eq":
		cmp = w.Eq
	case "gt":
		cmp = w.Gt
	case "gte":
		cmp = w.Gte
	case "lt":
		cmp = w.Lt
	case "lte":
		cmp = w.Lte
	case "contains":
		cmp = w.Contains
	case "startsWith":
		cmp = w.StartsWith
	}
	if masked, merr := checkMasked(cmp.Field); merr != nil || masked {
		return false, merr
	}
	val, t, err := lookupEvalProp(ot, props, cmp.Field)
	if err != nil {
		return false, err
	}
	if op == "eq" && cmp.Value == nil {
		return val == nil, nil
	}
	if val == nil || cmp.Value == nil {
		return false, nil
	}
	switch op {
	case "eq":
		return cmpValues(t.Base, val, cmp.Value) == 0, nil
	case "gt":
		return cmpValues(t.Base, val, cmp.Value) > 0, nil
	case "gte":
		return cmpValues(t.Base, val, cmp.Value) >= 0, nil
	case "lt":
		return cmpValues(t.Base, val, cmp.Value) < 0, nil
	case "lte":
		return cmpValues(t.Base, val, cmp.Value) <= 0, nil
	case "startsWith":
		s1, ok1 := val.(string)
		s2, ok2 := cmp.Value.(string)
		return ok1 && ok2 && strings.HasPrefix(s1, s2), nil
	case "contains":
		if t.Base == spec.TString || t.Base == spec.TAttachment {
			s1, ok1 := val.(string)
			s2, ok2 := cmp.Value.(string)
			return ok1 && ok2 && strings.Contains(strings.ToLower(s1), strings.ToLower(s2)), nil
		}
		if list, ok := val.([]any); ok {
			elemBase := spec.TString
			if t.Elem != nil {
				elemBase = t.Elem.Base
			}
			for _, item := range list {
				if cmpValues(elemBase, item, cmp.Value) == 0 {
					return true, nil
				}
			}
		}
		return false, nil
	}
	return false, nil
}

func lookupEvalProp(ot *spec.ObjectType, props map[string]any, field string) (any, spec.TypeRef, error) {
	v, t, _, err := lookupEvalPropFull(ot, props, field)
	return v, t, err
}

func lookupEvalPropFull(ot *spec.ObjectType, props map[string]any, field string) (any, spec.TypeRef, map[string]*spec.StructField, error) {
	if head, tail, dotted := strings.Cut(field, "."); dotted {
		p := ot.Properties[head]
		if p == nil || p.Type.Base != spec.TStruct || len(p.Fields) == 0 {
			return nil, spec.TypeRef{}, nil, fmt.Errorf("%w: unknown typed struct %s.%s", ErrInvalidQuery, ot.APIName, head)
		}
		subPath := strings.Split(tail, ".")
		sf, ok := spec.LookupStructField(p.Fields, subPath)
		if !ok {
			return nil, spec.TypeRef{}, nil, fmt.Errorf("%w: unknown struct field %s.%s", ErrInvalidQuery, ot.APIName, field)
		}
		var cur any = props[head]
		for _, seg := range subPath {
			m, ok := cur.(map[string]any)
			if !ok || m == nil {
				return nil, sf.Type, sf.Fields, nil
			}
			cur = m[seg]
		}
		return cur, sf.Type, sf.Fields, nil
	}
	p := ot.Properties[field]
	if p == nil {
		return nil, spec.TypeRef{}, nil, fmt.Errorf("%w: unknown property %s.%s", ErrInvalidQuery, ot.APIName, field)
	}
	if v, ok := props[field]; ok {
		return v, p.Type, p.Fields, nil
	}
	if p.IsDerived() && p.Derived != nil && p.Derived.Expr != nil {
		v, err := EvalDerivedExpr(ot, props, p)
		if err != nil {
			return nil, p.Type, p.Fields, err
		}
		return v, p.Type, p.Fields, nil
	}
	return nil, p.Type, p.Fields, nil
}

func cmpValues(base spec.BaseType, a, b any) int {
	switch base {
	case spec.TInteger, spec.TLong:
		na, ok1 := toInt64(a)
		nb, ok2 := toInt64(b)
		if ok1 && ok2 {
			switch {
			case na < nb:
				return -1
			case na > nb:
				return 1
			default:
				return 0
			}
		}
	case spec.TDouble, spec.TDecimal:
		fa, ok1 := parseNum(a)
		fb, ok2 := parseNum(b)
		if ok1 && ok2 {
			switch {
			case fa < fb:
				return -1
			case fa > fb:
				return 1
			default:
				return 0
			}
		}
	case spec.TBoolean:
		ba, ok1 := a.(bool)
		bb, ok2 := b.(bool)
		if ok1 && ok2 {
			if ba == bb {
				return 0
			}
			if !ba && bb {
				return -1
			}
			return 1
		}
	case spec.TTimestamp:
		ta, ok1 := parseTS(a)
		tb, ok2 := parseTS(b)
		if ok1 && ok2 {
			return ta.Compare(tb)
		}
	}
	sa, sb := fmt.Sprint(a), fmt.Sprint(b)
	return strings.Compare(sa, sb)
}

func parseNum(v any) (float64, bool) {
	if f, ok := toFloat64(v); ok {
		return f, true
	}
	if s, ok := v.(string); ok {
		var f float64
		_, err := fmt.Sscanf(s, "%f", &f)
		return f, err == nil
	}
	return 0, false
}

func parseTS(v any) (time.Time, bool) {
	switch x := v.(type) {
	case time.Time:
		return x.UTC(), true
	case string:
		t, err := time.Parse(time.RFC3339Nano, x)
		return t.UTC(), err == nil
	}
	return time.Time{}, false
}

// CompareValues compares two values of a property of type base, neither of them null, the way EvalWhere does.
func CompareValues(base spec.BaseType, a, b any) int { return cmpValues(base, a, b) }
