package authz

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/acme/ontology/internal/spec"
)

func timedObjectType() *spec.ObjectType {
	return &spec.ObjectType{APIName: "Ticket", Properties: map[string]*spec.Property{
		"openedAt": {APIName: "openedAt", Type: spec.TypeRef{Base: spec.TTimestamp}, Column: "opened_at"},
		"closedAt": {APIName: "closedAt", Type: spec.TypeRef{Base: spec.TTimestamp}, Column: "closed_at"},
		"dueOn":    {APIName: "dueOn", Type: spec.TypeRef{Base: spec.TDate}, Column: "due_on"},
	}}
}

func TestRestrictedViewComparesTimes(t *testing.T) {
	shanghai := time.FixedZone("", 8*3600)
	eight := time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC)
	actor := ActorContext{ID: "alice", Attributes: map[string]any{
		"since": "2026-01-01T07:00:00Z", "at": eight.In(shanghai), "epoch": 1767254400.0, "days": []any{"soon", "2026-01-01T08:00:00Z"}, "other": []any{"soon"}}}
	// The same moment, as the stores, a snapshot and the sources of virtual tables return it.
	for name, opened := range map[string]any{
		"time": eight, "time elsewhere": eight.In(shanghai), "text": "2026-01-01T08:00:00Z", "text elsewhere": "2026-01-01T16:00:00.000+08:00", "text without zone": "2026-01-01 08:00:00",
	} {
		props := map[string]any{"openedAt": opened, "closedAt": "2026-01-01T09:00:00+01:00", "dueOn": "2026-01-01"}
		for expr, want := range map[string]bool{
			"openedAt <= '2026-01-01T00:00:00Z'":        false,
			"openedAt >= '2026-01-01T00:00:00Z'":        true,
			"openedAt == '2026-01-01T08:00:00Z'":        true,
			"openedAt == '2026-01-01T09:00:00.0+01:00'": true,
			"openedAt == '2026-01-01T08:00:00+08:00'":   false,
			"openedAt != '2026-01-01T16:00:00+08:00'":   false,
			"openedAt > '2026-01-01T08:00:00+08:00'":    true,
			"openedAt >= '2026-01-01'":                  true,
			"openedAt < '2026-01-01'":                   false,
			"openedAt == '2026-01-01 08:00'":            true,
			"openedAt == '2026-01-01 16:00+08'":         true,
			"'2026-01-01T07:59:59Z' < openedAt":         true,
			"openedAt >= actor.attributes.since":        true,
			"openedAt == actor.attributes.at":           true,
			"openedAt IN ('2026-01-01T16:00:00+08:00')": true,
			"openedAt == closedAt":                      true,
			"openedAt > dueOn":                          true,
			"openedAt == null":                          false,
			"openedAt != null":                          true,
			"dueOn == '2026-01-01'":                     true,
			"dueOn == '2026-01-01T00:00:00Z'":           true,
			"dueOn >= '2026-01-01T23:00:00-08:00'":      true,
			"dueOn < '2026-01-02'":                      true,

			// What is no time matches nothing, whichever way it is asked.
			"openedAt <= 'soon'":                             false,
			"openedAt != 'soon'":                             false,
			"NOT (openedAt == 'soon')":                       false,
			"NOT (NOT (openedAt != 'soon'))":                 false,
			"openedAt >= actor.attributes.epoch":             false,
			"NOT (openedAt >= actor.attributes.epoch)":       false,
			"openedAt IN actor.attributes.days":              true,
			"NOT (openedAt IN actor.attributes.other)":       false,
			"dueOn != '01/01/2026'":                          false,
			"openedAt != 'soon' OR actor.id == 'alice'":      true,
			"NOT (openedAt == 'soon' AND actor.id == 'bob')": true,
			"NOT (openedAt == 'soon' AND actor.id != 'bob')": false,
			"NOT (openedAt >= actor.attributes.none)":        true, // as for any other type
		} {
			ot := timedObjectType()
			ot.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: expr}}}
			if got, _, _, err := MatchRestrictedView(ot, actor, props); err != nil || got != want {
				t.Errorf("%s: %s = %v, %v", name, expr, got, err)
			}
			ot.WritePolicy = &spec.WritePolicy{Rules: []spec.WritePolicyRule{{Expr: expr}}}
			if got, _, _, err := MatchWritePolicy(ot, "MODIFY", actor, props); err != nil || got != want {
				t.Errorf("%s: write policy %s = %v, %v", name, expr, got, err)
			}
		}
	}
}

