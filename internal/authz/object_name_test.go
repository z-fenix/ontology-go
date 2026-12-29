package authz

import (
	"context"
	"reflect"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func woOntology() *spec.CompiledOntology {
	return &spec.CompiledOntology{ObjectTypes: map[string]*spec.ObjectType{
		"WorkOrder": woType(),
		"Aircraft":  {APIName: "Aircraft", Authz: &spec.ObjectAuthz{FGAType: "aircraft"}},
	}}
}

func TestObjectNames(t *testing.T) {
	platform, acme := context.Background(), tenant.WithOrg(context.Background(), "acme")
	for _, c := range []struct {
		ctx      context.Context
		pk, want string
	}{
		{platform, "WO-1", "work_order:WO-1"},
		{acme, "WO-1", "work_order:org~acme~WO-1"},
		{acme, "a~b", "work_order:org~acme~a~b"},
		// A default primary key cannot pass for an object of acme.
		{platform, "org~acme~WO-1", "work_order:org~default~org~acme~WO-1"},
	} {
		name := ObjectName(c.ctx, "work_order", c.pk)
		if name != c.want {
			t.Errorf("name of %q = %s, want %s", c.pk, name, c.want)
		}
		for _, reader := range []context.Context{platform, acme} {
			pks := objectPKs(reader, stripType([]string{name}, "work_order"))
			if own := tenant.OrgFrom(reader) == tenant.OrgFrom(c.ctx); own != (len(pks) == 1 && pks[0] == c.pk) || NamesOwnObject(reader, name) != own {
				t.Errorf("%s read by %s: %v", name, tenant.OrgFrom(reader), pks)
			}
		}
	}
}

// Objects a tuple points at carry the organization as well; users and scopes outside the ontology do not.
// Every organization has its own groups and roles, also when their names are the same.
func TestTemplatesNameGroupsAndRolesOfTheOrganization(t *testing.T) {
	for _, tc := range []struct{ org, target, want string }{
		{"acme", "group:ops#member", "group:org~acme~ops#member"},
		{"acme", "role:releaser#assignee", "role:org~acme~releaser#assignee"},
		{"default", "group:ops#member", "group:ops#member"},
		{"acme", "base:SHA", "base:SHA"},
	} {
		if got := tupleTarget(tenant.WithOrg(context.Background(), tc.org), woOntology(), tc.target); got != tc.want {
			t.Errorf("%s in %s: %s, want %s", tc.target, tc.org, got, tc.want)
		}
	}
}

func TestDesiredTuplesNameTheOrganization(t *testing.T) {
	got := DesiredTuples(tenant.WithOrg(context.Background(), "acme"), woOntology(), woType(), "WO-1",
		map[string]any{"tailNumber": "B-1", "technicianId": "T-1"}, false)
	want := []Tuple{
		{User: "aircraft:org~acme~B-1", Relation: "aircraft", Object: "work_order:org~acme~WO-1"},
		{User: "user:T-1", Relation: "assignee", Object: "work_order:org~acme~WO-1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tuples = %v, want %v", got, want)
	}
}
