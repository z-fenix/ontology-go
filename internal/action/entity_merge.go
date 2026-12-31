package action

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const maxMergeSources = 20

// notAnAction stands for a merge where the name of an action is expected. No action can have this name.
const notAnAction = "(merge)"

// MergeObjectsRequest requests an atomic governed master-data entity merge.
type MergeObjectsRequest struct {
	TargetPK         string            `json:"targetPk"`
	SourcePKs        []string          `json:"sourcePks"`
	FieldResolutions map[string]any    `json:"fieldResolutions,omitempty"`
	FieldWinners     map[string]string `json:"fieldWinners,omitempty"` // property -> winning PK (for opaque Cipher or whole-object selection)
	Reason           string            `json:"reason"`
	ScenarioID       string            `json:"-"` // the sandbox of the caller; a merge is refused in one
}

// UnmergeObjectsRequest reverses an active entity merge with optimistic locking.
type UnmergeObjectsRequest struct {
	Reason string `json:"reason,omitempty"`
	Force  bool   `json:"force,omitempty"`

	ScenarioID string `json:"-"` // the sandbox of the caller; an unmerge is refused in one
}

// EntityMerge is what a caller gets to know of a merge. The ledger holds more, to be able to reverse it: the objects
// as they were, also the properties and markings that the caller may not see.
type EntityMerge struct {
	ID                 string                        `json:"id"`
	OrgID              string                        `json:"orgId"`
	Ontology           string                        `json:"ontology"`
	ObjectType         string                        `json:"objectType"`
	TargetPK           string                        `json:"targetPk"`
	SourcePKs          []string                      `json:"sourcePks"`
	ErasedPKs          []string                      `json:"erasedPks,omitempty"` // physically erased since; such a merge cannot be undone
	Status             string                        `json:"status"`              // ACTIVE | UNMERGED
	TargetAfterVersion int64                         `json:"targetAfterVersion"`
	MigratedLinks      []objstore.MigratedLinkRecord `json:"migratedLinks,omitempty"` // those between objects that the caller sees, without properties
	Actor              string                        `json:"actor"`
	Reason             string                        `json:"reason"`
	MergedAt           time.Time                     `json:"mergedAt"`
	UnmergedAt         *time.Time                    `json:"unmergedAt,omitempty"`
	UnmergedBy         string                        `json:"unmergedBy,omitempty"`
	UnmergeReason      string                        `json:"unmergeReason,omitempty"`
}

// EntityMerger executes governed master-data merge, ledger listing, and optimistic-locked unmerge.
type EntityMerger interface {
	ListMerges(ctx context.Context, actor Actor, ontology, objectType, status string, limit int) ([]EntityMerge, error)
	MergeObjects(ctx context.Context, actor Actor, ontology, objectType string, req MergeObjectsRequest) (*EntityMerge, error)
	UnmergeObjects(ctx context.Context, actor Actor, ontology, mergeID string, req UnmergeObjectsRequest) (*EntityMerge, error)
}

// PGEntityMerger implements EntityMerger on PostgreSQL 19 with OpenFGA, RestrictedView, WritePolicy, and Markings enforcement.
type PGEntityMerger struct {
	Pool       *pgxpool.Pool
	Ontologies OntologySource
	Store      *objstore.Store
	Authz      authz.Authorizer
	Visible    *authz.VisibleSets // optional
	Clearances authz.Clearances
	// AuditGroups may read every merge, but not reverse them.
	AuditGroups []string
}

// isAdmin reports whether the actor may reverse the merges of others, and force it.
func (m *PGEntityMerger) isAdmin(a Actor) bool {
	for _, r := range a.Roles {
		if r == "sys_admin" || r == "platform_admin" || r == "org_admin" {
			return true
		}
	}
	for _, g := range a.Groups {
		if g == "sys_admin" || g == "platform_admin" {
			return true
		}
	}
	return false
}

func (m *PGEntityMerger) isAuditor(a Actor) bool {
	return slices.ContainsFunc(a.Groups, func(g string) bool { return slices.Contains(m.AuditGroups, g) })
}

