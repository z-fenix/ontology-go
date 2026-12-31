package objstore

import (
	"context"
	"sort"
	"strings"
)

type markingsCtxKey struct{}

type markingsCtxVal struct {
	markings []string
	enforce  bool
}

// WithCallerMarkings attaches the authenticated caller's CBAC markings onto ctx so objstore
// read queries push down dual-mode CBAC (ORGANIZATION OR x mandatory markings AND) and schema-level markings.
func WithCallerMarkings(ctx context.Context, markings []string) context.Context {
	seen := make(map[string]bool, len(markings))
	norm := make([]string, 0, len(markings))
	for _, m := range markings {
		u := strings.ToUpper(strings.TrimSpace(m))
		if u != "" && !seen[u] {
			seen[u] = true
			norm = append(norm, u)
		}
	}
	sort.Strings(norm)
	return context.WithValue(ctx, markingsCtxKey{}, markingsCtxVal{markings: norm, enforce: true})
}

// WithoutCallerMarkings disables CBAC marking filtering on ctx for internal existence probes
// (never expose returned row properties to callers).
func WithoutCallerMarkings(ctx context.Context) context.Context {
	return context.WithValue(ctx, markingsCtxKey{}, markingsCtxVal{enforce: false})
}

// CallerMarkingsFrom extracts caller markings and whether CBAC marking filtering is active on ctx.
func CallerMarkingsFrom(ctx context.Context) ([]string, bool) {
	if ctx == nil {
		return nil, false
	}
	v, ok := ctx.Value(markingsCtxKey{}).(markingsCtxVal)
	if !ok || !v.enforce {
		return nil, false
	}
	return v.markings, true
}

func isOrgMarking(m string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(m)), "ORGANIZATION:")
}

// dualModeMarkingsSQL builds a PostgreSQL boolean predicate enforcing Palantir dual-mode CBAC:
//   - Every non-ORGANIZATION:* marking in colExpr MUST be held in paramExpr (conjunctive AND).
//   - If colExpr contains one or more ORGANIZATION:* markings, at least one MUST be held in paramExpr (disjunctive OR).
//   - Unmarked rows (cardinality = 0) short-circuit to TRUE.
func dualModeMarkingsSQL(colExpr, paramExpr string) string {
	return "(cardinality(" + colExpr + ") = 0 OR (" +
		"NOT EXISTS (SELECT 1 FROM unnest(" + colExpr + ") AS _mk WHERE _mk NOT LIKE 'ORGANIZATION:%' AND _mk <> ALL(" + paramExpr + ")) " +
		"AND (NOT EXISTS (SELECT 1 FROM unnest(" + colExpr + ") AS _mk WHERE _mk LIKE 'ORGANIZATION:%') " +
		"OR EXISTS (SELECT 1 FROM unnest(" + colExpr + ") AS _mk WHERE _mk LIKE 'ORGANIZATION:%' AND _mk = ANY(" + paramExpr + ")))))"
}

func satisfiesAllMarkings(caller, required []string) bool {
	if len(required) == 0 {
		return true
	}
	held := make(map[string]bool, len(caller))
	for _, m := range caller {
		if u := strings.ToUpper(strings.TrimSpace(m)); u != "" {
			held[u] = true
		}
	}
	hasOrgReq := false
	matchedOrg := false
	for _, r := range required {
		u := strings.ToUpper(strings.TrimSpace(r))
		if u == "" {
			continue
		}
		if isOrgMarking(u) {
			hasOrgReq = true
			if held[u] {
				matchedOrg = true
			}
			continue
		}
		if !held[u] {
			return false
		}
	}
	return !hasOrgReq || matchedOrg
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// PropInScope matches rows where stored scalar Property equals any of Values.
type PropInScope struct {
	Property string
	Values   []string
}

// PKInScope matches rows where _pk equals any of PKs.
type PKInScope struct {
	PKs []string
}

// ParentScope matches rows whose single-valued FKProperty points to a live ParentType row matching Pred.
type ParentScope struct {
	FKProperty string
	ParentType string
	Pred       RowScope
}

// RowScope is a relational row-level visibility predicate over an ObjectType's rows.
type RowScope struct {
	All    bool
	None   bool
	Or     []RowScope
	And    []RowScope
	Not    *RowScope
	PropIn *PropInScope
	PKIn   *PKInScope
	Parent *ParentScope
}

// TypeAccess defines the row-level SQL visibility restriction for one ObjectType during a query.
// Zero value (or All: true) imposes no restriction.
type TypeAccess struct {
	All   bool
	PKs   []string  // 1-phase ListObjects PK pushdown (non-nil empty slice matches nothing)
	Scope *RowScope // 2-phase relational scope pushdown (or virtual log audit filter)
}

// VisMap maps ObjectType apiName -> TypeAccess for multi-table / subquery visibility trimming.
type VisMap map[string]TypeAccess
