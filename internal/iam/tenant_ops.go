package iam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/tenant"
)

// OnboardOrganizationRequest atomically provisions a production multi-tenant organization.
type OnboardOrganizationRequest struct {
	ID                string             `json:"id"`
	Name              string             `json:"name"`
	DisplayName       string             `json:"displayName"`
	Description       string             `json:"description,omitempty"`
	AllowedOntologies []string           `json:"allowedOntologies,omitempty"`
	MFARequired       bool               `json:"mfaRequired,omitempty"`
	AdminUsername     string             `json:"adminUsername"`
	AdminEmail        string             `json:"adminEmail,omitempty"`
	AdminDisplayName  string             `json:"adminDisplayName,omitempty"`
	AdminPassword     string             `json:"adminPassword"`
	Quota             *OrganizationQuota `json:"quota,omitempty"`
	RetentionDays     int                `json:"retentionDays,omitempty"`
	Justification     string             `json:"justification,omitempty"`
}

// OnboardOrganizationResult returns all initialized tenant resources and immutable receipt.
type OnboardOrganizationResult struct {
	Organization Organization                 `json:"organization"`
	Quota        OrganizationQuota            `json:"quota"`
	OrgAdminUser User                         `json:"orgAdminUser"`
	OrgAdminRole Role                         `json:"orgAdminRole"`
	Receipt      OrganizationLifecycleReceipt `json:"receipt"`
}

// ensureOrgActive rejects logins or token issuance for SUSPENDED, DISABLED, or OFFBOARDED orgs.
func (s *Service) ensureOrgActive(ctx context.Context, orgID string) error {
	if orgID == "" {
		return nil
	}
	org, err := s.Store.GetOrganization(ctx, orgID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	if org.Status != "" && org.Status != OrgStatusActive {
		return fmt.Errorf("%w: organization %q status is %s", ErrOrgSuspended, org.ID, org.Status)
	}
	return nil
}

func computeLifecycleReceiptHash(r *OrganizationLifecycleReceipt) string {
	if r.HashAlg == "" {
		r.HashAlg = ontocrypto.DefaultHashAlg()
	} else {
		r.HashAlg = ontocrypto.NormalizeHashAlg(r.HashAlg)
	}
	raw, _ := json.Marshal(r.ErasedSummary)
	payload := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s",
		r.ID, r.OrgID, r.OrgName, r.Action, r.ActorID, r.Justification, string(raw))
	return ontocrypto.HashHex(r.HashAlg, []byte(payload))
}

