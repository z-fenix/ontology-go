package oms

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/usage"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// FinOpsTotals summarizes unified tenant resource usage and cost metrics across the selected time window.
type FinOpsTotals struct {
	APIReads           int64   `json:"apiReads"`
	APIWrites          int64   `json:"apiWrites"`
	APIErrors          int64   `json:"apiErrors"`
	APICalls           int64   `json:"apiCalls"`
	ActiveConsumers    int     `json:"activeConsumers"`
	AIRequests         int64   `json:"aiRequests"`
	AIInputTokens      int64   `json:"aiInputTokens"`
	AIOutputTokens     int64   `json:"aiOutputTokens"`
	AICacheReadTokens  int64   `json:"aiCacheReadTokens"`
	AITotalTokens      int64   `json:"aiTotalTokens"`
	AICostCNY          float64 `json:"aiCostCny"`
	PipelineRuns       int64   `json:"pipelineRuns"`
	PipelineFailed     int64   `json:"pipelineFailed"`
	PipelineDurationMs int64   `json:"pipelineDurationMs"`
	PipelineInputRows  int64   `json:"pipelineInputRows"`
	PipelineOutputRows int64   `json:"pipelineOutputRows"`
	SyncRuns           int64   `json:"syncRuns"`
	SyncFailed         int64   `json:"syncFailed"`
	SyncRows           int64   `json:"syncRows"`
	FunctionCalls      int64   `json:"functionCalls"`
	ActiveRuntimes     int     `json:"activeRuntimes"`
	TotalRuntimes      int     `json:"totalRuntimes"`
	DatasetCount       int     `json:"datasetCount"`
	ObjectTableCount   int     `json:"objectTableCount"`
	StorageBytes       int64   `json:"storageBytes"`
}

// FinOpsOntologySummary attributes API, AI, pipeline, sync, function, and storage usage to one ontology.
type FinOpsOntologySummary struct {
	Ontology           string  `json:"ontology"`
	APIReads           int64   `json:"apiReads"`
	APIWrites          int64   `json:"apiWrites"`
	APIErrors          int64   `json:"apiErrors"`
	APICalls           int64   `json:"apiCalls"`
	AIRequests         int64   `json:"aiRequests"`
	AITotalTokens      int64   `json:"aiTotalTokens"`
	AICostCNY          float64 `json:"aiCostCny"`
	PipelineRuns       int64   `json:"pipelineRuns"`
	PipelineFailed     int64   `json:"pipelineFailed"`
	PipelineDurationMs int64   `json:"pipelineDurationMs"`
	PipelineOutputRows int64   `json:"pipelineOutputRows"`
	SyncRuns           int64   `json:"syncRuns"`
	SyncRows           int64   `json:"syncRows"`
	FunctionCalls      int64   `json:"functionCalls"`
	ActiveRuntimes     int     `json:"activeRuntimes"`
	DatasetCount       int     `json:"datasetCount"`
	StorageBytes       int64   `json:"storageBytes"`
}

// FinOpsConsumerSummary attributes API/OSDK traffic to one X-Onto-Client consumer across ontologies.
type FinOpsConsumerSummary struct {
	ConsumerID   string   `json:"consumerId"`
	Ontologies   []string `json:"ontologies"`
	ReadCount    int64    `json:"readCount"`
	WriteCount   int64    `json:"writeCount"`
	ErrorCount   int64    `json:"errorCount"`
	TotalCalls   int64    `json:"totalCalls"`
	SharePercent float64  `json:"sharePercent"`
}

// FinOpsModelSummary breaks down LLM tokens and CNY cost by provider, model, and source kind.
type FinOpsModelSummary struct {
	Provider        string  `json:"provider"`
	Model           string  `json:"model"`
	SourceKind      string  `json:"sourceKind"`
	Requests        int64   `json:"requests"`
	InputTokens     int64   `json:"inputTokens"`
	OutputTokens    int64   `json:"outputTokens"`
	CacheReadTokens int64   `json:"cacheReadTokens"`
	TotalTokens     int64   `json:"totalTokens"`
	CostCNY         float64 `json:"costCny"`
}