// isMerger reports whether the merge was done by the actor; by the user it acts for if it is an agent, because an
// agent that acts for somebody else has not got the permissions of that user.
func isMerger(a Actor, rec *objstore.MergeLedgerRecord) bool {
	user, ok := permissionsOf(a)
	return ok && rec.Actor == user
}

// requireMain refuses a merge or unmerge in a branch or a sandbox: it would change the objects on main.
func requireMain(ctx context.Context, scenarioID string) error {
	branch, scenarioID := tenant.BranchFrom(ctx), strings.TrimSpace(scenarioID)
	if branch == tenant.DefaultBranch && scenarioID == "" {
		return nil
	}
	details := map[string]any{"branch": branch}
	if scenarioID != "" {
		details["scenarioId"] = scenarioID
	}
	return apperr.Conflict("MERGE_REQUIRES_MAIN", "objects can only be merged or unmerged on the main branch, outside of a sandbox").WithDetails(details)
}

func (m *PGEntityMerger) actorContext(a Actor) authz.ActorContext {
	id := a.ID
	if a.OnBehalfOf != "" {
		id = a.OnBehalfOf
	}
	return authz.ActorContext{
		ID:         id,
		OrgID:      a.OrgID,
		Email:      a.Email,
		Department: a.Department,
		Groups:     a.Groups,
		Roles:      a.Roles,
		Attributes: a.Attributes,
	}
}

// passesPolicies checks markings, PBAC purpose binding, and the restricted view, which is all but the relations in OpenFGA.
func (m *PGEntityMerger) passesPolicies(a Actor, ot *spec.ObjectType, o *objstore.Object) (bool, error) {
	if !authz.ObjectTypePermittedByMarkings(ot, a.Markings) || !authz.SatisfiesMarkings(a.Markings, o.Markings) {
		return false, nil
	}
	if ok, _ := authz.ObjectTypePermittedByPurpose(ot, a.AuthorizedPurposesForOntology("")); !ok {
		return false, nil
	}
	if ot.RestrictedView == nil || len(ot.RestrictedView.Rules) == 0 {
		return true, nil
	}
	ok, _, _, err := authz.MatchRestrictedView(ot, m.actorContext(a), o.Props)
	if err != nil {
		return false, apperr.New(http.StatusInternalServerError, "RESTRICTED_VIEW_ERROR", "%v", err)
	}
	return ok, nil
}

// holds checks a relation of the actor to an object, as if the relationships extra existed as well.
func (m *PGEntityMerger) holds(ctx context.Context, a Actor, relation string, ot *spec.ObjectType, pk string, extra []authz.Tuple) (bool, error) {
	user, ok := permissionsOf(a)
	if !ok {
		return false, nil
	}
	ok, err := authz.CheckWith(ctx, m.Authz, authz.UserName(ctx, user), relation, authz.ObjectName(ctx, ot.Authz.FGAType, pk), extra)
	if err != nil {
		return false, apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "authorization check failed: %v", err)
	}
	return ok, nil
}

func (m *PGEntityMerger) canSee(ctx context.Context, a Actor, ot *spec.ObjectType, o *objstore.Object, extra []authz.Tuple) (bool, error) {
	if ok, err := m.passesPolicies(a, ot, o); err != nil || !ok {
		return false, err
	}
	if ot.Authz == nil || m.Authz == nil {
		return true, nil
	}
	return m.holds(ctx, a, "viewer", ot, o.Ref.PK, extra)
}

// canSeeField reports whether the actor sees the value of p on the object pk, which it can see.
func (m *PGEntityMerger) canSeeField(ctx context.Context, a Actor, ot *spec.ObjectType, p *spec.Property, pk string) (bool, error) {
	if !authz.PropertyPermittedByMarkings(p, a.Markings) {
		return false, nil
	}
	if !authz.PropertyPermittedByPurpose(p, a.AuthorizedPurposesForOntology("")) {
		return false, nil
	}
	if !authz.NeedsRedaction(p, m.Clearances.LevelFor(a.Groups, a.Clearance)) {
		return true, nil
	}
	if p.VisibleToRelation == "" || ot.Authz == nil || m.Authz == nil {
		return false, nil
	}
	return m.holds(ctx, a, p.VisibleToRelation, ot, pk, nil)
}