// OnboardOrganization atomically creates a new tenant organization with default quotas, an initial
// organization administrator (`org_admin`), default compliance retention policy (>=180d), OpenFGA
// bindings, and an immutable ONBOARD lifecycle receipt.
func (s *Service) OnboardOrganization(ctx context.Context, req OnboardOrganizationRequest, actorID, ip, ua string) (*OnboardOrganizationResult, error) {
	orgName := strings.TrimSpace(req.Name)
	orgID := strings.TrimSpace(req.ID)
	if orgID == "" {
		orgID = orgName
	}
	if orgName == "" {
		orgName = orgID
	}
	normID, err := tenant.NormalizeOrgID(orgID)
	if err != nil {
		return nil, fmt.Errorf("invalid organization id: %w", err)
	}
	orgID = normID
	if orgID == platformOrgID {
		return nil, errors.New("default platform organization already exists")
	}
	if _, err := s.Store.GetOrganization(ctx, orgID); err == nil {
		return nil, fmt.Errorf("organization %q already exists", orgID)
	}
	adminUser := strings.TrimSpace(req.AdminUsername)
	if adminUser == "" {
		return nil, errors.New("adminUsername is required to onboard an organization")
	}
	if err := checkUsername(adminUser); err != nil {
		return nil, err
	}
	if err := checkOrganization(&Organization{ID: orgID, AllowedOntologies: req.AllowedOntologies}, nil); err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(req.AdminPassword)) < 8 {
		return nil, errors.New("adminPassword must be at least 8 characters")
	}
	if _, err := s.Store.GetUserByUsername(ctx, adminUser); err == nil {
		return nil, fmt.Errorf("username %q is already taken", adminUser)
	}

	org := Organization{
		ID:                orgID,
		Name:              orgName,
		DisplayName:       firstNonEmpty(req.DisplayName, orgName),
		Description:       req.Description,
		Status:            OrgStatusActive,
		PasswordPolicy:    DefaultPasswordPolicy(),
		MFARequired:       req.MFARequired,
		DemoLoginEnabled:  false,
		AccessTokenTTLS:   900,
		RefreshTokenTTLS:  604800,
		AllowedOntologies: nonNil(req.AllowedOntologies),
	}
	if err := s.Store.UpsertOrganization(ctx, &org); err != nil {
		return nil, err
	}

	quota := DefaultOrganizationQuota(orgID)
	if req.Quota != nil {
		quota = *req.Quota
		quota.OrgID = orgID
	}
	quota.UpdatedBy = actorID
	if err := s.Store.UpsertOrganizationQuota(ctx, &quota); err != nil {
		return nil, err
	}

	// Provision tenant-scoped org_admin role, admin group, and initial organization administrator account.
	orgAdminRole := Role{
		ID:            "role-org-admin-" + orgID,
		OrgID:         orgID,
		Name:          "org_admin",
		DisplayName:   "组织管理员 (" + org.DisplayName + ")",
		Description:   "组织级管理员：仅可管理本组织内用户、组、SCIM、IdP、安全四眼策略、凭据与授权本体",
		SystemBuiltin: true,
	}
	if err := s.Store.UpsertRole(ctx, &orgAdminRole); err != nil {
		return nil, err
	}
	adminGroup := Group{
		ID:          "grp-org-admin-" + orgID,
		OrgID:       orgID,
		Name:        orgID + "_admins",
		DisplayName: org.DisplayName + " 管理员组",
		Path:        "/" + orgID + "/admins",
		Clearance:   ClearanceConfidential,
		Description: "组织初始化默认管理员组",
	}
	if err := s.Store.UpsertGroup(ctx, &adminGroup); err != nil {
		return nil, err
	}
	pwHash, err := HashPassword(req.AdminPassword)
	if err != nil {
		return nil, err
	}
	admin := User{
		ID:             "usr-org-admin-" + RandomToken(6),
		OrgID:          orgID,
		Username:       adminUser,
		Email:          strings.TrimSpace(req.AdminEmail),
		DisplayName:    firstNonEmpty(req.AdminDisplayName, adminUser),
		Kind:           "USER",
		Status:         UserStatusActive,
		PasswordHash:   pwHash,
		PrimaryGroupID: adminGroup.ID,
		Clearance:      ClearanceConfidential,
		Attributes:     map[string]any{"role": "org_admin", "organization": orgID},
	}
	if err := s.Store.UpsertUser(ctx, &admin); err != nil {
		return nil, err
	}
	_ = s.Store.SetUserGroups(ctx, admin.ID, []string{adminGroup.ID})
	_ = s.Store.AddRoleAssignment(ctx, RoleAssignment{
		RoleID:      orgAdminRole.ID,
		SubjectType: "user",
		SubjectID:   admin.ID,
	})
	_ = s.Store.CreatePermissionGrant(ctx, &PermissionGrant{
		ID:          "grt-org-admin-" + orgID,
		OrgID:       orgID,
		SubjectType: "user",
		SubjectID:   admin.ID,
		ObjectType:  "organization",
		ObjectID:    orgID,
		Relation:    "admin",
		CreatedBy:   actorID,
	})
	for _, ont := range org.AllowedOntologies {
		_ = s.Store.CreatePermissionGrant(ctx, &PermissionGrant{
			ID:          "grt-ont-" + orgID + "-" + ont,
			OrgID:       orgID,
			SubjectType: "group",
			SubjectID:   adminGroup.ID,
			ObjectType:  "ontology",
			ObjectID:    ont,
			Relation:    "owner",
			CreatedBy:   actorID,
		})
	}

	// Ensure default compliance retention policy (>=180 days statutory floor).
	retDays := req.RetentionDays
	if retDays < audit.MinRetentionDays {
		retDays = audit.MinRetentionDays
	}
	if s.Compliance != nil {
		_, _ = s.Compliance.UpsertRetentionPolicy(ctx, AuditRetentionPolicy{
			OrgID:             orgID,
			RetentionDays:     retDays,
			ReadAuditMode:     audit.ModeFromEnv(),
			ArchiveCron:       "30 2 * * *",
			PruneAfterArchive: true,
			UpdatedBy:         actorID,
		})
	}

	receipt := OrganizationLifecycleReceipt{
		ID:            "olr-" + RandomToken(8),
		OrgID:         orgID,
		OrgName:       org.Name,
		Action:        "ONBOARD",
		ActorID:       actorID,
		Justification: firstNonEmpty(req.Justification, "tenant onboarding"),
		ErasedSummary: map[string]int64{"retentionDays": int64(retDays)},
	}
	receipt.ReceiptHash = computeLifecycleReceiptHash(&receipt)
	if err := s.Store.InsertOrganizationLifecycleReceipt(ctx, &receipt); err != nil {
		return nil, err
	}

	s.notifyIAM(ctx, "org_onboarded:"+orgID)
	s.updateOpenFGA(ctx)
	s.audit(ctx, orgID, actorID, "org.onboard", "organization", orgID, "SUCCESS", ip, ua, map[string]any{
		"adminUsername":     admin.Username,
		"allowedOntologies": org.AllowedOntologies,
		"receiptId":         receipt.ID,
	})
	return &OnboardOrganizationResult{
		Organization: org,
		Quota:        quota,
		OrgAdminUser: admin,
		OrgAdminRole: orgAdminRole,
		Receipt:      receipt,
	}, nil
}

