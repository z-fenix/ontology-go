//go:build integration

package iam_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/obs"
)

// ownStoreOntology has an OpenFGA store of its own, as in ONTO_FGA_STORES. IAM copies the members of groups to it.
const ownStoreOntology = "second"

// removalFixture is IAM with a real OpenFGA: the shared store, and one that belongs to ownStoreOntology.
type removalFixture struct {
	fga              *authz.OpenFGA
	svc              *iam.Service
	url, admin, scim string
	justification    string
	// fail makes OpenFGA unreachable for writes to the stores in it.
	fail    *failingStores
	started time.Time
	header  http.Header // of the last response
}

// failingStores refuses to write to some OpenFGA stores, as if they could not be reached.
type failingStores struct {
	mu     sync.Mutex
	stores map[string]bool
}

func (f *failingStores) set(stores ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stores = map[string]bool{}
	for _, s := range stores {
		f.stores[s] = true
	}
}

func (f *failingStores) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for s := range f.stores {
		if strings.HasSuffix(r.URL.Path, "/stores/"+s+"/write") {
			return nil, errors.New("connection refused")
		}
	}
	return http.DefaultTransport.RoundTrip(r)
}

// eachStore runs a test with the tables of IAM in PostgreSQL and in memory.
func eachStore(t *testing.T, test func(*testing.T, *removalFixture)) {
	t.Run("memory", func(t *testing.T) { test(t, newRemovalFixture(t, iam.NewMemStore())) })
	t.Run("PostgreSQL", func(t *testing.T) { test(t, newRemovalFixture(t, newPGStore(t))) })
}

// newPGStore returns the tables of the test database. What the test adds to them is deleted when it ends.
func newPGStore(t *testing.T) iam.Store {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := obs.NewPool(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	tables := []struct{ name, id string }{
		{"iam.permission_grant", "id"}, {"iam.role_assignment", "role_id || subject_type || subject_id"}, {"iam.principal_marking", "marking_id || subject_type || subject_id"},
		{"iam.scim_token", "id"}, {"iam.security_governance_policy", "org_id"}, {"iam.application", "client_id"}, {"iam.role", "id"},
		{"iam.user", "id"}, {"iam.group", "id"}, {"iam.marking", "id"}, {"iam.organization", "id"},
	}
	before := make([][]string, len(tables))
	for i, table := range tables {
		rows, err := pool.Query(t.Context(), fmt.Sprintf("SELECT %s FROM %s", table.id, table.name))
		if err != nil {
			t.Fatal(err)
		}
		if before[i], err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		defer pool.Close()
		for i, table := range tables {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf("DELETE FROM %s WHERE NOT (%s) = ANY($1)", table.name, table.id), append([]string{}, before[i]...)); err != nil {
				t.Errorf("clean up %s: %v", table.name, err)
			}
		}
	})
	return iam.NewPGStore(pool)
}

