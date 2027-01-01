package oms

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

// SetReadAuditStore attaches the Level-3 MLPS read audit ledger for dataset preview auditing.
func (h *Handler) SetReadAuditStore(s audit.ReadAuditStore) { h.readAudit = s }

// SetPipelineRunnerToken configures the shared bearer token authenticating internal pipeline-runner callbacks.
func (h *Handler) SetPipelineRunnerToken(tok string) { h.runnerToken = strings.TrimSpace(tok) }

func (h *Handler) hasRunnerToken(r *http.Request) bool {
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	return h.runnerToken != "" && subtle.ConstantTimeCompare([]byte(got), []byte(h.runnerToken)) == 1
}

func writeRunnerError(w http.ResponseWriter, r *http.Request, fallbackCode string, err error) {
	if pipeline.IsRunnerUnavailable(err) {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "PIPELINE_RUNNER_UNAVAILABLE", "%s", err.Error()))
		return
	}
	var apiErr *pipeline.RunnerAPIError
	if errors.As(err, &apiErr) {
		code := apiErr.Code
		if code == "" {
			code = fallbackCode
		}
		status := apiErr.Status
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		httpx.WriteError(w, r, apperr.New(status, code, "%s", apiErr.Message))
		return
	}
	httpx.WriteError(w, r, apperr.BadRequest(fallbackCode, "%s", err.Error()))
}

func (h *Handler) getPipelineDAGRun(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	runID := chi.URLParam(r, "runId")
	run, err := h.pipelines.Store.GetRun(r.Context(), ont, runID)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("pipeline run %q not found", runID))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.isOwner(r) {
		run.ErrorMessage = ""
		for i := range run.Outputs {
			run.Outputs[i].ErrorMessage = ""
		}
		for i := range run.QualityReport.Rules {
			run.QualityReport.Rules[i].SampleReasons = nil
		}
	}
	httpx.WriteJSON(w, http.StatusOK, run)
}

func (h *Handler) cancelPipelineDAGRun(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	runID := chi.URLParam(r, "runId")
	run, err := h.pipelines.CancelRun(r.Context(), ont, runID)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("pipeline run %q not found", runID))
		return
	}
	if err != nil {
		writeRunnerError(w, r, "PIPELINE_CANCEL_FAILED", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, run)
}

// materializePipelineRun handles the internal service-to-service callback from pipeline-runner
// to execute Expectations (including REF_INTEGRITY), quarantine dead-letter persistence,
// tombstone checks, and objstore upsert + edits.outbox delivery.
func (h *Handler) materializePipelineRun(w http.ResponseWriter, r *http.Request) {
	if h.runnerToken != "" {
		if !h.hasRunnerToken(r) {
			httpx.WriteError(w, r, apperr.New(http.StatusUnauthorized, "UNAUTHORIZED", "invalid pipeline-runner callback token"))
			return
		}
	} else {
		p, err := h.auth.Authenticate(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if !auth.HasAnyGroup(p, h.ownerGroups) {
			httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
				"this operation requires a pipeline-runner callback token or membership in one of %v", h.ownerGroups))
			return
		}
	}
	if !h.requirePipelines(w, r) {
		return
	}
	var req pipeline.RunnerMaterializeRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if req.RunID == "" {
		req.RunID = chi.URLParam(r, "runId")
	}
	orgID := strings.TrimSpace(req.OrgID)
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	ctx := tenant.WithOrg(r.Context(), orgID)
	compiled, err := h.store.GetActiveCompiled(ctx, req.Ontology)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.pipelines.MaterializeBatch(ctx, compiled, req)
	if err != nil {
		httpx.WriteError(w, r, apperr.New(http.StatusUnprocessableEntity, "PIPELINE_MATERIALIZE_FAILED", "%s", err.Error()))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

// --- Apache Iceberg Dataset Governance APIs ---

func (h *Handler) requireDatasets(w http.ResponseWriter, r *http.Request) bool {
	if h.pipelines == nil || h.pipelines.Datasets == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "DATASETS_UNAVAILABLE", "dataset store is not configured"))
		return false
	}
	return true
}

