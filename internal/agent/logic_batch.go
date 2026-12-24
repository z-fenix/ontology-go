package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// MaxLogicBatchRows enforces the upper row budget for a single pipeline AIP_LOGIC batch invocation.
	MaxLogicBatchRows = 5000
	// DefaultLogicBatchConcurrency is the default bounded parallel worker count for AIP_LOGIC batches.
	DefaultLogicBatchConcurrency = 4
	// MaxLogicBatchConcurrency is the maximum permitted worker count for AIP_LOGIC batches.
	MaxLogicBatchConcurrency = 16
)

// LogicBatchRowInput carries one pipeline row's mapped parameters for batch AIP Logic execution.
type LogicBatchRowInput struct {
	RowIndex        int                    `json:"rowIndex"`
	RowPK           string                 `json:"rowPk,omitempty"`
	Parameters      map[string]any         `json:"parameters"`
	ResolvedObjects map[string]any         `json:"resolvedObjects,omitempty"`
	ReplayFixture   *spec.LLMReplayFixture `json:"replayFixture,omitempty"`
}

// LogicBatchRequest executes a declared read-only AIP Logic function across a bounded batch of rows.
type LogicBatchRequest struct {
	Rows                 []LogicBatchRowInput `json:"rows"`
	ProviderMode         string               `json:"providerMode,omitempty"` // live (default) | replay
	Provider             string               `json:"provider,omitempty"`
	Model                string               `json:"model,omitempty"`
	PromptVersion        string               `json:"promptVersion,omitempty"`
	MaxRows              int                  `json:"maxRows,omitempty"`     // 1..5000 (default 5000)
	Concurrency          int                  `json:"concurrency,omitempty"` // 1..16 (default 4)
	OnError              string               `json:"onError,omitempty"`     // FAIL (default) | QUARANTINE
	ScenarioID           string               `json:"scenarioId,omitempty"`
	LiveProviderOverride Provider             `json:"-"`
}

// LogicBatchRowResult carries the per-row structured output or error details of an AIP_LOGIC batch.
type LogicBatchRowResult struct {
	RowIndex     int     `json:"rowIndex"`
	OK           bool    `json:"ok"`
	Output       any     `json:"output,omitempty"`
	ErrorCode    string  `json:"errorCode,omitempty"`
	ErrorMessage string  `json:"errorMessage,omitempty"`
	InputTokens  int64   `json:"inputTokens,omitempty"`
	OutputTokens int64   `json:"outputTokens,omitempty"`
	CostCNY      float64 `json:"costCny,omitempty"`
}

// LogicBatchResult aggregates per-row results, token accounting, and quarantine counts.
type LogicBatchResult struct {
	Ontology          string                `json:"ontology"`
	Function          string                `json:"function"`
	ProviderMode      string                `json:"providerMode"`
	OnError           string                `json:"onError"`
	Concurrency       int                   `json:"concurrency"`
	TotalRows         int                   `json:"totalRows"`
	SucceededRows     int                   `json:"succeededRows"`
	QuarantinedRows   int                   `json:"quarantinedRows"`
	TotalInputTokens  int64                 `json:"totalInputTokens"`
	TotalOutputTokens int64                 `json:"totalOutputTokens"`
	TotalCostCNY      float64               `json:"totalCostCny"`
	DurationMs        int                   `json:"durationMs"`
	Results           []LogicBatchRowResult `json:"results"`
}

