package action

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/decimal"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
)

func toInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			return int64(x), true
		}
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	if n, ok := toInt(v); ok {
		return float64(n), true
	}
	return 0, false
}

// coerce converts a JSON-decoded parameter value into the Go type used by CEL and objstore.
func coerce(base spec.BaseType, v any) (any, error) {
	switch base {
	case spec.TString, spec.TAttachment:
		if s, ok := v.(string); ok {
			return s, nil
		}
		return nil, fmt.Errorf("expected string, got %T", v)
	case spec.TUUID:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expected UUID string, got %T", v)
		}
		u, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("expected valid UUID, got %q", s)
		}
		return u.String(), nil
	case spec.TInteger, spec.TLong:
		n, ok := toInt(v)
		if !ok {
			return nil, fmt.Errorf("expected integer, got %v", v)
		}
		if base == spec.TInteger && (n < math.MinInt32 || n > math.MaxInt32) {
			return nil, fmt.Errorf("integer %d out of 32-bit range", n)
		}
		return n, nil
	case spec.TDecimal:
		r, err := decimal.Of(v)
		if err != nil {
			return nil, err
		}
		return json.Number(decimal.Format(r)), nil
	case spec.TDouble:
		f, ok := toFloat(v)
		if !ok {
			return nil, fmt.Errorf("expected number, got %v", v)
		}
		return f, nil
	case spec.TBoolean:
		if b, ok := v.(bool); ok {
			return b, nil
		}
		return nil, fmt.Errorf("expected boolean, got %T", v)
	case spec.TTimestamp:
		switch x := v.(type) {
		case time.Time:
			return x.UTC(), nil
		case string:
			t, err := time.Parse(time.RFC3339Nano, x)
			if err != nil {
				return nil, fmt.Errorf("expected RFC 3339 timestamp, got %q", x)
			}
			return t.UTC(), nil
		}
		return nil, fmt.Errorf("expected timestamp, got %T", v)
	case spec.TDate:
		if s, ok := v.(string); ok {
			t, err := time.Parse(time.DateOnly, s)
			if err != nil {
				return nil, fmt.Errorf("expected date YYYY-MM-DD, got %q", s)
			}
			return t, nil
		}
		return nil, fmt.Errorf("expected date string, got %T", v)
	case spec.TGeoPoint:
		gp, err := objstore.ParseGeoPointValue(v)
		if err != nil {
			return nil, err
		}
		return map[string]any{"lat": gp.Lat, "lon": gp.Lon}, nil
	case spec.TGeoShape:
		gs, err := objstore.ParseGeoShapeValue(v)
		if err != nil {
			return nil, err
		}
		return gs.ToMap(), nil
	case spec.TStruct:
		if m, ok := v.(map[string]any); ok {
			return m, nil
		}
		return nil, fmt.Errorf("expected struct object, got %T", v)
	case spec.TMediaReference:
		m, err := objstore.ValidateMediaReferenceValue(v, nil)
		if err != nil {
			return nil, err
		}
		return m, nil
	}
	return nil, fmt.Errorf("unsupported parameter type %s", base)
}

// coerceParam converts and recursively validates a JSON-decoded ActionParam value (including struct,
// array<scalar|geopoint|geoshape|attachment|mediaReference|struct>, geopoint, and geoshape).
func coerceParam(ont *spec.CompiledOntology, p *spec.ActionParam, v any) (any, error) {
	if p == nil {
		return v, nil
	}
	return coerceTypeRef(ont, p.Type.ToTypeRef(), p.Fields, v)
}

func coerceTypeRef(ont *spec.CompiledOntology, tr spec.TypeRef, fields map[string]*spec.StructField, v any) (any, error) {
	switch tr.Base {
	case spec.TStruct:
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("expected struct object, got %T", v)
		}
		return objstore.ValidateStructValue(ont, fields, m)
	case spec.TArray:
		items, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("expected array for %s, got %T", tr, v)
		}
		if tr.Elem == nil {
			return items, nil
		}
		out := make([]any, len(items))
		for i, item := range items {
			var (
				cv  any
				err error
			)
			if tr.Elem.Base == spec.TStruct {
				cv, err = coerceTypeRef(ont, *tr.Elem, fields, item)
			} else {
				cv, err = coerceTypeRef(ont, *tr.Elem, nil, item)
			}
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out[i] = cv
		}
		return out, nil
	default:
		return coerce(tr.Base, v)
	}
}

// coerceLiteral converts a literal from a rule's `set:` block to the property's type.
func coerceLiteral(p *spec.Property, s string) any {
	switch p.Type.Base {
	case spec.TInteger, spec.TLong:
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
	case spec.TDouble:
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
	case spec.TBoolean:
		if b, err := strconv.ParseBool(s); err == nil {
			return b
		}
	}
	return s // strings, decimals (kept as text) and unparsable values (rejected later)
}

func zeroValue(base spec.BaseType) any {
	switch base {
	case spec.TInteger, spec.TLong:
		return int64(0)
	case spec.TDouble, spec.TDecimal:
		return float64(0)
	case spec.TBoolean:
		return false
	case spec.TTimestamp, spec.TDate:
		return time.Time{}
	case spec.TGeoPoint:
		return map[string]any{"lat": float64(0), "lon": float64(0)}
	case spec.TGeoShape, spec.TMediaReference, spec.TStruct:
		return map[string]any{}
	case spec.TArray:
		return []any{}
	}
	return ""
}

