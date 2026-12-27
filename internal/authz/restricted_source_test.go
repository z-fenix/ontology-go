package authz

import (
	"fmt"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

// compileForTest compiles one rule and puts the arguments, quoted, where the statement binds them.
func compileForTest(dialect RVSQLDialect, rule string, actor ActorContext) (sql string, bound int, err error) {
	ot := testRestrictedObjectType()
	ot.RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: rule}}}
	sql, _, _, err = CompileRestrictedViewDialectSQL(ot, actor, dialect,
		func(prop string) (string, *spec.Property, error) {
			return ot.Properties[prop].Column, ot.Properties[prop], nil
		},
		func(val any, cast string) string {
			bound++
			return fmt.Sprintf("<%v>%s", val, cast)
		})
	return sql, bound, err
}

func TestRestrictedViewUsesEveryBoundArgument(t *testing.T) {
	actor := ActorContext{ID: "alice", Department: "ENG"}
	for _, rule := range []string{
		"department == actor.department AND actor.id == 'bob'", "actor.id == 'bob' AND department == actor.department",
		"department == actor.department OR actor.id == 'alice'", "NOT (department == actor.department OR actor.id == 'alice')",
	} {
		for dialect := RVDialectPG; dialect <= RVDialectPGSource; dialect++ {
			sql, bound, err := compileForTest(dialect, rule, actor)
			if err == nil && strings.Count(sql, "<ENG>") != bound {
				t.Errorf("dialect %d, %s: %d arguments bound for %s", dialect, rule, bound, sql)
			}
		}
	}
}

