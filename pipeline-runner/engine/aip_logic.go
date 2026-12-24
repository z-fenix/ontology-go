package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	defaultAIPLogicMaxRows     = 5000
	defaultAIPLogicConcurrency = 4
)

type logicBatchRowIn struct {
	RowIndex   int            `json:"rowIndex"`
	RowPK      string         `json:"rowPk,omitempty"`
	Parameters map[string]any `json:"parameters"`
}

type logicBatchReq struct {
	Rows          []logicBatchRowIn `json:"rows"`
	ProviderMode  string            `json:"providerMode,omitempty"`
	PromptVersion string            `json:"promptVersion,omitempty"`
	MaxRows       int               `json:"maxRows,omitempty"`
	Concurrency   int               `json:"concurrency,omitempty"`
	OnError       string            `json:"onError,omitempty"`
}

type logicBatchRowOut struct {
	RowIndex     int     `json:"rowIndex"`
	OK           bool    `json:"ok"`
	Output       any     `json:"output,omitempty"`
	ErrorCode    string  `json:"errorCode,omitempty"`
	ErrorMessage string  `json:"errorMessage,omitempty"`
	InputTokens  int64   `json:"inputTokens,omitempty"`
	OutputTokens int64   `json:"outputTokens,omitempty"`
	CostCNY      float64 `json:"costCny,omitempty"`
}

type logicBatchResp struct {
	Ontology          string             `json:"ontology"`
	Function          string             `json:"function"`
	ProviderMode      string             `json:"providerMode"`
	OnError           string             `json:"onError"`
	TotalRows         int                `json:"totalRows"`
	SucceededRows     int                `json:"succeededRows"`
	QuarantinedRows   int                `json:"quarantinedRows"`
	TotalInputTokens  int64              `json:"totalInputTokens"`
	TotalOutputTokens int64              `json:"totalOutputTokens"`
	TotalCostCNY      float64            `json:"totalCostCny"`
	Results           []logicBatchRowOut `json:"results"`
}

