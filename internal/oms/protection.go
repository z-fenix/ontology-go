package oms

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

const (
	ProtectionOptional  = "OPTIONAL"
	ProtectionProtected = "PROTECTED"

	EvalGateModeReplay = "replay"
	EvalGateModeLive   = "live"
	EvalGateModeOff    = "off"

	FunctionTestGateOff   = "OFF"
	FunctionTestGateWarn  = "WARN"
	FunctionTestGateBlock = "BLOCK"

	PersistedAssetGateOff   = "OFF"
	PersistedAssetGateWarn  = "WARN"
	PersistedAssetGateBlock = "BLOCK"

	studioActionPersistedAssetGate = "PROTECTION_PERSISTED_ASSET_GATE"
)

// BranchProtection defines per-ontology main branch protection and role-separation rules.
type BranchProtection struct {
	OrgID                   string    `json:"orgId,omitempty"`
	Ontology                string    `json:"ontology"`
	Mode                    string    `json:"mode"` // OPTIONAL | PROTECTED
	MinApprovals            int       `json:"minApprovals"`
	MinApprovalsForBreaking int       `json:"minApprovalsForBreaking"`
	RequireBreakingAck      bool      `json:"requireBreakingAck"`
	DisallowSelfApproval    bool      `json:"disallowSelfApproval"`
	DismissStaleApprovals   bool      `json:"dismissStaleApprovals"`
	RequireSDKCompat        bool      `json:"requireSdkCompat"`
	RequireCleanSunset      bool      `json:"requireCleanSunset"`
	UsageLookbackDays       int       `json:"usageLookbackDays"`
	EvalGateMode            string    `json:"evalGateMode"`           // replay | live | off
	FunctionTestGateMode    string    `json:"functionTestGateMode"`   // OFF | WARN | BLOCK
	PersistedAssetGateMode  string    `json:"persistedAssetGateMode"` // OFF | WARN | BLOCK
	ContributorGroups       []string  `json:"contributorGroups"`
	ReviewerGroups          []string  `json:"reviewerGroups"`
	MergerGroups            []string  `json:"mergerGroups"`
	BypassGroups            []string  `json:"bypassGroups"`
	UpdatedBy               string    `json:"updatedBy,omitempty"`
	UpdatedAt               time.Time `json:"updatedAt,omitempty"`
}

func defaultPersistedAssetGateMode(protectionMode string) string {
	if strings.EqualFold(strings.TrimSpace(protectionMode), ProtectionProtected) {
		return PersistedAssetGateBlock
	}
	return PersistedAssetGateWarn
}

// DefaultBranchProtection returns the backward-compatible default protection policy.
func DefaultBranchProtection(orgID, ontology string) BranchProtection {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	return BranchProtection{
		OrgID:                   orgID,
		Ontology:                ontology,
		Mode:                    ProtectionOptional,
		MinApprovals:            1,
		MinApprovalsForBreaking: 2,
		RequireBreakingAck:      true,
		DisallowSelfApproval:    true,
		DismissStaleApprovals:   true,
		RequireSDKCompat:        true,
		RequireCleanSunset:      false,
		UsageLookbackDays:       14,
		EvalGateMode:            EvalGateModeReplay,
		FunctionTestGateMode:    FunctionTestGateOff,
		PersistedAssetGateMode:  PersistedAssetGateWarn,
		ContributorGroups:       []string{},
		ReviewerGroups:          []string{},
		MergerGroups:            []string{},
		BypassGroups:            []string{},
	}
}

