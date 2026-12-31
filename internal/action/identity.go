package action

import (
	"net/http"

	"github.com/acme/ontology/internal/auth"
)

// IdentityFrom adapts an authenticator (OIDC bearer tokens, or dev headers) to the handler.
func IdentityFrom(a auth.Authenticator) IdentityFunc {
	return func(r *http.Request) (Actor, error) {
		p, err := a.Authenticate(r)
		if err != nil {
			return Actor{}, err
		}
		return actorOf(p, r.Header.Get("Authorization")), nil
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
