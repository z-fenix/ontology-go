package oms

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

// SetPipelineExecutor attaches the multi-source Pipeline Builder DAG executor & store.
func (h *Handler) SetPipelineExecutor(exec *pipeline.Executor) {
	h.pipelines = exec
	if h.svc != nil {
		h.svc.SetPipelineExecutor(exec)
	}
}

func (h *Handler) requirePipelines(w http.ResponseWriter, r *http.Request) bool {
	if h.pipelines == nil || h.pipelines.Store == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "PIPELINES_UNAVAILABLE", "pipeline builder store is not configured"))
		return false
	}
	return true
}

func (h *Handler) enforcePipelineCompass(w http.ResponseWriter, r *http.Request, ont, id, apiName string, requireEdit bool) bool {
	p := principalFrom(r)
	if strings.EqualFold(p.Kind, "SERVICE") {
		return true
	}
	g := h.compassGuard()
	if g == nil {
		return true
	}
	dec, err := g.Evaluate(r.Context(), h.compassSubject(r), compassguard.KindPipeline, ont, id, apiName)
	if err != nil {
		httpx.WriteError(w, r, err)
		return false
	}
	if !dec.Allowed {
		httpx.WriteError(w, r, dec.Err())
		return false
	}
	if requireEdit && dec.Mounted && !h.isOwner(r) && compassguard.RoleRank(dec.GrantedRole) < compassguard.RoleRank(compassguard.RoleEditor) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "COMPASS_ROLE_DENIED", "Compass EDITOR or OWNER role required to modify pipeline %q", id))
		return false
	}
	return true
}

func (h *Handler) listPipelineDefs(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	branch := requestBranch(r)
	ctx := tenant.WithBranch(r.Context(), branch)
	defs, err := h.pipelines.Store.ListDefinitions(ctx, ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if p := principalFrom(r); !strings.EqualFold(p.Kind, "SERVICE") {
		if g := h.compassGuard(); g != nil {
			if snap, serr := g.LoadSnapshot(r.Context(), compassguard.KindPipeline); serr == nil {
				subj := h.compassSubject(r)
				visible := make([]pipeline.PipelineDefinition, 0, len(defs))
				for _, d := range defs {
					if dec := snap.Evaluate(subj, compassguard.KindPipeline, ont, d.ID, d.APIName); dec.Allowed {
						visible = append(visible, d)
					}
				}
				defs = visible
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"branch": branch, "pipelines": defs})
}

func (h *Handler) upsertPipelineDef(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	ontName := chi.URLParam(r, "ont")
	branch := requestBranch(r)
	if branch != MainBranch && !h.requireOpenBranch(w, r, ontName, branch) {
		return
	}
	var def pipeline.PipelineDefinition
	if err := httpx.DecodeJSON(r, &def); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	def.Ontology = ontName
	def.Branch = branch
	def.CreatedBy = principalFrom(r).ID
	if !h.enforcePipelineCompass(w, r, ontName, def.ID, def.APIName, true) {
		return
	}
	ctx := tenant.WithBranch(r.Context(), branch)
	compiled, err := h.loadCompiledForBranch(ctx, ontName, branch)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	dag, err := pipeline.ValidateAndSortDAG(&def, compiled)
	if err != nil {
		var dwErr *pipeline.InvalidDeleteWhenError
		if errors.As(err, &dwErr) {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_DELETE_WHEN", "%s", err.Error()))
			return
		}
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_PIPELINE_DAG", "%s", err.Error()))
		return
	}
	if err := def.Triggers.Validate(); err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_PIPELINE_TRIGGER", "%s", err.Error()))
		return
	}
	// A saved pipeline can still be paused.
	if def.Status != "PAUSED" && def.Status != "DRAFT" {
		if err := pipeline.CheckPlatformTables(ctx, &def); err != nil {
			writeRunnerError(w, r, "INVALID_PIPELINE_DAG", err)
			return
		}
	}
	if def.TargetObjectType == "" && dag.OutputNode != nil {
		def.TargetObjectType = dag.OutputNode.Config.TargetObjectType
	}
	if h.orchestrator != nil && branch == MainBranch {
		if cerr := h.orchestrator.ValidatePipelineCandidate(ctx, def); cerr != nil {
			if pipeline.IsOrchestrationCycle(cerr) {
				code := "ORCHESTRATION_CYCLE_DETECTED"
				if len(def.Triggers.Upstreams) > 0 {
					code = "PIPELINE_TRIGGER_CYCLE"
				}
				httpx.WriteError(w, r, apperr.Conflict(code, "%s", cerr.Error()))
				return
			}
			httpx.WriteError(w, r, cerr)
			return
		}
	}
	saved, err := h.pipelines.Save(ctx, compiled, def)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func (h *Handler) getPipelineDef(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	id := chi.URLParam(r, "id")
	ctx := tenant.WithBranch(r.Context(), requestBranch(r))
	def, err := h.pipelines.Store.GetDefinition(ctx, ont, id)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("pipeline %q not found", id))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.enforcePipelineCompass(w, r, ont, def.ID, def.APIName, false) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, def)
}