// GetBranchProtection returns the persisted protection policy for an ontology, or defaults when unset.
func (s *Store) GetBranchProtection(ctx context.Context, ontology string) (*BranchProtection, error) {
	orgID := tenant.OrgFrom(ctx)
	def := DefaultBranchProtection(orgID, ontology)
	if s == nil || s.db == nil {
		return &def, nil
	}
	var p BranchProtection
	p.OrgID = orgID
	p.Ontology = ontology
	err := s.db.QueryRow(ctx, `
SELECT mode, min_approvals, min_approvals_for_breaking, require_breaking_ack,
       disallow_self_approval, dismiss_stale_approvals,
       require_sdk_compat, require_clean_sunset, usage_lookback_days, eval_gate_mode, function_test_gate_mode,
       contributor_groups, reviewer_groups, merger_groups, bypass_groups,
       updated_by, updated_at
FROM oms.branch_protection
WHERE org_id = $1 AND ontology = $2`, orgID, ontology).Scan(
		&p.Mode, &p.MinApprovals, &p.MinApprovalsForBreaking, &p.RequireBreakingAck,
		&p.DisallowSelfApproval, &p.DismissStaleApprovals,
		&p.RequireSDKCompat, &p.RequireCleanSunset, &p.UsageLookbackDays, &p.EvalGateMode, &p.FunctionTestGateMode,
		&p.ContributorGroups, &p.ReviewerGroups, &p.MergerGroups, &p.BypassGroups,
		&p.UpdatedBy, &p.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return &def, nil
	}
	if err != nil {
		return nil, err
	}
	if p.UsageLookbackDays <= 0 {
		p.UsageLookbackDays = 14
	}
	if strings.TrimSpace(p.EvalGateMode) == "" {
		p.EvalGateMode = EvalGateModeReplay
	}
	if strings.TrimSpace(p.FunctionTestGateMode) == "" {
		p.FunctionTestGateMode = FunctionTestGateOff
	}
	var rawAssetGate string
	if err := s.db.QueryRow(ctx, `
SELECT COALESCE(details->>'persistedAssetGateMode', '')
FROM oms.studio_audit
WHERE org_id = $1 AND ontology = $2 AND action = 'PROTECTION_UPDATE' AND details->>'_kind' = $3
ORDER BY id DESC
LIMIT 1`, orgID, ontology, studioActionPersistedAssetGate).Scan(&rawAssetGate); err == nil && strings.TrimSpace(rawAssetGate) != "" {
		p.PersistedAssetGateMode = strings.ToUpper(strings.TrimSpace(rawAssetGate))
	} else {
		p.PersistedAssetGateMode = defaultPersistedAssetGateMode(p.Mode)
	}
	normalizeProtectionSlices(&p)
	return &p, nil
}

