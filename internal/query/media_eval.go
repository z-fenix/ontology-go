package query

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
)

func (h *Handler) mediaCallerCtx(w http.ResponseWriter, r *http.Request) (context.Context, Caller, bool) {
	c, ok := h.caller(w, r)
	if !ok {
		return nil, Caller{}, false
	}
	return callerCtx(r.Context(), c), c, true
}

func (h *Handler) listMediaEvalSuites(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	ctx, c, ok := h.mediaCallerCtx(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	ms, err := h.Service.Media.GetMediaSet(ctx, ont, msID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !authz.SatisfiesMarkings(c.Markings, ms.Markings) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "MEDIA_SET_FORBIDDEN", "caller markings do not satisfy media set markings"))
		return
	}
	suites, err := h.Service.Media.ListExtractionEvalSuites(ctx, ont, msID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"suites": suites})
}

func (h *Handler) createMediaEvalSuite(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	ctx, c, ok := h.mediaCallerCtx(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	var req media.UpsertExtractionEvalSuiteRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	suite, err := h.Service.Media.CreateExtractionEvalSuite(ctx, ont, msID, c.ID, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, suite)
}

func (h *Handler) updateMediaEvalSuite(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	ctx, c, ok := h.mediaCallerCtx(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	suiteID := chi.URLParam(r, "suiteId")
	var req media.UpsertExtractionEvalSuiteRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	suite, err := h.Service.Media.UpdateExtractionEvalSuite(ctx, ont, msID, suiteID, c.ID, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, suite)
}

func (h *Handler) deleteMediaEvalSuite(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	ctx, _, ok := h.mediaCallerCtx(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	suiteID := chi.URLParam(r, "suiteId")
	if err := h.Service.Media.DeleteExtractionEvalSuite(ctx, ont, msID, suiteID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": suiteID})
}

func (h *Handler) listMediaEvalCases(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	ctx, _, ok := h.mediaCallerCtx(w, r)
	if !ok {
		return
	}
	msID := chi.URLParam(r, "mediaSetId")
	suiteID := chi.URLParam(r, "suiteId")
	cases, err := h.Service.Media.ListExtractionEvalCases(ctx, msID, suiteID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"cases": cases})
}

func (h *Handler) createMediaEvalCase(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	ctx, _, ok := h.mediaCallerCtx(w, r)
	if !ok {
		return
	}
	msID := chi.URLParam(r, "mediaSetId")
	suiteID := chi.URLParam(r, "suiteId")
	var req media.CreateExtractionEvalCaseRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ec, err := h.Service.Media.CreateExtractionEvalCase(ctx, msID, suiteID, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, ec)
}

func (h *Handler) deleteMediaEvalCase(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	ctx, _, ok := h.mediaCallerCtx(w, r)
	if !ok {
		return
	}
	msID := chi.URLParam(r, "mediaSetId")
	suiteID := chi.URLParam(r, "suiteId")
	caseID := chi.URLParam(r, "caseId")
	if err := h.Service.Media.DeleteExtractionEvalCase(ctx, msID, suiteID, caseID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": caseID})
}

func (h *Handler) runMediaEvalSuite(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	ctx, c, ok := h.mediaCallerCtx(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	suiteID := chi.URLParam(r, "suiteId")

	var req media.RunExtractionEvalRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	mode := strings.ToLower(strings.TrimSpace(req.ProviderMode))
	if mode == "" {
		mode = strings.ToLower(strings.TrimSpace(r.Header.Get(media.HeaderAIProviderMode)))
	}
	if mode == "" {
		mode = media.VisionModeLive
	}
	if mode != media.VisionModeLive && mode != media.VisionModeReplay {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_PROVIDER_MODE", "providerMode must be 'live' or 'replay'"))
		return
	}

	suite, err := h.Service.Media.GetExtractionEvalSuite(ctx, ont, msID, suiteID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	cases, err := h.Service.Media.ListExtractionEvalCases(ctx, msID, suiteID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if len(cases) == 0 {
		httpx.WriteError(w, r, apperr.BadRequest("EVAL_SUITE_EMPTY", "eval suite %q has no golden cases", suite.Name))
		return
	}

	models := req.Models
	if len(models) == 0 {
		models = []string{"default"}
	}
	variants := req.PromptVariants
	if len(variants) == 0 {
		variants = []media.EvalPromptVariant{{Name: "baseline", Instructions: ""}}
	}

	compiled, err := h.Service.ontology(ctx, nil)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	// Strictly fail closed in live mode if no live Vision API key / URL is configured (never fabricate results).
	visionExec := h.Service.Vision
	if visionExec == nil {
		visionExec = &media.VisionExtractor{Provider: "openai"}
	}
	if mode == media.VisionModeLive && (visionExec == nil || strings.TrimSpace(visionExec.APIKeyRef) == "") {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "VISION_PROVIDER_UNAVAILABLE",
			"live MediaEval requires a configured Vision provider (set ONTO_VISION_API_KEY / ONTO_VISION_URL, or explicitly pass providerMode: 'replay')"))
		return
	}

	var allCaseResults []media.ExtractionEvalCaseScore
	var matrixCells []media.ExtractionEvalMatrixCell
	bestF1 := -1.0
	bestPrec := 0.0
	bestRec := 0.0
	bestModel := models[0]
	bestVariant := variants[0].Name

	for _, m := range models {
		for _, pv := range variants {
			var sumP, sumR, sumF1, sumRootF1, sumChildF1 float64
			for _, ec := range cases {
				var predFields map[string]any
				var predSub *media.SubgraphExtractionPayload
				if mode == media.VisionModeReplay {
					if ec.ReplayFixture != nil {
						out := *ec.ReplayFixture
						if v, ok := out.Variants[m+":"+pv.Name]; ok {
							out = v
						} else if v, ok := out.Variants[pv.Name]; ok {
							out = v
						} else if v, ok := out.Variants[m]; ok {
							out = v
						}
						predFields = out.Fields
						predSub = out.SubgraphPayload
					} else {
						// Fallback in explicit replay mode: invoke deterministic replay extractor against document chunks.
						doc, derr := h.Service.Media.GetDocument(ctx, ont, ec.DocumentID, c.Markings)
						if derr != nil {
							httpx.WriteError(w, r, derr)
							return
						}
						chunks, cerr := h.Service.Media.ListChunks(ctx, ont, doc.ID, c.Markings)
						if cerr != nil {
							httpx.WriteError(w, r, cerr)
							return
						}
						extOut, eerr := visionExec.Extract(ctx, compiled, doc, chunks, nil, media.ExtractDraftRequest{
							MediaSetID:        msID,
							DocumentID:        doc.ID,
							TargetActionType:  suite.TargetActionType,
							ExtractionMode:    suite.ExtractionMode,
							SubgraphBlueprint: suite.SubgraphBlueprint,
							ProviderMode:      media.VisionModeReplay,
							Model:             m,
							Instructions:      pv.Instructions,
						})
						if eerr != nil {
							httpx.WriteError(w, r, eerr)
							return
						}
						predFields = extOut.Fields
						predSub = extOut.SubgraphPayload
					}
				} else {
					doc, derr := h.Service.Media.GetDocument(ctx, ont, ec.DocumentID, c.Markings)
					if derr != nil {
						httpx.WriteError(w, r, derr)
						return
					}
					chunks, cerr := h.Service.Media.ListChunks(ctx, ont, doc.ID, c.Markings)
					if cerr != nil {
						httpx.WriteError(w, r, cerr)
						return
					}
					var rawBytes []byte
					if content, cerr := h.Service.Media.GetDocumentContent(ctx, ont, doc.ID, c.Markings); cerr == nil && content != nil {
						rawBytes = content.Data
					}
					extOut, eerr := visionExec.Extract(ctx, compiled, doc, chunks, rawBytes, media.ExtractDraftRequest{
						MediaSetID:        msID,
						DocumentID:        doc.ID,
						TargetActionType:  suite.TargetActionType,
						ExtractionMode:    suite.ExtractionMode,
						SubgraphBlueprint: suite.SubgraphBlueprint,
						ProviderMode:      media.VisionModeLive,
						Model:             m,
						Instructions:      pv.Instructions,
					})
					if eerr != nil {
						httpx.WriteError(w, r, eerr)
						return
					}
					predFields = extOut.Fields
					predSub = extOut.SubgraphPayload
				}

				cs := media.ScoreExtractionCase(*suite, ec, m, pv.Name, predFields, predSub)
				allCaseResults = append(allCaseResults, cs)
				caseP := cs.RootPrecision
				caseR := cs.RootRecall
				if suite.ExtractionMode == media.ExtractionModeSubgraph && (cs.ExpectedRows > 0 || cs.PredictedRows > 0) {
					if cs.ExpectedFields > 0 {
						caseP = 0.5*cs.RootPrecision + 0.5*cs.ChildPrecision
						caseR = 0.5*cs.RootRecall + 0.5*cs.ChildRecall
					} else {
						caseP = cs.ChildPrecision
						caseR = cs.ChildRecall
					}
				}
				sumP += caseP
				sumR += caseR
				sumF1 += cs.OverallF1
				sumRootF1 += cs.RootF1
				sumChildF1 += cs.ChildF1
			}
			n := float64(len(cases))
			cell := media.ExtractionEvalMatrixCell{
				Model:         m,
				PromptVariant: pv.Name,
				CasesTotal:    len(cases),
				Precision:     math.Round((sumP/n)*10000) / 10000,
				Recall:        math.Round((sumR/n)*10000) / 10000,
				F1:            math.Round((sumF1/n)*10000) / 10000,
				RootF1:        math.Round((sumRootF1/n)*10000) / 10000,
				ChildRowF1:    math.Round((sumChildF1/n)*10000) / 10000,
			}
			matrixCells = append(matrixCells, cell)
			if cell.F1 > bestF1 {
				bestF1 = cell.F1
				bestPrec = cell.Precision
				bestRec = cell.Recall
				bestModel = m
				bestVariant = pv.Name
			}
		}
	}

	pipeID := strings.TrimSpace(req.PipelineID)
	if pipeID == "" {
		pipeID = suite.PipelineID
	}
	saved, err := h.Service.Media.SaveExtractionEvalRun(ctx, media.ExtractionEvalRun{
		Ontology:          ont,
		MediaSetID:        msID,
		SuiteID:           suiteID,
		PipelineID:        pipeID,
		ProviderMode:      mode,
		Models:            models,
		PromptVariants:    variants,
		MatrixCells:       matrixCells,
		CaseResults:       allCaseResults,
		OverallPrecision:  bestPrec,
		OverallRecall:     bestRec,
		OverallF1:         bestF1,
		BestModel:         bestModel,
		BestPromptVariant: bestVariant,
		Status:            "SUCCEEDED",
		TriggeredBy:       c.ID,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func (h *Handler) listMediaEvalRuns(w http.ResponseWriter, r *http.Request) {
	if !h.requireMedia(w, r) {
		return
	}
	ctx, _, ok := h.mediaCallerCtx(w, r)
	if !ok {
		return
	}
	ont := chi.URLParam(r, "ont")
	msID := chi.URLParam(r, "mediaSetId")
	suiteID := strings.TrimSpace(r.URL.Query().Get("suiteId"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := h.Service.Media.ListExtractionEvalRuns(ctx, ont, msID, suiteID, limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

var _ = fmt.Sprintf
