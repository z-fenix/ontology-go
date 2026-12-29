package action

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// SystemReader reads what an action type declares in function.systemReader, as the service account named there and
// whatever the caller may see. A read is complete or it fails, and a failed one fails the action.
type SystemReader interface {
	// Get returns an object with the declared properties, or an error that wraps objstore.ErrNotFound if there is none.
	Get(ctx context.Context, ref objstore.ObjectRef) (*objstore.Object, error)
	// Find returns every object that matches f, with the declared properties.
	Find(ctx context.Context, typ string, f objstore.Filter) ([]*objstore.Object, error)
	// Fail makes the action fail because of a read that could not even begin. It returns err.
	Fail(err error) error
}

// SystemAccounts finds the service account that the functions of an ontology read as. The error wraps
// serviceprincipal.ErrNotActive or ErrNotGranted if they may not.
type SystemAccounts interface {
	ResolveGranted(ctx context.Context, ontology, principalID string) (*serviceprincipal.Profile, error)
}

// systemReader is the SystemReader of one function call.
type systemReader struct {
	e      *Engine
	ont    *spec.CompiledOntology
	at     *spec.ActionType
	loader ObjectLoader
	caller Actor

	mu     sync.Mutex
	as     *scopedReader // reads as the account; nil before the first read
	failed error         // the first read that failed
}

// failure returns why a read failed. A function could overlook it and decide on incomplete data.
func (s *systemReader) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

func (s *systemReader) Fail(err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ae *apperr.Error
	if !errors.As(err, &ae) {
		err = apperr.New(http.StatusUnprocessableEntity, "FUNCTION_READ_FAILED", "%v", err)
	}
	if s.failed == nil {
		s.failed = err
	}
	return err
}

func (s *systemReader) Get(ctx context.Context, ref objstore.ObjectRef) (*objstore.Object, error) {
	props, err := s.declared(ref.Type)
	if err != nil {
		return nil, s.Fail(err)
	}
	as, err := s.account(ctx)
	if err != nil {
		return nil, s.Fail(err)
	}
	event := audit.ReadAuditEvent{Operation: "GET", ObjectType: ref.Type, ObjectPK: ref.PK}
	byRelation, err := s.readable(as, ref.Type, props)
	if err != nil {
		return nil, s.refuse(ctx, as, event, err)
	}
	if err := as.count(1); err != nil {
		return nil, s.Fail(err)
	}
	found, err := s.loader.GetMany(unfiltered(ctx), s.ont, []objstore.ObjectRef{ref})
	if err != nil {
		return nil, s.Fail(err)
	}
	var objs []*objstore.Object
	if o := found[ref]; o != nil {
		if objs, err = s.reveal(ctx, as, props, byRelation, []*objstore.Object{o}); err != nil {
			return nil, s.refuse(ctx, as, event, err)
		}
	}
	if err := s.record(ctx, as, event, objs); err != nil {
		return nil, s.Fail(err)
	}
	if len(objs) == 0 {
		return nil, fmt.Errorf("%w: %s", objstore.ErrNotFound, ref)
	}
	return objs[0], nil
}

func (s *systemReader) Find(ctx context.Context, typ string, f objstore.Filter) ([]*objstore.Object, error) {
	props, err := s.declared(typ)
	if err != nil {
		return nil, s.Fail(err)
	}
	for _, name := range slices.Sorted(maps.Keys(f.Eq)) {
		err = errors.Join(err, s.filterable(typ, props, name))
	}
	for _, name := range slices.Sorted(maps.Keys(f.In)) {
		err = errors.Join(err, s.filterable(typ, props, name))
	}
	if err != nil {
		return nil, s.Fail(err)
	}
	as, err := s.account(ctx)
	if err != nil {
		return nil, s.Fail(err)
	}
	event := audit.ReadAuditEvent{Operation: "SEARCH", ObjectType: typ, QueryHash: audit.QueryHash(map[string]any{"eq": f.Eq, "in": f.In})}
	byRelation, err := s.readable(as, typ, props)
	if err != nil {
		return nil, s.refuse(ctx, as, event, err)
	}
	var objs []*objstore.Object
	for page := (objstore.Page{Size: findPageSize}); ; {
		found, next, err := s.loader.Find(unfiltered(ctx), s.ont, typ, f, page)
		if err != nil {
			return nil, s.Fail(err)
		}
		if err := as.count(len(found)); err != nil {
			return nil, s.Fail(err)
		}
		if objs = append(objs, found...); len(objs) > MaxFindResults {
			return nil, s.refuse(ctx, as, event, apperr.New(http.StatusUnprocessableEntity, "TOO_MANY_OBJECTS",
				"more than %d objects of type %s match; narrow the search", MaxFindResults, typ))
		}
		if next == "" {
			break
		}
		page.Token = next
	}
	if objs, err = s.reveal(ctx, as, props, byRelation, objs); err != nil {
		return nil, s.refuse(ctx, as, event, err)
	}
	if err := s.record(ctx, as, event, objs); err != nil {
		return nil, s.Fail(err)
	}
	return objs, nil
}

