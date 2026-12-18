package auth

import (
	"net/http"
	"slices"
	"strings"

	"github.com/acme/ontology/internal/platform/apperr"
)

// Scopes the built-in IAM grants to tokens. They narrow what a token may do; what its user may do is decided by
// groups, OpenFGA, markings and restricted views as before.
const (
	ScopeOntologyRead  = "ontology:read"
	ScopeOntologyWrite = "ontology:write"
	ScopeAgentExecute  = "agent:execute" // run agents, without ontology:write for what they do
	ScopeIAMAdmin      = "iam:admin"     // administer IAM and one's own account
)

// MayUseOntology reports whether the token p signed in with covers the ontology.
func (p Principal) MayUseOntology(ontology string) bool {
	return p.AllowedOntologies == nil || slices.Contains(p.AllowedOntologies, ontology)
}

// OntologyNotAllowed is the error for an ontology the token does not cover.
func OntologyNotAllowed(ontology string) error {
	return apperr.New(http.StatusForbidden, "ONTOLOGY_NOT_ALLOWED", "this token may not be used for ontology %q", ontology)
}

// checkAccess applies the limits of the token itself: the ontology in the path must be among its allowed ontologies
// and, with enforceScopes, every request needs ontology:read and requests that change something also ontology:write
// (or agent:execute in the agent API). Ontologies named elsewhere than in the path are checked by the service.
func checkAccess(p Principal, r *http.Request, enforceScopes bool) error {
	path := strings.Trim(r.URL.Path, "/")
	if ont := pathOntology(path); ont != "" && !p.MayUseOntology(ont) {
		return OntologyNotAllowed(ont)
	}
	// The MCP server has its own scopes (ONTO_MCP_READ_SCOPES, ONTO_MCP_WRITE_SCOPES) and forwards every tool call.
	if !enforceScopes || path == "mcp" || strings.HasSuffix(path, "/mcp") {
		return nil
	}
	need := []string{ScopeOntologyRead}
	if changes(r.Method, path) {
		if strings.HasPrefix(path, "api/v1/agent/") && HasScopes(p, []string{ScopeAgentExecute}) {
			need = append(need, ScopeAgentExecute)
		} else {
			need = append(need, ScopeOntologyWrite)
		}
	}
	for _, scope := range need {
		if !HasScopes(p, []string{scope}) {
			return apperr.New(http.StatusForbidden, "INSUFFICIENT_SCOPE", "the token does not have the scope %s", scope)
		}
	}
	return nil
}

// pathOntology returns the ontology a request addresses in its path ("" when none).
func pathOntology(path string) string {
	for _, prefix := range []string{"api/v1/ontologies/", "api/v1/agent/logic/"} {
		if rest, ok := strings.CutPrefix(path, prefix); ok {
			ont, _, _ := strings.Cut(rest, "/")
			return ont
		}
	}
	return ""
}

// POST endpoints that only read, by the last segment of their path. Any other POST counts as a change.
var readingPosts = map[string]bool{
	"search": true, "text": true, "semantic": true, "hybrid": true, "aggregate": true, "watch": true, "context": true,
	"objectSets": true, "simulate": true, "graphql": true,
	"execute":  true, // query functions; they cannot edit objects
	"validate": true, "compare": true, "impact": true, "preview": true, "dry-run": true,
	"inspect": true, "check": true,
}

func changes(method, path string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	case http.MethodPost:
		return path != "api/v1/packages/export" && !readingPosts[path[strings.LastIndex(path, "/")+1:]]
	}
	return true
}
