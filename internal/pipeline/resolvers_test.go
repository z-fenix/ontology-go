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
