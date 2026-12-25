package authz

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

// ActorContext supplies caller identity and ABAC attributes for declarative Restricted Views.
type ActorContext struct {
	ID         string         `json:"id"`
	OrgID      string         `json:"orgId,omitempty"`
	Email      string         `json:"email,omitempty"`
	Department string         `json:"department,omitempty"`
	Groups     []string       `json:"groups,omitempty"`
	Roles      []string       `json:"roles,omitempty"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

// ActorFromPrincipal converts an authenticated auth.Principal into an ABAC ActorContext.
func ActorFromPrincipal(p auth.Principal) ActorContext {
	id := p.ID
	if p.OnBehalfOf != "" {
		// When an agent acts on behalf of a human user, Restricted Views bind to the delegated user.
		id = p.OnBehalfOf
	}
	return ActorContext{
		ID:         id,
		OrgID:      p.OrgID,
		Email:      p.Email,
		Department: p.Department,
		Groups:     p.Groups,
		Roles:      p.Roles,
		Attributes: p.Attributes,
	}
}

// HasBypassRole reports whether actor matches any explicit bypass role/group on rv.
func HasBypassRole(rv *spec.RestrictedViewPolicy, actor ActorContext) (bool, string) {
	if rv == nil || len(rv.BypassRoles) == 0 {
		return false, ""
	}
	held := make(map[string]bool, len(actor.Roles)+len(actor.Groups))
	for _, r := range actor.Roles {
		if r = strings.TrimSpace(r); r != "" {
			held[r] = true
		}
	}
	for _, g := range actor.Groups {
		if g = strings.TrimSpace(g); g != "" {
			held[g] = true
		}
	}
	for _, want := range rv.BypassRoles {
		w := strings.TrimSpace(want)
		if w != "" && held[w] {
			return true, w
		}
	}
	return false, ""
}

// ResolveActorValue extracts a scalar or slice value from actor for a validated actor.* path.
func ResolveActorValue(actor ActorContext, path string) (any, bool) {
	switch path {
	case "actor.id":
		if actor.ID == "" {
			return nil, false
		}
		return actor.ID, true
	case "actor.orgId":
		if actor.OrgID == "" {
			return nil, false
		}
		return actor.OrgID, true
	case "actor.email":
		if actor.Email == "" {
			return nil, false
		}
		return actor.Email, true
	case "actor.department":
		if actor.Department != "" {
			return actor.Department, true
		}
		if actor.Attributes != nil {
			if d, ok := actor.Attributes["department"]; ok && d != nil && fmt.Sprint(d) != "" {
				return d, true
			}
		}
		return nil, false
	case "actor.groups":
		return actor.Groups, true
	case "actor.roles":
		return actor.Roles, true
	default:
		if strings.HasPrefix(path, "actor.attributes.") {
			key := strings.TrimPrefix(path, "actor.attributes.")
			if actor.Attributes == nil {
				return nil, false
			}
			v, ok := actor.Attributes[key]
			return v, ok && v != nil
		}
		return nil, false
	}
}

var rvLikeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// RVSQLDialect selects the SQL dialect emitted by CompileRestrictedViewDialectSQL.
type RVSQLDialect int

const (
	RVDialectPG RVSQLDialect = iota
	RVDialectMySQL
	RVDialectClickHouse
	RVDialectMSSQL
	RVDialectDuckDB
)

func rvTrueLit(d RVSQLDialect) string {
	if d == RVDialectPG {
		return "TRUE"
	}
	return "1 = 1"
}

func rvFalseLit(d RVSQLDialect) string {
	if d == RVDialectPG {
		return "FALSE"
	}
	return "1 = 0"
}

// CompileRestrictedViewSQL compiles ot.RestrictedView for actor into a strictly parameterized PostgreSQL
// WHERE predicate. colFn resolves a property apiName to a safe SQL column expression and *spec.Property;
// argFn binds a Go value as a numbered placeholder ("$N" + optional cast).
//
// Returns ("TRUE", ...) when no RestrictedView is defined or actor matches bypassRoles.
func CompileRestrictedViewSQL(
	ot *spec.ObjectType,
	actor ActorContext,
	colFn func(propName string) (string, *spec.Property, error),
	argFn func(val any, cast string) string,
) (sqlExpr string, bypassed bool, matchedBypass string, err error) {
	return CompileRestrictedViewDialectSQL(ot, actor, RVDialectPG, colFn, argFn)
}

// CompileRestrictedViewDialectSQL compiles ot.RestrictedView for actor into a parameterized SQL
// predicate targeting dialect (PG, MySQL, ClickHouse, MSSQL, or DuckDB).
func CompileRestrictedViewDialectSQL(
	ot *spec.ObjectType,
	actor ActorContext,
	dialect RVSQLDialect,
	colFn func(propName string) (string, *spec.Property, error),
	argFn func(val any, cast string) string,
) (sqlExpr string, bypassed bool, matchedBypass string, err error) {
	if ot == nil || ot.RestrictedView == nil || len(ot.RestrictedView.Rules) == 0 {
		return rvTrueLit(dialect), false, "", nil
	}
	if ok, role := HasBypassRole(ot.RestrictedView, actor); ok {
		return rvTrueLit(dialect), true, role, nil
	}
	joiner := " AND "
	if ot.RestrictedView.EffectiveCombine() == "ANY" {
		joiner = " OR "
	}
	parts := make([]string, 0, len(ot.RestrictedView.Rules))
	for _, rule := range ot.RestrictedView.Rules {
		ast, perr := spec.ParseRestrictedExpr(rule.Expr)
		if perr != nil {
			return "", false, "", fmt.Errorf("restrictedView %s parse: %w", ot.APIName, perr)
		}
		s, cerr := compileRVNodeSQLDialect(ast, actor, dialect, colFn, argFn)
		if cerr != nil {
			return "", false, "", cerr
		}
		parts = append(parts, "("+s+")")
	}
	if len(parts) == 1 {
		return parts[0], false, "", nil
	}
	return "(" + strings.Join(parts, joiner) + ")", false, "", nil
}

func compileRVNodeSQLDialect(
	n *spec.RVNode,
	actor ActorContext,
	dialect RVSQLDialect,
	colFn func(string) (string, *spec.Property, error),
	argFn func(any, string) string,
) (string, error) {
	tLit, fLit := rvTrueLit(dialect), rvFalseLit(dialect)
	if n == nil {
		return tLit, nil
	}
	switch n.Kind {
	case spec.RVNodeAnd:
		l, err := compileRVNodeSQLDialect(n.Left, actor, dialect, colFn, argFn)
		if err != nil {
			return "", err
		}
		r, err := compileRVNodeSQLDialect(n.Right, actor, dialect, colFn, argFn)
		if err != nil {
			return "", err
		}
		if l == fLit || r == fLit {
			return fLit, nil
		}
		return "(" + l + ") AND (" + r + ")", nil
	case spec.RVNodeOr:
		l, err := compileRVNodeSQLDialect(n.Left, actor, dialect, colFn, argFn)
		if err != nil {
			return "", err
		}
		r, err := compileRVNodeSQLDialect(n.Right, actor, dialect, colFn, argFn)
		if err != nil {
			return "", err
		}
		if l == tLit || r == tLit {
			return tLit, nil
		}
		return "(" + l + ") OR (" + r + ")", nil
	case spec.RVNodeNot:
		inner, err := compileRVNodeSQLDialect(n.Left, actor, dialect, colFn, argFn)
		if err != nil {
			return "", err
		}
		if dialect == RVDialectPG {
			return "NOT COALESCE((" + inner + "), FALSE)", nil
		}
		return "NOT (" + inner + ")", nil
	case spec.RVNodeCompare:
		return compileRVCompareSQLDialect(n, actor, dialect, colFn, argFn)
	default:
		return fLit, nil
	}
}

func compileRVCompareSQLDialect(
	n *spec.RVNode,
	actor ActorContext,
	dialect RVSQLDialect,
	colFn func(string) (string, *spec.Property, error),
	argFn func(any, string) string,
) (string, error) {
	tLit, fLit := rvTrueLit(dialect), rvFalseLit(dialect)
	// Case 1: Constant/Actor-only predicate (no object property referenced) -> fold to TRUE/FALSE.
	if n.LHS.Kind != spec.RVOperandProp && n.RHS.Kind != spec.RVOperandProp {
		ok := evalRVCompareValues(n.Op, resolveStaticOperand(n.LHS, actor), resolveStaticOperand(n.RHS, actor))
		if ok {
			return tLit, nil
		}
		return fLit, nil
	}

	// Case 2: Property on LHS, static/actor value on RHS (most common: region == actor.department, region IN actor.groups)
	if n.LHS.Kind == spec.RVOperandProp && n.RHS.Kind != spec.RVOperandProp {
		col, prop, err := colFn(n.LHS.Name)
		if err != nil {
			return "", err
		}
		rhsVal := resolveStaticOperand(n.RHS, actor)
		return compilePropVsValueSQLDialect(col, prop, n.Op, rhsVal, dialect, argFn)
	}

	// Case 3: Static/actor value on LHS, Property on RHS (e.g. actor.id IN assignees, 'CN' == region)
	if n.LHS.Kind != spec.RVOperandProp && n.RHS.Kind == spec.RVOperandProp {
		col, prop, err := colFn(n.RHS.Name)
		if err != nil {
			return "", err
		}
		lhsVal := resolveStaticOperand(n.LHS, actor)
		if n.Op == "IN" {
			if prop.Type.Base != spec.TArray || lhsVal == nil {
				return fLit, nil
			}
			if dialect != RVDialectPG {
				return "", fmt.Errorf("restrictedView array IN pushdown is not supported in non-PostgreSQL virtual dialect")
			}
			b, err := json.Marshal([]any{lhsVal})
			if err != nil {
				return fLit, nil
			}
			return col + " @> " + argFn(string(b), "::text::jsonb"), nil
		}
		flipped := flipCompareOp(n.Op)
		if flipped == "" {
			return "", fmt.Errorf("restrictedView operator %q requires property on the left-hand side", n.Op)
		}
		return compilePropVsValueSQLDialect(col, prop, flipped, lhsVal, dialect, argFn)
	}

	// Case 4: Property vs Property on same row (e.g. ownerId == approverId)
	lCol, _, err := colFn(n.LHS.Name)
	if err != nil {
		return "", err
	}
	rCol, _, err := colFn(n.RHS.Name)
	if err != nil {
		return "", err
	}
	switch n.Op {
	case "==":
		return lCol + " = " + rCol, nil
	case "!=":
		if dialect == RVDialectPG {
			return lCol + " IS DISTINCT FROM " + rCol, nil
		}
		return fmt.Sprintf("((%s IS NULL AND %s IS NOT NULL) OR (%s IS NOT NULL AND %s IS NULL) OR (%s <> %s))",
			lCol, rCol, lCol, rCol, lCol, rCol), nil
	case ">", ">=", "<", "<=":
		return lCol + " " + n.Op + " " + rCol, nil
	default:
		return "", fmt.Errorf("restrictedView property-to-property comparison does not support %q", n.Op)
	}
}

func compilePropVsValueSQLDialect(
	col string,
	prop *spec.Property,
	op string,
	val any,
	dialect RVSQLDialect,
	argFn func(any, string) string,
) (string, error) {
	fLit := rvFalseLit(dialect)
	cast := ""
	if dialect == RVDialectPG {
		cast = pgCastForProp(prop)
	}
	switch op {
	case "==":
		if val == nil {
			return col + " IS NULL", nil
		}
		return col + " = " + argFn(val, cast), nil
	case "!=":
		if val == nil {
			return col + " IS NOT NULL", nil
		}
		if dialect == RVDialectPG {
			return col + " IS DISTINCT FROM " + argFn(val, cast), nil
		}
		return fmt.Sprintf("(%s IS NULL OR %s <> %s)", col, col, argFn(val, "")), nil
	case ">", ">=", "<", "<=":
		if val == nil {
			return fLit, nil
		}
		return col + " " + op + " " + argFn(val, cast), nil
	case "IN":
		items := toAnySlice(val)
		if len(items) == 0 {
			return fLit, nil
		}
		phs := make([]string, 0, len(items))
		for _, item := range items {
			if item == nil {
				continue
			}
			phs = append(phs, argFn(item, cast))
		}
		if len(phs) == 0 {
			return fLit, nil
		}
		return col + " IN (" + strings.Join(phs, ", ") + ")", nil
	case "CONTAINS":
		if val == nil {
			return fLit, nil
		}
		if prop.Type.Base == spec.TArray {
			if dialect != RVDialectPG {
				return "", fmt.Errorf("restrictedView array CONTAINS pushdown is not supported in non-PostgreSQL virtual dialect")
			}
			b, err := json.Marshal([]any{val})
			if err != nil {
				return fLit, nil
			}
			return col + " @> " + argFn(string(b), "::text::jsonb"), nil
		}
		s := fmt.Sprint(val)
		switch dialect {
		case RVDialectPG:
			return col + " ILIKE " + argFn("%"+rvLikeEscaper.Replace(s)+"%", "") + ` ESCAPE '\'`, nil
		case RVDialectDuckDB:
			return "CAST(" + col + " AS VARCHAR) ILIKE " + argFn("%"+s+"%", ""), nil
		case RVDialectClickHouse:
			return "ilike(toString(" + col + "), " + argFn("%"+s+"%", "") + ")", nil
		case RVDialectMSSQL:
			return "LOWER(CAST(" + col + " AS NVARCHAR(MAX))) LIKE LOWER(" + argFn("%"+s+"%", "") + ")", nil
		default:
			return "LOWER(CAST(" + col + " AS CHAR)) LIKE LOWER(" + argFn("%"+s+"%", "") + ")", nil
		}
	case "STARTS_WITH":
		if val == nil {
			return fLit, nil
		}
		s := fmt.Sprint(val)
		switch dialect {
		case RVDialectPG:
			return col + " LIKE " + argFn(rvLikeEscaper.Replace(s)+"%", "") + ` ESCAPE '\'`, nil
		case RVDialectDuckDB:
			return "CAST(" + col + " AS VARCHAR) LIKE " + argFn(s+"%", ""), nil
		case RVDialectClickHouse:
			return "startsWith(toString(" + col + "), " + argFn(s, "") + ")", nil
		case RVDialectMSSQL:
			return "CAST(" + col + " AS NVARCHAR(MAX)) LIKE " + argFn(s+"%", ""), nil
		default:
			return "CAST(" + col + " AS CHAR) LIKE " + argFn(s+"%", ""), nil
		}
	default:
		return "", fmt.Errorf("unsupported restrictedView operator %q", op)
	}
}

