package authz

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/acme/ontology/internal/spec"
)

// PostgreSQL has a time after and one before all others.
var (
	rvEndOfTime   = time.Unix(1<<55, 0).UTC()
	rvStartOfTime = time.Unix(-1<<55, 0).UTC()
)

var rvTimeLayouts = []string{
	"2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05Z07", "2006-01-02 15:04:05",
	"2006-01-02 15:04Z07:00", "2006-01-02 15:04Z07", "2006-01-02 15:04", time.DateOnly,
}

// rvTime reads a timestamp or, if base is a date, the day that v names. Rules, attributes, snapshots and some sources
// hold times as text in one of the forms of ISO 8601. Without a time zone, they are in UTC.
func rvTime(base spec.BaseType, v any) (time.Time, bool) {
	t, ok := v.(time.Time)
	if ok {
		t = t.UTC()
	} else {
		text := strings.TrimSpace(fmt.Sprint(v))
		switch text {
		case "infinity":
			return rvEndOfTime, true
		case "-infinity":
			return rvStartOfTime, true
		}
		if len(text) > 10 && text[10] == 'T' {
			text = text[:10] + " " + text[11:]
		}
		for _, layout := range rvTimeLayouts {
			var err error
			if t, err = time.Parse(layout, text); err == nil {
				ok = true
				break
			}
		}
	}
	if ok && base == spec.TDate {
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC), true
	}
	return t.UTC(), ok
}

