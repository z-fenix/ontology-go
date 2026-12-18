package iam

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const consentTicketTTL = 5 * time.Minute

// consentTicket proves that the signed-in user approved one authorization request in the hosted UI. It is
// sealed with the service master key, so a request cannot claim approval for itself.
type consentTicket struct {
	Purpose string `json:"p"`
	Session string `json:"s"`
	Request string `json:"r"`
	Expires int64  `json:"e"`
}

const consentPurpose = "oauth-consent"

// authorizationRequestDigest covers every parameter that decides who receives a code and what it allows.
func authorizationRequestDigest(q url.Values) string {
	parts := make([]string, 0, 6)
	for _, k := range []string{"client_id", "redirect_uri", "scope", "state", "nonce", "code_challenge"} {
		parts = append(parts, url.QueryEscape(strings.TrimSpace(q.Get(k))))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "&")))
	return hex.EncodeToString(sum[:])
}

func (s *Service) sealConsent(sessionID string, q url.Values) (string, error) {
	return s.seal(consentTicket{Purpose: consentPurpose, Session: SHA256Hex(sessionID),
		Request: authorizationRequestDigest(q), Expires: time.Now().Add(consentTicketTTL).Unix()})
}

// seal encrypts and authenticates a short-lived ticket with the service master key, so every replica can
// check it and nobody else can make one.
func (s *Service) seal(ticket any) (string, error) {
	raw, err := json.Marshal(ticket)
	if err != nil {
		return "", err
	}
	sealed, err := s.Box.Encrypt(raw)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (s *Service) unseal(token string, ticket any) bool {
	sealed, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(sealed) == 0 {
		return false
	}
	raw, err := s.Box.Decrypt(sealed)
	return err == nil && json.Unmarshal(raw, ticket) == nil
}

func (s *Service) consentGiven(sessionID string, q url.Values) bool {
	var t consentTicket
	return sessionID != "" && s.unseal(q.Get("consent"), &t) && t.Purpose == consentPurpose && time.Now().Unix() < t.Expires &&
		t.Session == SHA256Hex(sessionID) && t.Request == authorizationRequestDigest(q)
}

func browserSessionID(r *http.Request) string {
	c, err := r.Cookie(ssoCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// consentRequest validates the authorization request a browser session asks to see or approve.
func (h *Handler) consentRequest(w http.ResponseWriter, r *http.Request, rawQuery string) (*ResolvedIdentity, *Application, url.Values, bool) {
	res := h.sessionIdentity(r)
	if res == nil {
		writeErr(w, http.StatusUnauthorized, "UNAUTHENTICATED", "consent requires a signed-in browser session")
		return nil, nil, nil, false
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return nil, nil, nil, false
	}
	app, err := h.Svc.Store.GetApplication(r.Context(), strings.TrimSpace(q.Get("client_id")))
	if err != nil || !app.Enabled || !containsStr(app.RedirectURIs, strings.TrimSpace(q.Get("redirect_uri"))) {
		writeErr(w, http.StatusBadRequest, "INVALID_CLIENT", "unknown application or unregistered redirect_uri")
		return nil, nil, nil, false
	}
	return res, app, q, true
}

// handleConsentDetails tells the hosted UI which application asks for which scopes.
func (h *Handler) handleConsentDetails(w http.ResponseWriter, r *http.Request) {
	_, app, q, ok := h.consentRequest(w, r, r.URL.RawQuery)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"clientId":    app.ClientID,
		"displayName": app.DisplayName,
		"scopes":      filterScopes(strings.Fields(q.Get("scope")), app.AllowedScopes),
	})
}

// handleApproveConsent records the user's approval of one authorization request.
func (h *Handler) handleApproveConsent(w http.ResponseWriter, r *http.Request) {
	// A cross-site form can only send simple content types; JSON forces a CORS preflight.
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeErr(w, http.StatusUnsupportedMediaType, "JSON_REQUIRED", "Content-Type must be application/json")
		return
	}
	var req struct {
		Query string `json:"query"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	res, app, q, ok := h.consentRequest(w, r, req.Query)
	if !ok {
		return
	}
	ticket, err := h.Svc.sealConsent(browserSessionID(r), q)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "CONSENT_ERROR", "could not record the approval")
		return
	}
	h.Svc.audit(r.Context(), res.User.OrgID, res.User.Username, "oauth.consent", "application", app.ClientID, "SUCCESS", clientIP(r), r.UserAgent(),
		map[string]any{"scopes": filterScopes(strings.Fields(q.Get("scope")), app.AllowedScopes)})
	writeJSON(w, http.StatusOK, map[string]string{"consent": ticket})
}