// refuseHiddenFields refuses to resolve fields whose value the actor does not see on each of the objects: it would
// overwrite a value without knowing it, or with the null that stands for a hidden one.
func (m *PGEntityMerger) refuseHiddenFields(ctx context.Context, a Actor, ot *spec.ObjectType, resolutions map[string]any, objs []*objstore.Object) error {
	var hidden, marks []string
	for name := range resolutions {
		p := ot.Properties[name]
		if p == nil {
			continue // refused as unknown later
		}
		for _, o := range objs {
			ok, err := m.canSeeField(ctx, a, ot, p, o.Ref.PK)
			if err != nil {
				return err
			}
			if !ok {
				hidden = append(hidden, name)
				marks = append(marks, authz.MissingMarkings(a.Markings, p.Markings)...)
				break
			}
		}
	}
	if len(hidden) == 0 {
		return nil
	}
	sort.Strings(hidden)
	details := map[string]any{"objectType": ot.APIName, "fields": hidden}
	if len(marks) > 0 {
		details["missingMarkings"] = authz.NormalizeMarkings(marks)
	}
	return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED", "fieldResolutions may not contain fields of %s that the caller cannot see: %s",
		ot.APIName, strings.Join(hidden, ", ")).WithDetails(details)
}

// checkWritePolicy checks one change of an object of type ot, whose properties are props.
func (m *PGEntityMerger) checkWritePolicy(a Actor, ot *spec.ObjectType, op, pk string, props map[string]any) error {
	allowed, _, failedExpr, err := authz.MatchWritePolicy(ot, op, m.actorContext(a), props)
	if err != nil {
		return apperr.New(http.StatusInternalServerError, "WRITE_POLICY_ERROR", "%v", err)
	}
	if !allowed {
		return apperr.New(http.StatusForbidden, "WRITE_POLICY_DENIED", "write policy denied %s of %s/%s: %s", op, ot.APIName, pk, failedExpr)
	}
	return nil
}

// checkMergedState refuses to resolve the state of the kept object to one that the state machine does not lead to from
// its current state. A merge is not an action, so transitions that are reserved for certain actions are not open to it.
func checkMergedState(ot *spec.ObjectType, pk string, before, after map[string]any) error {
	sm := ot.StateMachine
	if sm == nil {
		return nil
	}
	from, to := formatStateVal(before[sm.Property]), formatStateVal(after[sm.Property])
	ok, allowed := sm.ValidateTransition(from, to, notAnAction)
	if ok {
		return nil
	}
	if allowed == nil {
		allowed = []string{}
	}
	return apperr.New(http.StatusConflict, "INVALID_STATE_TRANSITION", "a merge may not change %s of %s/%s from %q to %q", sm.Property, ot.APIName, pk, from, to).
		WithDetails(map[string]any{
			"objectType":     ot.APIName,
			"primaryKey":     pk,
			"property":       sm.Property,
			"from":           from,
			"to":             to,
			"allowedTargets": allowed,
		})
}

