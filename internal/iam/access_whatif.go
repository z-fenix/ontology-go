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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// AccessSimulateRequest evaluates the exact four-dimensional security blast radius of hypothetical group,
// role, CBAC marking, PBAC purpose, or Cipher license edits for target userId inside an ontology —
// strictly read-only with zero side effects.
type AccessSimulateRequest struct {
	UserID               string   `json:"userId"`
	Ontology             string   `json:"ontology"`
	AddGroups            []string `json:"addGroups,omitempty"`
	RemoveGroups         []string `json:"removeGroups,omitempty"`
	AddRoles             []string `json:"addRoles,omitempty"`
	RemoveRoles          []string `json:"removeRoles,omitempty"`
	AddMarkings          []string `json:"addMarkings,omitempty"`
	RemoveMarkings       []string `json:"removeMarkings,omitempty"`
	AddPurposes          []string `json:"addPurposes,omitempty"`
	RemovePurposes       []string `json:"removePurposes,omitempty"`
	AddCipherLicenses    []string `json:"addCipherLicenses,omitempty"`
	RemoveCipherLicenses []string `json:"removeCipherLicenses,omitempty"`
}

// SimulatedPrincipalSummary summarizes effective identity attributes before or after hypothetical edits.
type SimulatedPrincipalSummary struct {
	UserID         string   `json:"userId"`
	Username       string   `json:"username"`
	Groups         []string `json:"groups"`
	Roles          []string `json:"roles"`
	Clearance      string   `json:"clearance"`
	Markings       []string `json:"markings"`
	Purposes       []string `json:"purposes"`
	CipherLicenses []string `json:"cipherLicenses"`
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

// SimulatedObjectTypeFourDimDelta reports per-ObjectType deltas across all 4 security dimensions:
// 1) Row-level RestrictedView + Markings, 2) Cell-level maskingPolicy & clearance,
// 3) Cipher column encrypt/decrypt licenses, and 4) PBAC compliance purpose binding.
type SimulatedObjectTypeFourDimDelta struct {
	ObjectType                    string   `json:"objectType"`
	HasRestrictedView             bool     `json:"hasRestrictedView"`
	BeforeAccessible              bool     `json:"beforeAccessible"`
	AfterAccessible               bool     `json:"afterAccessible"`
	BeforeBypassed                bool     `json:"beforeBypassed"`
	AfterBypassed                 bool     `json:"afterBypassed"`
	BeforeVisibleCount            *int64   `json:"beforeVisibleCount,omitempty"`
	AfterVisibleCount             *int64   `json:"afterVisibleCount,omitempty"`
	UnlockedMaskingProperties     []string `json:"unlockedMaskingProperties"`
	NewlyMaskedProperties         []string `json:"newlyMaskedProperties"`
	BeforeCipherEncryptProperties []string `json:"beforeCipherEncryptProperties"`
	AfterCipherEncryptProperties  []string `json:"afterCipherEncryptProperties"`
	BeforeCipherDecryptProperties []string `json:"beforeCipherDecryptProperties"`
	AfterCipherDecryptProperties  []string `json:"afterCipherDecryptProperties"`
	RequirePurpose                bool     `json:"requirePurpose"`
	AllowedPurposes               []string `json:"allowedPurposes"`
	BeforePurposeAllowed          bool     `json:"beforePurposeAllowed"`
	AfterPurposeAllowed           bool     `json:"afterPurposeAllowed"`
	UnlockedPurposeProperties     []string `json:"unlockedPurposeProperties"`
	NewlyPurposeMaskedProperties  []string `json:"newlyPurposeMaskedProperties"`
}

// AccessSimulateResult summarizes every gained and lost permission across ObjectTypes, 4D security layers,
// Properties, Workshop Apps/Pages, and ActionTypes without mutating any state.
type AccessSimulateResult struct {
	Ontology                      string                            `json:"ontology"`
	OntologyVersion               int64                             `json:"ontologyVersion"`
	SideEffects                   string                            `json:"sideEffects"` // always "NONE"
	Before                        SimulatedPrincipalSummary         `json:"before"`
	After                         SimulatedPrincipalSummary         `json:"after"`
	GainedObjectTypes             []string                          `json:"gainedObjectTypes"`
	LostObjectTypes               []string                          `json:"lostObjectTypes"`
	GainedPurposeObjectTypes      []string                          `json:"gainedPurposeObjectTypes"`
	LostPurposeObjectTypes        []string                          `json:"lostPurposeObjectTypes"`
	RestrictedViewDeltas          []SimulatedRestrictedViewDelta    `json:"restrictedViewDeltas"`
	ObjectTypeFourDimDeltas       []SimulatedObjectTypeFourDimDelta `json:"objectTypeFourDimDeltas"`
	UnlockedProperties            []string                          `json:"unlockedProperties"`
	NewlyRedactedProperties       []string                          `json:"newlyRedactedProperties"`
	GainedCipherEncryptProperties []string                          `json:"gainedCipherEncryptProperties"`
	LostCipherEncryptProperties   []string                          `json:"lostCipherEncryptProperties"`
	GainedCipherDecryptProperties []string                          `json:"gainedCipherDecryptProperties"`
	LostCipherDecryptProperties   []string                          `json:"lostCipherDecryptProperties"`
	GainedWorkshopApps            []string                          `json:"gainedWorkshopApps"`
	LostWorkshopApps              []string                          `json:"lostWorkshopApps"`
	GainedWorkshopPages           []string                          `json:"gainedWorkshopPages"`
	LostWorkshopPages             []string                          `json:"lostWorkshopPages"`
	GainedActions                 []string                          `json:"gainedActions"`
	LostActions                   []string                          `json:"lostActions"`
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

// expandCipherLicenseTokens converts specs like "pii_channel", "pii_channel:ENCRYPT",
// "pii_channel:DECRYPT", or "pii_channel:ENCRYPT+DECRYPT" into canonical "<channel>:<PERM>" tokens.
func expandCipherLicenseTokens(raw []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(ch, perm string) {
		ch = strings.TrimSpace(ch)
		perm = strings.ToUpper(strings.TrimSpace(perm))
		if ch == "" || (perm != secrets.CipherPermEncrypt && perm != secrets.CipherPermDecrypt) {
			return
		}
		tok := ch + ":" + perm
		if !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
	}
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		ch, permPart, hasColon := strings.Cut(item, ":")
		if !hasColon || strings.TrimSpace(permPart) == "" {
			add(ch, secrets.CipherPermEncrypt)
			add(ch, secrets.CipherPermDecrypt)
			continue
		}
		for _, p := range strings.FieldsFunc(permPart, func(r rune) bool { return r == '+' || r == '|' || r == '/' }) {
			add(ch, p)
		}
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

// simPropertyMaskUnmasked evaluates whether a property's cell-level maskingPolicy is bypassed/unmasked
// for actor based on bypassRoles and static actor-attribute predicates (without requiring a row value).
func simPropertyMaskUnmasked(ot *spec.ObjectType, p *spec.Property, actor authz.ActorContext) bool {
	if p == nil || p.MaskingPolicy == nil || len(p.MaskingPolicy.Rules) == 0 {
		return true
	}
	for _, br := range p.MaskingPolicy.BypassRoles {
		if slices.Contains(actor.Roles, br) || slices.Contains(actor.Groups, br) {
			return true
		}
	}
	// Evaluate with empty row props for pure actor-attribute rules (e.g. actor.department == 'finance').
	unmasked, _, _, err := authz.MatchPropertyMasking(ot, p, actor, map[string]any{})
	return err == nil && unmasked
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

	whereParts := []string{
		"_org_id = $1",
		"_deleted = FALSE",
		authz.DualModeMarkingsSQL("COALESCE(_markings, ARRAY[]::text[])", fmt.Sprintf("$%d::text[]", marksIdx)),
	}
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

func (s *Service) resolveCipherTokensForPrincipal(ctx context.Context, orgID, ontology string, user *User, groupNames, groupIDs []string) []string {
	now := time.Now().UTC()
	lics, err := s.cipherLicenseStore().ListCipherLicenses(ctx, orgID, ontology, "")
	if err != nil {
		return []string{}
	}
	seen := map[string]bool{}
	var out []string
	for _, l := range lics {
		if l.ExpiresAt != nil && !l.ExpiresAt.After(now) {
			continue
		}
		matched := false
		switch strings.ToUpper(l.PrincipalKind) {
		case "USER":
			matched = l.PrincipalID == user.ID || strings.EqualFold(l.PrincipalID, user.Username)
		case "GROUP":
			matched = slices.Contains(groupNames, l.PrincipalID) || slices.Contains(groupIDs, l.PrincipalID)
		}
		if !matched {
			continue
		}
		for _, perm := range l.Permissions {
			tok := l.Channel + ":" + strings.ToUpper(strings.TrimSpace(perm))
			if !seen[tok] {
				seen[tok] = true
				out = append(out, tok)
			}
		}
	}
	sort.Strings(out)
	return out
}

func (s *Service) resolvePurposesForOntology(ctx context.Context, orgID, ontology string, rawPurposes []string) []string {
	all, err := s.purposeStore().ListAccessPurposes(ctx, orgID)
	if err != nil || len(all) == 0 {
		out := authz.NormalizePurposes(rawPurposes)
		sort.Strings(out)
		return out
	}
	byCode := map[string]AccessPurpose{}
	for _, p := range all {
		byCode[p.Code] = p
	}
	out := make([]string, 0, len(rawPurposes))
	for _, code := range authz.NormalizePurposes(rawPurposes) {
		if ap, exists := byCode[code]; exists {
			if !strings.EqualFold(ap.Status, "ACTIVE") {
				continue
			}
			if len(ap.AllowedOntologies) > 0 && !slices.Contains(ap.AllowedOntologies, ontology) {
				continue
			}
		}
		out = append(out, code)
	}
	sort.Strings(out)
	return out
}

// SimulateAccessImpact performs a zero-side-effect four-dimensional What-If diff of object types,
// Restricted Views, cell maskingPolicy, Cipher encrypt/decrypt columns, PBAC purposes, Workshop apps/pages,
// and action permissions for target userId.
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
	groupIDByName := map[string]string{}
	for _, g := range allGroups {
		groupIDByName[g.Name] = g.ID
	}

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
	beforePurposes := s.resolvePurposesForOntology(ctx, orgID, ont.APIName, resolved.EffectivePurposes)
	beforeCipherTokens := s.resolveCipherTokensForPrincipal(ctx, orgID, ont.APIName, user, beforeGroups, resolved.EffectiveGroupIDs)

	afterGroups := applyStringDelta(beforeGroups, req.AddGroups, req.RemoveGroups)
	afterGroupIDs := make([]string, 0, len(afterGroups))
	for _, gn := range afterGroups {
		if gid, ok := groupIDByName[gn]; ok {
			afterGroupIDs = append(afterGroupIDs, gid)
		}
	}
	afterRoles := applyStringDelta(beforeRoles, req.AddRoles, req.RemoveRoles)
	afterMarks := authz.NormalizeMarkings(applyStringDelta(beforeMarks, req.AddMarkings, req.RemoveMarkings))
	if afterMarks == nil {
		afterMarks = []string{}
	}
	afterClearance := simComputeEffectiveClearance(user.Clearance, afterGroups, allGroups)
	if simIsAdmin(afterGroups, afterRoles) {
		afterClearance = ClearanceRestricted
	}

	// Re-evaluate group-inherited purposes + explicit add/remove purpose deltas.
	afterBasePurposes := s.EffectivePurposesForUser(ctx, orgID, user.ID, user.Username, afterGroupIDs, afterGroups)
	afterPurposes := s.resolvePurposesForOntology(ctx, orgID, ont.APIName, applyStringDelta(afterBasePurposes, req.AddPurposes, req.RemovePurposes))

	// Re-evaluate group-inherited Cipher licenses + explicit add/remove Cipher license deltas.
	afterBaseCipher := s.resolveCipherTokensForPrincipal(ctx, orgID, ont.APIName, user, afterGroups, afterGroupIDs)
	afterCipherTokens := applyStringDelta(afterBaseCipher, expandCipherLicenseTokens(req.AddCipherLicenses), expandCipherLicenseTokens(req.RemoveCipherLicenses))

	beforeCipherSet := map[string]bool{}
	for _, tok := range beforeCipherTokens {
		beforeCipherSet[tok] = true
	}
	afterCipherSet := map[string]bool{}
	for _, tok := range afterCipherTokens {
		afterCipherSet[tok] = true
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
			UserID:         user.ID,
			Username:       user.Username,
			Groups:         beforeGroups,
			Roles:          beforeRoles,
			Clearance:      beforeClearance,
			Markings:       beforeMarks,
			Purposes:       beforePurposes,
			CipherLicenses: beforeCipherTokens,
		},
		After: SimulatedPrincipalSummary{
			UserID:         user.ID,
			Username:       user.Username,
			Groups:         afterGroups,
			Roles:          afterRoles,
			Clearance:      afterClearance,
			Markings:       afterMarks,
			Purposes:       afterPurposes,
			CipherLicenses: afterCipherTokens,
		},
		GainedObjectTypes:             []string{},
		LostObjectTypes:               []string{},
		GainedPurposeObjectTypes:      []string{},
		LostPurposeObjectTypes:        []string{},
		RestrictedViewDeltas:          []SimulatedRestrictedViewDelta{},
		ObjectTypeFourDimDeltas:       []SimulatedObjectTypeFourDimDelta{},
		UnlockedProperties:            []string{},
		NewlyRedactedProperties:       []string{},
		GainedCipherEncryptProperties: []string{},
		LostCipherEncryptProperties:   []string{},
		GainedCipherDecryptProperties: []string{},
		LostCipherDecryptProperties:   []string{},
		GainedWorkshopApps:            []string{},
		LostWorkshopApps:              []string{},
		GainedWorkshopPages:           []string{},
		LostWorkshopPages:             []string{},
		GainedActions:                 []string{},
		LostActions:                   []string{},
	}

	// 1. ObjectTypes, Restricted Views, cell maskingPolicy, Cipher Encrypt/Decrypt & PBAC Purpose Deltas (4D)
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
		bMarks := authz.ObjectTypePermittedByMarkings(ot, beforeMarks)
		aMarks := authz.ObjectTypePermittedByMarkings(ot, afterMarks)
		bPurpose, _ := authz.ObjectTypePermittedByPurpose(ot, beforePurposes)
		aPurpose, _ := authz.ObjectTypePermittedByPurpose(ot, afterPurposes)
		bOT := bMarks && bPurpose
		aOT := aMarks && aPurpose
		if !bOT && aOT {
			res.GainedObjectTypes = append(res.GainedObjectTypes, name)
		} else if bOT && !aOT {
			res.LostObjectTypes = append(res.LostObjectTypes, name)
		}
		if ot.RequirePurpose || len(ot.AllowedPurposes) > 0 {
			if !bPurpose && aPurpose {
				res.GainedPurposeObjectTypes = append(res.GainedPurposeObjectTypes, name)
			} else if bPurpose && !aPurpose {
				res.LostPurposeObjectTypes = append(res.LostPurposeObjectTypes, name)
			}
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

		fourDim := SimulatedObjectTypeFourDimDelta{
			ObjectType:                    name,
			HasRestrictedView:             hasRV,
			BeforeAccessible:              bOT,
			AfterAccessible:               aOT,
			BeforeBypassed:                bByp,
			AfterBypassed:                 aByp,
			BeforeVisibleCount:            bCnt,
			AfterVisibleCount:             aCnt,
			UnlockedMaskingProperties:     []string{},
			NewlyMaskedProperties:         []string{},
			BeforeCipherEncryptProperties: []string{},
			AfterCipherEncryptProperties:  []string{},
			BeforeCipherDecryptProperties: []string{},
			AfterCipherDecryptProperties:  []string{},
			RequirePurpose:                ot.RequirePurpose || len(ot.AllowedPurposes) > 0,
			AllowedPurposes:               slices.Clone(ot.AllowedPurposes),
			BeforePurposeAllowed:          bPurpose,
			AfterPurposeAllowed:           aPurpose,
			UnlockedPurposeProperties:     []string{},
			NewlyPurposeMaskedProperties:  []string{},
		}
		if fourDim.AllowedPurposes == nil {
			fourDim.AllowedPurposes = []string{}
		}

		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p == nil || p.Type.Base == spec.TVector {
				continue
			}
			bMaskOK := simPropertyMaskUnmasked(ot, p, beforeActor)
			aMaskOK := simPropertyMaskUnmasked(ot, p, afterActor)
			bPropPurpose := authz.PropertyPermittedByPurpose(p, beforePurposes)
			aPropPurpose := authz.PropertyPermittedByPurpose(p, afterPurposes)

			bVisible := bOT && authz.PropertyPermittedByMarkings(p, beforeMarks) && !authz.NeedsRedaction(p, beforeSpecClr) && (p.VisibleToRelation == "" || beforeAdmin) && bMaskOK && bPropPurpose
			aVisible := aOT && authz.PropertyPermittedByMarkings(p, afterMarks) && !authz.NeedsRedaction(p, afterSpecClr) && (p.VisibleToRelation == "" || afterAdmin) && aMaskOK && aPropPurpose
			fq := name + "." + pn
			if !bVisible && aVisible {
				res.UnlockedProperties = append(res.UnlockedProperties, fq)
			} else if bVisible && !aVisible {
				res.NewlyRedactedProperties = append(res.NewlyRedactedProperties, fq)
			}

			if p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0 {
				if !bMaskOK && aMaskOK {
					fourDim.UnlockedMaskingProperties = append(fourDim.UnlockedMaskingProperties, pn)
				} else if bMaskOK && !aMaskOK {
					fourDim.NewlyMaskedProperties = append(fourDim.NewlyMaskedProperties, pn)
				}
			}

			if p.RequirePurpose || len(p.AllowedPurposes) > 0 {
				if !bPropPurpose && aPropPurpose {
					fourDim.UnlockedPurposeProperties = append(fourDim.UnlockedPurposeProperties, pn)
				} else if bPropPurpose && !aPropPurpose {
					fourDim.NewlyPurposeMaskedProperties = append(fourDim.NewlyPurposeMaskedProperties, pn)
				}
			}

			if p.Cipher != nil {
				encTok := p.Cipher.Channel + ":" + secrets.CipherPermEncrypt
				decTok := p.Cipher.Channel + ":" + secrets.CipherPermDecrypt
				bEnc := bOT && beforeCipherSet[encTok]
				aEnc := aOT && afterCipherSet[encTok]
				bDec := bOT && beforeCipherSet[decTok]
				aDec := aOT && afterCipherSet[decTok]
				if bEnc {
					fourDim.BeforeCipherEncryptProperties = append(fourDim.BeforeCipherEncryptProperties, pn)
				}
				if aEnc {
					fourDim.AfterCipherEncryptProperties = append(fourDim.AfterCipherEncryptProperties, pn)
				}
				if bDec {
					fourDim.BeforeCipherDecryptProperties = append(fourDim.BeforeCipherDecryptProperties, pn)
				}
				if aDec {
					fourDim.AfterCipherDecryptProperties = append(fourDim.AfterCipherDecryptProperties, pn)
				}
				if !bEnc && aEnc {
					res.GainedCipherEncryptProperties = append(res.GainedCipherEncryptProperties, fq)
				} else if bEnc && !aEnc {
					res.LostCipherEncryptProperties = append(res.LostCipherEncryptProperties, fq)
				}
				if !bDec && aDec {
					res.GainedCipherDecryptProperties = append(res.GainedCipherDecryptProperties, fq)
				} else if bDec && !aDec {
					res.LostCipherDecryptProperties = append(res.LostCipherDecryptProperties, fq)
				}
			}
		}

		res.ObjectTypeFourDimDeltas = append(res.ObjectTypeFourDimDeltas, fourDim)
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

	// 3. ActionTypes Deltas (checks target ObjectType markings, PBAC purpose, Cipher ENCRYPT, and FGA action permission)
	actNames := make([]string, 0, len(ont.ActionTypes))
	for k := range ont.ActionTypes {
		actNames = append(actNames, k)
	}
	sort.Strings(actNames)

	canExecuteAction := func(at *spec.ActionType, groups, roles, marks, purposes []string, cipherSet map[string]bool) bool {
		if at == nil {
			return false
		}
		for _, p := range at.Parameters {
			if p != nil && p.Type.ObjectType != "" {
				if targetOT := ont.ObjectTypes[p.Type.ObjectType]; targetOT != nil {
					if !authz.ObjectTypePermittedByMarkings(targetOT, marks) {
						return false
					}
					if ok, _ := authz.ObjectTypePermittedByPurpose(targetOT, purposes); !ok {
						return false
					}
				}
			}
		}
		for _, r := range at.Rules {
			if targetOT := ont.ObjectTypes[r.ObjectType]; targetOT != nil {
				if !authz.ObjectTypePermittedByMarkings(targetOT, marks) {
					return false
				}
				if ok, _ := authz.ObjectTypePermittedByPurpose(targetOT, purposes); !ok {
					return false
				}
				for propName := range r.Set {
					if prop := targetOT.Properties[propName]; prop != nil && prop.Cipher != nil {
						if !cipherSet[prop.Cipher.Channel+":"+secrets.CipherPermEncrypt] {
							return false
						}
					}
				}
			}
		}
		if at.Permission != nil && at.Permission.Relation != "" {
			if simIsAdmin(groups, roles) {
				return true
			}
			if len(groups) == 0 && len(roles) == 0 {
				return false
			}
		}
		return true
	}

	for _, actName := range actNames {
		at := ont.ActionTypes[actName]
		bAct := canExecuteAction(at, beforeGroups, beforeRoles, beforeMarks, beforePurposes, beforeCipherSet)
		aAct := canExecuteAction(at, afterGroups, afterRoles, afterMarks, afterPurposes, afterCipherSet)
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
