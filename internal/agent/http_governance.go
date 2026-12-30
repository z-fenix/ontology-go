package agent

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/tenant"
)

func (h *Handler) executeLogic(w http.ResponseWriter, r *http.Request, caller Caller) {
	var req LogicExecuteRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	req.Ontology = chi.URLParam(r, "ont")
	req.FunctionName = chi.URLParam(r, "fn")
	if req.ProviderMode == "" {
		if hdr := strings.TrimSpace(r.Header.Get(HeaderProviderMode)); hdr != "" {
			req.ProviderMode = hdr
		}
	}
	if req.ScenarioID == "" {
		req.ScenarioID = strings.TrimSpace(r.Header.Get("X-Onto-Scenario"))
	}
	res, err := h.Runtime.ExecuteLogic(r.Context(), caller, req)
	if err != nil {
		writeLogicErr(w, err)
		return
	}
	if res.ProviderMode != "" {
		w.Header().Set(HeaderProviderMode, res.ProviderMode)
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) listEvalSuites(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	var stored []EvalSuite
	if h.Runtime.Evals != nil {
		var err error
		stored, err = h.Runtime.Evals.ListSuites(r.Context(), ont)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "EVAL_LIST_FAILED", "message": err.Error()})
			return
		}
	}
	seen := map[string]bool{}
	out := make([]EvalSuite, 0, len(stored)+len(h.Runtime.DiskEvalSuites))
	for _, s := range stored {
		seen[s.Ontology+":"+s.Name] = true
		out = append(out, s)
	}
	for _, ds := range h.Runtime.DiskEvalSuites {
		if ont != "" && ds.Ontology != ont {
			continue
		}
		if seen[ds.Ontology+":"+ds.Name] {
			continue
		}
		out = append(out, ds)
	}
	writeJSON(w, http.StatusOK, map[string]any{"suites": out})
}

