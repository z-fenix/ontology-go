package authz

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/acme/ontology/internal/spec"
)

// errNotInSource leaves a Restricted View to MatchRestrictedView, which checks the rows of a virtual table in any case.
var errNotInSource = errors.New("the source of the virtual table cannot evaluate this restrictedView")

// sourceComparison translates one comparison for the source of a virtual table. Since every row that comes back is
// checked by MatchRestrictedView, the SQL may be true for too many rows, but not false for one that it allows. Under an
// odd number of NOTs it is the other way round.
type sourceComparison struct {
	dialect RVSQLDialect
	negated bool
	argFn   func(any, string) string
}

// arg binds val. Only PostgreSQL needs to be told its type.
func (s sourceComparison) arg(val any, cast string) string {
	if s.dialect != RVDialectPGSource {
		cast = ""
	}
	return s.argFn(val, cast)
}

func compileSourceCompareSQL(
	n *spec.RVNode,
	actor ActorContext,
	dialect RVSQLDialect,
	negated bool,
	colFn func(string) (string, *spec.Property, error),
	argFn func(any, string) string,
) (string, error) {
	s := sourceComparison{dialect: dialect, negated: negated, argFn: argFn}
	lhs, op, rhs := n.LHS, n.Op, n.RHS
	if lhs.Kind != spec.RVOperandProp {
		if op == "IN" {
			col, prop, err := colFn(rhs.Name)
			if err != nil {
				return "", err
			}
			val := resolveStaticOperand(lhs, actor)
			if prop.Type.Base != spec.TArray || val == nil {
				return rvFalseLit(dialect), nil
			}
			return s.hasElement(col, val)
		}
		if op = flipCompareOp(op); op == "" {
			return "", errNotInSource
		}
		lhs, rhs = rhs, lhs
	}
	col, prop, err := colFn(lhs.Name)
	if err != nil {
		return "", err
	}
	if rhs.Kind == spec.RVOperandProp {
		other, otherProp, err := colFn(rhs.Name)
		if err != nil {
			return "", err
		}
		return s.columns(col, prop, op, other, otherProp)
	}
	return s.columnAndValue(col, prop, op, resolveStaticOperand(rhs, actor))
}

// foldsText reports whether the source takes different texts for equal, and sorts them by its own rules: by default,
// MySQL and SQL Server ignore case and trailing spaces.
func (s sourceComparison) foldsText(prop *spec.Property) bool {
	return prop.Type.Base == spec.TString && (s.dialect == RVDialectMySQL || s.dialect == RVDialectMSSQL)
}

// column is col to compare it with op. PostgreSQL has no operators for text and, for example, an enum or a uuid.
func (s sourceComparison) column(col string, prop *spec.Property, op string) string {
	if s.dialect != RVDialectPGSource || prop.Type.Base != spec.TString {
		return col
	}
	col = "CAST(" + col + " AS TEXT)"
	switch op {
	case ">", ">=", "<", "<=":
		col += ` COLLATE "C"`
	}
	return col
}

func (s sourceComparison) columns(l string, lProp *spec.Property, op, r string, rProp *spec.Property) (string, error) {
	if lProp.Type.Base != rProp.Type.Base || lProp.Type.Base == spec.TArray || s.unsure(lProp, op) {
		return "", errNotInSource
	}
	l, r = s.column(l, lProp, op), s.column(r, rProp, op)
	switch op {
	case "==":
		return l + " = " + r, nil
	case "!=":
		return fmt.Sprintf("((%s IS NULL AND %s IS NOT NULL) OR (%s IS NOT NULL AND %s IS NULL) OR (%s <> %s))", l, r, l, r, l, r), nil
	case ">", ">=", "<", "<=":
		return l + " " + op + " " + r, nil
	}
	return "", errNotInSource
}

// unsure reports whether folding text could make the source decide against a row that MatchRestrictedView allows.
func (s sourceComparison) unsure(prop *spec.Property, op string) bool {
	if !s.foldsText(prop) {
		return false
	}
	switch op {
	case "==", "IN", "CONTAINS", "STARTS_WITH": // true for too many rows
		return s.negated
	case "!=": // false for too many rows
		return !s.negated
	}
	return true
}