func newRemovalFixture(t *testing.T, tables iam.Store) *removalFixture {
	t.Helper()
	url := os.Getenv("ONTO_TEST_FGA_URL")
	if url == "" {
		t.Skip("ONTO_TEST_FGA_URL not set")
	}
	model, err := os.ReadFile("../../deploy/openfga/model.json")
	if err != nil {
		t.Fatal(err)
	}
	newStore := func(name string) (storeID, modelID string) {
		admin := &authz.Admin{APIURL: url}
		store, _, err := admin.EnsureStore(t.Context(), name+"-"+iam.RandomToken(6))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			req, _ := http.NewRequest(http.MethodDelete, url+"/stores/"+store.ID, nil)
			if resp, err := http.DefaultClient.Do(req); err == nil {
				resp.Body.Close()
			}
		})
		if modelID, _, err = admin.EnsureModel(t.Context(), store.ID, model); err != nil {
			t.Fatal(err)
		}
		return store.ID, modelID
	}
	shared, sharedModel := newStore("removed-rights-shared")
	own, ownModel := newStore("removed-rights-own")
	f := &removalFixture{fga: authz.NewOpenFGA(url, shared, sharedModel), fail: &failingStores{}, started: time.Now().Add(-time.Second)}
	f.fga.HTTP = &http.Client{Transport: f.fail}
	f.fga.StoreOverrides = map[string]string{ownStoreOntology: own}
	f.fga.ModelOverrides = map[string]string{ownStoreOntology: ownModel}

	box, err := iam.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if f.svc, err = iam.NewService(t.Context(), tables, box, &iam.FGABridge{Client: f.fga}, "http://127.0.0.1:8087", nil); err != nil {
		t.Fatal(err)
	}
	f.svc.DemoEnabled = true
	if err := f.svc.SeedDefaults(t.Context(), "Ontology@2026"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(iam.NewHandler(f.svc).Routes())
	t.Cleanup(srv.Close)
	f.url, f.svc.Issuer = srv.URL, srv.URL

	f.admin = f.tokenOf(t, "sys_admin")
	if _, f.scim, err = f.svc.CreateSCIMToken(t.Context(), "default", "directory", "", "sys_admin", 1, "", ""); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *removalFixture) tokenOf(t *testing.T, username string) string {
	t.Helper()
	u, err := f.svc.Store.GetUserByUsername(t.Context(), username)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.ResolveIdentity(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := f.svc.IssueTokens(t.Context(), res, iam.IssueOptions{ClientID: "ontology-console", Scopes: []string{"openid", "iam:admin"}})
	if err != nil {
		t.Fatal(err)
	}
	return tok.AccessToken
}

// call sends a request that must succeed, as the administrator, or as the external directory if the path is one of SCIM.
func (f *removalFixture) call(t *testing.T, method, path string, body any) map[string]any {
	t.Helper()
	status, _, out := f.request(t, method, path, body)
	if status >= 300 {
		t.Fatalf("%s %s: %d %v", method, path, status, out)
	}
	return out
}

func (f *removalFixture) request(t *testing.T, method, path string, body any) (status int, pending bool, out map[string]any) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, f.url+path, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	token := f.admin
	if strings.HasPrefix(path, "/scim/") {
		token = f.scim
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if f.justification != "" {
		req.Header.Set(iam.HeaderJustification, f.justification)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	f.header = resp.Header
	raw, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, resp.Header.Get(iam.HeaderAuthzPending) == "true", out
}

// right is what somebody may do with an object. It is looked up in the store of ownStoreOntology if own is set.
type right struct {
	authz.Tuple
	own bool
}

func (r right) String() string {
	store := "shared store"
	if r.own {
		store = "own store"
	}
	return fmt.Sprintf("%s %s %s (%s)", r.User, r.Relation, r.Object, store)
}

func (f *removalFixture) has(t *testing.T, r right) bool {
	t.Helper()
	ctx := t.Context()
	if r.own {
		ctx = omsclient.WithOntology(ctx, ownStoreOntology)
	}
	ok, err := f.fga.Check(ctx, r.User, r.Relation, r.Object)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// expect checks whether somebody has all of the rights, or none.
func (f *removalFixture) expect(t *testing.T, want bool, rights ...right) {
	t.Helper()
	for _, r := range rights {
		if got := f.has(t, r); got != want {
			t.Errorf("%s: %v, want %v", r, got, want)
		}
	}
}

// byHand writes tuples past IAM, to both stores.
func (f *removalFixture) byHand(t *testing.T, tuples ...authz.Tuple) {
	t.Helper()
	for _, ctx := range []context.Context{t.Context(), omsclient.WithOntology(t.Context(), ownStoreOntology)} {
		if err := f.fga.WriteTuples(ctx, tuples, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func inBothStores(user, relation, object string) []right {
	t := authz.Tuple{User: user, Relation: relation, Object: object}
	return []right{{t, false}, {t, true}}
}

func inSharedStore(user, relation, object string) []right {
	return []right{{authz.Tuple{User: user, Relation: relation, Object: object}, false}}
}

const (
	usersPath  = "/api/v1/iam/users"
	groupsPath = "/api/v1/iam/groups"
	rolesPath  = "/api/v1/iam/roles"
	grantsPath = "/api/v1/iam/grants"
)

// hangarWithMember creates the group hangar with the member mia. An administrator gave the group rights on a base by
// hand, and mia rights on another one.
func (f *removalFixture) hangarWithMember(t *testing.T) {
	t.Helper()
	f.call(t, http.MethodPost, groupsPath, map[string]any{"id": "grp-hangar", "name": "hangar"})
	f.call(t, http.MethodPost, usersPath, map[string]any{"id": "usr-mia", "username": "mia", "groupIds": []string{"grp-hangar"}})
	f.byHand(t, handWritten...)
}

var handWritten = []authz.Tuple{
	{User: "group:hangar#member", Relation: "engineer", Object: "base:SHA"},
	{User: "user:mia", Relation: "engineer", Object: "base:PEK"},
	{User: "user:guest", Relation: "member", Object: "group:hangar"}, // looks like one of IAM's
}

func (f *removalFixture) assignRole(t *testing.T, subjectType, subjectID string) {
	t.Helper()
	f.call(t, http.MethodPost, rolesPath, map[string]any{"id": "role-releaser", "name": "releaser"})
	f.call(t, http.MethodPost, rolesPath+"/role-releaser/assignments", map[string]any{"subjectType": subjectType, "subjectId": subjectID})
}

func (f *removalFixture) grant(t *testing.T, subjectType, subjectID, relation, objectType, objectID string) {
	t.Helper()
	f.call(t, http.MethodPost, grantsPath, map[string]any{"subjectType": subjectType, "subjectId": subjectID,
		"relation": relation, "objectType": objectType, "objectId": objectID})
}

func patch(ops ...map[string]any) map[string]any {
	return map[string]any{"schemas": []string{"urn:ietf:params:scim:api:messages:2.0:PatchOp"}, "Operations": ops}
}

// Whoever loses a membership, role or grant loses the rights that came from it with the same request.
func TestIntegrationRemovalsTakeRightsAway(t *testing.T) {
	hangar := inBothStores("user:mia", "engineer", "base:SHA")
	onboard := func(t *testing.T, f *removalFixture) {
		f.call(t, http.MethodPost, "/api/v1/iam/organizations/onboard", map[string]any{"id": "skyline", "name": "skyline", "adminUsername": "skyline.admin",
			"adminPassword": "Skyline@2026-pass", "allowedOntologies": []string{"leasing"}})
	}
	ofOnboarded := append(inBothStores("user:skyline.admin", "member", "group:org~skyline~skyline_admins"), append(append(append(
		inSharedStore("user:skyline.admin", "admin", "organization:skyline"),
		inSharedStore("user:skyline.admin", "assignee", "role:org~skyline~org_admin")...),
		inSharedStore("user:skyline.admin", "owner", "ontology:leasing")...),
		inSharedStore("role:org~skyline~org_admin#assignee", "admin", "organization:skyline")...)...)
	cases := []struct {
		name string
		// before gives the rights in lost, remove takes them away.
		before, remove func(*testing.T, *removalFixture)
		lost           []right
	}{
		{name: "groups of a user changed", lost: hangar,
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPut, usersPath+"/usr-mia", map[string]any{"groupIds": []string{}})
			}},
		{name: "group deleted", lost: hangar,
			remove: func(t *testing.T, f *removalFixture) { f.call(t, http.MethodDelete, groupsPath+"/grp-hangar", nil) }},
		{name: "group renamed", lost: hangar,
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPut, groupsPath+"/grp-hangar", map[string]any{"name": "workshop"})
			}},
		{name: "group moved to another parent", lost: inBothStores("user:mia", "engineer", "base:CAN"),
			before: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPost, groupsPath, map[string]any{"id": "grp-south", "name": "south"})
				f.call(t, http.MethodPost, groupsPath, map[string]any{"id": "grp-north", "name": "north"})
				f.call(t, http.MethodPut, groupsPath+"/grp-hangar", map[string]any{"name": "hangar", "parentId": "grp-south"})
				f.byHand(t, authz.Tuple{User: "group:south#member", Relation: "engineer", Object: "base:CAN"})
			},
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPut, groupsPath+"/grp-hangar", map[string]any{"name": "hangar", "parentId": "grp-north"})
			}},
		{name: "directory removes a member", lost: hangar,
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPatch, "/scim/v2/Groups/grp-hangar", patch(map[string]any{"op": "remove", "path": `members[value eq "usr-mia"]`}))
			}},
		{name: "directory replaces the members", lost: hangar,
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPut, "/scim/v2/Groups/grp-hangar", map[string]any{"displayName": "hangar", "members": []any{}})
			}},
		{name: "directory renames a group", lost: hangar,
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPatch, "/scim/v2/Groups/grp-hangar", patch(map[string]any{"op": "replace", "path": "displayName", "value": "workshop"}))
			}},
		{name: "directory deletes a group", lost: hangar,
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodDelete, "/scim/v2/Groups/grp-hangar", nil)
			}},
		{name: "directory renames a user", lost: hangar,
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPatch, "/scim/v2/Users/usr-mia", patch(map[string]any{"op": "replace", "path": "userName", "value": "mia.new"}))
			}},
		{name: "directory deletes a user", lost: hangar,
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodDelete, "/scim/v2/Users/usr-mia", nil)
			}},
		{name: "batch sync lists other groups", lost: hangar,
			before: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPost, groupsPath, map[string]any{"id": "grp-office", "name": "office"})
			},
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPost, "/api/v1/iam/scim/sync", map[string]any{"users": []any{map[string]any{"username": "mia", "groups": []string{"office"}}}})
			}},
		{name: "user deleted",
			lost: append(inSharedStore("user:mia", "assignee", "role:releaser"), append(hangar, inSharedStore("user:mia", "editor", "ontology:mro")...)...),
			before: func(t *testing.T, f *removalFixture) {
				f.assignRole(t, "user", "usr-mia")
				f.grant(t, "user", "usr-mia", "editor", "ontology", "mro")
			},
			remove: func(t *testing.T, f *removalFixture) { f.call(t, http.MethodDelete, usersPath+"/usr-mia", nil) }},
		{name: "user erased",
			lost: append(inSharedStore("user:mia", "assignee", "role:releaser"), append(hangar, inSharedStore("user:mia", "editor", "ontology:mro")...)...),
			before: func(t *testing.T, f *removalFixture) {
				f.assignRole(t, "user", "usr-mia")
				f.grant(t, "user", "usr-mia", "editor", "ontology", "mro")
			},
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPost, "/api/v1/iam/compliance/erasure/users/usr-mia", map[string]any{"justification": "requested by the data subject"})
			}},
		{name: "role unassigned", lost: inSharedStore("user:mia", "can_publish", "ontology:mro"),
			before: func(t *testing.T, f *removalFixture) {
				f.assignRole(t, "group", "grp-hangar")
				f.grant(t, "role", "role-releaser", "can_publish", "ontology", "mro")
			},
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodDelete, rolesPath+"/role-releaser/assignments", map[string]any{"subjectType": "group", "subjectId": "grp-hangar"})
			}},
		{name: "role unassigned after approval", lost: inSharedStore("user:mia", "can_publish", "ontology:mro"),
			before: func(t *testing.T, f *removalFixture) {
				f.assignRole(t, "user", "usr-mia")
				f.grant(t, "role", "role-releaser", "can_publish", "ontology", "mro")
				f.call(t, http.MethodPut, "/api/v1/iam/security/governance/policy", map[string]any{"requireDualApprovalForSecurity": true})
			},
			remove: func(t *testing.T, f *removalFixture) {
				f.justification = "no longer releases aircraft"
				res := f.call(t, http.MethodDelete, rolesPath+"/role-releaser/assignments", map[string]any{"subjectType": "user", "subjectId": "usr-mia"})
				requester := f.admin
				f.admin = f.tokenOf(t, "alice")
				f.call(t, http.MethodPost, fmt.Sprintf("/api/v1/iam/security/change-requests/%v/decide", res["changeRequestId"]), map[string]any{"approve": true, "note": "agreed"})
				f.admin = requester
			}},
		{name: "role deleted", lost: inSharedStore("user:mia", "can_publish", "ontology:mro"),
			before: func(t *testing.T, f *removalFixture) {
				f.assignRole(t, "user", "usr-mia")
				f.grant(t, "role", "role-releaser", "can_publish", "ontology", "mro")
			},
			remove: func(t *testing.T, f *removalFixture) { f.call(t, http.MethodDelete, rolesPath+"/role-releaser", nil) }},
		{name: "role renamed", lost: inSharedStore("user:mia", "assignee", "role:releaser"),
			before: func(t *testing.T, f *removalFixture) { f.assignRole(t, "user", "usr-mia") },
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPut, rolesPath+"/role-releaser", map[string]any{"name": "publisher"})
			}},
		{name: "grant deleted", lost: inSharedStore("user:mia", "editor", "ontology:mro"),
			before: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPost, grantsPath, map[string]any{"id": "grt-mia", "subjectType": "user", "subjectId": "usr-mia",
					"relation": "editor", "objectType": "ontology", "objectId": "mro"})
			},
			remove: func(t *testing.T, f *removalFixture) { f.call(t, http.MethodDelete, grantsPath+"/grt-mia", nil) }},
		{name: "ontology withdrawn from an organization", lost: inSharedStore("user:mia", "owner", "ontology:logistics"),
			before: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPut, "/api/v1/iam/organizations/default", map[string]any{"name": "default", "allowedOntologies": []string{"logistics"}})
				f.grant(t, "user", "usr-mia", "admin", "organization", "default")
			},
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPut, "/api/v1/iam/organizations/default", map[string]any{"name": "default", "allowedOntologies": []string{}})
			}},
		{name: "application deleted", lost: inSharedStore("user:mia", "access", "application:tool-crib"),
			before: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPost, "/api/v1/iam/applications", map[string]any{"clientId": "tool-crib", "name": "tool-crib"})
				f.grant(t, "user", "usr-mia", "admin", "organization", "default")
			},
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodDelete, "/api/v1/iam/applications/tool-crib", nil)
			}},
		{name: "organization deleted", lost: ofOnboarded, before: onboard,
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodDelete, "/api/v1/iam/organizations/skyline", nil)
			}},
		{name: "organization offboarded", lost: ofOnboarded, before: onboard,
			remove: func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPost, "/api/v1/iam/organizations/skyline/offboard", map[string]any{"confirmOrgId": "skyline", "justification": "contract ended"})
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eachStore(t, func(t *testing.T, f *removalFixture) {
				f.hangarWithMember(t)
				if c.before != nil {
					c.before(t, f)
				}
				f.expect(t, true, c.lost...)
				if t.Failed() {
					t.Fatal("this shows nothing about the removal")
				}
				c.remove(t, f)
				f.expect(t, false, c.lost...)
				for _, tuple := range handWritten { // an administrator wrote these
					f.expect(t, true, inBothStores(tuple.User, tuple.Relation, tuple.Object)...)
				}
			})
		})
	}
}

