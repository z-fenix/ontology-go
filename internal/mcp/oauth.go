package mcp

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// OAuthConfig makes the server an OAuth 2.1 protected resource (MCP authorization, revision
// 2026-07-28): it publishes RFC 9728 Protected Resource Metadata, points 401 responses at it with
// WWW-Authenticate resource_metadata, and checks the token's scopes. Token signature, issuer and
// audience (the resource URI, RFC 8707) are verified by Server.Auth.
type OAuthConfig struct {
	// Resource is the canonical URI of this MCP server, e.g. https://mcp.example.com/mcp.
	Resource string
	// AuthorizationServers lists the issuers clients may obtain tokens from (at least one).
	AuthorizationServers []string
	// ScopesSupported is published in the metadata (the scopes needed for basic use).
	ScopesSupported []string
	// ReadScopes are required for every authenticated request; WriteScopes additionally for
	// tools that run actions. Empty: no scope checks.
	ReadScopes  []string
	WriteScopes []string
	// ResourceName and Documentation are optional metadata.
	ResourceName  string
	Documentation string
}

// wellKnownPrefix is the RFC 9728 well-known URI suffix.
const wellKnownPrefix = "/.well-known/oauth-protected-resource"

// CanonicalResource normalizes a resource URI the way RFC 8707 compares it: lowercase scheme and
// host, no query or fragment, no trailing slash.
func CanonicalResource(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if u.Scheme == "" || u.Host == "" || u.Fragment != "" || u.RawQuery != "" {
		return "", errors.New("a resource URI needs a scheme and a host and no query or fragment")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	return strings.TrimSuffix(u.String(), "/"), nil
}

// ResourceAudiences are the audiences a token for resource may carry: the URI as configured, its
// canonical form and the canonical form with a trailing slash.
func ResourceAudiences(resource string) []string {
	out := []string{resource}
	if c, err := CanonicalResource(resource); err == nil {
		for _, a := range []string{c, c + "/"} {
			if a != resource {
				out = append(out, a)
			}
		}
	}
	return out
}

// MetadataURL is the well-known URL of the metadata, with the resource path inserted (RFC 9728
// section 3.1): https://h/mcp -> https://h/.well-known/oauth-protected-resource/mcp.
func (c *OAuthConfig) MetadataURL() string {
	u, err := url.Parse(c.Resource)
	if err != nil {
		return c.Resource
	}
	p := strings.TrimSuffix(u.Path, "/")
	return u.Scheme + "://" + u.Host + wellKnownPrefix + p
}

// Metadata is the Protected Resource Metadata document.
func (c *OAuthConfig) Metadata() map[string]any {
	md := map[string]any{
		"resource":                 c.Resource,
		"authorization_servers":    c.AuthorizationServers,
		"bearer_methods_supported": []string{"header"},
	}
	if len(c.ScopesSupported) > 0 {
		md["scopes_supported"] = c.ScopesSupported
	}
	if c.ResourceName != "" {
		md["resource_name"] = c.ResourceName
	}
	if c.Documentation != "" {
		md["resource_documentation"] = c.Documentation
	}
	return md
}

// headerValue strips characters that cannot appear in a quoted auth-param.
func headerValue(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// Challenge renders a WWW-Authenticate value (RFC 6750 section 3, RFC 9728 section 5.1).
func (c *OAuthConfig) Challenge(errCode, description string, scopes []string) string {
	parts := []string{`Bearer resource_metadata="` + headerValue(c.MetadataURL()) + `"`}
	if len(scopes) > 0 {
		parts = append(parts, `scope="`+headerValue(strings.Join(scopes, " "))+`"`)
	}
	if errCode != "" {
		parts = append(parts, `error="`+headerValue(errCode)+`"`)
	}
	if description != "" {
		parts = append(parts, `error_description="`+headerValue(description)+`"`)
	}
	return strings.Join(parts, ", ")
}

// serveMetadata answers GET (and CORS preflight) on the well-known paths.
func (s *Server) serveMetadata(w http.ResponseWriter, r *http.Request) {
	if s.OAuth == nil {
		http.NotFound(w, r)
		return
	}
	// The document is public; browser-based clients fetch it cross-origin.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("Access-Control-Allow-Methods", "GET")
		w.Header().Set("Access-Control-Allow-Headers", "MCP-Protocol-Version, Mcp-Session-Id, Mcp-Method, Mcp-Name, Authorization, Content-Type")
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodGet, http.MethodHead:
	default:
		w.Header().Set("Allow", "GET")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_ = json.NewEncoder(w).Encode(s.OAuth.Metadata())
}

// requiredScopes returns the scopes a request needs (nil when scope checks are off).
func (s *Server) requiredScopes(method, tool string) []string {
	if s.OAuth == nil {
		return nil
	}
	need := append([]string(nil), s.OAuth.ReadScopes...)
	if method == "tools/call" && isWriteTool(tool) {
		need = append(need, s.OAuth.WriteScopes...)
	}
	return need
}

func isWriteTool(tool string) bool {
	if strings.HasPrefix(tool, actionPrefix) && tool != ToolValidate {
		return true
	}
	switch tool {
	case ToolScenarioCreate, ToolScenarioApplyAction, ToolScenarioPropose, ToolScenarioUpgrade, ToolScenarioDiscard:
		return true
	}
	return false
}
