package action

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// MaxActionObjectSetSize bounds how many objects a single objectSet<T/@I> action parameter
// or async bulk action job may expand to.
const MaxActionObjectSetSize = 10000

// objectSetSpec holds the parsed raw input of one objectSet<T/@I> parameter prior to runtime expansion.
type objectSetSpec struct {
	def          *objstore.ObjectSetDef
	explicitRefs []objstore.ObjectRef
}

func parseObjectSetParam(ont *spec.CompiledOntology, p *spec.ActionParam, v any) (*objectSetSpec, error) {
	// Accept either a list of object references/PKs or an ObjectSetDef JSON object
	// (either bare {"base": ...} / {"filter": ...} or wrapped {"objectSet": {...}}).
	if items, isList := v.([]any); isList {
		if len(items) > MaxActionObjectSetSize {
			return nil, apperr.New(http.StatusBadRequest, "ACTION_OBJECT_SET_LIMIT_EXCEEDED",
				"objectSet parameter %q exceeds maximum size of %d objects", p.APIName, MaxActionObjectSetSize)
		}
		refs := make([]objstore.ObjectRef, 0, len(items))
		for i, item := range items {
			var ref objstore.ObjectRef
			var err error
			if p.Type.Interface != "" {
				ref, err = toInterfaceRef(ont, p.Type.Interface, item)
			} else {
				var pk string
				pk, err = toPK(item)
				ref = objstore.ObjectRef{Type: p.Type.ObjectType, PK: pk}
			}
			if err != nil {
				return nil, fmt.Errorf("item %d: %w", i, err)
			}
			refs = append(refs, ref)
		}
		return &objectSetSpec{explicitRefs: refs}, nil
	}

	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("objectSet parameter %q must be an ObjectSet definition object or reference list", p.APIName)
	}
	if inner, has := m["objectSet"]; has {
		if innerMap, ok := inner.(map[string]any); ok {
			m = innerMap
		}
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("encode objectSet definition: %w", err)
	}
	var def objstore.ObjectSetDef
	if err := json.Unmarshal(raw, &def); err != nil {
		return nil, fmt.Errorf("invalid objectSet definition: %w", err)
	}
	if def.Base == nil && def.Filter == nil && def.Union == nil && def.Intersect == nil && def.Subtract == nil && def.SearchAround == nil {
		return nil, fmt.Errorf("objectSet definition must declare base, filter, union, intersect, subtract, or searchAround")
	}
	return &objectSetSpec{def: &def}, nil
}

// expandObjectSetParams expands every objectSet<T/@I> parameter in rp under the caller's live
// visibility (OpenFGA viewer, CBAC Markings, RestrictedView, and active CoW Scenario overlay),
// enforcing MaxActionObjectSetSize (400 ACTION_OBJECT_SET_LIMIT_EXCEEDED).
func (e *Engine) expandObjectSetParams(
	ctx context.Context,
	ont *spec.CompiledOntology,
	at *spec.ActionType,
	rp *resolvedParams,
	actor Actor,
) (map[string][]RefJSON, error) {
	if len(rp.objectSetSpecs) == 0 {
		return nil, nil
	}
	expandedAudit := make(map[string][]RefJSON, len(rp.objectSetSpecs))
	for _, name := range at.ParamOrder {
		specVal, ok := rp.objectSetSpecs[name]
		if !ok {
			continue
		}
		p := at.Parameters[name]
		refs, err := e.expandOneObjectSet(ctx, ont, p, specVal, actor)
		if err != nil {
			return nil, err
		}
		rp.objectSets[name] = refs
		snap := make([]RefJSON, len(refs))
		for i, r := range refs {
			snap[i] = RefJSON{Type: r.Type, PK: r.PK}
		}
		expandedAudit[name] = snap
	}
	return expandedAudit, nil
}

