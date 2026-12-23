package iam

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// GenerateSCIMToken creates a tenant-scoped SCIM 2.0 bearer token (`onto_scim_<prefix>_<secret>`).
func GenerateSCIMToken() (rawToken, prefix, hash string) {
	prefix = strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	secret := RandomToken(32)
	rawToken = "onto_scim_" + prefix + "_" + secret
	hash = SHA256Hex(rawToken)
	return rawToken, "onto_scim_" + prefix, hash
}

// CreateSCIMToken issues a new tenant-locked SCIM bearer token, persisting only its SHA-256 hash.
func (s *Service) CreateSCIMToken(ctx context.Context, orgID, name, description, actorID string, expiresInDays int, ip, ua string) (*SCIMToken, string, error) {
	if orgID == "" {
		orgID = "default"
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", errors.New("token name is required")
	}
	if _, err := s.Store.GetOrganization(ctx, orgID); err != nil {
		return nil, "", fmt.Errorf("organization %q not found", orgID)
	}
	raw, prefix, hash := GenerateSCIMToken()
	tok := &SCIMToken{
		ID:          "scim_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		OrgID:       orgID,
		Name:        name,
		TokenPrefix: prefix,
		TokenHash:   hash,
		Description: strings.TrimSpace(description),
		Status:      SCIMTokenStatusActive,
		CreatedBy:   actorID,
		CreatedAt:   time.Now().UTC(),
	}
	if expiresInDays > 0 {
		exp := time.Now().UTC().AddDate(0, 0, expiresInDays)
		tok.ExpiresAt = &exp
	}
	if err := s.Store.CreateSCIMToken(ctx, tok); err != nil {
		return nil, "", err
	}
	s.audit(ctx, orgID, actorID, "scim.token_created", "scim_token", tok.ID, "SUCCESS", ip, ua, map[string]any{
		"name":        tok.Name,
		"tokenPrefix": tok.TokenPrefix,
		"expiresAt":   tok.ExpiresAt,
	})
	return tok, raw, nil
}

// ListSCIMTokens lists all SCIM bearer tokens for an organization (hashes are never serialized).
func (s *Service) ListSCIMTokens(ctx context.Context, orgID string) ([]SCIMToken, error) {
	if orgID == "" {
		orgID = "default"
	}
	return s.Store.ListSCIMTokens(ctx, orgID)
}

// RevokeSCIMToken immediately revokes a SCIM bearer token scoped to orgID and records an audit entry.
func (s *Service) RevokeSCIMToken(ctx context.Context, orgID, id, actorID, ip, ua string) error {
	if orgID == "" {
		orgID = "default"
	}
	if err := s.Store.RevokeSCIMToken(ctx, orgID, id); err != nil {
		return err
	}
	s.audit(ctx, orgID, actorID, "scim.token_revoked", "scim_token", id, "SUCCESS", ip, ua, nil)
	return nil
}

// AuthenticateSCIMToken verifies a raw SCIM bearer token, enforces active status & expiration,
// ensures the owning organization is ACTIVE, and updates last_used_at.
func (s *Service) AuthenticateSCIMToken(ctx context.Context, rawBearer string) (*SCIMToken, error) {
	rawBearer = strings.TrimSpace(rawBearer)
	if rawBearer == "" {
		return nil, errors.New("missing SCIM bearer token")
	}
	tok, err := s.Store.GetSCIMTokenByHash(ctx, SHA256Hex(rawBearer))
	if err != nil {
		return nil, errors.New("invalid SCIM bearer token")
	}
	if tok.Status != SCIMTokenStatusActive || tok.RevokedAt != nil {
		return nil, errors.New("SCIM bearer token has been revoked")
	}
	if tok.ExpiresAt != nil && tok.ExpiresAt.Before(time.Now().UTC()) {
		return nil, errors.New("SCIM bearer token has expired")
	}
	if org, err := s.Store.GetOrganization(ctx, tok.OrgID); err != nil || !strings.EqualFold(org.Status, "ACTIVE") {
		return nil, errors.New("SCIM organization is inactive")
	}
	_ = s.Store.TouchSCIMToken(ctx, tok.OrgID, tok.ID)
	return tok, nil
}

// ---------- IAM Admin HTTP Handlers for SCIM 2.0 Token Management ----------

func (h *Handler) handleListSCIMTokens(w http.ResponseWriter, r *http.Request) {
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	if orgID == "" {
		orgID = callerFrom(r.Context()).Identity.User.OrgID
	}
	tokens, err := h.Svc.ListSCIMTokens(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SCIM_TOKENS_LIST_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"orgId":    orgID,
		"endpoint": strings.TrimRight(h.issuerFor(r), "/") + "/scim/v2",
		"tokens":   tokens,
	})
}

func (h *Handler) handleCreateSCIMToken(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var req struct {
		OrgID         string `json:"orgId"`
		Name          string `json:"name"`
		Description   string `json:"description"`
		ExpiresInDays int    `json:"expiresInDays"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	orgID := firstNonEmpty(req.OrgID, cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	if h.maybeGuardSecurityChange(w, r, orgID, SecChangeSCIMToken, req.Name, map[string]any{
		"op":            "create",
		"name":          req.Name,
		"description":   req.Description,
		"expiresInDays": req.ExpiresInDays,
	}, fmt.Sprintf("Issue SCIM 2.0 bearer token %q", req.Name)) {
		return
	}
	tok, raw, err := h.Svc.CreateSCIMToken(
		r.Context(), orgID, req.Name, req.Description, cc.Identity.User.Username,
		req.ExpiresInDays, clientIP(r), r.UserAgent(),
	)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "SCIM_TOKEN_CREATE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":    tok,
		"secret":   raw,
		"endpoint": strings.TrimRight(h.issuerFor(r), "/") + "/scim/v2",
	})
}

func (h *Handler) handleRevokeSCIMToken(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	orgID := firstNonEmpty(r.URL.Query().Get("orgId"), cc.Identity.User.OrgID)
	if !requireOrg(w, cc, orgID) {
		return
	}
	if h.maybeGuardSecurityChange(w, r, orgID, SecChangeSCIMToken, id, map[string]any{
		"op": "revoke",
	}, fmt.Sprintf("Revoke SCIM 2.0 bearer token %s", id)) {
		return
	}
	if err := h.Svc.RevokeSCIMToken(r.Context(), orgID, id, cc.Identity.User.Username, clientIP(r), r.UserAgent()); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "SCIM_TOKEN_NOT_FOUND", "SCIM token not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "SCIM_TOKEN_REVOKE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "REVOKED", "id": id})
}
