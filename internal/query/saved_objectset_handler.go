package query

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
)

func (h *Handler) listSavedObjectSets(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	items, err := h.Service.ListSavedObjectSets(r.Context(), c, SavedObjectSetFilter{
		Search:     q.Get("q"),
		Kind:       q.Get("kind"),
		Visibility: q.Get("visibility"),
		ProjectID:  q.Get("projectId"),
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": items})
}

func (h *Handler) createSavedObjectSet(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req CreateSavedObjectSetRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Service.CreateSavedObjectSet(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, rec)
}

func (h *Handler) getSavedObjectSet(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	rec, err := h.Service.GetSavedObjectSet(r.Context(), c, chi.URLParam(r, "objectSetId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) updateSavedObjectSet(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req UpdateSavedObjectSetRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Service.UpdateSavedObjectSet(r.Context(), c, chi.URLParam(r, "objectSetId"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) deleteSavedObjectSet(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	if err := h.Service.DeleteSavedObjectSet(r.Context(), c, chi.URLParam(r, "objectSetId")); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) listSavedObjectSetShares(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	shares, err := h.Service.ListSavedObjectSetShares(r.Context(), c, chi.URLParam(r, "objectSetId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": shares})
}

func (h *Handler) replaceSavedObjectSetShares(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var body struct {
		Shares     []SavedObjectSetShare `json:"shares"`
		Visibility string                `json:"visibility,omitempty"`
	}
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	shares, err := h.Service.ReplaceSavedObjectSetShares(r.Context(), c, chi.URLParam(r, "objectSetId"), body.Shares, body.Visibility)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": shares})
}

func (h *Handler) savedObjectSetSearch(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	osID := chi.URLParam(r, "objectSetId")
	if !strings.HasPrefix(osID, "sos_") {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet %q not found", osID))
		return
	}
	var body struct {
		OrderBy         []objstore.OrderBy `json:"orderBy,omitempty"`
		PageSize        int                `json:"pageSize,omitempty"`
		PageToken       string             `json:"pageToken,omitempty"`
		OntologyVersion *int64             `json:"ontologyVersion,omitempty"`
		AsOf            string             `json:"asOf,omitempty"`
	}
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	page, err := h.Service.ObjectSetSearch(r.Context(), c, ObjectSetSearchRequest{
		ObjectSet:       objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: osID}},
		OrderBy:         body.OrderBy,
		PageSize:        body.PageSize,
		PageToken:       body.PageToken,
		OntologyVersion: body.OntologyVersion,
		AsOf:            body.AsOf,
	})
	if err != nil {
		h.recordDeniedRead(r, c, "OBJECT_SET", "", osID, err)
		httpx.WriteError(w, r, err)
		return
	}
	cnt, pks, marks, red := collectPageAudit(page)
	objType := ""
	if len(page.Data) > 0 {
		objType = page.Data[0].Type
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:      "OBJECT_SET",
		ObjectType:     objType,
		ObjectPK:       osID,
		Markings:       marks,
		QueryHash:      audit.QueryHash(body),
		ReturnedCount:  cnt,
		SamplePKs:      pks,
		RedactedFields: red,
		Outcome:        "ALLOWED",
		Metadata:       map[string]any{"saved": true},
	}) {
		return
	}
	setVersion(w, page.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (h *Handler) savedObjectSetAggregate(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	osID := chi.URLParam(r, "objectSetId")
	if !strings.HasPrefix(osID, "sos_") {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "OBJECT_SET_NOT_FOUND", "saved objectSet %q not found", osID))
		return
	}
	var body struct {
		GroupBy         []string               `json:"groupBy,omitempty"`
		GroupByBuckets  []objstore.GroupBucket `json:"groupByBuckets,omitempty"`
		Metrics         []objstore.Metric      `json:"metrics,omitempty"`
		Limit           int                    `json:"limit,omitempty"`
		OntologyVersion *int64                 `json:"ontologyVersion,omitempty"`
		AsOf            string                 `json:"asOf,omitempty"`
	}
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Service.ObjectSetAggregate(r.Context(), c, ObjectSetAggregateRequest{
		ObjectSet:       objstore.ObjectSetDef{Ref: &objstore.RefObjectSet{ObjectSetID: osID}},
		GroupBy:         body.GroupBy,
		GroupByBuckets:  body.GroupByBuckets,
		Metrics:         body.Metrics,
		Limit:           body.Limit,
		OntologyVersion: body.OntologyVersion,
		AsOf:            body.AsOf,
	})
	if err != nil {
		h.recordDeniedRead(r, c, "OBJECT_SET", "", osID, err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "OBJECT_SET",
		ObjectPK:      osID,
		QueryHash:     audit.QueryHash(body),
		ReturnedCount: len(res.Groups),
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"kind": "aggregate", "saved": true},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}
