package iam

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/tenant"
)

// automationTokenTTL is the lifetime of a token issued for an automation.
const automationTokenTTL = 5 * time.Minute

// Automations and ontologies are named by their apiName.
var automationTokenName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,127}$`)

// IssueForAutomation issues a short-lived token with which an automation runs its function steps. The automation signs
// in as the service that also runs its actions, automate:<name>, which has no groups, roles, clearance or markings: what
// it may read is what it was granted. The token only reads, and only the given ontology.
func (s *Service) IssueForAutomation(ctx context.Context, ontology, automation string) (*TokenResponse, error) {
	id, org := auth.AutomationIDPrefix+automation, tenant.OrgFrom(ctx)
	res := &ResolvedIdentity{User: &User{ID: id, Username: id, DisplayName: id, Kind: auth.KindService, Status: UserStatusActive, OrgID: org}}
	return s.IssueTokens(ctx, res, IssueOptions{Scopes: []string{auth.ScopeOntologyRead}, Ontologies: []string{ontology}, TTL: automationTokenTTL})
}

func (h *Handler) handleAutomationToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OrgID      string `json:"orgId"`
		Ontology   string `json:"ontology"`
		Automation string `json:"automation"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	org, err := tenant.NormalizeOrgID(req.OrgID)
	if err != nil || !automationTokenName.MatchString(req.Ontology) || !automationTokenName.MatchString(req.Automation) {
		writeErr(w, http.StatusBadRequest, "INVALID_REQUEST", "ontology, automation and a valid orgId are required")
		return
	}
	ctx := tenant.WithOrg(r.Context(), org)
	tok, err := h.Svc.IssueForAutomation(ctx, req.Ontology, req.Automation)
	id, detail, outcome := auth.AutomationIDPrefix+req.Automation, map[string]any{"ontology": req.Ontology}, "SUCCESS"
	if err != nil {
		detail["reason"], outcome = err.Error(), "DENIED"
	}
	h.Svc.audit(ctx, org, "platform-service", "auth.automation_token", "automation", id, outcome, clientIP(r), r.UserAgent(), detail)
	switch {
	case errors.Is(err, ErrOrgSuspended):
		writeErr(w, http.StatusForbidden, "ORGANIZATION_SUSPENDED", err.Error())
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "TOKEN_ERROR", "the token could not be issued")
	default:
		writeJSON(w, http.StatusOK, tok)
	}
}