// authorizeUnmerge lets the merger and administrators reverse a merge if they may see and write all its objects. To
// anybody who may not see them the merge does not exist.
func (m *PGEntityMerger) authorizeUnmerge(ctx context.Context, a Actor, ont *spec.CompiledOntology, plan objstore.EntityUnmergePlan) error {
	unknown := fmt.Errorf("%w: merge %s", objstore.ErrNotFound, plan.Merge.ID)
	ot := ont.ObjectTypes[plan.Merge.ObjectType]
	if ot == nil || !m.isAdmin(a) && !isMerger(a, plan.Merge) {
		return unknown
	}
	if ok, _ := authz.ObjectTypePermittedByPurpose(ot, a.AuthorizedPurposesForOntology(plan.Merge.Ontology)); !ok {
		return apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED",
			"object type %q requires an authorized compliance purpose header (%s)", ot.APIName, auth.HeaderPurpose).
			WithDetails(map[string]any{
				"objectType":      ot.APIName,
				"allowedPurposes": ot.AllowedPurposes,
			})
	}
	// Nothing is left of an erased object that the permissions could be checked against.
	erased := func(o *objstore.Object) bool { return slices.Contains(plan.Merge.ErasedPKs, o.Ref.PK) }
	if !erased(plan.Target) {
		if ok, err := m.canSee(ctx, a, ot, plan.Target, nil); err != nil {
			return err
		} else if !ok {
			return unknown
		}
	}
	for _, o := range plan.Sources {
		if erased(o) {
			continue
		}
		// OpenFGA has lost the relationships that are derived from the object when it was merged away.
		derived := authz.DesiredTuples(ctx, ont, ot, o.Ref.PK, o.Props, false)
		if ok, err := m.canSee(ctx, a, ot, o, derived); err != nil {
			return err
		} else if !ok {
			return unknown
		}
	}
	if len(plan.Merge.ErasedPKs) > 0 {
		return fmt.Errorf("%w: cannot unmerge because %s/%s was physically erased", objstore.ErrObjectPhysicallyErased, ot.APIName, plan.Merge.ErasedPKs[0])
	}
	for _, props := range []map[string]any{plan.Target.Props, plan.TargetAfter} {
		if err := m.checkWritePolicy(a, ot, "MODIFY", plan.Target.Ref.PK, props); err != nil {
			return err
		}
	}
	for _, o := range plan.Sources {
		if err := m.checkWritePolicy(a, ot, "CREATE", o.Ref.PK, o.Props); err != nil {
			return err
		}
	}
	return nil
}

// visibleObjects returns which of refs exist and are visible to the actor.
func (m *PGEntityMerger) visibleObjects(ctx context.Context, a Actor, ont *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]bool, error) {
	out := map[objstore.ObjectRef]bool{}
	user, ok := permissionsOf(a)
	if !ok || len(refs) == 0 {
		return out, nil
	}
	found, err := m.Store.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, err
	}
	check := map[string][]string{} // primary keys by object type
	for ref, o := range found {
		ot := ont.ObjectTypes[ref.Type]
		if ok, err := m.passesPolicies(a, ot, o); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		if ot.Authz == nil || m.Authz == nil {
			out[ref] = true
			continue
		}
		check[ref.Type] = append(check[ref.Type], ref.PK)
	}
	for typ, pks := range check {
		allowed, err := authz.BatchAllowed(ctx, m.Authz, m.Visible, []string{authz.UserName(ctx, user)}, "viewer", ont.ObjectTypes[typ].Authz.FGAType, pks)
		if err != nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "authorization check failed: %v", err)
		}
		for _, pk := range pks {
			if allowed[pk] {
				out[objstore.ObjectRef{Type: typ, PK: pk}] = true
			}
		}
	}
	return out, nil
}

// linkedObjects returns the objects that a migrated link names besides those of the merge itself, and false if its
// types no longer exist.
func linkedObjects(ont *spec.CompiledOntology, rec *objstore.MergeLedgerRecord, l objstore.MigratedLinkRecord) ([]objstore.ObjectRef, bool) {
	refs := []objstore.ObjectRef{{Type: l.HolderType, PK: l.HolderPK}}
	if l.Kind == "M2M" {
		lt := ont.LinkTypes[l.LinkType]
		if lt == nil {
			return nil, false
		}
		refs = []objstore.ObjectRef{{Type: lt.From.ObjectType, PK: l.OldFrom}, {Type: lt.To.ObjectType, PK: l.OldTo}}
	}
	var out []objstore.ObjectRef
	for _, ref := range refs {
		if ont.ObjectTypes[ref.Type] == nil {
			return nil, false
		}
		if ref.Type != rec.ObjectType || ref.PK != rec.TargetPK && !slices.Contains(rec.SourcePKs, ref.PK) {
			out = append(out, ref)
		}
	}
	return out, true
}

