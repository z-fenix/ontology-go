package iam

import (
	"bytes"
	"context"
	"net/http/httptest"
	"net/url"
	"testing"
)

// replicas starts two services on one store, like two pods on one database.
func replicas(t *testing.T, store Store) (first, second string) {
	t.Helper()
	box, err := NewSecretBox(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	start := func() string {
		svc, err := NewService(context.Background(), store, box, nil, "http://127.0.0.1:8087", nil)
		if err != nil {
			t.Fatal(err)
		}
		svc.DemoEnabled = true
		if err := svc.SeedDefaults(context.Background(), "Ontology@2026"); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(NewHandler(svc).Routes())
		t.Cleanup(srv.Close)
		svc.Issuer = srv.URL
		return srv.URL
	}
	return start(), start()
}

// checkSignInAcrossReplicas starts federated sign-ins on one replica and finishes them on the other.
func checkSignInAcrossReplicas(t *testing.T, store Store, providerID, subject string) {
	first, second := replicas(t, store)
	fakeIdentityProvider(t, store, providerID, "default", map[string]any{"sub": subject, "preferred_username": subject})

	state := federationState(t, first, providerID)
	if loc, cookies := federationCallback(t, second, providerID, state); loc.Path != "/account" || len(cookies) == 0 {
		t.Fatalf("finishing on the other replica redirected to %s", loc)
	}
	alice := signIn(t, first, "alice") // a signed-in browser is sent back to a page that shows the error
	for _, base := range []string{first, second} {
		if loc, _ := federationCallback(t, base, providerID, state, alice); loc.Query().Get("error") != "FEDERATION_FAILED" {
			t.Errorf("a used state was accepted again: %s", loc)
		}
	}

	// A link stays bound to the browser session that started it, also on another replica.
	linkID := "linked-" + providerID
	fakeIdentityProvider(t, store, linkID, "default", map[string]any{"sub": "ext-alice", "preferred_username": "ext-alice"})
	startLink := func() string {
		got := callAPI(t, "POST", first+"/api/v1/iam/account/identities/"+linkID+"/link", "", `{"password":"Ontology@2026"}`, alice)
		target, _ := got.Body["authorizeUrl"].(string)
		u, err := url.Parse(target)
		if err != nil || u.Query().Get("state") == "" {
			t.Fatalf("start linking: status %d %v", got.Status, got.Body)
		}
		return u.Query().Get("state")
	}
	if loc, _ := federationCallback(t, second, linkID, startLink(), signIn(t, first, "alice")); loc.Query().Get("error") != "FEDERATION_FAILED" {
		t.Errorf("another browser session completed the link: %s", loc)
	}
	if loc, _ := federationCallback(t, second, linkID, startLink(), alice); loc.Path != "/account" || loc.Query().Get("error") != "" {
		t.Errorf("linking on the other replica redirected to %s", loc)
	}
}

func TestFederatedSignInFinishesOnAnotherReplica(t *testing.T) {
	checkSignInAcrossReplicas(t, NewMemStore(), "idp-corp", "newcomer")
}