// Names and IDs can be used again. Whoever gets one starts without the rights of its former owner.
func TestIntegrationReusedNamesHaveNoRights(t *testing.T) {
	for _, sameID := range []bool{false, true} {
		t.Run(fmt.Sprintf("same ID=%v", sameID), func(t *testing.T) {
			eachStore(t, func(t *testing.T, f *removalFixture) {
				f.hangarWithMember(t)
				f.assignRole(t, "user", "usr-mia")
				f.call(t, http.MethodPost, rolesPath+"/role-releaser/assignments", map[string]any{"subjectType": "group", "subjectId": "grp-hangar"})
				f.grant(t, "group", "grp-hangar", "editor", "ontology", "mro")
				f.grant(t, "user", "usr-mia", "owner", "ontology", "mro")
				f.grant(t, "role", "role-releaser", "can_publish", "ontology", "mro")

				f.call(t, http.MethodDelete, groupsPath+"/grp-hangar", nil)
				f.call(t, http.MethodDelete, usersPath+"/usr-mia", nil)
				f.call(t, http.MethodDelete, rolesPath+"/role-releaser", nil)
				group, role, user := "grp-other", "role-other", "usr-other"
				if sameID {
					group, role, user = "grp-hangar", "role-releaser", "usr-mia"
				}
				f.call(t, http.MethodPost, groupsPath, map[string]any{"id": group, "name": "hangar"})
				f.call(t, http.MethodPost, rolesPath, map[string]any{"id": role, "name": "releaser"})
				f.call(t, http.MethodPost, usersPath, map[string]any{"id": user, "username": "mia", "groupIds": []string{}})

				f.expect(t, false, inBothStores("user:mia", "member", "group:hangar")...)
				for _, r := range [][]right{
					inSharedStore("user:mia", "assignee", "role:releaser"),
					inSharedStore("user:mia", "owner", "ontology:mro"),
					inSharedStore("group:hangar#member", "assignee", "role:releaser"),
					inSharedStore("group:hangar#member", "editor", "ontology:mro"),
					inSharedStore("role:releaser#assignee", "can_publish", "ontology:mro"),
				} {
					f.expect(t, false, r...)
				}
			})
		})
	}
}

