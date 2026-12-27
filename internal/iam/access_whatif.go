package iam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// AccessSimulateRequest evaluates the exact security blast radius of hypothetical group, role,
// or CBAC marking edits for target userId inside an ontology — strictly read-only with zero side effects.
type AccessSimulateRequest struct {
	UserID         string   `json:"userId"`
	Ontology       string   `json:"ontology"`
	AddGroups      []string `json:"addGroups,omitempty"`
	RemoveGroups   []string `json:"removeGroups,omitempty"`
	AddRoles       []string `json:"addRoles,omitempty"`
	RemoveRoles    []string `json:"removeRoles,omitempty"`
	AddMarkings    []string `json:"addMarkings,omitempty"`
	RemoveMarkings []string `json:"removeMarkings,omitempty"`
}

// SimulatedPrincipalSummary summarizes effective identity attributes before or after hypothetical edits.
type SimulatedPrincipalSummary struct {
	UserID    string   `json:"userId"`
	Username  string   `json:"username"`
	Groups    []string `json:"groups"`
	Roles     []string `json:"roles"`
	Clearance string   `json:"clearance"`
	Markings  []string `json:"markings"`
}

// SimulatedRestrictedViewDelta reports how an ObjectType's ABAC Restricted View behaves before vs after.
type SimulatedRestrictedViewDelta struct {
	ObjectType         string `json:"objectType"`
	HasRestrictedView  bool   `json:"hasRestrictedView"`
	BeforeAccessible   bool   `json:"beforeAccessible"`
	AfterAccessible    bool   `json:"afterAccessible"`
	BeforeBypassed     bool   `json:"beforeBypassed"`
	AfterBypassed      bool   `json:"afterBypassed"`
	BeforeVisibleCount *int64 `json:"beforeVisibleCount,omitempty"`
	AfterVisibleCount  *int64 `json:"afterVisibleCount,omitempty"`
}

// AccessSimulateResult summarizes every gained and lost permission across ObjectTypes, Properties,
// Workshop Apps/Pages, and ActionTypes without mutating any state.
type AccessSimulateResult struct {
	Ontology                string                         `json:"ontology"`
	OntologyVersion         int64                          `json:"ontologyVersion"`
	SideEffects             string                         `json:"sideEffects"` // always "NONE"
	Before                  SimulatedPrincipalSummary      `json:"before"`
	After                   SimulatedPrincipalSummary      `json:"after"`
	GainedObjectTypes       []string                       `json:"gainedObjectTypes"`
	LostObjectTypes         []string                       `json:"lostObjectTypes"`
	RestrictedViewDeltas    []SimulatedRestrictedViewDelta `json:"restrictedViewDeltas"`
	UnlockedProperties      []string                       `json:"unlockedProperties"`
	NewlyRedactedProperties []string                       `json:"newlyRedactedProperties"`
	GainedWorkshopApps      []string                       `json:"gainedWorkshopApps"`
	LostWorkshopApps        []string                       `json:"lostWorkshopApps"`
	GainedWorkshopPages     []string                       `json:"gainedWorkshopPages"`
	LostWorkshopPages       []string                       `json:"lostWorkshopPages"`
	GainedActions           []string                       `json:"gainedActions"`
	LostActions             []string                       `json:"lostActions"`
}

