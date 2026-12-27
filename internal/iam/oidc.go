package iam

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/metrics"
)

const ssoCookieName = "onto_iam_session"

func (h *Handler) handleDiscovery(w http.ResponseWriter, r *http.Request) {
	iss := h.issuerFor(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                iss,
		"authorization_endpoint":                iss + "/oauth/authorize",
		"token_endpoint":                        iss + "/oauth/token",
		"userinfo_endpoint":                     iss + "/oauth/userinfo",
		"jwks_uri":                              iss + "/.well-known/jwks.json",
		"revocation_endpoint":                   iss + "/oauth/revoke",
		"introspection_endpoint":                iss + "/oauth/introspect",
		"device_authorization_endpoint":         iss + "/oauth/device_authorization",
		"end_session_endpoint":                  iss + "/oauth/logout",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256", "ES256", "SM2"},
		"code_challenge_methods_supported":      []string{"S256"},
		"grant_types_supported": []string{
			"authorization_code",
			"refresh_token",
			"client_credentials",
			"password",
			"urn:ietf:params:oauth:grant-type:token-exchange",
			"urn:ietf:params:oauth:grant-type:device_code",
		},
		"scopes_supported": []string{
			"openid", "profile", "email", "groups", "offline_access",
			"ontology:read", "ontology:write", "mcp:read", "mcp:write", "agent:execute", "iam:admin",
		},
		"token_endpoint_auth_methods_supported":         []string{"none", "client_secret_post", "client_secret_basic"},
		"revocation_endpoint_auth_methods_supported":    []string{"none", "client_secret_post", "client_secret_basic"},
		"introspection_endpoint_auth_methods_supported": []string{"client_secret_post", "client_secret_basic"},
		"claims_supported":                              []string{"sub", "iss", "aud", "exp", "iat", "jti", "name", "email", "groups", "roles", "clearance", "markings", "org", "org_id", "actor_kind", "act"},
	})
}