// SuspendOrganization freezes an organization immediately: revokes all active sessions and PATs,
// broadcasts NOTIFY iam_events so microservices enforce 403 ORGANIZATION_SUSPENDED within <1s,
// and records an immutable SUSPEND receipt.
func (s *Service) SuspendOrganization(ctx context.Context, orgID, reason, actorID, ip, ua string) (*Organization, *OrganizationLifecycleReceipt, map[string]int, error) {
	if orgID == platformOrgID {
		return nil, nil, nil, errors.New("platform default organization cannot be suspended")
	}
	org, err := s.Store.GetOrganization(ctx, orgID)
	if err != nil {
		return nil, nil, nil, err
	}
	if org.Status == OrgStatusOffboarded {
		return nil, nil, nil, errors.New("offboarded organization cannot be suspended")
	}
	now := time.Now().UTC()
	org.Status = OrgStatusSuspended
	org.SuspendedAt = &now
	org.SuspendedReason = firstNonEmpty(reason, "suspended by platform administrator")
	if err := s.Store.UpsertOrganization(ctx, org); err != nil {
		return nil, nil, nil, err
	}
	sessRevoked, patRevoked, err := s.Store.RevokeOrganizationSessionsAndPATs(ctx, org.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	receipt := OrganizationLifecycleReceipt{
		ID:            "olr-" + RandomToken(8),
		OrgID:         org.ID,
		OrgName:       org.Name,
		Action:        "SUSPEND",
		ActorID:       actorID,
		Justification: org.SuspendedReason,
		ErasedSummary: map[string]int64{
			"revokedSessions": int64(sessRevoked),
			"revokedPats":     int64(patRevoked),
		},
	}
	receipt.ReceiptHash = computeLifecycleReceiptHash(&receipt)
	if err := s.Store.InsertOrganizationLifecycleReceipt(ctx, &receipt); err != nil {
		return nil, nil, nil, err
	}
	s.notifyIAM(ctx, "org_suspended:"+org.ID)
	s.audit(ctx, org.ID, actorID, "org.suspend", "organization", org.ID, "SUCCESS", ip, ua, map[string]any{
		"reason":          org.SuspendedReason,
		"revokedSessions": sessRevoked,
		"revokedPats":     patRevoked,
		"receiptId":       receipt.ID,
	})
	return org, &receipt, map[string]int{"sessions": sessRevoked, "pats": patRevoked}, nil
}

// ResumeOrganization unfreezes a SUSPENDED organization back to ACTIVE.
func (s *Service) ResumeOrganization(ctx context.Context, orgID, justification, actorID, ip, ua string) (*Organization, *OrganizationLifecycleReceipt, error) {
	org, err := s.Store.GetOrganization(ctx, orgID)
	if err != nil {
		return nil, nil, err
	}
	if org.Status == OrgStatusOffboarded {
		return nil, nil, errors.New("offboarded organization cannot be resumed")
	}
	org.Status = OrgStatusActive
	org.SuspendedAt = nil
	org.SuspendedReason = ""
	if err := s.Store.UpsertOrganization(ctx, org); err != nil {
		return nil, nil, err
	}
	receipt := OrganizationLifecycleReceipt{
		ID:            "olr-" + RandomToken(8),
		OrgID:         org.ID,
		OrgName:       org.Name,
		Action:        "RESUME",
		ActorID:       actorID,
		Justification: firstNonEmpty(justification, "resumed by platform administrator"),
	}
	receipt.ReceiptHash = computeLifecycleReceiptHash(&receipt)
	if err := s.Store.InsertOrganizationLifecycleReceipt(ctx, &receipt); err != nil {
		return nil, nil, err
	}
	s.notifyIAM(ctx, "org_resumed:"+org.ID)
	s.audit(ctx, org.ID, actorID, "org.resume", "organization", org.ID, "SUCCESS", ip, ua, map[string]any{"receiptId": receipt.ID})
	return org, &receipt, nil
}

// OffboardOrganization permanently decommissions a tenant organization after mandatory HTTP 428
// justification/confirmation: revokes all credentials, cascades physical erasure of operational
// objects/secrets/attachments/directory records, marks org OFFBOARDED, and writes an immutable
// anonymized compliance receipt. While data is left, it returns an *OffboardIncompleteError instead
// and can be run again.
func (s *Service) OffboardOrganization(ctx context.Context, orgID, justification, actorID, ip, ua string) (*Organization, *OrganizationLifecycleReceipt, error) {
	if orgID == platformOrgID {
		return nil, nil, errors.New("platform default organization cannot be offboarded")
	}
	org, err := s.Store.GetOrganization(ctx, orgID)
	if err != nil {
		return nil, nil, err
	}
	if org.Status == OrgStatusOffboarded {
		return nil, nil, errors.New("organization has already been offboarded")
	}
	ctx = context.WithoutCancel(ctx) // a closed browser must not leave the data half erased
	if _, _, err := s.Store.RevokeOrganizationSessionsAndPATs(ctx, org.ID); err != nil {
		return nil, nil, fmt.Errorf("revoke sessions and access tokens: %w", err)
	}
	erasure := s.Store.EraseOrganizationData(ctx, org.ID)
	if !erasure.Complete() {
		s.notifyIAM(ctx, "org_erasure_incomplete:"+org.ID)
		s.updateOpenFGA(ctx)
		s.audit(ctx, org.ID, actorID, "org.offboard", "organization", org.ID, "FAILED", ip, ua, map[string]any{
			"justification": justification,
			"erased":        erasure.Erased,
			"failed":        erasure.Failed,
		})
		return nil, nil, &OffboardIncompleteError{OrgID: org.ID, Erasure: erasure}
	}
	now := time.Now().UTC()
	org.Status = OrgStatusOffboarded
	org.OffboardedAt = &now
	org.SuspendedAt = &now
	org.SuspendedReason = justification
	org.AllowedOntologies = []string{}
	if err := s.Store.UpsertOrganization(ctx, org); err != nil {
		return nil, nil, err
	}
	receipt := OrganizationLifecycleReceipt{
		ID:            "olr-" + RandomToken(8),
		OrgID:         org.ID,
		OrgName:       org.Name,
		Action:        "OFFBOARD",
		ActorID:       actorID,
		Justification: justification,
		ErasedSummary: erasure.Erased,
	}
	receipt.ReceiptHash = computeLifecycleReceiptHash(&receipt)
	if err := s.Store.InsertOrganizationLifecycleReceipt(ctx, &receipt); err != nil {
		return nil, nil, err
	}
	s.notifyIAM(ctx, "org_offboarded:"+org.ID)
	s.updateOpenFGA(ctx)
	s.audit(ctx, org.ID, actorID, "org.offboard", "organization", org.ID, "SUCCESS", ip, ua, map[string]any{
		"justification": justification,
		"erasedSummary": erasure.Erased,
		"receiptId":     receipt.ID,
		"receiptHash":   receipt.ReceiptHash,
	})
	return org, &receipt, nil
}

// ---------- HTTP Handlers for Multi-Tenant Lifecycle & Quota Governance ----------

func (h *Handler) handleOnboardOrg(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req OnboardOrganizationRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	res, err := h.Svc.OnboardOrganization(r.Context(), req, cc.Identity.User.Username, clientIP(r), r.UserAgent())
	if err != nil {
		writeErr(w, http.StatusBadRequest, firstNonEmpty(refusedNameCode(err), "ORG_ONBOARD_FAILED"), err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (h *Handler) handleSuspendOrg(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := chi.URLParam(r, "id")
	var body struct {
		Reason        string `json:"reason"`
		Justification string `json:"justification"`
	}
	_ = decodeJSON(r, &body)
	reason := firstNonEmpty(body.Reason, body.Justification)
	org, receipt, revoked, err := h.Svc.SuspendOrganization(r.Context(), orgID, reason, cc.Identity.User.Username, clientIP(r), r.UserAgent())
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "ORG_NOT_FOUND", err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, "ORG_SUSPEND_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"organization": org,
		"receipt":      receipt,
		"revoked":      revoked,
	})
}

func (h *Handler) handleResumeOrg(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := chi.URLParam(r, "id")
	var body struct {
		Justification string `json:"justification"`
	}
	_ = decodeJSON(r, &body)
	org, receipt, err := h.Svc.ResumeOrganization(r.Context(), orgID, body.Justification, cc.Identity.User.Username, clientIP(r), r.UserAgent())
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "ORG_NOT_FOUND", err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, "ORG_RESUME_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"organization": org,
		"receipt":      receipt,
	})
}

