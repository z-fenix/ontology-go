package agent

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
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
		Suite         *EvalSuite `json:"suite"`
		SuiteYAML     string     `json:"suiteYaml"`
		ProviderMode  string     `json:"providerMode"`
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
	run, err := h.Runtime.RunEvalSuite(r.Context(), caller, *suite, EvalRunOptions{
		ProviderMode:  mode,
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
