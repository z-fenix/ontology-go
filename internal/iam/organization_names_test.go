package iam

import (
	"errors"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/authz"
)

func TestOrganizationsThatTuplesWrittenByHandMean(t *testing.T) {
	owners := ownersOfNames{
		"group:ops":         {"default", "acme", "globex"},
		"group:hangar":      {"acme"},
		"group:line":        {"acme", "globex"},
		"group:board":       {"default"},
		"role:releaser":     {"acme"},
		"role:auditor":      {"acme", "initech"},
		"role:org_admin":    {"default", "acme", "globex"},
		"role:board_member": {"default"},
		"user:amy":          {"acme"},
		"user:bob":          {"default"},
		"user:ina":          {"initech"},
	}
	const unclear = "unclear"
	for _, tc := range []struct {
		name         string
		user, object string
		derived      bool
		want         string // user and object
	}{
		{name: "only one organization has the group", user: "group:hangar#member", object: "base:SHA", want: "group:org~acme~hangar#member base:SHA"},
		{name: "several have it", user: "group:ops#member", object: "base:SHA", want: unclear},
		{name: "several others have it", user: "group:line#member", object: "base:SHA", want: unclear},
		{name: "the object is of one of them", user: "group:ops#member", object: "aircraft:org~globex~B-1", want: "group:org~globex~ops#member aircraft:org~globex~B-1"},
		{name: "the object is one of them", user: "role:org_admin#assignee", object: "organization:acme", want: "role:org~acme~org_admin#assignee organization:acme"},
		{name: "the object is the default organization", user: "group:ops#member", object: "organization:default", want: "group:ops#member organization:default"},
		{name: "the object is of another", user: "group:hangar#member", object: "aircraft:org~globex~B-1", want: "group:org~acme~hangar#member aircraft:org~globex~B-1"},
		{name: "the object is of another, several have the group", user: "group:line#member", object: "aircraft:org~initech~B-1", want: unclear},
		{name: "a member", user: "user:mia", object: "group:hangar", want: "user:mia group:org~acme~hangar"},
		{name: "a member without an account, several have the group", user: "user:mia", object: "group:ops", want: unclear},
		{name: "the account's organization has the group", user: "user:amy", object: "group:ops", want: "user:amy group:org~acme~ops"},
		{name: "the account's organization is the default one", user: "user:bob", object: "group:ops", want: "user:bob group:ops"},
		{name: "the account's organization does not have the group", user: "user:ina", object: "group:ops", want: unclear},
		{name: "only another organization has the group", user: "user:bob", object: "group:hangar", want: "user:bob group:org~acme~hangar"},
		{name: "the account's organization has the role", user: "user:ina", object: "role:auditor", want: "user:ina role:org~initech~auditor"},
		{name: "a parent group", user: "group:hangar", object: "group:ops", want: "group:org~acme~hangar group:org~acme~ops"},
		{name: "the same organization has both", user: "group:line#member", object: "role:auditor", want: "group:org~acme~line#member role:org~acme~auditor"},
		{name: "two organizations have both", user: "group:line#member", object: "role:org_admin", want: unclear},
		{name: "both are clear by themselves", user: "group:hangar#member", object: "role:board_member", want: "group:org~acme~hangar#member role:board_member"},
		{name: "one of them is unclear", user: "group:board#member", object: "role:auditor", want: unclear},
		{name: "only the default organization has it", user: "group:board#member", object: "base:SHA", want: "group:board#member base:SHA"},
		{name: "nobody has it", user: "group:gone#member", object: "role:releaser", want: "group:gone#member role:org~acme~releaser"},
		{name: "derived, the object is of one of them", user: "group:ops#member", object: "aircraft:org~acme~B-1", derived: true, want: "group:org~acme~ops#member aircraft:org~acme~B-1"},
		{name: "derived, the object is of the default organization", user: "group:hangar#member", object: "aircraft:B-1", derived: true, want: "group:hangar#member aircraft:B-1"},
		{name: "derived, several have it", user: "group:ops#member", object: "aircraft:B-1", derived: true, want: "group:ops#member aircraft:B-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now, clear := owners.convert(authz.Tuple{User: tc.user, Relation: "r", Object: tc.object}, tc.derived)
			got := now.User + " " + now.Object
			if !clear {
				got = unclear
			}
			if got != tc.want || now.Relation != "r" {
				t.Errorf("%s %s: %s, want %s", tc.user, tc.object, got, tc.want)
			}
		})
	}
}

// Two organizations whose IDs differ only in case, or one with "~" in its ID, could have the same names in OpenFGA.
func TestIDsOfNewOrganizations(t *testing.T) {
	svc, url, store := orgScopeFixture(t)
	store.orgs["Skyline"] = Organization{ID: "Skyline", Name: "Skyline", DisplayName: "Skyline"} // from before IDs were checked
	admin := tokenFor(t, svc, "sys_admin")
	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/organizations", `{"id":"Default","name":"copy"}`, 400},
		{"POST", "/organizations", `{"name":"Default"}`, 400},
		{"POST", "/organizations", `{"id":"a~b","name":"tilde"}`, 400},
		{"PUT", "/organizations/a~b", `{"name":"tilde"}`, 400},
		{"POST", "/organizations", `{"id":"north-1","name":"North"}`, 200},
		{"PUT", "/organizations/Skyline", `{"name":"Skyline Air"}`, 200}, // it exists already
	} {
		reply := callAPI(t, tc.method, url+"/api/v1/iam"+tc.path, admin, tc.body)
		if reply.Status != tc.want || tc.want == 400 && reply.Body["errorCode"] != "NAME_NOT_ALLOWED" {
			t.Errorf("%s %s %s: HTTP %d %v, want %d", tc.method, tc.path, tc.body, reply.Status, reply.Body, tc.want)
		}
	}
	if _, err := store.GetOrganization(t.Context(), "a~b"); err == nil {
		t.Error("the refused organization was created")
	}
}

// The organization is part of the name in OpenFGA, so it leaves less room for that of the group or role.
func TestLongestNamesOfGroupsAndRoles(t *testing.T) {
	store := NewMemStore()
	for _, tc := range []struct{ org, kind, allowed, refused string }{
		{"default", "group", strings.Repeat("x", 250), strings.Repeat("x", 251)},
		{"default", "group", strings.Repeat("修", 166), strings.Repeat("修", 167)},
		{"default", "role", strings.Repeat("x", 251), strings.Repeat("x", 252)},
		{"acme", "group", strings.Repeat("x", 241), strings.Repeat("x", 242)},
		{"acme", "group", strings.Repeat("修", 163), strings.Repeat("修", 164)},
		{"acme", "role", strings.Repeat("x", 242), strings.Repeat("x", 243)},
	} {
		save := func(id, name string) error {
			if tc.kind == "role" {
				return store.UpsertRole(t.Context(), &Role{ID: id, OrgID: tc.org, Name: name})
			}
			return store.UpsertGroup(t.Context(), &Group{ID: id, OrgID: tc.org, Name: name})
		}
		if err := save("ok-"+tc.org+tc.kind, tc.allowed); err != nil {
			t.Errorf("%s of %s with %d characters: %v", tc.kind, tc.org, len([]rune(tc.allowed)), err)
		}
		if err := save("long-"+tc.org+tc.kind, tc.refused); !errors.Is(err, ErrNameNotAllowed) {
			t.Errorf("%s of %s with %d characters: %v, want ErrNameNotAllowed", tc.kind, tc.org, len([]rune(tc.refused)), err)
		}
	}
}
