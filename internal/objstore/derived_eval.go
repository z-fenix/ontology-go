package objstore

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/acme/ontology/internal/spec"
)

// EvalDerivedExpr evaluates a same-row DerivedExpr in memory (used for CoW scenario overlays,
// in-memory stores, and post-overlay filtering without an SQL round-trip).
func EvalDerivedExpr(ot *spec.ObjectType, props map[string]any, p *spec.Property) (any, error) {
	return evalDerivedExprAtDepth(ot, props, p, 0)
}

// PopulateExprDerivedProps materializes all same-row derived.expr properties on props in place.
func PopulateExprDerivedProps(ot *spec.ObjectType, props map[string]any) {
	if ot == nil || props == nil {
		return
	}
	for _, name := range ot.PropertyOrder {
		p := ot.Properties[name]
		if p == nil || !p.IsDerived() || p.Derived == nil || p.Derived.Expr == nil {
			continue
		}
		if _, exists := props[name]; exists {
			continue
		}
		if v, err := EvalDerivedExpr(ot, props, p); err == nil && v != nil {
			props[name] = v
		}
	}
}

func evalDerivedExprAtDepth(ot *spec.ObjectType, props map[string]any, p *spec.Property, depth int) (any, error) {
	if depth > 4 {
		return nil, fmt.Errorf("%w: derived expression nesting exceeds limit on %s.%s", ErrInvalidQuery, ot.APIName, p.APIName)
	}
	if p == nil || p.Derived == nil || p.Derived.Expr == nil {
		return nil, fmt.Errorf("%w: %s is not a derived.expr property", ErrInvalidQuery, p.APIName)
	}
	expr := p.Derived.Expr
	op := strings.ToLower(strings.TrimSpace(expr.Op))

	resolveProp := func(name string) (any, *spec.Property, error) {
		sp := ot.Properties[name]
		if sp == nil {
			return nil, nil, fmt.Errorf("%w: unknown property %s.%s", ErrInvalidQuery, ot.APIName, name)
		}
		if v, ok := props[name]; ok {
			return v, sp, nil
		}
		if sp.IsDerived() && sp.Derived != nil && sp.Derived.Expr != nil {
			v, err := evalDerivedExprAtDepth(ot, props, sp, depth+1)
			return v, sp, err
		}
		return nil, sp, nil
	}

	resolveOperand := func(arg spec.DerivedOperand) (any, error) {
		if arg.Property != "" {
			v, _, err := resolveProp(arg.Property)
			return v, err
		}
		return arg.Literal, nil
	}

	coerceNumericResult := func(f float64) any {
		switch p.Type.Base {
		case spec.TInteger:
			return int64(math.Round(f))
		case spec.TLong:
			return int64(math.Round(f))
		default:
			return f
		}
	}

	if op == "case" {
		for _, br := range expr.Cases {
			lhs, wp, err := resolveProp(br.When.Property)
			if err != nil {
				return nil, err
			}
			cop := strings.ToLower(strings.TrimSpace(br.When.Op))
			if cop == "" {
				cop = "eq"
			}
			matched := false
			switch cop {
			case "isnull":
				matched = lhs == nil
			case "isnotnull":
				matched = lhs != nil
			case "eq":
				matched = lhs != nil && cmpValues(wp.Type.Base, lhs, br.When.Value) == 0
			case "neq":
				matched = lhs != nil && cmpValues(wp.Type.Base, lhs, br.When.Value) != 0
			case "gt":
				matched = lhs != nil && cmpValues(wp.Type.Base, lhs, br.When.Value) > 0
			case "gte":
				matched = lhs != nil && cmpValues(wp.Type.Base, lhs, br.When.Value) >= 0
			case "lt":
				matched = lhs != nil && cmpValues(wp.Type.Base, lhs, br.When.Value) < 0
			case "lte":
				matched = lhs != nil && cmpValues(wp.Type.Base, lhs, br.When.Value) <= 0
			case "in":
				if lhs != nil {
					for _, cand := range br.When.Values {
						if cmpValues(wp.Type.Base, lhs, cand) == 0 {
							matched = true
							break
						}
					}
				}
			default:
				return nil, fmt.Errorf("%w: unsupported case when op %q", ErrInvalidQuery, br.When.Op)
			}
			if matched {
				return resolveOperand(br.Then)
			}
		}
		if expr.Else != nil {
			return resolveOperand(*expr.Else)
		}
		return nil, nil
	}

	vals := make([]any, 0, len(expr.Args))
	for _, arg := range expr.Args {
		v, err := resolveOperand(arg)
		if err != nil {
			return nil, err
		}
		vals = append(vals, v)
	}

	switch op {
	case "add":
		var sum float64
		for _, v := range vals {
			if v == nil {
				return nil, nil
			}
			f, ok := parseNum(v)
			if !ok {
				return nil, nil
			}
			sum += f
		}
		return coerceNumericResult(sum), nil
	case "sub":
		if vals[0] == nil || vals[1] == nil {
			return nil, nil
		}
		a, ok1 := parseNum(vals[0])
		b, ok2 := parseNum(vals[1])
		if !ok1 || !ok2 {
			return nil, nil
		}
		return coerceNumericResult(a - b), nil
	case "mul":
		prod := 1.0
		for _, v := range vals {
			if v == nil {
				return nil, nil
			}
			f, ok := parseNum(v)
			if !ok {
				return nil, nil
			}
			prod *= f
		}
		return coerceNumericResult(prod), nil
	case "div":
		if vals[0] == nil || vals[1] == nil {
			return nil, nil
		}
		a, ok1 := parseNum(vals[0])
		b, ok2 := parseNum(vals[1])
		if !ok1 || !ok2 || b == 0 {
			return nil, nil
		}
		return a / b, nil
	case "concat":
		var sb strings.Builder
		for _, v := range vals {
			if v == nil {
				continue // PostgreSQL concat() treats NULL as empty string
			}
			sb.WriteString(fmt.Sprint(v))
		}
		return sb.String(), nil
	case "coalesce":
		for _, v := range vals {
			if v != nil {
				return v, nil
			}
		}
		return nil, nil
	case "abs":
		if vals[0] == nil {
			return nil, nil
		}
		f, ok := parseNum(vals[0])
		if !ok {
			return nil, nil
		}
		return coerceNumericResult(math.Abs(f)), nil
	case "round":
		if vals[0] == nil {
			return nil, nil
		}
		f, ok := parseNum(vals[0])
		if !ok {
			return nil, nil
		}
		scale := 0
		if len(vals) == 2 {
			if vals[1] == nil {
				return nil, nil
			}
			n, ok := toInt64(vals[1])
			if !ok {
				return nil, nil
			}
			scale = int(n)
		}
		pow := math.Pow(10, float64(scale))
		rounded := math.Round(f*pow) / pow
		if p.Type.Base == spec.TInteger || p.Type.Base == spec.TLong {
			return int64(math.Round(rounded)), nil
		}
		return rounded, nil
	case "datediff":
		if vals[0] == nil || vals[1] == nil {
			return nil, nil
		}
		t0, ok0 := parseEvalTime(vals[0])
		t1, ok1 := parseEvalTime(vals[1])
		if !ok0 || !ok1 {
			return nil, nil
		}
		div := 86400.0
		switch strings.ToLower(strings.TrimSpace(expr.Unit)) {
		case "second":
			div = 1.0
		case "minute":
			div = 60.0
		case "hour":
			div = 3600.0
		}
		diff := t0.Sub(t1).Seconds() / div
		if p.Type.Base == spec.TInteger || p.Type.Base == spec.TLong {
			return int64(diff), nil
		}
		return diff, nil
	case "dateadd":
		if vals[0] == nil || vals[1] == nil {
			return nil, nil
		}
		t0, ok0 := parseEvalTime(vals[0])
		delta, ok1 := parseNum(vals[1])
		if !ok0 || !ok1 {
			return nil, nil
		}
		unitSec := 86400.0
		switch strings.ToLower(strings.TrimSpace(expr.Unit)) {
		case "second":
			unitSec = 1.0
		case "minute":
			unitSec = 60.0
		case "hour":
			unitSec = 3600.0
		}
		out := t0.Add(time.Duration(delta * unitSec * float64(time.Second))).UTC()
		if p.Type.Base == spec.TDate {
			return out.Format("2006-01-02"), nil
		}
		return out.Format(time.RFC3339Nano), nil
	case "least", "greatest":
		var best any
		for _, v := range vals {
			if v == nil {
				continue // PostgreSQL LEAST/GREATEST ignore NULLs unless all arguments are NULL
			}
			if best == nil {
				best = v
				continue
			}
			c := cmpValues(p.Type.Base, v, best)
			if (op == "least" && c < 0) || (op == "greatest" && c > 0) {
				best = v
			}
		}
		return best, nil
	case "nullif":
		if vals[0] == nil {
			return nil, nil
		}
		if vals[1] != nil && cmpValues(p.Type.Base, vals[0], vals[1]) == 0 {
			return nil, nil
		}
		return vals[0], nil
	default:
		return nil, fmt.Errorf("%w: unsupported derived expr op %q", ErrInvalidQuery, op)
	}
}

func parseEvalTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case time.Time:
		return x.UTC(), true
	case string:
		s := strings.TrimSpace(x)
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC(), true
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC(), true
		}
		if t, err := time.Parse("2006-01-02", s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
