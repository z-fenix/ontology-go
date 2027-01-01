package iam

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/authz"
	platformi18n "github.com/acme/ontology/internal/platform/i18n"
)

//go:embed ui/*
var hostedUI embed.FS

// Handler mounts all OIDC/OAuth2, Hosted SSO/Account UI, Federation, and IAM Admin routes.
type Handler struct {
	Svc     *Service
	Rollout ConsoleRollout
}

// NewHandler creates an HTTP Handler for svc.
func NewHandler(svc *Service) *Handler {
	return &Handler{Svc: svc}
}

// Routes builds the complete chi.Router for iam-service.
func (h *Handler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(h.behindTrustedProxies)
	r.Use(localeMiddleware)
	r.Use(responseHeaderMiddleware)
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "issuer": h.Svc.Issuer})
	})

	// OIDC & OAuth 2.0 protocol endpoints
	r.Get("/.well-known/openid-configuration", h.handleDiscovery)
	r.Get("/.well-known/jwks.json", h.handleJWKS)
	r.Get("/oauth/authorize", h.handleAuthorize)
	r.Post("/oauth/token", h.handleToken)
	r.Post("/oauth/device_authorization", h.handleDeviceAuthorization)
	r.Post("/oauth/revoke", h.handleRevoke)
	r.Post("/oauth/introspect", h.handleIntrospect)
	r.Get("/oauth/userinfo", h.handleUserInfo)
	r.Get("/oauth/logout", h.handleLogout)
	r.Post("/oauth/logout", h.handleLogout)

	// Hosted SSO, Consent, Device Flow & Self-Service Account UI (go:embed)
	r.Get("/", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/account", http.StatusFound) })
	r.Get("/login", h.serveHostedUI)
	r.Get("/authorize", h.serveHostedUI)
	r.Get("/device", h.serveHostedUI)
	r.Get("/account", h.serveHostedUI)

	// External IdP federation flows (OIDC/OAuth2 + standard SAML 2.0 SP)
	r.Get("/auth/federation/{providerId}/start", h.handleFederationStart)
	r.Get("/auth/federation/{providerId}/callback", h.handleFederationCallback)
	for _, prefix := range []string{"/saml", "/iam/saml"} {
		r.Get(prefix+"/{providerId}/metadata", h.handleSAMLMetadata)
		r.Get(prefix+"/{providerId}/login", h.handleSAMLLogin)
		r.Post(prefix+"/{providerId}/acs", h.handleSAMLACS)
		r.Get(prefix+"/{providerId}/slo", h.handleSAMLSLO)
		r.Post(prefix+"/{providerId}/slo", h.handleSAMLSLO)
	}

	// Standard RFC 7643 / RFC 7644 SCIM 2.0 Directory Sync endpoints
	h.mountSCIMRoutes(r)

	// IAM REST APIs
	r.Route("/api/v1/iam", func(r chi.Router) {
		// Public auth endpoints (used by Hosted SSO UI & Web login)
		r.Get("/public/config", h.handlePublicConfig)
		r.Get("/providers/discover", h.handleDiscoverProviders)
		r.Post("/providers/discover", h.handleDiscoverProviders)
		r.Post("/auth/login", h.handleSessionLogin)
		r.Post("/auth/ldap-login", h.handleLDAPLogin)
		r.Post("/auth/mfa/enroll", h.handleRequiredMFAEnroll)
		r.Post("/auth/mfa/confirm", h.handleRequiredMFAConfirm)
		r.Post("/auth/demo-login", h.handleDemoLogin)
		r.Post("/auth/logout", h.handleLogout)

		// Approval of OAuth authorization requests in the hosted UI (browser session only)
		r.Get("/oauth/consent", h.handleConsentDetails)
		r.Post("/oauth/consent", h.handleApproveConsent)

		// Runtime policy & PAT verification (consumed by platform microservices)
		r.Get("/runtime-policy", h.requireService(h.handleRuntimePolicy))
		r.Post("/verify-pat", h.requireService(h.handleVerifyPAT))
		r.Post("/approval-token", h.requireService(h.handleApprovalToken))
		r.Post("/automation-token", h.requireService(h.handleAutomationToken))
		r.Post("/compute-module-token", h.requireService(h.handleComputeModuleToken))

		// Authenticated user self-service & authorization evaluation
		r.Get("/me", h.requireAuth(h.handleMe))
		r.Get("/my-permissions", h.requireAuth(h.handleMyPermissions))
		r.Post("/check", h.requireAuth(h.handleCheckPermission))
		r.Post("/account/password", h.requireAuth(h.handleChangePassword))
		r.Post("/account/mfa/enroll", h.requireAuth(h.handleMFAEnroll))
		r.Post("/account/mfa/confirm", h.requireAuth(h.handleMFAConfirm))
		r.Post("/account/mfa/disable", h.requireAuth(h.handleMFADisable))
		r.Get("/account/sessions", h.requireAuth(h.handleListMySessions))
		r.Delete("/account/sessions/{sessionId}", h.requireAuth(h.handleRevokeMySession))
		r.Get("/account/pats", h.requireAuth(h.handleListMyPATs))
		r.Post("/account/pats", h.requireAuth(h.handleCreateMyPAT))
		r.Delete("/account/pats/{patId}", h.requireAuth(h.handleRevokeMyPAT))
		r.Get("/account/identities", h.requireAuth(h.handleListMyIdentities))
		r.Post("/account/identities/{providerId}/link", h.requireAuth(h.handleLinkMyIdentity))
		r.Post("/device/decision", h.requireAuth(h.handleDeviceDecision))

		// Audited impersonation / quick persona token switch (sys_admin OR demo-mode org)
		r.Post("/impersonate", h.requireAuth(h.handleImpersonate))

		// Admin management routes (protected by IsPlatformAdmin / OpenFGA organization#admin or resource:iam_admin#grant).
		// Administrators of the platform organization administer every organization, others only their own.
		r.Get("/organizations", h.requireAdmin(h.handleListOrgs))
		r.Post("/organizations", h.requirePlatformOrgAdmin(h.handleUpsertOrg))
		r.Post("/organizations/onboard", h.requirePlatformOrgAdmin(h.handleOnboardOrg))
		r.Get("/organizations/lifecycle-receipts", h.requireAdmin(h.handleListOrgLifecycleReceipts))
		r.Put("/organizations/{id}", h.requireAdmin(h.handleUpsertOrg))
		r.Delete("/organizations/{id}", h.requirePlatformOrgAdmin(h.handleDeleteOrg))
		r.Post("/organizations/{id}/suspend", h.requirePlatformOrgAdmin(h.handleSuspendOrg))
		r.Post("/organizations/{id}/resume", h.requirePlatformOrgAdmin(h.handleResumeOrg))
		r.Post("/organizations/{id}/offboard", h.requirePlatformOrgAdmin(h.handleOffboardOrg))
		r.Get("/organizations/{id}/quota", h.requireAdmin(h.handleGetOrgQuota))
		r.Put("/organizations/{id}/quota", h.requirePlatformOrgAdmin(h.handleUpsertOrgQuota))
		r.Get("/organizations/{id}/lifecycle-receipts", h.requireAdmin(h.handleListOrgLifecycleReceipts))

		r.Get("/groups", h.requireAuth(h.handleListGroups))
		r.Post("/groups", h.requireAdmin(h.handleUpsertGroup))
		r.Put("/groups/{id}", h.requireAdmin(h.handleUpsertGroup))
		r.Delete("/groups/{id}", h.requireAdmin(h.handleDeleteGroup))
		r.Post("/groups/{id}/members", h.requireAdmin(h.handleAddGroupMember))

		r.Get("/users", h.requireAuth(h.handleListUsers))
		r.Post("/users", h.requireAdmin(h.handleCreateOrUpdateUser))
		r.Put("/users/{id}", h.requireAdmin(h.handleCreateOrUpdateUser))
		r.Delete("/users/{id}", h.requireAdmin(h.handleDeleteUser))
		r.Post("/users/{id}/reset-password", h.requireAdmin(h.handleAdminResetPassword))
		r.Post("/users/{id}/unlock", h.requireAdmin(h.handleAdminUnlockUser))

		r.Get("/roles", h.requireAuth(h.handleListRoles))
		r.Post("/roles", h.requireAdmin(h.handleUpsertRole))
		r.Put("/roles/{id}", h.requireAdmin(h.handleUpsertRole))
		r.Delete("/roles/{id}", h.requireAdmin(h.handleDeleteRole))
		r.Get("/roles/{id}/assignments", h.requireAdmin(h.handleListRoleAssignments))
		r.Post("/roles/{id}/assignments", h.requireAdmin(h.handleAddRoleAssignment))
		r.Delete("/roles/{id}/assignments", h.requireAdmin(h.handleRemoveRoleAssignment))

		r.Get("/grants", h.requireAdmin(h.handleListGrants))
		r.Post("/grants", h.requireAdmin(h.handleCreateGrant))
		r.Post("/grants/sweep-expired", h.requireAdmin(h.handleSweepExpiredGrants))
		r.Delete("/grants/{id}", h.requireAdmin(h.handleDeleteGrant))

		// Periodic Access Recertification Campaigns
		r.Get("/access-reviews/campaigns", h.requireAdmin(h.handleListAccessReviewCampaigns))
		r.Post("/access-reviews/campaigns", h.requireAdmin(h.handleCreateAccessReviewCampaign))
		r.Get("/access-reviews/campaigns/{id}", h.requireAdmin(h.handleGetAccessReviewCampaign))
		r.Post("/access-reviews/campaigns/{id}/items/{itemId}/decide", h.requireAdmin(h.handleDecideAccessReviewItem))
		r.Post("/access-reviews/campaigns/{id}/seal", h.requireAdmin(h.handleSealAccessReviewCampaign))

		// Multi-dimensional CBAC Markings management
		r.Get("/markings", h.requireAuth(h.handleListMarkings))
		r.Post("/markings", h.requireAdmin(h.handleUpsertMarking))
		r.Get("/markings/declassify-grants", h.requireAdmin(h.handleListDeclassifyGrants))
		r.Post("/markings/declassify-grants", h.requireAdmin(h.handleCreateDeclassifyGrant))
		r.Delete("/markings/declassify-grants/{id}", h.requireAdmin(h.handleDeleteDeclassifyGrant))
		r.Put("/markings/{id}", h.requireAdmin(h.handleUpsertMarking))
		r.Delete("/markings/{id}", h.requireAdmin(h.handleDeleteMarking))
		r.Get("/markings/{id}/assignments", h.requireAdmin(h.handleListMarkingAssignments))
		r.Post("/markings/{id}/assignments", h.requireAdmin(h.handleAddMarkingAssignment))
		r.Delete("/markings/{id}/assignments", h.requireAdmin(h.handleRemoveMarkingAssignment))

		r.Get("/applications", h.requireAdmin(h.handleListApps))
		r.Post("/applications", h.requireAdmin(h.handleUpsertApp))
		r.Put("/applications/{id}", h.requireAdmin(h.handleUpsertApp))
		r.Delete("/applications/{id}", h.requireAdmin(h.handleDeleteApp))

		r.Get("/keys", h.requirePlatformOrgAdmin(h.handleListKeys))
		r.Post("/keys/rotate", h.requirePlatformOrgAdmin(h.handleRotateKey))

		r.Get("/sessions", h.requireAdmin(h.handleListAllSessions))
		r.Delete("/sessions/{id}", h.requireAdmin(h.handleAdminRevokeSession))

		r.Get("/pats", h.requireAdmin(h.handleListAllPATs))
		r.Delete("/pats/{id}", h.requireAdmin(h.handleAdminRevokePAT))

		r.Get("/providers/templates", h.requireAdmin(h.handleProviderTemplates))
		r.Get("/providers", h.requireAdmin(h.handleListProviders))
		r.Post("/providers", h.requireAdmin(h.handleUpsertProvider))
		r.Put("/providers/{id}", h.requireAdmin(h.handleUpsertProvider))
		r.Delete("/providers/{id}", h.requireAdmin(h.handleDeleteProvider))
		r.Get("/providers/{id}/identities", h.requireAdmin(h.handleListProviderIdentities))
		r.Post("/providers/{id}/identities", h.requireAdmin(h.handleLinkProviderIdentity))
		r.Delete("/providers/{id}/identities", h.requireAdmin(h.handleUnlinkProviderIdentity))
		r.Post("/providers/{id}/test", h.requireAdmin(h.handleTestProvider))
		r.Post("/providers/{id}/sync", h.requireAdmin(h.handleSyncProvider))
		r.Post("/providers/{id}/saml/import-metadata", h.requireAdmin(h.handleImportSAMLMetadata))
		r.Post("/scim/sync", h.requireAdmin(h.handleSCIMSync))
		r.Get("/scim/tokens", h.requireAdmin(h.handleListSCIMTokens))
		r.Post("/scim/tokens", h.requireAdmin(h.handleCreateSCIMToken))
		r.Delete("/scim/tokens/{id}", h.requireAdmin(h.handleRevokeSCIMToken))

		r.Get("/audit-logs", h.requireAdmin(h.handleListAuditLogs))

		// Enterprise Compliance Center: Checkpoints Justification Audit, JIT Elevation, Watermarked ZIP Export
		r.Get("/compliance/checkpoints/policies", h.requireAuth(h.handleListCheckpointPolicies))
		r.Post("/compliance/checkpoints/policies", h.requireAdmin(h.handleUpsertCheckpointPolicy))
		r.Delete("/compliance/checkpoints/policies/{id}", h.requireAdmin(h.handleDeleteCheckpointPolicy))
		r.Post("/compliance/checkpoints/verify", h.requireAuth(h.handleVerifyCheckpoint))
		r.Get("/compliance/checkpoints/events", h.requireAuth(h.handleListCheckpointEvents))

		r.Get("/compliance/jit", h.requireAuth(h.handleListJITElevations))
		r.Get("/compliance/jit/active", h.requireAuth(h.handleListActiveJIT))
		r.Post("/compliance/jit", h.requireAuth(h.handleCreateJITElevation))
		r.Post("/jit", h.requireAuth(h.handleCreateJITElevation))
		r.Post("/compliance/jit/{id}/decide", h.requireAdmin(h.handleDecideJITElevation))
		r.Post("/compliance/jit/{id}/revoke", h.requireAuth(h.handleRevokeJITElevation))

		r.Post("/compliance/export", h.requireAdmin(h.handleExportComplianceBundle))
		r.Get("/compliance/read-audits", h.requireAdmin(h.handleListReadAudits))
		r.Get("/compliance/integrity", h.requireAdmin(h.handleVerifyAuditIntegrity))
		r.Get("/compliance/crypto-profile", h.requireAuth(h.handleGetCryptoProfile))
		r.Get("/compliance/retention", h.requireAdmin(h.handleGetRetentionPolicy))
		r.Put("/compliance/retention", h.requireAdmin(h.handleUpsertRetentionPolicy))
		r.Post("/compliance/retention/purge", h.requireAdmin(h.handlePurgeExpiredAudits))
		r.Get("/compliance/archive/receipts", h.requireAdmin(h.handleListArchiveReceipts))
		r.Post("/compliance/archive/run", h.requireAdmin(h.handleRunColdArchive))
		r.Get("/compliance/archive/receipts/{id}/download", h.requireAdmin(h.handleDownloadArchiveReceipt))
		r.Get("/compliance/erasure/receipts", h.requireAdmin(h.handleListErasureReceipts))
		r.Post("/compliance/erasure/users/{userId}", h.requireAdmin(h.handleEraseUser))
		r.Get("/compliance/siem-sinks", h.requireAdmin(h.handleListSIEMSinks))
		r.Post("/compliance/siem-sinks", h.requireAdmin(h.handleCreateSIEMSink))
		r.Put("/compliance/siem-sinks/{id}", h.requireAdmin(h.handleUpdateSIEMSink))
		r.Delete("/compliance/siem-sinks/{id}", h.requireAdmin(h.handleDeleteSIEMSink))
		r.Post("/compliance/siem-sinks/{id}/test", h.requireAdmin(h.handleTestSIEMSink))

		// Four-Eyes Security Configuration Governance & Zero-Side-Effect Access What-If Simulator
		r.Get("/security/governance/policy", h.requireAuth(h.handleGetSecurityGovernancePolicy))
		r.Put("/security/governance/policy", h.requireAdmin(h.handleUpdateSecurityGovernancePolicy))
		r.Get("/security/change-requests", h.requireAdmin(h.handleListSecurityChangeRequests))
		r.Post("/security/change-requests", h.requireAdmin(h.handleSubmitSecurityChangeRequest))
		r.Post("/security/change-requests/{id}/decide", h.requireAdmin(h.handleDecideSecurityChangeRequest))
		r.Post("/security/change-requests/{id}/cancel", h.requireAdmin(h.handleCancelSecurityChangeRequest))
		r.Post("/access/simulate", h.requireAdmin(h.handleSimulateAccessImpact))

		// Palantir Cipher Column-Level Encryption/Decryption Licenses (Four-Eyes Governed)
		r.Get("/cipher/licenses", h.requireAdmin(h.handleListCipherLicenses))
		r.Post("/cipher/licenses", h.requireAdmin(h.handleGrantCipherLicense))
		r.Delete("/cipher/licenses/{id}", h.requireAdmin(h.handleRevokeCipherLicense))

		// Purpose-Based Access Control (PBAC) catalog & time-bounded grants
		r.Get("/purposes", h.requireAuth(h.handleListAccessPurposes))
		r.Get("/purposes/my", h.requireAuth(h.handleGetMyAccessPurposes))
		r.Post("/purposes", h.requireAdmin(h.handleUpsertAccessPurpose))
		r.Put("/purposes/{code}", h.requireAdmin(h.handleUpsertAccessPurpose))
		r.Delete("/purposes/{code}", h.requireAdmin(h.handleDeleteAccessPurpose))
		r.Get("/purpose-grants", h.requireAdmin(h.handleListPurposeGrants))
		r.Post("/purpose-grants", h.requireAdmin(h.handleCreatePurposeGrant))
		r.Delete("/purpose-grants/{id}", h.requireAdmin(h.handleRevokePurposeGrant))

		// Break-Glass Emergency Access Sessions & Mandatory Post-Incident Review
		r.Get("/emergency-access", h.requireAuth(h.handleListEmergencySessions))
		r.Post("/emergency-access/activate", h.requireAuth(h.handleActivateEmergencyAccess))
		r.Get("/emergency-access/{id}", h.requireAuth(h.handleGetEmergencySession))
		r.Post("/emergency-access/{id}/revoke", h.requireAuth(h.handleRevokeEmergencyAccess))
		r.Post("/emergency-access/{id}/review", h.requireAdmin(h.handleReviewEmergencyAccess))

		// Service accounts that the functions of an ontology may read as
		r.Get("/service-principal-grants", h.requireAdmin(h.handleListServicePrincipalGrants))
		r.Post("/service-principal-grants", h.requireAdmin(h.handleGrantServicePrincipal))
		r.Delete("/service-principal-grants/{id}", h.requireAdmin(h.handleRevokeServicePrincipalGrant))

		// Unified Pure-OpenFGA Console, Tuple Manager & Permission Debugger
		r.Post("/fga/sync", h.requirePlatformOrgAdmin(h.handleFGASync))
		r.Get("/fga/model", h.requirePlatformOrgAdmin(h.handleFGAModel))
		r.Get("/fga/tuples", h.requirePlatformOrgAdmin(h.handleFGAReadTuples))
		r.Get("/fga/tuples/unrecorded", h.requirePlatformOrgAdmin(h.handleFGAUnrecordedTuples))
		r.Get("/fga/tuples/outstanding", h.requirePlatformOrgAdmin(h.handleFGAOutstandingTuples))
		r.Post("/fga/tuples", h.requirePlatformOrgAdmin(h.handleFGAWriteTuples))
		r.Delete("/fga/tuples", h.requirePlatformOrgAdmin(h.handleFGADeleteTuples))
		r.Post("/fga/debug", h.requirePlatformOrgAdmin(h.handleFGADebug))
	})

	return r
}

