package query

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// RestrictedViewSimulateRequest tests how an ObjectType's Restricted View policy evaluates for a
// given actor (either a real IAM persona or a custom hypothetical actor payload).
type RestrictedViewSimulateRequest struct {
	ObjectType      string                     `json:"objectType"`
	Actor           authz.ActorContext         `json:"actor"`
	CustomPolicy    *spec.RestrictedViewPolicy `json:"customPolicy,omitempty"`
	Limit           int                        `json:"limit,omitempty"`
	OntologyVersion *int64                     `json:"ontologyVersion,omitempty"`
}

// RestrictedViewSampleRow is a summary row returned by the ABAC simulator.
type RestrictedViewSampleRow struct {
	PK         string         `json:"pk"`
	Title      string         `json:"title,omitempty"`
	Properties map[string]any `json:"properties"`
}

// RestrictedViewSimulateResult reports the compiled SQL pushdown predicate, bound parameters,
// bypass status, and matched/hidden row counts for admin debugging.
type RestrictedViewSimulateResult struct {
	ObjectType        string                    `json:"objectType"`
	HasPolicy         bool                      `json:"hasPolicy"`
	Combine           string                    `json:"combine,omitempty"`
	Rules             []spec.RestrictedViewRule `json:"rules,omitempty"`
	BypassRoles       []string                  `json:"bypassRoles,omitempty"`
	Bypassed          bool                      `json:"bypassed"`
	MatchedBypassRole string                    `json:"matchedBypassRole,omitempty"`
	CompiledSQL       string                    `json:"compiledSql"`
	SQLArgs           []any                     `json:"sqlArgs"`
	TotalEvaluated    int                       `json:"totalEvaluated"`
	VisibleCount      int                       `json:"visibleCount"`
	HiddenCount       int                       `json:"hiddenCount"`
	SampleVisible     []RestrictedViewSampleRow `json:"sampleVisible"`
	SampleHidden      []RestrictedViewSampleRow `json:"sampleHidden"`
}

func (h *Handler) simulateRestrictedView(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req RestrictedViewSimulateRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Service.SimulateRestrictedView(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

// SimulateRestrictedView compiles ot's Restricted View (or an optional ad-hoc customPolicy) for
// req.Actor and evaluates it against up to 200 live rows in the active tenant.
// Restricted to platform administrators (sys_admin / platform_admin) or callers simulating themselves.
func (s *Service) SimulateRestrictedView(ctx context.Context, c Caller, req RestrictedViewSimulateRequest) (*RestrictedViewSimulateResult, error) {
	ctx = tenant.WithOrg(ctx, c.OrgID)
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	req.ObjectType = strings.TrimSpace(req.ObjectType)
	ot, err := objectType(ont, req.ObjectType)
	if err != nil {
		return nil, err
	}

	simActor := req.Actor
	if strings.TrimSpace(simActor.ID) == "" {
		simActor = c.ActorContext()
	}
	if simActor.OrgID == "" {
		simActor.OrgID = c.OrgID
	}

	isAdmin := auth.IsPlatformAdmin(auth.Principal{ID: c.ID, Groups: c.Groups, Roles: c.Roles})
	if !isAdmin && simActor.ID != c.ID {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
			"simulating Restricted Views for another actor requires platform_admin privileges")
	}

	effectiveOT := ot
	if req.CustomPolicy != nil {
		cp := *ot
		cp.RestrictedView = req.CustomPolicy
		effectiveOT = &cp
	}

	var args []any
	sqlExpr, bypassed, matchedRole, err := authz.CompileRestrictedViewSQL(
		effectiveOT,
		simActor,
		func(propName string) (string, *spec.Property, error) {
			p := effectiveOT.Properties[propName]
			if p == nil {
				return "", nil, apperr.BadRequest("INVALID_RESTRICTED_VIEW", "unknown property %s.%s", effectiveOT.APIName, propName)
			}
			return fmt.Sprintf(`t1."%s"`, objstore.ColumnName(p)), p, nil
		},
		func(val any, cast string) string {
			args = append(args, val)
			return fmt.Sprintf("$%d%s", len(args), cast)
		},
	)
	if err != nil {
		return nil, apperr.BadRequest("INVALID_RESTRICTED_VIEW", "%v", err)
	}
	if args == nil {
		args = []any{}
	}

	out := &RestrictedViewSimulateResult{
		ObjectType:        ot.APIName,
		HasPolicy:         effectiveOT.RestrictedView != nil && len(effectiveOT.RestrictedView.Rules) > 0,
		Bypassed:          bypassed,
		MatchedBypassRole: matchedRole,
		CompiledSQL:       sqlExpr,
		SQLArgs:           args,
		SampleVisible:     []RestrictedViewSampleRow{},
		SampleHidden:      []RestrictedViewSampleRow{},
	}
	if effectiveOT.RestrictedView != nil {
		out.Combine = effectiveOT.RestrictedView.EffectiveCombine()
		out.Rules = effectiveOT.RestrictedView.Rules
		out.BypassRoles = effectiveOT.RestrictedView.BypassRoles
	}

	limit := req.Limit
	if limit <= 0 || limit > 25 {
		limit = 10
	}

	// Load up to 200 live rows of this object type (tenant-scoped; no RestrictedView hook on this admin inspection scan).
	if s.Store != nil && ot.HasMaterializedTable() {
		scanCtx := objstore.WithCallerMarkings(tenant.WithOrg(ctx, c.OrgID), c.Markings)
		objs, _, serr := s.Store.Search(scanCtx, ont, ot.APIName, objstore.SearchQuery{Limit: 200})
		if serr == nil {
			out.TotalEvaluated = len(objs)
			for _, o := range objs {
				allowed, _, _, merr := authz.MatchRestrictedView(effectiveOT, simActor, o.Props)
				if merr != nil {
					continue
				}
				title := ""
				if ot.TitleProperty != "" {
					if tv, ok := o.Props[ot.TitleProperty]; ok && tv != nil {
						title = fmt.Sprint(tv)
					}
				}
				row := RestrictedViewSampleRow{
					PK:         o.Ref.PK,
					Title:      title,
					Properties: o.Props,
				}
				if allowed {
					out.VisibleCount++
					if len(out.SampleVisible) < limit {
						out.SampleVisible = append(out.SampleVisible, row)
					}
				} else {
					out.HiddenCount++
					if isAdmin && len(out.SampleHidden) < limit {
						out.SampleHidden = append(out.SampleHidden, row)
					}
				}
			}
		}
	}
	return out, nil
}
