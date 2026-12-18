package query

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// prepare adds the headers and credentials of a connector to a request.
func (v *VirtualTableExecutor) prepare(req *http.Request, name string, conn spec.Connector) error {
	req.Header.Set("Accept", "application/json")
	for k, val := range conn.Headers {
		req.Header.Set(k, val)
	}
	authorization, err := v.addresses().Authorization(req.Context(), conn)
	// The default organization asks without credentials that cannot be resolved; the source may not need them.
	if err != nil && tenant.OrgFrom(req.Context()) != tenant.DefaultOrgID {
		return err
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	return nil
}

// httpClient returns the client for requests to the connectors of the caller's organization.
func (v *VirtualTableExecutor) httpClient(req *http.Request) *http.Client {
	client := v.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	return v.addresses().Client(req.Context(), client)
}

// requestTarget names what a request goes to, for messages to the caller: the connector if its address is a secret.
func requestTarget(base connector.BaseURL, name string, u *url.URL) string {
	if base.Secret {
		return fmt.Sprintf("connector %q", name)
	}
	return u.String()
}

// requestFailure describes why a request failed, for the same messages.
func requestFailure(base connector.BaseURL, err error) string {
	var denied *secrets.EgressDenied
	switch {
	case !base.Secret:
		return err.Error()
	case errors.As(err, &denied):
		return denied.Error()
	}
	return "it cannot be reached"
}
