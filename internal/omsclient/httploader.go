package omsclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ErrNotFound means that OMS answered, and has no such ontology, version or active version. After any other error the
// ontology may exist and can be asked for again.
var ErrNotFound = errors.New("ontology or version does not exist")

// HTTPLoader loads compiled ontologies from a running OMS over HTTP.
type HTTPLoader struct {
	BaseURL  string // e.g. http://oms:8080
	Ontology string
	Client   *http.Client
	// Token, when set, is sent as "Authorization: Bearer <token>" (a service token from the IdP).
	Token string
	// Actor, when set, is sent as X-Actor (only for an OMS running with ONTO_AUTH_DEV_HEADERS).
	Actor string
	// OrgID, when set, defaults the X-Org-Id header if ctx does not carry an explicit tenant.
	OrgID string
}

// NewHTTPLoader builds an HTTPLoader with a default client.
func NewHTTPLoader(baseURL, ontology string) *HTTPLoader {
	return &HTTPLoader{BaseURL: baseURL, Ontology: ontology, Client: obs.Client(0)}
}

func (l *HTTPLoader) fetch(ctx context.Context, query string, branch string) (*spec.CompiledOntology, error) {
	urlStr := fmt.Sprintf("%s/api/v1/ontologies/%s/compiled%s", l.BaseURL, l.Ontology, query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, err
	}
	if l.Token != "" {
		req.Header.Set("Authorization", "Bearer "+l.Token)
	}
	if l.Actor != "" {
		req.Header.Set("X-Actor", l.Actor)
	}
	if orgID := tenant.OrgFromExplicit(ctx); orgID != "" {
		req.Header.Set(tenant.OrgHeader, orgID)
	} else if l.OrgID != "" {
		req.Header.Set(tenant.OrgHeader, l.OrgID)
	}
	if branch != "" && branch != tenant.DefaultBranch {
		req.Header.Set(tenant.BranchHeader, branch)
	}
	resp, err := l.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		err := fmt.Errorf("oms %s: %s: %s", urlStr, resp.Status, body)
		if resp.StatusCode == http.StatusNotFound {
			err = fmt.Errorf("%w: %w", ErrNotFound, err)
		}
		return nil, err
	}
	var c spec.CompiledOntology
	if err := json.NewDecoder(resp.Body).Decode(&c); err != nil {
		return nil, err
	}
	return &c, nil
}

// LoadActive fetches the active compiled ontology (or branch head when ctx carries a non-main branch).
func (l *HTTPLoader) LoadActive(ctx context.Context) (*spec.CompiledOntology, error) {
	branch := tenant.BranchFrom(ctx)
	if branch != tenant.DefaultBranch {
		return l.fetch(ctx, "?branch="+url.QueryEscape(branch), branch)
	}
	return l.fetch(ctx, "", "")
}

// LoadVersion fetches a specific main-branch published version.
func (l *HTTPLoader) LoadVersion(ctx context.Context, version int64) (*spec.CompiledOntology, error) {
	return l.fetch(ctx, fmt.Sprintf("?version=%d", version), "")
}
