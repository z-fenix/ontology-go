// Package connector finds out where the connectors of an ontology point.
//
// Organizations may share an ontology, but not the systems behind it. The default organization uses the addresses
// of the deployment, ONTO_SOURCE_<CONNECTOR>_DSN and ONTO_SOURCE_<CONNECTOR>_URL, and without them those that the
// ontology names. Every other organization uses its own secrets, within its own egress policy: whatever belongs to
// the deployment would give it somebody else's data. The indexer follows the same rule.
package connector

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

// Error says why a connector cannot be used. Reason is fit for every user of the ontology; the cause, which Error
// appends to it, is not.
type Error struct {
	Reason string
	cause  error
}

func (e *Error) Error() string {
	if e.cause != nil {
		return e.Reason + ": " + e.cause.Error()
	}
	return e.Reason
}

func (e *Error) Unwrap() error { return e.cause }

// Addresses resolves the addresses and credentials of connectors for the organization of a context.
type Addresses struct {
	// Secrets resolves references. Organizations other than the default one need a *secrets.Provider.
	Secrets webhook.SecretProvider
	// Egress decides which hosts the addresses that DSN does not take from the deployment may lead to; nil refuses all.
	Egress *secrets.EgressStore
}

func deploymentVariable(name, suffix string) string {
	return "ONTO_SOURCE_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + suffix
}

// DSN returns the address of a database or message broker. dial is nil for an address of the deployment, which may
// lead anywhere; every connection to another one has to be made with dial, which applies the egress policy.
func (a Addresses) DSN(ctx context.Context, name string, conn spec.Connector) (dsn string, dial pgconn.DialFunc, err error) {
	org := tenant.OrgFrom(ctx)
	if org != tenant.DefaultOrgID {
		dsn, err = a.ownAddress(ctx, conn.DSNRef)
	} else {
		env := deploymentVariable(name, "_DSN")
		if dsn = strings.TrimSpace(os.Getenv(env)); dsn != "" {
			return dsn, nil, nil
		}
		if conn.DSNRef == "" || a.Secrets == nil {
			return "", nil, &Error{Reason: "has no address: set " + env}
		}
		if dsn, err = a.Secrets.Secret(ctx, conn.DSNRef); err == nil && strings.TrimSpace(dsn) == "" {
			err = errors.New("the secret is empty")
		}
		if err != nil {
			err = &Error{Reason: "has no address: set " + env + " or its dsnRef", cause: err}
		}
	}
	if err != nil {
		return "", nil, err
	}
	return strings.TrimSpace(dsn), func(ctx context.Context, network, addr string) (net.Conn, error) {
		// Pools and clients also connect on their own, in a context without the organization.
		return a.Egress.DialContext(tenant.WithOrg(ctx, org), network, addr)
	}, nil
}

// BaseURL is the address of an HTTP connector.
type BaseURL struct {
	raw string
	// Secret means that the address comes from a secret, so that messages to users must not quote it.
	Secret bool
	// Deployment means that the operator configured the address.
	Deployment bool
}

// Join returns the URL of an endpoint below the base URL.
func (b BaseURL) Join(endpoint string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(b.raw, "/") + "/" + strings.TrimLeft(endpoint, "/"))
	if err != nil && b.Secret {
		return nil, fmt.Errorf("invalid endpoint %q", endpoint) // the cause quotes the URL
	}
	return u, err
}

// BaseURL returns the address of an HTTP connector, for requests with Client. If the connector has a dsnRef, every
// organization but the default one uses only its own secret; the baseUrl, which the ontology shows to everyone,
// serves connectors without one.
func (a Addresses) BaseURL(ctx context.Context, name string, conn spec.Connector) (BaseURL, error) {
	base := strings.TrimSpace(conn.BaseURL)
	if tenant.OrgFrom(ctx) == tenant.DefaultOrgID {
		if v := strings.TrimSpace(os.Getenv(deploymentVariable(name, "_URL"))); v != "" {
			return BaseURL{raw: v, Deployment: true}, nil
		}
	} else if strings.TrimSpace(conn.DSNRef) != "" {
		switch strings.ToLower(strings.TrimSpace(conn.Kind)) {
		case "", "postgres", "mysql", "kafka", "s3_parquet": // the secret is for other readers
			return BaseURL{}, &Error{Reason: "is no HTTP connector"}
		}
		address, err := a.ownAddress(ctx, conn.DSNRef)
		if err != nil {
			return BaseURL{}, err
		}
		u, err := url.Parse(strings.TrimSpace(address))
		if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
			return BaseURL{}, &Error{Reason: "has an invalid address: the secret of its dsnRef has to be http(s)://<host>[/<path>]"}
		}
		return BaseURL{raw: u.String(), Secret: true}, nil
	}
	if base == "" {
		return BaseURL{}, &Error{Reason: "has no baseUrl"}
	}
	return BaseURL{raw: base}, nil
}