// A row without the time, or with something else, is not let through for it.
func TestRestrictedViewWithoutTimes(t *testing.T) {
	for _, tc := range []struct {
		opened any
		expr   string
		want   bool
	}{
		{nil, "openedAt == null", true},
		{nil, "openedAt != '2026-01-01'", true},
		{nil, "openedAt <= '2026-01-01'", false},
		{nil, "NOT (openedAt <= '2026-01-01')", true},
		{nil, "openedAt != 'soon'", false},
		{nil, "NOT (openedAt IN ('soon'))", false},
		{nil, "openedAt == closedAt", false},
		{nil, "openedAt != closedAt", false},
		{"01.01.2026", "openedAt <= '2026-01-01'", false},
		{"01.01.2026", "NOT (openedAt <= '2026-01-01')", false},
		{"01.01.2026", "openedAt != '2026-01-01'", false},
		{"01.01.2026", "openedAt != null", true},
		{"01.01.2026", "openedAt == null", false},
	} {
		ot := timedObjectType()
		ot.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: tc.expr}}}
		if got, _, _, err := MatchRestrictedView(ot, ActorContext{}, map[string]any{"openedAt": tc.opened}); err != nil || got != tc.want {
			t.Errorf("%v: %s = %v, %v", tc.opened, tc.expr, got, err)
		}
	}
}

func TestRestrictedViewTimesForSources(t *testing.T) {
	noon := time.Date(2026, 1, 1, 4, 0, 0, 0, time.UTC)
	all := []RVSQLDialect{RVDialectPG, RVDialectPGSource, RVDialectMySQL, RVDialectClickHouse, RVDialectMSSQL, RVDialectDuckDB}
	for _, tc := range []struct {
		expr string
		want any    // the argument, or nil if there is none
		sql  string // where that is the same for all sources
		only []RVSQLDialect
	}{
		{"openedAt >= '2026-01-01T12:00:00+08:00'", noon, "", all},
		{"openedAt >= '2026-01-01T12:00:00.5+08:00'", noon.Add(time.Second / 2), "", []RVSQLDialect{RVDialectPG, RVDialectPGSource, RVDialectMySQL, RVDialectMSSQL, RVDialectDuckDB}},
		{"openedAt < '9999-12-31'", time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC), "", []RVSQLDialect{RVDialectPG, RVDialectPGSource, RVDialectMySQL, RVDialectMSSQL, RVDialectDuckDB}},
		{"openedAt < 'infinity'", "infinity", "", []RVSQLDialect{RVDialectPG, RVDialectPGSource}},
		{"dueOn == '2026-01-01T23:00:00-08:00'", "2026-01-01", "", all},
		{"openedAt <= 'soon'", nil, "(1 = 0)", all[1:]},
		{"NOT (dueOn <= 'soon')", nil, "(CASE WHEN (1 = 1) THEN 0 ELSE 1 END = 1)", all[1:]},
		{"NOT (openedAt IN ('2026-01-01', 'soon'))", nil, "(CASE WHEN (1 = 1) THEN 0 ELSE 1 END = 1)", all[1:]},
	} {
		ot := timedObjectType()
		ot.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: tc.expr}}}
		for _, dialect := range all {
			var args []any
			sql, _, _, err := CompileRestrictedViewDialectSQL(ot, ActorContext{}, dialect,
				func(prop string) (string, *spec.Property, error) {
					return ot.Properties[prop].Column, ot.Properties[prop], nil
				},
				func(val any, _ string) string { args = append(args, val); return "?" })
			if dialect == RVDialectPG && tc.want == nil {
				continue // spelled differently
			}
			if !slices.Contains(tc.only, dialect) {
				if err == nil {
					t.Errorf("dialect %d, %s: %s, but the source cannot tell", dialect, tc.expr, sql)
				}
				continue
			}
			if err != nil || tc.want == nil && (len(args) > 0 || sql != tc.sql) || tc.want != nil && (len(args) != 1 || args[0] != tc.want) {
				t.Errorf("dialect %d, %s: %s with %v, %v", dialect, tc.expr, sql, args, err)
			}
		}
	}
}

