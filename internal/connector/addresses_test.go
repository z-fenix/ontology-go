package connector

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// vault holds the secrets of the deployment and, apart from them, those of acme.
type vault struct{ deployment, acme map[string]string }

func (v vault) Secret(_ context.Context, ref string) (string, error) {
	if s, ok := v.deployment[ref]; ok {
		return s, nil
	}
	return "", errors.New("internal detail")
}

func (v vault) OrganizationSecret(ctx context.Context, ref string) (string, error) {
	if !strings.HasPrefix(ref, "vault://") {
		return "", secrets.ErrNotOrganizationSecret
	}
	if s, ok := v.acme[ref]; ok && tenant.OrgFrom(ctx) == "acme" {
		return s, nil
	}
	return "", secrets.ErrNotFound
}

type deploymentOnly struct{}

func (deploymentOnly) Secret(context.Context, string) (string, error) {
	return "of the deployment", nil
}

func acme() context.Context { return tenant.WithOrg(context.Background(), "acme") }

func reasonOf(t *testing.T, err error) string {
	t.Helper()
	var unusable *Error
	if !errors.As(err, &unusable) {
		t.Fatalf("err = %v, want a connector error", err)
	}
	return unusable.Reason
}

func TestDatabaseAddresses(t *testing.T) {
	secretsOf := vault{deployment: map[string]string{"env://ERP": "of-dsnref", "vault://erp": "of-external-vault", "vault://blank": " "},
		acme: map[string]string{"vault://erp": " of-acme\n", "vault://blank": " "}}
	for _, tc := range []struct {
		name, variable, ref  string
		ofDefault, defaultIs string // address, or reason if it is unusable
		ofAcme               string
	}{
		{"variable", "of-variable", "env://ERP", "of-variable", "free", "has no address: its dsnRef has to name a secret of the organization (vault://<name>)"},
		{"variable and own secret", "of-variable", "vault://erp", "of-variable", "free", "of-acme"},
		{"reference only", "", "env://ERP", "of-dsnref", "checked", "has no address: its dsnRef has to name a secret of the organization (vault://<name>)"},
		{"own secret", "", "vault://erp", "of-external-vault", "checked", "of-acme"},
		{"unknown secret", "", "vault://other", "has no address: set ONTO_SOURCE_ERP_DB_DSN or its dsnRef", "", `has no address: the organization has no secret "other"`},
		{"blank secret", "", "vault://blank", "has no address: set ONTO_SOURCE_ERP_DB_DSN or its dsnRef", "", `has no address: the organization's secret "blank" is empty`},
		{"nothing", "", "", "has no address: set ONTO_SOURCE_ERP_DB_DSN", "", "has no address: its dsnRef has to name a secret of the organization (vault://<name>)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ONTO_SOURCE_ERP_DB_DSN", tc.variable)
			a := Addresses{Secrets: secretsOf}
			conn := spec.Connector{Kind: "postgres", DSNRef: tc.ref}
			dsn, dial, err := a.DSN(context.Background(), "erp-db", conn)
			if err != nil {
				dsn = reasonOf(t, err)
			}
			if dsn != tc.ofDefault || (dial != nil) != (tc.defaultIs == "checked") {
				t.Errorf("default organization: %q, checked = %v; want %q, %s", dsn, dial != nil, tc.ofDefault, tc.defaultIs)
			}
			if dsn, dial, err = a.DSN(acme(), "erp-db", conn); err != nil {
				dsn = reasonOf(t, err)
			} else if dial == nil {
				t.Error("acme connects past its egress policy")
			}
			if dsn != tc.ofAcme {
				t.Errorf("acme: %q, want %q", dsn, tc.ofAcme)
			}
		})
	}
}

// Pools and Kafka clients connect in a context of their own.
func TestConnectionsFollowThePolicyOfTheOrganizationTheyWereMadeFor(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	egress := secrets.NewEgressStore(nil)
	egress.ConnectorHosts = []string{ln.Addr().String()} // open to the default organization only
	a := Addresses{Secrets: vault{deployment: map[string]string{"vault://erp": "x"}, acme: map[string]string{"vault://erp": "x"}}, Egress: egress}
	for org, allowed := range map[string]bool{"default": true, "acme": false} {
		_, dial, err := a.DSN(tenant.WithOrg(context.Background(), org), "erp", spec.Connector{DSNRef: "vault://erp"})
		if err != nil {
			t.Fatal(err)
		}
		c, err := dial(context.Background(), "tcp", ln.Addr().String())
		if (err == nil) != allowed {
			t.Errorf("%s: %v, want allowed = %v", org, err, allowed)
		}
		if c != nil {
			_ = c.Close()
		}
	}
}