func (h *Handler) serveHostedUI(w http.ResponseWriter, _ *http.Request) {
	b, err := hostedUI.ReadFile("ui/index.html")
	if err != nil {
		http.Error(w, "hosted UI not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// These pages approve sign-ins and consent, so no other site may frame them.
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

func (h *Handler) issuerFor(r *http.Request) string {
	if h.Svc.Issuer != "" {
		return h.Svc.Issuer
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

type callerKey struct{}

type callerCtx struct {
	Claims   map[string]any
	Identity *ResolvedIdentity
}

func (h *Handler) sessionIdentity(r *http.Request) *ResolvedIdentity {
	c, err := r.Cookie(ssoCookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	sess, err := h.Svc.Store.GetSession(r.Context(), c.Value)
	if err != nil || sess.RevokedAt != nil || time.Now().After(sess.ExpiresAt) {
		return nil
	}
	res, err := h.Svc.ResolveIdentity(r.Context(), sess.UserID)
	if err != nil || res.User.Status != UserStatusActive {
		return nil
	}
	return res
}

func (h *Handler) callerIdentity(r *http.Request) (map[string]any, *ResolvedIdentity, bool) {
	if authHdr := strings.TrimSpace(r.Header.Get("Authorization")); authHdr != "" {
		if scheme, tok, ok := strings.Cut(authHdr, " "); ok && strings.EqualFold(scheme, "Bearer") && strings.TrimSpace(tok) != "" {
			claims, res, err := h.Svc.VerifyToken(r.Context(), tok)
			if err == nil && res != nil {
				return claims, res, true
			}
			return nil, nil, false
		}
	}
	if res := h.sessionIdentity(r); res != nil {
		return map[string]any{"sub": res.User.Username, "uid": res.User.ID}, res, true
	}
	return nil, nil, false
}

func (h *Handler) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		claims, res, ok := h.callerIdentity(r)
		if !ok {
			writeErr(w, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required")
			return
		}
		ctx := context.WithValue(r.Context(), callerKey{}, &callerCtx{Claims: claims, Identity: res})
		next(w, r.WithContext(ctx))
	}
}

func (h *Handler) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !h.isAdmin(r.Context()) {
			writeErr(w, http.StatusForbidden, "IAM_ADMIN_REQUIRED", "platform admin role or OpenFGA organization#admin / resource:iam_admin#grant required, and the scope iam:admin for tokens")
			return
		}
		next(w, r)
	})
}

func callerFrom(ctx context.Context) *callerCtx {
	c, _ := ctx.Value(callerKey{}).(*callerCtx)
	return c
}

func (h *Handler) setBrowserSessionCookie(w http.ResponseWriter, r *http.Request, res *ResolvedIdentity, impersonator string) (string, error) {
	ttl := 8 * time.Hour
	sess := &Session{
		ID:             "sso-" + RandomToken(16),
		UserID:         res.User.ID,
		OrgID:          res.User.OrgID,
		ClientID:       "iam-hosted-sso",
		TokenFamilyID:  "sso-" + RandomToken(8),
		Scopes:         []string{"openid", "profile", "email", "groups", "ontology:read", "ontology:write"},
		ImpersonatorID: impersonator,
		UserAgent:      r.UserAgent(),
		IPAddr:         clientIP(r),
		ExpiresAt:      time.Now().UTC().Add(ttl),
	}
	if err := h.Svc.Store.CreateSession(r.Context(), sess); err != nil {
		return "", err
	}
	http.SetCookie(w, h.sessionCookie(r, sess.ID, int(ttl.Seconds())))
	return sess.ID, nil
}

// sessionCookie builds the browser session cookie. It is marked Secure whenever browsers reach the service
// over HTTPS; a plain-HTTP development issuer would otherwise lose its cookie.
func (h *Handler) sessionCookie(r *http.Request, value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     ssoCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   strings.HasPrefix(h.issuerFor(r), "https://") || r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteLaxMode,
	}
}

// writeSignInErr answers a failed password or directory login and reports whether it knew the error.
func writeSignInErr(w http.ResponseWriter, err error) bool {
	var enroll *MFAEnrollmentRequiredError
	switch {
	case errors.As(err, &enroll):
		writeJSON(w, http.StatusUnauthorized, map[string]any{"errorCode": "MFA_ENROLLMENT_REQUIRED", "message": err.Error(), "enrollmentTicket": enroll.Ticket})
	case errors.Is(err, ErrMFARequired):
		writeErr(w, http.StatusUnauthorized, "MFA_REQUIRED", err.Error())
	case errors.Is(err, ErrInvalidMFA):
		writeErr(w, http.StatusUnauthorized, "INVALID_MFA_CODE", err.Error())
	case errors.Is(err, ErrAccountLocked):
		writeErr(w, http.StatusLocked, "ACCOUNT_LOCKED", err.Error())
	case errors.Is(err, ErrAccountDisabled):
		writeErr(w, http.StatusForbidden, "ACCOUNT_DISABLED", err.Error())
	case errors.Is(err, ErrOrgSuspended):
		writeErr(w, http.StatusForbidden, "ORGANIZATION_SUSPENDED", err.Error())
	case errors.Is(err, ErrFederationLinkRequired):
		writeErr(w, http.StatusConflict, "FEDERATION_LINK_REQUIRED", err.Error())
	case refusedNameCode(err) != "":
		writeErr(w, http.StatusForbidden, refusedNameCode(err), err.Error())
	default:
		return false
	}
	return true
}

// ---------- Public Auth & Hosted SSO Endpoints ----------

func (h *Handler) handlePublicConfig(w http.ResponseWriter, r *http.Request) {
	org, _ := h.Svc.Store.GetOrganization(r.Context(), "default")
	demoAllowed := h.Svc.demoLoginAllowed(org)
	providers, _ := h.Svc.Store.ListIdentityProviders(r.Context(), "default")
	var pubProviders []map[string]any
	for _, p := range providers {
		if !p.Enabled {
			continue
		}
		pubProviders = append(pubProviders, map[string]any{
			"id":           p.ID,
			"name":         p.Name,
			"displayName":  p.DisplayName,
			"providerType": p.ProviderType,
		})
	}
	var demoUsers []map[string]any
	if demoAllowed {
		users, _ := h.Svc.Store.ListUsers(r.Context(), "default")
		for _, u := range users {
			if u.Status != UserStatusActive || u.Kind != "USER" {
				continue
			}
			res, err := h.Svc.ResolveIdentity(r.Context(), u.ID)
			if err != nil {
				continue
			}
			demoUsers = append(demoUsers, map[string]any{
				"username":    u.Username,
				"displayName": u.DisplayName,
				"email":       u.Email,
				"groups":      res.EffectiveGroups,
				"roles":       res.Roles,
				"clearance":   res.EffectiveClearance,
				"markings":    res.EffectiveMarkings,
				"orgId":       u.OrgID,
			})
		}
	}
	apps, _ := h.Svc.Store.ListApplications(r.Context(), "default")
	var portalApps []map[string]any
	for _, a := range apps {
		if a.Enabled && a.HomepageURL != "" {
			portalApps = append(portalApps, map[string]any{
				"clientId":    a.ClientID,
				"displayName": a.DisplayName,
				"description": a.Description,
				"homepageUrl": a.HomepageURL,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer": h.issuerFor(r),
		"orgName": func() string {
			if org != nil {
				return org.DisplayName
			}
			return "Ontology IAM"
		}(),
		"demoLoginEnabled": demoAllowed,
		"demoUsers":        demoUsers,
		"providers":        pubProviders,
		"applications":     portalApps,
		"useNewLoginPage":  h.Rollout.UseNewLoginPage(),
	})
}

func (h *Handler) handleSessionLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		MFACode  string `json:"mfaCode"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	res, err := h.Svc.AuthenticateUser(r.Context(), req.Username, req.Password, req.MFACode, clientIP(r), r.UserAgent())
	if err != nil {
		if !writeSignInErr(w, err) {
			writeErr(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", err.Error())
		}
		return
	}
	if _, err := h.setBrowserSessionCookie(w, r, res, ""); err != nil {
		writeErr(w, http.StatusInternalServerError, "SESSION_ERROR", err.Error())
		return
	}
	tok, err := h.Svc.IssueTokens(r.Context(), res, IssueOptions{
		ClientID:     "ontology-console",
		IssueRefresh: true,
		IPAddr:       clientIP(r),
		UserAgent:    r.UserAgent(),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "TOKEN_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": res.User, "tokens": tok})
}

func (h *Handler) handleLDAPLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProviderID string `json:"providerId"`
		Username   string `json:"username"`
		Password   string `json:"password"`
		MFACode    string `json:"mfaCode"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	res, err := h.Svc.AuthenticateLDAP(r.Context(), req.ProviderID, req.Username, req.Password, req.MFACode, clientIP(r), r.UserAgent())
	if err != nil {
		if !writeSignInErr(w, err) {
			writeErr(w, http.StatusUnauthorized, "LDAP_AUTH_FAILED", err.Error())
		}
		return
	}
	_, _ = h.setBrowserSessionCookie(w, r, res, "")
	tok, err := h.Svc.IssueTokens(r.Context(), res, IssueOptions{ClientID: "ontology-console", IssueRefresh: true, IPAddr: clientIP(r), UserAgent: r.UserAgent()})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "TOKEN_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": res.User, "tokens": tok})
}