func (h *Handler) handleJWKS(w http.ResponseWriter, r *http.Request) {
	keys, err := h.Svc.JWKS(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "JWKS_ERROR", err.Error())
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=60")
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (h *Handler) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clientID := strings.TrimSpace(q.Get("client_id"))
	redirectURI := strings.TrimSpace(q.Get("redirect_uri"))
	responseType := strings.TrimSpace(q.Get("response_type"))
	scope := strings.TrimSpace(q.Get("scope"))
	state := q.Get("state")
	nonce := q.Get("nonce")
	challenge := strings.TrimSpace(q.Get("code_challenge"))
	challengeMethod := strings.TrimSpace(q.Get("code_challenge_method"))
	prompt := strings.TrimSpace(q.Get("prompt"))

	if responseType == "" {
		responseType = "code"
	}
	if responseType != "code" {
		writeOAuthErr(w, http.StatusBadRequest, "unsupported_response_type", "only response_type=code is supported")
		return
	}
	app, err := h.Svc.Store.GetApplication(r.Context(), clientID)
	if err != nil || !app.Enabled {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_client", "unknown or disabled client_id")
		return
	}
	if !containsStr(app.RedirectURIs, redirectURI) {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uri is not registered for this application")
		return
	}
	if !containsStr(app.GrantTypes, GrantAuthorizationCode) {
		redirectOAuthError(w, r, redirectURI, state, "unauthorized_client", "the grant type "+GrantAuthorizationCode+" is not enabled for this application")
		return
	}
	if app.RequirePKCE && challenge == "" {
		redirectOAuthError(w, r, redirectURI, state, "invalid_request", "PKCE code_challenge is required")
		return
	}
	if challenge != "" && challengeMethod != "" && !strings.EqualFold(challengeMethod, "S256") {
		redirectOAuthError(w, r, redirectURI, state, "invalid_request", "only S256 code_challenge_method is supported")
		return
	}

	// Check active SSO browser session cookie unless prompt=login forces re-authentication.
	res := h.sessionIdentity(r)
	if res == nil || prompt == "login" {
		// Strip prompt=login from return_to and clear any prior SSO cookie so completing login
		// redirects back cleanly to issue the authorization code without looping.
		nextURL := *r.URL
		nq := nextURL.Query()
		if prompt == "login" {
			nq.Del("prompt")
			http.SetCookie(w, h.sessionCookie(r, "", -1))
		}
		nextURL.RawQuery = nq.Encode()
		loginURL := "/login?return_to=" + url.QueryEscape(nextURL.RequestURI())
		if lang := strings.TrimSpace(q.Get("lang")); lang != "" {
			loginURL += "&lang=" + url.QueryEscape(lang)
		}
		http.Redirect(w, r, loginURL, http.StatusFound)
		return
	}

	// If application requires explicit consent and not yet approved, render consent UI.
	if app.RequireConsent && !h.Svc.consentGiven(browserSessionID(r), q) {
		q.Del("consent")
		http.Redirect(w, r, "/authorize?"+q.Encode(), http.StatusFound)
		return
	}

	scopes := filterScopes(strings.Fields(scope), app.AllowedScopes)
	code := "ac_" + RandomToken(24)
	ac := &AuthCode{
		Code:                code,
		ClientID:            app.ClientID,
		UserID:              res.User.ID,
		RedirectURI:         redirectURI,
		Scopes:              scopes,
		Nonce:               nonce,
		CodeChallenge:       challenge,
		CodeChallengeMethod: firstNonEmpty(challengeMethod, "S256"),
		ExpiresAt:           time.Now().UTC().Add(5 * time.Minute),
	}
	if err := h.Svc.Store.CreateAuthCode(r.Context(), ac); err != nil {
		redirectOAuthError(w, r, redirectURI, state, "server_error", "failed to create authorization code")
		return
	}
	h.Svc.audit(r.Context(), res.User.OrgID, res.User.Username, "oauth.authorize", "application", app.ClientID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"scopes": scopes})
	target, _ := url.Parse(redirectURI)
	tq := target.Query()
	tq.Set("code", code)
	if state != "" {
		tq.Set("state", state)
	}
	target.RawQuery = tq.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound)
}

func (h *Handler) handleToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")

	params, err := parseTokenParams(r)
	if err != nil {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	grantType := params.Get("grant_type")
	clientID, clientSecret := extractClientCreds(r, params)

	switch grantType {
	case GrantAuthorizationCode:
		h.grantAuthorizationCode(w, r, params, clientID, clientSecret)
	case GrantRefreshToken:
		h.grantRefreshToken(w, r, params, clientID, clientSecret)
	case GrantClientCredentials:
		h.grantClientCredentials(w, r, params, clientID, clientSecret)
	case GrantTokenExchange:
		h.grantTokenExchange(w, r, params, clientID, clientSecret)
	case GrantDeviceCode:
		h.grantDeviceCode(w, r, params, clientID, clientSecret)
	case GrantPassword:
		h.grantPassword(w, r, params, clientID, clientSecret)
	default:
		writeOAuthErr(w, http.StatusBadRequest, "unsupported_grant_type", "unsupported grant_type: "+grantType)
	}
}

