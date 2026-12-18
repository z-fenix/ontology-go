package iam

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
)

var (
	// ErrFederationLinkRequired reports an external identity whose username or email belongs to an existing
	// account that it is not linked to.
	ErrFederationLinkRequired = errors.New("an account with this username or email already exists; sign in to it and link this identity, or ask an administrator to link it")
	// ErrIdentityAlreadyLinked reports an external identity that is linked to another account.
	ErrIdentityAlreadyLinked = errors.New("this external identity is already linked to another account")
	// ErrIdentityOrganization reports an account and an identity provider of different organizations.
	ErrIdentityOrganization = errors.New("the account and the identity provider belong to different organizations")
)

// LinkIdentity lets an external identity sign in as userID. The caller has verified that the user owns both
// accounts, or is an administrator of the organization (actor).
func (s *Service) LinkIdentity(ctx context.Context, idp *IdentityProvider, userID, extSub string, profile map[string]any, actor, ip, ua string) error {
	u, err := s.Store.GetUser(ctx, userID)
	if err != nil {
		return err
	}
	if u.OrgID != idp.OrgID {
		return ErrIdentityOrganization
	}
	if cur, err := s.Store.FindUserIdentity(ctx, idp.ID, extSub); err == nil && cur.UserID != userID {
		return ErrIdentityAlreadyLinked
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if err := s.Store.UpsertUserIdentity(ctx, &UserIdentity{ProviderID: idp.ID, ExternalSubject: extSub, UserID: userID, RawProfile: profile}); err != nil {
		return err
	}
	s.audit(ctx, idp.OrgID, firstNonEmpty(actor, u.Username), "identity.link", "user", u.Username, "SUCCESS", ip, ua, map[string]any{"providerId": idp.ID, "externalSubject": extSub})
	return nil
}

func writeLinkErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrIdentityAlreadyLinked):
		writeErr(w, http.StatusConflict, "IDENTITY_ALREADY_LINKED", err.Error())
	case errors.Is(err, ErrIdentityOrganization):
		writeErr(w, http.StatusConflict, "IDENTITY_ORGANIZATION_MISMATCH", err.Error())
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "USER_NOT_FOUND", "no such account")
	default:
		writeErr(w, http.StatusInternalServerError, "LINK_FAILED", err.Error())
	}
}

// writeReauthErr answers a failed Reauthenticate. It uses 403, because the session itself stays valid.
func writeReauthErr(w http.ResponseWriter, err error) {
	code := "REAUTHENTICATION_FAILED"
	switch {
	case errors.Is(err, ErrMFARequired):
		code = "MFA_REQUIRED"
	case errors.Is(err, ErrAccountLocked):
		code = "ACCOUNT_LOCKED"
	case errors.Is(err, ErrNoLocalCredentials):
		code = "NO_LOCAL_CREDENTIALS"
	}
	writeErr(w, http.StatusForbidden, code, err.Error())
}

func (h *Handler) handleListMyIdentities(w http.ResponseWriter, r *http.Request) {
	list, err := h.Svc.Store.ListUserIdentities(r.Context(), "", callerFrom(r.Context()).Identity.User.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"identities": list})
}