// CONTAINS and STARTS_WITH search the text of a value, whichever way a store, a snapshot, a source or the parameters of
// an action hold it.
func TestRestrictedViewSearchesTheTextOfValues(t *testing.T) {
	ot := timedObjectType()
	for name, base := range map[string]spec.BaseType{"score": spec.TDouble, "level": spec.TInteger, "code": spec.TString} {
		ot.Properties[name] = &spec.Property{APIName: name, Type: spec.TypeRef{Base: base}, Column: name}
	}
	four := time.Date(2026, 1, 1, 4, 0, 0, 0, time.UTC)
	actor := ActorContext{Attributes: map[string]any{"million": 1000000.0, "numbers": []any{7.0, 1000000.0}}}
	for _, tc := range []struct {
		prop string
		vals []any
		want map[string]bool
	}{
		{"openedAt", []any{four, four.In(time.FixedZone("", 8*3600)), "2026-01-01T04:00:00Z", "2026-01-01T12:00:00.000+08:00", "2026-01-01 04:00:00"}, map[string]bool{
			"openedAt STARTS_WITH '2026-01-01T04:00:00Z'": true,
			"openedAt CONTAINS 't04:'":                    true,
			"openedAt CONTAINS '+'":                       false,
			"NOT (openedAt STARTS_WITH '2026-01-01T12')":  true,
		}},
		{"openedAt", []any{"01.01.2026"}, map[string]bool{
			"openedAt CONTAINS '2026'":       false,
			"NOT (openedAt CONTAINS '2027')": false,
		}},
		{"dueOn", []any{four, "2026-01-01", "2026-01-01T00:00:00Z"}, map[string]bool{
			"dueOn STARTS_WITH '2026-01-01'": true,
			"dueOn CONTAINS ':'":             false,
		}},
		{"score", []any{1000000.0, int64(1000000), "1000000", "1e6", json.Number("1e6")}, map[string]bool{
			"score STARTS_WITH '1000000'":                true,
			"score STARTS_WITH actor.attributes.million": true,
			"score CONTAINS 'e'":                         false,
		}},
		{"score", []any{0.0, math.Copysign(0, -1)}, map[string]bool{"score STARTS_WITH '0'": true}},
		{"level", []any{int64(1000000), 1000000.0, "1000000"}, map[string]bool{
			"level STARTS_WITH '1000000'":                true,
			"level STARTS_WITH actor.attributes.million": true,
		}},
		{"code", []any{"1000000"}, map[string]bool{
			"code == actor.attributes.million":          true,
			"code != actor.attributes.million":          false,
			"code IN actor.attributes.numbers":          true,
			"code CONTAINS actor.attributes.million":    true,
			"actor.attributes.million STARTS_WITH '10'": true,
		}},
	} {
		for _, val := range tc.vals {
			for expr, want := range tc.want {
				ot.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: expr}}}
				if got, _, _, err := MatchRestrictedView(ot, actor, map[string]any{tc.prop: val}); err != nil || got != want {
					t.Errorf("%s with %T %v: %v, %v, want %v", expr, val, val, got, err, want)
				}
			}
		}
	}
}

