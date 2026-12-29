package authz

import (
	"context"
	"reflect"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

func TestUserNames(t *testing.T) {
	platform, acme := context.Background(), tenant.WithOrg(context.Background(), "acme")
	names := map[string]string{}
	for _, c := range []struct {
		ctx      context.Context
		id, want string
	}{
		{platform, "alice", "user:alice"},
		{acme, "alice@acme.com", "user:alice@acme.com"},
		{platform, "automate:nightly", "user:automate~default~nightly"},
		{acme, "automate:nightly", "user:automate~acme~nightly"},
		{acme, "client:billing", "user:client~billing"},
		// Accounts cannot pass for an automation or an application.
		{acme, "automate~acme~nightly", "user:user~automate~acme~nightly"},
		{acme, "client~billing", "user:user~client~billing"},
		{acme, "user~client~billing", "user:user~user~client~billing"},
		{acme, "automate", "user:automate"},
	} {
		name := UserName(c.ctx, c.id)
		if name != c.want {
			t.Errorf("name of %q = %s, want %s", c.id, name, c.want)
		}
		if other, taken := names[name]; taken {
			t.Errorf("%q and %q have the same name", c.id, other)
		}
		names[name] = c.id
		if id, ok := actorID(c.ctx, name); !ok || id != c.id {
			t.Errorf("%s is the name of %q, %v, want %q", name, id, ok, c.id)
		}
	}
	if id, ok := actorID(platform, "user:automate~acme~nightly"); ok {
		t.Errorf("the automation of acme is %q of the default organization", id)
	}
	if id, ok := actorID(acme, "group:hangar#member"); ok {
		t.Errorf("a group is the actor %q", id)
	}
}

// Actions store who ran them in properties, and tuples are derived from those.
func TestDerivedTuplesNameAutomationsAndApplications(t *testing.T) {
	for id, want := range map[string]string{
		"automate:nightly": "user:automate~acme~nightly",
		"client:billing":   "user:client~billing",
		"T-1":              "user:T-1",
	} {
		got := DesiredTuples(tenant.WithOrg(context.Background(), "acme"), woOntology(), woType(), "WO-1", map[string]any{"technicianId": id}, false)
		if want := []Tuple{{User: want, Relation: "assignee", Object: "work_order:org~acme~WO-1"}}; !reflect.DeepEqual(got, want) {
			t.Errorf("assigned to %s: %v, want %v", id, got, want)
		}
	}
}

// Properties hold the ID of an actor, tuples its name.
func TestScopeOfAutomationComparesItsID(t *testing.T) {
	ont, m := loadMROExample(t)
	sr := &ScopeResolver{Model: m, Visible: &VisibleSets{Lister: &scopeFakeLister{}, TTL: -1}}
	ctx := tenant.WithOrg(context.Background(), "acme")
	pred, ok, err := sr.Resolve(ctx, ont, ont.ObjectTypes["WorkOrder"], "viewer", []string{UserName(ctx, "automate:nightly")})
	if err != nil || !ok {
		t.Fatalf("resolved = %v, %v", ok, err)
	}
	if want := (ScopePred{PropIn: &PropInPred{Property: "technicianId", Values: []string{"automate:nightly"}}}); !reflect.DeepEqual(pred, want) {
		t.Errorf("scope = %+v, want the work orders assigned to it", pred)
	}
}
