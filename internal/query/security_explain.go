package query

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	ExplainModeAdmin = "ADMIN_TRACE"
	ExplainModeSelf  = "SELF_DIAGNOSIS"

	LayerStatusAllow         = "ALLOW"
	LayerStatusDeny          = "DENY"
	LayerStatusPartial       = "PARTIAL"
	LayerStatusNotApplicable = "NOT_APPLICABLE"
)

// SecurityExplainRequest diagnoses nine-layer object, property, purpose, and action access for one object.
type SecurityExplainRequest struct {
	UserID          string `json:"userId,omitempty"`
	ObjectType      string `json:"objectType"`
	PK              string `json:"pk"`
	ActionType      string `json:"actionType,omitempty"`
	Purpose         string `json:"purpose,omitempty"`
	OntologyVersion *int64 `json:"ontologyVersion,omitempty"`
}

// SecurityExplainLayer captures the verdict, evidence, and remediation for one security layer.
type SecurityExplainLayer struct {
	Layer       string         `json:"layer"`
	Name        string         `json:"name"`
	Status      string         `json:"status"` // ALLOW | DENY | PARTIAL | NOT_APPLICABLE
	Summary     string         `json:"summary"`
	Remediation string         `json:"remediation,omitempty"`
	Details     map[string]any `json:"details,omitempty"`
}

// SecurityExplainProperty captures property-level readability, redaction, cell masking, and Cipher license status.
type SecurityExplainProperty struct {
	Property          string   `json:"property"`
	Status            string   `json:"status"` // READABLE | MASKED_ABAC | MASKED_CIPHER | REDACTED_SENSITIVITY | REDACTED_MARKINGS
	Sensitivity       string   `json:"sensitivity,omitempty"`
	RequiredMarkings  []string `json:"requiredMarkings,omitempty"`
	MissingMarkings   []string `json:"missingMarkings,omitempty"`
	VisibleToRelation string   `json:"visibleToRelation,omitempty"`
	UnlockedByRel     bool     `json:"unlockedByRelation,omitempty"`
	MaskMode          string   `json:"maskMode,omitempty"`
	MaskedByPolicy    bool     `json:"maskedByPolicy,omitempty"`
	MaskBypassedBy    string   `json:"maskBypassedBy,omitempty"`
	CipherChannel     string   `json:"cipherChannel,omitempty"`
	CanEncrypt        bool     `json:"canEncrypt,omitempty"`
	CanDecrypt        bool     `json:"canDecrypt,omitempty"`
	Reason            string   `json:"reason,omitempty"`
	Remediation       string   `json:"remediation,omitempty"`
}

// SecurityExplainAction captures Kinetic action eligibility across FGA permission, WritePolicy,
// StateMachine transitions, and Cipher ENCRYPT licenses.
type SecurityExplainAction struct {
	ActionType       string   `json:"actionType"`
	Allowed          bool     `json:"allowed"`
	PermissionOK     bool     `json:"permissionOk"`
	WritePolicyOK    bool     `json:"writePolicyOk"`
	StateMachineOK   bool     `json:"stateMachineOk"`
	CipherEncryptOK  bool     `json:"cipherEncryptOk"`
	RequiredRelation string   `json:"requiredRelation,omitempty"`
	CurrentState     string   `json:"currentState,omitempty"`
	AllowedTargets   []string `json:"allowedTargets,omitempty"`
	Reasons          []string `json:"reasons,omitempty"`
	Remediation      string   `json:"remediation,omitempty"`
}

// SecurityExplainResult is the zero-side-channel, read-only 7-layer access explanation.
type SecurityExplainResult struct {
	Mode                      string                    `json:"mode"`
	Ontology                  string                    `json:"ontology"`
	OntologyVersion           int64                     `json:"ontologyVersion"`
	OrgID                     string                    `json:"orgId"`
	SubjectUserID             string                    `json:"subjectUserId"`
	SubjectGroups             []string                  `json:"subjectGroups,omitempty"`
	SubjectRoles              []string                  `json:"subjectRoles,omitempty"`
	SubjectClearance          string                    `json:"subjectClearance,omitempty"`
	SubjectMarkings           []string                  `json:"subjectMarkings,omitempty"`
	SubjectDeclassifyMarkings []string                  `json:"subjectDeclassifyMarkings,omitempty"`
	SubjectPurposes           []string                  `json:"subjectPurposes,omitempty"`
	ActivePurpose             string                    `json:"activePurpose,omitempty"`
	ObjectType                string                    `json:"objectType"`
	PK                        string                    `json:"pk"`
	ObjectExists              bool                      `json:"objectExists"`
	Visible                   bool                      `json:"visible"`
	Layers                    []SecurityExplainLayer    `json:"layers"`
	Properties                []SecurityExplainProperty `json:"properties"`
	Actions                   []SecurityExplainAction   `json:"actions"`
}

func isSecurityExplainAdmin(c Caller) bool {
	if auth.IsPlatformAdmin(auth.Principal{ID: c.ID, Groups: c.Groups, Roles: c.Roles}) {
		return true
	}
	for _, r := range c.Roles {
		if r == "role-org-admin" || r == "org_admin" || r == "security_admin" {
			return true
		}
	}
	for _, g := range c.Groups {
		if g == "org_admin" || g == "security_admin" {
			return true
		}
	}
	return false
}

func (s *Service) resolveExplainSubject(ctx context.Context, c Caller, requestedUserID string, isAdmin bool) (Caller, error) {
	reqUID := strings.TrimSpace(requestedUserID)
	selfID, _ := c.person()
	if selfID == "" {
		selfID = c.ID
	}
	if reqUID == "" || reqUID == selfID || reqUID == c.ID {
		return c, nil
	}
	if !isAdmin {
		return Caller{}, apperr.New(http.StatusForbidden, "SECURITY_EXPLAIN_FORBIDDEN",
			"only platform or organization security administrators may inspect access for another user")
	}
	if s.RecipientAuth == nil {
		return Caller{}, apperr.New(http.StatusNotFound, "USER_NOT_FOUND", "user %q not found in organization %q", reqUID, c.OrgID)
	}
	profiles, err := s.RecipientAuth.ResolveActiveRecipients(ctx, []string{reqUID}, nil)
	if err != nil {
		return Caller{}, apperr.New(http.StatusServiceUnavailable, "IAM_UNAVAILABLE", "failed to resolve target user profile").Wrap(err)
	}
	if len(profiles) == 0 {
		return Caller{}, apperr.New(http.StatusNotFound, "USER_NOT_FOUND", "user %q not found in organization %q", reqUID, c.OrgID)
	}
	p := profiles[0]
	return Caller{
		ID:                 p.UserID,
		OrgID:              c.OrgID,
		Kind:               "USER",
		Email:              p.Email,
		Department:         p.Department,
		Groups:             append([]string(nil), p.Groups...),
		Roles:              append([]string(nil), p.Roles...),
		Clearance:          p.Clearance,
		Markings:           append([]string(nil), p.Markings...),
		DeclassifyMarkings: append([]string(nil), p.DeclassifyMarkings...),
		AuthorizedPurposes: append([]string(nil), p.Purposes...),
		Attributes:         p.Attributes,
	}, nil
}