func (e *Engine) invokeAIPLogicTransform(
	ctx context.Context,
	req JobRequest,
	n *PipelineNode,
	inCols []string,
	inRows []map[string]any,
	isPreview bool,
	previewLimit int,
) (validRows []map[string]any, outCols []string, quarantined []QuarantineRow, err error) {
	fnName := strings.TrimSpace(n.Config.LogicFunction)
	if fnName == "" {
		return nil, nil, nil, NewAPIError(http.StatusBadRequest, "INVALID_PIPELINE_DAG", "AIP_LOGIC node %q requires logicFunction", n.ID)
	}
	if req.AIPLogicTarget == nil || strings.TrimSpace(req.AIPLogicTarget.BaseURL) == "" {
		return nil, nil, nil, NewAPIError(http.StatusServiceUnavailable, "LLM_PROVIDER_NOT_CONFIGURED",
			"agent-service URL (ONTO_AGENT_URL) is not configured for AIP_LOGIC node %q", n.ID)
	}

	maxRows := n.Config.MaxRows
	if maxRows <= 0 {
		maxRows = defaultAIPLogicMaxRows
	}
	if maxRows > defaultAIPLogicMaxRows {
		return nil, nil, nil, NewAPIError(http.StatusBadRequest, "INVALID_BATCH_CONFIG",
			"AIP_LOGIC node %q maxRows must be <= %d", n.ID, defaultAIPLogicMaxRows)
	}
	concurrency := n.Config.Concurrency
	if concurrency <= 0 {
		concurrency = defaultAIPLogicConcurrency
	}
	if concurrency > 16 {
		return nil, nil, nil, NewAPIError(http.StatusBadRequest, "INVALID_BATCH_CONFIG",
			"AIP_LOGIC node %q concurrency must be <= 16", n.ID)
	}
	onError := strings.ToUpper(strings.TrimSpace(n.Config.OnError))
	if onError == "" {
		onError = "FAIL"
	}
	mode := strings.ToLower(strings.TrimSpace(n.Config.ProviderMode))
	if mode == "" {
		mode = "live"
	}

	workRows := inRows
	if isPreview && previewLimit > 0 && len(workRows) > previewLimit {
		workRows = workRows[:previewLimit]
	}
	if len(workRows) > maxRows {
		return nil, nil, nil, NewAPIError(http.StatusUnprocessableEntity, "AIP_LOGIC_MAX_ROWS_EXCEEDED",
			"AIP_LOGIC node %q input row count %d exceeds maxRows %d", n.ID, len(workRows), maxRows)
	}

	// Build deterministic output column order (upstream columns + mapped output columns).
	outCols = make([]string, 0, len(inCols)+len(n.Config.OutputColumns))
	colSeen := map[string]bool{}
	for _, c := range inCols {
		if !colSeen[c] {
			colSeen[c] = true
			outCols = append(outCols, c)
		}
	}
	mappedCols := make([]string, 0, len(n.Config.OutputColumns))
	for _, targetCol := range n.Config.OutputColumns {
		mappedCols = append(mappedCols, targetCol)
	}
	sort.Strings(mappedCols)
	for _, c := range mappedCols {
		if c != "" && !colSeen[c] {
			colSeen[c] = true
			outCols = append(outCols, c)
		}
	}

	// Even when 0 rows exist, still hit agent-service in live mode so missing LLM provider keys fail closed.
	batchRows := make([]logicBatchRowIn, 0, len(workRows))
	for i, row := range workRows {
		params := map[string]any{}
		if len(n.Config.InputMapping) > 0 {
			for paramName, colName := range n.Config.InputMapping {
				params[paramName] = row[colName]
			}
		} else {
			for k, v := range row {
				params[k] = v
			}
		}
		batchRows = append(batchRows, logicBatchRowIn{
			RowIndex:   i,
			RowPK:      extractLogicRowPK(row),
			Parameters: params,
		})
	}

	payload := logicBatchReq{
		Rows:          batchRows,
		ProviderMode:  mode,
		PromptVersion: n.Config.PromptVersion,
		MaxRows:       maxRows,
		Concurrency:   concurrency,
		OnError:       onError,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, nil, err
	}

	endpoint := strings.TrimRight(req.AIPLogicTarget.BaseURL, "/") +
		"/api/v1/agent/logic/" + url.PathEscape(req.Ontology) + "/" + url.PathEscape(fnName) + "/batch"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, nil, nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-AI-Provider-Mode", mode)
	for k, v := range req.AIPLogicTarget.Headers {
		if strings.TrimSpace(v) != "" {
			httpReq.Header.Set(k, v)
		}
	}
	if req.AIPLogicTarget.AuthHeader != "" && httpReq.Header.Get("Authorization") == "" {
		httpReq.Header.Set("Authorization", req.AIPLogicTarget.AuthHeader)
	}
	if req.AIPLogicTarget.OrgID != "" && httpReq.Header.Get("X-Org-Id") == "" {
		httpReq.Header.Set("X-Org-Id", req.AIPLogicTarget.OrgID)
	}
	if req.AIPLogicTarget.Actor != "" && httpReq.Header.Get("X-Actor") == "" {
		httpReq.Header.Set("X-Actor", req.AIPLogicTarget.Actor)
	}

	timeout := time.Duration(n.Config.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 180 * time.Second
	}
	cli := e.HTTP
	if cli == nil {
		cli = &http.Client{Timeout: timeout}
	}
	resp, err := cli.Do(httpReq)
	if err != nil {
		return nil, nil, nil, NewAPIError(http.StatusBadGateway, "AGENT_SERVICE_UNAVAILABLE",
			"call agent-service AIP_LOGIC batch %s: %v", fnName, err)
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if rerr != nil {
		return nil, nil, nil, rerr
	}
	if resp.StatusCode >= 400 {
		var errBody struct {
			ErrorCode string `json:"errorCode"`
			Code      string `json:"code"`
			Message   string `json:"message"`
		}
		_ = json.Unmarshal(body, &errBody)
		code := errBody.ErrorCode
		if code == "" {
			code = errBody.Code
		}
		if code == "" {
			code = "AIP_LOGIC_EXECUTION_FAILED"
		}
		msg := errBody.Message
		if msg == "" {
			msg = strings.TrimSpace(string(body))
		}
		return nil, nil, nil, NewAPIError(resp.StatusCode, code, "%s", msg)
	}

	var parsed logicBatchResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, nil, nil, fmt.Errorf("decode AIP_LOGIC batch response: %w", err)
	}
	if len(workRows) == 0 {
		return []map[string]any{}, outCols, nil, nil
	}

	byIdx := make(map[int]logicBatchRowOut, len(parsed.Results))
	for _, rr := range parsed.Results {
		byIdx[rr.RowIndex] = rr
	}

	now := time.Now().UTC()
	targetOT := req.Definition.TargetObjectType
	for _, node := range req.Definition.Nodes {
		if node.Kind == NodeOutput && node.Config.TargetObjectType != "" {
			targetOT = node.Config.TargetObjectType
			break
		}
	}

	validRows = make([]map[string]any, 0, len(workRows))
	for i, origRow := range workRows {
		rr, ok := byIdx[i]
		if !ok || !rr.OK {
			errCode := rr.ErrorCode
			if errCode == "" {
				errCode = "AIP_LOGIC_ROW_FAILED"
			}
			errMsg := rr.ErrorMessage
			if errMsg == "" {
				errMsg = "missing batch result for row"
			}
			if onError != "QUARANTINE" {
				return nil, nil, nil, NewAPIError(http.StatusUnprocessableEntity, errCode, "AIP_LOGIC node %q row %d: %s", n.ID, i, errMsg)
			}
			quarantined = append(quarantined, QuarantineRow{
				ID:               "qrow_" + randHex8(),
				OrgID:            req.OrgID,
				PipelineID:       req.Definition.ID,
				RunID:            req.RunID,
				Ontology:         req.Ontology,
				PipelineName:     req.Definition.APIName,
				TargetObjectType: targetOT,
				NodeID:           n.ID,
				RuleName:         "aip_logic:" + fnName,
				Severity:         "QUARANTINE",
				RowPK:            extractLogicRowPK(origRow),
				RowPayload:       cloneRowMap(origRow),
				FailureReason:    fmt.Sprintf("[%s] %s", errCode, errMsg),
				Status:           "QUARANTINED",
				CreatedAt:        now,
			})
			continue
		}
		merged := cloneRowMap(origRow)
		for jsonPath, targetCol := range n.Config.OutputColumns {
			val := extractLogicOutputField(rr.Output, jsonPath)
			merged[targetCol] = val
		}
		validRows = append(validRows, merged)
	}
	return validRows, outCols, quarantined, nil
}

func extractLogicOutputField(out any, path string) any {
	p := strings.TrimSpace(path)
	if p == "" || p == "value" || p == "$" {
		if m, ok := out.(map[string]any); ok {
			if v, exists := m[p]; exists {
				return v
			}
		}
		return out
	}
	cur := out
	for _, seg := range strings.Split(p, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur, ok = m[seg]
		if !ok {
			return nil
		}
	}
	return cur
}

func extractLogicRowPK(row map[string]any) string {
	for _, key := range []string{"pk", "__pk", "id", "orderId", "workOrderId", "materialId", "supplierId", "shipmentId", "tailNumber"} {
		if v, ok := row[key]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" {
				return s
			}
		}
	}
	return ""
}

func cloneRowMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func randHex8() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