func (h *Handler) deletePipelineDef(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	id := chi.URLParam(r, "id")
	branch := requestBranch(r)
	if branch != MainBranch && !h.requireOpenBranch(w, r, ont, branch) {
		return
	}
	ctx := tenant.WithBranch(r.Context(), branch)
	if def, lerr := h.pipelines.Store.GetDefinition(ctx, ont, id); lerr == nil && def != nil {
		if !h.enforcePipelineCompass(w, r, ont, def.ID, def.APIName, true) {
			return
		}
	} else if !h.enforcePipelineCompass(w, r, ont, id, id, true) {
		return
	}
	compiled, err := h.loadCompiledForBranch(ctx, ont, branch)
	if err != nil && !errors.Is(err, ErrNoActive) {
		httpx.WriteError(w, r, err)
		return
	}
	err = h.pipelines.Delete(ctx, compiled, ont, id)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("pipeline %q not found", id))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": id, "branch": branch})
}

func (h *Handler) previewPipelineDAG(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	ontName := chi.URLParam(r, "ont")
	id := chi.URLParam(r, "id")
	branch := requestBranch(r)
	ctx := pipeline.WithCallerHeaders(tenant.WithBranch(r.Context(), branch), r.Header)
	compiled, err := h.loadCompiledForBranch(ctx, ontName, branch)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var def *pipeline.PipelineDefinition
	if r.ContentLength > 0 {
		var override pipeline.PipelineDefinition
		if derr := httpx.DecodeJSON(r, &override); derr == nil && len(override.Nodes) > 0 {
			override.Ontology = ontName
			override.Branch = branch
			if override.ID == "" {
				override.ID = id
			}
			def = &override
		}
	}
	if def == nil {
		loaded, lerr := h.pipelines.Store.GetDefinition(ctx, ontName, id)
		if errors.Is(lerr, pipeline.ErrNotFound) {
			httpx.WriteError(w, r, apperr.NotFound("pipeline %q not found", id))
			return
		}
		if lerr != nil {
			httpx.WriteError(w, r, lerr)
			return
		}
		def = loaded
	}
	if !h.enforcePipelineCompass(w, r, ontName, def.ID, def.APIName, false) {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	res, err := h.pipelines.Preview(ctx, compiled, def, limit)
	if err != nil {
		var dwErr *pipeline.InvalidDeleteWhenError
		if errors.As(err, &dwErr) {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_DELETE_WHEN", "%s", err.Error()))
			return
		}
		writeRunnerError(w, r, "PIPELINE_PREVIEW_FAILED", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) runPipelineDAG(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	ontName := chi.URLParam(r, "ont")
	id := chi.URLParam(r, "id")
	branch := requestBranch(r)
	ctx := pipeline.WithCallerHeaders(tenant.WithBranch(r.Context(), branch), r.Header)
	compiled, err := h.loadCompiledForBranch(ctx, ontName, branch)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	def, err := h.pipelines.Store.GetDefinition(ctx, ontName, id)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("pipeline %q not found", id))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.enforcePipelineCompass(w, r, ontName, def.ID, def.APIName, true) {
		return
	}
	if pool, perr := h.pgPool(); perr == nil && pool != nil {
		if berr := CheckPipelineFinOpsHardCap(ctx, pool, ontName, def.ID, def.APIName); berr != nil {
			httpx.WriteError(w, r, berr)
			return
		}
	}
	if branch != MainBranch {
		// Draft branches MUST NEVER mutate production obj.* tables; only Iceberg branch outputs are permitted.
		cloned := *def
		cloned.Nodes = append([]pipeline.PipelineNode(nil), def.Nodes...)
		for i := range cloned.Nodes {
			if cloned.Nodes[i].Kind != pipeline.NodeOutput {
				continue
			}
			tk := strings.ToUpper(strings.TrimSpace(cloned.Nodes[i].Config.TargetKind))
			if tk == "" && cloned.Nodes[i].Config.DatasetName != "" && cloned.Nodes[i].Config.TargetObjectType == "" {
				tk = pipeline.TargetIcebergDataset
			}
			if tk != pipeline.TargetIcebergDataset {
				httpx.WriteError(w, r, apperr.Conflict("BRANCH_PIPELINE_OBJECT_WRITE_FORBIDDEN",
					"pipelines on draft branch %q cannot materialize into production OBJECT_TYPE tables; use read-only preview or write to an Iceberg dataset branch", branch))
				return
			}
			// Isolate Iceberg snapshot commits onto the branch ref so main snapshots are untouched.
			cloned.Nodes[i].Config.DatasetBranch = branch
		}
		def = &cloned
	}
	run, err := h.pipelines.Run(ctx, compiled, def, principalFrom(r).ID)
	if err != nil && run == nil {
		writeRunnerError(w, r, "PIPELINE_RUN_FAILED", err)
		return
	}
	status := http.StatusOK
	if run != nil && (run.Status == "QUEUED" || run.Status == "RUNNING") {
		status = http.StatusAccepted
	}
	httpx.WriteJSON(w, status, run)
}

func (h *Handler) listPipelineDAGRuns(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	id := chi.URLParam(r, "id")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := h.pipelines.Store.ListRuns(r.Context(), ont, id, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.isOwner(r) { // error texts and the reasons of rejected rows quote values, like the quarantine list
		for i := range runs {
			runs[i].ErrorMessage = ""
			for j := range runs[i].Outputs {
				runs[i].Outputs[j].ErrorMessage = ""
			}
			for j := range runs[i].QualityReport.Rules {
				runs[i].QualityReport.Rules[j].SampleReasons = nil
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (h *Handler) listPipelineDAGRunOutputs(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	runID := chi.URLParam(r, "runId")
	outputs, err := h.pipelines.Store.ListRunOutputs(r.Context(), ont, runID)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("pipeline run %q not found", runID))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.isOwner(r) {
		for i := range outputs {
			outputs[i].ErrorMessage = ""
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"runId": runID, "outputs": outputs})
}

func (h *Handler) listPipelineQuarantine(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	ont := chi.URLParam(r, "ont")
	pipelineID := strings.TrimSpace(r.URL.Query().Get("pipelineId"))
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, err := h.pipelines.Store.ListQuarantineRows(r.Context(), ont, pipelineID, status, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"rows": rows})
}

func (h *Handler) replayPipelineQuarantine(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	ontName := chi.URLParam(r, "ont")
	rowID := chi.URLParam(r, "rowId")
	compiled, err := h.store.GetActiveCompiled(r.Context(), ontName)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var body struct {
		RowPayload map[string]any `json:"rowPayload"`
	}
	if r.ContentLength > 0 {
		if err := httpx.DecodeJSON(r, &body); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	updated, err := h.pipelines.ReplayQuarantineRow(r.Context(), compiled, ontName, rowID, body.RowPayload, principalFrom(r).ID)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("quarantine row %q not found", rowID))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, apperr.New(http.StatusUnprocessableEntity, "QUARANTINE_REPLAY_REJECTED", "%s", err.Error()))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, updated)
}

func (h *Handler) discardPipelineQuarantine(w http.ResponseWriter, r *http.Request) {
	if !h.requirePipelines(w, r) {
		return
	}
	rowID := chi.URLParam(r, "rowId")
	updated, err := h.pipelines.Store.UpdateQuarantineStatus(r.Context(), rowID, "DISCARDED", principalFrom(r).ID, nil)
	if errors.Is(err, pipeline.ErrNotFound) {
		httpx.WriteError(w, r, apperr.NotFound("quarantine row %q not found", rowID))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, updated)
}
