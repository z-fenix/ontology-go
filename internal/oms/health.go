package oms

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
)

func (h *Handler) healthEvaluator() (*indexer.HealthEvaluator, error) {
	if h.store == nil || h.store.db == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "HEALTH_UNAVAILABLE", "database pool unavailable")
	}
	pool, ok := h.store.db.(*pgxpool.Pool)
	if !ok {
		return nil, apperr.New(http.StatusServiceUnavailable, "HEALTH_UNAVAILABLE", "database pool unavailable")
	}
	return indexer.NewHealthEvaluator(pool), nil
}

func (h *Handler) getHealth(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ev, err := h.healthEvaluator()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rep, err := ev.LoadReport(r.Context(), c)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.isOwner(r) {
		rep.WithoutData()
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}

func (h *Handler) runHealthChecks(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ev, err := h.healthEvaluator()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	objectType := r.URL.Query().Get("objectType")
	rep, err := ev.RunOntology(r.Context(), c, objectType)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}

func (h *Handler) ackHealthAlert(w http.ResponseWriter, r *http.Request) {
	h.transitionHealthAlert(w, r, "ACKNOWLEDGED")
}

func (h *Handler) resolveHealthAlert(w http.ResponseWriter, r *http.Request) {
	h.transitionHealthAlert(w, r, "RESOLVED")
}

func (h *Handler) transitionHealthAlert(w http.ResponseWriter, r *http.Request, status string) {
	ev, err := h.healthEvaluator()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	alert, err := ev.UpdateAlertStatus(r.Context(), chi.URLParam(r, "ont"), chi.URLParam(r, "id"), status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, r, apperr.NotFound("health alert %q not found", chi.URLParam(r, "id")))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, alert)
}
