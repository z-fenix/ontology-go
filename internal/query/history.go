package query

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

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

// GetAt retrieves a point-in-time historical snapshot of an object as of asOf, enforcing full
// Markings, OpenFGA viewer authorization, and property-level redaction.
func (s *Service) GetAt(ctx context.Context, c Caller, version *int64, typ, pk string, asOf time.Time) (*ObjectView, int64, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, version)
	if err != nil {
		return nil, 0, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, ont.Version, err
	}
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return nil, ont.Version, apperr.NotFound("%s %q not found", typ, pk)
	}
	ok, err := s.visible(ctx, c, ot, pk)
	if err != nil {
		return nil, ont.Version, err
	}
	if !ok {
		return nil, ont.Version, apperr.NotFound("%s %q not found", typ, pk)
	}
	hs, ok := s.Store.(HistoryStore)
	if !ok {
		return nil, ont.Version, apperr.New(http.StatusNotImplemented, "HISTORY_UNAVAILABLE", "object time-travel store is not configured")
	}
	obj, _, err := hs.GetObjectAtTimestamp(ctx, ont, typ, pk, asOf)
	if err != nil {
		return nil, ont.Version, err
	}
	if obj == nil {
		return nil, ont.Version, apperr.NotFound("%s %q did not exist at %s", typ, pk, asOf.UTC().Format(time.RFC3339))
	}
	vis, err := s.visibleObject(ctx, c, ot, obj)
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
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return nil, apperr.NotFound("%s %q not found", typ, pk)
	}
	ok, err := s.visible(ctx, c, ot, pk)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, apperr.NotFound("%s %q not found", typ, pk)
	}
	hs, ok := s.Store.(HistoryStore)
	if !ok {
		return nil, apperr.New(http.StatusNotImplemented, "HISTORY_UNAVAILABLE", "object history store is not configured")
	}
	snaps, err := hs.ListObjectHistory(ctx, ont.APIName, typ, pk, limit)
	if err != nil {
		return nil, err
	}

	level := s.Clearances.LevelFor(c.Groups, c.Clearance)
	out := make([]RedactedSnapshot, 0, len(snaps))
	for _, sn := range snaps {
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
	res, err := h.Service.History(r.Context(), c, v, chi.URLParam(r, "type"), chi.URLParam(r, "pk"), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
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
