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

// SetMaterializations attaches the Ontology -> Iceberg Materialization & TTL Archive executor.
func (h *Handler) SetMaterializations(exec *pipeline.MaterializationExecutor) {
	h.materializations = exec
}

func (h *Handler) requireMaterializations(w http.ResponseWriter, r *http.Request) bool {
	if h.materializations == nil || h.materializations.Store == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "MATERIALIZATION_UNAVAILABLE",
			"materialization executor is not configured"))
		return false
	}
	return true
}

func (h *Handler) listMaterializations(w http.ResponseWriter, r *http.Request) {
	if !h.requireMaterializations(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	jobs, err := h.materializations.Store.ListJobs(r.Context(), ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"materializations": jobs})
}

func (h *Handler) getMaterialization(w http.ResponseWriter, r *http.Request) {
	if !h.requireMaterializations(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	jobID := chi.URLParam(r, "jobId")
	job, err := h.materializations.Store.GetJob(r.Context(), ont, jobID)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("materialization job %q not found", jobID))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, job)
}

func (h *Handler) upsertMaterialization(w http.ResponseWriter, r *http.Request) {
	if !h.requireMaterializations(w, r) {
		return
	}
	ontName := chi.URLParam(r, "ont")
	var job pipeline.MaterializationJob
	if err := httpx.DecodeJSON(r, &job); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if id := strings.TrimSpace(chi.URLParam(r, "jobId")); id != "" {
		job.ID = id
	}
	job.Ontology = ontName
	actor := principalFrom(r).ID
	if job.CreatedBy == "" {
		job.CreatedBy = actor
	}
	job.UpdatedBy = actor

	// Verify the target object type exists in the active compiled ontology.
	compiled, err := h.store.GetActiveCompiled(r.Context(), ontName)
	if err != nil {
		if errors.Is(err, ErrNoActive) {
			httpx.WriteError(w, r, apperr.NotFound("ontology %q has no active version", ontName))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	ot := compiled.ObjectTypes[job.ObjectType]
	if ot == nil {
		httpx.WriteError(w, r, apperr.BadRequest("UNKNOWN_OBJECT_TYPE",
			"object type %q does not exist in ontology %q", job.ObjectType, ontName))
		return
	}
	if ot.IsVirtual() {
		httpx.WriteError(w, r, apperr.BadRequest("VIRTUAL_OBJECT_TYPE_UNSUPPORTED",
			"virtual object type %q cannot be materialized to Iceberg", job.ObjectType))
		return
	}
	if h.orchestrator != nil {
		if cerr := h.orchestrator.ValidateMaterializationCandidate(r.Context(), job); cerr != nil {
			if pipeline.IsOrchestrationCycle(cerr) {
				httpx.WriteError(w, r, apperr.Conflict("ORCHESTRATION_CYCLE_DETECTED", "%s", cerr.Error()))
				return
			}
			httpx.WriteError(w, r, cerr)
			return
		}
	}

	saved, err := h.materializations.Store.UpsertJob(r.Context(), job)
	if err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_MATERIALIZATION", "%s", err.Error()))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func (h *Handler) deleteMaterialization(w http.ResponseWriter, r *http.Request) {
	if !h.requireMaterializations(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	jobID := chi.URLParam(r, "jobId")
	err := h.materializations.Store.DeleteJob(r.Context(), ont, jobID)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("materialization job %q not found", jobID))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": jobID})
}

func (h *Handler) runMaterialization(w http.ResponseWriter, r *http.Request) {
	if !h.requireMaterializations(w, r) {
		return
	}
	ontName := chi.URLParam(r, "ont")
	jobID := chi.URLParam(r, "jobId")
	compiled, err := h.store.GetActiveCompiled(r.Context(), ontName)
	if err != nil {
		if errors.Is(err, ErrNoActive) {
			httpx.WriteError(w, r, apperr.NotFound("ontology %q has no active version", ontName))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	job, err := h.materializations.Store.GetJob(r.Context(), ontName, jobID)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("materialization job %q not found", jobID))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	run, err := h.materializations.RunJob(r.Context(), compiled, job, principalFrom(r).ID)
	if err != nil {
		writeRunnerError(w, r, "MATERIALIZATION_RUN_FAILED", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, run)
}

func (h *Handler) listMaterializationRuns(w http.ResponseWriter, r *http.Request) {
	if !h.requireMaterializations(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	objectType := strings.TrimSpace(r.URL.Query().Get("objectType"))
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	runs, err := h.materializations.Store.ListRuns(r.Context(), ont, objectType, kind, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (h *Handler) runObjectTypeTTLArchive(w http.ResponseWriter, r *http.Request) {
	if !h.requireMaterializations(w, r) {
		return
	}
	ontName := chi.URLParam(r, "ont")
	objectType := chi.URLParam(r, "objectType")
	compiled, err := h.store.GetActiveCompiled(r.Context(), ontName)
	if err != nil {
		if errors.Is(err, ErrNoActive) {
			httpx.WriteError(w, r, apperr.NotFound("ontology %q has no active version", ontName))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	ot := compiled.ObjectTypes[objectType]
	if ot == nil {
		httpx.WriteError(w, r, apperr.NotFound("object type %q not found in ontology %q", objectType, ontName))
		return
	}
	if ot.Retention == nil {
		httpx.WriteError(w, r, apperr.BadRequest("RETENTION_NOT_CONFIGURED",
			"object type %q has no declarative retention TTL policy", objectType))
		return
	}
	run, err := h.materializations.RunTTLArchive(r.Context(), compiled, objectType, principalFrom(r).ID)
	if err != nil {
		writeRunnerError(w, r, "TTL_ARCHIVE_FAILED", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, run)
}
