package automate

import (
	"math"
	"strings"
	"sync"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/operators"
	"github.com/google/cel-go/common/types/ref"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

const (
	EvalModeSQLAggregate = "SQL_AGGREGATE"
	EvalModeCELScan      = "CEL_SCAN"
)

var (
	thresholdEnvOnce sync.Once
	thresholdCELEnv  *cel.Env
	thresholdCELErr  error
)

func getThresholdCELEnv() (*cel.Env, error) {
	thresholdEnvOnce.Do(func() {
		thresholdCELEnv, thresholdCELErr = cel.NewEnv(
			cel.Variable("object", cel.MapType(cel.StringType, cel.DynType)),
		)
	})
	return thresholdCELEnv, thresholdCELErr
}

// TranslateConditionToWhere parses an ObjectSet trigger CEL condition and compiles it into an
// objstore.Where tree so Watcher and DryRun can evaluate cardinality via a single SQL COUNT(*)
// query instead of paging every object in memory. Returns (nil, true) for an empty condition, or
// (nil, false) when the expression uses constructs that require per-object CEL evaluation.
func TranslateConditionToWhere(ot *spec.ObjectType, expr string) (*objstore.Where, bool) {
	if ot == nil {
		return nil, false
	}
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return nil, true
	}
	env, err := getThresholdCELEnv()
	if err != nil {
		return nil, false
	}
	parsed, iss := env.Compile(trimmed)
	if iss != nil && iss.Err() != nil {
		return nil, false
	}
	native := parsed.NativeRep()
	if native == nil || native.Expr() == nil {
		return nil, false
	}
	w, ok := translateExpr(ot, native.Expr())
	if !ok {
		return nil, false
	}
	return &w, true
}

// conditionWheres translates the condition for each of types. It reports false when that does not work for all of them.
func conditionWheres(ont *spec.CompiledOntology, types []string, condition string) (map[string]*objstore.Where, bool) {
	wheres := make(map[string]*objstore.Where, len(types))
	for _, typ := range types {
		where, ok := TranslateConditionToWhere(ont.ObjectTypes[typ], condition)
		if !ok {
			return nil, false
		}
		wheres[typ] = where
	}
	return wheres, true
}

func translateExpr(ot *spec.ObjectType, e ast.Expr) (objstore.Where, bool) {
	if e == nil {
		return objstore.Where{}, false
	}
	switch e.Kind() {
	case ast.SelectKind:
		// Bare boolean property predicate: object.isActive
		field, prop, ok := extractObjectField(ot, e)
		if !ok || prop.Type.Base != spec.TBoolean {
			return objstore.Where{}, false
		}
		return objstore.Where{Eq: &objstore.Cmp{Field: field, Value: true}}, true

	case ast.CallKind:
		call := e.AsCall()
		fn := call.FunctionName()
		args := call.Args()

		// Member methods: object.name.startsWith("foo"), object.summary.contains("bar")
		if call.IsMemberFunction() {
			target := call.Target()
			field, prop, ok := extractObjectField(ot, target)
			if !ok || len(args) != 1 || prop.Type.Base != spec.TString {
				return objstore.Where{}, false
			}
			lit, isLit := extractLiteral(args[0])
			s, isStr := lit.(string)
			if !isLit || !isStr {
				return objstore.Where{}, false
			}
			switch fn {
			case "startsWith":
				return objstore.Where{StartsWith: &objstore.Cmp{Field: field, Value: s}}, true
			case "contains":
				return objstore.Where{Contains: &objstore.Cmp{Field: field, Value: s}}, true
			default:
				return objstore.Where{}, false
			}
		}

		switch fn {
		case operators.LogicalAnd:
			if len(args) != 2 {
				return objstore.Where{}, false
			}
			l, okL := translateExpr(ot, args[0])
			r, okR := translateExpr(ot, args[1])
			if !okL || !okR {
				return objstore.Where{}, false
			}
			var combined []objstore.Where
			if l.And != nil {
				combined = append(combined, l.And...)
			} else {
				combined = append(combined, l)
			}
			if r.And != nil {
				combined = append(combined, r.And...)
			} else {
				combined = append(combined, r)
			}
			return objstore.Where{And: combined}, true

		case operators.LogicalOr:
			if len(args) != 2 {
				return objstore.Where{}, false
			}
			l, okL := translateExpr(ot, args[0])
			r, okR := translateExpr(ot, args[1])
			if !okL || !okR {
				return objstore.Where{}, false
			}
			var combined []objstore.Where
			if l.Or != nil {
				combined = append(combined, l.Or...)
			} else {
				combined = append(combined, l)
			}
			if r.Or != nil {
				combined = append(combined, r.Or...)
			} else {
				combined = append(combined, r)
			}
			return objstore.Where{Or: combined}, true

		case operators.LogicalNot:
			if len(args) != 1 {
				return objstore.Where{}, false
			}
			// !object.isActive -> Eq{isActive, false} so NULL stays non-matching like CEL.
			if field, prop, ok := extractObjectField(ot, args[0]); ok && prop.Type.Base == spec.TBoolean {
				return objstore.Where{Eq: &objstore.Cmp{Field: field, Value: false}}, true
			}
			inner, ok := translateExpr(ot, args[0])
			if !ok {
				return objstore.Where{}, false
			}
			return objstore.Where{Not: &inner}, true

		case operators.Equals, operators.NotEquals, operators.Less, operators.LessEquals, operators.Greater, operators.GreaterEquals:
			if len(args) != 2 {
				return objstore.Where{}, false
			}
			return translateComparison(ot, fn, args[0], args[1])

		case operators.In:
			if len(args) != 2 {
				return objstore.Where{}, false
			}
			return translateIn(ot, args[0], args[1])
		}
	}
	return objstore.Where{}, false
}

