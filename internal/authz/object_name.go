package authz

import (
	"context"
	"strings"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// orgMark starts the OpenFGA ids that name their organization: "org~acme~WO-1". Organization ids never contain "~"
// (tenant.NormalizeOrgID) and OpenFGA forbids ":" and "#" in ids.
const orgMark = "org~"

// ObjectName names an object in OpenFGA. Organizations share one store and may use the same primary keys, so the name
// includes the organization of ctx: "work_order:org~acme~WO-1". The default organization's names stay as they were
// before there were others, "work_order:WO-1", so its tuples remain valid.
func ObjectName(ctx context.Context, fgaType, pk string) string {
	org := tenant.OrgFrom(ctx)
	if org == tenant.DefaultOrgID && !strings.HasPrefix(pk, orgMark) {
		return fgaType + ":" + pk
	}
	return fgaType + ":" + orgMark + org + "~" + pk
}

// objectPK is the primary key in an OpenFGA id (a name without its type), and whether the object belongs to the
// organization of ctx.
func objectPK(ctx context.Context, id string) (string, bool) {
	org := tenant.OrgFrom(ctx)
	rest, marked := strings.CutPrefix(id, orgMark)
	if !marked {
		return id, org == tenant.DefaultOrgID
	}
	owner, pk, ok := strings.Cut(rest, "~")
	return pk, ok && owner == org
}

// objectPKs returns the primary keys of the ids that belong to the organization of ctx.
func objectPKs(ctx context.Context, ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if pk, ok := objectPK(ctx, id); ok {
			out = append(out, pk)
		}
	}
	return out
}

// NamesOwnObject reports whether name is an ObjectName of the organization of ctx.
func NamesOwnObject(ctx context.Context, name string) bool {
	_, id, ok := strings.Cut(name, ":")
	if !ok {
		return false
	}
	_, own := objectPK(ctx, id)
	return own
}

// tupleTarget names what an authz tuple of ont points at. Types that object types are bound to are objects of the
// organization of ctx, and so are groups and roles. Users are named by the ID of the actor. Others (base) are kept outside
// the ontology and stay as written.
func tupleTarget(ctx context.Context, ont *spec.CompiledOntology, target string) string {
	typ, id, ok := strings.Cut(target, ":")
	if !ok {
		return target
	}
	if ont != nil {
		for _, ot := range ont.ObjectTypes {
			if ot.Authz != nil && ot.Authz.FGAType == typ {
				return ObjectName(ctx, typ, id)
			}
		}
	}
	switch typ {
	case "user":
		return UserName(ctx, id)
	case "group", "role":
		return ObjectName(ctx, typ, id)
	}
	return target
}
