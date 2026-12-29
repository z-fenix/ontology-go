//go:build integration

package iam_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/query"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

// separateOntology has an OpenFGA store of its own, as in ONTO_FGA_STORES.
const separateOntology = "separate"

// organizationsFixture is IAM with a real OpenFGA and the organizations acme and globex next to the platform's own.
// Each has a member (acme_member, globex_member), an administrator (acme_admin, globex_admin) and an ontology of its
// own (acme_parts, globex_parts).
type organizationsFixture struct {
	fga   *authz.OpenFGA
	svc   *iam.Service
	url   string
	admin string // token of an administrator of the platform
}

func newOrganizationsFixture(t *testing.T) *organizationsFixture {
	t.Helper()
	return newOrganizationsFixtureWith(t, iam.NewMemStore())
}

func newOrganizationsFixtureWith(t *testing.T, tables iam.Store) *organizationsFixture {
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
	shared, sharedModel := newStore("organizations-shared")
	separate, separateModel := newStore("organizations-separate")
	f := &organizationsFixture{fga: authz.NewOpenFGA(url, shared, sharedModel)}
	f.fga.StoreOverrides = map[string]string{separateOntology: separate}
	f.fga.ModelOverrides = map[string]string{separateOntology: separateModel}

	box, err := iam.NewSecretBox([]byte("0123456789abcdef0123456789abcdef")) // as in newRemovalFixture: they may share a database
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
	for _, org := range []string{"acme", "globex"} {
		f.must(t, f.admin, "POST", "/organizations/onboard", map[string]any{"id": org, "name": org, "adminUsername": org + "_admin",
			"adminPassword": "Original-Pass1", "allowedOntologies": []string{org + "_parts"}})
		f.must(t, f.tokenOf(t, org+"_admin"), "POST", "/users", map[string]any{"id": "usr-" + org, "username": org + "_member", "password": "Original-Pass1"})
	}
	return f
}