func translateComparison(ot *spec.ObjectType, op string, lhs, rhs ast.Expr) (objstore.Where, bool) {
	field, prop, okL := extractObjectField(ot, lhs)
	lit, okR := extractLiteral(rhs)
	flipped := false
	if !okL || !okR {
		field, prop, okR = extractObjectField(ot, rhs)
		lit, okL = extractLiteral(lhs)
		if !okL || !okR {
			return objstore.Where{}, false
		}
		flipped = true
	}
	if !isPushdownScalarProp(prop) {
		return objstore.Where{}, false
	}

	if lit == nil {
		switch op {
		case operators.Equals:
			return objstore.Where{IsNull: &objstore.FieldRef{Field: field}}, true
		case operators.NotEquals:
			return objstore.Where{Not: &objstore.Where{IsNull: &objstore.FieldRef{Field: field}}}, true
		default:
			return objstore.Where{}, false
		}
	}

	val, ok := coerceLiteralForProp(prop, lit)
	if !ok {
		return objstore.Where{}, false
	}

	effectiveOp := op
	if flipped {
		switch op {
		case operators.Less:
			effectiveOp = operators.Greater
		case operators.LessEquals:
			effectiveOp = operators.GreaterEquals
		case operators.Greater:
			effectiveOp = operators.Less
		case operators.GreaterEquals:
			effectiveOp = operators.LessEquals
		}
	}

	switch effectiveOp {
	case operators.Equals:
		return objstore.Where{Eq: &objstore.Cmp{Field: field, Value: val}}, true
	case operators.NotEquals:
		// Match CEL semantics: missing/null properties do not match `!= literal`.
		return objstore.Where{
			And: []objstore.Where{
				{Not: &objstore.Where{IsNull: &objstore.FieldRef{Field: field}}},
				{Not: &objstore.Where{Eq: &objstore.Cmp{Field: field, Value: val}}},
			},
		}, true
	case operators.Greater:
		if !isOrderableBase(prop.Type.Base) {
			return objstore.Where{}, false
		}
		return objstore.Where{Gt: &objstore.Cmp{Field: field, Value: val}}, true
	case operators.GreaterEquals:
		if !isOrderableBase(prop.Type.Base) {
			return objstore.Where{}, false
		}
		return objstore.Where{Gte: &objstore.Cmp{Field: field, Value: val}}, true
	case operators.Less:
		if !isOrderableBase(prop.Type.Base) {
			return objstore.Where{}, false
		}
		return objstore.Where{Lt: &objstore.Cmp{Field: field, Value: val}}, true
	case operators.LessEquals:
		if !isOrderableBase(prop.Type.Base) {
			return objstore.Where{}, false
		}
		return objstore.Where{Lte: &objstore.Cmp{Field: field, Value: val}}, true
	}
	return objstore.Where{}, false
}

func translateIn(ot *spec.ObjectType, lhs, rhs ast.Expr) (objstore.Where, bool) {
	// Form 1: object.status in ['OPEN', 'IN_PROGRESS']
	if field, prop, ok := extractObjectField(ot, lhs); ok {
		if !isPushdownScalarProp(prop) || rhs.Kind() != ast.ListKind {
			return objstore.Where{}, false
		}
		elems := rhs.AsList().Elements()
		vals := make([]any, 0, len(elems))
		for _, el := range elems {
			lit, ok := extractLiteral(el)
			if !ok || lit == nil {
				return objstore.Where{}, false
			}
			coerced, ok := coerceLiteralForProp(prop, lit)
			if !ok {
				return objstore.Where{}, false
			}
			vals = append(vals, coerced)
		}
		return objstore.Where{In: &objstore.InCmp{Field: field, Values: vals}}, true
	}
	// Form 2: 'urgent' in object.tags (array membership)
	if lit, ok := extractLiteral(lhs); ok && lit != nil {
		if field, prop, ok := extractObjectField(ot, rhs); ok && prop.Type.Base == spec.TArray {
			return objstore.Where{Contains: &objstore.Cmp{Field: field, Value: lit}}, true
		}
	}
	return objstore.Where{}, false
}

