package query

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/platform/httpx"
)

func (h *Handler) listQuiverBoards(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	items, err := h.Service.ListQuiverBoards(r.Context(), c, QuiverBoardFilter{
		Search:     q.Get("q"),
		Visibility: q.Get("visibility"),
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": items})
}

func (h *Handler) createQuiverBoard(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req CreateQuiverBoardRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Service.CreateQuiverBoard(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, rec)
}

func (h *Handler) getQuiverBoard(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	rec, err := h.Service.GetQuiverBoard(r.Context(), c, chi.URLParam(r, "boardId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) updateQuiverBoard(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req UpdateQuiverBoardRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	rec, err := h.Service.UpdateQuiverBoard(r.Context(), c, chi.URLParam(r, "boardId"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (h *Handler) deleteQuiverBoard(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	if err := h.Service.DeleteQuiverBoard(r.Context(), c, chi.URLParam(r, "boardId")); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) listQuiverBoardShares(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	shares, err := h.Service.ListQuiverBoardShares(r.Context(), c, chi.URLParam(r, "boardId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": shares})
}

func (h *Handler) replaceQuiverBoardShares(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var body struct {
		Shares     []QuiverBoardShare `json:"shares"`
		Visibility string             `json:"visibility,omitempty"`
	}
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	shares, err := h.Service.ReplaceQuiverBoardShares(r.Context(), c, chi.URLParam(r, "boardId"), body.Shares, body.Visibility)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": shares})
}