func (h *Handler) grantAuthorizationCode(w http.ResponseWriter, r *http.Request, params url.Values, clientID, clientSecret string) {
	code := strings.TrimSpace(params.Get("code"))
	redirectURI := strings.TrimSpace(params.Get("redirect_uri"))
	verifier := strings.TrimSpace(params.Get("code_verifier"))
	if code == "" || clientID == "" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "code and client_id are required")
		return
	}
	app, err := h.authenticateClient(r.Context(), clientID, clientSecret, false)
	if err != nil {
		writeOAuthErr(w, http.StatusUnauthorized, "invalid_client", err.Error())
		return
	}
	if !requireGrant(w, app, GrantAuthorizationCode) {
		return
	}
	ac, err := h.Svc.Store.ConsumeAuthCode(r.Context(), code)
	if err != nil {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "authorization code invalid, expired, or already used")
		return
	}
	if ac.ClientID != app.ClientID || (redirectURI != "" && ac.RedirectURI != redirectURI) {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "client_id or redirect_uri mismatch")
		return
	}
	if ac.CodeChallenge != "" || app.RequirePKCE {
		if !VerifyPKCE(verifier, ac.CodeChallenge, ac.CodeChallengeMethod) {
			writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "PKCE code_verifier verification failed")
			return
		}
	}
	res, err := h.Svc.ResolveIdentity(r.Context(), ac.UserID)
	if err != nil || res.User.Status != UserStatusActive {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "user account unavailable")
		return
	}
	tok, err := h.Svc.IssueTokens(r.Context(), res, IssueOptions{
		ClientID:     app.ClientID,
		Scopes:       ac.Scopes,
		Nonce:        ac.Nonce,
		IssueRefresh: containsStr(app.GrantTypes, GrantRefreshToken),
		IPAddr:       clientIP(r),
		UserAgent:    r.UserAgent(),
	})
	if err != nil {
		writeOAuthErr(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, tok)
}

func (h *Handler) grantRefreshToken(w http.ResponseWriter, r *http.Request, params url.Values, clientID, clientSecret string) {
	rt := strings.TrimSpace(params.Get("refresh_token"))
	if rt == "" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "refresh_token is required")
		return
	}
	sess, err := h.Svc.Store.GetSessionByRefreshHash(r.Context(), SHA256Hex(rt))
	if err != nil {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "invalid refresh_token")
		return
	}
	if sess.RevokedAt != nil {
		// Reuse detection: revoke entire token family immediately.
		if sess.TokenFamilyID != "" {
			_ = h.Svc.Store.RevokeSessionFamily(r.Context(), sess.TokenFamilyID)
		}
		h.Svc.audit(r.Context(), sess.OrgID, sess.Username, "oauth.refresh_reuse", "session", sess.ID, "DENIED", clientIP(r), r.UserAgent(), map[string]any{"familyId": sess.TokenFamilyID})
		writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "refresh_token revoked (reuse detected; session family terminated)")
		return
	}
	if time.Now().After(sess.ExpiresAt) {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "refresh_token expired")
		return
	}
	if clientID != "" && sess.ClientID != "" && clientID != sess.ClientID {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "client_id mismatch")
		return
	}
	if sess.ClientID != "" {
		app, err := h.authenticateClient(r.Context(), sess.ClientID, clientSecret, false)
		if err != nil {
			writeOAuthErr(w, http.StatusUnauthorized, "invalid_client", err.Error())
			return
		}
		if !requireGrant(w, app, GrantRefreshToken) {
			return
		}
	}
	res, err := h.Svc.ResolveIdentity(r.Context(), sess.UserID)
	if err != nil || res.User.Status != UserStatusActive {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "user disabled or missing")
		return
	}
	// Rotate: mark old session revoked and issue new session in the same token family.
	_ = h.Svc.Store.RevokeSession(r.Context(), sess.ID)
	tok, err := h.Svc.IssueTokens(r.Context(), res, IssueOptions{
		ClientID:       sess.ClientID,
		Scopes:         sess.Scopes,
		ImpersonatorID: sess.ImpersonatorID,
		IssueRefresh:   true,
		FamilyID:       sess.TokenFamilyID,
		IPAddr:         clientIP(r),
		UserAgent:      r.UserAgent(),
	})
	if err != nil {
		writeOAuthErr(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, tok)
}

// clientIDPrefix starts the username of an application that signs in as itself: client:<client ID>.
const clientIDPrefix = "client:"

// identity is who an application is when it signs in as itself.
func (a *Application) identity() *ResolvedIdentity {
	return &ResolvedIdentity{
		User: &User{
			ID:          "svc-" + a.ClientID,
			OrgID:       a.OrgID,
			Username:    clientIDPrefix + a.ClientID,
			DisplayName: a.DisplayName,
			Kind:        "SERVICE",
			Status:      UserStatusActive,
		},
		EffectiveGroups:    []string{"service"},
		EffectiveClearance: ClearanceInternal,
	}
}