func (e *Engine) expandOneObjectSet(
	ctx context.Context,
	ont *spec.CompiledOntology,
	p *spec.ActionParam,
	specVal *objectSetSpec,
	actor Actor,
) ([]objstore.ObjectRef, error) {
	targetTypes := objectSetTargetTypes(ont, p)
	if len(targetTypes) == 0 {
		return nil, nil
	}

	if len(specVal.explicitRefs) > 0 {
		if len(specVal.explicitRefs) > MaxActionObjectSetSize {
			return nil, apperr.New(http.StatusBadRequest, "ACTION_OBJECT_SET_LIMIT_EXCEEDED",
				"objectSet parameter %q resolved %d objects (limit %d)", p.APIName, len(specVal.explicitRefs), MaxActionObjectSetSize)
		}
		seen := map[objstore.ObjectRef]bool{}
		var out []objstore.ObjectRef
		for _, r := range specVal.explicitRefs {
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
		return out, nil
	}

	def := specVal.def
	var matched []objstore.ObjectRef
	seen := map[objstore.ObjectRef]bool{}

	// Determine the subset of implementing types applicable to def.
	evalTypes := targetTypes
	if defBaseType := baseObjectTypeOfDef(def); defBaseType != "" {
		allowed := false
		for _, tt := range targetTypes {
			if tt == defBaseType {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, apperr.BadRequest("INVALID_PARAMETER",
				"objectSet parameter %q targets %s, which is not compatible with %s",
				p.APIName, defBaseType, p.Type.String())
		}
		evalTypes = []string{defBaseType}
	}

	loader := e.loader(ctx)
	for _, typ := range evalTypes {
		ot := ont.ObjectTypes[typ]
		if ot == nil {
			continue
		}
		if !authz.ObjectTypePermittedByMarkings(ot, actor.Markings) {
			continue
		}
		vis := e.visibleSet(ctx, actor, ot)
		where := extractWhereFromDef(def)
		token := ""
		for {
			rows, next, err := loader.Find(ctx, ont, typ, objstore.Filter{}, objstore.Page{Size: 500, Token: token})
			if err != nil {
				return nil, err
			}
			for _, obj := range rows {
				if obj == nil || obj.Deleted {
					continue
				}
				if !authz.SatisfiesMarkings(actor.Markings, obj.Markings) {
					continue
				}
				if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
					if rvOK, _, _, rerr := authz.MatchRestrictedView(ot, actor.ActorContext(), obj.Props); rerr != nil || !rvOK {
						continue
					}
				}
				if ot.Authz != nil {
					if vis != nil {
						if !vis.Has(obj.Ref.PK) {
							continue
						}
					} else {
						ok, aerr := e.allowed(ctx, actor, "viewer", authz.ObjectName(ctx, ot.Authz.FGAType, obj.Ref.PK))
						if aerr != nil {
							return nil, aerr
						}
						if !ok {
							continue
						}
					}
				}
				if where != nil {
					ok, werr := objstore.EvalWhere(ot, obj.Props, where)
					if werr != nil {
						return nil, apperr.BadRequest("INVALID_OBJECT_SET_FILTER", "objectSet filter failed: %v", werr)
					}
					if !ok {
						continue
					}
				}
				if !seen[obj.Ref] {
					seen[obj.Ref] = true
					matched = append(matched, obj.Ref)
					if len(matched) > MaxActionObjectSetSize {
						return nil, apperr.New(http.StatusBadRequest, "ACTION_OBJECT_SET_LIMIT_EXCEEDED",
							"objectSet parameter %q matched more than %d objects", p.APIName, MaxActionObjectSetSize)
					}
				}
			}
			if next == "" {
				break
			}
			token = next
		}
	}

	sort.Slice(matched, func(i, j int) bool { return matched[i].String() < matched[j].String() })
	return matched, nil
}

func objectSetTargetTypes(ont *spec.CompiledOntology, p *spec.ActionParam) []string {
	if p == nil {
		return nil
	}
	if p.Type.ObjectType != "" {
		return []string{p.Type.ObjectType}
	}
	if p.Type.Interface != "" {
		var out []string
		for name, ot := range ont.ObjectTypes {
			if ot != nil && ot.ImplementsInterface(p.Type.Interface) {
				out = append(out, name)
			}
		}
		sort.Strings(out)
		return out
	}
	return nil
}

func baseObjectTypeOfDef(def *objstore.ObjectSetDef) string {
	if def == nil {
		return ""
	}
	if def.Base != nil {
		return def.Base.ObjectType
	}
	if def.Filter != nil {
		return baseObjectTypeOfDef(&def.Filter.From)
	}
	return ""
}

func extractWhereFromDef(def *objstore.ObjectSetDef) *objstore.Where {
	if def == nil {
		return nil
	}
	if def.Filter != nil {
		inner := extractWhereFromDef(&def.Filter.From)
		if inner == nil {
			return def.Filter.Where
		}
		if def.Filter.Where == nil {
			return inner
		}
		return &objstore.Where{And: []objstore.Where{*inner, *def.Filter.Where}}
	}
	return nil
}
