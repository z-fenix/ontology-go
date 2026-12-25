package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook/webhooktest"
)

func s3Credentials(org, ref string, addr connector.Addresses) (string, error) {
	ont := &spec.CompiledOntology{APIName: "mro", Connectors: map[string]spec.Connector{
		"landing": {Kind: "s3_parquet", Bucket: "landing", AuthSecretRef: ref},
	}}
	got, err := NewConnectorResolver(addr)(tenant.WithOrg(context.Background(), org), ont, "landing")
	if err != nil {
		return "", err
	}
	return got.S3AccessKey + ":" + got.S3SecretKey, nil
}

// A connector that names credentials must not read the source with others: not with those of the deployment if its
// secret is empty, and in an organization other than the default one only with what that organization has stored.
func TestS3ConnectorsUseOnlyTheCredentialsTheyMayName(t *testing.T) {
	t.Setenv("ONTO_S3_ACCESS_KEY", "deployment")
	t.Setenv("ONTO_S3_SECRET_KEY", "secret")
	addr := connector.Addresses{Secrets: webhooktest.Secrets{
		Deployment: map[string]string{"env://S3": "environment:secret", "vault://external": "external:secret", "vault://blank": " \n"},
		Organizations: map[string]map[string]string{
			"acme":  {"vault://own": "acme:secret", "vault://json": `{"accessKey":"acme","secretKey":"json"}`, "vault://blank": " \n"},
			"other": {"vault://others": "other:secret"},
		},
	}}
	for _, tc := range []struct{ org, ref, want, failure string }{
		{"default", "", "deployment:secret", ""},
		{"default", "env://S3", "environment:secret", ""},
		{"default", "vault://external", "external:secret", ""},
		{"default", "vault://own", "", "has no credentials"},
		{"default", "vault://blank", "", "is empty"},
		{"acme", "", ":", ""},
		{"acme", "vault://own", "acme:secret", ""},
		{"acme", "vault://json", "acme:json", ""},
		{"acme", "env://S3", "", "has no credentials"},
		{"acme", "vault://external", "", "has no credentials"},
		{"acme", "vault://others", "", "has no credentials"},
		{"acme", "vault://blank", "", "is empty"},
	} {
		got, err := s3Credentials(tc.org, tc.ref, addr)
		if tc.failure == "" && (err != nil || got != tc.want) {
			t.Errorf("%s, %q: %q, %v; want %q", tc.org, tc.ref, got, err, tc.want)
		}
		var unusable *connector.Error
		if tc.failure != "" && (!errors.As(err, &unusable) || !strings.Contains(err.Error(), tc.failure)) {
			t.Errorf("%s, %q: %q, %v; want a connector error with %q", tc.org, tc.ref, got, err, tc.failure)
		}
	}
	for name, addr := range map[string]connector.Addresses{"no provider": {}, "no vault": {Secrets: &secrets.Provider{}}} {
		if got, err := s3Credentials("acme", "vault://own", addr); err == nil {
			t.Errorf("%s: %q; want an error", name, got)
		}
	}
}

// The runner connects to the addresses of the operator directly and asks about all others.
func TestConnectorsSayWhetherTheOperatorConfiguredTheAddress(t *testing.T) {
	t.Setenv("ONTO_SOURCE_ERP_DSN", "postgres://erp.internal/erp")
	t.Setenv("ONTO_SOURCE_API_URL", "https://api.internal/v1")
	t.Setenv("ONTO_SOURCE_LAKE_ENDPOINT", "https://lake.internal")
	addr := connector.Addresses{Secrets: webhooktest.Secrets{
		Deployment: map[string]string{"env://DB": "postgres://db.example.com/x", "env://KEYS": "key:secret",
			"env://ELSEWHERE": `{"accessKey":"key","secretKey":"secret","endpoint":"https://elsewhere.example.com"}`},
		Organizations: map[string]map[string]string{"acme": {"vault://db": "postgres://db.acme.example/x", "vault://api": "https://api.acme.example"}},
	}}
	ont := &spec.CompiledOntology{APIName: "mro", Connectors: map[string]spec.Connector{
		"erp":       {Kind: "postgres", DSNRef: "vault://db"},
		"legacy":    {Kind: "mysql", DSNRef: "env://DB"},
		"api":       {Kind: "rest", BaseURL: "https://api.example.com", DSNRef: "vault://api"},
		"weather":   {Kind: "rest", BaseURL: "https://weather.example.com"},
		"lake":      {Kind: "s3_parquet", BaseURL: "https://s3.example.com", Bucket: "b"},
		"moved":     {Kind: "s3_parquet", Bucket: "b", AuthSecretRef: "env://ELSEWHERE"},
		"keys":      {Kind: "s3_parquet", Bucket: "b", AuthSecretRef: "env://KEYS"},
		"public":    {Kind: "s3_parquet", BaseURL: "https://s3.example.com", Bucket: "b"},
		"undefined": {Kind: "s3_parquet", Bucket: "b"},
	}}
	for _, tc := range []struct {
		org, connector, endpoint string // ONTO_S3_ENDPOINT
		deployment               bool
	}{
		{"default", "erp", "", true},
		{"default", "legacy", "", false},
		{"default", "api", "", true},
		{"default", "weather", "", false},
		{"default", "lake", "", true},
		{"default", "keys", "http://rustfs:9000", true},
		{"default", "moved", "http://rustfs:9000", false},
		{"default", "public", "http://rustfs:9000", false},
		{"default", "undefined", "", false},
		{"acme", "erp", "", false},
		{"acme", "api", "", false},
		{"acme", "weather", "", false},
		{"acme", "lake", "", false},
		{"acme", "undefined", "http://rustfs:9000", false},
	} {
		t.Setenv("ONTO_S3_ENDPOINT", tc.endpoint)
		got, err := NewConnectorResolver(addr)(tenant.WithOrg(context.Background(), tc.org), ont, tc.connector)
		if err != nil || got.DeploymentAddress != tc.deployment {
			t.Errorf("%s, %s: %+v, %v; want deployment address = %v", tc.org, tc.connector, got, err, tc.deployment)
		}
	}
}

func TestTheDeploymentsBucketIsForTheDefaultOrganizationOnly(t *testing.T) {
	t.Setenv("ONTO_S3_BUCKET", "deployment")
	ont := &spec.CompiledOntology{APIName: "mro", Connectors: map[string]spec.Connector{
		"unnamed": {Kind: "s3_parquet"}, "named": {Kind: "s3_parquet", Bucket: "landing"},
	}}
	for _, tc := range []struct{ org, connector, want string }{
		{"default", "unnamed", "deployment"}, {"default", "named", "landing"},
		{"acme", "unnamed", ""}, {"acme", "named", "landing"},
	} {
		got, err := NewConnectorResolver(connector.Addresses{})(tenant.WithOrg(context.Background(), tc.org), ont, tc.connector)
		if err != nil || got.S3Bucket != tc.want {
			t.Errorf("%s, %s: bucket %q, %v; want %q", tc.org, tc.connector, got.S3Bucket, err, tc.want)
		}
	}
}
