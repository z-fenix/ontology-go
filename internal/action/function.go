package action

import (
	"context"
	"fmt"
	"sync"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// MaxFunctionReads bounds the objects one function invocation may read (Spec §7.7).
const MaxFunctionReads = 100000

// MaxFindResults bounds the objects one search of a function returns.
const MaxFindResults = 10000

const (
	findPageSize = 1000 // objects loaded at a time
	findProbe    = 1000 // objects examined beyond the limit of a search to rule out that another one is visible
)

// Reader is the read-only, permission-scoped view of the ontology a function receives.
type Reader interface {
	Get(ctx context.Context, ref objstore.ObjectRef) (*objstore.Object, error)
	// Find returns the first limit visible objects matching f. more says that there are others, or that this could not
	// be ruled out.
	Find(ctx context.Context, typ string, f objstore.Filter, limit int) (objs []*objstore.Object, more bool, err error)
}

// FuncInput is passed to a Go function implementation.
type FuncInput struct {
	Params  map[string]any                // primitive parameters
	Objects map[string]*objstore.Object   // objectRef parameters, loaded
	Lists   map[string][]*objstore.Object // objectRefList parameters, loaded
	Reader  Reader
	// SystemReader reads as the service account of the action type's function.systemReader; nil without one.
	SystemReader SystemReader
	Actor        Actor
}

// Func returns the edits an action should make. It must not write anything itself.
// All Go, TypeScript, and Python functions run out-of-process via RemoteRuntime.
type Func func(ctx context.Context, in FuncInput) ([]objstore.Edit, error)

type scopedReader struct {
	ont    *spec.CompiledOntology
	loader ObjectLoader
	e      *Engine
	actor  Actor
	mu     sync.Mutex
	reads  int
}

func (r *scopedReader) count(n int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads += n
	if r.reads > MaxFunctionReads {
		return fmt.Errorf("function exceeded the read limit of %d objects", MaxFunctionReads)
	}
	return nil
}

func (r *scopedReader) visible(ctx context.Context, o *objstore.Object) (bool, error) {
	ot := r.ont.ObjectTypes[o.Ref.Type]
	if ot == nil {
		return true, nil
	}
	if !r.permitted(ot, o) {
		return false, nil
	}
	if ot.Authz == nil {
		return true, nil
	}
	return r.e.allowed(ctx, r.actor, "viewer", authz.ObjectName(ctx, ot.Authz.FGAType, o.Ref.PK))
}

// permitted reports whether markings and the Restricted View let the actor see o.
func (r *scopedReader) permitted(ot *spec.ObjectType, o *objstore.Object) bool {
	if !authz.ObjectTypePermittedByMarkings(ot, r.actor.Markings) || !authz.SatisfiesMarkings(r.actor.Markings, o.Markings) {
		return false
	}
	if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
		if rvOK, _, _, rerr := authz.MatchRestrictedView(ot, r.actor.ActorContext(), o.Props); rerr != nil || !rvOK {
			return false
		}
	}
	return true
}

func (r *scopedReader) redactCopy(ctx context.Context, o *objstore.Object) *objstore.Object {
	if o == nil || r.e == nil || r.ont == nil {
		return o
	}
	return r.e.redactObjectForActor(ctx, r.ont, r.actor, o)
}

func (r *scopedReader) Get(ctx context.Context, ref objstore.ObjectRef) (*objstore.Object, error) {
	if err := r.count(1); err != nil {
		return nil, err
	}
	found, err := r.loader.GetMany(ctx, r.ont, []objstore.ObjectRef{ref})
	if err != nil {
		return nil, err
	}
	o, ok := found[ref]
	if !ok {
		return nil, fmt.Errorf("%w: %s", objstore.ErrNotFound, ref)
	}
	if ok, err := r.visible(ctx, o); err != nil {
		return nil, err
	} else if !ok {
		return nil, fmt.Errorf("%w: %s", objstore.ErrNotFound, ref) // invisible == absent
	}
	return r.redactCopy(ctx, o), nil
}

func (r *scopedReader) Find(ctx context.Context, typ string, f objstore.Filter, limit int) ([]*objstore.Object, bool, error) {
	ot := r.ont.ObjectTypes[typ]
	if ot == nil {
		return nil, false, fmt.Errorf("%w: object type %q", objstore.ErrUnknownType, typ)
	}
	out := []*objstore.Object{}
	if !authz.ObjectTypePermittedByMarkings(ot, r.actor.Markings) {
		return out, false, nil
	}
	set := r.e.visibleSet(ctx, r.actor, ot)
	page := objstore.Page{Size: min(limit+1, findPageSize)}
	probed := 0
	for {
		objs, next, err := r.loader.Find(ctx, r.ont, typ, f, page)
		if err != nil {
			return nil, false, err
		}
		for _, o := range objs {
			if len(out) == limit {
				if probed++; probed > findProbe {
					return out, true, nil
				}
			} else if err := r.count(1); err != nil {
				return nil, false, err
			}
			ok, err := r.found(ctx, ot, set, o)
			if err != nil {
				return nil, false, err
			}
			if !ok {
				continue
			}
			if len(out) == limit {
				return out, true, nil
			}
			out = append(out, r.redactCopy(ctx, o))
		}
		if next == "" {
			return out, false, nil
		}
		page = objstore.Page{Size: findPageSize, Token: next}
	}
}

// found reports whether the actor may see an object that a search came across. set is the actor's complete visible set
// for ot, or nil when there is none.
func (r *scopedReader) found(ctx context.Context, ot *spec.ObjectType, set *authz.Visible, o *objstore.Object) (bool, error) {
	if set != nil && !set.Has(o.Ref.PK) {
		return false, nil
	}
	if set == nil {
		return r.visible(ctx, o)
	}
	return r.permitted(ot, o), nil
}

// redactObjectForActor returns a shallow-cloned object with properties above actor's clearance
// (or gated by an unsatisfied visibleToRelation) removed before passing into Go or remote functions.
func (e *Engine) redactObjectForActor(ctx context.Context, ont *spec.CompiledOntology, actor Actor, o *objstore.Object) *objstore.Object {
	if o == nil || ont == nil {
		return o
	}
	ot := ont.ObjectTypes[o.Ref.Type]
	if ot == nil {
		return o
	}
	clearance := e.Clearances.LevelFor(actor.Groups, actor.Clearance)
	var extraAllowed map[string]bool
	if ot.Authz != nil {
		for _, p := range ot.Properties {
			if p.VisibleToRelation == "" || !authz.NeedsRedaction(p, clearance) {
				continue
			}
			if extraAllowed == nil {
				extraAllowed = map[string]bool{}
			}
			if ok, err := e.allowed(ctx, actor, p.VisibleToRelation, authz.ObjectName(ctx, ot.Authz.FGAType, o.Ref.PK)); err == nil && ok {
				extraAllowed[p.APIName] = true
			}
		}
	}
	kept, _ := authz.RedactWithMarkings(ot, o.Props, clearance, actor.Markings, extraAllowed)
	cp := *o
	cp.Props = kept
	return &cp
}
