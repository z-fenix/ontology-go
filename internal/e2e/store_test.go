//go:build integration

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/acme/ontology/internal/authz"
)

// TestPlatformsHaveStoresOfTheirOwn sets up the permissions of two platforms in the same OpenFGA, as two runs of the
// tests at the same time do. What one takes back must stay in the other.
func TestPlatformsHaveStoresOfTheirOwn(t *testing.T) {
	fga := os.Getenv("ONTO_TEST_FGA_URL")
	if fga == "" {
		t.Skip("ONTO_TEST_FGA_URL not set")
	}
	dir := t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", filepath.Join(dir, "ontoctl"), "./cmd/ontoctl")
	build.Dir = repo
	output(t, build)

	assigned := authz.Tuple{User: "user:bob", Relation: "assignee", Object: "work_order:WO-20261201-0001"}
	var stores [2]*authz.OpenFGA
	for i := range stores {
		p := &platform{source: repo, dir: dir, env: map[string]string{"ONTO_FGA_URL": fga, "HOME": dir}}
		p.createStore(t)
		stores[i] = authz.NewOpenFGA(fga, p.env["ONTO_FGA_STORE_ID"], p.env["ONTO_FGA_MODEL_ID"])
		if err := stores[i].WriteTuples(t.Context(), []authz.Tuple{assigned}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := stores[0].WriteTuples(t.Context(), nil, []authz.Tuple{assigned}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{false, true} {
		got := false
		if err := stores[i].EachTuple(t.Context(), stores[i].StoreID, func(tuple authz.Tuple) { got = got || tuple == assigned }); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("platform %d has the permission: %t, want %t", i+1, got, want)
		}
	}
}
