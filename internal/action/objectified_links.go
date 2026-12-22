package action

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// resolveObjectifiedLinkEdits translates OpLink / OpUpdateLink / OpUnlink edits targeting a
// viaObjectType (objectified) LinkType into concrete OpCreate / OpModify / OpDelete edits on the
// backing intermediary ObjectType BEFORE auto-ID generation and post-edit validation.
// This ensures intermediary objects inherit full PK strategies, markings, OpenFGA/RestrictedView
// checks, CoW Scenario overlays, history, outbox events, and Action Undo cleanly.
func (e *Engine) resolveObjectifiedLinkEdits(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType,
	edits []objstore.Edit, objs map[objstore.ObjectRef]*objstore.Object, actor Actor) error {

	loader := e.loader(ctx)
	for i := range edits {
		ed := &edits[i]
		if ed.Op != objstore.OpLink && ed.Op != objstore.OpUpdateLink && ed.Op != objstore.OpUnlink {
			continue
		}
		lt := ont.LinkTypes[ed.LinkType]
		if lt == nil || lt.ViaObjectType == nil {
			continue
		}
		via := lt.ViaObjectType
		midOT := ont.ObjectTypes[via.ObjectType]
		if midOT == nil {
			return apperr.New(http.StatusUnprocessableEntity, "EDIT_VALIDATION_FAILED",
				"objectified link %q references unknown object type %q", lt.APIName, via.ObjectType)
		}
		if ed.Ref.Type != lt.From.ObjectType || ed.Target.Type != lt.To.ObjectType {
			return apperr.New(http.StatusUnprocessableEntity, "EDIT_VALIDATION_FAILED",
				"link %s connects %s -> %s, got %s -> %s",
				lt.APIName, lt.From.ObjectType, lt.To.ObjectType, ed.Ref.Type, ed.Target.Type)
		}
		fromVal, err := coerce(midOT.Properties[via.FromProperty].Type.Base, ed.Ref.PK)
		if err != nil {
			return apperr.New(http.StatusUnprocessableEntity, "EDIT_VALIDATION_FAILED",
				"link %s.%s: %v", lt.APIName, via.FromProperty, err)
		}
		toVal, err := coerce(midOT.Properties[via.ToProperty].Type.Base, ed.Target.PK)
		if err != nil {
			return apperr.New(http.StatusUnprocessableEntity, "EDIT_VALIDATION_FAILED",
				"link %s.%s: %v", lt.APIName, via.ToProperty, err)
		}

		switch ed.Op {
		case objstore.OpLink:
			// Verify both endpoints exist and are visible.
			missing := []objstore.ObjectRef{}
			for _, ref := range []objstore.ObjectRef{ed.Ref, ed.Target} {
				if objs[ref] == nil {
					missing = append(missing, ref)
				}
			}
			if len(missing) > 0 {
				found, err := loader.GetMany(ctx, ont, missing)
				if err != nil {
					return err
				}
				for _, ref := range missing {
					if found[ref] == nil {
						return apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref)
					}
				}
			}
			changes := make(map[string]any, len(ed.Changes)+3)
			for k, v := range ed.Changes {
				changes[k] = v
			}
			changes[via.FromProperty] = fromVal
			changes[via.ToProperty] = toVal

			pkStr := ""
			if pv, ok := changes[midOT.PrimaryKey]; ok && pv != nil {
				pkStr = fmtPK(pv)
			}
			if isAutoSentinel(pkStr) {
				if midOT.PrimaryKeyStrategy.IsAuto() {
					pkStr = idgen.AutoSentinel
				} else {
					pkProp := midOT.Properties[midOT.PrimaryKey]
					if pkProp != nil && pkProp.Type.Base == spec.TUUID {
						pkStr = uuid.NewString()
					} else {
						pkStr = ed.Ref.PK + ":" + ed.Target.PK
					}
					pkCoerced, cerr := coerce(pkProp.Type.Base, pkStr)
					if cerr != nil {
						return apperr.New(http.StatusUnprocessableEntity, "EDIT_VALIDATION_FAILED",
							"cannot synthesize primary key %s.%s for objectified link %s: %v", midOT.APIName, midOT.PrimaryKey, lt.APIName, cerr)
					}
					changes[midOT.PrimaryKey] = pkCoerced
				}
			}
			edits[i] = objstore.Edit{
				Op:          objstore.OpCreate,
				Ref:         objstore.ObjectRef{Type: midOT.APIName, PK: pkStr},
				Changes:     changes,
				Markings:    ed.Markings,
				SetMarkings: ed.SetMarkings,
			}

		case objstore.OpUpdateLink, objstore.OpUnlink:
			candidates, _, err := loader.Find(ctx, ont, midOT.APIName, objstore.Filter{
				Eq: map[string]any{
					via.FromProperty: fromVal,
					via.ToProperty:   toVal,
				},
			}, objstore.Page{Size: 10})
			if err != nil {
				return err
			}
			var targetMid *objstore.Object
			for _, cand := range candidates {
				if cand == nil {
					continue
				}
				if !authz.ObjectTypePermittedByMarkings(midOT, actor.Markings) || !authz.SatisfiesMarkings(actor.Markings, cand.Markings) {
					continue
				}
				if midOT.RestrictedView != nil && len(midOT.RestrictedView.Rules) > 0 {
					if rvOK, _, _, rerr := authz.MatchRestrictedView(midOT, actor.ActorContext(), cand.Props); rerr != nil || !rvOK {
						continue
					}
				}
				if midOT.Authz != nil {
					allowed, aerr := e.allowed(ctx, actor, "viewer", authz.ObjectName(ctx, midOT.Authz.FGAType, cand.Ref.PK))
					if aerr != nil {
						return aerr
					}
					if !allowed {
						continue
					}
				}
				targetMid = cand
				break
			}
			if targetMid == nil {
				return apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND",
					"link %s %s -> %s not found", lt.APIName, ed.Ref, ed.Target)
			}
			objs[targetMid.Ref] = targetMid
			if ed.Op == objstore.OpUpdateLink {
				if len(ed.Changes) == 0 {
					return apperr.New(http.StatusUnprocessableEntity, "EDIT_VALIDATION_FAILED",
						"UPDATE_LINK on %s requires at least one property change", lt.APIName)
				}
				edits[i] = objstore.Edit{
					Op:              objstore.OpModify,
					Ref:             targetMid.Ref,
					ExpectedVersion: targetMid.Version,
					Changes:         ed.Changes,
					Markings:        ed.Markings,
					SetMarkings:     ed.SetMarkings,
				}
			} else {
				edits[i] = objstore.Edit{
					Op:              objstore.OpDelete,
					Ref:             targetMid.Ref,
					ExpectedVersion: targetMid.Version,
				}
			}
		}
		_ = fmt.Sprint // keep fmt if needed
	}
	return nil
}