func (h *Handler) handleDemoLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		ClientID string `json:"clientId"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if !h.Svc.DemoEnabled {
		writeErr(w, http.StatusForbidden, "DEMO_LOGIN_DISABLED", "demo quick-login is disabled on this deployment")
		return
	}
	u, err := h.Svc.Store.GetUserByUsername(r.Context(), strings.TrimSpace(req.Username))
	if err != nil || u.Status != UserStatusActive {
		writeErr(w, http.StatusNotFound, "USER_NOT_FOUND", "active demo user not found")
		return
	}
	if org, _ := h.Svc.Store.GetOrganization(r.Context(), u.OrgID); org != nil && org.Status != "" && org.Status != OrgStatusActive {
		writeErr(w, http.StatusForbidden, "ORGANIZATION_SUSPENDED", "organization is suspended or offboarded")
		return
	} else if !h.Svc.demoLoginAllowed(org) {
		writeErr(w, http.StatusForbidden, "DEMO_LOGIN_DISABLED", "demo quick-login is disabled by organization policy")
		return
	}
	res, err := h.Svc.ResolveIdentity(r.Context(), u.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "RESOLVE_FAILED", err.Error())
		return
	}
	_, _ = h.setBrowserSessionCookie(w, r, res, "demo_quick_login")
	cid := firstNonEmpty(req.ClientID, "enterprise-workbench")
	tok, err := h.Svc.IssueTokens(r.Context(), res, IssueOptions{
		ClientID:       cid,
		ImpersonatorID: "demo_quick_login",
		IssueRefresh:   true,
		IPAddr:         clientIP(r),
		UserAgent:      r.UserAgent(),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "TOKEN_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), res.User.OrgID, res.User.Username, "auth.demo_login", "user", res.User.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"clientId": cid})
	writeJSON(w, http.StatusOK, map[string]any{"user": res.User, "tokens": tok})
}

func (h *Handler) handleImpersonate(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		Username string `json:"username"`
		ClientID string `json:"clientId"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	isAdmin := h.isAdmin(r.Context())
	org, _ := h.Svc.Store.GetOrganization(r.Context(), cc.Identity.User.OrgID)
	if !isAdmin && !h.Svc.demoLoginAllowed(org) {
		writeErr(w, http.StatusForbidden, "IMPERSONATION_DENIED", "only platform_admin (or demo-mode organizations) may switch identity")
		return
	}
	target, err := h.Svc.Store.GetUserByUsername(r.Context(), strings.TrimSpace(req.Username))
	sameOrg := err == nil && target.OrgID == cc.Identity.User.OrgID
	if err != nil || target.Status != UserStatusActive || (!sameOrg && !(isAdmin && administersOrg(cc, target.OrgID))) {
		writeErr(w, http.StatusNotFound, "USER_NOT_FOUND", "target user not found or disabled")
		return
	}
	res, err := h.Svc.ResolveIdentity(r.Context(), target.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "RESOLVE_FAILED", err.Error())
		return
	}
	cid := firstNonEmpty(req.ClientID, "enterprise-workbench")
	_, _ = h.setBrowserSessionCookie(w, r, res, cc.Identity.User.Username)
	tok, err := h.Svc.IssueTokens(r.Context(), res, IssueOptions{
		ClientID:       cid,
		ImpersonatorID: cc.Identity.User.Username,
		IssueRefresh:   true,
		IPAddr:         clientIP(r),
		UserAgent:      r.UserAgent(),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "TOKEN_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), res.User.OrgID, cc.Identity.User.Username, "auth.impersonate", "user", res.User.Username, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"clientId": cid})
	writeJSON(w, http.StatusOK, map[string]any{"user": res.User, "tokens": tok})
}

// ---------- Runtime Policy & PAT Verification ----------

// requireService admits platform services only. The endpoints behind it describe every account's clearances,
// markings and revocations, which no user token may read.
func (h *Handler) requireService(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.Svc.ServiceToken == "" {
			writeErr(w, http.StatusServiceUnavailable, "SERVICE_TOKEN_NOT_CONFIGURED", "set ONTO_IAM_SERVICE_TOKEN on iam-service and the services that use it")
			return
		}
		if !h.fromPlatformService(r) {
			writeErr(w, http.StatusUnauthorized, "SERVICE_CREDENTIAL_REQUIRED", "this endpoint is for platform services only")
			return
		}
		next(w, r)
	}
}