// unfiltered lets the store return what neither the caller nor the account may see, so that reveal notices it.
func unfiltered(ctx context.Context) context.Context {
	return objstore.WithoutRestrictedViewCompiler(objstore.WithoutCallerMarkings(ctx))
}

// declared returns the properties of typ that the function may read.
func (s *systemReader) declared(typ string) ([]string, error) {
	props, ok := s.at.Function.SystemReader.ObjectTypes[typ]
	if !ok {
		return nil, apperr.New(http.StatusUnprocessableEntity, "SYSTEM_READ_NOT_DECLARED",
			"function.systemReader of %s does not list object type %q", s.at.APIName, typ)
	}
	return props, nil
}

// filterable reports whether a search may use a property: one that is not declared could be found out by trying values.
func (s *systemReader) filterable(typ string, props []string, name string) error {
	if slices.Contains(props, name) || name == s.ont.ObjectTypes[typ].PrimaryKey {
		return nil
	}
	return apperr.New(http.StatusUnprocessableEntity, "SYSTEM_READ_NOT_DECLARED",
		"function.systemReader of %s does not list property %s.%s", s.at.APIName, typ, name)
}

// account returns the reader for the service account, whose rights are looked up at the first read of every call.
func (s *systemReader) account(ctx context.Context) (*scopedReader, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.as != nil {
		return s.as, nil
	}
	if s.e.SystemAccounts == nil || s.e.ReadAudit == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "IAM_UNAVAILABLE", "this service cannot read as a service account")
	}
	if err := s.published(ctx); err != nil {
		return nil, err
	}
	id := s.at.Function.SystemReader.PrincipalID
	p, err := s.e.SystemAccounts.ResolveGranted(ctx, s.ont.APIName, id)
	if errors.Is(err, serviceprincipal.ErrNotActive) || errors.Is(err, serviceprincipal.ErrNotGranted) {
		return nil, apperr.New(http.StatusForbidden, "SYSTEM_READ_NOT_GRANTED", "%s may not read as %q: %v", s.at.APIName, id, err)
	}
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "IAM_UNAVAILABLE", "cannot look up service account %q", id).Wrap(err)
	}
	s.as = &scopedReader{ont: s.ont, loader: s.loader, e: s.e, actor: Actor{
		ID: p.Username, OrgID: p.OrgID, Kind: ActorService, Groups: p.Groups, Roles: p.Roles, Clearance: p.Clearance,
		Markings: p.Markings, Email: p.Email, Department: p.Department, Attributes: p.Attributes,
	}}
	return s.as, nil
}

// published refuses function code and declarations that the caller chose instead of those in force on the main branch:
// a draft that nobody has reviewed, or an old version that allowed more.
func (s *systemReader) published(ctx context.Context) error {
	refuse := func(format string, args ...any) error {
		return apperr.New(http.StatusForbidden, "SYSTEM_READ_NOT_PUBLISHED", "%s may not read as a service account: %s", s.at.APIName, fmt.Sprintf(format, args...))
	}
	if branch := tenant.BranchFrom(ctx); branch != tenant.DefaultBranch {
		return refuse("branch %q is not the main branch", branch)
	}
	if v := tenant.FunctionVersionFrom(ctx); v != "" {
		return refuse("the request picks version %q of the function", v)
	}
	active, err := s.e.Ontologies.Active(ctx)
	if err != nil {
		return apperr.New(http.StatusServiceUnavailable, "ONTOLOGY_UNAVAILABLE", "no active ontology").Wrap(err)
	}
	fn, now := s.at.Function, active.ActionTypes[s.at.APIName]
	if now == nil || now.Function == nil || now.Function.Runtime != fn.Runtime || now.Function.Ref != fn.Ref || !now.Function.SystemReader.Covers(fn.SystemReader) {
		return refuse("version %d of the ontology allows more than the active version %d", s.ont.Version, active.Version)
	}
	return nil
}

func (s *systemReader) incomplete(as *scopedReader, what string) error {
	return apperr.New(http.StatusUnprocessableEntity, "SYSTEM_READ_INCOMPLETE",
		"service account %q may not see %s, which %s needs", as.actor.ID, what, s.at.APIName)
}