func (h *Handler) handleOffboardOrg(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := chi.URLParam(r, "id")
	var body struct {
		ConfirmOrgID  string `json:"confirmOrgId"`
		Justification string `json:"justification"`
	}
	_ = decodeJSON(r, &body)
	justification := strings.TrimSpace(firstNonEmpty(body.Justification, r.Header.Get("X-Checkpoint-Justification")))
	if justification == "" || strings.TrimSpace(body.ConfirmOrgID) != orgID {
		writeErr(w, http.StatusPreconditionRequired, "PRECONDITION_REQUIRED",
			"offboarding an organization requires HTTP 428 confirmation with matching confirmOrgId and non-empty justification")
		return
	}
	org, receipt, err := h.Svc.OffboardOrganization(r.Context(), orgID, justification, cc.Identity.User.Username, clientIP(r), r.UserAgent())
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "ORG_NOT_FOUND", err.Error())
			return
		}
		var incomplete *OffboardIncompleteError
		if errors.As(err, &incomplete) {
			writeErrDetails(w, http.StatusInternalServerError, "ORG_OFFBOARD_INCOMPLETE", err.Error(), incomplete.Erasure)
			return
		}
		writeErr(w, http.StatusBadRequest, "ORG_OFFBOARD_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"organization": org,
		"receipt":      receipt,
	})
}

