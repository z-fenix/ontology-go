package oms

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
)

// SetOrchestrator attaches the dataset cascade orchestration & backfill manager.
func (h *Handler) SetOrchestrator(orch *pipeline.Orchestrator) {
	h.orchestrator = orch
}

func (h *Handler) requireOrchestrator(w http.ResponseWriter, r *http.Request) bool {
	if h.orchestrator == nil || h.orchestrator.Store == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "ORCHESTRATION_UNAVAILABLE",
			"dataset orchestration store is not configured"))
		return false
	}
	return true
}

func (h *Handler) getOrchestrationGraph(w http.ResponseWriter, r *http.Request) {
	if !h.requireOrchestrator(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	graph, err := h.orchestrator.Graph(r.Context(), ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, graph)
}

func (h *Handler) listOrchestrationEvents(w http.ResponseWriter, r *http.Request) {
	if !h.requireOrchestrator(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	events, err := h.orchestrator.Store.ListEvents(r.Context(), ont, status, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (h *Handler) dispatchOrchestrationEvents(w http.ResponseWriter, r *http.Request) {
	if !h.requireOrchestrator(w, r) {
		return
	}
	ontName := chi.URLParam(r, "ont")
	compiled, err := h.store.GetActiveCompiled(r.Context(), ontName)
	if err != nil {
		if errors.Is(err, ErrNoActive) {
			httpx.WriteError(w, r, apperr.NotFound("ontology %q has no active version", ontName))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	var body struct {
		DatasetName string              `json:"datasetName,omitempty"`
		SnapshotID  pipeline.SnapshotID `json:"snapshotId,omitempty"`
	}
	if r.ContentLength > 0 {
		_ = httpx.DecodeJSON(r, &body)
	}
	enqueued := 0
	if strings.TrimSpace(body.DatasetName) != "" && int64(body.SnapshotID) > 0 {
		if h.orchestrator.Datasets != nil {
			pipeline.NoteBranchSnapshot(r.Context(), h.orchestrator.Datasets, ontName, body.DatasetName, "main", int64(body.SnapshotID))
		}
		enqueued, err = h.orchestrator.OnDatasetSnapshotCommitted(r.Context(), ontName, body.DatasetName, int64(body.SnapshotID), 0)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	dispatched, err := h.orchestrator.ProcessPendingEvents(r.Context(), compiled)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology":   ontName,
		"enqueued":   enqueued,
		"dispatched": dispatched,
	})
}

func (h *Handler) planPipelineBackfill(w http.ResponseWriter, r *http.Request) {
	if !h.requireOrchestrator(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	var req pipeline.BackfillPlanRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	plan, err := h.orchestrator.PlanBackfill(r.Context(), ont, req)
	if err != nil {
		if pipeline.IsOrchestrationCycle(err) {
			httpx.WriteError(w, r, apperr.Conflict("ORCHESTRATION_CYCLE_DETECTED", "%s", err.Error()))
			return
		}
		if errors.Is(err, pipeline.ErrNotFound) {
			httpx.WriteError(w, r, apperr.NotFound("%s", err.Error()))
			return
		}
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_BACKFILL_PLAN", "%s", err.Error()))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, plan)
}

func (h *Handler) runPipelineBackfill(w http.ResponseWriter, r *http.Request) {
	if !h.requireOrchestrator(w, r) {
		return
	}
	ontName := chi.URLParam(r, "ont")
	compiled, err := h.store.GetActiveCompiled(r.Context(), ontName)
	if err != nil {
		if errors.Is(err, ErrNoActive) {
			httpx.WriteError(w, r, apperr.NotFound("ontology %q has no active version", ontName))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	var req pipeline.BackfillPlanRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	job, err := h.orchestrator.StartBackfill(r.Context(), compiled, req, principalFrom(r).ID)
	if err != nil {
		if pipeline.IsOrchestrationCycle(err) {
			httpx.WriteError(w, r, apperr.Conflict("ORCHESTRATION_CYCLE_DETECTED", "%s", err.Error()))
			return
		}
		httpx.WriteError(w, r, apperr.BadRequest("BACKFILL_FAILED", "%s", err.Error()))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, job)
}

func (h *Handler) listPipelineBackfills(w http.ResponseWriter, r *http.Request) {
	if !h.requireOrchestrator(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	jobs, err := h.orchestrator.Store.ListBackfillJobs(r.Context(), ont, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

func (h *Handler) getPipelineBackfill(w http.ResponseWriter, r *http.Request) {
	if !h.requireOrchestrator(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	jobID := chi.URLParam(r, "jobId")
	job, err := h.orchestrator.Store.GetBackfillJob(r.Context(), ont, jobID)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("backfill job %q not found", jobID))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, job)
}

func (h *Handler) cancelPipelineBackfill(w http.ResponseWriter, r *http.Request) {
	if !h.requireOrchestrator(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	jobID := chi.URLParam(r, "jobId")
	job, err := h.orchestrator.CancelBackfill(r.Context(), ont, jobID)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("backfill job %q not found", jobID))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, job)
}

func (h *Handler) resumePipelineBackfill(w http.ResponseWriter, r *http.Request) {
	if !h.requireOrchestrator(w, r) {
		return
	}
	ontName := chi.URLParam(r, "ont")
	jobID := chi.URLParam(r, "jobId")
	compiled, err := h.store.GetActiveCompiled(r.Context(), ontName)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	job, err := h.orchestrator.ResumeBackfill(r.Context(), compiled, jobID, principalFrom(r).ID)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("backfill job %q not found", jobID))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, job)
}
