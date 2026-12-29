//go:build integration

package iam_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/query"
	"github.com/acme/ontology/internal/spec"
)

// rightsFixture is IAM and a query service that share a real OpenFGA store with the model of the platform.
type rightsFixture struct {
	fga   *authz.OpenFGA
	svc   *iam.Service
	iam   string
	admin string
	query *query.Service
}

func newRightsFixture(t *testing.T) *rightsFixture {
	t.Helper()
	url := os.Getenv("ONTO_TEST_FGA_URL")
	if url == "" {
		t.Skip("ONTO_TEST_FGA_URL not set")
	}
	model, err := os.ReadFile("../../deploy/openfga/model.json")
	if err != nil {
		t.Fatal(err)
	}
	storeID, modelID := createStore(t, url, model)
	f := &rightsFixture{fga: authz.NewOpenFGA(url, storeID, modelID)}

	box, err := iam.NewSecretBox(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	f.svc, err = iam.NewService(t.Context(), iam.NewMemStore(), box, &iam.FGABridge{Client: f.fga}, "http://127.0.0.1:8087", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.DemoEnabled = true
	if err := f.svc.SeedDefaults(t.Context(), "Ontology@2026"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(iam.NewHandler(f.svc).Routes())
	t.Cleanup(srv.Close)
	f.iam, f.svc.Issuer = srv.URL, srv.URL
	f.admin = f.token(t, "sys_admin")

	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatalf("example ontology: %v", d.Codes())
	}
	ont.Version = 1
	f.query = &query.Service{Ontologies: activeOntology{ont}, Store: oneAircraft{}, Authz: f.fga}
	return f
}

// createStore returns a new OpenFGA store that has model, until the test ends.
func createStore(t *testing.T, url string, model []byte) (storeID, modelID string) {
	t.Helper()
	admin := &authz.Admin{APIURL: url}
	store, _, err := admin.EnsureStore(t.Context(), "service-account-rights-"+iam.RandomToken(6))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		req, _ := http.NewRequest(http.MethodDelete, url+"/stores/"+store.ID, nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	})
	modelID, _, err = admin.EnsureModel(t.Context(), store.ID, model)
	if err != nil {
		t.Fatal(err)
	}
	return store.ID, modelID
}

type activeOntology struct{ o *spec.CompiledOntology }

func (a activeOntology) Active(context.Context) (*spec.CompiledOntology, error)     { return a.o, nil }
func (a activeOntology) Get(context.Context, int64) (*spec.CompiledOntology, error) { return a.o, nil }

// oneAircraft is an object store with the aircraft B-1234.
type oneAircraft struct{ query.Store }

func (oneAircraft) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, r := range refs {
		if r.Type == "Aircraft" && r.PK == "B-1234" {
			out[r] = &objstore.Object{Ref: r, Version: 1, Props: map[string]any{"tailNumber": r.PK, "baseAirport": "SHA"}}
		}
	}
	return out, nil
}

// token signs the account in with every scope of the console.
func (f *rightsFixture) token(t *testing.T, username string) string {
	t.Helper()
	u, err := f.svc.Store.GetUserByUsername(t.Context(), username)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.ResolveIdentity(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := f.svc.IssueTokens(t.Context(), res, iam.IssueOptions{ClientID: "ontology-console",
		Scopes: []string{"openid", "ontology:read", "ontology:write", "iam:admin"}})
	if err != nil {
		t.Fatal(err)
	}
	return tok.AccessToken
}

func (f *rightsFixture) call(t *testing.T, token, method, path string, body any) map[string]any {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, f.iam+path, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, raw)
	}
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return out
}

func (f *rightsFixture) grant(t *testing.T, tuples ...authz.Tuple) {
	t.Helper()
	if err := f.fga.WriteTuples(t.Context(), tuples, nil); err != nil {
		t.Fatal(err)
	}
}

