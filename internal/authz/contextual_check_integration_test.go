//go:build integration

package authz

import (
	"context"
	"os"
	"testing"
)

// The relationships derived from an object are gone from OpenFGA once it is deleted, but may not be yet.
func TestIntegrationCheckWithRelationshipsOfADeletedObject(t *testing.T) {
	url := os.Getenv("ONTO_TEST_FGA_URL")
	if url == "" {
		t.Skip("ONTO_TEST_FGA_URL not set")
	}
	ctx := context.Background()
	admin := &Admin{APIURL: url}
	store, _, err := admin.EnsureStore(ctx, "contextual-check-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.do(ctx, "DELETE", "/stores/"+store.ID, nil, nil) })
	model, _, err := admin.EnsureModel(ctx, store.ID, []byte(`{"schema_version": "1.1", "type_definitions": [
  {"type": "user"},
  {"type": "site", "relations": {"member": {"this": {}}},
   "metadata": {"relations": {"member": {"directly_related_user_types": [{"type": "user"}]}}}},
  {"type": "material",
   "relations": {"site": {"this": {}}, "viewer": {"tupleToUserset": {"tupleset": {"relation": "site"}, "computedUserset": {"relation": "member"}}}},
   "metadata": {"relations": {"site": {"directly_related_user_types": [{"type": "site"}]}}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	f := NewOpenFGA(url, store.ID, model)
	derived := Tuple{User: "site:SHA", Relation: "site", Object: "material:M-2"}
	if err := f.WriteTuples(ctx, []Tuple{{User: "user:alice", Relation: "member", Object: "site:SHA"}, derived}, nil); err != nil {
		t.Fatal(err)
	}
	check := func(what, user string, extra []Tuple, want bool) {
		t.Helper()
		if ok, err := CheckWith(ctx, f, user, "viewer", "material:M-2", extra); err != nil || ok != want {
			t.Errorf("%s: %s is a viewer = %v, %v, want %v", what, user, ok, err, want)
		}
	}
	check("in the store as well", "user:alice", []Tuple{derived}, true)
	if err := f.WriteTuples(ctx, nil, []Tuple{derived}); err != nil {
		t.Fatal(err)
	}
	check("deleted", "user:alice", nil, false)
	check("deleted, but given", "user:alice", []Tuple{derived}, true)
	check("deleted, but given", "user:bob", []Tuple{derived}, false)
}