// A disabled account has no rights, and gets the same ones back when it is enabled.
func TestIntegrationDisabledAccountsHaveNoRights(t *testing.T) {
	ofMia := append(inBothStores("user:mia", "engineer", "base:SHA"), append(append(append(
		inSharedStore("user:mia", "can_publish", "ontology:mro"),
		inSharedStore("user:mia", "editor", "ontology:mro")...),
		inSharedStore("user:mia", "assignee", "role:releaser")...),
		inSharedStore("user:mia", "member", "organization:default")...)...)
	scimActive := func(active bool) map[string]any {
		return patch(map[string]any{"op": "replace", "path": "active", "value": active})
	}
	eachStore(t, func(t *testing.T, f *removalFixture) {
		f.hangarWithMember(t)
		f.assignRole(t, "user", "usr-mia")
		f.grant(t, "role", "role-releaser", "can_publish", "ontology", "mro")
		f.grant(t, "user", "usr-mia", "editor", "ontology", "mro")
		f.expect(t, true, ofMia...)
		for _, step := range []struct {
			name         string
			method, path string
			body         any
			enabled      bool
		}{
			{"administrator disables", http.MethodPut, usersPath + "/usr-mia", map[string]any{"status": "DISABLED"}, false},
			{"administrator enables", http.MethodPut, usersPath + "/usr-mia", map[string]any{"status": "ACTIVE"}, true},
			{"directory disables", http.MethodPatch, "/scim/v2/Users/usr-mia", scimActive(false), false},
			{"directory enables", http.MethodPatch, "/scim/v2/Users/usr-mia", scimActive(true), true},
			{"directory deletes", http.MethodDelete, "/scim/v2/Users/usr-mia", nil, false},
			{"administrator unlocks", http.MethodPost, usersPath + "/usr-mia/unlock", nil, true},
			{"locked for a while", http.MethodPut, usersPath + "/usr-mia", map[string]any{"status": "LOCKED"}, true},
		} {
			t.Log(step.name)
			f.call(t, step.method, step.path, step.body)
			f.expect(t, step.enabled, ofMia...)
		}
		// By hand, for the user itself: not one of IAM's, so it stays all the time.
		f.expect(t, true, inBothStores("user:mia", "engineer", "base:PEK")...)
	})
}

