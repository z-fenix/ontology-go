//go:build integration

package iam

import (
	"bytes"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/authz/authztest"
)

// An application that signs in as itself asks IAM for its rights. An account whose username looks like the name of the
// application in OpenFGA has rights of its own.
func TestIntegrationApplicationAsksForItsOwnRights(t *testing.T) {
	fga := authztest.Store(t, os.Getenv("ONTO_TEST_FGA_URL"))
	box, err := NewSecretBox(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	store := NewMemStore()
	svc, err := NewService(t.Context(), store, box, &FGABridge{Client: fga}, "http://127.0.0.1:8087", nil)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(svc).Routes()
	if err := store.UpsertOrganization(t.Context(), &Organization{ID: "default", Name: "default", Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertGroup(t.Context(), &Group{ID: "g-1", OrgID: "default", Name: "readers"}); err != nil {
		t.Fatal(err)
	}
	lookalike := &User{ID: "u-1", OrgID: "default", Username: "client~billing", Status: UserStatusActive}
	if err := store.UpsertUser(t.Context(), lookalike); err != nil {
		t.Fatal(err)
	}
	if err := store.SetUserGroups(t.Context(), lookalike.ID, []string{"g-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SyncAllToOpenFGA(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := fga.WriteTuples(t.Context(), []authz.Tuple{{User: "group:readers#member", Relation: "viewer", Object: "ontology:mro"}}, nil); err != nil {
		t.Fatal(err)
	}
	app := &Application{ClientID: "billing", OrgID: "default"}
	account, err := svc.ResolveIdentity(t.Context(), lookalike.ID)
	if err != nil {
		t.Fatal(err)
	}
	expect := func(what string, who *ResolvedIdentity, want string) {
		t.Helper()
		tok, err := svc.IssueTokens(t.Context(), who, IssueOptions{ClientID: "billing", Scopes: []string{"ontology:read"}})
		if err != nil {
			t.Fatal(err)
		}
		w := doSCIMReq(t, h, http.MethodPost, "/api/v1/iam/check", tok.AccessToken, map[string]any{"relation": "viewer", "object": "ontology:mro"})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"allowed":`+want) {
			t.Errorf("%s: %d %s, want allowed %s", what, w.Code, w.Body, want)
		}
	}
	expect("member of the readers", account, "true")
	expect("application without a grant", app.identity(), "false")
	if err := fga.WriteTuples(t.Context(), []authz.Tuple{{User: "user:client~billing", Relation: "viewer", Object: "ontology:mro"}}, nil); err != nil {
		t.Fatal(err)
	}
	expect("application with a grant", app.identity(), "true")
}
