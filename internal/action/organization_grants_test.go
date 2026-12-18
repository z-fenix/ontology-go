package action

import (
	"context"
	"testing"
)

// The relations checked before an action belong to the object of the actor's organization.
func TestActionPermissionNamesTheOrganization(t *testing.T) {
	e, _, _ := fixture(t)
	e.Authz = fakeAuthz{deny: map[string]bool{"user:alice|can_ground|aircraft:org~acme~B-1234": true}}
	run := func(org string) error {
		actor := user
		actor.OrgID = org
		_, err := e.Apply(context.Background(), ApplyRequest{ActionType: "groundAircraft", Actor: actor, Mode: ModeValidate,
			Parameters: map[string]any{"aircraft": "B-1234", "reason": "bird strike"}})
		return err
	}
	if err := run("acme"); err == nil {
		t.Error("acme's relations on its aircraft were not checked")
	} else if c := code(t, err); c != "PERMISSION_DENIED" {
		t.Errorf("acme: %v", err)
	}
	if err := run(""); err != nil {
		t.Errorf("acme's relations were applied to the default organization: %v", err)
	}
}