// While OpenFGA cannot be reached, changes are saved and reported as pending. OpenFGA gets them when it is back, without
// anybody doing something.
func TestIntegrationRemovalsReachOpenFGAAfterAnOutage(t *testing.T) {
	for _, own := range []bool{false, true} {
		name := "shared store"
		if own {
			name = "own store"
		}
		t.Run(name, func(t *testing.T) {
			eachStore(t, func(t *testing.T, f *removalFixture) {
				f.hangarWithMember(t)
				lost := right{authz.Tuple{User: "user:mia", Relation: "engineer", Object: "base:SHA"}, own}
				unaffected := right{lost.Tuple, !own}
				store := f.fga.StoreID
				if own {
					store = f.fga.StoreOverrides[ownStoreOntology]
				}
				ctx, stop := context.WithCancel(t.Context())
				ended := make(chan struct{})
				go func() { defer close(ended); f.svc.KeepOpenFGAUpdated(ctx, 20*time.Millisecond, time.Hour) }()
				defer func() { stop(); <-ended }()

				f.fail.set(store)
				status, pending, out := f.request(t, http.MethodPut, usersPath+"/usr-mia", map[string]any{"groupIds": []string{}})
				if status != http.StatusOK || !pending {
					t.Fatalf("status %d, pending %v: %v", status, pending, out)
				}
				if groups, err := f.svc.Store.GetUserGroups(t.Context(), "usr-mia"); err != nil || len(groups) != 0 {
					t.Errorf("the change is not saved: %v, %v", groups, err)
				}
				f.expect(t, true, lost)
				f.expect(t, false, unaffected)
				if n := f.audited(t, "FAILED"); n == 0 {
					t.Error("the audit log does not say that OpenFGA lacks the change")
				}

				f.fail.set()
				for deadline := time.Now().Add(10 * time.Second); f.has(t, lost) && time.Now().Before(deadline); {
					time.Sleep(20 * time.Millisecond)
				}
				f.expect(t, false, lost)
				if status, pending, out := f.request(t, http.MethodPut, usersPath+"/usr-mia", map[string]any{"displayName": "Mia"}); status != http.StatusOK || pending {
					t.Errorf("after the outage: status %d, pending %v: %v", status, pending, out)
				}
			})
		})
	}
}