// rvValue reads v as a value of type base, or reports that it is none. Attributes of users may hold anything as text.
func rvValue(base spec.BaseType, v any) (any, bool) {
	text, isText := v.(string)
	switch base {
	case spec.TTimestamp, spec.TDate:
		t, ok := rvTime(base, v)
		return t, ok
	case spec.TInteger, spec.TLong, spec.TDouble:
		if _, ok := toFloat(v); ok || !isText {
			return v, ok
		}
		text = strings.TrimSpace(text)
		if n, err := strconv.ParseInt(text, 10, 64); err == nil {
			return n, true
		}
		f, err := strconv.ParseFloat(text, 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case spec.TBoolean:
		if isText {
			return strings.EqualFold(text, "true"), strings.EqualFold(text, "true") || strings.EqualFold(text, "false")
		}
		_, ok := v.(bool)
		return v, ok
	case spec.TString:
		text, _ := rvText("", v)
		return text, toAnySlice(v) == nil
	}
	return v, true
}

// rvText is the text of v, a value of a property of type base, or "" for any other: times are in UTC as the API
// returns them, and numbers have no exponent, as rvSearchable has it. It reports false if v is no such value.
func rvText(base spec.BaseType, v any) (string, bool) {
	if base == spec.TString {
		base = ""
	}
	v, ok := rvValue(base, v)
	if f, isNumber := toFloat(v); isNumber && base == spec.TDouble {
		v = f
	}
	switch x := rvBound(base, v).(type) {
	case time.Time:
		return x.Format(time.RFC3339Nano), ok
	case float64:
		return strconv.FormatFloat(x+0, 'f', -1, 64), ok // -0 is 0
	default:
		return fmt.Sprint(x), ok
	}
}

// rvArg reads what a rule compares a property of type base with. It reports false if that is no such value: the
// comparison must then not let any row through, not even under a NOT, so its result is negated, which tells that it is
// under an odd number of NOTs.
func rvArg(base spec.BaseType, op string, val any, negated bool) (any, bool) {
	if val == nil || op == "CONTAINS" || op == "STARTS_WITH" {
		return val, true
	}
	if op != "IN" {
		return rvValue(base, val)
	}
	var items []any
	for _, item := range toAnySlice(val) {
		if item == nil {
			continue
		}
		if v, ok := rvValue(base, item); ok {
			items = append(items, v)
		} else if negated {
			return nil, false
		}
	}
	return items, true
}

// rvBase is the type by which n compares a property, or "" if it looks for an element of an array or a part of a text.
func rvBase(ot *spec.ObjectType, n *spec.RVNode) spec.BaseType {
	var bases []spec.BaseType
	for _, o := range []spec.RVOperand{n.LHS, n.RHS} {
		if p := ot.Properties[o.Name]; o.Kind == spec.RVOperandProp && p != nil {
			bases = append(bases, p.Type.Base)
		}
	}
	switch {
	case len(bases) == 0, n.Op == "CONTAINS", n.Op == "STARTS_WITH", n.Op == "IN" && n.LHS.Kind != spec.RVOperandProp, bases[0] == spec.TArray:
		return ""
	case len(bases) == 1 || bases[0] == bases[1] || bases[0] == spec.TTimestamp && bases[1] == spec.TDate:
		return bases[0]
	case bases[0] == spec.TDate && bases[1] == spec.TTimestamp:
		return spec.TTimestamp
	}
	return ""
}

// evalRVCompare compares the values of n for one object.
func evalRVCompare(ot *spec.ObjectType, n *spec.RVNode, actor ActorContext, props map[string]any, negated bool) bool {
	lhs, rhs := resolveEvalOperand(n.LHS, actor, props), resolveEvalOperand(n.RHS, actor, props)
	if n.LHS.Kind == spec.RVOperandProp && n.RHS.Kind == spec.RVOperandProp && lhs == nil && rhs == nil {
		return false // as in SQL, two unknown values are not equal
	}
	if array, element, ok := rvArrayLookup(n); ok {
		p, e := ot.Properties[array.Name], ot.Properties[element.Name]
		items, v := toAnySlice(props[array.Name]), resolveEvalOperand(element, actor, props)
		if element.Kind != spec.RVOperandProp {
			e = nil
		}
		if p != nil && p.Type.Base == spec.TArray && items != nil && (e == nil || rvLooksUp(e)) {
			if e != nil && v != nil {
				if v, ok = rvValue(e.Type.Base, v); !ok {
					return negated
				}
				if e.Type.Base == spec.TDate {
					v, _ = rvText(spec.TDate, v)
				}
			}
			return rvIsElement(items, rvElementForms(p, v))
		}
	}
	if n.Op == "CONTAINS" || n.Op == "STARTS_WITH" {
		if p := ot.Properties[n.LHS.Name]; n.LHS.Kind == spec.RVOperandProp && p != nil && p.Type.Base != spec.TArray && lhs != nil {
			text, ok := rvText(p.Type.Base, lhs)
			if !ok {
				return negated
			}
			lhs = text
		}
	}
	if base := rvBase(ot, n); base != "" {
		read := func(o spec.RVOperand, v, other any) (any, bool) {
			if o.Kind != spec.RVOperandProp {
				return rvArg(base, n.Op, v, negated)
			}
			if v == nil || other == nil { // whatever a row holds, it is not NULL
				return v, true
			}
			return rvValue(base, v)
		}
		l, lok := read(n.LHS, lhs, rhs)
		r, rok := read(n.RHS, rhs, lhs)
		if !lok || !rok {
			return negated
		}
		lhs, rhs = l, r
	}
	return evalRVCompareValues(n.Op, lhs, rhs)
}

// rvArrayLookup is the array in which n looks for an element, if it does.
func rvArrayLookup(n *spec.RVNode) (array, element spec.RVOperand, ok bool) {
	switch n.Op {
	case "IN":
		array, element = n.RHS, n.LHS
	case "CONTAINS":
		array, element = n.LHS, n.RHS
	}
	return array, element, array.Kind == spec.RVOperandProp
}

// rvLooksUp reports whether SQL can look for the property e in an array of the same row. The elements of an array may
// write the same moment in different ways.
func rvLooksUp(e *spec.Property) bool {
	return e.Type.Base != spec.TTimestamp && e.Type.Base != spec.TArray
}

// rvElementForms lists what an element of the array p may be to equal v, or nothing if v is no single value. The
// elements are not checked when they are written, so numbers and truth values may be there as text, and the other way
// round. As for other properties, the type of the elements tells how to read v: '1.0' is a number among numbers.
func rvElementForms(p *spec.Property, v any) []any {
	given, isText := v.(string)
	if p.Type.Elem != nil {
		switch p.Type.Elem.Base {
		case spec.TInteger, spec.TLong, spec.TDouble, spec.TBoolean:
			if read, ok := rvValue(p.Type.Elem.Base, v); ok {
				v = read
			}
		}
	}
	if n, ok := v.(json.Number); ok {
		v, _ = rvValue(spec.TDouble, n.String())
	}
	text, _ := rvText("", v)
	var forms []any
	_, isNumber := toFloat(v)
	switch _, isBool := v.(bool); {
	case isNumber, isBool:
		forms = []any{v, text}
	case !isText:
		return nil
	default:
		forms = []any{text}
		if n, ok := rvValue(spec.TDouble, text); ok {
			if same, _ := rvText("", n); same == text {
				forms = append(forms, n)
			}
		} else if text == "true" || text == "false" {
			forms = append(forms, text == "true")
		}
	}
	if isText && given != text {
		forms = append(forms, given)
	}
	return forms
}

// rvIsElement reports whether one of items has one of forms.
func rvIsElement(items, forms []any) bool {
	for _, item := range items {
		number, isNumber := toFloat(item)
		truth, isBool := item.(bool)
		for _, form := range forms {
			switch form := form.(type) {
			case bool:
				if isBool && truth == form {
					return true
				}
			case string:
				if !isNumber && !isBool && item != nil && toAnySlice(item) == nil && fmt.Sprint(item) == form {
					return true
				}
			default:
				if f, _ := toFloat(form); isNumber && number == f {
					return true
				}
			}
		}
	}
	return false
}

// rvBound is a value of rvArg as the SQL binds it.
func rvBound(base spec.BaseType, val any) any {
	t, ok := val.(time.Time)
	switch {
	case !ok:
		return val
	case t.Equal(rvEndOfTime):
		return "infinity"
	case t.Equal(rvStartOfTime):
		return "-infinity"
	case base == spec.TDate:
		return t.Format(time.DateOnly)
	}
	return t
}

// rvBoolLit is a condition that is the same for all rows.
func rvBoolLit(d RVSQLDialect, v bool) string {
	if v {
		return rvTrueLit(d)
	}
	return rvFalseLit(d)
}