// The elements of an array are not checked when they are written, and stores and sources hold them in different ways.
func TestRestrictedViewLooksForElements(t *testing.T) {
	ot := timedObjectType()
	add := func(name string, base, elem spec.BaseType) {
		ot.Properties[name] = &spec.Property{APIName: name, Column: name, Type: spec.TypeRef{Base: base}}
		if elem != "" {
			ot.Properties[name].Type.Elem = &spec.TypeRef{Base: elem}
		}
	}
	add("owner", spec.TString, "")
	add("level", spec.TInteger, "")
	add("score", spec.TDouble, "")
	add("sealed", spec.TBoolean, "")
	add("tags", spec.TArray, spec.TString)
	add("codes", spec.TArray, spec.TInteger)
	add("flags", spec.TArray, spec.TBoolean)
	add("days", spec.TArray, spec.TDate)
	actor := ActorContext{ID: "7", Groups: []string{"a"}, Attributes: map[string]any{"no": "7", "number": 7.0, "million": 1e6, "word": "high", "yes": "Yes"}}
	for _, tc := range []struct {
		props map[string]any
		want  map[string]bool
	}{
		{map[string]any{"owner": "a", "tags": []any{"a", nil}}, map[string]bool{
			"owner IN tags": true, "tags CONTAINS owner": true, "NOT (owner IN tags)": false, "level IN tags": false, "tags CONTAINS actor.groups": false,
		}},
		{map[string]any{"owner": "A", "tags": []string{"a", "ab"}}, map[string]bool{"owner IN tags": false, "NOT (tags CONTAINS owner)": true}},
		{map[string]any{"owner": nil, "tags": []any{nil, "<nil>"}}, map[string]bool{"owner IN tags": false, "NOT (owner IN tags)": true}},
		{map[string]any{"owner": "a"}, map[string]bool{"owner IN tags": false, "NOT (tags CONTAINS owner)": true}},
		{map[string]any{"owner": "[a]", "tags": []any{[]any{"a"}}}, map[string]bool{"owner IN tags": false}},
		{map[string]any{"owner": "abc", "tags": "abc"}, map[string]bool{"owner IN tags": false}},
		{map[string]any{"owner": "1000000", "tags": []any{1e6}}, map[string]bool{"owner IN tags": true, "tags CONTAINS actor.attributes.million": true}},
		{map[string]any{"level": int64(7), "score": 7.0, "codes": []any{7.0, 1e6}}, map[string]bool{
			"level IN codes": true, "codes CONTAINS score": true, "actor.id IN codes": true, "actor.attributes.no IN codes": true,
			"actor.attributes.number IN codes": true, "'7.0' IN codes": true, "'1000000' IN codes": true, "codes CONTAINS actor.attributes.word": false,
			"NOT (codes CONTAINS actor.attributes.no)": false, "NOT (codes CONTAINS actor.attributes.word)": true,
		}},
		{map[string]any{"level": int64(7), "codes": []any{"7", "008"}}, map[string]bool{"level IN codes": true, "7 IN codes": true, "'008' IN codes": true, "8 IN codes": false}},
		{map[string]any{"level": int64(7), "codes": []any{int16(7), json.Number("8")}}, map[string]bool{"level IN codes": true, "'8' IN codes": true}},
		{map[string]any{"sealed": true, "flags": []any{"true", false}}, map[string]bool{
			"sealed IN flags": true, "true IN flags": true, "'FALSE' IN flags": true, "flags CONTAINS actor.attributes.yes": false}},
		{map[string]any{"dueOn": time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC), "days": []any{"2026-01-15"}}, map[string]bool{"dueOn IN days": true}},
		{map[string]any{"dueOn": "2026-01-15", "days": []any{"2026-01-15"}}, map[string]bool{"dueOn IN days": true, "'2026-01-15' IN days": true}},
		{map[string]any{"dueOn": "15.01.2026", "days": []any{"15.01.2026"}}, map[string]bool{"dueOn IN days": false, "NOT (dueOn IN days)": false}},
	} {
		for expr, want := range tc.want {
			ot.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: expr}}}
			if got, _, _, err := MatchRestrictedView(ot, actor, tc.props); err != nil || got != want {
				t.Errorf("%v: %s = %v, %v", tc.props, expr, got, err)
			}
		}
	}

	for expr, want := range map[string]string{
		"codes CONTAINS '7'":               `(codes @> <[7]>::text::jsonb OR codes @> <["7"]>::text::jsonb)`,
		"'a' IN tags":                      `(tags @> <["a"]>::text::jsonb)`,
		"tags CONTAINS actor.groups":       "(FALSE)",
		"NOT (actor.attributes.x IN tags)": "(NOT COALESCE((FALSE), FALSE))",
	} {
		ot.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: expr}}}
		colFn := func(prop string) (string, *spec.Property, error) {
			return ot.Properties[prop].Column, ot.Properties[prop], nil
		}
		argFn := func(val any, cast string) string { return fmt.Sprintf("<%v>%s", val, cast) }
		if got, _, _, err := CompileRestrictedViewSQL(ot, actor, colFn, argFn); err != nil || got != want {
			t.Errorf("%s: %s, %v, want %s", expr, got, err, want)
		}
		// Every row of a virtual table is checked in memory, so its source need not look for one property in another.
		ot.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: "owner IN tags"}}}
		if got, _, _, err := CompileRestrictedViewDialectSQL(ot, actor, RVDialectPGSource, colFn, argFn); err == nil {
			t.Errorf("a source got %s", got)
		}
	}
	// Rules with timestamps are not published. An older one still fails instead of missing elements.
	ot.Properties["slots"] = &spec.Property{APIName: "slots", Column: "slots", Type: spec.TypeRef{Base: spec.TArray, Elem: &spec.TypeRef{Base: spec.TTimestamp}}}
	for _, expr := range []string{"openedAt IN slots", "slots CONTAINS openedAt", "tags IN tags", "owner IN owner", "owner CONTAINS owner"} {
		ot.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: expr}}}
		if got, _, _, err := CompileRestrictedViewSQL(ot, actor, func(prop string) (string, *spec.Property, error) {
			return ot.Properties[prop].Column, ot.Properties[prop], nil
		}, func(any, string) string { return "?" }); err == nil {
			t.Errorf("%s: %s", expr, got)
		}
	}
}
