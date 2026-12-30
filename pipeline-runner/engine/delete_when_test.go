package engine

import (
	"errors"
	"testing"
)

func TestEvalDeleteWhenFollowsSQLPrecedenceAndParentheses(t *testing.T) {
	row := func(a, b, c string) map[string]any { return map[string]any{"a": a, "b": b, "c": c} }
	cases := []struct {
		name string
		expr string
		row  map[string]any
		want bool
	}{
		{"AND binds tighter than a preceding OR", `a = 'x' OR b = 'y' AND c = 'z'`, row("x", "-", "-"), true},
		{"the AND group alone is enough", `a = 'x' OR b = 'y' AND c = 'z'`, row("-", "y", "z"), true},
		{"half of the AND group is not enough", `a = 'x' OR b = 'y' AND c = 'z'`, row("-", "y", "-"), false},
		{"AND binds tighter than a following OR", `a = 'x' AND b = 'y' OR c = 'z'`, row("-", "-", "z"), true},
		{"parentheses override precedence", `(a = 'x' OR b = 'y') AND c = 'z'`, row("x", "-", "-"), false},
		{"parentheses override precedence, all met", `(a = 'x' OR b = 'y') AND c = 'z'`, row("x", "-", "z"), true},
		{"trailing group", `a = 'x' AND (b = 'y' OR c = 'z')`, row("-", "-", "z"), false},
		{"trailing group, met", `a = 'x' AND (b = 'y' OR c = 'z')`, row("x", "-", "z"), true},
		{"nested groups", `((a = 'x') OR (b = 'y' AND (c = 'z' OR c = 'w')))`, row("-", "y", "w"), true},
		{"list inside a group", `(a IN ('x', 'y') AND b = 'y') OR c = 'z'`, row("y", "y", "-"), true},
		{"no spaces around parentheses", `(a='x')OR(b='y')AND(c='z')`, row("x", "-", "-"), true},
		{"operators within text", `a = 'salt AND pepper'`, row("salt AND pepper", "-", "-"), true},
		{"operators within a list", `a IN ('salt OR pepper', 'x')`, row("salt OR pepper", "-", "-"), true},
		{"parentheses within text", `a = '(x)' OR b = ')'`, row("(x)", "-", "-"), true},
		{"comma within a listed text", `a IN ('x, y', 'z')`, row("x, y", "-", "-"), true},
		{"escaped quote within text", `a = 'it''s AND that'`, row("it's AND that", "-", "-"), true},
		{"lower-case operators", `a = 'x' or b is not null and c in ('z')`, row("-", "y", "-"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateSafeDeleteWhen(tc.expr); err != nil {
				t.Fatalf("validate %s: %v", tc.expr, err)
			}
			got, err := EvalDeleteWhen(tc.expr, tc.row)
			if err != nil {
				t.Fatalf("evaluate %s: %v", tc.expr, err)
			}
			if got != tc.want {
				t.Fatalf("%s for %v = %v, want %v", tc.expr, tc.row, got, tc.want)
			}
		})
	}
}

func TestEvalDeleteWhenKeepsSingleClauses(t *testing.T) {
	row := map[string]any{"_op": "DELETE", "gone": true, "n": int64(3), "ratio": 1.5, "empty": nil}
	for expr, want := range map[string]bool{
		"":                       false,
		"_op = 'DELETE'":         true,
		`_op != "UPSERT"`:        true,
		"_op = DELETED":          false,
		"_op != 'DELETE'":        false,
		"_op <> 'UPSERT'":        true,
		"gone = true":            true,
		"gone IS TRUE":           true,
		"gone IS FALSE":          false,
		"n = 3":                  true,
		"n IN (1, 2, 3)":         true,
		"ratio = 1.5":            true,
		"n = -3":                 false,
		"empty IS NULL":          true,
		"missing IS NULL":        true,
		"empty IS  NOT  NULL":    false,
		"empty = ''":             false,
		"empty != 'x'":           false,
		"  _op   =   'DELETE'  ": true,
	} {
		got, err := EvalDeleteWhen(expr, row)
		if err != nil {
			t.Errorf("evaluate %q: %v", expr, err)
		} else if got != want {
			t.Errorf("%q = %v, want %v", expr, got, want)
		}
	}
}

func TestValidateSafeDeleteWhenRefusesWhatItCannotEvaluate(t *testing.T) {
	for _, expr := range []string{
		"a = 'x' AND",
		"OR a = 'x'",
		"a = 'x' b = 'y'",
		"(a = 'x'",
		"a = 'x')",
		"()",
		"a = 'x",
		"a = 'x' 'y'",
		"a = salt pepper",
		"NOT a = 'x'",
		"a NOT IN ('x')",
		"a IS NOT TRUE",
		"a > 5",
		"a >= 5",
		"a LIKE 'x%'",
		"a = NULL",
		"a IN (NULL)",
		"a IN ()",
		"a IN ('x',)",
		"a IN 'x'",
		"a = (SELECT 1)",
		"a",
		"a IS",
		"lower(a) = 'x'",
		"a = 'x'; DROP TABLE t",
	} {
		err := ValidateSafeDeleteWhen(expr)
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "INVALID_DELETE_WHEN" {
			t.Errorf("%q: got %v, want INVALID_DELETE_WHEN", expr, err)
		}
	}
}

func TestIcebergMergeDeletesOnlyRowsThatMeetTheWholePredicate(t *testing.T) {
	existing := []map[string]any{{"id": "1"}, {"id": "2"}}
	incoming := []map[string]any{
		{"id": "1", "a": "x", "b": "-", "c": "-"},
		{"id": "2", "a": "-", "b": "y", "c": "-"},
	}
	rows, _, err := ComputeIcebergCoWMerge([]string{"id"}, existing, []string{"id", "a", "b", "c"}, incoming,
		[]string{"id"}, `a = 'x' OR b = 'y' AND c = 'z'`)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0]["id"] != "2" {
		t.Fatalf("got %v, want only the row 2", rows)
	}
}