// handleLinkMyIdentity links an external identity to the signed-in account. OAuth providers answer with the
// URL where the user proves the external account; LDAP verifies the directory credentials directly.
func (h *Handler) handleLinkMyIdentity(w http.ResponseWriter, r *http.Request) {
	user := callerFrom(r.Context()).Identity.User
	var req struct {
		Password         string `json:"password"`
		MFACode          string `json:"mfaCode"`
		ExternalUsername string `json:"externalUsername"` // LDAP only
		ExternalPassword string `json:"externalPassword"` // LDAP only
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	// The browser returns from the provider with its cookie only, so the link is bound to that session.
	if s := h.sessionIdentity(r); s == nil || s.User.ID != user.ID {
		writeErr(w, http.StatusForbidden, "BROWSER_SESSION_REQUIRED", "identities can only be linked from a signed-in browser session")
		return
	}
	idp, err := h.Svc.Store.GetIdentityProvider(r.Context(), chi.URLParam(r, "providerId"))
	if err != nil || !idp.Enabled || idp.OrgID != user.OrgID {
		writeErr(w, http.StatusNotFound, "PROVIDER_NOT_FOUND", "identity provider not found")
		return
	}
	if err := h.Svc.Reauthenticate(r.Context(), user.ID, req.Password, req.MFACode, clientIP(r), r.UserAgent()); err != nil {
		writeReauthErr(w, err)
		return
	}
	if idp.ProviderType == ProviderLDAP {
		_, dn, profile, err := h.Svc.bindLDAPUser(r.Context(), idp.ID, req.ExternalUsername, req.ExternalPassword, clientIP(r), r.UserAgent())
		if err != nil {
			writeErr(w, http.StatusForbidden, "LDAP_AUTH_FAILED", err.Error())
			return
		}
		if err := h.Svc.LinkIdentity(r.Context(), idp, user.ID, dn, profile, "", clientIP(r), r.UserAgent()); err != nil {
			writeLinkErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"linked": true})
		return
	}
	cb := h.issuerFor(r) + "/auth/federation/" + url.PathEscape(idp.ID) + "/callback"
	target, err := h.Svc.federationStart(r.Context(), idp.ID, cb, FederationState{ReturnTo: "/account", LinkUserID: user.ID, LinkSession: SHA256Hex(browserSessionID(r))})
	if err != nil {
		writeErr(w, http.StatusBadRequest, "FEDERATION_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"authorizeUrl": target})
}

func (h *Handler) handleListProviderIdentities(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.administeredProvider(w, r)
	if !ok {
		return
	}
	list, err := h.Svc.Store.ListUserIdentities(r.Context(), idp.ID, "")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"identities": list})
}

func (h *Handler) handleLinkProviderIdentity(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.administeredProvider(w, r)
	if !ok {
		return
	}
	var req struct {
		UserID          string `json:"userId"`
		ExternalSubject string `json:"externalSubject"`
	}
	if err := decodeJSON(r, &req); err != nil || strings.TrimSpace(req.UserID) == "" || strings.TrimSpace(req.ExternalSubject) == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_LINK", "userId and externalSubject are required")
		return
	}
	actor := callerFrom(r.Context()).Identity.User.Username
	if err := h.Svc.LinkIdentity(r.Context(), idp, req.UserID, strings.TrimSpace(req.ExternalSubject), nil, actor, clientIP(r), r.UserAgent()); err != nil {
		writeLinkErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"linked": true})
}

func (h *Handler) handleUnlinkProviderIdentity(w http.ResponseWriter, r *http.Request) {
	idp, ok := h.administeredProvider(w, r)
	if !ok {
		return
	}
	sub := r.URL.Query().Get("externalSubject")
	cur, err := h.Svc.Store.FindUserIdentity(r.Context(), idp.ID, sub)
	if err == nil {
		err = h.Svc.Store.DeleteUserIdentity(r.Context(), idp.ID, sub)
	}
	if errors.Is(err, ErrNotFound) {
		writeErr(w, http.StatusNotFound, "IDENTITY_NOT_FOUND", fmt.Sprintf("no identity %q is linked through this provider", sub))
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	_ = h.Svc.Store.RevokeAllUserSessions(r.Context(), cur.UserID)
	h.Svc.audit(r.Context(), idp.OrgID, callerFrom(r.Context()).Identity.User.Username, "identity.unlink", "user", cur.UserID, "SUCCESS", clientIP(r), r.UserAgent(),
		map[string]any{"providerId": idp.ID, "externalSubject": sub})
	writeJSON(w, http.StatusOK, map[string]any{"unlinked": true})
}