func enumKey(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	}
	if n, ok := toInt(v); ok {
		return strconv.FormatInt(n, 10)
	}
	return fmt.Sprint(v)
}

// checkConstraints validates v against c (non-applicable constraints are ignored).
func checkConstraints(c spec.Constraints, v any) error {
	if v == nil || c.IsZero() {
		return nil
	}
	if s, ok := v.(string); ok {
		if c.Regex != nil {
			re, err := regexp.Compile(*c.Regex)
			if err == nil && !re.MatchString(s) {
				return fmt.Errorf("value %q does not match %s", s, *c.Regex)
			}
		}
		n := utf8.RuneCountInString(s)
		if c.MinLen != nil && n < *c.MinLen {
			return fmt.Errorf("length %d is below minLength %d", n, *c.MinLen)
		}
		if c.MaxLen != nil && n > *c.MaxLen {
			return fmt.Errorf("length %d exceeds maxLength %d", n, *c.MaxLen)
		}
	}
	if len(c.Enum) > 0 {
		key := enumKey(v)
		if !slices.Contains(c.Enum, key) {
			return fmt.Errorf("value %q is not one of %v", key, c.Enum)
		}
	}
	if c.Min != nil && compareLimit(v, *c.Min) < 0 {
		return fmt.Errorf("value %v is below min %v", v, *c.Min)
	}
	if c.Max != nil && compareLimit(v, *c.Max) > 0 {
		return fmt.Errorf("value %v exceeds max %v", v, *c.Max)
	}
	return nil
}

// compareLimit compares a number with a limit exactly. A value that is not a number equals every limit.
func compareLimit(v any, limit float64) int {
	got, ok := decimal.FromNumber(v)
	want, finite := decimal.FromFloat(limit)
	if ok && finite {
		return got.Cmp(want)
	}
	f, isNumber := toFloat(v)
	switch {
	case isNumber && f < limit:
		return -1
	case isNumber && f > limit:
		return 1
	}
	return 0
}

// checkProperty validates v against a property's own, struct/geopoint, and value-type constraints.
func checkProperty(ont *spec.CompiledOntology, p *spec.Property, v any) error {
	if v == nil {
		return nil
	}
	switch p.Type.Base {
	case spec.TUUID:
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("expected UUID string, got %T", v)
		}
		if _, err := uuid.Parse(s); err != nil {
			return fmt.Errorf("invalid UUID %q", s)
		}
	case spec.TGeoPoint:
		if _, err := objstore.ParseGeoPointValue(v); err != nil {
			return err
		}
	case spec.TGeoShape:
		if _, err := objstore.ParseGeoShapeValue(v); err != nil {
			return err
		}
	case spec.TStruct:
		if _, err := objstore.ValidateStructValue(ont, p.Fields, v); err != nil {
			return err
		}
	case spec.TMediaReference:
		if _, err := objstore.ValidateMediaReferenceValue(v, p.MediaConstraint); err != nil {
			return err
		}
	case spec.TArray:
		items, ok := v.([]any)
		if !ok {
			return fmt.Errorf("expected array for %s, got %T", p.Type, v)
		}
		if p.Type.Elem != nil {
			for idx, item := range items {
				switch p.Type.Elem.Base {
				case spec.TMediaReference:
					if _, err := objstore.ValidateMediaReferenceValue(item, p.MediaConstraint); err != nil {
						return fmt.Errorf("[%d]: %w", idx, err)
					}
				case spec.TStruct:
					if _, err := objstore.ValidateStructValue(ont, p.Fields, item); err != nil {
						return fmt.Errorf("[%d]: %w", idx, err)
					}
				case spec.TGeoPoint:
					if _, err := objstore.ParseGeoPointValue(item); err != nil {
						return fmt.Errorf("[%d]: %w", idx, err)
					}
				case spec.TGeoShape:
					if _, err := objstore.ParseGeoShapeValue(item); err != nil {
						return fmt.Errorf("[%d]: %w", idx, err)
					}
				default:
					if _, err := coerce(p.Type.Elem.Base, item); err != nil {
						return fmt.Errorf("[%d]: %w", idx, err)
					}
				}
			}
		}
	}
	if p.CodeRule != "" {
		if s, ok := v.(string); ok && idgen.IsDraftPlaceholder(s) {
			return nil
		}
	}
	if p.Cipher != nil {
		if s, ok := v.(string); ok && secrets.IsCipherEnvelopeForChannel(s, p.Cipher.Channel) {
			return nil
		}
	}
	if err := checkConstraints(p.Constraints, v); err != nil {
		return err
	}
	if p.ValueType != "" {
		if vt, ok := ont.ValueTypes[p.ValueType]; ok {
			if err := checkConstraints(vt.Constraints, v); err != nil {
				return fmt.Errorf("value type %s: %w", vt.APIName, err)
			}
		}
	}
	return nil
}

func fmtPK(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if n, ok := toInt(v); ok {
		return strconv.FormatInt(n, 10)
	}
	return fmt.Sprint(v)
}