// seesAircraft reports whether the account may view B-1234, which is based in SHA.
func (f *rightsFixture) seesAircraft(t *testing.T, username string) bool {
	t.Helper()
	view, _, err := f.query.Get(t.Context(), query.Caller{ID: username, Kind: "SERVICE", OrgID: "default"}, nil, "Aircraft", "B-1234")
	if view == nil && err == nil {
		t.Fatal("neither an object nor an error")
	}
	if err != nil {
		t.Logf("%s: %v", username, err)
	}
	return err == nil
}

// may asks IAM as the account itself whether it has relation on object.
func (f *rightsFixture) may(t *testing.T, username, relation, object string) bool {
	t.Helper()
	res := f.call(t, f.token(t, username), http.MethodPost, "/api/v1/iam/check", map[string]any{"relation": relation, "object": object})
	allowed, ok := res["allowed"].(bool)
	if !ok {
		t.Fatalf("answer without a decision: %v", res)
	}
	return allowed
}

func (f *rightsFixture) createAccount(t *testing.T, username, kind string, groups ...string) {
	t.Helper()
	f.call(t, f.admin, http.MethodPost, "/api/v1/iam/users", map[string]any{"id": username, "username": username, "kind": kind, "orgId": "default", "groupIds": groups})
}

// hangarSeesAircraft gives the group hangar rights on the base of B-1234.
func (f *rightsFixture) hangarSeesAircraft(t *testing.T) {
	t.Helper()
	f.call(t, f.admin, http.MethodPost, "/api/v1/iam/groups", map[string]any{"id": "grp-hangar", "orgId": "default", "name": "hangar", "displayName": "Hangar"})
	f.grant(t, authz.Tuple{User: "base:SHA", Relation: "base", Object: "aircraft:B-1234"},
		authz.Tuple{User: "group:hangar#member", Relation: "engineer", Object: "base:SHA"})
}

func TestIntegrationAccountsHaveTheRightsOfTheirGroups(t *testing.T) {
	f := newRightsFixture(t)
	f.hangarSeesAircraft(t)
	for _, kind := range []string{"USER", "SERVICE"} {
		name := "member-" + kind
		f.createAccount(t, name, kind, "grp-hangar")
		if !f.seesAircraft(t, name) {
			t.Errorf("%s account does not see the aircraft its group may see", kind)
		}
		f.call(t, f.admin, http.MethodPut, "/api/v1/iam/users/"+name, map[string]any{"groupIds": []string{}})
		if f.seesAircraft(t, name) {
			t.Errorf("%s account still sees the aircraft after it left the group", kind)
		}
	}
}

func TestIntegrationAccountsHaveTheRightsOfTheirRoles(t *testing.T) {
	f := newRightsFixture(t)
	f.call(t, f.admin, http.MethodPost, "/api/v1/iam/roles", map[string]any{"id": "role-releaser", "orgId": "default", "name": "releaser", "displayName": "Releaser"})
	f.grant(t, authz.Tuple{User: "role:releaser#assignee", Relation: "can_publish", Object: "ontology:mro"})
	const assignments = "/api/v1/iam/roles/role-releaser/assignments"
	for _, kind := range []string{"USER", "SERVICE"} {
		name := "releaser-" + kind
		f.createAccount(t, name, kind)
		if f.may(t, name, "can_publish", "ontology:mro") {
			t.Errorf("%s account may publish without the role", kind)
		}
		subject := map[string]any{"subjectType": "user", "subjectId": name}
		f.call(t, f.admin, http.MethodPost, assignments, subject)
		if !f.may(t, name, "can_publish", "ontology:mro") {
			t.Errorf("%s account may not do what its role allows", kind)
		}
		overview := f.call(t, f.token(t, name), http.MethodGet, "/api/v1/iam/my-permissions", nil)
		if ontologies, _ := overview["ontologies"].(map[string]any); ontologies["mro"] == nil {
			t.Errorf("the permissions of the %s account do not list the ontology: %v", kind, overview)
		}
		f.call(t, f.admin, http.MethodDelete, assignments, subject)
		if f.may(t, name, "can_publish", "ontology:mro") {
			t.Errorf("%s account keeps the rights of a role it no longer has", kind)
		}
	}
}

