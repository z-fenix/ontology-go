package iam

import (
	"errors"
	"fmt"
	"strings"

	"github.com/acme/ontology/internal/auth"
)

// ErrUsernameReserved means that a username would make the account pass for an automation or an application.
var ErrUsernameReserved = errors.New("username is reserved")

// checkUsername refuses names that are the ID of an automation (automate:<name>) or of an application that signs in as
// itself (client:<client ID>): services tell actors apart by their ID only, so the account would have their rights. It
// also refuses names that OpenFGA cannot store.
func checkUsername(username string) error {
	for _, prefix := range []string{auth.AutomationIDPrefix, auth.ApplicationIDPrefix} {
		if strings.HasPrefix(strings.TrimSpace(username), prefix) {
			return fmt.Errorf("%w: %q must not start with %q", ErrUsernameReserved, username, prefix)
		}
	}
	return checkStorableUsername(username)
}
