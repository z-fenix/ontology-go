package query

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
)

// Permission-filtering strategies, reported as "visibility" in responses and in metrics.
//
//   - none: the object type has no authz block; nothing is filtered.
//   - pushdown: the caller's visible set came from OpenFGA ListObjects and is applied in SQL
//     (pk = ANY(...)), so pagination, sorting and aggregation are exact and unbounded by MaxScan.
//   - per_object: one Check per candidate row (ListObjects unavailable, or its result too large or
//     possibly truncated); searches read at most MaxScan candidates per page.
const (
	VisibilityNone      = "none"
	VisibilityPushdown  = "pushdown"
	VisibilityPerObject = "per_object"
)

// visibility is the strategy chosen for one read.
type visibility struct {
	strategy string
	// set is the caller's visible set (pushdown only).
	set *authz.Visible
}

// ids returns the visible primary keys (non-nil, so an empty set matches nothing in SQL).
func (v visibility) ids() []string {
	if v.set == nil || v.set.IDs == nil {
		return []string{}
	}
	return v.set.IDs
}

// visibilityFor picks the strategy for reading objects of ot. Agents see the intersection of
// what they and the user they act for may see (Spec §8.2); an agent acting for nobody sees
// nothing protected.
func (s *Service) visibilityFor(ctx context.Context, c Caller, ot *spec.ObjectType) visibility {
	if ot.Authz == nil {
		return visibility{strategy: VisibilityNone}
	}
	if s.Visible == nil {
		return visibility{strategy: VisibilityPerObject}
	}
	users := []string{"user:" + c.ID}
	if c.Kind == "AGENT" {
		if c.OnBehalfOf == "" {
			return visibility{strategy: VisibilityPushdown, set: authz.NewVisible(nil)}
		}
		users = append(users, "user:"+c.OnBehalfOf)
	}
	set, err := s.Visible.For(ctx, users, "viewer", ot.Authz.FGAType)
	switch {
	case err != nil:
		// Per-object checks hit the same backend and fail closed if it is really down.
		slog.WarnContext(ctx, "list objects failed; checking objects one by one", "type", ot.APIName, "err", err)
		metrics.CountPushdownFallback("error")
		return visibility{strategy: VisibilityPerObject}
	case !set.Complete:
		metrics.CountPushdownFallback(set.Reason)
		return visibility{strategy: VisibilityPerObject}
	}
	return visibility{strategy: VisibilityPushdown, set: set}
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
