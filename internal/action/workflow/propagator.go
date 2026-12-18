package workflow

import (
	"context"

	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/workflow"

	"github.com/acme/ontology/internal/tenant"
)

// orgHeader is the Temporal header that names the organization a workflow works for.
const orgHeader = "onto-org-id"

// ContextPropagators returns the propagators every Temporal client of the platform needs: they carry the organization
// of a run from the request that started it through its workflows into their activities.
func ContextPropagators() []workflow.ContextPropagator {
	return []workflow.ContextPropagator{orgPropagator{}}
}

type orgPropagator struct{}

type orgKey struct{}

func (orgPropagator) Inject(ctx context.Context, w workflow.HeaderWriter) error {
	return writeOrg(tenant.OrgFromExplicit(ctx), w)
}

func (orgPropagator) InjectFromWorkflow(ctx workflow.Context, w workflow.HeaderWriter) error {
	org, _ := ctx.Value(orgKey{}).(string)
	return writeOrg(org, w)
}

func (orgPropagator) Extract(ctx context.Context, r workflow.HeaderReader) (context.Context, error) {
	org, err := readOrg(r)
	if org == "" {
		return ctx, err
	}
	return tenant.WithOrg(ctx, org), nil
}

func (orgPropagator) ExtractToWorkflow(ctx workflow.Context, r workflow.HeaderReader) (workflow.Context, error) {
	org, err := readOrg(r)
	if org == "" {
		return ctx, err
	}
	return workflow.WithValue(ctx, orgKey{}, org), nil
}

func writeOrg(org string, w workflow.HeaderWriter) error {
	if org == "" {
		return nil
	}
	p, err := converter.GetDefaultDataConverter().ToPayload(org)
	if err == nil {
		w.Set(orgHeader, p)
	}
	return err
}

func readOrg(r workflow.HeaderReader) (org string, err error) {
	if p, ok := r.Get(orgHeader); ok {
		err = converter.GetDefaultDataConverter().FromPayload(p, &org)
	}
	return org, err
}