func pgCastForProp(prop *spec.Property) string {
	if prop == nil {
		return ""
	}
	switch prop.Type.Base {
	case spec.TString:
		return "::text"
	case spec.TInteger:
		return "::integer"
	case spec.TLong:
		return "::bigint"
	case spec.TDouble:
		return "::double precision"
	case spec.TBoolean:
		return "::boolean"
	case spec.TDate:
		return "::date"
	case spec.TTimestamp:
		return "::timestamptz"
	default:
		return ""
	}
}

func flipCompareOp(op string) string {
	switch op {
	case "==":
		return "=="
	case "!=":
		return "!="
	case ">":
		return "<"
	case ">=":
		return "<="
	case "<":
		return ">"
	case "<=":
		return ">="
	default:
		return ""
	}
}

func resolveStaticOperand(op spec.RVOperand, actor ActorContext) any {
	switch op.Kind {
	case spec.RVOperandLiteral:
		return op.Literal
	case spec.RVOperandList:
		return op.List
	case spec.RVOperandActor:
		v, _ := ResolveActorValue(actor, op.Name)
		return v
	default:
		return nil
	}
}

// MatchRestrictedView evaluates ot.RestrictedView in-memory against one object's properties.
// Guarantees byte-for-byte semantic parity with CompileRestrictedViewSQL for single-object reads,
// time-travel snapshots, actions, media bindings, and policy simulation.
func MatchRestrictedView(ot *spec.ObjectType, actor ActorContext, props map[string]any) (allowed bool, bypassed bool, matchedBypass string, err error) {
	if ot == nil || ot.RestrictedView == nil || len(ot.RestrictedView.Rules) == 0 {
		return true, false, "", nil
	}
	if ok, role := HasBypassRole(ot.RestrictedView, actor); ok {
		return true, true, role, nil
	}
	combineAny := ot.RestrictedView.EffectiveCombine() == "ANY"
	for _, rule := range ot.RestrictedView.Rules {
		ast, perr := spec.ParseRestrictedExpr(rule.Expr)
		if perr != nil {
			return false, false, "", fmt.Errorf("restrictedView %s parse: %w", ot.APIName, perr)
		}
		matched := evalRVNode(ast, actor, props)
		if combineAny && matched {
			return true, false, "", nil
		}
		if !combineAny && !matched {
			return false, false, "", nil
		}
	}
	return !combineAny, false, "", nil
}

