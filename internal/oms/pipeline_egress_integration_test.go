//go:build integration

package oms

import (
	"context"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

// Every organization gets the answers of its own policy, and a change of the policy applies to the next question.
func TestPipelineEgressFollowsThePolicyOfTheOrganization(t *testing.T) {
	pool, ctx := openOMSTestPool(t), context.Background()
	clean := func() { _, _ = pool.Exec(ctx, `DELETE FROM oms.egress_policy WHERE org_id IN ('acme', 'globex')`) }
	clean()
	t.Cleanup(clean)
	egress := secrets.NewEgressStore(pool)
	h := NewHandler(nil, nil, auth.HeaderAuthenticator{}, nil)
	h.SetSecrets(&secrets.Provider{}, egress)
	h.SetPipelineRunnerToken("runner-token")
	ask := func(org string) bool {
		t.Helper()
		status, allowed, reason := askEgress(t, h, "runner-token", `{"orgId":"`+org+`","protocol":"tcp","host":"db.acme.example:5432","address":"10.1.2.3"}`)
		if status != 200 {
			t.Fatalf("%s: HTTP %d %s", org, status, reason)
		}
		return allowed
	}
	if ask("acme") {
		t.Error("acme has no policy, but may connect")
	}
	policy := secrets.EgressPolicy{AllowedHosts: []string{"db.acme.example"}}
	if _, err := egress.UpsertPolicy(tenant.WithOrg(ctx, "acme"), "ann", policy); err != nil {
		t.Fatal(err)
	}
	if !ask("acme") || ask("globex") {
		t.Error("the policy of acme has to allow acme, and nobody else, to connect")
	}
	policy.BlockPrivateIPs = true
	if _, err := egress.UpsertPolicy(tenant.WithOrg(ctx, "acme"), "ann", policy); err != nil {
		t.Fatal(err)
	}
	if ask("acme") {
		t.Error("acme may still connect to a private address")
	}
	if status, _, _ := askEgress(t, h, "runner-token", strings.Repeat("{", 3)); status != 400 {
		t.Errorf("malformed question: HTTP %d", status)
	}
}
