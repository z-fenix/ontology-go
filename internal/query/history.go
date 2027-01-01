package query

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

// HistoryStore is the optional time-travel snapshot interface satisfied by *objstore.Store.
type HistoryStore interface {
	ListObjectHistory(ctx context.Context, ontology, objectType, pk string, limit int) ([]objstore.ObjectSnapshot, error)
	GetObjectAtTimestamp(ctx context.Context, ont *spec.CompiledOntology, objectType, pk string, asOf time.Time) (*objstore.Object, *objstore.ObjectSnapshot, error)
}

// AliasHistoryStore extends HistoryStore with zero-rewrite lookup across renamed object type aliases.
type AliasHistoryStore interface {
	ListObjectHistoryForTypes(ctx context.Context, ontology string, objectTypes []string, pk string, limit int) ([]objstore.ObjectSnapshot, error)
}

// RedactedSnapshot is a security-trimmed version snapshot returned by GET .../history.
type RedactedSnapshot struct {
	ID            int64          `json:"id"`
	Version       int64          `json:"version"`
	Op            string         `json:"op"`
	Source        string         `json:"source"`
	Actor         string         `json:"actor"`
	ActionRID     string         `json:"actionRid,omitempty"`
	BeforeProps   map[string]any `json:"beforeProps,omitempty"`
	AfterProps    map[string]any `json:"afterProps,omitempty"`
	ChangedFields []string       `json:"changedFields"`
	Redacted      []string       `json:"__redacted,omitempty"`
	RecordedAt    time.Time      `json:"recordedAt"`
}

// HistoryResult is returned by GET /api/v1/ontologies/{ont}/objects/{type}/{pk}/history.
type HistoryResult struct {
	ObjectType      string             `json:"objectType"`
	PK              string             `json:"pk"`
	OntologyVersion int64              `json:"ontologyVersion"`
	Snapshots       []RedactedSnapshot `json:"snapshots"`
}

// DeletedReader is the optional store interface for the last state of deleted objects.
type DeletedReader interface {
	GetDeleted(ctx context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error)
}

// lastState returns the live object or, once deleted, its last state; nil when neither exists or a SQL store
// hides the live object from the caller. Deleted objects come back unfiltered.
func (s *Service) lastState(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, pk string) (*objstore.Object, error) {
	ref := objstore.ObjectRef{Type: ot.APIName, PK: pk}
	found, err := s.storeForObjectType(ctx, ot).GetMany(ctx, ont, []objstore.ObjectRef{ref})
	if err != nil {
		return nil, queryErr(err)
	}
	if o := found[ref]; o != nil {
		return o, nil
	}
	dr, ok := s.Store.(DeletedReader)
	if !ok || !ot.HasMaterializedTable() {
		return nil, nil
	}
	if found, err = dr.GetDeleted(ctx, ont, []objstore.ObjectRef{ref}); err != nil {
		return nil, queryErr(err)
	}
	return found[ref], nil
}

// lastVisibleState is lastState for callers who may see the object, nil for everyone else.
func (s *Service) lastVisibleState(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, pk string) (*objstore.Object, error) {
	o, err := s.lastState(ctx, ont, ot, pk)
	if err != nil || o == nil {
		return nil, err
	}
	if ok, err := s.visibleObject(ctx, c, ot, o); err != nil || !ok {
		return nil, err
	}
	return o, nil
}

// restrictedStates drops the sides of a change that the Restricted View hides from the caller.
func restrictedStates(c Caller, ot *spec.ObjectType, sn objstore.ObjectSnapshot) (before, after map[string]any, err error) {
	if sn.BeforeProps != nil {
		ok, err := inRestrictedView(c, ot, sn.BeforeProps)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			before = sn.BeforeProps
		}
	}
	if sn.AfterProps != nil {
		ok, err := inRestrictedView(c, ot, sn.AfterProps)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			after = sn.AfterProps
		}
	}
	return before, after, nil
}

