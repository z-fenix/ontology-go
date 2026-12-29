//go:build integration

package action

import (
	"os"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/authz/authztest"
	"github.com/acme/ontology/internal/tenant"
)

// An automation runs an action that needs a permission (can_assign on the work order, which managers of the base of
// its aircraft have).
func TestIntegrationAutomationNeedsAndUsesItsRights(t *testing.T) {
	e, _, _ := fixture(t)
	fga := authztest.Store(t, os.Getenv("ONTO_TEST_FGA_URL"))
	e.Authz, e.Visible = fga, &authz.VisibleSets{Lister: fga, TTL: -1}
	grant := func(tuples ...authz.Tuple) {
		t.Helper()
		if err := fga.WriteTuples(t.Context(), tuples, nil); err != nil {
			t.Fatal(err)
		}
	}
	grant(authz.Tuple{User: "base:SHA", Relation: "base", Object: "aircraft:B-1234"},
		authz.Tuple{User: "aircraft:B-1234", Relation: "aircraft", Object: "work_order:WO-1"})
	req := assign("WO-1")
	req.Actor = AutomationActor("nightly")

	if _, err := e.Apply(t.Context(), req); err == nil || code(t, err) != "OBJECT_NOT_FOUND" {
		t.Errorf("without any right: %v, want OBJECT_NOT_FOUND", err)
	}
	name := "user:automate~default~nightly" // as an administrator writes it
	grant(authz.Tuple{User: name, Relation: "engineer", Object: "base:SHA"})
	if _, err := e.Apply(t.Context(), req); err == nil || code(t, err) != "PERMISSION_DENIED" {
		t.Errorf("may only view the work order: %v, want PERMISSION_DENIED", err)
	}
	grant(authz.Tuple{User: name, Relation: "manager", Object: "base:SHA"})
	if res, err := e.Apply(t.Context(), req); err != nil || res.Status != StatusCommitted {
		t.Errorf("may assign the work order: %+v, %v", res, err)
	}

	// An automation of the same name in another organization shares the store, not the rights.
	acme := tenant.WithOrg(t.Context(), "acme")
	grant(authz.Tuple{User: "base:SHA", Relation: "base", Object: authz.ObjectName(acme, "aircraft", "B-1234")},
		authz.Tuple{User: authz.ObjectName(acme, "aircraft", "B-1234"), Relation: "aircraft", Object: authz.ObjectName(acme, "work_order", "WO-1")})
	req.Actor.OrgID = "acme"
	if _, err := e.Apply(acme, req); err == nil || code(t, err) != "OBJECT_NOT_FOUND" {
		t.Errorf("automation of another organization: %v, want OBJECT_NOT_FOUND", err)
	}
	grant(authz.Tuple{User: "user:automate~acme~nightly", Relation: "manager", Object: "base:SHA"})
	if res, err := e.Apply(acme, req); err != nil || res.Status != StatusCommitted {
		t.Errorf("automation of another organization with a grant of its own: %+v, %v", res, err)
	}
}