func TestHTTPAddresses(t *testing.T) {
	a := Addresses{Secrets: vault{deployment: map[string]string{"vault://api": "https://external-vault.internal"},
		acme: map[string]string{"vault://api": "https://ann:pw@acme.internal/v1/", "vault://dsn": "postgres://ann:pw@acme.internal/db", "vault://query": "https://acme.internal/?key=pw", "vault://broken": "https://ann:pw@acme.internal:port"}}}
	const invalid = "has an invalid address: the secret of its dsnRef has to be http(s)://<host>[/<path>]"
	for _, tc := range []struct {
		name, variable    string
		conn              spec.Connector
		ofDefault, ofAcme string // URL of the endpoint, or reason if it is unusable
	}{
		{"variable", "https://deployment.internal", spec.Connector{Kind: "rest", BaseURL: "https://ontology.internal"}, "https://deployment.internal/parts", "https://ontology.internal/parts"},
		{"base URL", "", spec.Connector{Kind: "rest", BaseURL: "https://ontology.internal/"}, "https://ontology.internal/parts", "https://ontology.internal/parts"},
		{"own secret", "", spec.Connector{Kind: "timeseries_http", BaseURL: "https://ontology.internal", DSNRef: "vault://api"}, "https://ontology.internal/parts", "https://ann:pw@acme.internal/v1/parts"},
		{"missing secret", "", spec.Connector{Kind: "rest", BaseURL: "https://ontology.internal", DSNRef: "vault://other"}, "https://ontology.internal/parts", `has no address: the organization has no secret "other"`},
		{"reference of the deployment", "", spec.Connector{Kind: "rest", BaseURL: "https://ontology.internal", DSNRef: "env://API"}, "https://ontology.internal/parts", "has no address: its dsnRef has to name a secret of the organization (vault://<name>)"},
		{"no address", "", spec.Connector{Kind: "rest"}, "has no baseUrl", "has no baseUrl"},
		{"only a variable", "https://deployment.internal", spec.Connector{Kind: "rest"}, "https://deployment.internal/parts", "has no baseUrl"},
		{"database address", "", spec.Connector{Kind: "rest", DSNRef: "vault://dsn"}, "has no baseUrl", invalid},
		{"address with a query", "", spec.Connector{Kind: "rest", DSNRef: "vault://query"}, "has no baseUrl", invalid},
		{"broken address", "", spec.Connector{Kind: "rest", DSNRef: "vault://broken"}, "has no baseUrl", invalid},
		{"database connector", "", spec.Connector{Kind: "postgres", DSNRef: "vault://dsn"}, "has no baseUrl", "is no HTTP connector"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ONTO_SOURCE_PARTS_API_URL", tc.variable)
			for org, want := range map[string]string{"default": tc.ofDefault, "acme": tc.ofAcme} {
				var got string
				base, err := a.BaseURL(tenant.WithOrg(context.Background(), org), "parts-api", tc.conn)
				if err != nil {
					got = reasonOf(t, err)
					if strings.Contains(err.Error(), "pw") {
						t.Errorf("%s: %v gives the secret away", org, err)
					}
				} else if u, err := base.Join("/parts"); err != nil {
					t.Errorf("%s: %v", org, err)
				} else if got = u.String(); base.Secret != strings.Contains(got, "pw") {
					t.Errorf("%s: secret = %v for %s", org, base.Secret, got)
				}
				if got != want {
					t.Errorf("%s: %q, want %q", org, got, want)
				}
			}
		})
	}
	base, err := a.BaseURL(acme(), "parts-api", spec.Connector{Kind: "rest", DSNRef: "vault://api"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.Join("%zz"); err == nil || strings.Contains(err.Error(), "pw") {
		t.Errorf("invalid endpoint: %v", err)
	}
}

func TestHTTPRequestsOfOrganizationsStayWithinTheEgressPolicy(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	a := Addresses{Egress: secrets.NewEgressStore(nil)}
	for org, allowed := range map[string]bool{"default": true, "acme": false} {
		ctx := tenant.WithOrg(context.Background(), org)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := a.Client(ctx, srv.Client()).Do(req)
		if (err == nil) != allowed {
			t.Errorf("%s: %v, want allowed = %v", org, err, allowed)
		}
		if resp != nil {
			_ = resp.Body.Close()
		}
	}
}

func TestCredentials(t *testing.T) {
	a := Addresses{Secrets: vault{deployment: map[string]string{"env://TOKEN": "t0", "vault://token": "t1", "vault://blank": " \n"}, acme: map[string]string{"vault://token": "t2", "vault://basic": "Basic x", "vault://blank": " \n"}}}
	for _, tc := range []struct{ ref, ofDefault, ofAcme string }{
		{"", "", ""},
		{"env://TOKEN", "Bearer t0", "has no credentials: its authSecretRef has to name a secret of the organization (vault://<name>)"},
		{"vault://token", "Bearer t1", "Bearer t2"},
		{"vault://basic", "has no credentials: its authSecretRef cannot be resolved", "Basic x"},
		{"vault://other", "has no credentials: its authSecretRef cannot be resolved", `has no credentials: the organization has no secret "other"`},
		{"vault://blank", "has no credentials: the secret of its authSecretRef is empty", `has no credentials: the organization's secret "blank" is empty`},
	} {
		for org, want := range map[string]string{"default": tc.ofDefault, "acme": tc.ofAcme} {
			got, err := a.Authorization(tenant.WithOrg(context.Background(), org), spec.Connector{AuthSecretRef: tc.ref})
			if err != nil {
				got = reasonOf(t, err)
			}
			if got != want {
				t.Errorf("%s, %q: %q, want %q", org, tc.ref, got, want)
			}
		}
	}
}

// A provider that cannot tell an organization's secrets from the deployment's is not asked for them.
func TestOrganizationsNeedSecretsOfTheirOwn(t *testing.T) {
	for name, a := range map[string]Addresses{"no provider": {}, "provider of the deployment": {Secrets: deploymentOnly{}}, "no vault": {Secrets: &secrets.Provider{}}} {
		conn := spec.Connector{DSNRef: "vault://erp", AuthSecretRef: "vault://token"}
		if dsn, _, err := a.DSN(acme(), "erp", conn); err == nil || !strings.Contains(reasonOf(t, err), "not available to this service") {
			t.Errorf("%s: %q, %v", name, dsn, err)
		}
		if token, err := a.Authorization(acme(), conn); err == nil {
			t.Errorf("%s: credentials %q", name, token)
		}
	}
}