// fromPlatformService reports whether the request shows the service token.
func (h *Handler) fromPlatformService(r *http.Request) bool {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && h.Svc.ServiceToken != "" &&
		subtle.ConstantTimeCompare([]byte(SHA256Hex(token)), []byte(SHA256Hex(h.Svc.ServiceToken))) == 1
}

func (h *Handler) handleRuntimePolicy(w http.ResponseWriter, r *http.Request) {
	pol, err := h.Svc.RuntimePolicy(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "POLICY_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, pol)
}

func (h *Handler) handleVerifyPAT(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if !strings.HasPrefix(req.Token, "onto_pat_") {
		writeErr(w, http.StatusUnauthorized, "INVALID_PAT", "expected onto_pat_ token")
		return
	}
	claims, res, err := h.Svc.VerifyToken(r.Context(), req.Token)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "INVALID_PAT", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active":             true,
		"claims":             claims,
		"username":           res.User.Username,
		"orgId":              res.User.OrgID,
		"kind":               res.User.Kind,
		"groups":             res.EffectiveGroups,
		"roles":              res.Roles,
		"clearance":          res.EffectiveClearance,
		"markings":           res.EffectiveMarkings,
		"declassifyMarkings": res.EffectiveDeclassifyMarkings,
	})
}

// ---------- Self-Service Account, MFA, PAT, Sessions, Device Approval ----------

func (h *Handler) handleMe(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	perms, _ := h.Svc.EvaluateMyPermissions(r.Context(), cc.Identity)
	orgID := cc.Identity.User.OrgID
	if orgID == "" && cc.Identity.Org != nil {
		orgID = cc.Identity.Org.ID
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"user":             cc.Identity.User,
		"org":              cc.Identity.Org,
		"permissions":      perms,
		"canUseNewConsole": h.Rollout.CanUseNewConsole(cc.Identity.Roles, cc.Identity.EffectiveGroups, orgID),
	})
}

func (h *Handler) handleMyPermissions(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	perms, err := h.Svc.EvaluateMyPermissions(r.Context(), cc.Identity)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "PERM_EVAL_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, perms)
}

