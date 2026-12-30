package oms

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/writeback"
)

// PipelineConfigSummary describes one ObjectType's configured datasource/transform pipeline.
type PipelineConfigSummary struct {
	ObjectType        string `json:"objectType"`
	SourceID          string `json:"sourceId,omitempty"`
	Connector         string `json:"connector"`
	ConnectorKind     string `json:"connectorKind,omitempty"`
	Table             string `json:"table"`
	Mode              string `json:"mode"`
	TransformSQL      string `json:"transformSql,omitempty"`
	SchemaDriftPolicy string `json:"schemaDriftPolicy"`
}

func (h *Handler) pgPool() (*pgxpool.Pool, error) {
	if h.store == nil || h.store.db == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "DB_UNAVAILABLE", "database pool unavailable")
	}
	pool, ok := h.store.db.(*pgxpool.Pool)
	if !ok {
		return nil, apperr.New(http.StatusServiceUnavailable, "DB_UNAVAILABLE", "database pool unavailable")
	}
	return pool, nil
}

func (h *Handler) listPipelineRuns(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := indexer.ListSyncRuns(r.Context(), pool, ont.APIName, r.URL.Query().Get("objectType"), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.isOwner(r) { // the error text of a source can quote a row
		for i := range runs {
			runs[i].ErrorMessage = ""
		}
	}
	var pipelines []PipelineConfigSummary
	names := make([]string, 0, len(ont.ObjectTypes))
	for k := range ont.ObjectTypes {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, n := range names {
		ot := ont.ObjectTypes[n]
		if ot == nil || ot.IsVirtual() {
			continue
		}
		for idx, ds := range ot.EffectiveDatasources() {
			if ds == nil {
				continue
			}
			connKind := ont.Connectors[ds.Connector].Kind
			if connKind == "" {
				connKind = "postgres"
			}
			srcID := ""
			if ot.IsMultiDatasource() {
				srcID = ds.EffectiveID(idx)
			}
			pipelines = append(pipelines, PipelineConfigSummary{
				ObjectType:        ot.APIName,
				SourceID:          srcID,
				Connector:         ds.Connector,
				ConnectorKind:     connKind,
				Table:             ds.Table,
				Mode:              string(ds.Mode.Effective()),
				TransformSQL:      ds.TransformSQL,
				SchemaDriftPolicy: ds.SchemaDriftPolicy,
			})
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology":  ont.APIName,
		"pipelines": pipelines,
		"runs":      runs,
	})
}

func (h *Handler) openDriftRowSource(r *http.Request, pool *pgxpool.Pool, name string, conn spec.Connector) (indexer.RowSource, func(), error) {
	ctx := r.Context()
	kind := conn.Kind
	if kind == "" {
		kind = "postgres"
	}
	var addrs indexer.Addresses
	if tenant.OrgFrom(ctx) != tenant.DefaultOrgID {
		addrs = indexer.OrganizationAddresses{Secrets: h.vault, Egress: h.egress}
	} else {
		addrs = indexer.OperatorAddresses{}
	}
	opened, err := addrs.Open(ctx, name, conn)
	if err == nil && opened.Rows != nil {
		return opened.Rows, opened.Close, nil
	}
	if kind == "postgres" && tenant.OrgFrom(ctx) == tenant.DefaultOrgID && errors.Is(err, indexer.ErrNotConfigured) {
		return &indexer.PostgresSource{Q: pool}, nil, nil
	}
	return nil, nil, err
}

func (h *Handler) runPipelineDriftCheck(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	filterOT := r.URL.Query().Get("objectType")
	actor := principalFrom(r).ID
	var results []indexer.SyncRunRecord

	names := make([]string, 0, len(ont.ObjectTypes))
	for k := range ont.ObjectTypes {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, n := range names {
		if filterOT != "" && filterOT != n {
			continue
		}
		ot := ont.ObjectTypes[n]
		if ot == nil || ot.IsVirtual() {
			continue
		}
		for idx, ds := range ot.EffectiveDatasources() {
			if ds == nil || ds.Mode.Effective() == spec.DatasourceModeVirtual {
				continue
			}
			conn := ont.Connectors[ds.Connector]
			kind := conn.Kind
			if kind == "" {
				kind = "postgres"
			}
			switch kind {
			case "postgres", "mysql", "mssql", "clickhouse", "s3_parquet":
			default:
				continue
			}
			start := time.Now().UTC()
			rowSrc, closeFn, openErr := h.openDriftRowSource(r, pool, ds.Connector, conn)
			var drift indexer.SchemaDriftReport
			var derr error
			if openErr != nil {
				derr = openErr
				drift = indexer.SchemaDriftReport{ConnectorKind: kind, Policy: ds.SchemaDriftPolicy}
			} else {
				if closeFn != nil {
					defer closeFn()
				}
				drift, derr = indexer.InspectDatasourceSchemaDrift(r.Context(), kind, rowSrc, ot, ds, idx)
			}
			mode := "INCREMENTAL"
			if ds.TransformSQL != "" {
				mode = "TRANSFORM"
			}
			status := "SUCCEEDED"
			errMsg := ""
			if derr != nil {
				status = "FAILED"
				errMsg = derr.Error()
			} else if drift.Detected {
				status = "DRIFT_DETECTED"
			}
			rec, rerr := indexer.RecordSyncRun(r.Context(), pool, indexer.SyncRunRecord{
				Ontology:     ont.APIName,
				ObjectType:   ot.APIName,
				Connector:    ds.Connector,
				Mode:         mode,
				Status:       status,
				SchemaDrift:  drift,
				ErrorMessage: errMsg,
				TriggeredBy:  actor,
				StartedAt:    start,
			})
			if rerr == nil && rec != nil {
				results = append(results, *rec)
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"runs": results})
}

func (h *Handler) listWritebackStatus(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	eng := h.writeback(pool)
	sinks, err := eng.ListStatus(r.Context(), ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.isOwner(r) { // the target's error text can quote a rejected row, like the dead-letter list
		for i := range sinks {
			sinks[i].LastError = ""
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"sinks": sinks})
}

func (h *Handler) runWritebackFlush(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	eng := h.writeback(pool)
	res, err := eng.ProcessOnce(r.Context(), ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

// backfillWritebackSink makes the background delivery send every recorded change to a sink again.
func (h *Handler) backfillWritebackSink(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	sink := chi.URLParam(r, "sink")
	changes, err := h.writeback(pool).Backfill(r.Context(), ont, sink)
	if errors.Is(err, pgx.ErrNoRows) {
		err = apperr.NotFound("writebackSink %q is not declared", sink)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"sinkName": sink, "changes": changes})
}

func (h *Handler) reconcileWritebackSink(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var body struct {
		PKs   []string `json:"pks,omitempty"`
		Limit int      `json:"limit,omitempty"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_BODY", "invalid JSON body: %v", err))
			return
		}
	}
	sink := chi.URLParam(r, "sink")
	report, err := h.writeback(pool).Reconcile(r.Context(), ont, sink, writeback.ReconcileOptions{
		PKs:         body.PKs,
		Limit:       body.Limit,
		TriggeredBy: principalFrom(r).ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.WriteError(w, r, apperr.NotFound("writebackSink %q is not declared", sink))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("WRITEBACK_RECONCILE_FAILED", "%v", err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}

func (h *Handler) listWritebackDriftReports(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	reports, err := h.writeback(pool).ListDriftReports(r.Context(), chi.URLParam(r, "ont"), r.URL.Query().Get("sink"), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"reports": reports})
}

func (h *Handler) writeback(pool *pgxpool.Pool) *writeback.Engine {
	return writeback.NewEngine(pool, h.egress, h.secrets)
}

func (h *Handler) listWritebackDLQ(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	eng := h.writeback(pool)
	items, err := eng.ListDLQ(r.Context(), chi.URLParam(r, "ont"), r.URL.Query().Get("status"), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": items})
}

func (h *Handler) replayWritebackDLQ(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	eng := h.writeback(pool)
	entry, rerr := eng.ReplayDLQ(r.Context(), ont, chi.URLParam(r, "id"))
	if errors.Is(rerr, pgx.ErrNoRows) {
		httpx.WriteError(w, r, apperr.NotFound("writeback DLQ entry %q not found", chi.URLParam(r, "id")))
		return
	}
	if rerr != nil && entry == nil {
		httpx.WriteError(w, r, rerr)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"entry":  entry,
		"error":  errString(rerr),
		"status": entry.Status,
	})
}

func (h *Handler) discardWritebackDLQ(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	eng := h.writeback(pool)
	if err := eng.DiscardDLQ(r.Context(), chi.URLParam(r, "ont"), chi.URLParam(r, "id")); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteError(w, r, apperr.NotFound("writeback DLQ entry %q not found", chi.URLParam(r, "id")))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"discarded": true})
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
