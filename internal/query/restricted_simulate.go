package query

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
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
// req.Actor and evaluates it against up to 200 live rows in the active tenant. Platform administrators
// (sys_admin / platform_admin) may try any actor and policy. Everyone else sees how the published policy treats
// themselves, on rows they can read anyway. Rows are redacted for the caller in both cases.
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

	isAdmin := auth.IsPlatformAdmin(auth.Principal{ID: c.ID, Groups: c.Groups, Roles: c.Roles})
	self := c.ActorContext()
	simActor := req.Actor
	if strings.TrimSpace(simActor.ID) == "" || reflect.DeepEqual(simActor, authz.ActorContext{ID: self.ID}) {
		simActor = self
	}
	if simActor.OrgID == "" {
		simActor.OrgID = c.OrgID
	}
	if !isAdmin && (req.CustomPolicy != nil || !reflect.DeepEqual(simActor, self)) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
			"simulating another actor, other attributes or a custom Restricted View policy requires platform_admin privileges")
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

	// Load up to 200 live rows of this object type (tenant-scoped; the policy under test is applied below).
	if s.Store != nil && ot.HasMaterializedTable() {
		scanCtx := objstore.WithCallerMarkings(tenant.WithOrg(ctx, c.OrgID), c.Markings)
		objs, _, serr := s.Store.Search(scanCtx, ont, ot.APIName, objstore.SearchQuery{Limit: 200})
		if serr != nil {
			return nil, queryErr(serr)
		}
		var visible, hidden []*objstore.Object
		for _, o := range objs {
			if !isAdmin {
				if ok, err := s.visibleObject(ctx, c, ot, o); err != nil {
					return nil, err
				} else if !ok {
					continue
				}
			}
			allowed, _, _, merr := authz.MatchRestrictedView(effectiveOT, simActor, o.Props)
			if merr != nil {
				return nil, apperr.BadRequest("INVALID_RESTRICTED_VIEW", "%v", merr)
			}
			if allowed {
				visible = append(visible, o)
			} else {
				hidden = append(hidden, o)
			}
		}
		out.VisibleCount, out.HiddenCount = len(visible), len(hidden)
		out.TotalEvaluated = len(visible) + len(hidden)
		if out.SampleVisible, err = s.sampleRows(ctx, c, ont, visible, limit); err != nil {
			return nil, err
		}
		if out.SampleHidden, err = s.sampleRows(ctx, c, ont, hidden, limit); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// sampleRows renders the first limit objects as c may read them.
func (s *Service) sampleRows(ctx context.Context, c Caller, ont *spec.CompiledOntology, objs []*objstore.Object, limit int) ([]RestrictedViewSampleRow, error) {
	views, err := s.views(ctx, c, ont, objs[:min(limit, len(objs))])
	if err != nil {
		return nil, err
	}
	rows := make([]RestrictedViewSampleRow, 0, len(views))
	for _, v := range views {
		row := RestrictedViewSampleRow{PK: v.PK, Properties: v.Properties}
		if ot := ont.ObjectTypes[v.Type]; ot.TitleProperty != "" && v.Properties[ot.TitleProperty] != nil {
			row.Title = fmt.Sprint(v.Properties[ot.TitleProperty])
		}
		rows = append(rows, row)
	}
	return rows, nil
}