func (h *Handler) handleCheckPermission(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		User     string `json:"user"`
		Relation string `json:"relation"`
		Object   string `json:"object"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	user := req.User
	if user == "" || !h.isAdmin(r.Context()) {
		user = identityToFGA(r.Context(), cc.Identity.User)
	}
	allowed, err := h.Svc.FGA.Check(r.Context(), user, req.Relation, req.Object)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "FGA_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": user, "relation": req.Relation, "object": req.Object, "allowed": allowed})
}

func (h *Handler) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	u, err := h.Svc.Store.GetUser(r.Context(), cc.Identity.User.ID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "USER_NOT_FOUND", err.Error())
		return
	}
	if u.PasswordHash != "" && !VerifyPassword(req.CurrentPassword, u.PasswordHash) {
		writeErr(w, http.StatusBadRequest, "INVALID_PASSWORD", "current password does not match")
		return
	}
	if err := ValidatePasswordPolicy(req.NewPassword, cc.Identity.Org.PasswordPolicy); err != nil {
		writeErr(w, http.StatusBadRequest, "WEAK_PASSWORD", err.Error())
		return
	}
	hash, err := HashPassword(req.NewPassword)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "HASH_ERROR", err.Error())
		return
	}
	u.PasswordHash = hash
	if err := h.Svc.Store.UpsertUser(r.Context(), u); err != nil {
		writeErr(w, http.StatusInternalServerError, "SAVE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), u.OrgID, u.Username, "account.password_change", "user", u.ID, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "UPDATED"})
}

func (h *Handler) handleListMySessions(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	list, err := h.Svc.Store.ListSessions(r.Context(), cc.Identity.User.ID, true)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
}

func (h *Handler) handleRevokeMySession(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	sid := chi.URLParam(r, "sessionId")
	sess, err := h.Svc.Store.GetSession(r.Context(), sid)
	if err != nil || (sess.UserID != cc.Identity.User.ID && !(h.isAdmin(r.Context()) && administersOrg(cc, sess.OrgID))) {
		writeErr(w, http.StatusNotFound, "SESSION_NOT_FOUND", "session not found")
		return
	}
	_ = h.Svc.Store.RevokeSession(r.Context(), sid)
	h.Svc.audit(r.Context(), sess.OrgID, cc.Identity.User.Username, "session.revoke", "session", sid, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "REVOKED"})
}

func (h *Handler) handleListMyPATs(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	list, err := h.Svc.Store.ListPATs(r.Context(), cc.Identity.User.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pats": list})
}

func (h *Handler) handleCreateMyPAT(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		Name          string   `json:"name"`
		Scopes        []string `json:"scopes"`
		ExpiresInDays int      `json:"expiresInDays"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		req.Name = "CLI Token"
	}
	if len(req.Scopes) == 0 {
		req.Scopes = []string{"ontology:read", "ontology:write"}
	}
	if !cc.mayGrant(w, req.Scopes) {
		return
	}
	raw, prefix, hash := GeneratePAT()
	var exp *time.Time
	if req.ExpiresInDays > 0 {
		t := time.Now().UTC().Add(time.Duration(req.ExpiresInDays) * 24 * time.Hour)
		exp = &t
	}
	pat := &PersonalAccessToken{
		ID:        "pat-" + RandomToken(8),
		UserID:    cc.Identity.User.ID,
		OrgID:     cc.Identity.User.OrgID,
		Name:      strings.TrimSpace(req.Name),
		Prefix:    prefix,
		TokenHash: hash,
		Scopes:    req.Scopes,
		ExpiresAt: exp,
	}
	if err := h.Svc.Store.CreatePAT(r.Context(), pat); err != nil {
		writeErr(w, http.StatusInternalServerError, "PAT_CREATE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), pat.OrgID, cc.Identity.User.Username, "pat.create", "pat", pat.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"name": pat.Name, "scopes": pat.Scopes})
	writeJSON(w, http.StatusCreated, map[string]any{"pat": pat, "token": raw})
}

func (h *Handler) handleRevokeMyPAT(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := chi.URLParam(r, "patId")
	pats, _ := h.Svc.Store.ListPATs(r.Context(), cc.Identity.User.ID)
	owned := false
	for _, p := range pats {
		if p.ID == id {
			owned = true
			break
		}
	}
	if !owned { // administrators use /pats/{id}, which checks the organization
		writeErr(w, http.StatusNotFound, "PAT_NOT_FOUND", "personal access token not found")
		return
	}
	if err := h.Svc.Store.RevokePAT(r.Context(), id); err != nil {
		writeErr(w, http.StatusNotFound, "PAT_NOT_FOUND", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "pat_revoked:"+id)
	h.Svc.audit(r.Context(), cc.Identity.User.OrgID, cc.Identity.User.Username, "pat.revoke", "pat", id, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "REVOKED"})
}

func (h *Handler) handleDeviceDecision(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		UserCode string `json:"userCode"`
		Approve  bool   `json:"approve"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	dc, err := h.Svc.Store.GetDeviceCodeByUserCode(r.Context(), req.UserCode)
	if err != nil || dc.Status != "PENDING" || time.Now().After(dc.ExpiresAt) {
		writeErr(w, http.StatusBadRequest, "INVALID_USER_CODE", "device code invalid or expired")
		return
	}
	if req.Approve && !cc.mayGrant(w, dc.Scopes) {
		return
	}
	dc.UserID = cc.Identity.User.ID
	if req.Approve {
		dc.Status = "APPROVED"
	} else {
		dc.Status = "DENIED"
	}
	if err := h.Svc.Store.UpdateDeviceCode(r.Context(), dc); err != nil {
		writeErr(w, http.StatusInternalServerError, "UPDATE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), cc.Identity.User.OrgID, cc.Identity.User.Username, "oauth.device_decision", "device_code", dc.UserCode, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"approve": req.Approve, "clientId": dc.ClientID})
	writeJSON(w, http.StatusOK, map[string]any{"status": dc.Status, "clientId": dc.ClientID})
}

// ---------- Federation HTTP Endpoints ----------

func (h *Handler) handleFederationStart(w http.ResponseWriter, r *http.Request) {
	pid := chi.URLParam(r, "providerId")
	cb := h.issuerFor(r) + "/auth/federation/" + url.PathEscape(pid) + "/callback"
	ret := r.URL.Query().Get("return_to")
	target, err := h.Svc.FederationStartURL(r.Context(), pid, cb, ret)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "FEDERATION_ERROR", err.Error())
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (h *Handler) handleFederationCallback(w http.ResponseWriter, r *http.Request) {
	pid := chi.URLParam(r, "providerId")
	cb := h.issuerFor(r) + "/auth/federation/" + url.PathEscape(pid) + "/callback"
	res, returnTo, err := h.Svc.FederationCallback(r.Context(), pid, r.URL.Query().Get("code"), r.URL.Query().Get("state"), cb, browserSessionID(r), clientIP(r), r.UserAgent())
	// The browser shows the result, so known problems go to a page that explains the next step.
	if errors.Is(err, ErrFederationLinkRequired) {
		http.Redirect(w, r, "/login?error=FEDERATION_LINK_REQUIRED", http.StatusFound)
		return
	}
	if code := refusedNameCode(err); code != "" {
		http.Redirect(w, r, "/login?error="+code, http.StatusFound)
		return
	}
	if errors.Is(err, ErrIdentityAlreadyLinked) {
		http.Redirect(w, r, "/account?error=IDENTITY_ALREADY_LINKED", http.StatusFound)
		return
	}
	if err != nil && h.sessionIdentity(r) != nil {
		h.Svc.audit(r.Context(), "", "", "auth.federation", "provider", pid, "FAILED", clientIP(r), r.UserAgent(), map[string]any{"reason": err.Error()})
		http.Redirect(w, r, "/account?error=FEDERATION_FAILED", http.StatusFound)
		return
	}
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "FEDERATION_FAILED", err.Error())
		return
	}
	_, _ = h.setBrowserSessionCookie(w, r, res, "")
	if strings.HasPrefix(returnTo, "/") {
		http.Redirect(w, r, returnTo, http.StatusFound)
		return
	}
	http.Redirect(w, r, "/account", http.StatusFound)
}

// ---------- Admin CRUD Endpoints ----------

func (h *Handler) handleListOrgs(w http.ResponseWriter, r *http.Request) {
	orgs, err := h.Svc.Store.ListOrganizations(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	cc := callerFrom(r.Context())
	orgs = slices.DeleteFunc(orgs, func(o Organization) bool { return !administersOrg(cc, o.ID) })
	writeJSON(w, http.StatusOK, map[string]any{"organizations": orgs})
}

func (h *Handler) handleUpsertOrg(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var o Organization
	if err := decodeJSON(r, &o); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if pid := chi.URLParam(r, "id"); pid != "" {
		o.ID = pid
	}
	if o.Name == "" {
		writeErr(w, http.StatusBadRequest, "NAME_REQUIRED", "organization name is required")
		return
	}
	if o.ID == "" {
		o.ID = o.Name
	}
	if o.DisplayName == "" {
		o.DisplayName = o.Name
	}
	if !requireOrg(w, cc, o.ID) {
		return
	}
	if err := h.Svc.Store.UpsertOrganization(r.Context(), &o); err != nil {
		writeStoreErr(w, err)
		return
	}
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), o.ID, cc.Identity.User.Username, "org.upsert", "organization", o.ID, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, o)
}

func (h *Handler) handleDeleteOrg(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == "default" {
		writeErr(w, http.StatusBadRequest, "CANNOT_DELETE_DEFAULT", "default organization cannot be deleted")
		return
	}
	if err := h.Svc.Store.DeleteOrganization(r.Context(), id); err != nil {
		writeErr(w, http.StatusNotFound, "ORG_NOT_FOUND", err.Error())
		return
	}
	h.Svc.updateOpenFGA(r.Context())
	writeJSON(w, http.StatusOK, map[string]string{"status": "DELETED"})
}

func (h *Handler) handleListGroups(w http.ResponseWriter, r *http.Request) {
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	groups, err := h.Svc.Store.ListGroups(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups})
}

func (h *Handler) handleUpsertGroup(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var g Group
	if err := decodeJSON(r, &g); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if pid := chi.URLParam(r, "id"); pid != "" {
		g.ID = pid
	}
	if strings.TrimSpace(g.Name) == "" {
		writeErr(w, http.StatusBadRequest, "NAME_REQUIRED", "group name is required")
		return
	}
	if g.ID == "" {
		g.ID = "grp-" + g.Name
	}
	if cur, err := h.Svc.Store.GetGroup(r.Context(), g.ID); err == nil {
		if !requireOrg(w, cc, cur.OrgID) {
			return
		}
		g.OrgID = firstNonEmpty(g.OrgID, cur.OrgID)
	}
	g.OrgID = firstNonEmpty(g.OrgID, cc.Identity.User.OrgID)
	if !requireOrg(w, cc, g.OrgID) {
		return
	}
	if g.DisplayName == "" {
		g.DisplayName = g.Name
	}
	parentPath := ""
	if g.ParentID != "" {
		p, err := h.Svc.Store.GetGroup(r.Context(), g.ParentID)
		if err != nil || p.OrgID != g.OrgID {
			writeErr(w, http.StatusBadRequest, "INVALID_PARENT", "the parent group must exist in the same organization")
			return
		}
		parentPath = p.Path
	}
	g.Path = ComputeGroupPath(parentPath, g.Name)
	if err := h.Svc.Store.UpsertGroup(r.Context(), &g); err != nil {
		writeStoreErr(w, err)
		return
	}
	h.Svc.notifyIAM(r.Context(), "group_updated:"+g.Name)
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), g.OrgID, cc.Identity.User.Username, "group.upsert", "group", g.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"clearance": g.Clearance, "path": g.Path})
	writeJSON(w, http.StatusOK, g)
}

func (h *Handler) handleDeleteGroup(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := chi.URLParam(r, "id")
	g, err := h.Svc.Store.GetGroup(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "GROUP_NOT_FOUND", err.Error())
		return
	}
	if !requireOrg(w, cc, g.OrgID) {
		return
	}
	if err := h.Svc.Store.DeleteGroup(r.Context(), id); err != nil {
		writeErr(w, http.StatusNotFound, "GROUP_NOT_FOUND", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "group_deleted:"+id)
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), g.OrgID, cc.Identity.User.Username, "group.delete", "group", id, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "DELETED"})
}

func (h *Handler) handleListUsers(w http.ResponseWriter, r *http.Request) {
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	admin := h.isAdmin(r.Context())
	users, err := h.Svc.Store.ListUsers(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	out := make([]any, 0, len(users))
	for _, u := range users {
		if res, err := h.Svc.ResolveIdentity(r.Context(), u.ID); err == nil {
			u = *res.User
		}
		if admin {
			out = append(out, u)
		} else {
			out = append(out, directoryEntryOf(u))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

func (h *Handler) handleCreateOrUpdateUser(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		ID             string         `json:"id"`
		OrgID          string         `json:"orgId"`
		Username       string         `json:"username"`
		Email          string         `json:"email"`
		Phone          string         `json:"phone"`
		DisplayName    string         `json:"displayName"`
		Kind           string         `json:"kind"`
		Status         string         `json:"status"`
		Password       string         `json:"password"`
		PrimaryGroupID string         `json:"primaryGroupId"`
		Clearance      string         `json:"clearance"`
		GroupIDs       []string       `json:"groupIds"`
		Attributes     map[string]any `json:"attributes"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if pid := chi.URLParam(r, "id"); pid != "" {
		req.ID = pid
	}
	var u *User
	if req.ID != "" {
		if cur, err := h.Svc.Store.GetUser(r.Context(), req.ID); err == nil {
			u = cur
		}
	}
	isNew := u == nil
	if !isNew && !requireOrg(w, cc, u.OrgID) {
		return
	}
	// Accounts keep their name, because rights and data refer to it. A name from before there were checks has no rights in
	// OpenFGA, so it may be replaced.
	formerName := ""
	if name := strings.TrimSpace(req.Username); !isNew && name != "" && name != u.Username && checkStorableUsername(u.Username) != nil {
		if other, err := h.Svc.Store.GetUserByUsername(r.Context(), name); err == nil && other.ID != u.ID {
			writeErr(w, http.StatusConflict, "USERNAME_TAKEN", fmt.Sprintf("another account has the username or email address %q", name))
			return
		} else if err != nil && !errors.Is(err, ErrNotFound) {
			writeStoreErr(w, err)
			return
		}
		formerName, u.Username = u.Username, name
	}
	if isNew {
		if strings.TrimSpace(req.Username) == "" {
			writeErr(w, http.StatusBadRequest, "USERNAME_REQUIRED", "username is required")
			return
		}
		id := req.ID
		if id == "" {
			id = "usr-" + RandomToken(6)
		}
		u = &User{
			ID:       id,
			OrgID:    firstNonEmpty(req.OrgID, cc.Identity.User.OrgID),
			Username: strings.TrimSpace(req.Username),
			Kind:     firstNonEmpty(req.Kind, "USER"),
			Status:   firstNonEmpty(req.Status, UserStatusActive),
		}
		if !requireOrg(w, cc, u.OrgID) {
			return
		}
		if !h.enforceOrgUserQuota(w, r, u.OrgID) {
			return
		}
	}
	for _, gid := range append(slices.Clone(req.GroupIDs), req.PrimaryGroupID) {
		if gid == "" {
			continue
		}
		if g, err := h.Svc.Store.GetGroup(r.Context(), gid); err != nil || g.OrgID != u.OrgID {
			writeErr(w, http.StatusForbidden, "GROUP_NOT_IN_ORGANIZATION", fmt.Sprintf("group %q does not belong to the organization of this account", gid))
			return
		}
	}
	if req.Email != "" || isNew {
		u.Email = req.Email
	}
	if req.Phone != "" || isNew {
		u.Phone = req.Phone
	}
	if req.DisplayName != "" {
		u.DisplayName = req.DisplayName
	} else if u.DisplayName == "" {
		u.DisplayName = u.Username
	}
	if req.Kind != "" {
		u.Kind = req.Kind
	}
	prevStatus := u.Status
	if req.Status != "" {
		u.Status = req.Status
	}
	if req.PrimaryGroupID != "" || isNew {
		u.PrimaryGroupID = req.PrimaryGroupID
	}
	u.Clearance = req.Clearance
	if req.Attributes != nil {
		u.Attributes = req.Attributes
	}
	if req.Password != "" {
		hash, err := HashPassword(req.Password)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "PASSWORD_ERROR", err.Error())
			return
		}
		u.PasswordHash = hash
	}
	if err := h.Svc.Store.UpsertUser(r.Context(), u); err != nil {
		writeStoreErr(w, err)
		return
	}
	if req.GroupIDs != nil {
		if err := h.Svc.Store.SetUserGroups(r.Context(), u.ID, req.GroupIDs); err != nil {
			writeErr(w, http.StatusInternalServerError, "GROUP_SET_ERROR", err.Error())
			return
		}
	}
	detail := map[string]any{"status": u.Status, "clearance": u.Clearance}
	if formerName != "" {
		detail["formerUsername"] = formerName
	}
	if formerName != "" || u.Status == UserStatusDisabled && prevStatus != UserStatusDisabled {
		_ = h.Svc.Store.RevokeAllUserSessions(r.Context(), u.ID) // tokens contain the username
	}
	h.Svc.notifyIAM(r.Context(), "user_updated:"+u.Username)
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), u.OrgID, cc.Identity.User.Username, "user.upsert", "user", u.Username, "SUCCESS", clientIP(r), r.UserAgent(), detail)
	res, err := h.Svc.ResolveIdentity(r.Context(), u.ID)
	if err != nil {
		writeJSON(w, http.StatusOK, u)
		return
	}
	writeJSON(w, http.StatusOK, res.User)
}