// UpsertBranchProtection persists an ontology's main branch protection policy under tenant RLS.
func (s *Store) UpsertBranchProtection(ctx context.Context, p BranchProtection) (*BranchProtection, error) {
	orgID := tenant.OrgFrom(ctx)
	p.OrgID = orgID
	p.Mode = strings.ToUpper(strings.TrimSpace(p.Mode))
	if p.Mode == "" {
		p.Mode = ProtectionOptional
	}
	if p.Mode != ProtectionOptional && p.Mode != ProtectionProtected {
		return nil, apperr.BadRequest("INVALID_PROTECTION_MODE", "mode must be OPTIONAL or PROTECTED")
	}
	if p.MinApprovals < 0 || p.MinApprovalsForBreaking < 0 {
		return nil, apperr.BadRequest("INVALID_MIN_APPROVALS", "minimum approvals must be non-negative")
	}
	if p.UsageLookbackDays == 0 {
		p.UsageLookbackDays = 14
	}
	if p.UsageLookbackDays < 1 || p.UsageLookbackDays > 365 {
		return nil, apperr.BadRequest("INVALID_USAGE_LOOKBACK_DAYS", "usageLookbackDays must be between 1 and 365")
	}
	p.EvalGateMode = strings.ToLower(strings.TrimSpace(p.EvalGateMode))
	if p.EvalGateMode == "" {
		p.EvalGateMode = EvalGateModeReplay
	}
	if p.EvalGateMode != EvalGateModeReplay && p.EvalGateMode != EvalGateModeLive && p.EvalGateMode != EvalGateModeOff {
		return nil, apperr.BadRequest("INVALID_EVAL_GATE_MODE", "evalGateMode must be replay, live, or off")
	}
	p.FunctionTestGateMode = strings.ToUpper(strings.TrimSpace(p.FunctionTestGateMode))
	if p.FunctionTestGateMode == "" {
		p.FunctionTestGateMode = FunctionTestGateOff
	}
	if p.FunctionTestGateMode != FunctionTestGateOff && p.FunctionTestGateMode != FunctionTestGateWarn && p.FunctionTestGateMode != FunctionTestGateBlock {
		return nil, apperr.BadRequest("INVALID_FUNCTION_TEST_GATE_MODE", "functionTestGateMode must be OFF, WARN, or BLOCK")
	}
	p.PersistedAssetGateMode = strings.ToUpper(strings.TrimSpace(p.PersistedAssetGateMode))
	if p.PersistedAssetGateMode == "" {
		p.PersistedAssetGateMode = defaultPersistedAssetGateMode(p.Mode)
	}
	if p.PersistedAssetGateMode != PersistedAssetGateOff && p.PersistedAssetGateMode != PersistedAssetGateWarn && p.PersistedAssetGateMode != PersistedAssetGateBlock {
		return nil, apperr.BadRequest("INVALID_PERSISTED_ASSET_GATE_MODE", "persistedAssetGateMode must be OFF, WARN, or BLOCK")
	}
	normalizeProtectionSlices(&p)

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	var out BranchProtection
	out.OrgID = orgID
	out.Ontology = p.Ontology
	err = tx.QueryRow(ctx, `
INSERT INTO oms.branch_protection (
  org_id, ontology, mode, min_approvals, min_approvals_for_breaking, require_breaking_ack,
  disallow_self_approval, dismiss_stale_approvals, require_sdk_compat, require_clean_sunset,
  usage_lookback_days, eval_gate_mode, function_test_gate_mode,
  contributor_groups, reviewer_groups, merger_groups, bypass_groups, updated_by, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,now())
ON CONFLICT (org_id, ontology) DO UPDATE SET
  mode = EXCLUDED.mode,
  min_approvals = EXCLUDED.min_approvals,
  min_approvals_for_breaking = EXCLUDED.min_approvals_for_breaking,
  require_breaking_ack = EXCLUDED.require_breaking_ack,
  disallow_self_approval = EXCLUDED.disallow_self_approval,
  dismiss_stale_approvals = EXCLUDED.dismiss_stale_approvals,
  require_sdk_compat = EXCLUDED.require_sdk_compat,
  require_clean_sunset = EXCLUDED.require_clean_sunset,
  usage_lookback_days = EXCLUDED.usage_lookback_days,
  eval_gate_mode = EXCLUDED.eval_gate_mode,
  function_test_gate_mode = EXCLUDED.function_test_gate_mode,
  contributor_groups = EXCLUDED.contributor_groups,
  reviewer_groups = EXCLUDED.reviewer_groups,
  merger_groups = EXCLUDED.merger_groups,
  bypass_groups = EXCLUDED.bypass_groups,
  updated_by = EXCLUDED.updated_by,
  updated_at = now()
RETURNING mode, min_approvals, min_approvals_for_breaking, require_breaking_ack,
          disallow_self_approval, dismiss_stale_approvals, require_sdk_compat, require_clean_sunset,
          usage_lookback_days, eval_gate_mode, function_test_gate_mode,
          contributor_groups, reviewer_groups, merger_groups, bypass_groups,
          updated_by, updated_at`,
		orgID, p.Ontology, p.Mode, p.MinApprovals, p.MinApprovalsForBreaking, p.RequireBreakingAck,
		p.DisallowSelfApproval, p.DismissStaleApprovals, p.RequireSDKCompat, p.RequireCleanSunset,
		p.UsageLookbackDays, p.EvalGateMode, p.FunctionTestGateMode,
		p.ContributorGroups, p.ReviewerGroups, p.MergerGroups, p.BypassGroups, p.UpdatedBy,
	).Scan(
		&out.Mode, &out.MinApprovals, &out.MinApprovalsForBreaking, &out.RequireBreakingAck,
		&out.DisallowSelfApproval, &out.DismissStaleApprovals, &out.RequireSDKCompat, &out.RequireCleanSunset,
		&out.UsageLookbackDays, &out.EvalGateMode, &out.FunctionTestGateMode,
		&out.ContributorGroups, &out.ReviewerGroups, &out.MergerGroups, &out.BypassGroups,
		&out.UpdatedBy, &out.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	out.PersistedAssetGateMode = p.PersistedAssetGateMode
	if _, err := tx.Exec(ctx, `
INSERT INTO oms.studio_audit (org_id, ontology, branch, action, actor, summary, details)
VALUES ($1, $2, $3, 'PROTECTION_UPDATE', $4, $5, jsonb_build_object('_kind', $6::text, 'persistedAssetGateMode', $7::text))`,
		orgID, p.Ontology, MainBranch, p.UpdatedBy,
		"Persisted asset compatibility gate set to "+p.PersistedAssetGateMode, studioActionPersistedAssetGate, p.PersistedAssetGateMode); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	normalizeProtectionSlices(&out)
	return &out, nil
}

func normalizeProtectionSlices(p *BranchProtection) {
	if p.ContributorGroups == nil {
		p.ContributorGroups = []string{}
	}
	if p.ReviewerGroups == nil {
		p.ReviewerGroups = []string{}
	}
	if p.MergerGroups == nil {
		p.MergerGroups = []string{}
	}
	if p.BypassGroups == nil {
		p.BypassGroups = []string{}
	}
}

func effectiveRoleGroups(custom, ownerGroups []string) []string {
	if len(custom) > 0 {
		return custom
	}
	return ownerGroups
}

// CanContribute checks whether principal may create/edit/sync branches and open proposals.
func (p *BranchProtection) CanContribute(pr auth.Principal, ownerGroups []string) bool {
	if auth.HasAnyGroup(pr, ownerGroups) {
		return true
	}
	return len(p.ContributorGroups) > 0 && auth.HasAnyGroup(pr, p.ContributorGroups)
}

// CanReview checks whether principal may submit APPROVE / REQUEST_CHANGES on proposals.
func (p *BranchProtection) CanReview(pr auth.Principal, ownerGroups []string) bool {
	groups := effectiveRoleGroups(p.ReviewerGroups, ownerGroups)
	return auth.HasAnyGroup(pr, groups)
}

// CanMerge checks whether principal may execute the final merge of an approved proposal into main.
func (p *BranchProtection) CanMerge(pr auth.Principal, ownerGroups []string) bool {
	groups := effectiveRoleGroups(p.MergerGroups, ownerGroups)
	return auth.HasAnyGroup(pr, groups)
}

// CanBypassMain checks whether principal may publish directly to main when PROTECTED mode is enabled.
func (p *BranchProtection) CanBypassMain(pr auth.Principal) bool {
	return len(p.BypassGroups) > 0 && auth.HasAnyGroup(pr, p.BypassGroups)
}

// GetBranchProtection returns an ontology's main branch protection policy.
func (s *Service) GetBranchProtection(ctx context.Context, ontology string) (*BranchProtection, error) {
	return s.store.GetBranchProtection(ctx, ontology)
}

// UpdateBranchProtection updates an ontology's main branch protection policy and records studio audit.
func (s *Service) UpdateBranchProtection(ctx context.Context, ontology string, p BranchProtection, actor string) (*BranchProtection, error) {
	p.Ontology = ontology
	p.UpdatedBy = actor
	saved, err := s.store.UpsertBranchProtection(ctx, p)
	if err != nil {
		return nil, err
	}
	s.recordStudioAudit(ctx, ontology, MainBranch, "PROTECTION_UPDATE", actor,
		"Updated main branch protection policy ("+saved.Mode+")",
		map[string]any{
			"mode":                    saved.Mode,
			"minApprovals":            saved.MinApprovals,
			"minApprovalsForBreaking": saved.MinApprovalsForBreaking,
			"requireBreakingAck":      saved.RequireBreakingAck,
			"disallowSelfApproval":    saved.DisallowSelfApproval,
			"dismissStaleApprovals":   saved.DismissStaleApprovals,
			"requireSdkCompat":        saved.RequireSDKCompat,
			"requireCleanSunset":      saved.RequireCleanSunset,
			"usageLookbackDays":       saved.UsageLookbackDays,
			"evalGateMode":            saved.EvalGateMode,
		})
	return saved, nil
}

// --- HTTP Handlers ---

func (h *Handler) getBranchProtection(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	if h.svc == nil {
		def := DefaultBranchProtection(tenant.OrgFrom(r.Context()), ont)
		httpx.WriteJSON(w, http.StatusOK, &def)
		return
	}
	p, err := h.svc.GetBranchProtection(r.Context(), ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, p)
}

func (h *Handler) putBranchProtection(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	in := DefaultBranchProtection(tenant.OrgFrom(r.Context()), ont)
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	saved, err := h.svc.UpdateBranchProtection(r.Context(), ont, in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func (h *Handler) loadProtection(r *http.Request) *BranchProtection {
	ont := chi.URLParam(r, "ont")
	if h.store == nil || h.store.db == nil {
		def := DefaultBranchProtection(tenant.OrgFrom(r.Context()), ont)
		return &def
	}
	p, err := h.store.GetBranchProtection(r.Context(), ont)
	if err != nil || p == nil {
		def := DefaultBranchProtection(tenant.OrgFrom(r.Context()), ont)
		return &def
	}
	return p
}

// requireContributor enforces branch/proposal authoring rights (contributorGroups or ownerGroups).
func (h *Handler) requireContributor(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := h.loadProtection(r)
		if !p.CanContribute(principalFrom(r), h.ownerGroups) {
			httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
				"this operation requires contributor or ontology owner membership"))
			return
		}
		next(w, r)
	}
}

// requireReviewer enforces proposal review rights (reviewerGroups or ownerGroups).
func (h *Handler) requireReviewer(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := h.loadProtection(r)
		if !p.CanReview(principalFrom(r), h.ownerGroups) {
			httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
				"this operation requires reviewer or ontology owner membership"))
			return
		}
		next(w, r)
	}
}

// requireMerger enforces final merge rights (mergerGroups or ownerGroups).
func (h *Handler) requireMerger(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := h.loadProtection(r)
		if !p.CanMerge(principalFrom(r), h.ownerGroups) {
			httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
				"this operation requires merger or ontology owner membership"))
			return
		}
		next(w, r)
	}
}
