package pipeline

import (
	"context"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook/webhooktest"
)

// A connector that names credentials of its own must not read the source with those of the deployment.
func TestS3ConnectorWithAnEmptySecretDoesNotUseTheDeploymentCredentials(t *testing.T) {
	t.Setenv("ONTO_S3_ACCESS_KEY", "deployment")
	t.Setenv("ONTO_S3_SECRET_KEY", "deployment-secret")
	resolve := NewConnectorResolver(connector.Addresses{Secrets: webhooktest.Secrets{Deployment: map[string]string{
		"vault://blank": " \n", "vault://landing": "own:own-secret",
	}}})
	for _, tc := range []struct{ ref, accessKey, secretKey, failure string }{
		{"", "deployment", "deployment-secret", ""},
		{"vault://landing", "own", "own-secret", ""},
		{"vault://blank", "", "", `"vault://blank": the secret is empty`},
	} {
		ont := &spec.CompiledOntology{APIName: "mro", Connectors: map[string]spec.Connector{
			"landing": {Kind: "s3_parquet", Bucket: "landing", AuthSecretRef: tc.ref},
		}}
		got, err := resolve(context.Background(), ont, "landing")
		if tc.failure != "" {
			if err == nil || !strings.Contains(err.Error(), tc.failure) {
				t.Errorf("%q: access key %q, %v; want an error with %s", tc.ref, got.S3AccessKey, err, tc.failure)
			}
			continue
		}
		if err != nil || got.S3AccessKey != tc.accessKey || got.S3SecretKey != tc.secretKey {
			t.Errorf("%q: access key %q, %v; want %q", tc.ref, got.S3AccessKey, err, tc.accessKey)
		}
	}
}
