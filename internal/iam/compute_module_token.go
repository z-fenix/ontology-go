package iam

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/tenant"
)

// computeModuleTokenTTL is the lifetime of a short-lived RS256 token issued for a managed Compute Module.
const computeModuleTokenTTL = 15 * time.Minute

var computeModuleNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

var (
	// ErrPrincipalInactive means the requested service principal does not exist, is not a SERVICE account, or is disabled.
	ErrPrincipalInactive = errors.New("service principal is not active")
	// ErrServicePrincipalNotGranted means the service principal has not been granted access to the target ontology.
	ErrServicePrincipalNotGranted = errors.New("service principal is not granted to the ontology")
)

// IssueForComputeModule mints a non-renewable 15-minute RS256 JWT for a managed persistent Compute Module.
// Issuance is strictly denied if the organization is suspended, the principal is not an ACTIVE SERVICE account
// of the organization, or the principal lacks an active iam.service_principal_grant for the target ontology.
func (s *Service) IssueForComputeModule(ctx context.Context, ontology, principalID, moduleName string) (*TokenResponse, *User, error) {
	org := tenant.OrgFrom(ctx)
	if err := s.ensureOrgActive(ctx, org); err != nil {
		return nil, nil, err
	}
	account, err := s.serviceAccount(ctx, org, strings.TrimSpace(principalID))
	if errors.Is(err, errNotAServiceAccount) {
		return nil, nil, ErrPrincipalInactive
	}
	if err != nil {
		return nil, nil, err
	}
	if account.Status != UserStatusActive {
		return nil, account, ErrPrincipalInactive
	}
	grants, err := s.servicePrincipalGrantStore().ListServicePrincipalGrants(ctx, org, ontology)
	if err != nil {
		return nil, account, err
	}
	granted := false
	for _, g := range grants {
		if g.PrincipalID == account.ID || g.PrincipalID == account.Username {
			granted = true
			break
		}
	}
	if !granted {
		return nil, account, ErrServicePrincipalNotGranted
	}
	res, err := s.ResolveIdentity(ctx, account.ID)
	if err != nil {
		return nil, account, err
	}
	tok, err := s.IssueTokens(ctx, res, IssueOptions{
		Scopes:     []string{auth.ScopeOntologyRead, auth.ScopeOntologyWrite},
		Ontologies: []string{ontology},
		TTL:        computeModuleTokenTTL,
	})
	if err != nil {
		return nil, account, err
	}
	return tok, account, nil
}

func (h *Handler) handleComputeModuleToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OrgID       string `json:"orgId"`
		Ontology    string `json:"ontology"`
		PrincipalID string `json:"principalId"`
		ModuleName  string `json:"moduleName"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	org, err := tenant.NormalizeOrgID(req.OrgID)
	principalID := strings.TrimSpace(req.PrincipalID)
	moduleName := strings.TrimSpace(req.ModuleName)
	if err != nil || !automationTokenName.MatchString(req.Ontology) || principalID == "" ||
		(moduleName != "" && !computeModuleNameRe.MatchString(moduleName)) {
		writeErr(w, http.StatusBadRequest, "INVALID_REQUEST", "orgId, ontology, and principalId are required")
		return
	}
	ctx := tenant.WithOrg(r.Context(), org)
	tok, account, err := h.Svc.IssueForComputeModule(ctx, req.Ontology, principalID, moduleName)
	targetID := principalID
	if account != nil && account.ID != "" {
		targetID = account.ID
	}
	detail := map[string]any{
		"ontology":    req.Ontology,
		"principalId": targetID,
	}
	if moduleName != "" {
		detail["moduleName"] = moduleName
	}
	outcome := "SUCCESS"
	if err != nil {
		detail["reason"], outcome = err.Error(), "DENIED"
	}
	h.Svc.audit(ctx, org, "platform-service", "auth.compute_module_token", "compute_module", targetID, outcome, clientIP(r), r.UserAgent(), detail)
	switch {
	case errors.Is(err, ErrOrgSuspended):
		writeErr(w, http.StatusForbidden, "ORGANIZATION_SUSPENDED", err.Error())
	case errors.Is(err, ErrPrincipalInactive):
		writeErr(w, http.StatusForbidden, "PRINCIPAL_INACTIVE", err.Error())
	case errors.Is(err, ErrServicePrincipalNotGranted):
		writeErr(w, http.StatusForbidden, "SERVICE_PRINCIPAL_NOT_GRANTED", err.Error())
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "TOKEN_ERROR", "the compute module token could not be issued")
	default:
		writeJSON(w, http.StatusOK, tok)
	}
}
