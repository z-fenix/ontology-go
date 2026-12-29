//go:build integration

package iam_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/iam"
)

const outstandingPath = "/api/v1/iam/fga/tuples/outstanding"

// setFormerName gives a row a name that versions up to 1.2.0 accepted, and starts a sync as an upgrade does.
func (f *removalFixture) setFormerName(t *testing.T, kind, id, name string) {
	t.Helper()
	if err := iam.SetNameUnchecked(t.Context(), f.svc.Store, kind, id, name); err != nil {
		t.Fatal(err)
	}
	_, _ = f.svc.SyncAllToOpenFGA(t.Context()) // returns an error, because OpenFGA refuses the name
}

// outstanding returns "<state> <user> <relation> <object>" of the rights that OpenFGA lacks, without the store.
func (f *removalFixture) outstanding(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, v := range f.call(t, http.MethodGet, outstandingPath, nil)["tuples"].([]any) {
		m := v.(map[string]any)
		s := strings.Join([]string{m["state"].(string), m["user"].(string), m["relation"].(string), m["object"].(string)}, " ")
		if m["state"] == "REFUSED" && m["reason"] == "" {
			t.Errorf("no reason: %v", m)
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func TestIntegrationNamesThatOpenFGACannotStoreAreNotAllowed(t *testing.T) {
	scimUser := func(name string) map[string]any {
		return map[string]any{"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:User"}, "userName": name, "active": true}
	}
	eachStore(t, func(t *testing.T, f *removalFixture) {
		f.hangarWithMember(t)
		f.assignRole(t, "user", "usr-mia")
		clerk := f.call(t, http.MethodPost, "/scim/v2/Users", scimUser("clerk"))["id"].(string)
		for _, c := range []struct {
			what, method, path string
			body               any
			mention            string
		}{
			{"account with a colon", http.MethodPost, usersPath, map[string]any{"username": "a:b"}, `":"`},
			{"account with a space", http.MethodPost, usersPath, map[string]any{"username": "night shift"}, "space"},
			{"account called *", http.MethodPost, usersPath, map[string]any{"username": "*"}, `"*"`},
			{"account with a long name", http.MethodPost, usersPath, map[string]any{"username": strings.Repeat("张", 170)}, "long"},
			{"account from the directory", http.MethodPost, "/scim/v2/Users", scimUser("a#b"), `"#"`},
			{"account renamed by the directory", http.MethodPut, "/scim/v2/Users/" + clerk, scimUser("a b"), "space"},
			{"account patched by the directory", http.MethodPatch, "/scim/v2/Users/" + clerk, patch(map[string]any{"op": "replace", "path": "userName", "value": "a:b"}), `":"`},
			{"group", http.MethodPost, groupsPath, map[string]any{"name": "night shift"}, "space"},
			{"group with a star", http.MethodPost, groupsPath, map[string]any{"name": "a*b"}, `"*"`},
			{"renamed group", http.MethodPut, groupsPath + "/grp-hangar", map[string]any{"name": "hangar:1"}, `":"`},
			{"group from the directory", http.MethodPost, "/scim/v2/Groups", map[string]any{"displayName": strings.Repeat("x", 300)}, "long"},
			{"role", http.MethodPost, rolesPath, map[string]any{"name": "night#shift"}, `"#"`},
			{"renamed role", http.MethodPut, rolesPath + "/role-releaser", map[string]any{"name": "a b"}, "space"},
			{"application", http.MethodPost, "/api/v1/iam/applications", map[string]any{"clientId": "my app"}, "space"},
			{"organization", http.MethodPost, "/api/v1/iam/organizations", map[string]any{"name": "Acme Corp"}, "lowercase"},
			{"ontology of an organization", http.MethodPut, "/api/v1/iam/organizations/default", map[string]any{"name": "default", "allowedOntologies": []string{"mro", "my ontology"}}, "space"},
			{"new organization with an administrator", http.MethodPost, "/api/v1/iam/organizations/onboard", map[string]any{"id": "names-1", "adminUsername": "a b", "adminPassword": "Ontology@2026"}, "space"},
			{"new organization with an ontology", http.MethodPost, "/api/v1/iam/organizations/onboard", map[string]any{"id": "names-1", "adminUsername": "ann", "adminPassword": "Ontology@2026", "allowedOntologies": []string{"a:b"}}, `":"`},
			{"object of a grant", http.MethodPost, grantsPath, map[string]any{"subjectType": "user", "subjectId": "usr-mia", "relation": "grant", "objectType": "resource", "objectId": "menu:x"}, `":"`},
		} {
			status, _, out := f.request(t, c.method, c.path, c.body)
			code, message := out["errorCode"], out["message"]
			if strings.HasPrefix(c.path, "/scim/") {
				code, message = map[any]any{"invalidValue": "NAME_NOT_ALLOWED"}[out["scimType"]], out["detail"]
			}
			if msg, _ := message.(string); status != http.StatusBadRequest || code != "NAME_NOT_ALLOWED" || !strings.Contains(msg, c.mention) {
				t.Errorf("%s: %d %v, want 400 NAME_NOT_ALLOWED that mentions %s", c.what, status, out, c.mention)
			}
		}
		if _, err := f.svc.Store.GetOrganization(t.Context(), "names-1"); err == nil {
			t.Error("the organization was created without its administrator or ontologies")
		}
		if got := f.outstanding(t); len(got) != 0 {
			t.Errorf("OpenFGA lacks %v", got)
		}
		for _, name := range []string{"张三", "ann@example.com", `ACME\ann`, "auth0|5f7c", "a/b~c", "R&D*"} {
			f.call(t, http.MethodPost, usersPath, map[string]any{"username": name})
		}
		if got := f.outstanding(t); len(got) != 0 {
			t.Errorf("OpenFGA lacks rights of accounts whose names are allowed: %v", got)
		}
	})
}

// One entry that cannot be saved must not keep a leaver in the same batch from losing their rights.
func TestIntegrationDirectorySyncSavesTheOtherEntries(t *testing.T) {
	eachStore(t, func(t *testing.T, f *removalFixture) {
		f.hangarWithMember(t)
		out := f.call(t, http.MethodPost, "/api/v1/iam/scim/sync", map[string]any{
			"groups": []map[string]any{{"name": "night shift"}, {"name": "tower"}},
			"users": []map[string]any{
				{"username": "new hire", "groups": []string{"hangar"}},
				{"username": "client:billing"},
				{"username": "noa", "groups": []string{"hangar", "tower"}},
				{"username": "mia", "status": "DISABLED"},
			}})
		if out["groupsUpserted"] != 1.0 || out["usersUpserted"] != 2.0 {
			t.Errorf("saved: %v", out)
		}
		var refused []string
		list, _ := out["refused"].([]any)
		for _, v := range list {
			m := v.(map[string]any)
			refused = append(refused, m["kind"].(string)+" "+m["name"].(string))
			if m["reason"] == "" {
				t.Errorf("no reason: %v", m)
			}
		}
		if !slices.Equal(refused, []string{"group night shift", "user new hire", "user client:billing"}) {
			t.Errorf("refused: %v", refused)
		}
		f.expect(t, true, inBothStores("user:noa", "engineer", "base:SHA")...)
		f.expect(t, false, inBothStores("user:mia", "engineer", "base:SHA")...)

		logs, err := f.svc.Store.ListAuditLogs(t.Context(), "default", 200, "", "scim.sync")
		if err != nil || len(logs) == 0 {
			t.Fatalf("audit log: %v, %v", logs, err)
		}
		entry, err := json.Marshal(logs[0].Detail["refused"])
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"night shift", "new hire", "client:billing"} {
			if !strings.Contains(string(entry), fmt.Sprintf(`"name":%q`, name)) {
				t.Errorf("the audit log does not mention %q: %s", name, entry)
			}
		}
	})
}

func TestIntegrationAccountsWithNamesFromBeforeCanBeRenamed(t *testing.T) {
	eachStore(t, func(t *testing.T, f *removalFixture) {
		f.hangarWithMember(t)
		f.call(t, http.MethodPost, usersPath, map[string]any{"id": "usr-odd", "username": "odd", "groupIds": []string{"grp-hangar"}})
		f.assignRole(t, "user", "usr-odd")
		f.setFormerName(t, "user", "usr-odd", "night shift")
		old := f.tokenOf(t, "night shift")

		// It can still be changed otherwise.
		f.call(t, http.MethodPut, usersPath+"/usr-odd", map[string]any{"email": "night@example.com"})
		if status, _, out := f.request(t, http.MethodPut, usersPath+"/usr-odd", map[string]any{"username": "night:shift"}); status != http.StatusBadRequest || out["errorCode"] != "NAME_NOT_ALLOWED" {
			t.Errorf("renamed to another bad name: %d %v", status, out)
		}
		if status, _, out := f.request(t, http.MethodPut, usersPath+"/usr-odd", map[string]any{"username": "mia"}); status != http.StatusConflict || out["errorCode"] != "USERNAME_TAKEN" {
			t.Errorf("renamed to the name of another account: %d %v", status, out)
		}

		if out := f.call(t, http.MethodPut, usersPath+"/usr-odd", map[string]any{"username": "night-shift"}); out["username"] != "night-shift" {
			t.Errorf("renamed account: %v", out)
		}
		f.expect(t, true, inBothStores("user:night-shift", "engineer", "base:SHA")...)
		f.expect(t, true, inSharedStore("user:night-shift", "assignee", "role:releaser")...)
		if got := f.outstanding(t); len(got) != 0 {
			t.Errorf("OpenFGA lacks %v", got)
		}
		if _, _, err := f.svc.VerifyToken(t.Context(), old); err == nil {
			t.Error("the session from before is still valid under the former name")
		}

		// Accounts whose name can be stored keep it, as before.
		if out := f.call(t, http.MethodPut, usersPath+"/usr-mia", map[string]any{"username": "maria", "clearance": "INTERNAL"}); out["username"] != "mia" {
			t.Errorf("account: %v", out)
		}
	})
}

func TestIntegrationRightsThatOpenFGALacksAreReported(t *testing.T) {
	eachStore(t, func(t *testing.T, f *removalFixture) {
		f.hangarWithMember(t)
		if got := f.outstanding(t); len(got) != 0 {
			t.Fatalf("OpenFGA lacks %v", got)
		}

		// A name from before.
		f.call(t, http.MethodPost, groupsPath, map[string]any{"id": "grp-odd", "name": "odd"})
		f.setFormerName(t, "group", "grp-odd", "night shift")
		header, _ := f.changeRefused(t, http.MethodPut, usersPath+"/usr-mia", map[string]any{"groupIds": []string{"grp-hangar", "grp-odd"}})
		if !header {
			t.Error("the response to the change does not say that OpenFGA refused a right")
		}
		want := []string{"REFUSED user:mia member group:night shift"}
		if got := f.outstanding(t); !slices.Equal(got, want) {
			t.Errorf("OpenFGA lacks %v, want %v", got, want)
		}
		if n := f.audited(t, "FAILED"); n == 0 {
			t.Error("the audit log does not mention the refused right")
		}
		if header, _ := f.changeRefused(t, http.MethodPost, usersPath, map[string]any{"id": "usr-noa", "username": "noa", "groupIds": []string{"grp-hangar"}}); header {
			t.Error("a change that has nothing to do with the refused right is reported as refused")
		}
		f.expect(t, true, inBothStores("user:noa", "engineer", "base:SHA")...)

		// A relation that the authorization model does not have.
		if header, _ := f.changeRefused(t, http.MethodPost, grantsPath, map[string]any{"id": "grt-refused", "subjectType": "user", "subjectId": "usr-mia", "relation": "superuser", "objectType": "ontology", "objectId": "mro"}); !header {
			t.Error("the response to the grant does not say that OpenFGA refused it")
		}
		want = append(want, "REFUSED user:mia superuser ontology:mro")
		if got := f.outstanding(t); !slices.Equal(got, want) {
			t.Errorf("OpenFGA lacks %v, want %v", got, want)
		}

		// An outage: one right is missing, and one is still there.
		f.call(t, http.MethodDelete, grantsPath+"/grt-refused", nil)
		f.call(t, http.MethodDelete, groupsPath+"/grp-odd", nil)
		f.fail.set(f.fga.StoreID)
		f.call(t, http.MethodPut, usersPath+"/usr-mia", map[string]any{"groupIds": []string{}})
		f.call(t, http.MethodPost, usersPath, map[string]any{"id": "usr-pat", "username": "pat"})
		want = []string{"REMOVAL_WAITING user:mia member group:hangar", "WAITING user:pat member organization:default"}
		if got := f.outstanding(t); !slices.Equal(got, want) {
			t.Errorf("OpenFGA lacks %v, want %v", got, want)
		}
		f.fail.set()
		f.call(t, http.MethodPost, "/api/v1/iam/fga/sync", nil)
		if got := f.outstanding(t); len(got) != 0 {
			t.Errorf("OpenFGA lacks %v after the outage", got)
		}
	})
}

// changeRefused sends a change and returns whether the response says that OpenFGA refused a right.
func (f *removalFixture) changeRefused(t *testing.T, method, path string, body any) (refused bool, out map[string]any) {
	t.Helper()
	status, _, out := f.request(t, method, path, body)
	if status >= 300 {
		t.Fatalf("%s %s: %d %v", method, path, status, out)
	}
	return f.header.Get("X-Onto-Authz-Refused") == "true", out
}