func (h *Handler) requireRunnerForDataset(w http.ResponseWriter, r *http.Request) bool {
	if !h.requireDatasets(w, r) {
		return false
	}
	if h.pipelines.Runner == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "PIPELINE_RUNNER_UNAVAILABLE", "%s", pipeline.ErrRunnerUnavailable.Error()))
		return false
	}
	return true
}

func (h *Handler) enforceDatasetMarkings(w http.ResponseWriter, r *http.Request, rec *pipeline.DatasetRecord) bool {
	if rec == nil || len(rec.Markings) == 0 {
		return true
	}
	p := principalFrom(r)
	if missing := authz.MissingMarkings(p.Markings, rec.Markings); len(missing) > 0 {
		httpx.WriteError(w, r, authz.MarkingForbiddenError("MARKING_REQUIRED",
			fmt.Sprintf("dataset %q requires CBAC markings %v", rec.Name, missing),
			missing, "Dataset", rec.Name))
		return false
	}
	return true
}

func (h *Handler) listDatasets(w http.ResponseWriter, r *http.Request) {
	if !h.requireDatasets(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	items, err := h.pipelines.Datasets.ListDatasets(r.Context(), ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"datasets": items})
}

func (h *Handler) createDataset(w http.ResponseWriter, r *http.Request) {
	if !h.requireDatasets(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	var body struct {
		Name                  string                        `json:"name"`
		DisplayName           string                        `json:"displayName"`
		Description           string                        `json:"description"`
		DefaultBranch         string                        `json:"defaultBranch"`
		Markings              []string                      `json:"markings"`
		SchemaEvolutionPolicy string                        `json:"schemaEvolutionPolicy"`
		Schema                []pipeline.DatasetSchemaField `json:"schema"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	orgID := tenant.OrgFrom(r.Context())
	ns := pipeline.CatalogNamespaceFor(orgID, ont)
	var loc string
	if h.pipelines.Runner != nil {
		res, err := h.pipelines.Runner.CreateDataset(r.Context(), pipeline.RunnerDatasetRequest{
			OrgID:           orgID,
			Ontology:        ont,
			Namespace:       ns,
			Dataset:         body.Name,
			Schema:          body.Schema,
			SchemaEvolution: body.SchemaEvolutionPolicy,
		})
		if err != nil {
			writeRunnerError(w, r, "DATASET_CREATE_FAILED", err)
			return
		}
		if wl, ok := res["warehouseLocation"].(string); ok {
			loc = wl
		}
	} else if h.pipelines.RequireRunner {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "PIPELINE_RUNNER_UNAVAILABLE", "%s", pipeline.ErrRunnerUnavailable.Error()))
		return
	}

	p := principalFrom(r)
	just := requestJustificationHeader(r)
	var prevDataset *pipeline.DatasetRecord
	var removedDatasetMarks []string
	if existing, gerr := h.pipelines.Datasets.GetDataset(r.Context(), ont, body.Name); gerr == nil && existing != nil {
		prevDataset = existing
		var derr error
		removedDatasetMarks, derr = authz.CheckDeclassificationAuthority(p, existing.Markings, body.Markings, just)
		if derr != nil {
			httpx.WriteError(w, r, derr)
			return
		}
	}

	saved, err := h.pipelines.Datasets.UpsertDataset(r.Context(), pipeline.DatasetRecord{
		Ontology:              ont,
		Name:                  body.Name,
		DisplayName:           body.DisplayName,
		Description:           body.Description,
		CatalogNamespace:      ns,
		TableName:             body.Name,
		WarehouseLocation:     loc,
		DefaultBranch:         body.DefaultBranch,
		Markings:              body.Markings,
		SchemaEvolutionPolicy: body.SchemaEvolutionPolicy,
		CreatedBy:             p.ID,
	})
	if err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("DATASET_INVALID", "%s", err.Error()))
		return
	}
	if len(removedDatasetMarks) > 0 {
		if pool, perr := h.pgPool(); perr == nil && pool != nil {
			_, _ = audit.AppendCheckpointEvent(r.Context(), pool, audit.CheckpointEventInput{
				OrgID:         orgID,
				ScopeKind:     "MARKING_DECLASSIFY",
				Actor:         p.ID,
				ActorRoles:    p.Roles,
				ResourceType:  "Dataset",
				ResourceID:    saved.Name,
				ActionName:    "dataset.declassify",
				Justification: strings.TrimSpace(just),
				Outcome:       "ALLOWED",
				Metadata: map[string]any{
					"eventType":       "MARKING_DECLASSIFY",
					"ontology":        ont,
					"beforeMarkings":  authz.NormalizeMarkings(prevDataset.Markings),
					"afterMarkings":   authz.NormalizeMarkings(saved.Markings),
					"removedMarkings": removedDatasetMarks,
				},
			})
		}
	}
	httpx.WriteJSON(w, http.StatusCreated, saved)
}

func (h *Handler) getDataset(w http.ResponseWriter, r *http.Request) {
	if !h.requireDatasets(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "dataset")
	rec, err := h.pipelines.Datasets.GetDataset(r.Context(), ont, name)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("dataset %q not found", name))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	resp := map[string]any{"dataset": rec}
	if h.pipelines.Runner != nil {
		if info, ierr := h.pipelines.Runner.InspectDataset(r.Context(), pipeline.RunnerDatasetRequest{
			OrgID:     rec.OrgID,
			Ontology:  rec.Ontology,
			Namespace: rec.CatalogNamespace,
			Dataset:   rec.TableName,
		}); ierr == nil {
			resp["schema"] = info.Schema
			resp["snapshots"] = info.Snapshots
			resp["branches"] = info.Branches
			resp["currentSnapshotId"] = info.CurrentSnapshotID
			if info.WarehouseLocation != "" && rec.WarehouseLocation == "" {
				rec.WarehouseLocation = info.WarehouseLocation
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) deleteDataset(w http.ResponseWriter, r *http.Request) {
	if !h.requireDatasets(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "dataset")
	rec, err := h.pipelines.Datasets.GetDataset(r.Context(), ont, name)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("dataset %q not found", name))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if h.pipelines.Runner != nil {
		if err := h.pipelines.Runner.DeleteDataset(r.Context(), pipeline.RunnerDatasetRequest{
			OrgID:     rec.OrgID,
			Ontology:  rec.Ontology,
			Namespace: rec.CatalogNamespace,
			Dataset:   rec.TableName,
		}); err != nil {
			writeRunnerError(w, r, "DATASET_DELETE_FAILED", err)
			return
		}
	}
	if err := h.pipelines.Datasets.DeleteDataset(r.Context(), ont, rec.Name); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": rec.Name})
}

func (h *Handler) listDatasetSnapshots(w http.ResponseWriter, r *http.Request) {
	if !h.requireRunnerForDataset(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "dataset")
	rec, err := h.pipelines.Datasets.GetDataset(r.Context(), ont, name)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("dataset %q not found", name))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.enforceDatasetMarkings(w, r, rec) {
		return
	}
	info, err := h.pipelines.Runner.InspectDataset(r.Context(), pipeline.RunnerDatasetRequest{
		OrgID:     rec.OrgID,
		Ontology:  rec.Ontology,
		Namespace: rec.CatalogNamespace,
		Dataset:   rec.TableName,
	})
	if err != nil {
		writeRunnerError(w, r, "DATASET_SNAPSHOTS_FAILED", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"dataset":           rec.Name,
		"currentSnapshotId": info.CurrentSnapshotID,
		"snapshots":         info.Snapshots,
	})
}

func (h *Handler) previewDataset(w http.ResponseWriter, r *http.Request) {
	if !h.requireRunnerForDataset(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "dataset")
	rec, err := h.pipelines.Datasets.GetDataset(r.Context(), ont, name)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("dataset %q not found", name))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.enforceDatasetMarkings(w, r, rec) {
		return
	}
	branch := strings.TrimSpace(r.URL.Query().Get("branch"))
	snapID, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("snapshotId")), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}

	start := time.Now()
	prev, err := h.pipelines.Runner.PreviewDataset(r.Context(), pipeline.RunnerDatasetRequest{
		OrgID:      rec.OrgID,
		Ontology:   rec.Ontology,
		Namespace:  rec.CatalogNamespace,
		Dataset:    rec.TableName,
		Branch:     branch,
		SnapshotID: pipeline.SnapshotID(snapID),
		Limit:      limit,
	})
	if err != nil {
		writeRunnerError(w, r, "DATASET_PREVIEW_FAILED", err)
		return
	}

	// Level-3 MLPS read audit for dataset data preview / time-travel inspection.
	if h.readAudit != nil {
		p := principalFrom(r)
		evt := audit.ReadAuditEvent{
			OrgID:         tenant.OrgFrom(r.Context()),
			Ontology:      ont,
			Channel:       audit.ChannelFromRequest(r),
			Operation:     "DATASET_PREVIEW",
			Actor:         p.ID,
			ActorRoles:    p.Groups,
			IPAddr:        r.RemoteAddr,
			ObjectType:    "dataset:" + rec.Name,
			Sensitivity:   "INTERNAL",
			Markings:      rec.Markings,
			QueryHash:     audit.QueryHash(map[string]any{"dataset": rec.Name, "branch": branch, "snapshotId": prev.SnapshotID, "limit": limit}),
			ReturnedCount: len(prev.Rows),
			Outcome:       "ALLOWED",
			Metadata: map[string]any{
				"dataset":    rec.Name,
				"branch":     branch,
				"snapshotId": prev.SnapshotID,
				"durationMs": int(time.Since(start).Milliseconds()),
			},
		}
		if len(rec.Markings) > 0 {
			evt.Sensitivity = "RESTRICTED"
		}
		if _, aerr := h.readAudit.RecordRead(r.Context(), evt); aerr != nil {
			mode := audit.ModeFromEnv()
			if pgAudit, ok := h.readAudit.(*audit.PGReadAuditStore); ok {
				mode = pgAudit.ReadAuditModeForOrg(r.Context(), evt.OrgID)
			}
			if audit.ShouldFailClosed(evt, mode) {
				httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "READ_AUDIT_UNAVAILABLE", "mandatory read audit ledger write failed"))
				return
			}
		}
	}

	httpx.WriteJSON(w, http.StatusOK, prev)
}

func (h *Handler) listDatasetBranches(w http.ResponseWriter, r *http.Request) {
	if !h.requireRunnerForDataset(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "dataset")
	rec, err := h.pipelines.Datasets.GetDataset(r.Context(), ont, name)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("dataset %q not found", name))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.enforceDatasetMarkings(w, r, rec) {
		return
	}
	info, err := h.pipelines.Runner.InspectDataset(r.Context(), pipeline.RunnerDatasetRequest{
		OrgID:     rec.OrgID,
		Ontology:  rec.Ontology,
		Namespace: rec.CatalogNamespace,
		Dataset:   rec.TableName,
	})
	if err != nil {
		writeRunnerError(w, r, "DATASET_BRANCHES_FAILED", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"dataset": rec.Name, "branches": info.Branches})
}

func (h *Handler) createDatasetBranch(w http.ResponseWriter, r *http.Request) {
	if !h.requireRunnerForDataset(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "dataset")
	rec, err := h.pipelines.Datasets.GetDataset(r.Context(), ont, name)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("dataset %q not found", name))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var body struct {
		Branch     string              `json:"branch"`
		SnapshotID pipeline.SnapshotID `json:"snapshotId"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	br, err := h.pipelines.Runner.CreateBranch(r.Context(), pipeline.RunnerDatasetRequest{
		OrgID:      rec.OrgID,
		Ontology:   rec.Ontology,
		Namespace:  rec.CatalogNamespace,
		Dataset:    rec.TableName,
		Branch:     body.Branch,
		SnapshotID: body.SnapshotID,
	})
	if err != nil {
		writeRunnerError(w, r, "DATASET_BRANCH_CREATE_FAILED", err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, br)
}

func (h *Handler) mergeDatasetBranch(w http.ResponseWriter, r *http.Request) {
	if !h.requireRunnerForDataset(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "dataset")
	fromBranch := branchParam(r)
	rec, err := h.pipelines.Datasets.GetDataset(r.Context(), ont, name)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("dataset %q not found", name))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var body struct {
		TargetBranch string `json:"targetBranch"`
	}
	if r.ContentLength > 0 {
		_ = httpx.DecodeJSON(r, &body)
	}
	if body.TargetBranch == "" {
		body.TargetBranch = rec.DefaultBranch
	}
	res, err := h.pipelines.Runner.MergeBranch(r.Context(), pipeline.RunnerDatasetRequest{
		OrgID:        rec.OrgID,
		Ontology:     rec.Ontology,
		Namespace:    rec.CatalogNamespace,
		Dataset:      rec.TableName,
		FromBranch:   fromBranch,
		TargetBranch: body.TargetBranch,
	})
	if err != nil {
		writeRunnerError(w, r, "DATASET_MERGE_FAILED", err)
		return
	}
	if res != nil {
		pipeline.NoteBranchSnapshot(r.Context(), h.pipelines.Datasets, ont, rec.Name, body.TargetBranch, int64(res.SnapshotID))
	}
	if res != nil && res.SnapshotID > 0 && body.TargetBranch == rec.DefaultBranch {
		_ = h.pipelines.Datasets.UpdateDatasetSnapshot(r.Context(), ont, rec.Name, int64(res.SnapshotID), "")
		if h.orchestrator != nil {
			_, _ = h.orchestrator.OnDatasetSnapshotCommitted(r.Context(), ont, rec.Name, int64(res.SnapshotID), 0)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) rollbackDataset(w http.ResponseWriter, r *http.Request) {
	if !h.requireRunnerForDataset(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	name := chi.URLParam(r, "dataset")
	rec, err := h.pipelines.Datasets.GetDataset(r.Context(), ont, name)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("dataset %q not found", name))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var body struct {
		SnapshotID   pipeline.SnapshotID `json:"snapshotId"`
		TargetBranch string              `json:"targetBranch"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if body.TargetBranch == "" {
		body.TargetBranch = rec.DefaultBranch
	}
	res, err := h.pipelines.Runner.RollbackDataset(r.Context(), pipeline.RunnerDatasetRequest{
		OrgID:        rec.OrgID,
		Ontology:     rec.Ontology,
		Namespace:    rec.CatalogNamespace,
		Dataset:      rec.TableName,
		TargetBranch: body.TargetBranch,
		SnapshotID:   body.SnapshotID,
	})
	if err != nil {
		writeRunnerError(w, r, "DATASET_ROLLBACK_FAILED", err)
		return
	}
	pipeline.NoteBranchSnapshot(r.Context(), h.pipelines.Datasets, ont, rec.Name, body.TargetBranch, int64(body.SnapshotID))
	if body.TargetBranch == rec.DefaultBranch {
		_ = h.pipelines.Datasets.UpdateDatasetSnapshot(r.Context(), ont, rec.Name, int64(body.SnapshotID), "")
		if h.orchestrator != nil && int64(body.SnapshotID) > 0 {
			_, _ = h.orchestrator.OnDatasetSnapshotCommitted(r.Context(), ont, rec.Name, int64(body.SnapshotID), 0)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