func extractObjectField(ot *spec.ObjectType, e ast.Expr) (string, *spec.Property, bool) {
	if e == nil {
		return "", nil, false
	}
	var field string
	switch e.Kind() {
	case ast.SelectKind:
		sel := e.AsSelect()
		if sel.IsTestOnly() {
			return "", nil, false // has(object.x)
		}
		op := sel.Operand()
		if op == nil || op.Kind() != ast.IdentKind || op.AsIdent() != "object" {
			return "", nil, false
		}
		field = sel.FieldName()
	case ast.CallKind:
		call := e.AsCall()
		if call.FunctionName() != operators.Index || len(call.Args()) != 2 {
			return "", nil, false
		}
		if call.Args()[0].Kind() != ast.IdentKind || call.Args()[0].AsIdent() != "object" {
			return "", nil, false
		}
		lit, ok := extractLiteral(call.Args()[1])
		s, isStr := lit.(string)
		if !ok || !isStr {
			return "", nil, false
		}
		field = s
	default:
		return "", nil, false
	}
	prop := ot.Properties[field]
	if prop == nil {
		return "", nil, false
	}
	return field, prop, true
}

func extractLiteral(e ast.Expr) (any, bool) {
	if e == nil {
		return nil, false
	}
	switch e.Kind() {
	case ast.LiteralKind:
		return literalValue(e.AsLiteral())
	case ast.CallKind:
		// Handle unary negation on numeric literals like -5 or -3.14
		call := e.AsCall()
		if call.FunctionName() == operators.Negate && len(call.Args()) == 1 {
			inner, ok := extractLiteral(call.Args()[0])
			if !ok {
				return nil, false
			}
			switch v := inner.(type) {
			case int64:
				return -v, true
			case float64:
				return -v, true
			}
		}
	}
	return nil, false
}

func literalValue(v ref.Val) (any, bool) {
	if v == nil {
		return nil, false
	}
	raw := v.Value()
	switch x := raw.(type) {
	case nil:
		return nil, true
	case string, bool, int64, float64:
		return x, true
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x), true
		}
		return float64(x), true
	default:
		// structpb.NullValue from CEL null literal
		if v.Type().TypeName() == "null_type" {
			return nil, true
		}
		return nil, false
	}
}

func isPushdownScalarProp(p *spec.Property) bool {
	if p == nil {
		return false
	}
	switch p.Type.Base {
	case spec.TString, spec.TUUID, spec.TInteger, spec.TLong, spec.TDouble, spec.TDecimal, spec.TBoolean, spec.TDate, spec.TTimestamp:
		return true
	}
	return false
}

func isOrderableBase(b spec.BaseType) bool {
	switch b {
	case spec.TString, spec.TUUID, spec.TInteger, spec.TLong, spec.TDouble, spec.TDecimal, spec.TDate, spec.TTimestamp:
		return true
	}
	return false
}

func coerceLiteralForProp(p *spec.Property, lit any) (any, bool) {
	switch p.Type.Base {
	case spec.TString, spec.TUUID, spec.TDate, spec.TTimestamp:
		s, ok := lit.(string)
		return s, ok
	case spec.TBoolean:
		b, ok := lit.(bool)
		return b, ok
	case spec.TInteger, spec.TLong:
		switch x := lit.(type) {
		case int64:
			return x, true
		case float64:
			if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
				return int64(x), true
			}
		}
		return nil, false
	case spec.TDouble:
		switch x := lit.(type) {
		case float64:
			return x, true
		case int64:
			return float64(x), true
		}
		return nil, false
	case spec.TDecimal:
		switch x := lit.(type) {
		case string, float64, int64:
			return x, true
		}
		return nil, false
	}
	return nil, false
}

func extractAggCount(rows []objstore.AggRow) int {
	if len(rows) == 0 {
		return 0
	}
	v, ok := rows[0].Metrics["n"]
	if !ok {
		return 0
	}
	switch x := v.(type) {
	case int64:
		return int(x)
	case int:
		return x
	case float64:
		return int(x)
	}
	return 0
}