// readable fails if the account may not see typ or one of props at all, whether or not there are objects. It returns
// the properties that the account sees only on objects it has a certain relation to.
func (s *systemReader) readable(as *scopedReader, typ string, props []string) ([]*spec.Property, error) {
	ot := s.ont.ObjectTypes[typ]
	if !authz.ObjectTypePermittedByMarkings(ot, as.actor.Markings) {
		return nil, s.incomplete(as, "object type "+typ)
	}
	clearance := s.e.Clearances.LevelFor(as.actor.Groups, as.actor.Clearance)
	var byRelation []*spec.Property
	for _, name := range props {
		p := ot.Properties[name]
		if !authz.PropertyPermittedByMarkings(p, as.actor.Markings) {
			return nil, s.incomplete(as, "property "+typ+"."+name)
		}
		if authz.NeedsRedaction(p, clearance) {
			if p.VisibleToRelation == "" || ot.Authz == nil {
				return nil, s.incomplete(as, "property "+typ+"."+name)
			}
			byRelation = append(byRelation, p)
		}
	}
	return byRelation, nil
}

// reveal reduces objs to props. It fails if there is anything among them that the account may not see: the function
// would take a part for the whole.
func (s *systemReader) reveal(ctx context.Context, as *scopedReader, props []string, byRelation []*spec.Property, objs []*objstore.Object) ([]*objstore.Object, error) {
	if len(objs) == 0 {
		return objs, nil
	}
	ot := s.ont.ObjectTypes[objs[0].Ref.Type]
	set := s.e.visibleSet(ctx, as.actor, ot)
	out := make([]*objstore.Object, 0, len(objs))
	for _, o := range objs {
		if ok, err := as.found(ctx, ot, set, o); err != nil {
			return nil, err
		} else if !ok {
			return nil, s.incomplete(as, "every matching object of type "+ot.APIName)
		}
		for _, p := range byRelation {
			if ok, err := s.e.allowed(ctx, as.actor, p.VisibleToRelation, authz.ObjectName(ctx, ot.Authz.FGAType, o.Ref.PK)); err != nil {
				return nil, err
			} else if !ok {
				return nil, s.incomplete(as, "property "+ot.APIName+"."+p.APIName+" of every matching object")
			}
		}
		kept := make(map[string]any, len(props))
		for _, name := range props {
			if v, ok := o.Props[name]; ok {
				kept[name] = v
			}
		}
		out = append(out, &objstore.Object{Ref: o.Ref, Version: o.Version, Props: kept})
	}
	return out, nil
}

// record writes a read to the audit log. Without the record there is no read.
func (s *systemReader) record(ctx context.Context, as *scopedReader, event audit.ReadAuditEvent, objs []*objstore.Object) error {
	event.Outcome, event.ReturnedCount = "ALLOWED", len(objs)
	for _, o := range objs[:min(len(objs), audit.MaxSamplePKs)] {
		event.SamplePKs = append(event.SamplePKs, o.Ref.PK)
	}
	if err := s.write(ctx, as, event); err != nil {
		return apperr.New(http.StatusServiceUnavailable, "READ_AUDIT_UNAVAILABLE", "the read could not be recorded").Wrap(err)
	}
	return nil
}

// refuse records a read that failed and returns err.
func (s *systemReader) refuse(ctx context.Context, as *scopedReader, event audit.ReadAuditEvent, err error) error {
	event.Outcome, event.Metadata = "DENIED", map[string]any{"error": err.Error()}
	if werr := s.write(ctx, as, event); werr != nil {
		slog.WarnContext(ctx, "refused system read not recorded", "action", s.at.APIName, "err", werr)
	}
	return s.Fail(err)
}

func (s *systemReader) write(ctx context.Context, as *scopedReader, event audit.ReadAuditEvent) error {
	ot := s.ont.ObjectTypes[event.ObjectType]
	props := s.at.Function.SystemReader.ObjectTypes[event.ObjectType]
	event.OrgID, event.Ontology, event.Channel = tenant.OrgFrom(ctx), s.ont.APIName, audit.ChannelFunctionSystemRead
	event.Actor, event.ActorRoles = as.actor.ID, as.actor.Roles
	event.Markings = ot.Markings
	for _, name := range props {
		p := ot.Properties[name]
		event.Markings = authz.UnionMarkings(event.Markings, p.Markings)
		if event.Sensitivity == "" || authz.NeedsRedaction(p, spec.Sensitivity(event.Sensitivity)) {
			event.Sensitivity = string(p.Sensitivity)
		}
	}
	meta := map[string]any{
		"actionType": s.at.APIName, "function": s.at.Function.Ref, "properties": props, "ontologyVersion": s.ont.Version,
		"requestedBy": s.caller.ID, "requesterKind": string(s.caller.Kind),
	}
	if s.caller.OnBehalfOf != "" {
		meta["requestedOnBehalfOf"] = s.caller.OnBehalfOf
	}
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		meta["scenarioId"] = ov.ScenarioID
	}
	maps.Copy(meta, event.Metadata)
	event.Metadata = meta
	_, err := s.e.ReadAudit.RecordRead(ctx, event)
	return err
}