// audited counts the entries about syncs of the fixture's store in the audit log.
func (f *removalFixture) audited(t *testing.T, outcome string) (n int) {
	t.Helper()
	logs, err := f.svc.Store.ListAuditLogs(t.Context(), "default", 200, "", "fga.sync")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range logs {
		if l.Outcome == outcome && l.CreatedAt.After(f.started) {
			n++
		}
	}
	return n
}

// A grant that the authorization model has no relation for keeps nobody else from getting or losing rights.
func TestIntegrationGrantsThatOpenFGARefuses(t *testing.T) {
	eachStore(t, func(t *testing.T, f *removalFixture) {
		f.hangarWithMember(t)
		status, pending, out := f.request(t, http.MethodPost, grantsPath, map[string]any{"id": "grt-refused", "subjectType": "user", "subjectId": "usr-mia",
			"relation": "superuser", "objectType": "ontology", "objectId": "mro"})
		if status != http.StatusCreated || pending {
			t.Errorf("status %d, pending %v: %v", status, pending, out)
		}
		f.call(t, http.MethodPut, usersPath+"/usr-mia", map[string]any{"groupIds": []string{}})
		f.expect(t, false, inBothStores("user:mia", "engineer", "base:SHA")...)
		if status, _, out := f.request(t, http.MethodPost, "/api/v1/iam/fga/sync", nil); status != http.StatusBadGateway {
			t.Errorf("a full sync does not report the refused grant: %d %v", status, out)
		}
		f.call(t, http.MethodDelete, grantsPath+"/grt-refused", nil)
		f.call(t, http.MethodPost, "/api/v1/iam/fga/sync", nil)
	})
}