func (h *Handler) handleGetOrgQuota(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := chi.URLParam(r, "id")
	if !requireOrg(w, cc, orgID) {
		return
	}
	usage, err := h.Svc.Store.MeasureOrganizationUsage(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "QUOTA_ERROR", err.Error())
		return
	}
	warnings := computeQuotaWarnings(usage)
	writeJSON(w, http.StatusOK, map[string]any{
		"quota":    usage.Quota,
		"usage":    usage,
		"warnings": warnings,
	})
}

func (h *Handler) handleUpsertOrgQuota(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := chi.URLParam(r, "id")
	if _, err := h.Svc.Store.GetOrganization(r.Context(), orgID); err != nil {
		writeErr(w, http.StatusNotFound, "ORG_NOT_FOUND", "organization not found")
		return
	}
	var q OrganizationQuota
	if err := decodeJSON(r, &q); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	q.OrgID = orgID
	q.UpdatedBy = cc.Identity.User.Username
	if q.MaxObjects < 0 || q.MaxStorageBytes < 0 || q.MaxAPIQPS < 0 || q.MaxUsers < 0 || q.MaxDailyLLMCostCny < 0 {
		writeErr(w, http.StatusBadRequest, "INVALID_QUOTA", "quota limits must be non-negative (0 means unlimited)")
		return
	}
	if q.WarnThresholdPct <= 0 || q.WarnThresholdPct > 100 {
		q.WarnThresholdPct = 80
	}
	if err := h.Svc.Store.UpsertOrganizationQuota(r.Context(), &q); err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "org_quota_updated:"+orgID)
	h.Svc.audit(r.Context(), orgID, cc.Identity.User.Username, "org.quota_update", "organization", orgID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"maxObjects":         q.MaxObjects,
		"maxStorageBytes":    q.MaxStorageBytes,
		"maxApiQps":          q.MaxAPIQPS,
		"maxUsers":           q.MaxUsers,
		"maxDailyLlmCostCny": q.MaxDailyLLMCostCny,
	})
	writeJSON(w, http.StatusOK, map[string]any{"quota": q})
}

