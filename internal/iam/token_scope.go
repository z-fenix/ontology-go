package iam

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/acme/ontology/internal/auth"
)

// scopeSources lists, for each scope that grants access, the scopes of a token that justify passing it on.
var scopeSources = map[string][]string{
	auth.ScopeOntologyRead:  {auth.ScopeOntologyRead, "mcp:read"},
	auth.ScopeOntologyWrite: {auth.ScopeOntologyWrite, "mcp:write"},
	"mcp:read":              {"mcp:read", auth.ScopeOntologyRead},
	"mcp:write":             {"mcp:write", auth.ScopeOntologyWrite},
	auth.ScopeAgentExecute:  {auth.ScopeAgentExecute, auth.ScopeOntologyWrite},
}

// identityScopes only choose what a token says about its user.
var identityScopes = []string{"openid", "profile", "email", "groups", "offline_access"}

// coversScope reports whether a token with the scopes held may be turned into one with scope.
func coversScope(held []string, scope string) bool {
	if slices.Contains(identityScopes, scope) {
		return true
	}
	sources, ok := scopeSources[scope]
	if !ok {
		sources = []string{scope}
	}
	return slices.ContainsFunc(sources, func(s string) bool { return slices.Contains(held, s) })
}

// narrowScopes keeps the scopes that a token with the scopes held may pass on.
func narrowScopes(scopes, held []string) []string {
	return slices.DeleteFunc(slices.Clone(scopes), func(s string) bool { return !coversScope(held, s) })
}

// narrowOntologies intersects two limits on ontologies; nil means no limit.
func narrowOntologies(a, b []string) []string {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return slices.DeleteFunc(slices.Clone(a), func(o string) bool { return !slices.Contains(b, o) })
}

func scopesOf(claims map[string]any) []string {
	return strings.Fields(auth.Claims(claims).String("scope"))
}

// tokenOntologies returns the ontologies a token is limited to; nil means no limit.
func tokenOntologies(claims map[string]any) []string {
	if v, ok := claims["allowed_ontologies"]; !ok || v == nil {
		return nil
	}
	return append([]string{}, auth.Claims(claims).Strings("allowed_ontologies")...)
}

// tokenScopes returns the scopes of the caller's token. Browser sessions of the hosted pages are no tokens:
// the user is present and nothing is limited (limited = false).
func (cc *callerCtx) tokenScopes() (scopes []string, limited bool) {
	if _, ok := cc.Claims["scope"]; !ok {
		return nil, false
	}
	return scopesOf(cc.Claims), true
}

// mayGrant refuses to create a credential that can do more than the token that asks for it.
func (cc *callerCtx) mayGrant(w http.ResponseWriter, scopes []string) bool {
	held, limited := cc.tokenScopes()
	if !limited {
		return true
	}
	if onts := tokenOntologies(cc.Claims); onts != nil {
		writeErr(w, http.StatusForbidden, "INSUFFICIENT_SCOPE", "this token is limited to some ontologies and cannot create one for all of them; use the account page")
		return false
	}
	for _, s := range scopes {
		if !coversScope(held, s) {
			writeErr(w, http.StatusForbidden, "INSUFFICIENT_SCOPE", "this token does not have the scope "+s+" and cannot pass it on")
			return false
		}
	}
	return true
}

// isAdmin reports whether the request may administer IAM: its user is an administrator and, for tokens, the
// token was issued for administration.
func (h *Handler) isAdmin(ctx context.Context) bool {
	cc := callerFrom(ctx)
	if scopes, limited := cc.tokenScopes(); limited && !slices.Contains(scopes, auth.ScopeIAMAdmin) {
		return false
	}
	return h.Svc.IsPlatformAdmin(ctx, cc.Identity)
}