// ExplainObjectSecurity performs a zero-mutation, zero-side-channel seven-layer security evaluation
// across Org, Compass, OpenFGA, RestrictedView, CBAC Markings, Sensitivity/Cipher, and Kinetic Actions.
func (s *Service) ExplainObjectSecurity(ctx context.Context, c Caller, req SecurityExplainRequest) (*SecurityExplainResult, error) {
	req.ObjectType = strings.TrimSpace(req.ObjectType)
	req.PK = strings.TrimSpace(req.PK)
	req.ActionType = strings.TrimSpace(req.ActionType)
	if req.ObjectType == "" || req.PK == "" {
		return nil, apperr.BadRequest("INVALID_REQUEST", "objectType and pk are required")
	}

	orgID := c.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = s.withBranchMain(tenant.WithOrg(ctx, orgID))

	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	ot, err := objectType(ont, req.ObjectType)
	if err != nil {
		return nil, err
	}
	if req.ActionType != "" {
		if _, exists := ont.ActionTypes[req.ActionType]; !exists {
			return nil, apperr.NotFound("action type %q not found", req.ActionType)
		}
	}

	isAdmin := isSecurityExplainAdmin(c)
	subject, err := s.resolveExplainSubject(ctx, c, req.UserID, isAdmin)
	if err != nil {
		return nil, err
	}
	if reqPurpose := strings.TrimSpace(req.Purpose); reqPurpose != "" {
		subject.RequestedPurpose = reqPurpose
		if req.UserID == "" || req.UserID == c.ID {
			// Self-diagnosis only trusts verified caller purposes; filter to requested.
			if slices.Contains(c.AuthorizedPurposesForOntology(ont.APIName), reqPurpose) {
				subject.AuthorizedPurposes = []string{reqPurpose}
				subject.Purpose = reqPurpose
			} else {
				subject.AuthorizedPurposes = nil
				subject.Purpose = ""
			}
		} else {
			// Admin explaining another user with an explicit simulated purpose checks against that user's granted purposes.
			if slices.Contains(subject.AuthorizedPurposes, reqPurpose) {
				subject.AuthorizedPurposes = []string{reqPurpose}
				subject.Purpose = reqPurpose
			} else {
				subject.AuthorizedPurposes = nil
				subject.Purpose = ""
			}
		}
	}
	subjectPurposes := subject.AuthorizedPurposesForOntology(ont.APIName)
	activePurpose := subject.Purpose
	if activePurpose == "" && len(subjectPurposes) > 0 {
		activePurpose = subjectPurposes[0]
	}
	subjectPerson, hasPerson := subject.person()
	if subjectPerson == "" {
		subjectPerson = subject.ID
	}

	ref := objstore.ObjectRef{Type: ot.APIName, PK: req.PK}

	// Load raw object in orgID without applying caller's RestrictedView/Markings SQL filter so
	// admin trace can explain exact blocking rules; for non-admins, fail closed with 404 before leaking anything.
	rawCtx := tenant.WithOrg(context.Background(), orgID)
	if sc := objstore.ScenarioOverlayFromContext(ctx); sc != nil {
		rawCtx = objstore.WithScenarioOverlay(rawCtx, sc)
	}
	if mainOnt := objstore.MainCompiledFromContext(ctx); mainOnt != nil {
		rawCtx = objstore.WithMainCompiled(rawCtx, mainOnt)
	}
	if br := tenant.BranchFrom(ctx); br != "" {
		rawCtx = tenant.WithBranch(rawCtx, br)
	}
	found, err := s.getObjects(rawCtx, ont, ot, []string{req.PK}, nil)
	if err != nil {
		return nil, queryErr(err)
	}
	obj := found[ref]

	// Non-admin zero-side-channel gate: if object is missing OR invisible to caller for ANY reason,
	// return identical 404 OBJECT_NOT_FOUND so existence and hidden attributes can never be probed.
	if !isAdmin {
		if obj == nil {
			return nil, notFound(ref)
		}
		if s.Compass != nil {
			dec, cerr := s.Compass.Evaluate(ctx, s.compassSubject(c), compassguard.KindOntology, ont.APIName, ont.APIName, "")
			if cerr != nil {
				return nil, apperr.New(http.StatusServiceUnavailable, "COMPASS_UNAVAILABLE", "compass policy check failed").Wrap(cerr)
			}
			if !dec.Allowed {
				return nil, notFound(ref)
			}
		}
		vis, verr := s.visibleObject(ctx, c, ot, obj)
		if verr != nil {
			return nil, verr
		}
		if !vis {
			return nil, notFound(ref)
		}
	}

	mode := ExplainModeSelf
	if isAdmin {
		mode = ExplainModeAdmin
	}
	subjectLevel := s.Clearances.LevelFor(subject.Groups, subject.Clearance)
	res := &SecurityExplainResult{
		Mode:                      mode,
		Ontology:                  ont.APIName,
		OntologyVersion:           ont.Version,
		OrgID:                     orgID,
		SubjectUserID:             subjectPerson,
		SubjectGroups:             append([]string(nil), subject.Groups...),
		SubjectRoles:              append([]string(nil), subject.Roles...),
		SubjectClearance:          string(subjectLevel),
		SubjectMarkings:           append([]string(nil), subject.Markings...),
		SubjectDeclassifyMarkings: append([]string(nil), subject.DeclassifyMarkings...),
		SubjectPurposes:           subjectPurposes,
		ActivePurpose:             activePurpose,
		ObjectType:                ot.APIName,
		PK:                        req.PK,
		ObjectExists:              obj != nil,
		Layers:                    make([]SecurityExplainLayer, 0, 9),
		Properties:                []SecurityExplainProperty{},
		Actions:                   []SecurityExplainAction{},
	}

	// ---- Layer 1: Organization / Tenant Boundary ----
	l1Pass := obj != nil && (obj.OrgID == "" || obj.OrgID == orgID)
	if l1Pass {
		res.Layers = append(res.Layers, SecurityExplainLayer{
			Layer:   "L1_TENANT_ORG",
			Name:    "Tenant Organization Isolation",
			Status:  LayerStatusAllow,
			Summary: fmt.Sprintf("Object %s exists within active organization %q", ref, orgID),
			Details: map[string]any{"orgId": orgID, "objectExists": true},
		})
	} else {
		res.Layers = append(res.Layers, SecurityExplainLayer{
			Layer:       "L1_TENANT_ORG",
			Name:        "Tenant Organization Isolation",
			Status:      LayerStatusDeny,
			Summary:     fmt.Sprintf("Object %s does not exist in organization %q (or was soft-deleted)", ref, orgID),
			Remediation: fmt.Sprintf("Verify the primary key %q and target organization %q", req.PK, orgID),
			Details:     map[string]any{"orgId": orgID, "objectExists": false},
		})
	}

	// ---- Layer 2: Compass Project Space & Trash Isolation ----
	l2Pass := true
	if s.Compass == nil {
		res.Layers = append(res.Layers, SecurityExplainLayer{
			Layer:   "L2_COMPASS_SPACE",
			Name:    "Compass Space & Markings",
			Status:  LayerStatusNotApplicable,
			Summary: "Compass folder guard is not mounted for this ontology",
		})
	} else {
		dec, cerr := s.Compass.Evaluate(ctx, compassguard.Subject{
			ID:       subjectPerson,
			Groups:   subject.Groups,
			Markings: subject.Markings,
			IsAdmin:  isSecurityExplainAdmin(subject),
		}, compassguard.KindOntology, ont.APIName, ont.APIName, "")
		if cerr != nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "COMPASS_UNAVAILABLE", "compass policy check failed").Wrap(cerr)
		}
		l2Pass = dec.Allowed
		switch {
		case !dec.Mounted:
			res.Layers = append(res.Layers, SecurityExplainLayer{
				Layer:   "L2_COMPASS_SPACE",
				Name:    "Compass Space & Markings",
				Status:  LayerStatusNotApplicable,
				Summary: fmt.Sprintf("Ontology %q is not mounted into a restricted Compass folder", ont.APIName),
				Details: map[string]any{"mounted": false},
			})
		case dec.Allowed:
			res.Layers = append(res.Layers, SecurityExplainLayer{
				Layer:   "L2_COMPASS_SPACE",
				Name:    "Compass Space & Markings",
				Status:  LayerStatusAllow,
				Summary: fmt.Sprintf("Compass folder policy allows access (role=%s)", cmpOr(dec.GrantedRole, "MEMBER")),
				Details: map[string]any{
					"mounted":           true,
					"allTrashed":        dec.AllTrashed,
					"grantedRole":       dec.GrantedRole,
					"effectiveMarkings": dec.EffectiveMarkings,
				},
			})
		default:
			missingCompass := authz.MissingMarkings(subject.Markings, dec.EffectiveMarkings)
			remed := "Restore the Compass folder from Trash or mount the resource into an active folder"
			if len(missingCompass) > 0 {
				remed = fmt.Sprintf("Grant CBAC markings %v to %q or adjust the Compass folder markings", missingCompass, subjectPerson)
			}
			res.Layers = append(res.Layers, SecurityExplainLayer{
				Layer:       "L2_COMPASS_SPACE",
				Name:        "Compass Space & Markings",
				Status:      LayerStatusDeny,
				Summary:     cmpOr(dec.DenialMessage, "Denied by Compass folder policy"),
				Remediation: remed,
				Details: map[string]any{
					"mounted":           true,
					"allTrashed":        dec.AllTrashed,
					"denialCode":        dec.DenialCode,
					"effectiveMarkings": dec.EffectiveMarkings,
					"missingMarkings":   missingCompass,
				},
			})
		}
	}

	// ---- Layer 3: OpenFGA ReBAC Relation ----
	l3Pass := true
	if ot.Authz == nil {
		res.Layers = append(res.Layers, SecurityExplainLayer{
			Layer:   "L3_OPENFGA_RELATION",
			Name:    "OpenFGA ReBAC Relation",
			Status:  LayerStatusNotApplicable,
			Summary: fmt.Sprintf("ObjectType %q declares no OpenFGA authz binding", ot.APIName),
		})
	} else if isScenarioCreated(ctx, ot.APIName, req.PK) {
		res.Layers = append(res.Layers, SecurityExplainLayer{
			Layer:   "L3_OPENFGA_RELATION",
			Name:    "OpenFGA ReBAC Relation",
			Status:  LayerStatusAllow,
			Summary: "Object was created inside the caller's active CoW Scenario sandbox",
			Details: map[string]any{"scenarioCreated": true, "fgaType": ot.Authz.FGAType},
		})
	} else {
		fgaObj := authz.ObjectName(ctx, ot.Authz.FGAType, req.PK)
		allowed := false
		if hasPerson {
			var aerr error
			allowed, aerr = s.Authz.Check(ctx, authz.UserName(ctx, subjectPerson), "viewer", fgaObj)
			if aerr != nil {
				return nil, apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "OpenFGA viewer check failed").Wrap(aerr)
			}
		}
		l3Pass = allowed
		if allowed {
			res.Layers = append(res.Layers, SecurityExplainLayer{
				Layer:   "L3_OPENFGA_RELATION",
				Name:    "OpenFGA ReBAC Relation",
				Status:  LayerStatusAllow,
				Summary: fmt.Sprintf("OpenFGA grants %s viewer on %s", authz.UserName(ctx, subjectPerson), fgaObj),
				Details: map[string]any{
					"fgaType":        ot.Authz.FGAType,
					"fgaObject":      fgaObj,
					"relation":       "viewer",
					"twoPhaseScoped": s.FGAModel != nil,
				},
			})
		} else {
			res.Layers = append(res.Layers, SecurityExplainLayer{
				Layer:       "L3_OPENFGA_RELATION",
				Name:        "OpenFGA ReBAC Relation",
				Status:      LayerStatusDeny,
				Summary:     fmt.Sprintf("OpenFGA denies %s viewer on %s", authz.UserName(ctx, subjectPerson), fgaObj),
				Remediation: fmt.Sprintf("Add OpenFGA tuple (%s, viewer, %s) or grant access through a parent scope", authz.UserName(ctx, subjectPerson), fgaObj),
				Details: map[string]any{
					"fgaType":   ot.Authz.FGAType,
					"fgaObject": fgaObj,
					"relation":  "viewer",
				},
			})
		}
	}

	// ---- Layer 4: RestrictedView ABAC Row Rules ----
	l4Pass := true
	if ot.RestrictedView == nil || len(ot.RestrictedView.Rules) == 0 {
		res.Layers = append(res.Layers, SecurityExplainLayer{
			Layer:   "L4_RESTRICTED_VIEW",
			Name:    "RestrictedView ABAC Policy",
			Status:  LayerStatusNotApplicable,
			Summary: fmt.Sprintf("ObjectType %q has no RestrictedView rules", ot.APIName),
		})
	} else if obj == nil {
		l4Pass = false
		res.Layers = append(res.Layers, SecurityExplainLayer{
			Layer:   "L4_RESTRICTED_VIEW",
			Name:    "RestrictedView ABAC Policy",
			Status:  LayerStatusDeny,
			Summary: "Cannot evaluate RestrictedView rules because object does not exist",
		})
	} else {
		actorCtx := subject.ActorContext()
		rvAllowed, bypassed, matchedRole, rerr := authz.MatchRestrictedView(ot, actorCtx, obj.Props)
		if rerr != nil {
			return nil, apperr.New(http.StatusInternalServerError, "RESTRICTED_VIEW_ERROR", "restrictedView evaluation failed").Wrap(rerr)
		}
		l4Pass = rvAllowed
		ruleTraces := make([]map[string]any, 0, len(ot.RestrictedView.Rules))
		for idx, rule := range ot.RestrictedView.Rules {
			m, err := authz.EvalRestrictedViewRule(ot, rule, actorCtx, obj.Props)
			entry := map[string]any{"index": idx, "matched": m && err == nil}
			if isAdmin {
				entry["expr"] = rule.Expr
			}
			ruleTraces = append(ruleTraces, entry)
		}
		details := map[string]any{
			"combine":           ot.RestrictedView.EffectiveCombine(),
			"bypassed":          bypassed,
			"matchedBypassRole": matchedRole,
			"rules":             ruleTraces,
		}
		if rvAllowed {
			summary := fmt.Sprintf("RestrictedView (%s) passed", ot.RestrictedView.EffectiveCombine())
			if bypassed {
				summary = fmt.Sprintf("RestrictedView bypassed via role %q", matchedRole)
			}
			res.Layers = append(res.Layers, SecurityExplainLayer{
				Layer:   "L4_RESTRICTED_VIEW",
				Name:    "RestrictedView ABAC Policy",
				Status:  LayerStatusAllow,
				Summary: summary,
				Details: details,
			})
		} else {
			res.Layers = append(res.Layers, SecurityExplainLayer{
				Layer:       "L4_RESTRICTED_VIEW",
				Name:        "RestrictedView ABAC Policy",
				Status:      LayerStatusDeny,
				Summary:     fmt.Sprintf("RestrictedView (%s) filtered out %s for user %q", ot.RestrictedView.EffectiveCombine(), ref, subjectPerson),
				Remediation: fmt.Sprintf("Align user %q attributes/groups with %s RestrictedView rules or assign a bypass role (%v)", subjectPerson, ot.APIName, ot.RestrictedView.BypassRoles),
				Details:     details,
			})
		}
	}

	// ---- Layer 5: CBAC Markings (Dual-Mode: Mandatory AND × ORGANIZATION OR) ----
	var objMarkings []string
	if obj != nil {
		objMarkings = obj.Markings
	}
	effectiveObjMarkings := authz.ObjectEffectiveMarkings(ot, objMarkings)
	reqMandatory, reqOrgs := authz.SplitDualModeMarkings(effectiveObjMarkings)
	missingObjMarkings := authz.MissingMarkings(subject.Markings, effectiveObjMarkings)
	missingMandatory, missingOrgs := authz.SplitDualModeMarkings(missingObjMarkings)
	l5Pass := len(missingObjMarkings) == 0
	switch {
	case len(effectiveObjMarkings) == 0:
		res.Layers = append(res.Layers, SecurityExplainLayer{
			Layer:   "L5_CBAC_MARKINGS",
			Name:    "CBAC Markings (AND × ORGANIZATION OR)",
			Status:  LayerStatusNotApplicable,
			Summary: "No schema or instance CBAC markings are attached to this object",
		})
	case l5Pass:
		res.Layers = append(res.Layers, SecurityExplainLayer{
			Layer:   "L5_CBAC_MARKINGS",
			Name:    "CBAC Markings (AND × ORGANIZATION OR)",
			Status:  LayerStatusAllow,
			Summary: fmt.Sprintf("Subject satisfies all %d mandatory AND markings and %d disjunctive ORGANIZATION markings", len(reqMandatory), len(reqOrgs)),
			Details: map[string]any{
				"requiredMarkings":       effectiveObjMarkings,
				"mandatoryAndMarkings":   reqMandatory,
				"organizationOrMarkings": reqOrgs,
				"missingMarkings":        []string{},
				"canDeclassify":          authz.NormalizeMarkings(subject.DeclassifyMarkings),
			},
		})
	default:
		res.Layers = append(res.Layers, SecurityExplainLayer{
			Layer:       "L5_CBAC_MARKINGS",
			Name:        "CBAC Markings (AND × ORGANIZATION OR)",
			Status:      LayerStatusDeny,
			Summary:     fmt.Sprintf("Subject %q fails dual-mode CBAC markings check (missing=%v)", subjectPerson, missingObjMarkings),
			Remediation: fmt.Sprintf("Assign required mandatory markings %v or at least one ORGANIZATION marking from %v to %q via IAM Markings or JIT Elevation", missingMandatory, missingOrgs, subjectPerson),
			Details: map[string]any{
				"requiredMarkings":         effectiveObjMarkings,
				"mandatoryAndMarkings":     reqMandatory,
				"organizationOrMarkings":   reqOrgs,
				"missingMarkings":          missingObjMarkings,
				"missingMandatoryMarkings": missingMandatory,
				"missingOrganizationGroup": missingOrgs,
				"canDeclassify":            authz.NormalizeMarkings(subject.DeclassifyMarkings),
			},
		})
	}

	l9OTPurposeOK, l9MatchedPurpose := authz.ObjectTypePermittedByPurpose(ot, subjectPurposes)
	res.Visible = l1Pass && l2Pass && l3Pass && l4Pass && l5Pass && l9OTPurposeOK

	// ---- Layer 6: Property Sensitivity Clearance, visibleToRelation & Cipher Licenses ----
	allowedEncrypt := map[string]bool{}
	allowedDecrypt := map[string]bool{}
	if s.CipherLicenses != nil && len(ont.CipherChannels) > 0 && hasPerson {
		if m, err := s.CipherLicenses.AllowedCipherChannels(ctx, ont.APIName, subjectPerson, subject.Groups, secrets.CipherPermEncrypt); err == nil {
			allowedEncrypt = m
		}
		if m, err := s.CipherLicenses.AllowedCipherChannels(ctx, ont.APIName, subjectPerson, subject.Groups, secrets.CipherPermDecrypt); err == nil {
			allowedDecrypt = m
		}
	}

	readableCount, redactedCount, cipherMaskedCount := 0, 0, 0
	cellMaskConfigured, cellMaskUnmasked, cellMaskMasked := 0, 0, 0
	var cellMaskBypassed []string
	var cellMaskMaskedProps []string
	purposePropConfigured, purposePropAllowed, purposePropMasked := 0, 0, 0
	var purposeMaskedProps []string
	subjectActor := subject.ActorContext()
	for _, pn := range ot.PropertyOrder {
		p := ot.Properties[pn]
		if p == nil {
			continue
		}
		pe := SecurityExplainProperty{
			Property:          pn,
			Sensitivity:       string(p.Sensitivity),
			RequiredMarkings:  append([]string(nil), p.Markings...),
			VisibleToRelation: p.VisibleToRelation,
		}
		if p.Cipher != nil {
			pe.CipherChannel = p.Cipher.Channel
			pe.CanEncrypt = allowedEncrypt[p.Cipher.Channel]
			pe.CanDecrypt = allowedDecrypt[p.Cipher.Channel]
		}
		if p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0 {
			pe.MaskMode = p.MaskingPolicy.EffectiveMaskMode()
			cellMaskConfigured++
		}

		missingPropMarks := authz.MissingMarkings(subject.Markings, p.Markings)
		switch {
		case len(missingPropMarks) > 0:
			pe.Status = "REDACTED_MARKINGS"
			pe.MissingMarkings = missingPropMarks
			pe.Reason = fmt.Sprintf("Missing property CBAC markings %v", missingPropMarks)
			pe.Remediation = fmt.Sprintf("Grant CBAC markings %v to %q", missingPropMarks, subjectPerson)
			redactedCount++
		case authz.NeedsRedaction(p, subjectLevel):
			unlocked := false
			if p.VisibleToRelation != "" && ot.Authz != nil && hasPerson {
				fgaObj := authz.ObjectName(ctx, ot.Authz.FGAType, req.PK)
				if ok, aerr := s.Authz.Check(ctx, authz.UserName(ctx, subjectPerson), p.VisibleToRelation, fgaObj); aerr == nil && ok {
					unlocked = true
				}
			}
			if unlocked {
				pe.UnlockedByRel = true
				if p.Cipher != nil {
					pe.Status = "MASKED_CIPHER"
					pe.Reason = fmt.Sprintf("Unlocked via %s; protected by Cipher channel %q (canDecrypt=%t)", p.VisibleToRelation, p.Cipher.Channel, pe.CanDecrypt)
					if !pe.CanDecrypt {
						pe.Remediation = fmt.Sprintf("Grant DECRYPT license on Cipher channel %q to %q", p.Cipher.Channel, subjectPerson)
					}
					cipherMaskedCount++
				} else {
					pe.Status = "READABLE"
					pe.Reason = fmt.Sprintf("Dynamically unlocked via OpenFGA relation %q", p.VisibleToRelation)
					readableCount++
				}
			} else {
				pe.Status = "REDACTED_SENSITIVITY"
				pe.Reason = fmt.Sprintf("Property sensitivity %s exceeds subject clearance %s", p.Sensitivity, subjectLevel)
				if p.VisibleToRelation != "" {
					pe.Remediation = fmt.Sprintf("Raise clearance to %s or grant OpenFGA relation %q on %s", p.Sensitivity, p.VisibleToRelation, ref)
				} else {
					pe.Remediation = fmt.Sprintf("Raise subject clearance to %s", p.Sensitivity)
				}
				redactedCount++
			}
		case p.Cipher != nil:
			pe.Status = "MASKED_CIPHER"
			pe.Reason = fmt.Sprintf("Masked by Cipher channel %q (canEncrypt=%t, canDecrypt=%t)", p.Cipher.Channel, pe.CanEncrypt, pe.CanDecrypt)
			if !pe.CanDecrypt {
				pe.Remediation = fmt.Sprintf("Grant DECRYPT license on Cipher channel %q to %q", p.Cipher.Channel, subjectPerson)
			}
			cipherMaskedCount++
		default:
			pe.Status = "READABLE"
			readableCount++
		}

		// Layer 8 cell-level dynamic ABAC masking evaluation (strict intersection; never relaxes sensitivity/markings).
		if p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0 && obj != nil {
			unmasked, bypassed, matchedRole, merr := authz.MatchPropertyMasking(ot, p, subjectActor, obj.Props)
			if merr == nil && unmasked {
				cellMaskUnmasked++
				if bypassed && matchedRole != "" {
					pe.MaskBypassedBy = matchedRole
					cellMaskBypassed = append(cellMaskBypassed, fmt.Sprintf("%s(%s)", pn, matchedRole))
				}
			} else {
				cellMaskMasked++
				cellMaskMaskedProps = append(cellMaskMaskedProps, pn)
				pe.MaskedByPolicy = true
				if pe.Status == "READABLE" {
					readableCount--
					pe.Status = "MASKED_ABAC"
					pe.Reason = fmt.Sprintf("Cell masked (%s) by property maskingPolicy (%s)", pe.MaskMode, p.MaskingPolicy.EffectiveCombine())
					pe.Remediation = fmt.Sprintf("Satisfy %s.%s maskingPolicy ABAC rules or assign a bypass role (%v)", ot.APIName, pn, p.MaskingPolicy.BypassRoles)
				}
			}
		}
		// Layer 9 property-level PBAC purpose check (strict intersection; never relaxes sensitivity/markings/cellMasking).
		if p.RequirePurpose || len(p.AllowedPurposes) > 0 {
			purposePropConfigured++
			if authz.PropertyPermittedByPurpose(p, subjectPurposes) {
				purposePropAllowed++
			} else {
				purposePropMasked++
				purposeMaskedProps = append(purposeMaskedProps, pn)
				if pe.Status == "READABLE" {
					readableCount--
					pe.Status = "REDACTED_PURPOSE"
					if len(p.AllowedPurposes) > 0 {
						pe.Reason = fmt.Sprintf("Property requires an authorized PBAC purpose in %v", p.AllowedPurposes)
						pe.Remediation = fmt.Sprintf("Grant a purpose in %v to %q and send %s", p.AllowedPurposes, subjectPerson, auth.HeaderPurpose)
					} else {
						pe.Reason = "Property requires an authorized PBAC compliance purpose"
						pe.Remediation = fmt.Sprintf("Grant an active compliance purpose to %q and send %s", subjectPerson, auth.HeaderPurpose)
					}
				}
			}
		}
		res.Properties = append(res.Properties, pe)
	}

	l6Status := LayerStatusAllow
	l6Summary := fmt.Sprintf("%d readable, %d masked Cipher, %d redacted properties", readableCount, cipherMaskedCount, redactedCount)
	if !res.Visible {
		l6Status = LayerStatusDeny
		l6Summary = "Object is invisible to subject; no properties are returned"
	} else if redactedCount > 0 || cipherMaskedCount > 0 {
		l6Status = LayerStatusPartial
	}
	res.Layers = append(res.Layers, SecurityExplainLayer{
		Layer:   "L6_PROPERTY_ACCESS_AND_CIPHER",
		Name:    "Property Clearance, Markings & Cipher",
		Status:  l6Status,
		Summary: l6Summary,
		Details: map[string]any{
			"subjectClearance": string(subjectLevel),
			"readable":         readableCount,
			"cipherMasked":     cipherMaskedCount,
			"redacted":         redactedCount,
		},
	})

	// ---- Layer 7: Kinetic Action Eligibility (Permission, WritePolicy, StateMachine, Cipher ENCRYPT) ----
	targetActions := selectExplainActions(ont, ot, req.ActionType)
	showState, err := s.mayReadState(ctx, c, ont, ot, obj)
	if err != nil {
		return nil, err
	}
	allowedActions := 0
	deniedActions := 0
	for _, at := range targetActions {
		ae := s.explainActionForObject(ctx, ont, ot, obj, req.PK, at, subject, subjectPerson, hasPerson, res.Visible, showState, allowedEncrypt)
		if ae.Allowed {
			allowedActions++
		} else {
			deniedActions++
		}
		res.Actions = append(res.Actions, ae)
	}

	l7Status := LayerStatusNotApplicable
	l7Summary := "No Kinetic actions target this object type"
	if len(res.Actions) > 0 {
		switch {
		case deniedActions == 0:
			l7Status = LayerStatusAllow
			l7Summary = fmt.Sprintf("All %d evaluated action(s) are executable", allowedActions)
		case allowedActions == 0:
			l7Status = LayerStatusDeny
			l7Summary = fmt.Sprintf("All %d evaluated action(s) are blocked", deniedActions)
		default:
			l7Status = LayerStatusPartial
			l7Summary = fmt.Sprintf("%d executable, %d blocked action(s)", allowedActions, deniedActions)
		}
	}
	res.Layers = append(res.Layers, SecurityExplainLayer{
		Layer:   "L7_KINETIC_ACTION_ELIGIBILITY",
		Name:    "Kinetic Action, WritePolicy & StateMachine",
		Status:  l7Status,
		Summary: l7Summary,
		Details: map[string]any{
			"evaluated": len(res.Actions),
			"allowed":   allowedActions,
			"blocked":   deniedActions,
		},
	})

	// ---- Layer 8: Cell-Level Dynamic ABAC Property Masking (cellMasking) ----
	l8Status := LayerStatusNotApplicable
	l8Summary := "No properties declare a cell-level ABAC maskingPolicy"
	l8Remediation := ""
	if cellMaskConfigured > 0 {
		switch {
		case !res.Visible || obj == nil:
			l8Status = LayerStatusDeny
			l8Summary = fmt.Sprintf("Object is invisible; %d maskingPolicy property(ies) cannot be read", cellMaskConfigured)
		case cellMaskMasked == 0:
			l8Status = LayerStatusAllow
			l8Summary = fmt.Sprintf("All %d cell-level maskingPolicy property(ies) are unmasked for subject", cellMaskConfigured)
		default:
			l8Status = LayerStatusPartial
			l8Summary = fmt.Sprintf("%d unmasked, %d masked cell-level maskingPolicy property(ies)", cellMaskUnmasked, cellMaskMasked)
			l8Remediation = fmt.Sprintf("Satisfy property maskingPolicy rules for %v or assign a bypass role", cellMaskMaskedProps)
		}
	}
	res.Layers = append(res.Layers, SecurityExplainLayer{
		Layer:       "L8_CELL_MASKING",
		Name:        "Cell-Level ABAC Property Masking",
		Status:      l8Status,
		Summary:     l8Summary,
		Remediation: l8Remediation,
		Details: map[string]any{
			"domain":               "cellMasking",
			"configuredProperties": cellMaskConfigured,
			"unmasked":             cellMaskUnmasked,
			"masked":               cellMaskMasked,
			"maskedProperties":     cellMaskMaskedProps,
			"bypassed":             cellMaskBypassed,
		},
	})

	// ---- Layer 9: Purpose-Based Access Control (purposeBinding) ----
	otRequiresPurpose := ot.RequirePurpose || len(ot.AllowedPurposes) > 0
	l9Status := LayerStatusNotApplicable
	l9Summary := "No PBAC purpose binding is declared on this object type or its properties"
	l9Remediation := ""
	switch {
	case !otRequiresPurpose && purposePropConfigured == 0:
		l9Status = LayerStatusNotApplicable
	case otRequiresPurpose && !l9OTPurposeOK:
		l9Status = LayerStatusDeny
		if len(ot.AllowedPurposes) > 0 {
			l9Summary = fmt.Sprintf("ObjectType %q requires an authorized purpose in %v (active=%v, requested=%q)",
				ot.APIName, ot.AllowedPurposes, subjectPurposes, subject.RequestedPurpose)
			l9Remediation = fmt.Sprintf("Grant an active purpose in %v to %q and pass %s", ot.AllowedPurposes, subjectPerson, auth.HeaderPurpose)
		} else {
			l9Summary = fmt.Sprintf("ObjectType %q requires an authorized compliance purpose (active=%v, requested=%q)",
				ot.APIName, subjectPurposes, subject.RequestedPurpose)
			l9Remediation = fmt.Sprintf("Grant an active compliance purpose to %q and pass %s", subjectPerson, auth.HeaderPurpose)
		}
	case purposePropMasked > 0:
		l9Status = LayerStatusPartial
		l9Summary = fmt.Sprintf("ObjectType purpose allowed (%s); %d/%d purpose-protected property(ies) redacted",
			cmpOr(l9MatchedPurpose, "none"), purposePropMasked, purposePropConfigured)
		l9Remediation = fmt.Sprintf("Activate an authorized compliance purpose covering %v via %s", purposeMaskedProps, auth.HeaderPurpose)
	default:
		l9Status = LayerStatusAllow
		l9Summary = fmt.Sprintf("PBAC purpose binding satisfied (matched purpose=%s)", cmpOr(l9MatchedPurpose, activePurpose))
	}
	res.Layers = append(res.Layers, SecurityExplainLayer{
		Layer:       "L9_PURPOSE_BINDING",
		Name:        "Purpose-Based Access Control (PBAC)",
		Status:      l9Status,
		Summary:     l9Summary,
		Remediation: l9Remediation,
		Details: map[string]any{
			"domain":               "purposeBinding",
			"objectRequirePurpose": otRequiresPurpose,
			"allowedPurposes":      ot.AllowedPurposes,
			"matchedPurpose":       l9MatchedPurpose,
			"subjectPurposes":      subjectPurposes,
			"requestedPurpose":     subject.RequestedPurpose,
			"configuredProperties": purposePropConfigured,
			"allowedProperties":    purposePropAllowed,
			"maskedProperties":     purposeMaskedProps,
		},
	})

	return res, nil
}