func (h *Handler) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := chi.URLParam(r, "id")
	if id == cc.Identity.User.ID {
		writeErr(w, http.StatusBadRequest, "CANNOT_DELETE_SELF", "cannot delete your own account")
		return
	}
	u, err := h.Svc.Store.GetUser(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "USER_NOT_FOUND", err.Error())
		return
	}
	if !requireOrg(w, cc, u.OrgID) {
		return
	}
	_ = h.Svc.Store.RevokeAllUserSessions(r.Context(), id)
	if err := h.Svc.Store.DeleteUser(r.Context(), id); err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "user_deleted:"+u.Username)
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), u.OrgID, cc.Identity.User.Username, "user.delete", "user", u.Username, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "DELETED"})
}

func (h *Handler) handleAdminResetPassword(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := chi.URLParam(r, "id")
	var req struct {
		NewPassword string `json:"newPassword"`
	}
	if err := decodeJSON(r, &req); err != nil || req.NewPassword == "" {
		writeErr(w, http.StatusBadRequest, "PASSWORD_REQUIRED", "newPassword is required")
		return
	}
	u, err := h.Svc.Store.GetUser(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "USER_NOT_FOUND", err.Error())
		return
	}
	if !requireOrg(w, cc, u.OrgID) {
		return
	}
	policy := DefaultPasswordPolicy()
	if org, err := h.Svc.Store.GetOrganization(r.Context(), u.OrgID); err == nil {
		policy = org.PasswordPolicy
	}
	if err := ValidatePasswordPolicy(req.NewPassword, policy); err != nil {
		writeErr(w, http.StatusBadRequest, "WEAK_PASSWORD", err.Error())
		return
	}
	hash, err := HashPassword(req.NewPassword)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "HASH_ERROR", err.Error())
		return
	}
	u.PasswordHash = hash
	u.FailedLoginCount = 0
	u.LockedUntil = nil
	if u.Status == UserStatusLocked {
		u.Status = UserStatusActive
	}
	if err := h.Svc.Store.UpsertUser(r.Context(), u); err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	// Whoever knew the old password must not keep a session.
	_ = h.Svc.Store.RevokeAllUserSessions(r.Context(), u.ID)
	h.Svc.audit(r.Context(), u.OrgID, cc.Identity.User.Username, "user.reset_password", "user", u.Username, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "PASSWORD_RESET"})
}

func (h *Handler) handleAdminUnlockUser(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := chi.URLParam(r, "id")
	u, err := h.Svc.Store.GetUser(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "USER_NOT_FOUND", err.Error())
		return
	}
	if !requireOrg(w, cc, u.OrgID) {
		return
	}
	if u.Status == UserStatusErased {
		writeErr(w, http.StatusConflict, "USER_ERASED", "erased users cannot be unlocked or reactivated")
		return
	}
	u.FailedLoginCount = 0
	u.LockedUntil = nil
	u.Status = UserStatusActive
	if err := h.Svc.Store.UpsertUser(r.Context(), u); err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "user_unlocked:"+u.Username)
	h.Svc.updateOpenFGA(r.Context()) // a disabled account gets its rights back
	h.Svc.audit(r.Context(), u.OrgID, cc.Identity.User.Username, "user.unlock", "user", u.Username, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ACTIVE"})
}

func (h *Handler) handleListRoles(w http.ResponseWriter, r *http.Request) {
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	roles, err := h.Svc.Store.ListRoles(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	assigns := []RoleAssignment{}
	if h.isAdmin(r.Context()) {
		listed := map[string]bool{}
		for _, role := range roles {
			listed[role.ID] = true
		}
		all, _ := h.Svc.Store.ListRoleAssignments(r.Context(), "")
		for _, a := range all {
			if listed[a.RoleID] {
				assigns = append(assigns, a)
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"roles": roles, "assignments": assigns})
}

func (h *Handler) handleUpsertRole(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var role Role
	if err := decodeJSON(r, &role); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if pid := chi.URLParam(r, "id"); pid != "" {
		role.ID = pid
	}
	if role.Name == "" {
		writeErr(w, http.StatusBadRequest, "NAME_REQUIRED", "role name is required")
		return
	}
	if role.ID == "" {
		role.ID = "role-" + role.Name
	}
	if cur, err := h.Svc.Store.GetRole(r.Context(), role.ID); err == nil {
		if !requireOrg(w, cc, cur.OrgID) {
			return
		}
		role.OrgID = firstNonEmpty(role.OrgID, cur.OrgID)
	}
	role.OrgID = firstNonEmpty(role.OrgID, cc.Identity.User.OrgID)
	if !requireOrg(w, cc, role.OrgID) {
		return
	}
	if role.DisplayName == "" {
		role.DisplayName = role.Name
	}
	if err := h.Svc.Store.UpsertRole(r.Context(), &role); err != nil {
		writeStoreErr(w, err)
		return
	}
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), role.OrgID, cc.Identity.User.Username, "role.upsert", "role", role.Name, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, role)
}