// visibleLinks returns the migrated links of each record that the actor may know of.
func (m *PGEntityMerger) visibleLinks(ctx context.Context, a Actor, ont *spec.CompiledOntology, recs []objstore.MergeLedgerRecord) ([][]objstore.MigratedLinkRecord, error) {
	var refs []objstore.ObjectRef
	for i := range recs {
		for _, l := range recs[i].MigratedLinks {
			linked, _ := linkedObjects(ont, &recs[i], l)
			refs = append(refs, linked...)
		}
	}
	visible, err := m.visibleObjects(ctx, a, ont, refs)
	if err != nil {
		return nil, err
	}
	out := make([][]objstore.MigratedLinkRecord, len(recs))
	for i := range recs {
		for _, l := range recs[i].MigratedLinks {
			linked, ok := linkedObjects(ont, &recs[i], l)
			if !ok || slices.ContainsFunc(linked, func(ref objstore.ObjectRef) bool { return !visible[ref] }) {
				continue
			}
			if l.Kind != "M2M" { // the link is a property of the holder
				holder := ont.ObjectTypes[l.HolderType]
				if p := holder.Properties[l.FKProperty]; p == nil {
					continue
				} else if ok, err := m.canSeeField(ctx, a, holder, p, l.HolderPK); err != nil {
					return nil, err
				} else if !ok {
					continue
				}
			}
			l.EdgeProps = nil
			out[i] = append(out[i], l)
		}
	}
	return out, nil
}

func entityMerge(rec *objstore.MergeLedgerRecord, links []objstore.MigratedLinkRecord) EntityMerge {
	return EntityMerge{
		ID: rec.ID, OrgID: rec.OrgID, Ontology: rec.Ontology, ObjectType: rec.ObjectType, TargetPK: rec.TargetPK, SourcePKs: rec.SourcePKs, ErasedPKs: rec.ErasedPKs,
		Status: rec.Status, TargetAfterVersion: rec.TargetAfterVersion, MigratedLinks: links, Actor: rec.Actor, Reason: rec.Reason,
		MergedAt: rec.MergedAt, UnmergedAt: rec.UnmergedAt, UnmergedBy: rec.UnmergedBy, UnmergeReason: rec.UnmergeReason,
	}
}

// committed is the answer to a merge or unmerge that is done. It has no links if their visibility is unknown.
func (m *PGEntityMerger) committed(ctx context.Context, a Actor, ont *spec.CompiledOntology, rec *objstore.MergeLedgerRecord) *EntityMerge {
	links, err := m.visibleLinks(ctx, a, ont, []objstore.MergeLedgerRecord{*rec})
	if err != nil {
		slog.WarnContext(ctx, "entity merge: answer without the migrated links", "merge", rec.ID, "err", err)
		links = make([][]objstore.MigratedLinkRecord, 1)
	}
	out := entityMerge(rec, links[0])
	return &out
}

// ListMerges lists the merges of the caller; those of the whole tenant for administrators and auditors.
func (m *PGEntityMerger) ListMerges(ctx context.Context, actor Actor, ontology, objectType, status string, limit int) ([]EntityMerge, error) {
	if m == nil || m.Pool == nil || m.Store == nil || m.Ontologies == nil {
		return nil, apperr.New(http.StatusNotImplemented, "MERGE_UNAVAILABLE", "entity merge is not configured")
	}
	orgID := actor.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithBranch(tenant.WithOrg(ctx, orgID), tenant.DefaultBranch) // merges are on main
	ont, err := m.Ontologies.Active(ctx)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "ONTOLOGY_UNAVAILABLE", "active ontology unavailable: %v", err)
	}
	var recs []objstore.MergeLedgerRecord
	err = tenant.WithReadTx(ctx, m.Pool, func(tx pgx.Tx) error {
		var lerr error
		recs, lerr = objstore.ListMergeLedger(ctx, tx, ontology, objectType, status, limit)
		return lerr
	})
	if err != nil {
		return nil, err
	}
	if !m.isAdmin(actor) && !m.isAuditor(actor) {
		recs = slices.DeleteFunc(recs, func(rec objstore.MergeLedgerRecord) bool { return !isMerger(actor, &rec) })
	}
	links, err := m.visibleLinks(ctx, actor, ont, recs)
	if err != nil {
		return nil, err
	}
	out := make([]EntityMerge, len(recs))
	for i := range recs {
		out[i] = entityMerge(&recs[i], links[i])
	}
	return out, nil
}