// Client returns the client for requests to an HTTP connector: deployment for the default organization, and one that
// applies the egress policy for every other.
func (a Addresses) Client(ctx context.Context, deployment *http.Client) *http.Client {
	if tenant.OrgFrom(ctx) == tenant.DefaultOrgID {
		return deployment
	}
	return a.Egress.Client(deployment.Timeout)
}

// Authorization returns the Authorization header for an HTTP connector, "" if it needs none.
// When oauth2 is configured, performs RFC 6749 Client Credentials token exchange with caching.
func (a Addresses) Authorization(ctx context.Context, conn spec.Connector) (string, error) {
	if conn.OAuth2 != nil {
		return a.OAuth2Authorization(ctx, conn)
	}
	token, err := a.Credentials(ctx, conn)
	if err != nil || token == "" {
		return "", err
	}
	if !strings.Contains(token, " ") {
		token = "Bearer " + token
	}
	return token, nil
}

// Credentials returns the secret of a connector's authSecretRef as it is stored, "" if the connector names none. Every
// organization but the default one uses only its own secrets.
func (a Addresses) Credentials(ctx context.Context, conn spec.Connector) (string, error) {
	if conn.AuthSecretRef == "" {
		return "", nil
	}
	if tenant.OrgFrom(ctx) != tenant.DefaultOrgID {
		return a.ownSecret(ctx, "has no credentials", "authSecretRef", conn.AuthSecretRef)
	}
	if a.Secrets == nil {
		return "", nil
	}
	secret, err := a.Secrets.Secret(ctx, conn.AuthSecretRef)
	if err != nil {
		return "", &Error{Reason: "has no credentials: its authSecretRef cannot be resolved", cause: err}
	}
	if strings.TrimSpace(secret) == "" {
		return "", &Error{Reason: "has no credentials: the secret of its authSecretRef is empty"}
	}
	return secret, nil
}

func (a Addresses) ownAddress(ctx context.Context, ref string) (string, error) {
	return a.ownSecret(ctx, "has no address", "dsnRef", ref)
}

// ownSecret resolves the reference in a field of a connector to a secret of the organization itself.
func (a Addresses) ownSecret(ctx context.Context, lack, field, ref string) (string, error) {
	value, err := "", secrets.ErrMasterKeyNotConfigured
	if own, ok := a.Secrets.(webhook.OrganizationSecrets); ok {
		value, err = own.OrganizationSecret(ctx, ref)
	}
	name := strings.TrimPrefix(strings.TrimSpace(ref), "vault://")
	switch {
	case err == nil && strings.TrimSpace(value) != "":
		return value, nil
	case err == nil:
		return "", &Error{Reason: fmt.Sprintf("%s: the organization's secret %q is empty", lack, name)}
	case errors.Is(err, secrets.ErrNotOrganizationSecret):
		return "", &Error{Reason: fmt.Sprintf("%s: its %s has to name a secret of the organization (vault://<name>)", lack, field)}
	case errors.Is(err, secrets.ErrNotFound):
		return "", &Error{Reason: fmt.Sprintf("%s: the organization has no secret %q", lack, name)}
	case errors.Is(err, secrets.ErrMasterKeyNotConfigured):
		return "", &Error{Reason: fmt.Sprintf("%s: the secrets of organizations are not available to this service", lack), cause: err}
	}
	return "", &Error{Reason: fmt.Sprintf("%s: the organization's secret %q cannot be read", lack, name), cause: err}
}