func (h *Handler) handleDeleteRole(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, ok := h.administeredRole(w, r, id); !ok {
		return
	}
	if err := h.Svc.Store.DeleteRole(r.Context(), id); err != nil {
		writeErr(w, http.StatusBadRequest, "DELETE_FAILED", "role not found or is system_builtin")
		return
	}
	h.Svc.updateOpenFGA(r.Context())
	writeJSON(w, http.StatusOK, map[string]string{"status": "DELETED"})
}

func (h *Handler) handleListRoleAssignments(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.administeredRole(w, r, chi.URLParam(r, "id")); !ok {
		return
	}
	list, err := h.Svc.Store.ListRoleAssignments(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"assignments": list})
}

func (h *Handler) handleAddRoleAssignment(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	roleID := chi.URLParam(r, "id")
	var req struct {
		SubjectType string     `json:"subjectType"`
		SubjectID   string     `json:"subjectId"`
		ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	role, ok := h.administeredRole(w, r, roleID)
	if !ok || !h.administeredSubject(w, r, req.SubjectType, req.SubjectID) {
		return
	}
	if h.maybeGuardSecurityChange(w, r, role.OrgID, SecChangeRoleBinding, roleID, map[string]any{
		"op":          "assign",
		"subjectType": req.SubjectType,
		"subjectId":   req.SubjectID,
		"expiresAt":   req.ExpiresAt,
	}, fmt.Sprintf("Assign role %s to %s:%s", role.Name, req.SubjectType, req.SubjectID)) {
		return
	}
	if err := h.Svc.Store.AddRoleAssignment(r.Context(), RoleAssignment{RoleID: roleID, SubjectType: req.SubjectType, SubjectID: req.SubjectID, ExpiresAt: req.ExpiresAt}); err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), role.OrgID, cc.Identity.User.Username, "role.assign", "role", roleID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"subject": req.SubjectType + ":" + req.SubjectID})
	writeJSON(w, http.StatusOK, map[string]string{"status": "ASSIGNED"})
}

func (h *Handler) handleRemoveRoleAssignment(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	roleID := chi.URLParam(r, "id")
	var req struct {
		SubjectType string `json:"subjectType"`
		SubjectID   string `json:"subjectId"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	role, ok := h.administeredRole(w, r, roleID)
	if !ok {
		return
	}
	if h.maybeGuardSecurityChange(w, r, role.OrgID, SecChangeRoleBinding, roleID, map[string]any{
		"op":          "unassign",
		"subjectType": req.SubjectType,
		"subjectId":   req.SubjectID,
	}, fmt.Sprintf("Remove role %s from %s:%s", role.Name, req.SubjectType, req.SubjectID)) {
		return
	}
	if err := h.Svc.Store.RemoveRoleAssignment(r.Context(), roleID, req.SubjectType, req.SubjectID); err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), role.OrgID, cc.Identity.User.Username, "role.unassign", "role", roleID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"subject": req.SubjectType + ":" + req.SubjectID})
	writeJSON(w, http.StatusOK, map[string]string{"status": "REMOVED"})
}

func (h *Handler) handleListGrants(w http.ResponseWriter, r *http.Request) {
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	list, err := h.Svc.Store.ListPermissionGrants(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": list})
}

func (h *Handler) handleCreateGrant(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var g PermissionGrant
	if err := decodeJSON(r, &g); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	g.OrgID = firstNonEmpty(g.OrgID, cc.Identity.User.OrgID)
	if !requireOrg(w, cc, g.OrgID) || !h.administeredSubject(w, r, g.SubjectType, g.SubjectID) {
		return
	}
	if !h.mayGrantOn(r.Context(), cc, g.ObjectType, g.ObjectID) {
		writeErr(w, http.StatusForbidden, "OUTSIDE_ORGANIZATION", fmt.Sprintf("%s:%s is not administered by your organization", g.ObjectType, g.ObjectID))
		return
	}
	if g.ID == "" {
		g.ID = "grt-" + RandomToken(6)
	}
	g.CreatedBy = cc.Identity.User.Username
	if err := h.Svc.Store.CreatePermissionGrant(r.Context(), &g); err != nil {
		writeStoreErr(w, err)
		return
	}
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), g.OrgID, cc.Identity.User.Username, "grant.create", g.ObjectType, g.ObjectID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"subject": g.SubjectType + ":" + g.SubjectID, "relation": g.Relation})
	writeJSON(w, http.StatusCreated, g)
}

func (h *Handler) handleDeleteGrant(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	grants, err := h.Svc.Store.ListPermissionGrants(r.Context(), "")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	for _, cur := range grants {
		if cur.ID == chi.URLParam(r, "id") && !requireOrg(w, cc, cur.OrgID) {
			return
		}
	}
	g, err := h.Svc.Store.DeletePermissionGrant(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "GRANT_NOT_FOUND", err.Error())
		return
	}
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), g.OrgID, cc.Identity.User.Username, "grant.delete", g.ObjectType, g.ObjectID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"relation": g.Relation})
	writeJSON(w, http.StatusOK, map[string]string{"status": "DELETED"})
}

func (h *Handler) handleListApps(w http.ResponseWriter, r *http.Request) {
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	apps, err := h.Svc.Store.ListApplications(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"applications": apps})
}

func (h *Handler) handleUpsertApp(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		Application
		RotateSecret bool   `json:"rotateSecret"`
		ClientSecret string `json:"clientSecret"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if pid := chi.URLParam(r, "id"); pid != "" {
		req.ClientID = pid
	}
	if req.ClientID == "" {
		req.ClientID = "app-" + RandomToken(6)
	}
	if req.Name == "" {
		req.Name = req.ClientID
	}
	if req.DisplayName == "" {
		req.DisplayName = req.Name
	}
	if req.ClientType == "" {
		req.ClientType = "PUBLIC"
	}
	// Preserve existing secret hash if updating without rotation.
	if existing, err := h.Svc.Store.GetApplication(r.Context(), req.ClientID); err == nil {
		if !requireOrg(w, cc, existing.OrgID) {
			return
		}
		req.ClientSecretHash = existing.ClientSecretHash
		req.OrgID = firstNonEmpty(req.OrgID, existing.OrgID)
	}
	req.OrgID = firstNonEmpty(req.OrgID, cc.Identity.User.OrgID)
	if !requireOrg(w, cc, req.OrgID) {
		return
	}
	plainSecret := ""
	if req.ClientSecret != "" {
		plainSecret = req.ClientSecret
	} else if req.RotateSecret || ((req.ClientType == "CONFIDENTIAL" || req.ClientType == "AGENT") && req.ClientSecretHash == "") {
		plainSecret = "onto_cs_" + RandomToken(24)
	}
	if plainSecret != "" {
		hash, err := HashPassword(plainSecret)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "HASH_ERROR", err.Error())
			return
		}
		req.ClientSecretHash = hash
	}
	if err := h.Svc.Store.UpsertApplication(r.Context(), &req.Application); err != nil {
		writeStoreErr(w, err)
		return
	}
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), req.OrgID, cc.Identity.User.Username, "application.upsert", "application", req.ClientID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"clientType": req.ClientType, "allowedOntologies": req.AllowedOntologies})
	out := map[string]any{"application": req.Application}
	if plainSecret != "" {
		out["clientSecret"] = plainSecret
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) handleDeleteApp(w http.ResponseWriter, r *http.Request) {
	app, err := h.Svc.Store.GetApplication(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "APP_NOT_FOUND", err.Error())
		return
	}
	if !requireOrg(w, callerFrom(r.Context()), app.OrgID) {
		return
	}
	if err := h.Svc.Store.DeleteApplication(r.Context(), app.ClientID); err != nil {
		writeErr(w, http.StatusNotFound, "APP_NOT_FOUND", err.Error())
		return
	}
	h.Svc.updateOpenFGA(r.Context())
	writeJSON(w, http.StatusOK, map[string]string{"status": "DELETED"})
}

func (h *Handler) handleListKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := h.Svc.Store.ListSigningKeys(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (h *Handler) handleRotateKey(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		Alg string `json:"alg"`
	}
	_ = decodeJSON(r, &req)
	sk, err := h.Svc.RotateSigningKey(r.Context(), req.Alg, cc.Identity.User.Username)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "KEY_ROTATE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, sk)
}

func (h *Handler) handleListAllSessions(w http.ResponseWriter, r *http.Request) {
	activeOnly := r.URL.Query().Get("all") != "true"
	userID := r.URL.Query().Get("userId")
	if userID != "" && !h.administeredSubject(w, r, "user", userID) {
		return
	}
	list, err := h.Svc.Store.ListSessions(r.Context(), userID, activeOnly)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	cc := callerFrom(r.Context())
	list = slices.DeleteFunc(list, func(s Session) bool { return !administersOrg(cc, s.OrgID) })
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
}

func (h *Handler) handleAdminRevokeSession(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := chi.URLParam(r, "id")
	sess, err := h.Svc.Store.GetSession(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "SESSION_NOT_FOUND", "session not found")
		return
	}
	if !requireOrg(w, cc, sess.OrgID) {
		return
	}
	_ = h.Svc.Store.RevokeSession(r.Context(), id)
	h.Svc.audit(r.Context(), sess.OrgID, cc.Identity.User.Username, "session.force_revoke", "session", id, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "REVOKED"})
}