// FinOpsSummaryResponse is returned by GET /api/v1/finops/summary.
type FinOpsSummaryResponse struct {
	OrgID       string                  `json:"orgId"`
	WindowDays  int                     `json:"windowDays"`
	Ontology    string                  `json:"ontology,omitempty"`
	Since       string                  `json:"since"`
	GeneratedAt time.Time               `json:"generatedAt"`
	Totals      FinOpsTotals            `json:"totals"`
	ByOntology  []FinOpsOntologySummary `json:"byOntology"`
	ByConsumer  []FinOpsConsumerSummary `json:"byConsumer"`
	ByModel     []FinOpsModelSummary    `json:"byModel"`
}

func roundFinOps(v float64) float64 {
	return math.Round(v*10000) / 10000
}

// QueryFinOpsSummary aggregates tenant-isolated API usage, LLM tokens/costs, pipeline/sync compute,
// function hosting, and storage footprints under strict PostgreSQL 19 Row-Level Security.
func (s *Store) QueryFinOpsSummary(ctx context.Context, windowDays int, ontologyFilter string) (*FinOpsSummaryResponse, error) {
	if windowDays <= 0 {
		windowDays = 30
	}
	if windowDays > 365 {
		windowDays = 365
	}
	ontologyFilter = strings.TrimSpace(ontologyFilter)
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	sinceTime := now.AddDate(0, 0, -(windowDays - 1))

	resp := &FinOpsSummaryResponse{
		OrgID:       orgID,
		WindowDays:  windowDays,
		Ontology:    ontologyFilter,
		Since:       sinceTime.Format("2006-01-02"),
		GeneratedAt: now,
		ByOntology:  []FinOpsOntologySummary{},
		ByConsumer:  []FinOpsConsumerSummary{},
		ByModel:     []FinOpsModelSummary{},
	}
	if s == nil || s.db == nil {
		return resp, nil
	}

	byOnt := map[string]*FinOpsOntologySummary{}
	ensureOnt := func(name string) *FinOpsOntologySummary {
		if name == "" {
			name = "(unscoped)"
		}
		rec := byOnt[name]
		if rec == nil {
			rec = &FinOpsOntologySummary{Ontology: name}
			byOnt[name] = rec
		}
		return rec
	}

	type consumerAgg struct {
		summary FinOpsConsumerSummary
		ontSet  map[string]bool
	}
	byConsumer := map[string]*consumerAgg{}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}

	// 1. API & OSDK asset usage (oms.asset_usage_daily).
	usageRows, err := tx.Query(ctx, `
SELECT ontology, asset_kind, consumer_id,
       COALESCE(SUM(read_count), 0)::bigint,
       COALESCE(SUM(write_count), 0)::bigint,
       COALESCE(SUM(error_count), 0)::bigint
FROM oms.asset_usage_daily
WHERE org_id = $1
  AND usage_date >= (CURRENT_DATE - ($2::int - 1))
  AND ($3 = '' OR ontology = $3)
GROUP BY ontology, asset_kind, consumer_id`, orgID, windowDays, ontologyFilter)
	if err != nil {
		return nil, err
	}
	for usageRows.Next() {
		var ontName, assetKind, consumerID string
		var reads, writes, errs int64
		if err := usageRows.Scan(&ontName, &assetKind, &consumerID, &reads, &writes, &errs); err != nil {
			usageRows.Close()
			return nil, err
		}
		calls := reads + writes
		ontRec := ensureOnt(ontName)
		ontRec.APIReads += reads
		ontRec.APIWrites += writes
		ontRec.APIErrors += errs
		ontRec.APICalls += calls
		if assetKind == usage.KindFunctionType {
			ontRec.FunctionCalls += calls
			resp.Totals.FunctionCalls += calls
		}
		resp.Totals.APIReads += reads
		resp.Totals.APIWrites += writes
		resp.Totals.APIErrors += errs
		resp.Totals.APICalls += calls

		if consumerID == "" {
			consumerID = "direct-api"
		}
		ca := byConsumer[consumerID]
		if ca == nil {
			ca = &consumerAgg{
				summary: FinOpsConsumerSummary{ConsumerID: consumerID},
				ontSet:  map[string]bool{},
			}
			byConsumer[consumerID] = ca
		}
		ca.summary.ReadCount += reads
		ca.summary.WriteCount += writes
		ca.summary.ErrorCount += errs
		ca.summary.TotalCalls += calls
		if ontName != "" {
			ca.ontSet[ontName] = true
		}
	}
	if err := usageRows.Err(); err != nil {
		usageRows.Close()
		return nil, err
	}
	usageRows.Close()

	// 2. AI / LLM Token & CNY Cost ledger (agent.usage_ledger).
	aiOntRows, err := tx.Query(ctx, `
SELECT ontology,
       COUNT(*)::bigint,
       COALESCE(SUM(input_tokens), 0)::bigint,
       COALESCE(SUM(output_tokens), 0)::bigint,
       COALESCE(SUM(cache_read_tokens), 0)::bigint,
       COALESCE(SUM(cost_cny), 0)::double precision
FROM agent.usage_ledger
WHERE org_id = $1
  AND created_at >= now() - make_interval(days => $2::int)
  AND ($3 = '' OR ontology = $3)
GROUP BY ontology`, orgID, windowDays, ontologyFilter)
	if err != nil {
		return nil, err
	}
	for aiOntRows.Next() {
		var ontName string
		var reqs, inTok, outTok, cacheTok int64
		var cost float64
		if err := aiOntRows.Scan(&ontName, &reqs, &inTok, &outTok, &cacheTok, &cost); err != nil {
			aiOntRows.Close()
			return nil, err
		}
		totalTok := inTok + outTok
		ontRec := ensureOnt(ontName)
		ontRec.AIRequests += reqs
		ontRec.AITotalTokens += totalTok
		ontRec.AICostCNY = roundFinOps(ontRec.AICostCNY + cost)

		resp.Totals.AIRequests += reqs
		resp.Totals.AIInputTokens += inTok
		resp.Totals.AIOutputTokens += outTok
		resp.Totals.AICacheReadTokens += cacheTok
		resp.Totals.AITotalTokens += totalTok
		resp.Totals.AICostCNY = roundFinOps(resp.Totals.AICostCNY + cost)
	}
	if err := aiOntRows.Err(); err != nil {
		aiOntRows.Close()
		return nil, err
	}
	aiOntRows.Close()

	aiModelRows, err := tx.Query(ctx, `
SELECT provider, model, source_kind,
       COUNT(*)::bigint,
       COALESCE(SUM(input_tokens), 0)::bigint,
       COALESCE(SUM(output_tokens), 0)::bigint,
       COALESCE(SUM(cache_read_tokens), 0)::bigint,
       COALESCE(SUM(cost_cny), 0)::double precision
FROM agent.usage_ledger
WHERE org_id = $1
  AND created_at >= now() - make_interval(days => $2::int)
  AND ($3 = '' OR ontology = $3)
GROUP BY provider, model, source_kind
ORDER BY SUM(cost_cny) DESC, SUM(input_tokens + output_tokens) DESC, provider ASC, model ASC`, orgID, windowDays, ontologyFilter)
	if err != nil {
		return nil, err
	}
	for aiModelRows.Next() {
		var m FinOpsModelSummary
		if err := aiModelRows.Scan(&m.Provider, &m.Model, &m.SourceKind, &m.Requests, &m.InputTokens, &m.OutputTokens, &m.CacheReadTokens, &m.CostCNY); err != nil {
			aiModelRows.Close()
			return nil, err
		}
		m.TotalTokens = m.InputTokens + m.OutputTokens
		m.CostCNY = roundFinOps(m.CostCNY)
		resp.ByModel = append(resp.ByModel, m)
	}
	if err := aiModelRows.Err(); err != nil {
		aiModelRows.Close()
		return nil, err
	}
	aiModelRows.Close()

	// 3. Pipeline compute runs (pipeline.run).
	pipeRows, err := tx.Query(ctx, `
SELECT ontology,
       COUNT(*)::bigint,
       COUNT(*) FILTER (WHERE status IN ('FAILED', 'BLOCKED_BY_QUALITY'))::bigint,
       COALESCE(SUM(duration_ms), 0)::bigint,
       COALESCE(SUM(input_rows), 0)::bigint,
       COALESCE(SUM(output_rows), 0)::bigint
FROM pipeline.run
WHERE org_id = $1
  AND started_at >= now() - make_interval(days => $2::int)
  AND ($3 = '' OR ontology = $3)
GROUP BY ontology`, orgID, windowDays, ontologyFilter)
	if err != nil {
		return nil, err
	}
	for pipeRows.Next() {
		var ontName string
		var runs, failed, durMs, inRows, outRows int64
		if err := pipeRows.Scan(&ontName, &runs, &failed, &durMs, &inRows, &outRows); err != nil {
			pipeRows.Close()
			return nil, err
		}
		ontRec := ensureOnt(ontName)
		ontRec.PipelineRuns += runs
		ontRec.PipelineFailed += failed
		ontRec.PipelineDurationMs += durMs
		ontRec.PipelineOutputRows += outRows

		resp.Totals.PipelineRuns += runs
		resp.Totals.PipelineFailed += failed
		resp.Totals.PipelineDurationMs += durMs
		resp.Totals.PipelineInputRows += inRows
		resp.Totals.PipelineOutputRows += outRows
	}
	if err := pipeRows.Err(); err != nil {
		pipeRows.Close()
		return nil, err
	}
	pipeRows.Close()

	// 4. Datasource sync runs (oms.sync_run).
	syncRows, err := tx.Query(ctx, `
SELECT ontology,
       COUNT(*)::bigint,
       COUNT(*) FILTER (WHERE status = 'FAILED')::bigint,
       COALESCE(SUM(rows_synced), 0)::bigint
FROM oms.sync_run
WHERE org_id = $1
  AND started_at >= now() - make_interval(days => $2::int)
  AND ($3 = '' OR ontology = $3)
GROUP BY ontology`, orgID, windowDays, ontologyFilter)
	if err != nil {
		return nil, err
	}
	for syncRows.Next() {
		var ontName string
		var runs, failed, synced int64
		if err := syncRows.Scan(&ontName, &runs, &failed, &synced); err != nil {
			syncRows.Close()
			return nil, err
		}
		ontRec := ensureOnt(ontName)
		ontRec.SyncRuns += runs
		ontRec.SyncRows += synced

		resp.Totals.SyncRuns += runs
		resp.Totals.SyncFailed += failed
		resp.Totals.SyncRows += synced
	}
	if err := syncRows.Err(); err != nil {
		syncRows.Close()
		return nil, err
	}
	syncRows.Close()

	// 5. Function hosting runtimes (oms.function_runtime on main branch).
	rtRows, err := tx.Query(ctx, `
SELECT ontology,
       COUNT(*)::int,
       COUNT(*) FILTER (WHERE status = 'ACTIVE')::int
FROM oms.function_runtime
WHERE org_id = $1
  AND branch = 'main'
  AND ($2 = '' OR ontology = $2)
GROUP BY ontology`, orgID, ontologyFilter)
	if err != nil {
		return nil, err
	}
	for rtRows.Next() {
		var ontName string
		var totalRT, activeRT int
		if err := rtRows.Scan(&ontName, &totalRT, &activeRT); err != nil {
			rtRows.Close()
			return nil, err
		}
		ontRec := ensureOnt(ontName)
		ontRec.ActiveRuntimes += activeRT
		resp.Totals.TotalRuntimes += totalRT
		resp.Totals.ActiveRuntimes += activeRT
	}
	if err := rtRows.Err(); err != nil {
		rtRows.Close()
		return nil, err
	}
	rtRows.Close()

	// 6. Lakehouse datasets (pipeline.dataset).
	dsRows, err := tx.Query(ctx, `
SELECT ontology, COUNT(*)::int
FROM pipeline.dataset
WHERE org_id = $1
  AND ($2 = '' OR ontology = $2)
GROUP BY ontology`, orgID, ontologyFilter)
	if err != nil {
		return nil, err
	}
	for dsRows.Next() {
		var ontName string
		var dsCount int
		if err := dsRows.Scan(&ontName, &dsCount); err != nil {
			dsRows.Close()
			return nil, err
		}
		ontRec := ensureOnt(ontName)
		ontRec.DatasetCount += dsCount
		resp.Totals.DatasetCount += dsCount
	}
	if err := dsRows.Err(); err != nil {
		dsRows.Close()
		return nil, err
	}
	dsRows.Close()

	// 7. Object table storage footprint (obj.* relations owned by tenant's active compiled ontologies).
	type ontTables struct {
		ontology string
		tables   []string
	}
	var activeOntTables []ontTables
	ontVerRows, err := tx.Query(ctx, `
SELECT o.api_name, v.compiled
FROM oms.ontology o
JOIN oms.ontology_version v
  ON v.org_id = o.org_id
 AND v.ontology = o.api_name
 AND v.branch = 'main'
 AND v.version = o.active_version
WHERE o.org_id = $1
  AND o.active_version IS NOT NULL
  AND ($2 = '' OR o.api_name = $2)`, orgID, ontologyFilter)
	if err != nil {
		return nil, err
	}
	for ontVerRows.Next() {
		var ontName string
		var rawCompiled []byte
		if err := ontVerRows.Scan(&ontName, &rawCompiled); err != nil {
			ontVerRows.Close()
			return nil, err
		}
		var compiled spec.CompiledOntology
		if jerr := json.Unmarshal(rawCompiled, &compiled); jerr != nil {
			continue
		}
		seenTbl := map[string]bool{}
		var tbls []string
		for _, ot := range compiled.ObjectTypes {
			if ot == nil || ot.IsVirtual() || ot.IsVirtualTable() {
				continue
			}
			tname := strings.TrimSpace(ot.TableName)
			if tname == "" {
				continue
			}
			if !strings.Contains(tname, ".") {
				tname = "obj." + tname
			}
			if !seenTbl[tname] {
				seenTbl[tname] = true
				tbls = append(tbls, tname)
			}
		}
		activeOntTables = append(activeOntTables, ontTables{ontology: ontName, tables: tbls})
	}
	if err := ontVerRows.Err(); err != nil {
		ontVerRows.Close()
		return nil, err
	}
	ontVerRows.Close()

	countedGlobalTbl := map[string]bool{}
	for _, item := range activeOntTables {
		ontRec := ensureOnt(item.ontology)
		for _, tbl := range item.tables {
			var sizeBytes int64
			if qerr := tx.QueryRow(ctx, `SELECT COALESCE(pg_total_relation_size(to_regclass($1)), 0)::bigint`, tbl).Scan(&sizeBytes); qerr == nil {
				ontRec.StorageBytes += sizeBytes
				if !countedGlobalTbl[tbl] {
					countedGlobalTbl[tbl] = true
					resp.Totals.ObjectTableCount++
					resp.Totals.StorageBytes += sizeBytes
				}
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	// Finalize sorted slices.
	for _, rec := range byOnt {
		resp.ByOntology = append(resp.ByOntology, *rec)
	}
	sort.Slice(resp.ByOntology, func(i, j int) bool {
		if resp.ByOntology[i].AICostCNY != resp.ByOntology[j].AICostCNY {
			return resp.ByOntology[i].AICostCNY > resp.ByOntology[j].AICostCNY
		}
		if resp.ByOntology[i].APICalls != resp.ByOntology[j].APICalls {
			return resp.ByOntology[i].APICalls > resp.ByOntology[j].APICalls
		}
		return resp.ByOntology[i].Ontology < resp.ByOntology[j].Ontology
	})

	for _, ca := range byConsumer {
		for ontName := range ca.ontSet {
			ca.summary.Ontologies = append(ca.summary.Ontologies, ontName)
		}
		sort.Strings(ca.summary.Ontologies)
		if resp.Totals.APICalls > 0 {
			ca.summary.SharePercent = math.Round((float64(ca.summary.TotalCalls)/float64(resp.Totals.APICalls))*10000) / 100
		}
		resp.ByConsumer = append(resp.ByConsumer, ca.summary)
	}
	sort.Slice(resp.ByConsumer, func(i, j int) bool {
		if resp.ByConsumer[i].TotalCalls != resp.ByConsumer[j].TotalCalls {
			return resp.ByConsumer[i].TotalCalls > resp.ByConsumer[j].TotalCalls
		}
		return resp.ByConsumer[i].ConsumerID < resp.ByConsumer[j].ConsumerID
	})
	resp.Totals.ActiveConsumers = len(resp.ByConsumer)

	return resp, nil
}

// GetFinOpsSummary returns unified tenant FinOps attribution across API, AI, pipeline, sync, runtime, and storage dimensions.
func (s *Service) GetFinOpsSummary(ctx context.Context, windowDays int, ontology string) (*FinOpsSummaryResponse, error) {
	return s.store.QueryFinOpsSummary(ctx, windowDays, ontology)
}

func (h *Handler) getFinOpsSummary(w http.ResponseWriter, r *http.Request) {
	windowDays := 30
	if raw := strings.TrimSpace(r.URL.Query().Get("windowDays")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 365 {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_WINDOW_DAYS", "windowDays must be an integer between 1 and 365"))
			return
		}
		windowDays = v
	}
	ontology := strings.TrimSpace(r.URL.Query().Get("ontology"))
	res, err := h.svc.GetFinOpsSummary(r.Context(), windowDays, ontology)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