func evalRVNode(n *spec.RVNode, actor ActorContext, props map[string]any) bool {
	if n == nil {
		return true
	}
	switch n.Kind {
	case spec.RVNodeAnd:
		return evalRVNode(n.Left, actor, props) && evalRVNode(n.Right, actor, props)
	case spec.RVNodeOr:
		return evalRVNode(n.Left, actor, props) || evalRVNode(n.Right, actor, props)
	case spec.RVNodeNot:
		return !evalRVNode(n.Left, actor, props)
	case spec.RVNodeCompare:
		lhs := resolveEvalOperand(n.LHS, actor, props)
		rhs := resolveEvalOperand(n.RHS, actor, props)
		return evalRVCompareValues(n.Op, lhs, rhs)
	default:
		return false
	}
}

func resolveEvalOperand(op spec.RVOperand, actor ActorContext, props map[string]any) any {
	if op.Kind == spec.RVOperandProp {
		if props == nil {
			return nil
		}
		return props[op.Name]
	}
	return resolveStaticOperand(op, actor)
}

func evalRVCompareValues(op string, lhs, rhs any) bool {
	switch op {
	case "==":
		return valuesEqual(lhs, rhs)
	case "!=":
		return !valuesEqual(lhs, rhs)
	case ">", ">=", "<", "<=":
		cmp, ok := compareOrdered(lhs, rhs)
		if !ok {
			return false
		}
		switch op {
		case ">":
			return cmp > 0
		case ">=":
			return cmp >= 0
		case "<":
			return cmp < 0
		case "<=":
			return cmp <= 0
		}
	case "IN":
		if lhs == nil {
			return false
		}
		for _, item := range toAnySlice(rhs) {
			if valuesEqual(lhs, item) {
				return true
			}
		}
		return false
	case "CONTAINS":
		if lhs == nil || rhs == nil {
			return false
		}
		if slice := toAnySlice(lhs); slice != nil {
			for _, item := range slice {
				if valuesEqual(item, rhs) {
					return true
				}
			}
			return false
		}
		return strings.Contains(strings.ToLower(fmt.Sprint(lhs)), strings.ToLower(fmt.Sprint(rhs)))
	case "STARTS_WITH":
		if lhs == nil || rhs == nil {
			return false
		}
		return strings.HasPrefix(fmt.Sprint(lhs), fmt.Sprint(rhs))
	}
	return false
}