func (h *Handler) handleListAllPATs(w http.ResponseWriter, r *http.Request) {
	userID := r.URL.Query().Get("userId")
	if userID != "" && !h.administeredSubject(w, r, "user", userID) {
		return
	}
	list, err := h.Svc.Store.ListPATs(r.Context(), userID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	cc := callerFrom(r.Context())
	list = slices.DeleteFunc(list, func(p PersonalAccessToken) bool { return !administersOrg(cc, p.OrgID) })
	writeJSON(w, http.StatusOK, map[string]any{"pats": list})
}

func (h *Handler) handleAdminRevokePAT(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := chi.URLParam(r, "id")
	pats, err := h.Svc.Store.ListPATs(r.Context(), "")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	i := slices.IndexFunc(pats, func(p PersonalAccessToken) bool { return p.ID == id })
	if i < 0 {
		writeErr(w, http.StatusNotFound, "PAT_NOT_FOUND", "personal access token not found")
		return
	}
	if !requireOrg(w, cc, pats[i].OrgID) {
		return
	}
	if err := h.Svc.Store.RevokePAT(r.Context(), id); err != nil {
		writeErr(w, http.StatusNotFound, "PAT_NOT_FOUND", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "pat_revoked:"+id)
	h.Svc.audit(r.Context(), pats[i].OrgID, cc.Identity.User.Username, "pat.admin_revoke", "pat", id, "SUCCESS", clientIP(r), r.UserAgent(), nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "REVOKED"})
}

// ---------- External Identity Providers & SCIM-lite ----------

func (h *Handler) handleProviderTemplates(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"templates": DefaultProviderTemplates()})
}

func (h *Handler) handleListProviders(w http.ResponseWriter, r *http.Request) {
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	list, err := h.Svc.Store.ListIdentityProviders(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": list})
}

func (h *Handler) handleUpsertProvider(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		IdentityProvider
		ClientSecret string `json:"clientSecret"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if pid := chi.URLParam(r, "id"); pid != "" {
		req.ID = pid
	}
	if req.ID == "" {
		req.ID = "idp-" + RandomToken(6)
	}
	if req.Name == "" {
		req.Name = req.ID
	}
	if req.DisplayName == "" {
		req.DisplayName = req.Name
	}
	if existing, err := h.Svc.Store.GetIdentityProvider(r.Context(), req.ID); err == nil {
		if !requireOrg(w, cc, existing.OrgID) {
			return
		}
		req.SecretEnc = existing.SecretEnc
		req.OrgID = firstNonEmpty(req.OrgID, existing.OrgID)
	}
	req.OrgID = firstNonEmpty(req.OrgID, cc.Identity.User.OrgID)
	if !requireOrg(w, cc, req.OrgID) {
		return
	}
	if req.ClientSecret != "" {
		enc, err := h.Svc.Box.Encrypt([]byte(req.ClientSecret))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "ENCRYPT_ERROR", err.Error())
			return
		}
		req.SecretEnc = enc
		req.HasSecret = true
	}
	if err := h.Svc.Store.UpsertIdentityProvider(r.Context(), &req.IdentityProvider); err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	h.Svc.audit(r.Context(), req.OrgID, cc.Identity.User.Username, "provider.upsert", "provider", req.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"providerType": req.ProviderType})
	writeJSON(w, http.StatusOK, req.IdentityProvider)
}

func (h *Handler) handleDeleteProvider(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.administeredProvider(w, r); !ok {
		return
	}
	if err := h.Svc.Store.DeleteIdentityProvider(r.Context(), chi.URLParam(r, "id")); err != nil {
		writeErr(w, http.StatusNotFound, "PROVIDER_NOT_FOUND", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "DELETED"})
}

func (h *Handler) handleTestProvider(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.administeredProvider(w, r); !ok {
		return
	}
	res, err := h.Svc.TestIdentityProvider(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusBadGateway, "PROVIDER_TEST_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleSyncProvider(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	if _, ok := h.administeredProvider(w, r); !ok {
		return
	}
	res, err := h.Svc.SyncLDAPUsers(r.Context(), chi.URLParam(r, "id"), cc.Identity.User.Username)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "SYNC_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleSCIMSync(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req SCIMSyncRequest
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	req.OrgID = firstNonEmpty(req.OrgID, cc.Identity.User.OrgID)
	if !requireOrg(w, cc, req.OrgID) {
		return
	}
	res, err := h.Svc.SyncSCIM(r.Context(), req, cc.Identity.User.Username)
	if errors.Is(err, ErrUserInOtherOrganization) {
		writeErr(w, http.StatusConflict, "USER_IN_OTHER_ORGANIZATION", err.Error())
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SCIM_SYNC_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleListAuditLogs(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	list, err := h.Svc.Store.ListAuditLogs(r.Context(), orgID, limit, r.URL.Query().Get("actor"), r.URL.Query().Get("action"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": list})
}

// ---------- OpenFGA Model, Tuple Manager & Debugger ----------

func (h *Handler) handleFGASync(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	n, err := h.Svc.SyncAllToOpenFGA(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "FGA_SYNC_FAILED", err.Error())
		return
	}
	h.Svc.audit(r.Context(), "default", cc.Identity.User.Username, "fga.sync", "openfga", "platform", "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"tuplesWritten": n})
	writeJSON(w, http.StatusOK, map[string]any{"tuplesWritten": n})
}

func (h *Handler) handleFGAModel(w http.ResponseWriter, r *http.Request) {
	id, raw, err := h.Svc.FGA.LatestModel(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "FGA_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"modelId": id, "model": raw})
}

func (h *Handler) handleFGAReadTuples(w http.ResponseWriter, r *http.Request) {
	filter := &authz.Tuple{
		User:     strings.TrimSpace(r.URL.Query().Get("user")),
		Relation: strings.TrimSpace(r.URL.Query().Get("relation")),
		Object:   strings.TrimSpace(r.URL.Query().Get("object")),
	}
	tuples, err := h.Svc.FGA.ReadTuples(r.Context(), filter, 100)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "FGA_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tuples": tuples})
}

// handleFGAUnrecordedTuples lists the tuples that an administrator may have to delete after an upgrade.
func (h *Handler) handleFGAUnrecordedTuples(w http.ResponseWriter, r *http.Request) {
	tuples, err := h.Svc.UnrecordedTuples(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "FGA_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tuples": tuples})
}

// handleFGAOutstandingTuples lists the rights that OpenFGA lacks or should no longer have.
func (h *Handler) handleFGAOutstandingTuples(w http.ResponseWriter, r *http.Request) {
	out, err := h.Svc.OutstandingTuples(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) handleFGAWriteTuples(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		Tuples []authz.Tuple `json:"tuples"`
	}
	if err := decodeJSON(r, &req); err != nil || len(req.Tuples) == 0 {
		writeErr(w, http.StatusBadRequest, "TUPLES_REQUIRED", "tuples array is required")
		return
	}
	if err := h.Svc.FGA.WriteTuples(r.Context(), req.Tuples, nil); err != nil {
		writeErr(w, http.StatusBadGateway, "FGA_WRITE_FAILED", err.Error())
		return
	}
	h.Svc.audit(r.Context(), "default", cc.Identity.User.Username, "fga.write_tuples", "openfga", fmt.Sprintf("%d tuples", len(req.Tuples)), "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"tuples": req.Tuples})
	writeJSON(w, http.StatusOK, map[string]any{"written": len(req.Tuples)})
}

func (h *Handler) handleFGADeleteTuples(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		Tuples []authz.Tuple `json:"tuples"`
	}
	if err := decodeJSON(r, &req); err != nil || len(req.Tuples) == 0 {
		writeErr(w, http.StatusBadRequest, "TUPLES_REQUIRED", "tuples array is required")
		return
	}
	if err := h.Svc.DeleteTuples(r.Context(), req.Tuples); err != nil {
		writeErr(w, http.StatusBadGateway, "FGA_DELETE_FAILED", err.Error())
		return
	}
	h.Svc.audit(r.Context(), "default", cc.Identity.User.Username, "fga.delete_tuples", "openfga", fmt.Sprintf("%d tuples", len(req.Tuples)), "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"tuples": req.Tuples})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": len(req.Tuples)})
}

func (h *Handler) handleFGADebug(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode       string `json:"mode"` // check | list_objects | expand
		User       string `json:"user"`
		Relation   string `json:"relation"`
		Object     string `json:"object"`
		ObjectType string `json:"objectType"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	switch req.Mode {
	case "", "check":
		allowed, err := h.Svc.FGA.Check(r.Context(), req.User, req.Relation, req.Object)
		if err != nil {
			writeErr(w, http.StatusBadGateway, "FGA_ERROR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"mode": "check", "allowed": allowed, "user": req.User, "relation": req.Relation, "object": req.Object})
	case "list_objects":
		ids, err := h.Svc.FGA.ListObjects(r.Context(), req.User, req.Relation, req.ObjectType)
		if err != nil {
			writeErr(w, http.StatusBadGateway, "FGA_ERROR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"mode": "list_objects", "objects": ids, "user": req.User, "relation": req.Relation, "objectType": req.ObjectType})
	case "expand":
		tree, err := h.Svc.FGA.Expand(r.Context(), req.Relation, req.Object)
		if err != nil {
			writeErr(w, http.StatusBadGateway, "FGA_ERROR", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"mode": "expand", "tree": tree, "relation": req.Relation, "object": req.Object})
	default:
		writeErr(w, http.StatusBadRequest, "INVALID_MODE", "mode must be check, list_objects, or expand")
	}
}

// ---------- Helpers ----------

func decodeJSON(r *http.Request, dst any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type localeResponseWriter struct {
	http.ResponseWriter
	locale   string
	explicit bool
}

func (l *localeResponseWriter) Unwrap() http.ResponseWriter { return l.ResponseWriter }

func localeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		loc, explicit := platformi18n.LocaleFromRequest(r)
		next.ServeHTTP(&localeResponseWriter{ResponseWriter: w, locale: loc, explicit: explicit}, r)
	})
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeErrDetails(w, status, code, msg, nil)
}

func writeErrDetails(w http.ResponseWriter, status int, code, msg string, details any) {
	if lw, ok := w.(*localeResponseWriter); ok && lw.explicit {
		msg = platformi18n.LocalizeError(lw.locale, code, msg)
	}
	body := map[string]any{"errorCode": code, "message": msg}
	if details != nil {
		body["details"] = details
	}
	writeJSON(w, status, body)
}