// MergeObjects atomically merges duplicate source objects into targetPk with full governance checks.
func (m *PGEntityMerger) MergeObjects(ctx context.Context, actor Actor, ontology, objectType string, req MergeObjectsRequest) (*EntityMerge, error) {
	if m == nil || m.Pool == nil || m.Store == nil || m.Ontologies == nil {
		return nil, apperr.New(http.StatusNotImplemented, "MERGE_UNAVAILABLE", "entity merge is not configured")
	}
	if err := requireMain(ctx, req.ScenarioID); err != nil {
		return nil, err
	}
	orgID := actor.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithOrg(ctx, orgID)

	req.TargetPK = strings.TrimSpace(req.TargetPK)
	if req.TargetPK == "" {
		return nil, apperr.BadRequest("INVALID_MERGE", "targetPk is required")
	}
	if len(req.SourcePKs) == 0 {
		return nil, apperr.BadRequest("INVALID_MERGE", "at least one sourcePk is required")
	}
	if len(req.SourcePKs) > maxMergeSources {
		return nil, apperr.BadRequest("INVALID_MERGE", "at most %d source objects may be merged at once", maxMergeSources)
	}
	if len([]rune(strings.TrimSpace(req.Reason))) < 4 {
		return nil, apperr.BadRequest("MERGE_REASON_REQUIRED", "merge reason must be at least 4 characters")
	}

	ont, err := m.Ontologies.Active(ctx)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "ONTOLOGY_UNAVAILABLE", "active ontology unavailable: %v", err)
	}
	ot := ont.ObjectTypes[objectType]
	if ot == nil {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_TYPE_NOT_FOUND", "object type %q not found", objectType)
	}
	if ot.EntityResolution == nil || !ot.EntityResolution.Enabled {
		return nil, apperr.BadRequest("ENTITY_RESOLUTION_NOT_ENABLED", "object type %q does not have entityResolution enabled", objectType)
	}
	if ok, _ := authz.ObjectTypePermittedByPurpose(ot, actor.AuthorizedPurposesForOntology(ontology)); !ok {
		return nil, apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED",
			"object type %q requires an authorized compliance purpose header (%s)", ot.APIName, auth.HeaderPurpose).
			WithDetails(map[string]any{
				"objectType":      ot.APIName,
				"allowedPurposes": ot.AllowedPurposes,
			})
	}

	// Pre-check object visibility, CBAC markings, RestrictedView, WritePolicy, and the state machine.
	refs := make([]objstore.ObjectRef, 0, 1+len(req.SourcePKs))
	refs = append(refs, objstore.ObjectRef{Type: objectType, PK: req.TargetPK})
	for _, spk := range req.SourcePKs {
		if spk = strings.TrimSpace(spk); spk != "" {
			refs = append(refs, objstore.ObjectRef{Type: objectType, PK: spk})
		}
	}
	found, err := m.Store.GetMany(ctx, ont, refs)
	if err != nil {
		return nil, err
	}
	objs := make([]*objstore.Object, len(refs)) // the target, then the sources
	checked := make(map[string]int64, len(refs))
	for i, ref := range refs {
		o := found[ref]
		ok := o != nil
		if ok {
			if ok, err = m.canSee(ctx, actor, ot, o, nil); err != nil {
				return nil, err
			}
		}
		if !ok {
			return nil, apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "object %s/%s not found", objectType, ref.PK)
		}
		objs[i], checked[ref.PK] = o, o.Version
	}
	if err := m.refuseHiddenFields(ctx, actor, ot, req.FieldResolutions, objs); err != nil {
		return nil, err
	}
	if len(req.FieldWinners) > 0 {
		winnerKeys := make(map[string]any, len(req.FieldWinners))
		for k, v := range req.FieldWinners {
			winnerKeys[k] = v
		}
		if err := m.refuseHiddenFields(ctx, actor, ot, winnerKeys, objs); err != nil {
			return nil, err
		}
	}

	objsByPK := make(map[string]*objstore.Object, len(objs))
	for _, o := range objs {
		objsByPK[o.Ref.PK] = o
	}

	effectiveResolutions := make(map[string]any, len(req.FieldResolutions)+len(req.FieldWinners))
	// 1. Apply declarative survivorship defaults for caller-visible properties omitted from explicit overrides.
	if ot.EntityResolution != nil && ot.EntityResolution.Survivorship != nil {
		decisions, serr := m.Store.ResolveEntitySurvivorship(ctx, ont, objectType, objs[0], objs[1:])
		if serr != nil {
			return nil, serr
		}
		for _, propName := range ot.PropertyOrder {
			if _, explicitVal := req.FieldResolutions[propName]; explicitVal {
				continue
			}
			if _, explicitWin := req.FieldWinners[propName]; explicitWin {
				continue
			}
			dec, ok := decisions[propName]
			if !ok || dec.WinnerPK == req.TargetPK {
				continue
			}
			prop := ot.Properties[propName]
			if prop == nil {
				continue
			}
			allVisible := true
			for _, o := range objs {
				canSee, cerr := m.canSeeField(ctx, actor, ot, prop, o.Ref.PK)
				if cerr != nil {
					return nil, cerr
				}
				if !canSee {
					allVisible = false
					break
				}
			}
			if !allVisible {
				continue // hidden properties always retain target's existing value
			}
			effectiveResolutions[propName] = dec.Value
		}
	}

	// 2. Apply explicit fieldWinners (property -> PK), preserving opaque Cipher ciphertext intact.
	for propName, winPK := range req.FieldWinners {
		winPK = strings.TrimSpace(winPK)
		winObj, ok := objsByPK[winPK]
		if !ok {
			return nil, apperr.BadRequest("INVALID_MERGE", "fieldWinners[%q] references %q which is not targetPk or a sourcePk", propName, winPK)
		}
		if winPK != req.TargetPK {
			effectiveResolutions[propName] = winObj.Props[propName]
		} else {
			delete(effectiveResolutions, propName)
		}
	}

	// 3. Apply explicit fieldResolutions (guarding Cipher columns against masked/corrupted strings).
	for propName, v := range req.FieldResolutions {
		if prop := ot.Properties[propName]; prop != nil && prop.Cipher != nil {
			matchedOpaque := false
			for _, o := range objs {
				if fmt.Sprint(o.Props[propName]) == fmt.Sprint(v) && (o.Props[propName] == nil) == (v == nil) {
					matchedOpaque = true
					break
				}
			}
			if !matchedOpaque {
				return nil, apperr.BadRequest("CIPHER_RESOLUTION_MUST_SELECT_OBJECT",
					"cipher property %q cannot accept arbitrary values during merge; select a participating object via fieldWinners or survivorship", propName)
			}
		}
		effectiveResolutions[propName] = v
	}

	mergedTargetProps := make(map[string]any, len(objs[0].Props)+len(effectiveResolutions))
	for k, v := range objs[0].Props {
		mergedTargetProps[k] = v
	}
	for k, v := range effectiveResolutions {
		mergedTargetProps[k] = v
	}
	// The current properties count too: the resolutions may change the very ones that the policy depends on.
	for _, props := range []map[string]any{objs[0].Props, mergedTargetProps} {
		if err := m.checkWritePolicy(actor, ot, "MODIFY", req.TargetPK, props); err != nil {
			return nil, err
		}
	}
	if err := checkMergedState(ot, req.TargetPK, objs[0].Props, mergedTargetProps); err != nil {
		return nil, err
	}
	for _, o := range objs[1:] {
		if err := m.checkWritePolicy(actor, ot, "DELETE", o.Ref.PK, o.Props); err != nil {
			return nil, err
		}
	}

	var rec *objstore.MergeLedgerRecord
	err = tenant.WithTx(ctx, m.Pool, func(tx pgx.Tx) error {
		var merr error
		rec, merr = objstore.ExecuteEntityMergeTx(ctx, tx, m.Store, ont, objstore.EntityMergeTxInput{
			ObjectType:       objectType,
			TargetPK:         req.TargetPK,
			SourcePKs:        req.SourcePKs,
			FieldResolutions: effectiveResolutions,
			ExpectedVersions: checked,
			Actor:            actor.ID,
			Reason:           req.Reason,
		})
		return merr
	})
	if err != nil {
		return nil, mapMergeErr(err)
	}
	return m.committed(ctx, actor, ont, rec), nil
}

