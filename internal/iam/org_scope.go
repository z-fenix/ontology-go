package iam

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// isSuperPlatformAdmin reports whether cc belongs to the platform organization and holds
// deployment-wide platform administration privileges (not merely scoped org_admin).
func isSuperPlatformAdmin(cc *callerCtx) bool {
	if cc == nil || cc.Identity == nil || cc.Identity.User.OrgID != platformOrgID {
		return false
	}
	if containsStr(cc.Identity.EffectiveGroups, "sys_admin") || containsStr(cc.Identity.Roles, "platform_admin") {
		return true
	}
	// If the caller passed requireAdmin without org_admin-only role (e.g. OpenFGA iam_admin grant), allow platform scope.
	return !containsStr(cc.Identity.Roles, "org_admin")
}

// administersOrg reports whether an administrator may read or change data of orgID. The caller must
// already have passed requireAdmin: super-administrators of the platform organization administer every
// organization; org_admin and non-platform administrators administer only their own.
func administersOrg(cc *callerCtx, orgID string) bool {
	if isSuperPlatformAdmin(cc) {
		return true
	}
	return cc != nil && cc.Identity != nil && cc.Identity.User.OrgID == firstNonEmpty(orgID, platformOrgID)
}

func requireOrg(w http.ResponseWriter, cc *callerCtx, orgID string) bool {
	if administersOrg(cc, orgID) {
		return true
	}
	writeErr(w, http.StatusForbidden, "OUTSIDE_ORGANIZATION", "this resource belongs to another organization")
	return false
}

// requirePlatformOrgAdmin guards deployment-wide settings: organizations, signing keys and raw OpenFGA tuples.
func (h *Handler) requirePlatformOrgAdmin(next http.HandlerFunc) http.HandlerFunc {
	return h.requireAdmin(func(w http.ResponseWriter, r *http.Request) {
		if !isSuperPlatformAdmin(callerFrom(r.Context())) {
			writeErr(w, http.StatusForbidden, "PLATFORM_ADMIN_REQUIRED", "only administrators of the platform organization may do this")
			return
		}
		next(w, r)
	})
}

// listedOrg resolves the organization a list request covers from its orgId parameter. Only platform
// administrators may omit it to cover all organizations ("") or name another one.
func (h *Handler) listedOrg(w http.ResponseWriter, r *http.Request) (string, bool) {
	cc := callerFrom(r.Context())
	own, asked := cc.Identity.User.OrgID, strings.TrimSpace(r.URL.Query().Get("orgId"))
	if isSuperPlatformAdmin(cc) && h.isAdmin(r.Context()) {
		return asked, true
	}
	if asked != "" && asked != own {
		writeErr(w, http.StatusForbidden, "OUTSIDE_ORGANIZATION", "only your own organization can be listed")
		return "", false
	}
	return own, true
}

func (h *Handler) administeredRole(w http.ResponseWriter, r *http.Request, id string) (*Role, bool) {
	role, err := h.Svc.Store.GetRole(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "ROLE_NOT_FOUND", "role not found")
		return nil, false
	}
	return role, requireOrg(w, callerFrom(r.Context()), role.OrgID)
}

func (h *Handler) administeredProvider(w http.ResponseWriter, r *http.Request) (*IdentityProvider, bool) {
	idp, err := h.Svc.Store.GetIdentityProvider(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "PROVIDER_NOT_FOUND", "identity provider not found")
		return nil, false
	}
	return idp, requireOrg(w, callerFrom(r.Context()), idp.OrgID)
}

// administeredSubject checks that a user, group or role named in a request exists and is administered by the caller.
func (h *Handler) administeredSubject(w http.ResponseWriter, r *http.Request, subjectType, subjectID string) bool {
	org, found := "", false
	switch subjectType {
	case "user":
		if u, err := h.Svc.Store.GetUser(r.Context(), subjectID); err == nil {
			org, found = u.OrgID, true
		}
	case "group":
		if g, err := h.Svc.Store.GetGroup(r.Context(), subjectID); err == nil {
			org, found = g.OrgID, true
		}
	case "role":
		if role, err := h.Svc.Store.GetRole(r.Context(), subjectID); err == nil {
			org, found = role.OrgID, true
		}
	}
	if !found {
		writeErr(w, http.StatusNotFound, "SUBJECT_NOT_FOUND", "no such "+firstNonEmpty(subjectType, "subject"))
		return false
	}
	return requireOrg(w, callerFrom(r.Context()), org)
}

// mayGrantOn reports whether the caller may hand out permissions on an object. Platform resources belong to
// the platform organization; ontologies belong to the organizations that list them.
func (h *Handler) mayGrantOn(ctx context.Context, cc *callerCtx, objectType, objectID string) bool {
	if isSuperPlatformAdmin(cc) {
		return true
	}
	switch objectType {
	case "organization":
		return objectID == cc.Identity.User.OrgID
	case "application":
		app, err := h.Svc.Store.GetApplication(ctx, objectID)
		return err == nil && app.OrgID == cc.Identity.User.OrgID
	case "ontology":
		return cc.Identity.Org != nil && slices.Contains(cc.Identity.Org.AllowedOntologies, objectID)
	}
	return false
}

// directoryEntry is what members see of other accounts in their organization. Login state, clearances
// and markings are for administrators.
type directoryEntry struct {
	ID          string    `json:"id"`
	OrgID       string    `json:"orgId"`
	Username    string    `json:"username"`
	Email       string    `json:"email"`
	DisplayName string    `json:"displayName"`
	AvatarURL   string    `json:"avatarUrl,omitempty"`
	Kind        string    `json:"kind"`
	Status      string    `json:"status"`
	Groups      []string  `json:"groups,omitempty"`
	Roles       []string  `json:"roles,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

func directoryEntryOf(u User) directoryEntry {
	return directoryEntry{ID: u.ID, OrgID: u.OrgID, Username: u.Username, Email: u.Email, DisplayName: u.DisplayName,
		AvatarURL: u.AvatarURL, Kind: u.Kind, Status: u.Status, Groups: u.Groups, Roles: u.Roles, CreatedAt: u.CreatedAt}
}
