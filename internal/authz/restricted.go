package authz

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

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
	RVDialectPG RVSQLDialect = iota // the tables of the object store
	RVDialectMySQL
	RVDialectClickHouse
	RVDialectMSSQL
	RVDialectDuckDB
	RVDialectPGSource // PostgreSQL as the source of virtual tables, with columns of any type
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
// predicate targeting dialect. For the source of a virtual table it holds back no row that
// MatchRestrictedView allows, but may let others through; it fails if the source cannot do that, and
// argFn may have been called by then.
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
		s, cerr := compileRVNodeSQL(ast, actor, dialect, false, colFn, argFn)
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

// compileRVNodeSQL translates n. negated tells that n is under an odd number of NOTs.
func compileRVNodeSQL(
	n *spec.RVNode,
	actor ActorContext,
	dialect RVSQLDialect,
	negated bool,
	colFn func(string) (string, *spec.Property, error),
	argFn func(any, string) string,
) (string, error) {
	if n == nil {
		return rvTrueLit(dialect), nil
	}
	switch n.Kind {
	case spec.RVNodeAnd, spec.RVNodeOr:
		l, err := compileRVNodeSQL(n.Left, actor, dialect, negated, colFn, argFn)
		if err != nil {
			return "", err
		}
		r, err := compileRVNodeSQL(n.Right, actor, dialect, negated, colFn, argFn)
		if err != nil {
			return "", err
		}
		// Both sides stay, even if one is constant: their arguments are bound already, and each must be used.
		return "(" + l + ") " + string(n.Kind) + " (" + r + ")", nil
	case spec.RVNodeNot:
		inner, err := compileRVNodeSQL(n.Left, actor, dialect, !negated, colFn, argFn)
		if err != nil {
			return "", err
		}
		if dialect == RVDialectPG {
			return "NOT COALESCE((" + inner + "), FALSE)", nil
		}
		// What is NULL is not true. SQL Server has no boolean values that COALESCE could take.
		return "CASE WHEN (" + inner + ") THEN 0 ELSE 1 END = 1", nil
	case spec.RVNodeCompare:
		// No object property referenced -> fold to TRUE/FALSE.
		if n.LHS.Kind != spec.RVOperandProp && n.RHS.Kind != spec.RVOperandProp {
			return rvBoolLit(dialect, evalRVCompareValues(n.Op, resolveStaticOperand(n.LHS, actor), resolveStaticOperand(n.RHS, actor))), nil
		}
		if dialect != RVDialectPG {
			return compileSourceCompareSQL(n, actor, dialect, negated, colFn, argFn)
		}
		return compileRVCompareSQL(n, actor, negated, colFn, argFn)
	default:
		return rvFalseLit(dialect), nil
	}
}

func compileRVCompareSQL(
	n *spec.RVNode,
	actor ActorContext,
	negated bool,
	colFn func(string) (string, *spec.Property, error),
	argFn func(any, string) string,
) (string, error) {
	// Case 1: Property on LHS, static/actor value on RHS (most common: region == actor.department, region IN actor.groups)
	if n.LHS.Kind == spec.RVOperandProp && n.RHS.Kind != spec.RVOperandProp {
		col, prop, err := colFn(n.LHS.Name)
		if err != nil {
			return "", err
		}
		rhsVal := resolveStaticOperand(n.RHS, actor)
		return compilePropVsValueSQL(col, prop, n.Op, rhsVal, negated, argFn)
	}

	// Case 2: Static/actor value on LHS, Property on RHS (e.g. actor.id IN assignees, 'CN' == region)
	if n.LHS.Kind != spec.RVOperandProp && n.RHS.Kind == spec.RVOperandProp {
		col, prop, err := colFn(n.RHS.Name)
		if err != nil {
			return "", err
		}
		lhsVal := resolveStaticOperand(n.LHS, actor)
		if n.Op == "IN" {
			if prop.Type.Base != spec.TArray {
				return "FALSE", nil
			}
			return rvElementSQL(col, prop, lhsVal, argFn), nil
		}
		// Flip symmetric/order operators to keep property on LHS.
		flipped := flipCompareOp(n.Op)
		if flipped == "" {
			return "", fmt.Errorf("restrictedView operator %q requires property on the left-hand side", n.Op)
		}
		return compilePropVsValueSQL(col, prop, flipped, lhsVal, negated, argFn)
	}

	// Case 3: Property vs Property on same row (e.g. ownerId == approverId)
	lCol, lProp, err := colFn(n.LHS.Name)
	if err != nil {
		return "", err
	}
	rCol, rProp, err := colFn(n.RHS.Name)
	if err != nil {
		return "", err
	}
	switch {
	case n.Op == "IN" && rProp.Type.Base == spec.TArray && rvLooksUp(lProp):
		return rvPropertyElementSQL(rCol, lCol, lProp), nil
	case n.Op == "CONTAINS" && lProp.Type.Base == spec.TArray && rvLooksUp(rProp):
		return rvPropertyElementSQL(lCol, rCol, rProp), nil
	}
	// A date starts at midnight in UTC, not in the time zone of the session.
	switch l, r := lProp.Type.Base, rProp.Type.Base; {
	case l == spec.TDate && r == spec.TTimestamp:
		lCol = "(" + lCol + "::timestamp AT TIME ZONE 'UTC')"
	case l == spec.TTimestamp && r == spec.TDate:
		rCol = "(" + rCol + "::timestamp AT TIME ZONE 'UTC')"
	}
	switch n.Op {
	case "==":
		return lCol + " = " + rCol, nil
	case "!=":
		return lCol + " IS DISTINCT FROM " + rCol, nil
	case ">", ">=", "<", "<=":
		return rvSortable(lCol, lProp) + " " + n.Op + " " + rCol, nil
	default:
		return "", fmt.Errorf("restrictedView property-to-property comparison does not support %q", n.Op)
	}
}