// UnmergeObjects atomically reverses an ACTIVE merge ledger record with optimistic version conflict checking.
func (m *PGEntityMerger) UnmergeObjects(ctx context.Context, actor Actor, ontology, mergeID string, req UnmergeObjectsRequest) (*EntityMerge, error) {
	if m == nil || m.Pool == nil || m.Store == nil || m.Ontologies == nil {
		return nil, apperr.New(http.StatusNotImplemented, "MERGE_UNAVAILABLE", "entity merge is not configured")
	}
	if err := requireMain(ctx, req.ScenarioID); err != nil {
		return nil, err
	}
	orgID := actor.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithOrg(ctx, orgID)
	if req.Force && !m.isAdmin(actor) {
		return nil, apperr.New(http.StatusForbidden, "FORCE_UNMERGE_FORBIDDEN", "only administrators may force unmerge after concurrent edits")
	}

	ont, err := m.Ontologies.Active(ctx)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "ONTOLOGY_UNAVAILABLE", "active ontology unavailable: %v", err)
	}

	var rec *objstore.MergeLedgerRecord
	err = tenant.WithTx(ctx, m.Pool, func(tx pgx.Tx) error {
		var uerr error
		rec, uerr = objstore.ExecuteEntityUnmergeTx(ctx, tx, m.Store, ont, objstore.EntityUnmergeTxInput{
			MergeID: strings.TrimSpace(mergeID),
			Actor:   actor.ID,
			Reason:  req.Reason,
			Force:   req.Force,
			Authorize: func(plan objstore.EntityUnmergePlan) error {
				return m.authorizeUnmerge(ctx, actor, ont, plan)
			},
		})
		return uerr
	})
	if err != nil {
		return nil, mapMergeErr(err)
	}
	return m.committed(ctx, actor, ont, rec), nil
}

