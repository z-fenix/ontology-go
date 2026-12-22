//go:build integration

package automate

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// acme shares the ontology with the default organization. Its triggers must not watch the deployment's telemetry.
func TestIntegrationOrganizationsWatchTheirOwnSeries(t *testing.T) {
	f := setup(t)
	clean := func() {
		for _, table := range []string{"oms.tenant_secret", "oms.egress_policy"} {
			f.exec(t, `DELETE FROM `+table+` WHERE org_id = 'acme'`)
		}
		f.exec(t, `TRUNCATE oms.secret_audit`) // the audit ledger refuses DELETE
	}
	clean()
	t.Cleanup(clean)
	requests, authorization := map[float64]int{}, map[float64]string{} // by the value the system answers with
	system := func(value float64) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests[value]++
			authorization[value] = r.Header.Get("Authorization")
			fmt.Fprintf(w, `{"points":[{"ts":"2026-03-01T10:00:00Z","value":%v}]}`, value)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	const ofDeployment, ofAcme = 1.0, 2.0
	deployment, own := system(ofDeployment), system(ofAcme)
	t.Setenv("ONTO_SOURCE_TELEMETRY_URL", deployment)
	t.Setenv("DEPLOYMENT_TOKEN", "deployment-token")

	vault, err := secrets.NewStore(f.pool, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	egress := secrets.EgressStoreFromEnv(f.pool)
	series := SeriesReader{HTTP: egress.Client(5 * time.Second), Egress: egress, Secrets: &secrets.Provider{BuiltIn: vault, Consumer: "automate-service"}}
	acme := tenant.WithOrg(context.Background(), "acme")
	read := func(ctx context.Context, conn spec.Connector) (float64, error) {
		conn.Kind = "timeseries_http"
		ont := &spec.CompiledOntology{Connectors: map[string]spec.Connector{"telemetry": conn},
			ObjectTypes: map[string]*spec.ObjectType{"Engine": {Properties: map[string]*spec.Property{"egt": {TimeSeries: &spec.TimeSeriesConfig{Connector: "telemetry"}}}}}}
		v, _, err := series.metric(ctx, ont, &objstore.Object{Props: map[string]any{"egt": map[string]any{"seriesId": "s"}}},
			&spec.AutomationTimeSeriesTrigger{ObjectType: "Engine", Property: "egt", Agg: "last"})
		return v, err
	}
	reads := func(what string, ctx context.Context, conn spec.Connector, want float64) {
		t.Helper()
		if got, err := read(ctx, conn); err != nil || got != want {
			t.Errorf("%s: %v, %v; want %v", what, got, err, want)
		}
	}
	refused := func(what string, conn spec.Connector, reason string) {
		t.Helper()
		before := requests[ofDeployment] + requests[ofAcme]
		if got, err := read(acme, conn); err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("%s: %v, %v; want an error with %q", what, got, err, reason)
		} else if strings.Contains(err.Error(), "ann:") || strings.Contains(err.Error(), "/secret-path") {
			t.Errorf("%s: %v gives the address away", what, err)
		}
		if n := requests[ofDeployment] + requests[ofAcme]; n != before {
			t.Errorf("%s: %d requests", what, n-before)
		}
	}

	shared := spec.Connector{BaseURL: deployment, DSNRef: "vault://telemetry"}
	reads("default organization", context.Background(), shared, ofDeployment)
	refused("no secret", shared, `the organization has no secret "telemetry"`)
	if _, err := vault.Set(acme, "ann", secrets.SetSecretRequest{Name: "telemetry", Value: strings.Replace(own, "http://", "http://ann:hunter2@", 1) + "/secret-path"}); err != nil {
		t.Fatal(err)
	}
	refused("secret whose host is not allowed", shared, "is not in the egress allowlist")
	refused("base URL of the deployment", spec.Connector{BaseURL: deployment}, "is not in the egress allowlist")
	refused("reference of the deployment", spec.Connector{DSNRef: "env://ONTO_SOURCE_TELEMETRY_URL"}, "has to name a secret of the organization")
	if _, err := egress.UpsertPolicy(acme, "ann", secrets.EgressPolicy{AllowedHosts: []string{strings.TrimPrefix(own, "http://")}}); err != nil {
		t.Fatal(err)
	}
	reads("own address", acme, shared, ofAcme)
	reads("base URL of the ontology", acme, spec.Connector{BaseURL: own}, ofAcme)

	withToken := spec.Connector{BaseURL: own, AuthSecretRef: "env://DEPLOYMENT_TOKEN"}
	refused("credentials of the deployment", withToken, "authSecretRef has to name a secret of the organization")
	reads("default organization with credentials", context.Background(), withToken, ofDeployment)
	if sent := authorization[ofDeployment]; sent != "Bearer deployment-token" {
		t.Errorf("the default organization sends %q", sent)
	}
	if _, err := vault.Set(acme, "ann", secrets.SetSecretRequest{Name: "token", Value: "acme-token"}); err != nil {
		t.Fatal(err)
	}
	reads("own credentials", acme, spec.Connector{BaseURL: own, AuthSecretRef: "vault://token"}, ofAcme)
	if sent := authorization[ofAcme]; sent != "Bearer acme-token" {
		t.Errorf("acme sends %q", sent)
	}
}
