//go:build integration

package oms

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/automate"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

// Trying out an automation reads the same series as the automation itself: an organization's own, not the deployment's.
func TestAutomationDryRunsReadTheSeriesOfTheOrganization(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	acme := tenant.WithOrg(ctx, "acme")
	clean := func() {
		for _, table := range []string{"oms.tenant_secret", "oms.egress_policy", "automate.run_history"} {
			_, _ = pool.Exec(ctx, `DELETE FROM `+table+` WHERE org_id = 'acme'`)
		}
		_, _ = pool.Exec(ctx, `TRUNCATE oms.secret_audit`) // the audit ledger refuses DELETE
		_, _ = pool.Exec(ctx, `DELETE FROM automate.run_history WHERE ontology = 'mro'`)
	}
	clean()
	t.Cleanup(clean)
	sent := "" // the credentials of the last request
	system := func(value int) (string, *int) {
		requests := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			sent = r.Header.Get("Authorization")
			fmt.Fprintf(w, `{"points":[{"ts":"2026-03-01T10:00:00Z","value":%d}]}`, value)
		}))
		t.Cleanup(srv.Close)
		return srv.URL, &requests
	}
	deployment, atDeployment := system(950)
	own, atAcme := system(100)
	t.Setenv("ONTO_SOURCE_TELEMETRY_URL", deployment)
	t.Setenv("DEPLOYMENT_TOKEN", "deployment-token")

	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", Actor: "alice", Files: []SourceFile{
		{Path: "ontology.yaml", Content: `ontology:
  apiName: mro
  displayName: MRO
  connectors:
    mro_db: { kind: postgres, dsnRef: "vault://x" }
    telemetry: { kind: timeseries_http, baseUrl: "` + deployment + `", dsnRef: "vault://telemetry" }
    secured: { kind: timeseries_http, baseUrl: "` + deployment + `", authSecretRef: "env://DEPLOYMENT_TOKEN" }
    elsewhere: { kind: timeseries_http, baseUrl: "` + own + `" }
`},
		{Path: "wo.yaml", Content: woYAML(`    load: { type: timeseries, timeseries: { connector: telemetry } }
    secured: { type: timeseries, timeseries: { connector: secured } }
    elsewhere: { type: timeseries, timeseries: { connector: elsewhere } }
`)},
		{Path: "close.yaml", Content: `actionType:
  apiName: closeOrder
  parameters:
    order: { type: objectRef<WorkOrder>, required: true }
  rules:
    - modifyObject: { object: "{{order}}", set: { status: CLOSED } }
`},
		{Path: "automations.yaml", Content: `automationTypes:
  - apiName: overload
    enabled: true
    trigger:
      timeseries: { objectType: WorkOrder, property: load, agg: max, op: gt, threshold: 900 }
    action: { type: closeOrder, parameters: { order: "{{pk}}" } }
  - apiName: overloadSecured
    trigger:
      timeseries: { objectType: WorkOrder, property: secured, agg: max, op: gt, threshold: 900 }
    action: { type: closeOrder, parameters: { order: "{{pk}}" } }
  - apiName: overloadElsewhere
    trigger:
      timeseries: { objectType: WorkOrder, property: elsewhere, agg: max, op: gt, threshold: 900 }
    action: { type: closeOrder, parameters: { order: "{{pk}}" } }
`},
	}}); err != nil {
		t.Fatalf("%v %v", err, apperr.As(err).Details)
	}
	if _, err := pool.Exec(ctx, `UPDATE oms.ontology SET shared = true WHERE api_name = 'mro'`); err != nil {
		t.Fatal(err)
	}
	ont, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil {
		t.Fatal(err)
	}
	for _, octx := range []struct{ org, pk string }{{"default", "WO-1"}, {"acme", "WO-2"}} {
		c := tenant.WithOrg(ctx, octx.org)
		if err := tenant.WithTx(c, pool, func(tx pgx.Tx) error {
			_, err := objstore.New(pool).ApplyEdits(c, tx, ont, []objstore.Edit{{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: octx.pk},
				Changes: map[string]any{"status": "OPEN", "load": map[string]any{"seriesId": "s"},
					"secured": map[string]any{"seriesId": "s"}, "elsewhere": map[string]any{"seriesId": "s"}}}})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	vault, err := secrets.NewStore(pool, []byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	egress := secrets.EgressStoreFromEnv(pool)
	hd := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"onto-owners"})
	hd.SetSecrets(&secrets.Provider{BuiltIn: vault, Consumer: "oms"}, egress)
	h := hd.Routes()
	dryRun := func(org, automation string) automate.DryRunResult {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/automations/"+automation+"/dry-run", nil)
		req.Header.Set("X-Actor", "ann")
		req.Header.Set("X-Actor-Groups", "onto-owners")
		req.Header.Set("X-Org-Id", org)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var res automate.DryRunResult
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || w.Code != http.StatusOK || res.EvaluatedCount != 1 {
			t.Fatalf("dry run for %s = %d %s", org, w.Code, w.Body)
		}
		return res
	}
	refused := func(reason string) {
		t.Helper()
		*atDeployment, *atAcme = 0, 0
		if res := dryRun("acme", "overload"); !strings.Contains(res.Summary, "could not be read") || !strings.Contains(res.Summary, reason) || res.WouldTrigger {
			t.Errorf("dry run for acme = %+v, want %q", res, reason)
		}
		if *atDeployment+*atAcme != 0 {
			t.Errorf("%s: %d requests to the deployment, %d to acme", reason, *atDeployment, *atAcme)
		}
	}

	if res := dryRun("default", "overload"); !res.WouldTrigger {
		t.Errorf("dry run for the default organization = %+v, want the deployment's 950", res)
	}
	// Like the automation, a dry run for the default organization sends the connector's credentials and keeps to the
	// egress policy.
	if res := dryRun("default", "overloadSecured"); !res.WouldTrigger || sent != "Bearer deployment-token" {
		t.Errorf("dry run with credentials = %+v, sent %q", res, sent)
	}
	if res := dryRun("default", "overloadElsewhere"); !strings.Contains(res.Summary, "is not in the egress allowlist") || *atAcme != 0 {
		t.Errorf("dry run against a host that is not allowed = %+v after %d requests", res, *atAcme)
	}
	refused(`the organization has no secret "telemetry"`)
	if _, err := vault.Set(acme, "ann", secrets.SetSecretRequest{Name: "telemetry", Value: own}); err != nil {
		t.Fatal(err)
	}
	refused("is not in the egress allowlist")
	if _, err := egress.UpsertPolicy(acme, "ann", secrets.EgressPolicy{AllowedHosts: []string{strings.TrimPrefix(own, "http://")}}); err != nil {
		t.Fatal(err)
	}
	if res := dryRun("acme", "overload"); res.WouldTrigger || strings.Contains(res.Summary, "could not be read") || *atAcme != 1 {
		t.Errorf("dry run for acme = %+v after %d requests, want its own 100", res, *atAcme)
	}
}