// mayReadState says whether c, who gets the answer, may read the state of obj. It is about c and not about the person
// whose access is explained: an administrator asks about others, but reads only what is open to the administrator.
func (s *Service) mayReadState(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, obj *objstore.Object) (bool, error) {
	if obj == nil || ot.StateMachine == nil {
		return false, nil
	}
	if visible, err := s.visibleObject(ctx, c, ot, obj); err != nil || !visible {
		return false, err
	}
	views, err := s.views(ctx, c, ont, []*objstore.Object{obj})
	if err != nil {
		return false, err
	}
	_, encrypted := views[0].CipherFields[ot.StateMachine.Property]
	return !encrypted && !slices.Contains(views[0].Redacted, ot.StateMachine.Property), nil
}

func selectExplainActions(ont *spec.CompiledOntology, ot *spec.ObjectType, explicit string) []*spec.ActionType {
	if explicit != "" {
		if at := ont.ActionTypes[explicit]; at != nil {
			return []*spec.ActionType{at}
		}
		return nil
	}
	var names []string
	for name, at := range ont.ActionTypes {
		if actionTargetsObjectType(at, ot.APIName) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	out := make([]*spec.ActionType, 0, len(names))
	for _, n := range names {
		out = append(out, ont.ActionTypes[n])
	}
	return out
}

func actionTargetsObjectType(at *spec.ActionType, objType string) bool {
	if at == nil {
		return false
	}
	for _, p := range at.Parameters {
		if p != nil && p.Type.ObjectType == objType {
			return true
		}
	}
	for _, r := range at.Rules {
		if (r.Kind == spec.RuleModify || r.Kind == spec.RuleDelete) && r.Object != "" {
			if p := at.Parameters[spec.ParamRef(r.Object)]; p != nil && p.Type.ObjectType == objType {
				return true
			}
		}
		if (r.Kind == spec.RuleCreate || r.Kind == spec.RuleCreateOrModify) && r.ObjectType == objType {
			return true
		}
	}
	return false
}

func (s *Service) explainActionForObject(
	ctx context.Context,
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	obj *objstore.Object,
	pk string,
	at *spec.ActionType,
	subject Caller,
	subjectPerson string,
	hasPerson bool,
	objectVisible bool,
	showState bool, // whether the answer may tell the state that the object is in
	allowedEncrypt map[string]bool,
) SecurityExplainAction {
	ae := SecurityExplainAction{
		ActionType:      at.APIName,
		PermissionOK:    true,
		WritePolicyOK:   true,
		StateMachineOK:  true,
		CipherEncryptOK: true,
	}
	var remediations []string

	if !objectVisible {
		ae.Reasons = append(ae.Reasons, "Target object is not visible to subject")
		remediations = append(remediations, "Resolve object visibility denials in Layers 1–5 first")
	}

	// 1. Action OpenFGA permission
	if at.Permission != nil {
		ae.RequiredRelation = at.Permission.Relation
		if ot.Authz != nil {
			fgaObj := authz.ObjectName(ctx, ot.Authz.FGAType, pk)
			ok := false
			if hasPerson {
				var err error
				ok, err = s.Authz.Check(ctx, authz.UserName(ctx, subjectPerson), at.Permission.Relation, fgaObj)
				if err != nil {
					ok = false
				}
			}
			if !ok {
				ae.PermissionOK = false
				ae.Reasons = append(ae.Reasons, fmt.Sprintf("Missing OpenFGA relation %q on %s", at.Permission.Relation, fgaObj))
				remediations = append(remediations, fmt.Sprintf("Grant OpenFGA relation %q on %s to %s", at.Permission.Relation, fgaObj, authz.UserName(ctx, subjectPerson)))
			}
		}
	}

	// 2. ObjectType WritePolicy (ABAC row-level write gate)
	if ot.WritePolicy != nil && len(ot.WritePolicy.Rules) > 0 && obj != nil {
		op := "MODIFY"
		for _, r := range at.Rules {
			if r.Kind == spec.RuleDelete {
				op = "DELETE"
				break
			}
		}
		wpOK, _, failedExpr, err := authz.MatchWritePolicy(ot, op, subject.ActorContext(), obj.Props)
		if err != nil || !wpOK {
			ae.WritePolicyOK = false
			reason := fmt.Sprintf("ObjectType %s writePolicy denies %s", ot.APIName, op)
			if failedExpr != "" {
				reason += fmt.Sprintf(" (failed rule: %s)", failedExpr)
			}
			ae.Reasons = append(ae.Reasons, reason)
			remediations = append(remediations, fmt.Sprintf("Satisfy %s writePolicy or assign a writePolicy bypass role (%v)", ot.APIName, ot.WritePolicy.BypassRoles))
		}
	}

	// 3. ObjectType StateMachine transition check
	if ot.StateMachine != nil && obj != nil {
		sm := ot.StateMachine
		curState := ""
		if raw := obj.Props[sm.Property]; raw != nil {
			curState = strings.TrimSpace(fmt.Sprint(raw))
		}
		targets := sm.AllowedTargets(curState, at.APIName)
		inTerminal, inState, fromTerminal := "a terminal state", "the current state", "A terminal state"
		if showState { // the targets tell the state as well
			ae.CurrentState, ae.AllowedTargets = curState, targets
			inTerminal, inState, fromTerminal = fmt.Sprintf("terminal state %q", curState), fmt.Sprintf("current state %q", curState), fmt.Sprintf("Terminal state %q", curState)
		}

		touchesState := actionTouchesStateMachine(at, ot, sm)
		if touchesState {
			if sm.IsTerminal(curState) {
				ae.StateMachineOK = false
				ae.Reasons = append(ae.Reasons, fmt.Sprintf("StateMachine property %q is in %s", sm.Property, inTerminal))
				remediations = append(remediations, fmt.Sprintf("%s cannot transition via %q", fromTerminal, at.APIName))
			} else if len(targets) == 0 {
				ae.StateMachineOK = false
				ae.Reasons = append(ae.Reasons, fmt.Sprintf("StateMachine forbids action %q from %s", at.APIName, inState))
				remediations = append(remediations, fmt.Sprintf("Move %s.%s to a state with an outgoing transition permitting %q", ot.APIName, sm.Property, at.APIName))
			}
		}
	}

	// 4. Cipher ENCRYPT license check for properties written by declarative rules
	missingEncChannels := map[string]bool{}
	for _, r := range at.Rules {
		if r.Kind != spec.RuleModify && r.Kind != spec.RuleCreate && r.Kind != spec.RuleCreateOrModify {
			continue
		}
		for propName := range r.Set {
			p := ot.Properties[propName]
			if p != nil && p.Cipher != nil && !allowedEncrypt[p.Cipher.Channel] {
				missingEncChannels[p.Cipher.Channel] = true
			}
		}
		for propName := range r.OnModify {
			p := ot.Properties[propName]
			if p != nil && p.Cipher != nil && !allowedEncrypt[p.Cipher.Channel] {
				missingEncChannels[p.Cipher.Channel] = true
			}
		}
	}
	if len(missingEncChannels) > 0 {
		ae.CipherEncryptOK = false
		chs := make([]string, 0, len(missingEncChannels))
		for ch := range missingEncChannels {
			chs = append(chs, ch)
		}
		sort.Strings(chs)
		ae.Reasons = append(ae.Reasons, fmt.Sprintf("Missing ENCRYPT license on Cipher channel(s) %v", chs))
		remediations = append(remediations, fmt.Sprintf("Grant ENCRYPT Cipher license on %v to %q", chs, subjectPerson))
	}

	// 5. PBAC property purpose check for properties written by declarative rules
	subjectPurposes := subject.AuthorizedPurposesForOntology(ont.APIName)
	var blockedPurposeProps []string
	for _, r := range at.Rules {
		if r.Kind != spec.RuleModify && r.Kind != spec.RuleCreate && r.Kind != spec.RuleCreateOrModify {
			continue
		}
		for propName := range r.Set {
			if p := ot.Properties[propName]; p != nil && !authz.PropertyPermittedByPurpose(p, subjectPurposes) && !slices.Contains(blockedPurposeProps, propName) {
				blockedPurposeProps = append(blockedPurposeProps, propName)
			}
		}
		for propName := range r.OnModify {
			if p := ot.Properties[propName]; p != nil && !authz.PropertyPermittedByPurpose(p, subjectPurposes) && !slices.Contains(blockedPurposeProps, propName) {
				blockedPurposeProps = append(blockedPurposeProps, propName)
			}
		}
	}
	purposeOK := true
	if len(blockedPurposeProps) > 0 {
		purposeOK = false
		sort.Strings(blockedPurposeProps)
		ae.Reasons = append(ae.Reasons, fmt.Sprintf("Missing authorized PBAC compliance purpose for written properties %v", blockedPurposeProps))
		remediations = append(remediations, fmt.Sprintf("Grant a compliance purpose covering %v and send %s", blockedPurposeProps, auth.HeaderPurpose))
	}

	ae.Allowed = objectVisible && ae.PermissionOK && ae.WritePolicyOK && ae.StateMachineOK && ae.CipherEncryptOK && purposeOK
	if len(remediations) > 0 {
		ae.Remediation = strings.Join(remediations, "; ")
	}
	return ae
}

func actionTouchesStateMachine(at *spec.ActionType, ot *spec.ObjectType, sm *spec.StateMachineSpec) bool {
	for _, r := range at.Rules {
		if r.Kind == spec.RuleModify || r.Kind == spec.RuleCreateOrModify {
			if _, sets := r.Set[sm.Property]; sets {
				return true
			}
			if _, sets := r.OnModify[sm.Property]; sets {
				return true
			}
		}
	}
	for _, tr := range sm.Transitions {
		if slices.Contains(tr.AllowedActions, at.APIName) {
			return true
		}
	}
	return false
}

func cmpOr(val, fallback string) string {
	if strings.TrimSpace(val) != "" {
		return val
	}
	return fallback
}

func (h *Handler) explainObjectSecurity(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req SecurityExplainRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Service.ExplainObjectSecurity(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
