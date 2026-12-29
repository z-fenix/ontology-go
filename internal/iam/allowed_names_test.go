package iam

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-ldap/ldap/v3"

	"github.com/acme/ontology/internal/authz"
)

// formerNamesStoreContract holds for every Store: what got its name before there were checks can still be changed, but it
// cannot get another name that is not allowed.
func formerNamesStoreContract(t *testing.T, store Store, orgID string) {
	t.Helper()
	ctx := context.Background()
	for _, c := range []struct {
		kind string
		save func(name string) error
	}{
		{"user", func(name string) error {
			return store.UpsertUser(ctx, &User{ID: "u-" + orgID, OrgID: orgID, Username: name, Status: UserStatusDisabled})
		}},
		{"group", func(name string) error {
			return store.UpsertGroup(ctx, &Group{ID: "g-" + orgID, OrgID: orgID, Name: name, Description: "changed"})
		}},
		{"role", func(name string) error {
			return store.UpsertRole(ctx, &Role{ID: "r-" + orgID, OrgID: orgID, Name: name, Description: "changed"})
		}},
	} {
		if err := c.save("x-" + orgID); err != nil {
			t.Fatal(err)
		}
		if err := SetNameUnchecked(ctx, store, c.kind, c.kind[:1]+"-"+orgID, "x "+orgID); err != nil {
			t.Fatal(err)
		}
		if err := c.save("x " + orgID); err != nil {
			t.Errorf("%s with a name from before: %v", c.kind, err)
		}
		if err := c.save("y " + orgID); !errors.Is(err, ErrNameNotAllowed) {
			t.Errorf("%s renamed: %v, want ErrNameNotAllowed", c.kind, err)
		}
	}
}

func TestNamesFromBeforeCanBeKept(t *testing.T) {
	store := NewMemStore()
	formerNamesStoreContract(t, store, "default")

	// Client IDs and IDs of organizations cannot be changed at all.
	store.apps["my app"] = Application{ClientID: "my app", OrgID: "default", Enabled: true}
	if err := store.UpsertApplication(t.Context(), &Application{ClientID: "my app", OrgID: "default"}); err != nil {
		t.Errorf("application: %v", err)
	}
	store.orgs["Acme Corp"] = Organization{ID: "Acme Corp", AllowedOntologies: []string{"my ontology"}}
	if err := store.UpsertOrganization(t.Context(), &Organization{ID: "Acme Corp", AllowedOntologies: []string{"mro", "my ontology"}}); err != nil {
		t.Errorf("organization: %v", err)
	}
	if err := store.UpsertOrganization(t.Context(), &Organization{ID: "Acme Corp", AllowedOntologies: []string{"a:b"}}); !errors.Is(err, ErrNameNotAllowed) {
		t.Errorf("organization with another ontology: %v, want ErrNameNotAllowed", err)
	}
}

func TestFederatedSignInWithANameThatIsNotAllowed(t *testing.T) {
	for name, code := range map[string]string{"Mia Chen": "NAME_NOT_ALLOWED", "client:billing": "USERNAME_RESERVED"} {
		_, _, srv, store := newTestIAM(t)
		fakeIdentityProvider(t, store, "idp-corp", "default", map[string]any{"sub": "ext-1", "preferred_username": name})
		loc, _ := federatedSignIn(t, srv.URL, "idp-corp")
		if loc.Path != "/login" || loc.Query().Get("error") != code {
			t.Errorf("%s was redirected to %s, want the login page with %s", name, loc, code)
		}
		if _, err := store.GetUserByUsername(t.Context(), name); !errors.Is(err, ErrNotFound) {
			t.Errorf("account %s: %v, want none", name, err)
		}
		logs, err := store.ListAuditLogs(t.Context(), "default", 10, name, "auth.federation")
		if err != nil || len(logs) != 1 || logs[0].Outcome != "DENIED" || logs[0].Detail["reason"] != code || logs[0].Detail["externalSubject"] != "ext-1" {
			t.Errorf("audit log for %s: %+v, %v", name, logs, err)
		}

		// Sign-in with a directory password reports the same.
		w := httptest.NewRecorder()
		if err := checkUsername(name); !writeSignInErr(w, err) || w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), code) {
			t.Errorf("response for %v: %d %s", err, w.Code, w.Body)
		}
	}
}

func TestDirectoryUsersWithoutAnAccountAreListed(t *testing.T) {
	svc, _, _, store := newTestIAM(t)
	fakeIdentityProvider(t, store, "corp", "default", nil)
	idp, err := store.GetIdentityProvider(t.Context(), "corp")
	if err != nil {
		t.Fatal(err)
	}
	idp.ClaimMapping = map[string]string{"username": "uid"}
	entry := func(uid string) *ldap.Entry {
		return ldap.NewEntry("uid="+uid+",dc=corp", map[string][]string{"uid": {uid}})
	}
	entries := []*ldap.Entry{entry("ann"), entry("night shift"), entry("sys_admin"), entry("ben")}
	out := svc.saveDirectoryUsers(t.Context(), idp, entries)
	if out.Synced != 2 || !slices.Equal(out.NeedLink, []string{"sys_admin"}) || len(out.Refused) != 1 || out.Refused[0].Name != "night shift" || !strings.Contains(out.Refused[0].Reason, "spaces") {
		t.Errorf("sync = %+v", out)
	}

	// An account that was disabled here is not a problem of the directory.
	ann, err := store.GetUserByUsername(t.Context(), "ann")
	if err != nil {
		t.Fatal(err)
	}
	ann.Status = UserStatusDisabled
	if err := store.UpsertUser(t.Context(), ann); err != nil {
		t.Fatal(err)
	}
	if out := svc.saveDirectoryUsers(t.Context(), idp, entries[:1]); out.Synced != 0 || len(out.Refused) != 0 {
		t.Errorf("sync with a disabled account = %+v", out)
	}
}

// A tuple in the list says why OpenFGA refuses it, also when another replica has tried it.
func TestReasonsOfRefusedTuples(t *testing.T) {
	for user, want := range map[string]string{
		"user:a#b":                 `the name "user:a#b" must not contain "#"`,
		"group:night shift#member": `the name "group:night shift" must not contain spaces`,
		"group:ops#member":         "the authorization model has no such type or relation",
		"user:mia":                 "the authorization model has no such type or relation",
	} {
		if got := refusalReason(authz.Tuple{User: user, Relation: "assignee", Object: "role:releaser"}); got != want {
			t.Errorf("%s: %s, want %s", user, got, want)
		}
	}
}