func mapMergeErr(err error) error {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae
	}
	var uc *objstore.UnmergeConflictError
	if errors.As(err, &uc) {
		return apperr.New(http.StatusConflict, "UNMERGE_CONFLICT", "%v", uc).WithDetails(map[string]any{
			"targetPk":        uc.TargetPK,
			"expectedVersion": uc.ExpectedVersion,
			"currentVersion":  uc.CurrentVersion,
		})
	}
	switch {
	case errors.Is(err, objstore.ErrNotFound):
		return apperr.New(http.StatusNotFound, "MERGE_NOT_FOUND", "%v", err)
	case errors.Is(err, objstore.ErrAlreadyUnmerged):
		return apperr.New(http.StatusConflict, "MERGE_ALREADY_UNMERGED", "%v", err)
	case errors.Is(err, objstore.ErrObjectPhysicallyErased):
		return apperr.New(http.StatusConflict, "OBJECT_PHYSICALLY_ERASED", "%v", err)
	case errors.Is(err, objstore.ErrMergeConflict):
		return apperr.New(http.StatusConflict, "MERGE_CONFLICT", "%v", err)
	case errors.Is(err, objstore.ErrInvalidEdit):
		return apperr.BadRequest("INVALID_MERGE", "%v", err)
	case errors.Is(err, objstore.ErrStale):
		return apperr.New(http.StatusConflict, "STALE_OBJECT", "%v", err)
	}
	return err
}

func (h *Handler) listMerges(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if h.Merger == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "MERGE_UNAVAILABLE", "entity merge is not configured"))
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := h.Merger.ListMerges(r.Context(), actor, h.requestOntology(r), r.URL.Query().Get("objectType"), r.URL.Query().Get("status"), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"merges": items})
}

func (h *Handler) mergeObjects(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if h.Merger == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "MERGE_UNAVAILABLE", "entity merge is not configured"))
		return
	}
	var req MergeObjectsRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	req.ScenarioID = r.Header.Get(ScenarioHeader)
	rec, err := h.Merger.MergeObjects(r.Context(), actor, h.requestOntology(r), chi.URLParam(r, "type"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) unmergeObjects(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if h.Merger == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "MERGE_UNAVAILABLE", "entity merge is not configured"))
		return
	}
	var req UnmergeObjectsRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := decode(w, r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	req.ScenarioID = r.Header.Get(ScenarioHeader)
	rec, err := h.Merger.UnmergeObjects(r.Context(), actor, h.requestOntology(r), chi.URLParam(r, "mergeId"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}