func (h *Handler) upsertEvalSuite(w http.ResponseWriter, r *http.Request, caller Caller) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_BODY", "message": err.Error()})
		return
	}
	var suite *EvalSuite
	var direct EvalSuite
	if err := json.Unmarshal(raw, &direct); err == nil && direct.Name != "" {
		suite = normalizeEvalSuite(&direct)
	} else {
		suite, err = ParseEvalSuiteYAML(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_EVAL_SUITE", "message": err.Error()})
			return
		}
	}
	old, err := h.Runtime.editableSuite(r.Context(), caller, suite)
	if err != nil {
		if !writeDenied(w, err, "FORBIDDEN") {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "EVAL_UPSERT_FAILED", "message": err.Error()})
		}
		return
	}
	suite.CreatedBy = caller.ID
	if old != nil {
		suite.CreatedBy = old.CreatedBy
	}
	saved, err := h.Runtime.Evals.UpsertSuite(r.Context(), *suite)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "EVAL_UPSERT_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (h *Handler) runEvalSuite(w http.ResponseWriter, r *http.Request, caller Caller) {
	var body struct {
		SuiteID       string     `json:"suiteId"`
		SuiteName     string     `json:"suiteName"`
		Ontology      string     `json:"ontology"`
		Branch        string     `json:"branch"`
		Suite         *EvalSuite `json:"suite"`
		SuiteYAML     string     `json:"suiteYaml"`
		ProviderMode  string     `json:"providerMode"`
		JudgeMode     string     `json:"judgeMode"`
		Model         string     `json:"model"`
		PromptVersion string     `json:"promptVersion"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	var suite *EvalSuite
	switch {
	case body.Suite != nil:
		suite = normalizeEvalSuite(body.Suite)
	case strings.TrimSpace(body.SuiteYAML) != "":
		var err error
		suite, err = ParseEvalSuiteYAML([]byte(body.SuiteYAML))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_EVAL_SUITE", "message": err.Error()})
			return
		}
	case body.SuiteID != "":
		if h.Runtime.Evals != nil {
			if s, err := h.Runtime.Evals.GetSuite(r.Context(), body.SuiteID); err == nil {
				suite = s
			}
		}
		if suite == nil {
			for i := range h.Runtime.DiskEvalSuites {
				if h.Runtime.DiskEvalSuites[i].ID == body.SuiteID {
					cp := h.Runtime.DiskEvalSuites[i]
					suite = &cp
					break
				}
			}
		}
	case body.SuiteName != "":
		if h.Runtime.Evals != nil {
			if list, err := h.Runtime.Evals.ListSuites(r.Context(), body.Ontology); err == nil {
				for i := range list {
					if list[i].Name == body.SuiteName {
						cp := list[i]
						suite = &cp
						break
					}
				}
			}
		}
		if suite == nil {
			for i := range h.Runtime.DiskEvalSuites {
				ds := h.Runtime.DiskEvalSuites[i]
				if ds.Name == body.SuiteName && (body.Ontology == "" || ds.Ontology == body.Ontology) {
					cp := ds
					suite = &cp
					break
				}
			}
		}
	}
	if suite == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "EVAL_SUITE_NOT_FOUND", "message": "requested eval suite not found"})
		return
	}
	if writeDenied(w, caller.mayUse(suite.Ontology), "") {
		return
	}
	mode := body.ProviderMode
	if mode == "" {
		mode = strings.TrimSpace(r.Header.Get(HeaderProviderMode))
	}
	evalCtx := r.Context()
	if br := strings.TrimSpace(body.Branch); br != "" {
		evalCtx = tenant.WithBranch(evalCtx, br)
	}
	run, err := h.Runtime.RunEvalSuite(evalCtx, caller, *suite, EvalRunOptions{
		ProviderMode:  mode,
		JudgeMode:     body.JudgeMode,
		Model:         body.Model,
		PromptVersion: body.PromptVersion,
	})
	if err != nil {
		writeLogicErr(w, err)
		return
	}
	if run.ProviderMode != "" {
		w.Header().Set(HeaderProviderMode, run.ProviderMode)
	}
	writeJSON(w, http.StatusOK, run)
}

func (h *Handler) listEvalRuns(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	suiteName := strings.TrimSpace(r.URL.Query().Get("suite"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := h.Runtime.Evals.ListRuns(r.Context(), ont, suiteName, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "EVAL_RUNS_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (h *Handler) runEvalMatrix(w http.ResponseWriter, r *http.Request, caller Caller) {
	suiteIDOrName := strings.TrimSpace(chi.URLParam(r, "id"))
	var rawBody struct {
		Ontology       string            `json:"ontology"`
		Branch         string            `json:"branch"`
		ProviderMode   string            `json:"providerMode"`
		JudgeMode      string            `json:"judgeMode"`
		Models         []json.RawMessage `json:"models"`
		PromptVersions []json.RawMessage `json:"promptVersions"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&rawBody); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	ontFilter := strings.TrimSpace(rawBody.Ontology)
	if ontFilter == "" {
		ontFilter = strings.TrimSpace(r.URL.Query().Get("ontology"))
	}

	var suite *EvalSuite
	if h.Runtime.Evals != nil {
		if s, err := h.Runtime.Evals.GetSuite(r.Context(), suiteIDOrName); err == nil {
			suite = s
		}
		if suite == nil {
			if list, err := h.Runtime.Evals.ListSuites(r.Context(), ontFilter); err == nil {
				for i := range list {
					if list[i].Name == suiteIDOrName {
						cp := list[i]
						suite = &cp
						break
					}
				}
			}
		}
	}
	if suite == nil {
		for i := range h.Runtime.DiskEvalSuites {
			ds := h.Runtime.DiskEvalSuites[i]
			if ds.ID == suiteIDOrName || (ds.Name == suiteIDOrName && (ontFilter == "" || ds.Ontology == ontFilter)) {
				cp := ds
				suite = &cp
				break
			}
		}
	}
	if suite == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "EVAL_SUITE_NOT_FOUND", "message": "requested eval suite not found"})
		return
	}
	if writeDenied(w, caller.mayUse(suite.Ontology), "") {
		return
	}

	models := make([]EvalMatrixModelSpec, 0, len(rawBody.Models))
	for _, rm := range rawBody.Models {
		var s string
		if json.Unmarshal(rm, &s) == nil && strings.TrimSpace(s) != "" {
			models = append(models, ParseModelSpecString(s))
			continue
		}
		var obj EvalMatrixModelSpec
		if err := json.Unmarshal(rm, &obj); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_MATRIX_MODEL", "message": err.Error()})
			return
		}
		models = append(models, obj)
	}

	prompts := make([]EvalMatrixPromptSpec, 0, len(rawBody.PromptVersions))
	for _, rp := range rawBody.PromptVersions {
		var s string
		if json.Unmarshal(rp, &s) == nil && strings.TrimSpace(s) != "" {
			st := strings.TrimSpace(s)
			if strings.HasPrefix(st, "prv_") {
				prompts = append(prompts, EvalMatrixPromptSpec{ID: st})
			} else {
				prompts = append(prompts, EvalMatrixPromptSpec{VersionTag: st})
			}
			continue
		}
		var obj EvalMatrixPromptSpec
		if err := json.Unmarshal(rp, &obj); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_MATRIX_PROMPT", "message": err.Error()})
			return
		}
		prompts = append(prompts, obj)
	}

	mode := strings.TrimSpace(rawBody.ProviderMode)
	if mode == "" {
		mode = strings.TrimSpace(r.Header.Get(HeaderProviderMode))
	}
	evalCtx := r.Context()
	if br := strings.TrimSpace(rawBody.Branch); br != "" {
		evalCtx = tenant.WithBranch(evalCtx, br)
	}
	res, err := h.Runtime.RunEvalMatrix(evalCtx, caller, *suite, EvalMatrixRequest{
		Ontology:       suite.Ontology,
		Branch:         rawBody.Branch,
		ProviderMode:   mode,
		JudgeMode:      rawBody.JudgeMode,
		Models:         models,
		PromptVersions: prompts,
	})
	if err != nil {
		writeLogicErr(w, err)
		return
	}
	if res.ProviderMode != "" {
		w.Header().Set(HeaderProviderMode, res.ProviderMode)
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) listEvalMatrixRuns(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	ms, ok := h.Runtime.Evals.(EvalMatrixStore)
	if !ok || ms == nil {
		writeJSON(w, http.StatusOK, map[string]any{"runs": []EvalMatrixRun{}})
		return
	}
	suiteID := strings.TrimSpace(r.URL.Query().Get("suiteId"))
	if suiteID == "" {
		suiteID = strings.TrimSpace(r.URL.Query().Get("suite"))
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := ms.ListMatrixRuns(r.Context(), ont, suiteID, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "EVAL_MATRIX_LIST_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (h *Handler) getEvalMatrixRun(w http.ResponseWriter, r *http.Request, caller Caller) {
	ms, ok := h.Runtime.Evals.(EvalMatrixStore)
	if !ok || ms == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "EVAL_MATRIX_NOT_FOUND", "message": "matrix run not found"})
		return
	}
	run, err := ms.GetMatrixRun(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "EVAL_MATRIX_NOT_FOUND", "message": "matrix run not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "EVAL_MATRIX_GET_FAILED", "message": err.Error()})
		return
	}
	if writeDenied(w, caller.mayUse(run.Ontology), "") {
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (h *Handler) listOnlineEvalPolicies(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	if h.Runtime.OnlineEvals == nil {
		writeJSON(w, http.StatusOK, map[string]any{"policies": []OnlineEvalPolicy{}})
		return
	}
	list, err := h.Runtime.OnlineEvals.ListOnlinePolicies(r.Context(), ont)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "ONLINE_EVAL_LIST_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policies": list})
}