// A source gets a rule only if it lets through every row that MatchRestrictedView allows.
func TestRestrictedViewForSources(t *testing.T) {
	actor := ActorContext{ID: "alice", Department: "ENG", Groups: []string{"A", "B"},
		Attributes: map[string]any{"part": "50%_[x]!", "level": 3.0, "limit": 2.5, "word": "high"}}
	const none = "" // left to MatchRestrictedView
	for _, tc := range []struct {
		rule                                       string
		postgres, mysql, clickhouse, mssql, duckdb string
	}{
		{"region == actor.department",
			"(CAST(region AS TEXT) = <ENG>::text)", "(region = <ENG>)", "(region = <ENG>)", "(region = <ENG>)", "(region = <ENG>)"},
		{"region IN actor.groups",
			"(CAST(region AS TEXT) IN (<A>::text, <B>::text))", "(region IN (<A>, <B>))", "(region IN (<A>, <B>))", "(region IN (<A>, <B>))", "(region IN (<A>, <B>))"},
		{"region == 5",
			"(CAST(region AS TEXT) = <5>::text)", "(region = <5>)", "(region = <5>)", "(region = <5>)", "(region = <5>)"},
		{"region == null",
			"(region IS NULL)", "(region IS NULL)", "(region IS NULL)", "(region IS NULL)", "(region IS NULL)"},

		// MySQL and SQL Server take 'eng' for 'ENG', which MatchRestrictedView does not.
		{"region != actor.department",
			"((region IS NULL OR CAST(region AS TEXT) <> <ENG>::text))", none, "((region IS NULL OR region <> <ENG>))", none, "((region IS NULL OR region <> <ENG>))"},
		{"NOT (region == actor.department)",
			"(CASE WHEN (CAST(region AS TEXT) = <ENG>::text) THEN 0 ELSE 1 END = 1)", none,
			"(CASE WHEN (region = <ENG>) THEN 0 ELSE 1 END = 1)", none, "(CASE WHEN (region = <ENG>) THEN 0 ELSE 1 END = 1)"},
		{"NOT (region != actor.department)",
			"(CASE WHEN ((region IS NULL OR CAST(region AS TEXT) <> <ENG>::text)) THEN 0 ELSE 1 END = 1)",
			"(CASE WHEN ((region IS NULL OR region <> <ENG>)) THEN 0 ELSE 1 END = 1)",
			"(CASE WHEN ((region IS NULL OR region <> <ENG>)) THEN 0 ELSE 1 END = 1)",
			"(CASE WHEN ((region IS NULL OR region <> <ENG>)) THEN 0 ELSE 1 END = 1)",
			"(CASE WHEN ((region IS NULL OR region <> <ENG>)) THEN 0 ELSE 1 END = 1)"},
		{"NOT (NOT (region == actor.department))",
			"(CASE WHEN (CASE WHEN (CAST(region AS TEXT) = <ENG>::text) THEN 0 ELSE 1 END = 1) THEN 0 ELSE 1 END = 1)",
			"(CASE WHEN (CASE WHEN (region = <ENG>) THEN 0 ELSE 1 END = 1) THEN 0 ELSE 1 END = 1)",
			"(CASE WHEN (CASE WHEN (region = <ENG>) THEN 0 ELSE 1 END = 1) THEN 0 ELSE 1 END = 1)",
			"(CASE WHEN (CASE WHEN (region = <ENG>) THEN 0 ELSE 1 END = 1) THEN 0 ELSE 1 END = 1)",
			"(CASE WHEN (CASE WHEN (region = <ENG>) THEN 0 ELSE 1 END = 1) THEN 0 ELSE 1 END = 1)"},
		{"region > 'B'",
			`(CAST(region AS TEXT) COLLATE "C" > <B>::text)`, none, "(region > <B>)", none, "(region > <B>)"},
		{"ownerId == department",
			"(CAST(owner_id AS TEXT) = CAST(department AS TEXT))", "(owner_id = department)", "(owner_id = department)", "(owner_id = department)", "(owner_id = department)"},

		// The characters of the value stand for themselves.
		{"region CONTAINS actor.attributes.part",
			"(LOWER(CAST(region AS TEXT)) LIKE LOWER(<%50!%!_![x]!!%>::text) ESCAPE '!')",
			"(LOWER(CAST(region AS CHAR)) LIKE LOWER(<%50!%!_![x]!!%>) ESCAPE '!')",
			"(positionCaseInsensitiveUTF8(toString(region), <50%_[x]!>) > 0)",
			"(LOWER(CAST(region AS NVARCHAR(MAX))) LIKE LOWER(<%50!%!_![x]!!%>) ESCAPE '!')",
			"(contains(lower(CAST(region AS VARCHAR)), lower(<50%_[x]!>)))"},
		{"region STARTS_WITH actor.attributes.part",
			"(CAST(region AS TEXT) LIKE <50!%!_![x]!!%>::text ESCAPE '!')", "(CAST(region AS CHAR) LIKE <50!%!_![x]!!%> ESCAPE '!')",
			"(startsWith(toString(region), <50%_[x]!>))", "(CAST(region AS NVARCHAR(MAX)) LIKE <50!%!_![x]!!%> ESCAPE '!')",
			"(starts_with(CAST(region AS VARCHAR), <50%_[x]!>))"},
		{"NOT (region STARTS_WITH 'A')",
			"(CASE WHEN (CAST(region AS TEXT) LIKE <A%>::text ESCAPE '!') THEN 0 ELSE 1 END = 1)", none,
			"(CASE WHEN (startsWith(toString(region), <A>)) THEN 0 ELSE 1 END = 1)", none,
			"(CASE WHEN (starts_with(CAST(region AS VARCHAR), <A>)) THEN 0 ELSE 1 END = 1)"},
		{"riskScore CONTAINS '1'", none, none, none, none, none},

		// A source may refuse to compare a number with something else.
		{"riskScore >= actor.attributes.level",
			"(risk_score >= <3>::integer)", "(risk_score >= <3>)", "(risk_score >= <3>)", "(risk_score >= <3>)", "(risk_score >= <3>)"},
		{"riskScore >= actor.attributes.limit",
			"(risk_score >= <2.5>::double precision)", "(risk_score >= <2.5>)", "(risk_score >= <2.5>)", "(risk_score >= <2.5>)", "(risk_score >= <2.5>)"},
		{"riskScore == actor.attributes.word", "(1 = 0)", "(1 = 0)", "(1 = 0)", "(1 = 0)", "(1 = 0)"},
		{"NOT (riskScore == actor.attributes.word)", "(CASE WHEN (1 = 1) THEN 0 ELSE 1 END = 1)", "(CASE WHEN (1 = 1) THEN 0 ELSE 1 END = 1)",
			"(CASE WHEN (1 = 1) THEN 0 ELSE 1 END = 1)", "(CASE WHEN (1 = 1) THEN 0 ELSE 1 END = 1)", "(CASE WHEN (1 = 1) THEN 0 ELSE 1 END = 1)"},
		{"riskScore IN ('high', '7')", "(risk_score IN (<7>::integer))", "(risk_score IN (<7>))", "(risk_score IN (<7>))", "(risk_score IN (<7>))", "(risk_score IN (<7>))"},

		{"actor.id IN reviewers",
			`((jsonb_typeof(to_jsonb(reviewers)) <> 'array' OR to_jsonb(reviewers) @> <["alice"]>::text::jsonb))`, none, none, none, none},
		{"NOT (reviewers CONTAINS actor.id)",
			`(CASE WHEN ((to_jsonb(reviewers) @> <["alice"]>::text::jsonb)) THEN 0 ELSE 1 END = 1)`, none, none, none, none},
		{"reviewers CONTAINS '7'",
			`((jsonb_typeof(to_jsonb(reviewers)) <> 'array' OR to_jsonb(reviewers) @> <["7"]>::text::jsonb OR to_jsonb(reviewers) @> <[7]>::text::jsonb))`, none, none, none, none},
		{"actor.groups IN reviewers", none, none, none, none, none},
		{"reviewers == 'alice'", none, none, none, none, none},
		{"actor.id IN region", "(1 = 0)", "(1 = 0)", "(1 = 0)", "(1 = 0)", "(1 = 0)"},
	} {
		for dialect, want := range map[RVSQLDialect]string{RVDialectPGSource: tc.postgres, RVDialectMySQL: tc.mysql,
			RVDialectClickHouse: tc.clickhouse, RVDialectMSSQL: tc.mssql, RVDialectDuckDB: tc.duckdb} {
			got, _, err := compileForTest(dialect, tc.rule, actor)
			if (err != nil) != (want == none) || got != want {
				t.Errorf("dialect %d, %s:\n got %s (%v)\nwant %s", dialect, tc.rule, got, err, want)
			}
		}
	}
}