func TestIntegrationServiceAccountKeepsRightsGrantedToItDirectly(t *testing.T) {
	f := newRightsFixture(t)
	f.hangarSeesAircraft(t)
	f.createAccount(t, "svc-direct", "SERVICE")
	if f.seesAircraft(t, "svc-direct") {
		t.Fatal("the account sees the aircraft before it was granted")
	}
	f.grant(t, authz.Tuple{User: "user:svc-direct", Relation: "engineer", Object: "base:SHA"})
	if !f.seesAircraft(t, "svc-direct") {
		t.Error("the account does not see an aircraft it was granted directly")
	}
}

// tuplesOf returns what a store has for the user, as "relation object".
func (f *rightsFixture) tuplesOf(t *testing.T, storeID, user string) []string {
	t.Helper()
	var out []string
	if err := f.fga.EachTuple(t.Context(), storeID, func(tuple authz.Tuple) {
		if tuple.User == user {
			out = append(out, tuple.Relation+" "+tuple.Object)
		}
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// An installation of version 1.2.0 has the memberships of its service accounts under another name.
func TestIntegrationUpgradeReplacesTheFormerNamesOfServiceAccounts(t *testing.T) {
	f := newRightsFixture(t)
	f.hangarSeesAircraft(t)
	for _, role := range []string{"releaser", "auditor"} {
		f.call(t, f.admin, http.MethodPost, "/api/v1/iam/roles", map[string]any{"id": "role-" + role, "orgId": "default", "name": role, "displayName": role})
	}
	f.grant(t, authz.Tuple{User: "role:releaser#assignee", Relation: "can_publish", Object: "ontology:mro"},
		authz.Tuple{User: "role:auditor#assignee", Relation: "can_approve_scenario", Object: "ontology:mro"})

	// Two ontologies have stores of their own; the model of one does not know the former type.
	platform, err := os.ReadFile("../../deploy/openfga/model.json")
	if err != nil {
		t.Fatal(err)
	}
	const usersOnly = `{"schema_version": "1.1", "type_definitions": [{"type": "user"},
  {"type": "group", "relations": {"member": {"this": {}}},
   "metadata": {"relations": {"member": {"directly_related_user_types": [{"type": "user"}, {"type": "group", "relation": "member"}]}}}}]}`
	known, knownModel := createStore(t, f.fga.APIURL, platform)
	custom, customModel := createStore(t, f.fga.APIURL, []byte(usersOnly))
	f.fga.StoreOverrides = map[string]string{"fleet": known, "fleet_copy": known, "stock": custom, "mro": f.fga.StoreID}
	f.fga.ModelOverrides = map[string]string{"fleet": knownModel, "fleet_copy": knownModel, "stock": customModel, "mro": f.fga.ModelID}

	// The upgraded iam-service starts with these stores and without a record of what the former version wrote.
	ctx := t.Context()
	if f.svc, err = iam.NewService(ctx, f.svc.Store, f.svc.Box, &iam.FGABridge{Client: f.fga}, f.svc.Issuer, nil); err != nil {
		t.Fatal(err)
	}

	// What the database says: member of hangar, has the role releaser. It was an auditor once.
	if err := f.svc.Store.UpsertUser(ctx, &iam.User{ID: "svc-nightly", OrgID: "default", Username: "svc-nightly", Kind: "SERVICE", Status: iam.UserStatusActive}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Store.SetUserGroups(ctx, "svc-nightly", []string{"grp-hangar"}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Store.AddRoleAssignment(ctx, iam.RoleAssignment{RoleID: "role-releaser", SubjectType: "user", SubjectID: "svc-nightly"}); err != nil {
		t.Fatal(err)
	}
	const former = "service_account:svc-nightly"
	member := authz.Tuple{User: former, Relation: "member", Object: "group:hangar"}
	f.grant(t, member,
		authz.Tuple{User: former, Relation: "member", Object: "organization:default"},
		authz.Tuple{User: former, Relation: "assignee", Object: "role:releaser"},
		authz.Tuple{User: former, Relation: "assignee", Object: "role:auditor"},
		authz.Tuple{User: former, Relation: "viewer", Object: "ontology:mro"}, // by hand
		authz.Tuple{User: "user:svc-nightly", Relation: "manager", Object: "base:PEK"})
	if err := f.fga.WriteTuples(omsclient.WithOntology(ctx, "fleet"), []authz.Tuple{member}, nil); err != nil {
		t.Fatal(err)
	}
	if f.seesAircraft(t, "svc-nightly") || f.may(t, "svc-nightly", "can_publish", "ontology:mro") {
		t.Fatal("the former name already gives rights, so this test shows nothing")
	}

	replaced, unknown, err := f.svc.ReplaceServiceAccountTuples(ctx)
	if err != nil || replaced != 5 {
		t.Errorf("replaced %d, %v, want 5", replaced, err)
	}
	byHand := []authz.Tuple{{User: former, Relation: "viewer", Object: "ontology:mro"}}
	if !slices.Equal(unknown, byHand) {
		t.Errorf("left for an administrator: %v, want %v", unknown, byHand)
	}
	if !f.seesAircraft(t, "svc-nightly") || !f.may(t, "svc-nightly", "can_publish", "ontology:mro") {
		t.Error("the account does not have the rights of its group and its role")
	}
	if f.may(t, "svc-nightly", "can_approve_scenario", "ontology:mro") {
		t.Error("a role that was taken away came back")
	}
	if f.may(t, "svc-nightly", "viewer", "ontology:mro") {
		t.Error("a relation that never had an effect has one now")
	}
	for _, tc := range []struct {
		store, user string
		want        []string
	}{
		{f.fga.StoreID, former, []string{"viewer ontology:mro"}},
		{f.fga.StoreID, "user:svc-nightly", []string{"assignee role:releaser", "manager base:PEK", "member group:hangar", "member organization:default"}},
		{known, former, nil},
		{known, "user:svc-nightly", []string{"member group:hangar"}},
		{custom, "user:svc-nightly", []string{"member group:hangar"}},
	} {
		if got := f.tuplesOf(t, tc.store, tc.user); !slices.Equal(got, tc.want) {
			t.Errorf("store %s has %q for %s, want %q", tc.store, got, tc.user, tc.want)
		}
	}

	if replaced, unknown, err := f.svc.ReplaceServiceAccountTuples(ctx); replaced != 0 || !slices.Equal(unknown, byHand) || err != nil {
		t.Errorf("the second start: %d replaced, %v left, %v", replaced, unknown, err)
	}
}

// iam-service may start before OpenFGA.
func TestIntegrationUpgradeWaitsForOpenFGA(t *testing.T) {
	f := newRightsFixture(t)
	f.hangarSeesAircraft(t)
	f.createAccount(t, "svc-late", "SERVICE", "grp-hangar")
	member := authz.Tuple{User: "user:svc-late", Relation: "member", Object: "group:hangar"}
	former := authz.Tuple{User: "service_account:svc-late", Relation: "member", Object: "group:hangar"}
	if err := f.fga.WriteTuples(t.Context(), []authz.Tuple{former}, []authz.Tuple{member}); err != nil {
		t.Fatal(err)
	}
	var refused atomic.Int32
	f.fga.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if refused.Add(1) <= 2 {
			return nil, errors.New("connection refused")
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	f.svc.KeepReplacingServiceAccountTuples(t.Context(), 10*time.Millisecond)
	if refused.Load() <= 2 || !f.seesAircraft(t, "svc-late") {
		t.Errorf("the account does not have the rights of its group after %d calls", refused.Load())
	}
	if got := f.tuplesOf(t, f.fga.StoreID, "service_account:svc-late"); len(got) > 0 {
		t.Errorf("tuples with the former name are left: %q", got)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