func compilePropVsValueSQL(
	col string,
	prop *spec.Property,
	op string,
	val any,
	negated bool,
	argFn func(any, string) string,
) (string, error) {
	val, ok := rvArg(prop.Type.Base, op, val, negated)
	if !ok {
		return rvBoolLit(RVDialectPG, negated), nil
	}
	bind := func(val any) string { return argFn(rvBound(prop.Type.Base, val), pgCastForValue(prop, val)) }
	switch op {
	case "==":
		if val == nil {
			return col + " IS NULL", nil
		}
		return col + " = " + bind(val), nil
	case "!=":
		if val == nil {
			return col + " IS NOT NULL", nil
		}
		return col + " IS DISTINCT FROM " + bind(val), nil
	case ">", ">=", "<", "<=":
		if val == nil {
			return "FALSE", nil
		}
		return rvSortable(col, prop) + " " + op + " " + bind(val), nil
	case "IN":
		items := toAnySlice(val)
		if len(items) == 0 {
			return "FALSE", nil
		}
		phs := make([]string, 0, len(items))
		for _, item := range items {
			if item == nil {
				continue
			}
			phs = append(phs, bind(item))
		}
		if len(phs) == 0 {
			return "FALSE", nil
		}
		return col + " IN (" + strings.Join(phs, ", ") + ")", nil
	case "CONTAINS":
		if val == nil {
			return "FALSE", nil
		}
		if prop.Type.Base == spec.TArray {
			return rvElementSQL(col, prop, val, argFn), nil
		}
		s, _ := rvText("", val)
		return rvSearchable(col, prop) + " ILIKE " + argFn("%"+rvLikeEscaper.Replace(s)+"%", "") + ` ESCAPE '\'`, nil
	case "STARTS_WITH":
		if val == nil {
			return "FALSE", nil
		}
		s, _ := rvText("", val)
		return rvSearchable(col, prop) + " LIKE " + argFn(rvLikeEscaper.Replace(s)+"%", "") + ` ESCAPE '\'`, nil
	default:
		return "", fmt.Errorf("unsupported restrictedView operator %q", op)
	}
}

// rvElementSQL looks for val in the array col.
func rvElementSQL(col string, prop *spec.Property, val any, argFn func(any, string) string) string {
	var found []string
	for _, form := range rvElementForms(prop, val) {
		if b, err := json.Marshal([]any{form}); err == nil {
			found = append(found, col+" @> "+argFn(string(b), "::text::jsonb"))
		}
	}
	if len(found) == 0 {
		return "FALSE"
	}
	return strings.Join(found, " OR ")
}

// rvPropertyElementSQL looks for the property col in array, a column of the same row. It compares the text of both,
// for which numbers have no zeros at the end. Names with "_" at the start cannot be those of properties.
func rvPropertyElementSQL(array, col string, prop *spec.Property) string {
	return "EXISTS (SELECT 1 FROM jsonb_array_elements(CASE jsonb_typeof(" + array + ") WHEN 'array' THEN " + array + ` END) AS "_rv"("_item") ` +
		`WHERE CASE jsonb_typeof("_item") WHEN 'number' THEN trim_scale(("_item" #>> '{}')::numeric)::text ` +
		`WHEN 'string' THEN "_item" #>> '{}' WHEN 'boolean' THEN "_item" #>> '{}' END = ` + rvSearchable(col, prop) + ")"
}