func (h *Handler) grantClientCredentials(w http.ResponseWriter, r *http.Request, params url.Values, clientID, clientSecret string) {
	app, err := h.authenticateClient(r.Context(), clientID, clientSecret, true)
	if err != nil {
		writeOAuthErr(w, http.StatusUnauthorized, "invalid_client", err.Error())
		return
	}
	if !requireGrant(w, app, GrantClientCredentials) {
		return
	}
	scopes := filterScopes(strings.Fields(params.Get("scope")), app.AllowedScopes)
	tok, err := h.Svc.IssueTokens(r.Context(), app.identity(), IssueOptions{
		ClientID: app.ClientID,
		Scopes:   scopes,
	})
	if err != nil {
		writeOAuthErr(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	h.Svc.audit(r.Context(), app.OrgID, "client:"+app.ClientID, "oauth.client_credentials", "application", app.ClientID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"scopes": scopes})
	writeJSON(w, http.StatusOK, tok)
}

// grantTokenExchange implements RFC 8693 Token Exchange for AI Agent & MCP `act.sub` delegation.
func (h *Handler) grantTokenExchange(w http.ResponseWriter, r *http.Request, params url.Values, clientID, clientSecret string) {
	app, err := h.authenticateClient(r.Context(), clientID, clientSecret, true)
	if err != nil {
		writeOAuthErr(w, http.StatusUnauthorized, "invalid_client", err.Error())
		return
	}
	if !requireGrant(w, app, GrantTokenExchange) {
		return
	}
	subjectToken := strings.TrimSpace(params.Get("subject_token"))
	if subjectToken == "" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "subject_token is required")
		return
	}
	subject, subjectRes, err := h.Svc.VerifyToken(r.Context(), subjectToken)
	if err != nil {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "invalid subject_token: "+err.Error())
		return
	}
	actSub := firstNonEmpty(strings.TrimSpace(params.Get("actor_subject")), "agent:"+app.ClientID)
	var auds []string
	if aud := strings.TrimSpace(params.Get("audience")); aud != "" {
		auds = strings.Fields(aud)
	}
	if resURI := strings.TrimSpace(params.Get("resource")); resURI != "" && !containsStr(auds, resURI) {
		auds = append(auds, resURI)
	}
	// Delegation never adds rights: the new token gets no scope and no ontology the subject token lacks.
	scopes := narrowScopes(filterScopes(strings.Fields(params.Get("scope")), app.AllowedScopes), scopesOf(subject))
	if len(scopes) == 0 || !slices.ContainsFunc(scopes, func(s string) bool { return s != "openid" }) {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_scope", "the subject token has none of the requested scopes")
		return
	}
	if len(narrowOntologies(append([]string{}, app.AllowedOntologies...), tokenOntologies(subject))) == 0 {
		h.Svc.audit(r.Context(), subjectRes.User.OrgID, actSub, "oauth.token_exchange", "user", subjectRes.User.Username, "DENIED", clientIP(r), r.UserAgent(), map[string]any{"clientId": app.ClientID, "reason": "no ontology granted"})
		writeOAuthErr(w, http.StatusBadRequest, "invalid_target", "an administrator has not granted the agent "+app.ClientID+" any ontology that the subject token covers")
		return
	}
	tok, err := h.Svc.IssueTokens(r.Context(), subjectRes, IssueOptions{
		ClientID:   app.ClientID,
		Audiences:  auds,
		Scopes:     scopes,
		Ontologies: tokenOntologies(subject),
		ActSub:     actSub,
	})
	if err != nil {
		writeOAuthErr(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	tok.IssuedTokenType = "urn:ietf:params:oauth:token-type:access_token"
	h.Svc.audit(r.Context(), subjectRes.User.OrgID, actSub, "oauth.token_exchange", "user", subjectRes.User.Username, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"clientId": app.ClientID, "scopes": scopes})
	writeJSON(w, http.StatusOK, tok)
}