// Versions up to 1.2.0 accepted names that OpenFGA does not. An account, group or role with such a name has no rights, but the
// others get and lose theirs as usual.
func TestIntegrationNamesThatOpenFGARefuses(t *testing.T) {
	for name, create := range map[string]func(*testing.T, *removalFixture){
		"account": func(t *testing.T, f *removalFixture) {
			f.call(t, http.MethodPost, usersPath, map[string]any{"id": "usr-odd", "username": "odd", "groupIds": []string{"grp-hangar"}})
			f.setFormerName(t, "user", "usr-odd", "night:shift")
		},
		"account with a space": func(t *testing.T, f *removalFixture) {
			f.call(t, http.MethodPost, usersPath, map[string]any{"id": "usr-odd", "username": "odd", "groupIds": []string{"grp-hangar"}})
			f.setFormerName(t, "user", "usr-odd", "night shift")
		},
		"group": func(t *testing.T, f *removalFixture) {
			f.call(t, http.MethodPost, groupsPath, map[string]any{"id": "grp-odd", "name": "odd"})
			f.call(t, http.MethodPost, usersPath, map[string]any{"id": "usr-odd", "username": "odd", "groupIds": []string{"grp-odd"}})
			f.setFormerName(t, "group", "grp-odd", "night shift")
		},
		"role": func(t *testing.T, f *removalFixture) {
			f.call(t, http.MethodPost, rolesPath, map[string]any{"id": "role-odd", "name": "odd"})
			f.call(t, http.MethodPost, rolesPath+"/role-odd/assignments", map[string]any{"subjectType": "user", "subjectId": "usr-mia"})
			f.setFormerName(t, "role", "role-odd", "night#shift")
		},
		"group with a very long name": func(t *testing.T, f *removalFixture) {
			f.call(t, http.MethodPost, groupsPath, map[string]any{"id": "grp-odd", "name": "odd"})
			f.call(t, http.MethodPost, usersPath, map[string]any{"id": "usr-odd", "username": "odd", "groupIds": []string{"grp-odd"}})
			f.setFormerName(t, "group", "grp-odd", strings.Repeat("x", 600))
		},
	} {
		t.Run(name, func(t *testing.T) {
			eachStore(t, func(t *testing.T, f *removalFixture) {
				f.hangarWithMember(t)
				create(t, f)
				status, pending, out := f.request(t, http.MethodPost, usersPath, map[string]any{"id": "usr-noa", "username": "noa", "groupIds": []string{"grp-hangar"}})
				if status != http.StatusOK || pending {
					t.Errorf("status %d, pending %v: %v", status, pending, out)
				}
				f.expect(t, true, inBothStores("user:noa", "engineer", "base:SHA")...)
				f.call(t, http.MethodPut, usersPath+"/usr-mia", map[string]any{"groupIds": []string{}})
				f.expect(t, false, inBothStores("user:mia", "engineer", "base:SHA")...)
			})
		})
	}
}

