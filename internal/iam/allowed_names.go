package iam

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/tenant"
)

// ErrNameNotAllowed means that OpenFGA cannot store a name. Whoever had it would get no rights, although the change looks
// successful.
var ErrNameNotAllowed = errors.New("name is not allowed")

// errOrganizationID is stricter than OpenFGA, see tenant.NormalizeOrgID.
var errOrganizationID = errors.New("must have up to 63 lowercase letters, digits, - and _, and start with a letter or digit")

// The stores call these checks with what they have now (nil if it is new), so that no way to create or rename something
// gets around them. Names from before there were checks (up to version 1.2.0) stay valid until they are changed: whoever
// has one can still be disabled, for example.

func checkUser(u, cur *User) error {
	if cur != nil && cur.Username == u.Username {
		return nil
	}
	return checkUsername(u.Username)
}

func checkGroup(g, cur *Group) error {
	if cur != nil && cur.Name == g.Name {
		return nil
	}
	name := nameWithOrganization(g.OrgID, "group", g.Name)
	return notAllowed("group name", g.Name, authz.CheckObjectName(name), authz.CheckUserName(name, "member"))
}

func checkRole(r, cur *Role) error {
	if cur != nil && cur.Name == r.Name {
		return nil
	}
	name := nameWithOrganization(r.OrgID, "role", r.Name)
	return notAllowed("role name", r.Name, authz.CheckObjectName(name), authz.CheckUserName(name, "assignee"))
}

func checkApplication(a, cur *Application) error {
	if cur != nil {
		return nil
	}
	actor := authz.UserName(context.Background(), auth.ApplicationIDPrefix+a.ClientID)
	return notAllowed("client ID", a.ClientID, authz.CheckObjectName("application:"+a.ClientID), authz.CheckUserName(actor, ""))
}

func checkOrganization(o, cur *Organization) error {
	// The names of its groups and roles include the ID. They must not be those of another organization.
	if id, err := tenant.NormalizeOrgID(o.ID); cur == nil && (err != nil || id != o.ID) {
		return notAllowed("organization ID", o.ID, errOrganizationID)
	}
	for _, ont := range o.AllowedOntologies {
		if cur != nil && slices.Contains(cur.AllowedOntologies, ont) {
			continue
		}
		if err := notAllowed("ontology", ont, authz.CheckObjectName("ontology:"+ont)); err != nil {
			return err
		}
	}
	return nil
}

func checkGrant(g *PermissionGrant) error {
	return notAllowed("ID of the "+g.ObjectType, g.ObjectID, authz.CheckObjectName(g.ObjectType+":"+g.ObjectID))
}

// checkStorableUsername refuses usernames that OpenFGA cannot store.
func checkStorableUsername(username string) error {
	return notAllowed("username", username, authz.CheckUserName(authz.AccountName(username), ""))
}

// notAllowed returns ErrNameNotAllowed with the first reason, or nil if there is none.
func notAllowed(what, name string, reasons ...error) error {
	for _, reason := range reasons {
		if reason != nil {
			return fmt.Errorf("%w: %s %q %w", ErrNameNotAllowed, what, name, reason)
		}
	}
	return nil
}

// checkAgainstStored runs check for something new, and only if that fails, again with what load finds.
func checkAgainstStored[T any](check func(cur *T) error, load func() (*T, error)) error {
	refused := check(nil)
	if refused == nil {
		return nil
	}
	cur, err := load()
	if errors.Is(err, ErrNotFound) {
		return refused
	}
	if err != nil {
		return err
	}
	return check(cur)
}

// refusedNameCode returns the error code for a name that is not allowed, or "" for other errors.
func refusedNameCode(err error) string {
	switch {
	case errors.Is(err, ErrUsernameReserved):
		return "USERNAME_RESERVED"
	case errors.Is(err, ErrNameNotAllowed):
		return "NAME_NOT_ALLOWED"
	}
	return ""
}

// writeStoreErr reports why something could not be saved.
func writeStoreErr(w http.ResponseWriter, err error) {
	if code := refusedNameCode(err); code != "" {
		writeErr(w, http.StatusBadRequest, code, err.Error())
		return
	}
	writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
}