func (h *Handler) handleDeviceAuthorization(w http.ResponseWriter, r *http.Request) {
	params, err := parseTokenParams(r)
	if err != nil {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	clientID := firstNonEmpty(strings.TrimSpace(params.Get("client_id")), "ontology-cli")
	app, err := h.Svc.Store.GetApplication(r.Context(), clientID)
	if err != nil || !app.Enabled {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_client", "unknown or disabled client_id")
		return
	}
	if !requireGrant(w, app, GrantDeviceCode) {
		return
	}
	scopes := filterScopes(strings.Fields(params.Get("scope")), app.AllowedScopes)
	dc := &DeviceCode{
		DeviceCode: "dev_" + RandomToken(24),
		UserCode:   RandomUserCode(),
		ClientID:   app.ClientID,
		Scopes:     scopes,
		Status:     "PENDING",
		IntervalS:  2,
		ExpiresAt:  time.Now().UTC().Add(10 * time.Minute),
	}
	if err := h.Svc.Store.CreateDeviceCode(r.Context(), dc); err != nil {
		writeOAuthErr(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	iss := h.issuerFor(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"device_code":               dc.DeviceCode,
		"user_code":                 dc.UserCode,
		"verification_uri":          iss + "/device",
		"verification_uri_complete": iss + "/device?user_code=" + url.QueryEscape(dc.UserCode),
		"expires_in":                600,
		"interval":                  dc.IntervalS,
	})
}

func (h *Handler) grantDeviceCode(w http.ResponseWriter, r *http.Request, params url.Values, clientID, clientSecret string) {
	code := strings.TrimSpace(params.Get("device_code"))
	if code == "" {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", "device_code is required")
		return
	}
	dc, err := h.Svc.Store.GetDeviceCode(r.Context(), code)
	if err != nil {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "unknown device_code")
		return
	}
	if clientID != "" && dc.ClientID != clientID {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "client_id mismatch")
		return
	}
	app, err := h.authenticateClient(r.Context(), dc.ClientID, clientSecret, false)
	if err != nil {
		writeOAuthErr(w, http.StatusUnauthorized, "invalid_client", err.Error())
		return
	}
	if !requireGrant(w, app, GrantDeviceCode) {
		return
	}
	if time.Now().After(dc.ExpiresAt) {
		writeOAuthErr(w, http.StatusBadRequest, "expired_token", "device code expired")
		return
	}
	switch dc.Status {
	case "PENDING":
		writeOAuthErr(w, http.StatusBadRequest, "authorization_pending", "waiting for user approval in browser")
		return
	case "DENIED":
		writeOAuthErr(w, http.StatusBadRequest, "access_denied", "user denied the device login request")
		return
	case "CONSUMED":
		writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "device_code already consumed")
		return
	case "APPROVED":
		dc.Status = "CONSUMED"
		_ = h.Svc.Store.UpdateDeviceCode(r.Context(), dc)
		res, err := h.Svc.ResolveIdentity(r.Context(), dc.UserID)
		if err != nil || res.User.Status != UserStatusActive {
			writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "user account unavailable")
			return
		}
		tok, err := h.Svc.IssueTokens(r.Context(), res, IssueOptions{
			ClientID:     dc.ClientID,
			Scopes:       dc.Scopes,
			IssueRefresh: containsStr(app.GrantTypes, GrantRefreshToken),
			IPAddr:       clientIP(r),
			UserAgent:    r.UserAgent(),
		})
		if err != nil {
			writeOAuthErr(w, http.StatusInternalServerError, "server_error", err.Error())
			return
		}
		h.Svc.audit(r.Context(), res.User.OrgID, res.User.Username, "oauth.device_login", "application", dc.ClientID, "SUCCESS", clientIP(r), r.UserAgent(), nil)
		writeJSON(w, http.StatusOK, tok)
	}
}

