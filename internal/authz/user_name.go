package authz

import (
	"context"
	"strings"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/tenant"
)

// What follows "user:" in the names of automations ("automate~acme~nightly"), of applications ("client~billing"), and
// of accounts whose username starts like one of these ("user~client~billing"). OpenFGA forbids a second ":".
const (
	automationMark  = "automate~"
	applicationMark = "client~"
	accountMark     = "user~"
)

// UserName names an actor (auth.Principal.ID) in OpenFGA. Usernames and client IDs are unique among all organizations,
// names of automations are not, so theirs includes the organization of ctx.
func UserName(ctx context.Context, id string) string {
	if name, ok := strings.CutPrefix(id, auth.AutomationIDPrefix); ok {
		return "user:" + automationMark + tenant.OrgFrom(ctx) + "~" + name
	}
	if clientID, ok := strings.CutPrefix(id, auth.ApplicationIDPrefix); ok {
		return "user:" + applicationMark + clientID
	}
	return AccountName(id)
}

// AccountName is UserName of an account of the platform's IAM.
func AccountName(username string) string {
	for _, mark := range []string{automationMark, applicationMark, accountMark} {
		if strings.HasPrefix(username, mark) {
			return "user:" + accountMark + username
		}
	}
	return "user:" + username
}

// actorID returns the actor with the given UserName. ok is false for names of other types and for automations of other
// organizations than that of ctx.
func actorID(ctx context.Context, name string) (id string, ok bool) {
	id, ok = strings.CutPrefix(name, "user:")
	if !ok || id == "" {
		return "", false
	}
	if automation, ok := strings.CutPrefix(id, automationMark); ok {
		org, automation, ok := strings.Cut(automation, "~")
		return auth.AutomationIDPrefix + automation, ok && org == tenant.OrgFrom(ctx)
	}
	if clientID, ok := strings.CutPrefix(id, applicationMark); ok {
		return auth.ApplicationIDPrefix + clientID, true
	}
	return strings.TrimPrefix(id, accountMark), true
}