// ExecuteLogicBatch runs a declared read-only AIP Logic function over a bounded batch of rows with
// strict fail-closed live LLM provider verification, tenant quota enforcement, reversible PII redaction,
// JSON Schema validation, and configurable FAIL or QUARANTINE error handling.
func (rt *Runtime) ExecuteLogicBatch(ctx context.Context, caller Caller, ontology, fnName string, req LogicBatchRequest) (*LogicBatchResult, error) {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	if err := caller.mayUse(ontology); err != nil {
		return nil, err
	}
	if ontology != "" {
		ctx = omsclient.WithOntology(ctx, ontology)
	}
	ont, err := rt.Ontologies.Active(ctx)
	if err != nil {
		return nil, &LogicError{Status: http.StatusBadGateway, Code: "OMS_UNAVAILABLE", Message: fmt.Sprintf("load ontology %q: %v", ontology, err)}
	}
	ft := ont.FunctionTypes[fnName]
	if ft == nil {
		return nil, &LogicError{Status: http.StatusNotFound, Code: "FUNCTION_TYPE_NOT_FOUND", Message: fmt.Sprintf("function type %q not found in ontology %q", fnName, ont.APIName)}
	}
	if !ft.IsLLM() || ft.LLM == nil {
		return nil, &LogicError{Status: http.StatusBadRequest, Code: "NOT_AI_LOGIC_FUNCTION", Message: fmt.Sprintf("function type %q is not an AIP Logic (kind: llm) function", ft.APIName)}
	}

	maxRows := req.MaxRows
	if maxRows == 0 {
		maxRows = MaxLogicBatchRows
	}
	if maxRows < 1 || maxRows > MaxLogicBatchRows {
		return nil, &LogicError{Status: http.StatusBadRequest, Code: "INVALID_BATCH_CONFIG", Message: fmt.Sprintf("maxRows must be between 1 and %d, got %d", MaxLogicBatchRows, req.MaxRows)}
	}
	if len(req.Rows) > maxRows {
		return nil, &LogicError{Status: http.StatusUnprocessableEntity, Code: "AIP_LOGIC_MAX_ROWS_EXCEEDED", Message: fmt.Sprintf("batch row count %d exceeds configured maxRows %d", len(req.Rows), maxRows)}
	}

	concurrency := req.Concurrency
	if concurrency == 0 {
		concurrency = DefaultLogicBatchConcurrency
	}
	if concurrency < 1 || concurrency > MaxLogicBatchConcurrency {
		return nil, &LogicError{Status: http.StatusBadRequest, Code: "INVALID_BATCH_CONFIG", Message: fmt.Sprintf("concurrency must be between 1 and %d, got %d", MaxLogicBatchConcurrency, req.Concurrency)}
	}

	onError := strings.ToUpper(strings.TrimSpace(req.OnError))
	if onError == "" {
		onError = "FAIL"
	}
	if onError != "FAIL" && onError != "QUARANTINE" {
		return nil, &LogicError{Status: http.StatusBadRequest, Code: "INVALID_BATCH_CONFIG", Message: fmt.Sprintf("onError must be FAIL or QUARANTINE, got %q", req.OnError)}
	}

	mode := strings.ToLower(strings.TrimSpace(req.ProviderMode))
	if mode == "" {
		mode = ProviderModeLive
	}
	if mode != ProviderModeLive && mode != ProviderModeReplay {
		return nil, &LogicError{Status: http.StatusBadRequest, Code: "INVALID_PROVIDER_MODE", Message: fmt.Sprintf("providerMode must be 'live' or 'replay', got %q", req.ProviderMode)}
	}

	// Pre-flight fail-closed check: in live mode, missing LLM provider keys MUST fail immediately
	// with 503 LLM_PROVIDER_NOT_CONFIGURED regardless of onError=QUARANTINE or 0 rows.
	if mode == ProviderModeLive {
		probeReq := LogicExecuteRequest{
			Ontology:             ont.APIName,
			FunctionName:         ft.APIName,
			ProviderMode:         mode,
			Provider:             req.Provider,
			Model:                req.Model,
			PromptVersion:        req.PromptVersion,
			LiveProviderOverride: req.LiveProviderOverride,
		}
		if _, _, serr := rt.selectLiveLogicProvider(probeReq, ft.LLM.Model); serr != nil {
			return nil, serr
		}
	}

	// Pre-flight quota check before spawning workers.
	if rt.Quotas != nil {
		if qerr := rt.Quotas.CheckQuota(ctx, caller.ID, ont.APIName, ft.APIName); qerr != nil {
			scope := "logic"
			var qe *QuotaExceededError
			if errors.As(qerr, &qe) && qe.ScopeKind != "" {
				scope = string(qe.ScopeKind)
			}
			metrics.CountAgentQuotaRejection(scope)
			return nil, qerr
		}
	}

	start := time.Now()
	results := make([]LogicBatchRowResult, len(req.Rows))
	if len(req.Rows) == 0 {
		return &LogicBatchResult{
			Ontology:     ont.APIName,
			Function:     ft.APIName,
			ProviderMode: mode,
			OnError:      onError,
			Concurrency:  concurrency,
			Results:      results,
		}, nil
	}

	batchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	sem := make(chan struct{}, concurrency)
	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		fatalErr error
	)
	recordFatal := func(err error) {
		errMu.Lock()
		if fatalErr == nil {
			fatalErr = err
			cancel()
		}
		errMu.Unlock()
	}

	for idx, row := range req.Rows {
		rowPos := idx
		rowIn := row
		rowIdx := rowIn.RowIndex
		if rowIdx == 0 && rowPos > 0 {
			rowIdx = rowPos
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-batchCtx.Done():
				return
			}
			res, err := rt.ExecuteLogic(batchCtx, caller, LogicExecuteRequest{
				Ontology:             ont.APIName,
				FunctionName:         ft.APIName,
				Parameters:           rowIn.Parameters,
				ResolvedObjects:      rowIn.ResolvedObjects,
				ProviderMode:         mode,
				Provider:             req.Provider,
				Model:                req.Model,
				PromptVersion:        req.PromptVersion,
				ScenarioID:           req.ScenarioID,
				ReplayFixture:        rowIn.ReplayFixture,
				SourceKind:           UsageSourceLogic,
				LiveProviderOverride: req.LiveProviderOverride,
			})
			if err != nil {
				// System-level fail-closed conditions always abort the batch.
				var qerr *QuotaExceededError
				if errors.As(err, &qerr) {
					recordFatal(err)
					return
				}
				var lerr *LogicError
				if errors.As(err, &lerr) && lerr.Code == "LLM_PROVIDER_NOT_CONFIGURED" {
					recordFatal(err)
					return
				}
				if onError == "FAIL" {
					recordFatal(err)
					return
				}
				errCode := "AIP_LOGIC_ROW_FAILED"
				errMsg := err.Error()
				if errors.As(err, &lerr) && lerr.Code != "" {
					errCode = lerr.Code
					errMsg = lerr.Message
				}
				results[rowPos] = LogicBatchRowResult{
					RowIndex:     rowIdx,
					OK:           false,
					ErrorCode:    errCode,
					ErrorMessage: errMsg,
				}
				return
			}
			results[rowPos] = LogicBatchRowResult{
				RowIndex:     rowIdx,
				OK:           true,
				Output:       res.Output,
				InputTokens:  res.InputTokens,
				OutputTokens: res.OutputTokens,
				CostCNY:      res.CostCNY,
			}
		}()
	}
	wg.Wait()

	if fatalErr != nil {
		return nil, fatalErr
	}

	out := &LogicBatchResult{
		Ontology:     ont.APIName,
		Function:     ft.APIName,
		ProviderMode: mode,
		OnError:      onError,
		Concurrency:  concurrency,
		TotalRows:    len(results),
		DurationMs:   int(time.Since(start).Milliseconds()),
		Results:      results,
	}
	for _, r := range results {
		if r.OK {
			out.SucceededRows++
		} else {
			out.QuarantinedRows++
		}
		out.TotalInputTokens += r.InputTokens
		out.TotalOutputTokens += r.OutputTokens
		out.TotalCostCNY += r.CostCNY
	}
	out.TotalCostCNY = round4(out.TotalCostCNY)
	return out, nil
}

func (h *Handler) executeLogicBatch(w http.ResponseWriter, r *http.Request, caller Caller) {
	var req LogicBatchRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	ont := chi.URLParam(r, "ont")
	fn := chi.URLParam(r, "fn")
	if req.ProviderMode == "" {
		if hdr := strings.TrimSpace(r.Header.Get(HeaderProviderMode)); hdr != "" {
			req.ProviderMode = hdr
		}
	}
	if req.ScenarioID == "" {
		req.ScenarioID = strings.TrimSpace(r.Header.Get("X-Onto-Scenario"))
	}
	res, err := h.Runtime.ExecuteLogicBatch(r.Context(), caller, ont, fn, req)
	if err != nil {
		if writeDenied(w, err, "FORBIDDEN") {
			return
		}
		writeLogicErr(w, err)
		return
	}
	if res.ProviderMode != "" {
		w.Header().Set(HeaderProviderMode, res.ProviderMode)
	}
	writeJSON(w, http.StatusOK, res)
}