func (f *organizationsFixture) tokenOf(t *testing.T, username string) string {
	t.Helper()
	u, err := f.svc.Store.GetUserByUsername(t.Context(), username)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.ResolveIdentity(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := f.svc.IssueTokens(t.Context(), res, iam.IssueOptions{ClientID: "ontology-console", Scopes: []string{"openid", "ontology:read", "ontology:write", "iam:admin"}})
	if err != nil {
		t.Fatal(err)
	}
	return tok.AccessToken
}

func (f *organizationsFixture) call(t *testing.T, token, method, path string, body any) (int, map[string]any) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, f.url+"/api/v1/iam"+path, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func (f *organizationsFixture) must(t *testing.T, token, method, path string, body any) map[string]any {
	t.Helper()
	status, out := f.call(t, token, method, path, body)
	if status >= 300 {
		t.Fatalf("%s %s: HTTP %d %v", method, path, status, out)
	}
	return out
}

// addGroup creates a group of org with the member accounts.
func (f *organizationsFixture) addGroup(t *testing.T, token, org, name string, members ...string) (id string) {
	t.Helper()
	id = "grp-" + org + "-" + name
	f.must(t, token, "POST", "/groups", map[string]any{"id": id, "orgId": org, "name": name})
	for _, m := range members {
		f.must(t, token, "PUT", "/users/"+m, map[string]any{"groupIds": []string{id}})
	}
	return id
}

func (f *organizationsFixture) holds(t *testing.T, ontology, user, relation, object string) bool {
	t.Helper()
	ctx := t.Context()
	if ontology != "" {
		ctx = omsclient.WithOntology(ctx, ontology)
	}
	ok, err := f.fga.Check(ctx, user, relation, object)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// Every onboarded organization has a role org_admin.
func TestIntegrationAdministratorsHaveNoRightsInOtherOrganizations(t *testing.T) {
	f := newOrganizationsFixture(t)
	for _, tc := range []struct{ user, relation, object string }{
		{"acme_admin", "admin", "organization:globex"},
		{"acme_admin", "owner", "ontology:globex_parts"},
		{"globex_admin", "owner", "ontology:acme_parts"},
		{"acme_admin", "admin", "organization:default"},
		{"acme_admin", "grant", "resource:iam_admin"},
	} {
		if f.holds(t, "", "user:"+tc.user, tc.relation, tc.object) {
			t.Errorf("%s has %s on %s", tc.user, tc.relation, tc.object)
		}
	}
	if !f.holds(t, "", "user:acme_admin", "admin", "organization:acme") || !f.holds(t, "", "user:acme_admin", "owner", "ontology:acme_parts") {
		t.Error("acme_admin lost the rights in its own organization")
	}
	onts, _ := f.must(t, f.tokenOf(t, "acme_admin"), "GET", "/my-permissions", nil)["ontologies"].(map[string]any)
	if len(onts) != 1 || onts["acme_parts"] == nil {
		t.Errorf("GET /my-permissions of acme_admin lists the ontologies %v, want acme_parts only", onts)
	}
}

func TestIntegrationEqualGroupNamesShareNoRights(t *testing.T) {
	f := newOrganizationsFixture(t)
	f.addGroup(t, f.tokenOf(t, "acme_admin"), "acme", "ops", "usr-acme")
	globex := f.addGroup(t, f.tokenOf(t, "globex_admin"), "globex", "ops", "usr-globex")

	f.must(t, f.tokenOf(t, "globex_admin"), "POST", "/grants", map[string]any{"subjectType": "group", "subjectId": globex, "objectType": "ontology", "objectId": "globex_parts", "relation": "viewer"})
	if !f.holds(t, "", "user:globex_member", "viewer", "ontology:globex_parts") {
		t.Error("the member of globex's group does not have the right granted to the group")
	}
	if f.holds(t, "", "user:acme_member", "viewer", "ontology:globex_parts") {
		t.Error("the member of acme's group has the right granted to globex's group")
	}

	// The store of an ontology only has the members of the groups; its grants are written there directly.
	if n := f.sharedMembers(t, separateOntology); n != 0 {
		t.Errorf("%d groups in the store of the ontology have members of both organizations", n)
	}
	if n := f.sharedMembers(t, ""); n != 0 {
		t.Errorf("%d groups in the shared store have members of both organizations", n)
	}
}

// sharedMembers counts the groups that both acme_member and globex_member belong to.
func (f *organizationsFixture) sharedMembers(t *testing.T, ontology string) int {
	t.Helper()
	groups := map[string]map[string]bool{}
	if err := f.fga.EachTuple(t.Context(), f.fga.StoreOf(ontology), func(tu authz.Tuple) {
		if tu.Relation == "member" && (tu.User == "user:acme_member" || tu.User == "user:globex_member") {
			if groups[tu.Object] == nil {
				groups[tu.Object] = map[string]bool{}
			}
			groups[tu.Object][tu.User] = true
		}
	}); err != nil {
		t.Fatal(err)
	}
	if len(groups) == 0 {
		t.Fatalf("no members of groups in the store of ontology %q", ontology)
	}
	n := 0
	for _, members := range groups {
		if len(members) == 2 {
			n++
		}
	}
	return n
}

// Administrators choose the names of their groups and roles, also names that the platform organization uses.
func TestIntegrationAdministratorCannotMakeAPlatformAdministratorOfAnotherOrganizationsMember(t *testing.T) {
	f := newOrganizationsFixture(t)
	f.must(t, f.admin, "POST", "/groups", map[string]any{"id": "grp-night-shift", "orgId": "default", "name": "night_shift"})
	f.must(t, f.admin, "PUT", "/users/usr-bob", map[string]any{"groupIds": []string{"grp-night-shift"}})
	if status, _ := f.call(t, f.tokenOf(t, "bob"), "GET", "/fga/tuples", nil); status != http.StatusForbidden {
		t.Fatalf("bob reads all tuples before anything happened: HTTP %d", status)
	}

	acme := f.tokenOf(t, "acme_admin")
	group := f.addGroup(t, acme, "acme", "night_shift")
	f.must(t, acme, "POST", "/roles", map[string]any{"id": "role-acme-lead", "name": "platform_admin"})
	f.must(t, acme, "POST", "/roles/role-acme-lead/assignments", map[string]any{"subjectType": "group", "subjectId": group})

	bob := f.tokenOf(t, "bob")
	for _, tc := range []struct{ method, path string }{{"GET", "/fga/tuples"}, {"GET", "/keys"}, {"GET", "/organizations/globex/quota"}} {
		if status, _ := f.call(t, bob, tc.method, tc.path, nil); status != http.StatusForbidden {
			t.Errorf("after acme's administrator assigned a role, bob of the default organization may %s %s: HTTP %d", tc.method, tc.path, status)
		}
	}
}

// objectsFixture is query-service with row level security, in front of the same aircraft in every organization.
func (f *organizationsFixture) objects(t *testing.T) (url string) {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	admin, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatal(d.Codes())
	}
	ddl, _ := objstore.GenerateDDL(ont)
	for _, s := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := admin.Exec(t.Context(), s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	pool := tenanttest.ServicePool(t, admin, "onto_organization_rights_test", "obj", "obj_history", "edits")
	store := objstore.New(pool)
	for _, org := range []string{"default", "acme", "globex"} {
		ctx := tenant.WithOrg(t.Context(), org)
		props := map[string]any{"model": org, "baseAirport": "SHA"}
		if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
			_, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Aircraft", PK: "B-1"}, Changes: props}})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := f.fga.WriteTuples(ctx, authz.DesiredTuples(ctx, ont, ont.ObjectTypes["Aircraft"], "B-1", props, false), nil); err != nil {
			t.Fatal(err)
		}
	}
	verifier, err := auth.NewOIDCVerifier(t.Context(), f.url, []string{"ontology-api"}, auth.Options{AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&query.Handler{
		Service:          &query.Service{Ontologies: staticOntology{ont}, Store: store, Authz: f.fga},
		AllowAnyOntology: true,
		Auth:             &auth.BearerAuthenticator{Verifier: verifier, Mapping: auth.Mapping{RequireOrgClaim: true}, EnforceScopes: true},
	}).Routes())
	t.Cleanup(srv.Close)
	return srv.URL
}

// readAircraft returns the status, and the organization that the aircraft belongs to.
func readAircraft(t *testing.T, url, token, org string) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url+"/api/v1/ontologies/mro/objects/Aircraft/B-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if org != "" {
		req.Header.Set(tenant.OrgHeader, org)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		ErrorCode  string         `json:"errorCode"`
		Properties map[string]any `json:"properties"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("%d %s", resp.StatusCode, out.ErrorCode)
	}
	return fmt.Sprintf("200 aircraft of %v", out.Properties["model"])
}

func TestIntegrationGrantsOfOneOrganizationDoNotOpenObjectsInAnother(t *testing.T) {
	f := newOrganizationsFixture(t)
	objects := f.objects(t)
	acme := f.addGroup(t, f.tokenOf(t, "acme_admin"), "acme", "ops", "usr-acme")
	f.addGroup(t, f.tokenOf(t, "globex_admin"), "globex", "ops", "usr-globex")
	f.must(t, f.admin, "POST", "/grants", map[string]any{"orgId": "acme", "subjectType": "group", "subjectId": acme, "objectType": "base", "objectId": "SHA", "relation": "engineer"})

	for _, tc := range []struct{ user, org, want string }{
		{"acme_member", "", "200 aircraft of acme"},
		{"globex_member", "", "404 OBJECT_NOT_FOUND"},
		{"acme_member", "globex", "403 CROSS_TENANT_FORBIDDEN"},
	} {
		if got := readAircraft(t, objects, f.tokenOf(t, tc.user), tc.org); got != tc.want {
			t.Errorf("%s reads with X-Org-Id %q: %s, want %s", tc.user, tc.org, got, tc.want)
		}
	}
}

// Services let platform administrators switch to another organization with X-Org-Id. They must not take an
// administrator of another organization for one because of the names of its groups and roles.
func TestIntegrationAdministratorCannotSwitchToAnotherOrganization(t *testing.T) {
	for _, tc := range []struct{ kind, name string }{{"group", "sys_admin"}, {"role", "platform_admin"}} {
		t.Run(tc.kind+" "+tc.name, func(t *testing.T) {
			f := newOrganizationsFixture(t)
			objects := f.objects(t)
			ops := f.addGroup(t, f.admin, "globex", "ops")
			f.must(t, f.admin, "POST", "/grants", map[string]any{"orgId": "globex", "subjectType": "group", "subjectId": ops, "objectType": "base", "objectId": "SHA", "relation": "engineer"})

			acme := f.tokenOf(t, "acme_admin")
			own := f.addGroup(t, acme, "acme", "ops")
			groups := []string{own}
			if tc.kind == "group" {
				groups = append(groups, f.addGroup(t, acme, "acme", tc.name))
			} else {
				f.must(t, acme, "POST", "/roles", map[string]any{"id": "role-acme-lead", "name": tc.name})
				f.must(t, acme, "POST", "/roles/role-acme-lead/assignments", map[string]any{"subjectType": "user", "subjectId": "usr-acme"})
			}
			f.must(t, acme, "PUT", "/users/usr-acme", map[string]any{"groupIds": groups})
			if got := readAircraft(t, objects, f.tokenOf(t, "acme_member"), "globex"); got != "403 CROSS_TENANT_FORBIDDEN" {
				t.Errorf("a member of acme reads in globex: %s", got)
			}
		})
	}
}

type staticOntology struct{ ont *spec.CompiledOntology }

func (o staticOntology) Active(context.Context) (*spec.CompiledOntology, error) { return o.ont, nil }

func (o staticOntology) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return o.ont, nil
}