// rvSortable is col for PostgreSQL to sort as compareOrdered does: text by its bytes, whatever the collation.
func rvSortable(col string, prop *spec.Property) string {
	if prop.Type.Base == spec.TString {
		return col + ` COLLATE "C"`
	}
	return col
}

// rvSearchable is col for PostgreSQL to search its text, which is that of rvText.
func rvSearchable(col string, prop *spec.Property) string {
	switch prop.Type.Base {
	case spec.TInteger, spec.TLong, spec.TBoolean, spec.TDate:
		return "(" + col + ")::text"
	case spec.TDouble:
		return "(" + col + ")::text::numeric::text" // as text first, since numeric keeps 15 digits only
	case spec.TTimestamp:
		return "(to_json((" + col + ") AT TIME ZONE 'UTC') #>> '{}' || 'Z')"
	}
	return col
}

// pgCastForValue tells PostgreSQL the type of val, which rvArg has read for prop.
func pgCastForValue(prop *spec.Property, val any) string {
	switch prop.Type.Base {
	case spec.TString:
		return "::text"
	case spec.TInteger, spec.TLong:
		f, _ := toFloat(val)
		switch {
		case f != math.Trunc(f) || math.Abs(f) >= 1<<63:
			return "::double precision"
		case prop.Type.Base == spec.TLong || math.Abs(f) >= 1<<31:
			return "::bigint"
		}
		return "::integer"
	case spec.TDouble:
		return "::double precision"
	case spec.TBoolean:
		return "::boolean"
	case spec.TDate:
		return "::date"
	case spec.TTimestamp:
		return "::timestamptz"
	}
	return ""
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

// EvalRestrictedViewRule evaluates one declarative RestrictedViewRule against one object's properties.
func EvalRestrictedViewRule(ot *spec.ObjectType, rule spec.RestrictedViewRule, actor ActorContext, props map[string]any) (bool, error) {
	if ot == nil {
		return false, nil
	}
	ast, perr := spec.ParseRestrictedExpr(rule.Expr)
	if perr != nil {
		return false, fmt.Errorf("restrictedView %s parse: %w", ot.APIName, perr)
	}
	return evalRVNode(ot, ast, actor, props, false), nil
}

// MatchRestrictedView evaluates ot.RestrictedView in-memory against one object's properties.
// It decides as CompileRestrictedViewSQL does, for single-object reads, time-travel snapshots, actions,
// media bindings, and policy simulation.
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
		matched := evalRVNode(ot, ast, actor, props, false)
		if combineAny && matched {
			return true, false, "", nil
		}
		if !combineAny && !matched {
			return false, false, "", nil
		}
	}
	return !combineAny, false, "", nil
}

// evalRVNode evaluates n for one object of type ot. negated tells that n is under an odd number of NOTs.
func evalRVNode(ot *spec.ObjectType, n *spec.RVNode, actor ActorContext, props map[string]any, negated bool) bool {
	if n == nil {
		return true
	}
	switch n.Kind {
	case spec.RVNodeAnd:
		return evalRVNode(ot, n.Left, actor, props, negated) && evalRVNode(ot, n.Right, actor, props, negated)
	case spec.RVNodeOr:
		return evalRVNode(ot, n.Left, actor, props, negated) || evalRVNode(ot, n.Right, actor, props, negated)
	case spec.RVNodeNot:
		return !evalRVNode(ot, n.Left, actor, props, !negated)
	case spec.RVNodeCompare:
		return evalRVCompare(ot, n, actor, props, negated)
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
		text, _ := rvText("", lhs)
		part, _ := rvText("", rhs)
		return strings.Contains(strings.ToLower(text), strings.ToLower(part))
	case "STARTS_WITH":
		if lhs == nil || rhs == nil {
			return false
		}
		text, _ := rvText("", lhs)
		part, _ := rvText("", rhs)
		return strings.HasPrefix(text, part)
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
	if ta, oka := a.(time.Time); oka {
		if tb, okb := b.(time.Time); okb {
			return ta.Equal(tb)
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
	if ta, oka := a.(time.Time); oka {
		if tb, okb := b.(time.Time); okb {
			return ta.Compare(tb), true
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
