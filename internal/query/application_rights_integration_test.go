//go:build integration

package query

import (
	"os"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/authz/authztest"
)

// An application that signs in as itself reads an aircraft, which engineers of its base may view.
func TestIntegrationApplicationNeedsAndUsesItsRights(t *testing.T) {
	s, _ := fixture(t)
	fga := authztest.Store(t, os.Getenv("ONTO_TEST_FGA_URL"))
	s.Authz, s.Visible = fga, &authz.VisibleSets{Lister: fga, TTL: -1}
	grant := func(tuples ...authz.Tuple) {
		t.Helper()
		if err := fga.WriteTuples(t.Context(), tuples, nil); err != nil {
			t.Fatal(err)
		}
	}
	grant(authz.Tuple{User: "base:SHA", Relation: "base", Object: "aircraft:B-1"})
	app := Caller{ID: "client:billing", Kind: "SERVICE"}

	if _, _, err := s.Get(t.Context(), app, nil, "Aircraft", "B-1"); err == nil || code(t, err) != "OBJECT_NOT_FOUND" {
		t.Errorf("without any right: %v, want OBJECT_NOT_FOUND", err)
	}
	grant(authz.Tuple{User: "user:client~billing", Relation: "engineer", Object: "base:SHA"})
	if _, _, err := s.Get(t.Context(), app, nil, "Aircraft", "B-1"); err != nil {
		t.Errorf("an engineer of the base does not see the aircraft: %v", err)
	}
	account := Caller{ID: "client~billing", Kind: "USER"}
	if _, _, err := s.Get(t.Context(), account, nil, "Aircraft", "B-1"); err == nil || code(t, err) != "OBJECT_NOT_FOUND" {
		t.Errorf("an account named like the grant: %v, want OBJECT_NOT_FOUND", err)
	}
}