// GetAt retrieves a point-in-time historical snapshot of an object as of asOf. The caller must be allowed to
// see both the object as it is now (or was when deleted) and its state at asOf.
func (s *Service) GetAt(ctx context.Context, c Caller, version *int64, typ, pk string, asOf time.Time) (*ObjectView, int64, error) {
	if objstore.ScenarioOverlayFromContext(ctx) != nil {
		return nil, 0, apperr.BadRequest("ASOF_SCENARIO_CONFLICT",
			"point-in-time asOf queries cannot be combined with a Copy-on-Write Scenario (X-Onto-Scenario)")
	}
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, version)
	if err != nil {
		return nil, 0, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, ont.Version, err
	}
	cur, err := s.lastVisibleState(ctx, c, ont, ot, pk)
	if err != nil {
		return nil, ont.Version, err
	}
	if cur == nil {
		return nil, ont.Version, apperr.NotFound("%s %q not found", typ, pk)
	}
	var obj *objstore.Object
	if ks, ok := s.Store.(TemporalKeysetReconstructor); ok {
		obj, err = ks.ReconstructObjectAt(ctx, ont, typ, pk, asOf)
		if err != nil {
			return nil, ont.Version, queryErr(err)
		}
	} else if hs, ok := s.Store.(HistoryStore); ok {
		obj, _, err = hs.GetObjectAtTimestamp(ctx, ont, typ, pk, asOf)
		if err != nil {
			return nil, ont.Version, err
		}
	} else {
		return nil, ont.Version, apperr.New(http.StatusNotImplemented, "HISTORY_UNAVAILABLE", "object time-travel store is not configured")
	}
	if obj == nil {
		return nil, ont.Version, apperr.NotFound("%s %q did not exist at %s", typ, pk, asOf.UTC().Format(time.RFC3339))
	}
	// Union snapshot markings with current/last object markings so classification can never be weakened.
	combinedMarks := make([]string, 0, len(obj.Markings)+len(cur.Markings))
	combinedMarks = append(combinedMarks, obj.Markings...)
	combinedMarks = append(combinedMarks, cur.Markings...)
	obj.Markings = combinedMarks
	if !authz.SatisfiesMarkings(c.Markings, obj.Markings) {
		return nil, ont.Version, apperr.NotFound("%s %q not found", typ, pk)
	}
	vis, err := inRestrictedView(c, ot, obj.Props)
	if err != nil {
		return nil, ont.Version, err
	}
	if !vis {
		return nil, ont.Version, apperr.NotFound("%s %q not found", typ, pk)
	}
	views, err := s.views(ctx, c, ont, []*objstore.Object{obj})
	if err != nil {
		return nil, ont.Version, err
	}
	v := views[0]
	return &v, ont.Version, nil
}

// History returns the security-trimmed chronological change history for one object.
func (s *Service) History(ctx context.Context, c Caller, version *int64, typ, pk string, limit int) (*HistoryResult, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, version)
	if err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	if cur, err := s.lastVisibleState(ctx, c, ont, ot, pk); err != nil {
		return nil, err
	} else if cur == nil {
		return nil, apperr.NotFound("%s %q not found", typ, pk)
	}
	hs, ok := s.Store.(HistoryStore)
	if !ok {
		return nil, apperr.New(http.StatusNotImplemented, "HISTORY_UNAVAILABLE", "object history store is not configured")
	}
	var snaps []objstore.ObjectSnapshot
	if ahs, ok := s.Store.(AliasHistoryStore); ok && len(ot.PreviousAPINames) > 0 {
		snaps, err = ahs.ListObjectHistoryForTypes(ctx, ont.APIName, ot.AllAPINames(), pk, limit)
	} else {
		snaps, err = hs.ListObjectHistory(ctx, ont.APIName, typ, pk, limit)
	}
	if err != nil {
		return nil, err
	}

	level := s.Clearances.LevelFor(c.Groups, c.Clearance)
	out := make([]RedactedSnapshot, 0, len(snaps))
	for _, sn := range snaps {
		if sn.BeforeProps, sn.AfterProps, err = restrictedStates(c, ot, sn); err != nil {
			return nil, err
		}
		if sn.BeforeProps == nil && sn.AfterProps == nil {
			continue
		}
		var beforeRed, afterRed []string
		var beforeClean, afterClean map[string]any
		if sn.BeforeProps != nil {
			beforeClean, beforeRed = authz.RedactWithMarkings(ot, sn.BeforeProps, level, c.Markings, nil)
		}
		if sn.AfterProps != nil {
			afterClean, afterRed = authz.RedactWithMarkings(ot, sn.AfterProps, level, c.Markings, nil)
		}
		redSet := map[string]bool{}
		for _, r := range beforeRed {
			redSet[r] = true
		}
		for _, r := range afterRed {
			redSet[r] = true
		}
		var redList []string
		for r := range redSet {
			redList = append(redList, r)
		}
		out = append(out, RedactedSnapshot{
			ID:            sn.ID,
			Version:       sn.Version,
			Op:            sn.Op,
			Source:        sn.Source,
			Actor:         sn.Actor,
			ActionRID:     sn.ActionRID,
			BeforeProps:   beforeClean,
			AfterProps:    afterClean,
			ChangedFields: sn.ChangedFields,
			Redacted:      redList,
			RecordedAt:    sn.RecordedAt,
		})
	}
	return &HistoryResult{
		ObjectType:      typ,
		PK:              pk,
		OntologyVersion: ont.Version,
		Snapshots:       out,
	}, nil
}

func (h *Handler) getHistory(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	v, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	typ, pk := chi.URLParam(r, "type"), chi.URLParam(r, "pk")
	res, err := h.Service.History(r.Context(), c, v, typ, pk, limit)
	if err != nil {
		h.recordDeniedRead(r, c, "HISTORY", typ, pk, err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "HISTORY",
		ObjectType:    typ,
		ObjectPK:      pk,
		ReturnedCount: len(res.Snapshots),
		SamplePKs:     []string{pk},
		Outcome:       "ALLOWED",
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func parseAsOfParam(r *http.Request) (*time.Time, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("asOf"))
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return nil, apperr.BadRequest("INVALID_TIMESTAMP", "asOf must be an RFC3339 timestamp, got %q", raw)
		}
	}
	utc := t.UTC()
	return &utc, nil
}
