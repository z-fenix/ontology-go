package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/acme/ontology/internal/platform/obs"
)

// RFC 8693 identifiers.
const (
	grantTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange"
	tokenTypeAccess    = "urn:ietf:params:oauth:token-type:access_token"
)

// TokenExchange swaps the caller's access token (issued for this MCP server) for one issued to the
// backend services, so the MCP server never passes on a token that was not issued for them
// (MCP authorization: no token passthrough). It implements RFC 8693 token exchange against the
// authorization server's token endpoint, authenticating with client_secret_basic.
type TokenExchange struct {
	// TokenURL is the authorization server's token endpoint.
	TokenURL string
	// ClientID and ClientSecret identify this MCP server at the authorization server.
	ClientID     string
	ClientSecret string
	// Audience is requested for the issued token: the backends' ONTO_OIDC_AUDIENCE.
	Audience string
	// Scope, optional, is requested for the issued token.
	Scope string
	// HTTP defaults to an instrumented client with a 10s timeout.
	HTTP *http.Client
	// MaxEntries bounds the cache (default 10000).
	MaxEntries int
	// Now is overridable in tests.
	Now func() time.Time

	mu    sync.Mutex
	cache map[string]exchanged
}

type exchanged struct {
	token string
	exp   time.Time
}

func (x *TokenExchange) now() time.Time {
	if x.Now != nil {
		return x.Now()
	}
	return time.Now()
}

// Exchange returns a backend token for subject, from the cache while it is valid.
func (x *TokenExchange) Exchange(ctx context.Context, subject string) (string, error) {
	sum := sha256.Sum256([]byte(subject))
	key := hex.EncodeToString(sum[:])
	now := x.now()
	x.mu.Lock()
	if e, ok := x.cache[key]; ok && now.Before(e.exp) {
		x.mu.Unlock()
		return e.token, nil
	}
	x.mu.Unlock()

	form := url.Values{
		"grant_type":           {grantTokenExchange},
		"subject_token":        {subject},
		"subject_token_type":   {tokenTypeAccess},
		"requested_token_type": {tokenTypeAccess},
	}
	if x.Audience != "" {
		form.Set("audience", x.Audience)
	}
	if x.Scope != "" {
		form.Set("scope", x.Scope)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, x.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	// RFC 6749 section 2.3.1: the client id and secret are form-encoded before Basic encoding.
	req.SetBasicAuth(url.QueryEscape(x.ClientID), url.QueryEscape(x.ClientSecret))
	client := x.HTTP
	if client == nil {
		client = obs.Client(10 * time.Second)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("token exchange: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		AccessToken     string `json:"access_token"`
		IssuedTokenType string `json:"issued_token_type"`
		TokenType       string `json:"token_type"`
		ExpiresIn       int64  `json:"expires_in"`
		Error           string `json:"error"`
		ErrorDesc       string `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK {
		if out.Error != "" {
			return "", fmt.Errorf("token exchange rejected: %s %s", out.Error, out.ErrorDesc)
		}
		return "", fmt.Errorf("token exchange failed with HTTP %d", resp.StatusCode)
	}
	if out.AccessToken == "" {
		return "", errors.New("token exchange returned no access_token")
	}
	if out.TokenType != "" && !strings.EqualFold(out.TokenType, "Bearer") {
		return "", fmt.Errorf("token exchange returned token_type %q, want Bearer", out.TokenType)
	}
	ttl := time.Duration(out.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = time.Minute
	}
	ttl -= 30 * time.Second // never hand out a token about to expire
	if ttl > 0 {
		x.store(key, exchanged{token: out.AccessToken, exp: now.Add(ttl)}, now)
	}
	return out.AccessToken, nil
}

func (x *TokenExchange) store(key string, e exchanged, now time.Time) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.cache == nil {
		x.cache = map[string]exchanged{}
	}
	max := x.MaxEntries
	if max <= 0 {
		max = 10000
	}
	if len(x.cache) >= max {
		for k, v := range x.cache {
			if !now.Before(v.exp) {
				delete(x.cache, k)
			}
		}
		if len(x.cache) >= max {
			x.cache = map[string]exchanged{}
		}
	}
	x.cache[key] = e
}

// bearerToken returns the token of an "Authorization: Bearer" header value.
func bearerToken(h string) string {
	scheme, tok, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(tok)
}
