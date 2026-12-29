package query

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
)

// Permission-filtering strategies, reported as "visibility" in responses and in metrics.
//
//   - none: the object type has no authz block; nothing is filtered.
//   - pushdown: the caller's visible set or 2-phase relational scope came from OpenFGA and is
//     applied directly in SQL, so pagination, sorting and aggregation are exact and unbounded by MaxScan.
//   - per_object: one Check per candidate row (ListObjects unavailable, or its result too large or
//     possibly truncated and no static 2-phase scope reduction applies); searches read at most MaxScan candidates per page.
const (
	VisibilityNone      = "none"
	VisibilityPushdown  = "pushdown"
	VisibilityPerObject = "per_object"
)

// visibility is the strategy chosen for one read.
type visibility struct {
	strategy string
	// set is the caller's visible PK set (1-phase pushdown).
	set *authz.Visible
	// scope is a 2-phase relational SQL scope predicate (or virtual [Log] audit predicate).
	scope *objstore.RowScope
}

// ids returns the visible primary keys (non-nil, so an empty set matches nothing in SQL).
func (v visibility) ids() []string {
	if v.set == nil || v.set.IDs == nil {
		return []string{}
	}
	return v.set.IDs
}

func (v visibility) toTypeAccess() (objstore.TypeAccess, bool) {
	switch v.strategy {
	case VisibilityNone:
		return objstore.TypeAccess{All: true}, true
	case VisibilityPushdown:
		if v.scope != nil {
			return objstore.TypeAccess{Scope: v.scope}, true
		}
		return objstore.TypeAccess{PKs: v.ids()}, true
	default:
		return objstore.TypeAccess{}, false
	}
}

// person is who c acts for: its permissions decide what c may view. Whether an agent may use the ontology at all
// is decided by its token (auth.Principal.MayUseOntology). An agent that acts for nobody has no permissions.
func (c Caller) person() (id string, ok bool) {
	if c.Kind == "AGENT" {
		return c.OnBehalfOf, c.OnBehalfOf != ""
	}
	return c.ID, true
}

// callerUsers names the person of c in OpenFGA.
func callerUsers(ctx context.Context, c Caller) ([]string, bool) {
	id, ok := c.person()
	if !ok {
		return nil, false
	}
	return []string{authz.UserName(ctx, id)}, true
}

func (s *Service) isAuditor(c Caller) bool {
	for _, g := range c.Groups {
		for _, ag := range s.AuditGroups {
			if g == ag {
				return true
			}
		}
	}
	return false
}

func (s *Service) virtualLogScope(c Caller) visibility {
	if s.isAuditor(c) {
		return visibility{strategy: VisibilityNone}
	}
	person, ok := c.person()
	if !ok {
		return visibility{strategy: VisibilityPushdown, scope: &objstore.RowScope{None: true}}
	}
	sc := objstore.RowScope{
		Or: []objstore.RowScope{
			{PropIn: &objstore.PropInScope{Property: "actorId", Values: []string{person}}},
			{PropIn: &objstore.PropInScope{Property: "onBehalfOf", Values: []string{person}}},
		},
	}
	return visibility{strategy: VisibilityPushdown, scope: &sc}
}

// sqlVisibilityFor picks the SQL filtering strategy for ot: virtual [Log] audit rules first, then
// 2-phase relational OpenFGA scope pushdown (unbounded by MaxIDs), then 1-phase ListObjects PK
// pushdown, and finally per_object.
func (s *Service) sqlVisibilityFor(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType) visibility {
	if ot.IsVirtual() && ot.Virtual.Kind == spec.VirtualActionLog {
		return s.virtualLogScope(c)
	}
	if ot.Authz == nil {
		return visibility{strategy: VisibilityNone}
	}
	if s.Visible != nil && s.FGAModel != nil && !ot.IsVirtualTable() { // federated tables take key lists only
		users, ok := callerUsers(ctx, c)
		if !ok {
			none := objstore.RowScope{None: true}
			return visibility{strategy: VisibilityPushdown, scope: &none}
		}
		sr := &authz.ScopeResolver{Model: s.FGAModel, Visible: s.Visible, Direct: s.DirectTuples}
		if pred, resolved, err := sr.Resolve(ctx, ont, ot, "viewer", users); err == nil && resolved {
			return visibility{strategy: VisibilityPushdown, scope: &pred}
		}
	}
	return s.visibilityFor(ctx, c, ot)
}

// visibilityFor picks the 1-phase PK pushdown or per_object strategy (used by OpenSearch and when
// no OpenFGA model is loaded for 2-phase SQL scope compilation).
func (s *Service) visibilityFor(ctx context.Context, c Caller, ot *spec.ObjectType) visibility {
	if ot.IsVirtual() && ot.Virtual.Kind == spec.VirtualActionLog {
		if s.isAuditor(c) {
			return visibility{strategy: VisibilityNone}
		}
		return visibility{strategy: VisibilityPerObject}
	}
	if ot.Authz == nil {
		return visibility{strategy: VisibilityNone}
	}
	if s.Visible == nil {
		return visibility{strategy: VisibilityPerObject}
	}
	users, ok := callerUsers(ctx, c)
	if !ok {
		return visibility{strategy: VisibilityPushdown, set: authz.NewVisible(nil)}
	}
	set, err := s.Visible.For(ctx, users, "viewer", ot.Authz.FGAType)
	switch {
	case err != nil:
		slog.WarnContext(ctx, "list objects failed; checking objects one by one", "type", ot.APIName, "err", err)
		metrics.CountPushdownFallback("error")
		return visibility{strategy: VisibilityPerObject}
	case !set.Complete:
		metrics.CountPushdownFallback(set.Reason)
		return visibility{strategy: VisibilityPerObject}
	}
	return visibility{strategy: VisibilityPushdown, set: set}
}

// restrict narrows a query on objects of typ to what the caller may view, as far as that can be said in SQL. none means
// that the caller may view nothing.
func (v visibility) restrict(typ string, q objstore.SearchQuery) (restricted objstore.SearchQuery, none bool) {
	if v.strategy != VisibilityPushdown {
		return q, false
	}
	if v.scope != nil {
		if v.scope.None {
			return q, true
		}
		q.Scope = v.scope
		if extra, has := q.Vis[typ]; has {
			merged := mergeTypeAccess(objstore.TypeAccess{Scope: v.scope}, extra)
			q.Scope, q.RestrictPKs = merged.Scope, merged.PKs
		}
		return q, false
	}
	q.RestrictPKs = v.ids()
	if extra, has := q.Vis[typ]; has {
		merged := mergeTypeAccess(objstore.TypeAccess{PKs: q.RestrictPKs}, extra)
		q.Scope, q.RestrictPKs = merged.Scope, merged.PKs
	}
	return q, q.RestrictPKs != nil && len(q.RestrictPKs) == 0
}

// ConsistencyHeader asks for read-your-writes after a permission change: the visible-set cache is
// bypassed and OpenFGA is called with HIGHER_CONSISTENCY.
const ConsistencyHeader = "X-Onto-Consistency"

func consistencyMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(strings.TrimSpace(r.Header.Get(ConsistencyHeader)), "HIGHER_CONSISTENCY") {
			r = r.WithContext(authz.WithHigherConsistency(r.Context()))
		}
		next.ServeHTTP(w, r)
	})
}