func (h *Handler) handleListOrgLifecycleReceipts(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID := chi.URLParam(r, "id")
	if orgID != "" && !requireOrg(w, cc, orgID) {
		return
	}
	if orgID == "" && !isSuperPlatformAdmin(cc) {
		orgID = cc.Identity.User.OrgID
	}
	list, err := h.Svc.Store.ListOrganizationLifecycleReceipts(r.Context(), orgID, 50)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	if list == nil {
		list = []OrganizationLifecycleReceipt{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"receipts": list})
}

func computeQuotaWarnings(u *OrganizationUsage) []string {
	if u == nil {
		return nil
	}
	pct := float64(u.Quota.WarnThresholdPct) / 100.0
	if pct <= 0 {
		pct = 0.8
	}
	var out []string
	if u.Quota.MaxObjects > 0 && float64(u.Objects) >= float64(u.Quota.MaxObjects)*pct {
		out = append(out, "objects")
	}
	if u.Quota.MaxStorageBytes > 0 && float64(u.StorageBytes) >= float64(u.Quota.MaxStorageBytes)*pct {
		out = append(out, "storageBytes")
	}
	if u.Quota.MaxUsers > 0 && float64(u.Users) >= float64(u.Quota.MaxUsers)*pct {
		out = append(out, "users")
	}
	if u.Quota.MaxDailyLLMCostCny > 0 && u.DailyLLMCostCny >= u.Quota.MaxDailyLLMCostCny*pct {
		out = append(out, "dailyLlmCostCny")
	}
	return out
}

// enforceOrgUserQuota checks MaxUsers before creating a new user in orgID.
func (h *Handler) enforceOrgUserQuota(w http.ResponseWriter, r *http.Request, orgID string) bool {
	quota, err := h.Svc.Store.GetOrganizationQuota(r.Context(), orgID)
	var users int64
	if err == nil && quota.MaxUsers > 0 {
		users, err = h.Svc.Store.CountOrganizationUsers(r.Context(), orgID)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "QUOTA_ERROR", err.Error())
		return false
	}
	if quota.MaxUsers > 0 && users >= int64(quota.MaxUsers) {
		writeErr(w, http.StatusPaymentRequired, "TENANT_QUOTA_EXCEEDED",
			fmt.Sprintf("organization %q reached maxUsers quota (%d/%d)", orgID, users, quota.MaxUsers))
		return false
	}
	return true
}

// ensureRoleOrgAdminIncluded makes sure OpenFGA tuples grant organization#admin for org_admin role.
func orgAdminRoleTuples(roles []Role) []authz.Tuple {
	var out []authz.Tuple
	for _, r := range roles {
		if r.Name == "org_admin" && r.OrgID != "" {
			out = append(out, authz.Tuple{
				User:     "role:" + r.Name + "#assignee",
				Relation: "admin",
				Object:   "organization:" + r.OrgID,
			})
		}
	}
	return out
}

// containsAnyStr reports whether any element of needles is present in haystack.
func containsAnyStr(haystack, needles []string) bool {
	for _, n := range needles {
		if slices.Contains(haystack, n) {
			return true
		}
	}
	return false
}
