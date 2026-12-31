package action

import (
	"net/http"
	"strings"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
)

func requestJustification(r *http.Request) string {
	if r == nil {
		return ""
	}
	if j := strings.TrimSpace(r.Header.Get(auth.HeaderJustification)); j != "" {
		return j
	}
	return strings.TrimSpace(r.Header.Get(audit.HeaderJustification))
}

// IdentityFrom adapts an authenticator (OIDC bearer tokens, or dev headers) to the handler.
func IdentityFrom(a auth.Authenticator) IdentityFunc {
	return func(r *http.Request) (Actor, error) {
		p, err := a.Authenticate(r)
		if err != nil {
			return Actor{}, err
		}
		actor := actorOf(p, r.Header.Get("Authorization"))
		actor.Justification = requestJustification(r)
		return actor, nil
	}
}

func actorOf(p auth.Principal, authHeader string) Actor {
	return Actor{
		ID:                 p.ID,
		OrgID:              p.OrgID,
		Kind:               ActorKind(p.Kind),
		OnBehalfOf:         p.OnBehalfOf,
		Groups:             p.Groups,
		Roles:              p.Roles,
		Clearance:          p.Clearance,
		Markings:           p.Markings,
		DeclassifyMarkings: p.DeclassifyMarkings,
		Purpose:            p.Purpose,
		AuthorizedPurposes: p.AuthorizedPurposes,
		PurposeOntologies:  p.PurposeOntologies,
		RequestedPurpose:   p.RequestedPurpose,
		EmergencySessionID: p.EmergencySessionID,
		Email:              p.Email,
		Department:         p.Department,
		Attributes:         p.Attributes,
		RawAuthHeader:      authHeader,
	}
}