// After an upgrade an administrator lists what IAM did not write, and deletes what is left over from former removals.
func TestIntegrationLeftoversAreListedAndDeletedByHand(t *testing.T) {
	eachStore(t, func(t *testing.T, f *removalFixture) {
		f.hangarWithMember(t)
		leftover := authz.Tuple{User: "user:former", Relation: "assignee", Object: "role:releaser"}
		f.byHand(t, leftover)
		listed := func() map[authz.Tuple]int {
			t.Helper()
			out := map[authz.Tuple]int{}
			for _, v := range f.call(t, http.MethodGet, "/api/v1/iam/fga/tuples/unrecorded", nil)["tuples"].([]any) {
				m := v.(map[string]any)
				if m["store"] != f.fga.StoreID && m["store"] != f.fga.StoreOverrides[ownStoreOntology] {
					t.Errorf("no store: %v", m)
				}
				out[authz.Tuple{User: m["user"].(string), Relation: m["relation"].(string), Object: m["object"].(string)}]++
			}
			return out
		}
		guest := authz.Tuple{User: "user:guest", Relation: "member", Object: "group:hangar"} // in both stores
		if got := listed(); !maps.Equal(got, map[authz.Tuple]int{leftover: 1, guest: 2}) {
			t.Errorf("listed: %v", got)
		}
		f.call(t, http.MethodDelete, "/api/v1/iam/fga/tuples", map[string]any{"tuples": []authz.Tuple{leftover, guest,
			{User: "user:mia", Relation: "member", Object: "group:hangar"}}})
		if got := listed(); len(got) != 0 {
			t.Errorf("listed after they were deleted: %v", got)
		}
		f.expect(t, false, inBothStores("user:guest", "engineer", "base:SHA")...)
		f.expect(t, true, inBothStores("user:mia", "engineer", "base:SHA")...) // still a member, so it came back

		req, err := http.NewRequest(http.MethodGet, f.url+"/api/v1/iam/fga/tuples/unrecorded", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+f.tokenOf(t, "bob"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("status for somebody who is no administrator: %d", resp.StatusCode)
		}
	})
}

// A directory sends its groups again and again. Rights that an administrator gave to such a group by hand stay, as long as
// its display name does.
func TestIntegrationDirectoryUpdatesKeepRightsWrittenByHand(t *testing.T) {
	const scimGroups = "/scim/v2/Groups"
	for _, display := range []string{"Night Shift", "维修组", "हिन्दी समूह", "★★★"} {
		t.Run(display, func(t *testing.T) {
			eachStore(t, func(t *testing.T, f *removalFixture) {
				f.call(t, http.MethodPost, usersPath, map[string]any{"id": "usr-mia", "username": "mia", "groupIds": []string{}})
				group := map[string]any{"displayName": display, "members": []map[string]any{{"value": "usr-mia"}}}
				id := f.call(t, http.MethodPost, scimGroups, group)["id"].(string)
				g, err := f.svc.Store.GetGroup(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				f.byHand(t, authz.Tuple{User: "group:" + g.Name + "#member", Relation: "engineer", Object: "base:SHA"})
				right := inBothStores("user:mia", "engineer", "base:SHA")
				f.expect(t, true, right...)

				f.call(t, http.MethodPut, scimGroups+"/"+id, group)
				f.expect(t, true, right...)
				f.call(t, http.MethodPatch, scimGroups+"/"+id, patch(map[string]any{"op": "replace", "path": "displayName", "value": display}))
				f.expect(t, true, right...)
			})
		})
	}
}

// An administrator can give a group of the directory another name in IAM. The directory does not change it back.
func TestIntegrationDirectoryKeepsNamesFromAdministrators(t *testing.T) {
	eachStore(t, func(t *testing.T, f *removalFixture) {
		f.call(t, http.MethodPost, usersPath, map[string]any{"id": "usr-mia", "username": "mia", "groupIds": []string{}})
		group := map[string]any{"displayName": "维修组", "externalId": "ext-1", "members": []map[string]any{{"value": "usr-mia"}}}
		id := f.call(t, http.MethodPost, "/scim/v2/Groups", group)["id"]

		for _, g := range f.call(t, http.MethodGet, groupsPath, nil)["groups"].([]any) {
			if g := g.(map[string]any); g["id"] == id {
				g["name"] = "maintenance"
				f.call(t, http.MethodPut, fmt.Sprintf("%s/%s", groupsPath, id), g)
			}
		}
		f.byHand(t, authz.Tuple{User: "group:maintenance#member", Relation: "engineer", Object: "base:SHA"})
		f.call(t, http.MethodPut, fmt.Sprintf("/scim/v2/Groups/%s", id), group)
		f.expect(t, true, inBothStores("user:mia", "engineer", "base:SHA")...)

		if status, _, out := f.request(t, http.MethodPost, "/scim/v2/Groups", map[string]any{"displayName": "维修组"}); status != http.StatusConflict {
			t.Errorf("create the same group again: %d %v, want 409", status, out)
		}
	})
}