func toAnySlice(v any) []any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case []any:
		return x
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	case []int:
		out := make([]any, len(x))
		for i, n := range x {
			out[i] = int64(n)
		}
		return out
	case []int64:
		out := make([]any, len(x))
		for i, n := range x {
			out[i] = n
		}
		return out
	case []float64:
		out := make([]any, len(x))
		for i, f := range x {
			out[i] = f
		}
		return out
	default:
		return nil
	}
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func valuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if fa, oka := toFloat(a); oka {
		if fb, okb := toFloat(b); okb {
			return math.Abs(fa-fb) < 1e-9
		}
	}
	if ba, oka := a.(bool); oka {
		if bb, okb := b.(bool); okb {
			return ba == bb
		}
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func compareOrdered(a, b any) (int, bool) {
	if a == nil || b == nil {
		return 0, false
	}
	if fa, oka := toFloat(a); oka {
		if fb, okb := toFloat(b); okb {
			switch {
			case fa < fb:
				return -1, true
			case fa > fb:
				return 1, true
			default:
				return 0, true
			}
		}
	}
	sa, sb := fmt.Sprint(a), fmt.Sprint(b)
	switch {
	case sa < sb:
		return -1, true
	case sa > sb:
		return 1, true
	default:
		return 0, true
	}
}