func (h *Handler) grantPassword(w http.ResponseWriter, r *http.Request, params url.Values, clientID, clientSecret string) {
	if clientID == "" {
		clientID = "ontology-cli"
	}
	app, err := h.authenticateClient(r.Context(), clientID, clientSecret, false)
	if err != nil {
		writeOAuthErr(w, http.StatusUnauthorized, "invalid_client", err.Error())
		return
	}
	if !requireGrant(w, app, GrantPassword) {
		return
	}
	res, err := h.Svc.AuthenticateUser(r.Context(), params.Get("username"), params.Get("password"), params.Get("mfa_code"), clientIP(r), r.UserAgent())
	if err != nil {
		if errors.Is(err, ErrMFARequired) {
			writeOAuthErr(w, http.StatusUnauthorized, "mfa_required", err.Error())
			return
		}
		writeOAuthErr(w, http.StatusUnauthorized, "invalid_grant", err.Error())
		return
	}
	scopes := filterScopes(strings.Fields(params.Get("scope")), app.AllowedScopes)
	tok, err := h.Svc.IssueTokens(r.Context(), res, IssueOptions{
		ClientID:     app.ClientID,
		Scopes:       scopes,
		IssueRefresh: containsStr(app.GrantTypes, GrantRefreshToken),
		IPAddr:       clientIP(r),
		UserAgent:    r.UserAgent(),
	})
	if err != nil {
		writeOAuthErr(w, http.StatusInternalServerError, "server_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, tok)
}

// handleRevoke implements RFC 7009: a client revokes the tokens that were issued to it. Public clients identify
// themselves by client_id. A token that is unknown, expired or not ours needs no revocation and is no error.
func (h *Handler) handleRevoke(w http.ResponseWriter, r *http.Request) {
	params, err := parseTokenParams(r)
	if err != nil {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	clientID, clientSecret := extractClientCreds(r, params)
	app, err := h.authenticateClient(r.Context(), clientID, clientSecret, false)
	if err != nil {
		writeOAuthErr(w, http.StatusUnauthorized, "invalid_client", err.Error())
		return
	}
	tok := strings.TrimSpace(params.Get("token"))
	if strings.HasPrefix(tok, "onto_pat_") {
		writeOAuthErr(w, http.StatusBadRequest, "unsupported_token_type", "a personal access token belongs to no client; revoke it on the account page")
		return
	}
	if strings.HasPrefix(tok, "onto_rt_") {
		sess, err := h.Svc.Store.GetSessionByRefreshHash(r.Context(), SHA256Hex(tok))
		if errors.Is(err, ErrNotFound) {
			w.WriteHeader(http.StatusOK)
			return
		}
		if err == nil && sess.ClientID != app.ClientID {
			h.refuseRevocation(w, r, app, sess.OrgID, "session", sess.ID)
			return
		}
		if err == nil {
			err = h.Svc.Store.RevokeSession(r.Context(), sess.ID)
		}
		if err != nil {
			writeOAuthErr(w, http.StatusServiceUnavailable, "temporarily_unavailable", "the token was not revoked; try again")
			return
		}
		metrics.CountIAMTokenRevoked("oauth_refresh_revoke")
		h.Svc.audit(r.Context(), sess.OrgID, sess.Username, "oauth.revoke", "session", sess.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"clientId": app.ClientID})
		w.WriteHeader(http.StatusOK)
		return
	}
	// The audience does not matter here: tokens for other resources are revoked too.
	audiences := auth.Claims(ParseUnverifiedJWTClaims(tok)).Strings("aud")
	claims, err := h.Svc.verifyJWT(r.Context(), tok, audiences)
	if errors.Is(err, errSigningKeysUnavailable) {
		writeOAuthErr(w, http.StatusServiceUnavailable, "temporarily_unavailable", "the token was not revoked; try again")
		return
	}
	jti := claims.String("jti")
	if err != nil || jti == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	org, sub := claims.String("org"), claims.String("sub")
	if claims.String("azp") != app.ClientID {
		h.refuseRevocation(w, r, app, org, "token", jti)
		return
	}
	exp, _ := claims["exp"].(float64)
	if err := h.Svc.Store.AddRevokedToken(r.Context(), RevokedToken{JTI: jti, UserID: sub, Reason: "oauth_revoke", ExpiresAt: time.Unix(int64(exp), 0).UTC()}); err != nil {
		writeOAuthErr(w, http.StatusServiceUnavailable, "temporarily_unavailable", "the token was not revoked; try again")
		return
	}
	metrics.CountIAMTokenRevoked("oauth_access_revoke")
	h.Svc.notifyIAM(r.Context(), "token_revoked:"+jti)
	h.Svc.audit(r.Context(), org, sub, "oauth.revoke", "token", jti, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{"clientId": app.ClientID})
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) refuseRevocation(w http.ResponseWriter, r *http.Request, app *Application, orgID, kind, id string) {
	h.Svc.audit(r.Context(), orgID, "client:"+app.ClientID, "oauth.revoke", kind, id, "DENIED", clientIP(r), r.UserAgent(), map[string]any{"reason": "issued to another client"})
	writeOAuthErr(w, http.StatusBadRequest, "invalid_grant", "the token was not issued to this client")
}

// handleIntrospect implements RFC 7662 for platform services, which show the service token, and for clients with
// a secret. A client learns about tokens of its own organization only; every other token looks inactive.
func (h *Handler) handleIntrospect(w http.ResponseWriter, r *http.Request) {
	params, err := parseTokenParams(r)
	if err != nil {
		writeOAuthErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var app *Application
	if !h.fromPlatformService(r) {
		clientID, clientSecret := extractClientCreds(r, params)
		if app, err = h.authenticateClient(r.Context(), clientID, clientSecret, true); err != nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="iam"`)
			writeOAuthErr(w, http.StatusUnauthorized, "invalid_client", err.Error())
			return
		}
	}
	claims, res, err := h.Svc.VerifyToken(r.Context(), params.Get("token"))
	if err != nil || (app != nil && res.User.OrgID != app.OrgID) {
		writeJSON(w, http.StatusOK, map[string]any{"active": false})
		return
	}
	out := map[string]any{
		"active":    true,
		"sub":       res.User.Username,
		"uid":       res.User.ID,
		"org":       res.User.OrgID,
		"groups":    res.EffectiveGroups,
		"roles":     res.Roles,
		"clearance": res.EffectiveClearance,
	}
	for k, v := range claims {
		out[k] = v
	}
	if azp, ok := claims["azp"]; ok {
		out["client_id"] = azp
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) handleUserInfo(w http.ResponseWriter, r *http.Request) {
	_, res, ok := h.callerIdentity(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "UNAUTHENTICATED", "valid bearer token or session required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sub":                res.User.Username,
		"uid":                res.User.ID,
		"preferred_username": res.User.Username,
		"name":               res.User.DisplayName,
		"email":              res.User.Email,
		"phone_number":       res.User.Phone,
		"org":                res.User.OrgID,
		"org_id":             res.User.OrgID,
		"groups":             res.EffectiveGroups,
		"roles":              res.Roles,
		"clearance":          res.EffectiveClearance,
		"markings":           res.EffectiveMarkings,
		"mfa_enabled":        res.User.MFAEnabled,
		"attributes":         res.User.Attributes,
	})
}

func (h *Handler) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(ssoCookieName); err == nil && c.Value != "" {
		if sess, err := h.Svc.Store.GetSession(r.Context(), c.Value); err == nil {
			_ = h.Svc.Store.RevokeSession(r.Context(), sess.ID)
			h.Svc.audit(r.Context(), sess.OrgID, sess.Username, "auth.logout", "session", sess.ID, "SUCCESS", clientIP(r), r.UserAgent(), nil)
		}
	}
	http.SetCookie(w, h.sessionCookie(r, "", -1))
	postLogout := strings.TrimSpace(r.URL.Query().Get("post_logout_redirect_uri"))
	if postLogout != "" {
		// Validate post_logout_redirect_uri against registered applications to prevent open redirect.
		apps, _ := h.Svc.Store.ListApplications(r.Context(), "")
		for _, a := range apps {
			if containsStr(a.PostLogoutURIs, postLogout) || containsStr(a.RedirectURIs, postLogout) {
				http.Redirect(w, r, postLogout, http.StatusFound)
				return
			}
		}
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusOK, map[string]string{"status": "LOGGED_OUT"})
		return
	}
	http.Redirect(w, r, "/login", http.StatusFound)
}

// The grant types an application may list in GrantTypes; it gets tokens by these only.
const (
	GrantAuthorizationCode = "authorization_code"
	GrantRefreshToken      = "refresh_token"
	GrantClientCredentials = "client_credentials"
	GrantPassword          = "password"
	GrantTokenExchange     = "urn:ietf:params:oauth:grant-type:token-exchange"
	GrantDeviceCode        = "urn:ietf:params:oauth:grant-type:device_code"
)

// requireGrant answers the request and returns false when app may not use a grant type.
func requireGrant(w http.ResponseWriter, app *Application, grant string) bool {
	if containsStr(app.GrantTypes, grant) {
		return true
	}
	writeOAuthErr(w, http.StatusBadRequest, "unauthorized_client", "the grant type "+grant+" is not enabled for the application "+app.ClientID)
	return false
}

func (h *Handler) authenticateClient(ctx context.Context, clientID, clientSecret string, requireConfidential bool) (*Application, error) {
	app, err := h.Svc.Store.GetApplication(ctx, clientID)
	if err != nil || !app.Enabled {
		return nil, errors.New("unknown or disabled client")
	}
	if app.ClientType == "CONFIDENTIAL" || app.ClientType == "AGENT" || requireConfidential {
		if app.ClientSecretHash == "" {
			if requireConfidential {
				return nil, errors.New("client requires confidential secret")
			}
			return app, nil
		}
		if clientSecret == "" || !VerifyPassword(clientSecret, app.ClientSecretHash) {
			return nil, errors.New("invalid client_secret")
		}
	}
	return app, nil
}

func parseTokenParams(r *http.Request) (url.Values, error) {
	ct := r.Header.Get("Content-Type")
	if strings.Contains(ct, "application/json") {
		var m map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&m); err != nil {
			return nil, err
		}
		vals := url.Values{}
		for k, v := range m {
			if s, ok := v.(string); ok {
				vals.Set(k, s)
			}
		}
		return vals, nil
	}
	if err := r.ParseForm(); err != nil {
		return nil, err
	}
	return r.Form, nil
}

func extractClientCreds(r *http.Request, params url.Values) (string, string) {
	if cid, csec, ok := r.BasicAuth(); ok {
		return cid, csec
	}
	return strings.TrimSpace(params.Get("client_id")), params.Get("client_secret")
}

func filterScopes(requested, allowed []string) []string {
	if len(requested) == 0 {
		if len(allowed) > 0 {
			return append([]string(nil), allowed...)
		}
		return []string{"openid", "profile", "email", "groups"}
	}
	if len(allowed) == 0 {
		return requested
	}
	var out []string
	for _, s := range requested {
		if containsStr(allowed, s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return []string{"openid"}
	}
	return out
}

func writeOAuthErr(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{
		"error":             code,
		"error_description": desc,
	})
}

func redirectOAuthError(w http.ResponseWriter, r *http.Request, redirectURI, state, code, desc string) {
	u, err := url.Parse(redirectURI)
	if err != nil {
		writeOAuthErr(w, http.StatusBadRequest, code, desc)
		return
	}
	q := u.Query()
	q.Set("error", code)
	q.Set("error_description", desc)
	if state != "" {
		q.Set("state", state)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}