func (h *Handler) upsertOnlineEvalPolicy(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.OnlineEvals == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "ONLINE_EVAL_UNAVAILABLE", "message": "online eval store unavailable"})
		return
	}
	var p OnlineEvalPolicy
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	if idParam := chi.URLParam(r, "id"); idParam != "" {
		p.ID = idParam
	}
	if writeDenied(w, caller.mayUse(p.Ontology), "") {
		return
	}
	if !h.Runtime.isAdmin(caller) && !caller.HasGroup("approvers") {
		writeJSON(w, http.StatusForbidden, map[string]any{"errorCode": "FORBIDDEN", "message": "admin or approver role required to manage online eval policies"})
		return
	}
	p.CreatedBy = caller.ID
	saved, err := h.Runtime.OnlineEvals.UpsertOnlinePolicy(r.Context(), p)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_ONLINE_EVAL_POLICY", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (h *Handler) deleteOnlineEvalPolicy(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.OnlineEvals == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "ONLINE_EVAL_UNAVAILABLE", "message": "online eval store unavailable"})
		return
	}
	if !h.Runtime.isAdmin(caller) && !caller.HasGroup("approvers") {
		writeJSON(w, http.StatusForbidden, map[string]any{"errorCode": "FORBIDDEN", "message": "admin or approver role required to delete online eval policies"})
		return
	}
	id := chi.URLParam(r, "id")
	if err := h.Runtime.OnlineEvals.DeleteOnlinePolicy(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "NOT_FOUND", "message": "online eval policy not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "ONLINE_EVAL_DELETE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (h *Handler) sampleOnlineEvalNow(w http.ResponseWriter, r *http.Request, caller Caller) {
	id := chi.URLParam(r, "id")
	var body struct {
		SourceID      string                 `json:"sourceId"`
		InputPayload  any                    `json:"inputPayload"`
		OutputPayload any                    `json:"outputPayload"`
		ReplayFixture *LLMJudgeReplayFixture `json:"replayFixture"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	res, err := h.Runtime.ExecuteOnlinePolicyNow(r.Context(), caller, id, OnlineEvalSample{
		SourceID:      body.SourceID,
		InputPayload:  body.InputPayload,
		OutputPayload: body.OutputPayload,
		ReplayFixture: body.ReplayFixture,
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "NOT_FOUND", "message": "online eval policy not found"})
			return
		}
		if writeDenied(w, err, "FORBIDDEN") {
			return
		}
		var lerr *LogicError
		if errors.As(err, &lerr) {
			writeLogicErr(w, err)
			return
		}
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"errorCode": "ONLINE_EVAL_SKIPPED", "message": err.Error(), "result": res})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) listOnlineEvalResults(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	if h.Runtime.OnlineEvals == nil {
		writeJSON(w, http.StatusOK, map[string]any{"results": []OnlineEvalResult{}, "summary": OnlineEvalSummary{}})
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	policyID := strings.TrimSpace(r.URL.Query().Get("policyId"))
	results, err := h.Runtime.OnlineEvals.ListOnlineResults(r.Context(), OnlineEvalResultFilter{
		Ontology:   ont,
		PolicyID:   policyID,
		TargetKind: strings.TrimSpace(r.URL.Query().Get("targetKind")),
		TargetName: strings.TrimSpace(r.URL.Query().Get("targetName")),
		OnlyFailed: r.URL.Query().Get("onlyFailed") == "true",
		Limit:      limit,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "ONLINE_EVAL_RESULTS_FAILED", "message": err.Error()})
		return
	}
	minAvg := 0.70
	if policyID != "" {
		if pol, perr := h.Runtime.OnlineEvals.GetOnlinePolicy(r.Context(), policyID); perr == nil && pol.AlertMinAvgScore > 0 {
			minAvg = pol.AlertMinAvgScore
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"results": results,
		"summary": ComputeOnlineEvalSummary(results, minAvg),
	})
}

func (h *Handler) listQuotas(w http.ResponseWriter, r *http.Request, _ Caller) {
	policies, err := h.Runtime.Quotas.ListPolicies(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "QUOTA_LIST_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policies": policies})
}

func (h *Handler) upsertQuota(w http.ResponseWriter, r *http.Request, _ Caller) {
	var p QuotaPolicy
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	saved, err := h.Runtime.Quotas.UpsertPolicy(r.Context(), p)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_QUOTA_POLICY", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (h *Handler) deleteQuota(w http.ResponseWriter, r *http.Request, _ Caller) {
	id := chi.URLParam(r, "id")
	if err := h.Runtime.Quotas.DeletePolicy(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "NOT_FOUND", "message": "quota policy not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "QUOTA_DELETE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (h *Handler) usageSummary(w http.ResponseWriter, r *http.Request, _ Caller) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	sum, err := h.Runtime.Quotas.SummarizeUsage(r.Context(), days, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "USAGE_SUMMARY_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func writeLogicErr(w http.ResponseWriter, err error) {
	var qerr *QuotaExceededError
	if errors.As(err, &qerr) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"errorCode": "AI_QUOTA_EXCEEDED",
			"message":   qerr.Error(),
			"details":   qerr,
		})
		return
	}
	var verr *ModelVisionUnsupportedError
	if errors.As(err, &verr) {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"errorCode": "MODEL_VISION_UNSUPPORTED",
			"message":   verr.Error(),
		})
		return
	}
	var lerr *LogicError
	if errors.As(err, &lerr) {
		status := lerr.Status
		if status <= 0 {
			status = http.StatusInternalServerError
		}
		writeJSON(w, status, map[string]any{
			"errorCode": lerr.Code,
			"message":   lerr.Message,
			"details":   lerr.Details,
		})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]any{
		"errorCode": "INTERNAL_ERROR",
		"message":   err.Error(),
	})
}