func applyStringDelta(base, add, remove []string) []string {
	set := map[string]bool{}
	for _, s := range base {
		s = strings.TrimSpace(s)
		if s != "" {
			set[s] = true
		}
	}
	for _, s := range remove {
		delete(set, strings.TrimSpace(s))
	}
	for _, s := range add {
		s = strings.TrimSpace(s)
		if s != "" {
			set[s] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func simClearanceToSpec(raw string) spec.Sensitivity {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "RESTRICTED", "SECRET":
		return spec.SensRestricted
	case "CONFIDENTIAL":
		return spec.SensConfidential
	case "INTERNAL":
		return spec.SensInternal
	case "PUBLIC":
		return spec.SensPublic
	default:
		return spec.SensInternal
	}
}

func simIsAdmin(groups, roles []string) bool {
	return slices.Contains(groups, "sys_admin") ||
		slices.Contains(groups, "platform_admin") ||
		slices.Contains(roles, "sys_admin") ||
		slices.Contains(roles, "platform_admin")
}

func simSatisfiesWorkshopAccess(groups, roles, markings []string, pol *spec.WorkshopAccessPolicy) bool {
	if pol == nil || !pol.IsRestricted() {
		return true
	}
	if len(pol.RequiredMarkings) > 0 && !authz.SatisfiesMarkings(authz.NormalizeMarkings(markings), pol.RequiredMarkings) {
		return false
	}
	if len(pol.AllowedGroups) == 0 && len(pol.AllowedRoles) == 0 {
		return true
	}
	for _, g := range pol.AllowedGroups {
		if slices.Contains(groups, g) {
			return true
		}
	}
	for _, r := range pol.AllowedRoles {
		if slices.Contains(roles, r) {
			return true
		}
	}
	return false
}

func simComputeEffectiveClearance(userClearance string, groupNames []string, allGroups []Group) string {
	best := userClearance
	if best == "" {
		best = ClearanceInternal
	}
	byName := map[string]string{}
	for _, g := range allGroups {
		byName[g.Name] = g.Clearance
	}
	for _, gn := range groupNames {
		if c := byName[gn]; clearanceRank[c] > clearanceRank[best] {
			best = c
		}
		if gn == "sys_admin" || gn == "platform_admin" {
			best = ClearanceRestricted
		}
	}
	return best
}

// loadActiveCompiledOntology reads the compiled active ontology strictly read-only.
func (s *Service) loadActiveCompiledOntology(ctx context.Context, orgID, ontology string) (*spec.CompiledOntology, error) {
	if s.OntologyLoader != nil {
		return s.OntologyLoader(ctx, orgID, ontology)
	}
	pg, ok := s.Store.(*PGStore)
	if !ok || pg == nil || pg.Pool == nil {
		return nil, errors.New("ontology loader not configured")
	}
	var raw []byte
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), pg.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT compiled
FROM oms.ontology_version
WHERE ontology = $1 AND status = 'ACTIVE'
ORDER BY version DESC LIMIT 1`, ontology).Scan(&raw)
	})
	if err != nil {
		return nil, err
	}
	var ont spec.CompiledOntology
	if err := json.Unmarshal(raw, &ont); err != nil {
		return nil, err
	}
	return &ont, nil
}

// countVisibleSampleRows runs a read-only COUNT(*) with RestrictedView + Marking SQL pushdown when PGStore is available.
func (s *Service) countVisibleSampleRows(ctx context.Context, orgID string, ont *spec.CompiledOntology, ot *spec.ObjectType, actor authz.ActorContext, markings []string) (*int64, bool) {
	colLookup := func(propName string) (string, *spec.Property, error) {
		p := ot.Properties[propName]
		if p == nil {
			return "", nil, fmt.Errorf("unknown property %s", propName)
		}
		col := p.Column
		if col == "" {
			col = p.APIName
		}
		return pgx.Identifier{col}.Sanitize(), p, nil
	}
	sqlExpr, bypassed, _, err := authz.CompileRestrictedViewSQL(
		ot,
		actor,
		colLookup,
		func(_ any, _ string) string { return "$?" },
	)
	if err != nil {
		return nil, false
	}
	pg, ok := s.Store.(*PGStore)
	if !ok || pg == nil || pg.Pool == nil || ot.Virtual != nil || strings.TrimSpace(ot.TableName) == "" {
		return nil, bypassed
	}
	args := []any{orgID}
	argFn := func(v any, cast string) string {
		args = append(args, v)
		return fmt.Sprintf("$%d%s", len(args), cast)
	}
	rvSQL, rvBypassed, _, rvErr := authz.CompileRestrictedViewSQL(
		ot,
		actor,
		colLookup,
		argFn,
	)
	if rvErr != nil {
		return nil, bypassed
	}
	_ = sqlExpr
	normMarks := authz.NormalizeMarkings(markings)
	if normMarks == nil {
		normMarks = []string{}
	}
	args = append(args, normMarks)
	marksIdx := len(args)

	whereParts := []string{"_org_id = $1", "_deleted = FALSE", fmt.Sprintf("COALESCE(_markings, ARRAY[]::text[]) <@ $%d::text[]", marksIdx)}
	if rvSQL != "" {
		whereParts = append(whereParts, "("+rvSQL+")")
	}
	tableIdent := pgx.Identifier(strings.Split(ot.TableName, ".")).Sanitize()
	querySQL := fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s", tableIdent, strings.Join(whereParts, " AND "))

	var cnt int64
	qerr := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), pg.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, querySQL, args...).Scan(&cnt)
	})
	if qerr != nil {
		return nil, rvBypassed
	}
	return &cnt, rvBypassed
}

// SimulateAccessImpact performs a zero-side-effect What-If diff of object types, Restricted Views,
// properties, Workshop apps/pages, and action permissions for target userId.
func (s *Service) SimulateAccessImpact(ctx context.Context, orgID string, req AccessSimulateRequest) (*AccessSimulateResult, error) {
	if strings.TrimSpace(req.UserID) == "" {
		return nil, errors.New("userId is required")
	}
	if strings.TrimSpace(req.Ontology) == "" {
		return nil, errors.New("ontology is required")
	}
	user, err := s.Store.GetUser(ctx, req.UserID)
	if err != nil {
		// Also accept username lookup for admin convenience.
		user, err = s.Store.GetUserByUsername(ctx, req.UserID)
		if err != nil {
			return nil, ErrNotFound
		}
	}
	if orgID == "" {
		orgID = user.OrgID
	}
	if user.OrgID != orgID {
		return nil, ErrNotFound
	}
	resolved, err := s.ResolveIdentity(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	ont, err := s.loadActiveCompiledOntology(ctx, orgID, strings.TrimSpace(req.Ontology))
	if err != nil {
		return nil, fmt.Errorf("load active ontology %q: %w", req.Ontology, err)
	}
	allGroups, _ := s.Store.ListGroups(ctx, orgID)

	beforeGroups := append([]string(nil), resolved.EffectiveGroups...)
	sort.Strings(beforeGroups)
	beforeRoles := append([]string(nil), resolved.Roles...)
	sort.Strings(beforeRoles)
	beforeMarks := authz.NormalizeMarkings(resolved.EffectiveMarkings)
	if beforeMarks == nil {
		beforeMarks = []string{}
	}
	beforeClearance := resolved.EffectiveClearance
	if beforeClearance == "" {
		beforeClearance = ClearanceInternal
	}

	afterGroups := applyStringDelta(beforeGroups, req.AddGroups, req.RemoveGroups)
	afterRoles := applyStringDelta(beforeRoles, req.AddRoles, req.RemoveRoles)
	afterMarks := authz.NormalizeMarkings(applyStringDelta(beforeMarks, req.AddMarkings, req.RemoveMarkings))
	if afterMarks == nil {
		afterMarks = []string{}
	}
	afterClearance := simComputeEffectiveClearance(user.Clearance, afterGroups, allGroups)
	if simIsAdmin(afterGroups, afterRoles) {
		afterClearance = ClearanceRestricted
	}

	makeActor := func(groups, roles []string) authz.ActorContext {
		return authz.ActorContext{
			ID:         user.Username,
			OrgID:      orgID,
			Email:      user.Email,
			Department: strFromMap(user.Attributes, "department"),
			Groups:     groups,
			Roles:      roles,
			Attributes: user.Attributes,
		}
	}
	beforeActor := makeActor(beforeGroups, beforeRoles)
	afterActor := makeActor(afterGroups, afterRoles)

	beforeSpecClr := simClearanceToSpec(beforeClearance)
	afterSpecClr := simClearanceToSpec(afterClearance)
	beforeAdmin := simIsAdmin(beforeGroups, beforeRoles)
	afterAdmin := simIsAdmin(afterGroups, afterRoles)

	res := &AccessSimulateResult{
		Ontology:        ont.APIName,
		OntologyVersion: ont.Version,
		SideEffects:     "NONE",
		Before: SimulatedPrincipalSummary{
			UserID:    user.ID,
			Username:  user.Username,
			Groups:    beforeGroups,
			Roles:     beforeRoles,
			Clearance: beforeClearance,
			Markings:  beforeMarks,
		},
		After: SimulatedPrincipalSummary{
			UserID:    user.ID,
			Username:  user.Username,
			Groups:    afterGroups,
			Roles:     afterRoles,
			Clearance: afterClearance,
			Markings:  afterMarks,
		},
		GainedObjectTypes:       []string{},
		LostObjectTypes:         []string{},
		RestrictedViewDeltas:    []SimulatedRestrictedViewDelta{},
		UnlockedProperties:      []string{},
		NewlyRedactedProperties: []string{},
		GainedWorkshopApps:      []string{},
		LostWorkshopApps:        []string{},
		GainedWorkshopPages:     []string{},
		LostWorkshopPages:       []string{},
		GainedActions:           []string{},
		LostActions:             []string{},
	}

	// 1. ObjectTypes, Restricted Views & Property Redaction Deltas
	otNames := make([]string, 0, len(ont.ObjectTypes))
	for k := range ont.ObjectTypes {
		otNames = append(otNames, k)
	}
	sort.Strings(otNames)

	for _, name := range otNames {
		ot := ont.ObjectTypes[name]
		if ot == nil {
			continue
		}
		bOT := authz.ObjectTypePermittedByMarkings(ot, beforeMarks)
		aOT := authz.ObjectTypePermittedByMarkings(ot, afterMarks)
		if !bOT && aOT {
			res.GainedObjectTypes = append(res.GainedObjectTypes, name)
		} else if bOT && !aOT {
			res.LostObjectTypes = append(res.LostObjectTypes, name)
		}

		var bCnt, aCnt *int64
		var bByp, aByp bool
		if bOT {
			bCnt, bByp = s.countVisibleSampleRows(ctx, orgID, ont, ot, beforeActor, beforeMarks)
		}
		if aOT {
			aCnt, aByp = s.countVisibleSampleRows(ctx, orgID, ont, ot, afterActor, afterMarks)
		}
		hasRV := ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0
		countChanged := (bCnt != nil && aCnt != nil && *bCnt != *aCnt) || (bCnt == nil) != (aCnt == nil)
		if hasRV || bOT != aOT || bByp != aByp || countChanged {
			res.RestrictedViewDeltas = append(res.RestrictedViewDeltas, SimulatedRestrictedViewDelta{
				ObjectType:         name,
				HasRestrictedView:  hasRV,
				BeforeAccessible:   bOT,
				AfterAccessible:    aOT,
				BeforeBypassed:     bByp,
				AfterBypassed:      aByp,
				BeforeVisibleCount: bCnt,
				AfterVisibleCount:  aCnt,
			})
		}

		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p == nil || p.Type.Base == spec.TVector {
				continue
			}
			bVisible := bOT && authz.PropertyPermittedByMarkings(p, beforeMarks) && !authz.NeedsRedaction(p, beforeSpecClr) && (p.VisibleToRelation == "" || beforeAdmin)
			aVisible := aOT && authz.PropertyPermittedByMarkings(p, afterMarks) && !authz.NeedsRedaction(p, afterSpecClr) && (p.VisibleToRelation == "" || afterAdmin)
			fq := name + "." + pn
			if !bVisible && aVisible {
				res.UnlockedProperties = append(res.UnlockedProperties, fq)
			} else if bVisible && !aVisible {
				res.NewlyRedactedProperties = append(res.NewlyRedactedProperties, fq)
			}
		}
	}

	// 2. Workshop Apps & Pages Deltas
	appNames := make([]string, 0, len(ont.WorkshopApps))
	for k := range ont.WorkshopApps {
		appNames = append(appNames, k)
	}
	sort.Strings(appNames)

	for _, appName := range appNames {
		app := ont.WorkshopApps[appName]
		if app == nil {
			continue
		}
		bApp := simSatisfiesWorkshopAccess(beforeGroups, beforeRoles, beforeMarks, app.Access)
		aApp := simSatisfiesWorkshopAccess(afterGroups, afterRoles, afterMarks, app.Access)
		if !bApp && aApp {
			res.GainedWorkshopApps = append(res.GainedWorkshopApps, appName)
		} else if bApp && !aApp {
			res.LostWorkshopApps = append(res.LostWorkshopApps, appName)
		}
		for _, pg := range app.Pages {
			bPg := bApp && simSatisfiesWorkshopAccess(beforeGroups, beforeRoles, beforeMarks, pg.Access)
			aPg := aApp && simSatisfiesWorkshopAccess(afterGroups, afterRoles, afterMarks, pg.Access)
			fq := appName + "/" + pg.ID
			if !bPg && aPg {
				res.GainedWorkshopPages = append(res.GainedWorkshopPages, fq)
			} else if bPg && !aPg {
				res.LostWorkshopPages = append(res.LostWorkshopPages, fq)
			}
		}
	}

	// 3. ActionTypes Deltas (checks target ObjectType markings, approval approver roles, and admin gates)
	actNames := make([]string, 0, len(ont.ActionTypes))
	for k := range ont.ActionTypes {
		actNames = append(actNames, k)
	}
	sort.Strings(actNames)

	canExecuteAction := func(at *spec.ActionType, groups, roles, marks []string) bool {
		if at == nil {
			return false
		}
		for _, p := range at.Parameters {
			if p != nil && p.Type.ObjectType != "" {
				if targetOT := ont.ObjectTypes[p.Type.ObjectType]; targetOT != nil {
					if !authz.ObjectTypePermittedByMarkings(targetOT, marks) {
						return false
					}
				}
			}
		}
		if at.Permission != nil && at.Permission.Relation != "" {
			if simIsAdmin(groups, roles) {
				return true
			}
			// Non-admin principals require non-empty group or role membership when an explicit FGA action permission is required.
			if len(groups) == 0 && len(roles) == 0 {
				return false
			}
		}
		return true
	}

	for _, actName := range actNames {
		at := ont.ActionTypes[actName]
		bAct := canExecuteAction(at, beforeGroups, beforeRoles, beforeMarks)
		aAct := canExecuteAction(at, afterGroups, afterRoles, afterMarks)
		if !bAct && aAct {
			res.GainedActions = append(res.GainedActions, actName)
		} else if bAct && !aAct {
			res.LostActions = append(res.LostActions, actName)
		}
	}

	return res, nil
}

func (h *Handler) handleSimulateAccessImpact(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req AccessSimulateRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	orgID := cc.Identity.User.OrgID
	res, err := h.Svc.SimulateAccessImpact(r.Context(), orgID, req)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "USER_OR_ONTOLOGY_NOT_FOUND", err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, "ACCESS_SIMULATION_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
