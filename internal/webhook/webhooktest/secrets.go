// Package webhooktest gives tests secrets that belong to the deployment and to organizations.
package webhooktest

import (
	"context"
	"errors"
	"strings"

	"github.com/acme/ontology/internal/tenant"
)

// Secrets resolves references like the provider of the services, from values by reference.
type Secrets struct {
	Deployment    map[string]string
	Organizations map[string]map[string]string // by organization
}

// Secret implements webhook.SecretProvider.
func (s Secrets) Secret(ctx context.Context, ref string) (string, error) {
	if v, err := s.OrganizationSecret(ctx, ref); err == nil {
		return v, nil
	}
	if v, ok := s.Deployment[ref]; ok {
		return v, nil
	}
	return "", errors.New("no such secret")
}

// OrganizationSecret resolves ref to a secret that the organization of ctx has stored itself.
func (s Secrets) OrganizationSecret(ctx context.Context, ref string) (string, error) {
	if !strings.HasPrefix(ref, "vault://") {
		return "", errors.New("not a secret of the organization")
	}
	if v, ok := s.Organizations[tenant.OrgFrom(ctx)][ref]; ok {
		return v, nil
	}
	return "", errors.New("the organization has no such secret")
}