func (s sourceComparison) columnAndValue(col string, prop *spec.Property, op string, val any) (string, error) {
	val, ok := rvArg(prop.Type.Base, op, val, s.negated)
	if !ok {
		return rvBoolLit(s.dialect, s.negated), nil
	}
	switch {
	case val == nil && op == "==":
		return col + " IS NULL", nil
	case val == nil && op == "!=":
		return col + " IS NOT NULL", nil
	case val == nil:
		return rvFalseLit(s.dialect), nil
	case prop.Type.Base == spec.TArray && op == "CONTAINS":
		return s.hasElement(col, val)
	case s.unsure(prop, op):
		return "", errNotInSource
	}
	switch op {
	case "CONTAINS", "STARTS_WITH":
		part, _ := rvText("", val)
		return s.match(col, prop, op, part)
	case "IN":
		var values []string
		for _, item := range toAnySlice(val) {
			if item == nil {
				continue
			}
			v, err := s.value(prop, item)
			if err != nil {
				return "", err
			}
			values = append(values, v)
		}
		if len(values) == 0 {
			return rvFalseLit(s.dialect), nil
		}
		return s.column(col, prop, op) + " IN (" + strings.Join(values, ", ") + ")", nil
	}
	v, err := s.value(prop, val)
	if err != nil {
		return "", err
	}
	compared := s.column(col, prop, op)
	switch op {
	case "==":
		return compared + " = " + v, nil
	case "!=":
		return "(" + col + " IS NULL OR " + compared + " <> " + v + ")", nil
	case ">", ">=", "<", "<=":
		return compared + " " + op + " " + v, nil
	}
	return "", errNotInSource
}

// value binds a value that rvArg has read for prop.
func (s sourceComparison) value(prop *spec.Property, val any) (string, error) {
	if prop.Type.Base == spec.TArray {
		return "", errNotInSource
	}
	cast, t := pgCastForValue(prop, val), time.Time{}
	val = rvBound(prop.Type.Base, val)
	if prop.Type.Base == spec.TTimestamp {
		t, _ = val.(time.Time)
		cast = "" // PostgreSQL then takes a timestamp for a column without a time zone, whatever the zone of the session
	}
	switch {
	case s.dialect != RVDialectPGSource && prop.Type.Base.IsTemporal() && (val == "infinity" || val == "-infinity"):
		return "", errNotInSource
	case s.dialect == RVDialectClickHouse && prop.Type.Base == spec.TTimestamp && (t.Nanosecond() != 0 || t.Year() < 1971 || t.Year() > 2105):
		return "", errNotInSource // the driver sends a DateTime, which has whole seconds and ends in 2106
	}
	return s.arg(val, cast), nil
}

// sourceLikeEscaper takes "!", as a backslash is an escape in the literals of MySQL. "[" is special to SQL Server only.
var sourceLikeEscaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_", "[", "![")

// match looks for part in a text, and for CONTAINS in any case. Other types have a different text in each source.
func (s sourceComparison) match(col string, prop *spec.Property, op, part string) (string, error) {
	if prop.Type.Base != spec.TString {
		return "", errNotInSource
	}
	contains := op == "CONTAINS"
	switch s.dialect {
	case RVDialectClickHouse:
		if contains {
			return "positionCaseInsensitiveUTF8(toString(" + col + "), " + s.arg(part, "::text") + ") > 0", nil
		}
		return "startsWith(toString(" + col + "), " + s.arg(part, "::text") + ")", nil
	case RVDialectDuckDB:
		if contains {
			return "contains(lower(CAST(" + col + " AS VARCHAR)), lower(" + s.arg(part, "::text") + "))", nil
		}
		return "starts_with(CAST(" + col + " AS VARCHAR), " + s.arg(part, "::text") + ")", nil
	}
	text := map[RVSQLDialect]string{RVDialectPGSource: "TEXT", RVDialectMSSQL: "NVARCHAR(MAX)", RVDialectMySQL: "CHAR"}[s.dialect]
	if text == "" {
		return "", errNotInSource
	}
	col, part = "CAST("+col+" AS "+text+")", sourceLikeEscaper.Replace(part)+"%"
	if contains {
		return "LOWER(" + col + ") LIKE LOWER(" + s.arg("%"+part, "::text") + ") ESCAPE '!'", nil
	}
	return col + " LIKE " + s.arg(part, "::text") + " ESCAPE '!'", nil
}

// hasElement reports whether the array col has an element that valuesEqual takes for val. Only PostgreSQL is asked:
// elsewhere, how an array is kept is up to the source.
func (s sourceComparison) hasElement(col string, val any) (string, error) {
	if s.dialect != RVDialectPGSource {
		return "", errNotInSource
	}
	equal := []any{val}
	switch x := val.(type) {
	case string:
		// An id may be a number in the source. The text of a large one differs, so a NOT cannot rely on this.
		if !s.negated && json.Valid([]byte(x)) {
			equal = append(equal, json.RawMessage(x))
		}
	case bool:
		equal = append(equal, fmt.Sprint(x))
	default:
		if _, ok := toFloat(val); !ok {
			return "", errNotInSource
		}
		equal = append(equal, fmt.Sprint(val))
	}
	// The column may be a native array, json or jsonb. If it is something else, MatchRestrictedView decides.
	array := "to_jsonb(" + col + ")"
	var conds []string
	if !s.negated {
		conds = append(conds, "jsonb_typeof("+array+") <> 'array'")
	}
	for _, e := range equal {
		b, err := json.Marshal([]any{e})
		if err != nil {
			return "", errNotInSource
		}
		conds = append(conds, array+" @> "+s.arg(string(b), "::text::jsonb"))
	}
	return "(" + strings.Join(conds, " OR ") + ")", nil
}
