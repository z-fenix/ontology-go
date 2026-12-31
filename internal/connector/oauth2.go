package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type cachedOAuthToken struct {
	token     string
	expiresAt time.Time
}

var (
	oauthTokenCacheMu sync.Mutex
	oauthTokenCache   = map[string]cachedOAuthToken{}
)

// ClearOAuth2TokenCache resets the in-process OAuth2 Client Credentials token cache (primarily for tests).
func ClearOAuth2TokenCache() {
	oauthTokenCacheMu.Lock()
	oauthTokenCache = map[string]cachedOAuthToken{}
	oauthTokenCacheMu.Unlock()
}

// OAuth2Authorization performs standard RFC 6749 OAuth2 Client Credentials token exchange
// with in-memory expiry caching (30s safety margin) and strict tenant egress + Vault isolation.
func (a Addresses) OAuth2Authorization(ctx context.Context, conn spec.Connector) (string, error) {
	if conn.OAuth2 == nil {
		return "", nil
	}
	cfg := conn.OAuth2
	tokenURL := strings.TrimSpace(cfg.TokenURL)
	clientID := strings.TrimSpace(cfg.ClientID)
	if tokenURL == "" || clientID == "" {
		return "", &Error{Reason: "oauth2 requires tokenUrl and clientId"}
	}
	org := tenant.OrgFrom(ctx)
	cacheKey := strings.Join([]string{org, tokenURL, clientID, cfg.Scope, cfg.Audience, cfg.ClientSecretRef}, "|")

	now := time.Now().UTC()
	oauthTokenCacheMu.Lock()
	if cached, ok := oauthTokenCache[cacheKey]; ok && now.Add(30*time.Second).Before(cached.expiresAt) {
		oauthTokenCacheMu.Unlock()
		return "Bearer " + cached.token, nil
	}
	oauthTokenCacheMu.Unlock()

	var clientSecret string
	var err error
	if org != tenant.DefaultOrgID {
		clientSecret, err = a.ownSecret(ctx, "has no oauth2 credentials", "oauth2.clientSecretRef", cfg.ClientSecretRef)
	} else if a.Secrets != nil {
		clientSecret, err = a.Secrets.Secret(ctx, cfg.ClientSecretRef)
		if err != nil {
			err = &Error{Reason: "has no oauth2 credentials: its oauth2.clientSecretRef cannot be resolved", cause: err}
		}
	} else {
		err = &Error{Reason: "has no oauth2 credentials: secret provider unavailable"}
	}
	if err != nil {
		return "", err
	}
	clientSecret = strings.TrimSpace(clientSecret)
	if clientSecret == "" {
		return "", &Error{Reason: "has no oauth2 credentials: client secret is empty"}
	}

	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", clientID)
	form.Set("client_secret", clientSecret)
	if s := strings.TrimSpace(cfg.Scope); s != "" {
		form.Set("scope", s)
	}
	if aud := strings.TrimSpace(cfg.Audience); aud != "" {
		form.Set("audience", aud)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", &Error{Reason: "invalid oauth2 tokenUrl", cause: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	httpClient := &http.Client{Timeout: 15 * time.Second}
	if a.Egress != nil && org != tenant.DefaultOrgID {
		httpClient = a.Egress.Client(15 * time.Second)
	} else if a.Egress != nil {
		// Enforce egress check on non-default or explicit allowlisted environments too if configured.
		httpClient = a.Client(ctx, httpClient)
	}
	if conn.TLS != nil {
		tlsCfg, terr := a.TLSConfig(ctx, conn.TLS)
		if terr != nil {
			return "", terr
		}
		httpClient = CloneHTTPClientWithTLS(httpClient, tlsCfg)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", &Error{Reason: "oauth2 token exchange failed", cause: err}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &Error{Reason: fmt.Sprintf("oauth2 token endpoint returned HTTP %d", resp.StatusCode)}
	}

	var parsed struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", &Error{Reason: "invalid oauth2 token JSON response", cause: err}
	}
	tok := strings.TrimSpace(parsed.AccessToken)
	if tok == "" {
		return "", &Error{Reason: "oauth2 token response missing access_token", cause: errors.New("empty access_token")}
	}
	ttl := time.Duration(parsed.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	oauthTokenCacheMu.Lock()
	oauthTokenCache[cacheKey] = cachedOAuthToken{
		token:     tok,
		expiresAt: now.Add(ttl),
	}
	oauthTokenCacheMu.Unlock()

	scheme := strings.TrimSpace(parsed.TokenType)
	if scheme == "" || strings.EqualFold(scheme, "bearer") {
		scheme = "Bearer"
	}
	return scheme + " " + tok, nil
}
