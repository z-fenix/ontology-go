package oms

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/fnhost"
	"github.com/acme/ontology/internal/platform/httpx"
)

func (h *Handler) listComputeModules(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	mods, err := h.fnhost.ListComputeModules(r.Context(), ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology":         ont,
		"availableDrivers": h.fnhost.AvailableDrivers(),
		"modules":          mods,
	})
}

func (h *Handler) getComputeModule(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	mod, err := h.fnhost.GetComputeModule(r.Context(), ont, name)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	auditEvents, _ := h.fnhost.ListAudit(r.Context(), ont, "compute:"+name, 30)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"module":           mod,
		"audit":            auditEvents,
		"availableDrivers": h.fnhost.AvailableDrivers(),
	})
}

func (h *Handler) upsertComputeModule(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	var in fnhost.UpsertComputeModuleInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	mod, err := h.fnhost.UpsertComputeModule(r.Context(), ont, name, in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, mod)
}

func (h *Handler) deleteComputeModule(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	if err := h.fnhost.DeleteComputeModule(r.Context(), ont, name, principalFrom(r).ID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"deleted":    true,
		"ontology":   ont,
		"moduleName": name,
	})
}

func (h *Handler) startComputeModule(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	mod, err := h.fnhost.StartComputeModule(r.Context(), ont, name, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, mod)
}

func (h *Handler) stopComputeModule(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	mod, err := h.fnhost.StopComputeModule(r.Context(), ont, name, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, mod)
}

func (h *Handler) scaleComputeModule(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	var in fnhost.ScaleComputeModuleInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	mod, err := h.fnhost.ScaleComputeModule(r.Context(), ont, name, in, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, mod)
}

func (h *Handler) restartComputeModule(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	mod, err := h.fnhost.RestartComputeModule(r.Context(), ont, name, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, mod)
}

func (h *Handler) rotateComputeModuleToken(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	mod, err := h.fnhost.RotateComputeModuleToken(r.Context(), ont, name, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, mod)
}

func (h *Handler) getComputeModuleLogs(w http.ResponseWriter, r *http.Request) {
	if !h.requireFunctionHost(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "name")
	tail := 200
	if raw := strings.TrimSpace(r.URL.Query().Get("tail")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			tail = n
		}
	}
	logs, err := h.fnhost.GetComputeModuleLogs(r.Context(), ont, name, tail)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology":   ont,
		"moduleName": name,
		"tail":       tail,
		"logs":       logs,
	})
}
