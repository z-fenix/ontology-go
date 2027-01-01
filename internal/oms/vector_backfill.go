package oms

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	VectorBackfillStatusPending   = "PENDING"
	VectorBackfillStatusRunning   = "RUNNING"
	VectorBackfillStatusPaused    = "PAUSED"
	VectorBackfillStatusSucceeded = "SUCCEEDED"
	VectorBackfillStatusFailed    = "FAILED"
	VectorBackfillStatusCancelled = "CANCELLED"

	DefaultVectorBackfillBatchSize    = 200
	MaxVectorBackfillBatchSize        = 5000
	DefaultVectorBackfillRateLimitRPS = 50

	vectorBackfillPollInterval = 15 * time.Second
)

// VectorBackfillJob mirrors one row of oms.vector_backfill_job (resumable zero-OFFSET keyset re-embedding).
type VectorBackfillJob struct {
	ID              string     `json:"id"`
	OrgID           string     `json:"orgId,omitempty"`
	Ontology        string     `json:"ontology"`
	OntologyVersion int64      `json:"ontologyVersion"`
	ObjectType      string     `json:"objectType"`
	Property        string     `json:"property"`
	EmbeddingMode   string     `json:"embeddingMode"` // live | deterministic | text
	BatchSize       int        `json:"batchSize"`
	RateLimitRPS    int        `json:"rateLimitRps"`
	LastPK          string     `json:"lastPk,omitempty"`
	ProcessedRows   int64      `json:"processedRows"`
	TotalEstimated  int64      `json:"totalEstimated"`
	FailedRows      int64      `json:"failedRows"`
	Status          string     `json:"status"` // PENDING | RUNNING | PAUSED | SUCCEEDED | FAILED | CANCELLED
	ErrorSummary    string     `json:"errorSummary,omitempty"`
	CreatedBy       string     `json:"createdBy,omitempty"`
	StartedAt       *time.Time `json:"startedAt,omitempty"`
	FinishedAt      *time.Time `json:"finishedAt,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

// StartVectorBackfillRequest launches a background resumable vector re-embedding job.
type StartVectorBackfillRequest struct {
	ObjectType    string `json:"objectType"`
	Property      string `json:"property,omitempty"`
	EmbeddingMode string `json:"embeddingMode,omitempty"` // default "live"; explicit "deterministic" or "text" allowed
	BatchSize     int    `json:"batchSize,omitempty"`
	RateLimitRPS  *int   `json:"rateLimitRps,omitempty"`
}

func newVectorBackfillJobID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "vbf_" + hex.EncodeToString(b[:])
}

func scanVectorBackfillJob(row pgx.Row) (VectorBackfillJob, error) {
	var j VectorBackfillJob
	err := row.Scan(
		&j.ID, &j.OrgID, &j.Ontology, &j.OntologyVersion, &j.ObjectType, &j.Property,
		&j.EmbeddingMode, &j.BatchSize, &j.RateLimitRPS, &j.LastPK, &j.ProcessedRows,
		&j.TotalEstimated, &j.FailedRows, &j.Status, &j.ErrorSummary, &j.CreatedBy,
		&j.StartedAt, &j.FinishedAt, &j.CreatedAt, &j.UpdatedAt,
	)
	return j, err
}

const vectorBackfillSelectCols = `
id, org_id, ontology, ontology_version, object_type, property,
embedding_mode, batch_size, rate_limit_rps, last_pk, processed_rows,
total_estimated, failed_rows, status, error_summary, created_by,
started_at, finished_at, created_at, updated_at`

// VectorBackfillWorker executes oms.vector_backfill_job entries in resumable keyset batches
// (`WHERE "_pk" > last_pk ORDER BY "_pk" ASC LIMIT batch_size`), respecting pause/resume/cancel
// state transitions and optional per-second rate limits.
type VectorBackfillWorker struct {
	svc        *Service
	pool       *pgxpool.Pool
	embedder   *media.EmbedderRouter
	pgVector   *search.PgVectorSink
	openSearch *search.Client
	wake       chan struct{}
}

// NewVectorBackfillWorker constructs a background resumable vector re-embedding worker.
func NewVectorBackfillWorker(svc *Service, pool *pgxpool.Pool, embedder *media.EmbedderRouter, pgVec *search.PgVectorSink) *VectorBackfillWorker {
	return &VectorBackfillWorker{
		svc:      svc,
		pool:     pool,
		embedder: embedder,
		pgVector: pgVec,
		wake:     make(chan struct{}, 1),
	}
}

// SetOpenSearch optionally attaches an OpenSearch client for dual-sink vector re-indexing.
func (w *VectorBackfillWorker) SetOpenSearch(cli *search.Client) {
	if w != nil {
		w.openSearch = cli
	}
}

// Wake signals the background worker loop to check for pending/resumed vector backfill jobs immediately.
func (w *VectorBackfillWorker) Wake() {
	if w == nil {
		return
	}
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Run polls and processes vector backfill jobs until ctx is canceled.
func (w *VectorBackfillWorker) Run(ctx context.Context) {
	if w == nil || w.pool == nil {
		return
	}
	for ctx.Err() == nil {
		didWork, err := w.RunOnce(ctx)
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "vector backfill worker failed", "err", err)
		}
		if didWork {
			continue
		}
		timer := time.NewTimer(vectorBackfillPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-w.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// RunOnce claims at most one PENDING vector backfill job across all tenants and advances it until
// completion, pause, cancel, or error. Returns true if a job was processed.
func (w *VectorBackfillWorker) RunOnce(ctx context.Context) (bool, error) {
	if w == nil || w.pool == nil {
		return false, nil
	}
	orgs, err := tenant.Organizations(ctx, w.pool)
	if err != nil {
		return false, err
	}
	var job VectorBackfillJob
	var found bool
	for _, org := range orgs {
		orgCtx := tenant.WithOrg(ctx, org)
		cerr := tenant.WithTx(orgCtx, w.pool, func(tx pgx.Tx) error {
			row := tx.QueryRow(orgCtx, `
SELECT `+vectorBackfillSelectCols+`
FROM oms.vector_backfill_job
WHERE org_id = $1 AND status = 'PENDING'
ORDER BY updated_at ASC, created_at ASC
FOR UPDATE SKIP LOCKED
LIMIT 1`, org)
			j, serr := scanVectorBackfillJob(row)
			if errors.Is(serr, pgx.ErrNoRows) {
				return nil
			}
			if serr != nil {
				return serr
			}
			_, uerr := tx.Exec(orgCtx, `
UPDATE oms.vector_backfill_job
SET status = 'RUNNING', started_at = COALESCE(started_at, now()), updated_at = now()
WHERE id = $1 AND org_id = $2`, j.ID, j.OrgID)
			if uerr != nil {
				return uerr
			}
			j.Status = VectorBackfillStatusRunning
			job = j
			found = true
			return nil
		})
		if cerr != nil {
			return false, cerr
		}
		if found {
			break
		}
	}
	if !found {
		return false, nil
	}

	if err := w.executeJob(ctx, job); err != nil {
		w.failJob(ctx, job.OrgID, job.ID, err.Error())
		return true, err
	}
	return true, nil
}

func (w *VectorBackfillWorker) failJob(ctx context.Context, orgID, jobID, msg string) {
	if len(msg) > 1000 {
		msg = msg[:1000]
	}
	_ = tenant.WithTx(tenant.WithOrg(context.WithoutCancel(ctx), orgID), w.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(context.WithoutCancel(ctx), `
UPDATE oms.vector_backfill_job
SET status = 'FAILED', error_summary = $3, finished_at = now(), updated_at = now()
WHERE id = $1 AND org_id = $2 AND status NOT IN ('PAUSED', 'CANCELLED')`, jobID, orgID, msg)
		return err
	})
}

func (w *VectorBackfillWorker) executeJob(ctx context.Context, job VectorBackfillJob) error {
	orgCtx := tenant.WithOrg(ctx, job.OrgID)
	ont, err := w.svc.store.GetCompiled(orgCtx, job.Ontology, job.OntologyVersion)
	if err != nil || ont == nil {
		return fmt.Errorf("load ontology %s v%d: %w", job.Ontology, job.OntologyVersion, err)
	}
	ot := ont.ObjectTypes[job.ObjectType]
	if ot == nil || !ot.HasMaterializedTable() {
		return fmt.Errorf("object type %q is not materialized", job.ObjectType)
	}

	var emb search.Embedder
	var resolvedMode string
	switch job.EmbeddingMode {
	case search.IndexModeText:
		resolvedMode = search.IndexModeText
	default:
		if w.embedder == nil {
			return apperr.New(http.StatusServiceUnavailable, "EMBEDDER_NOT_CONFIGURED",
				"embedding router is not configured for mode %q", job.EmbeddingMode)
		}
		var rerr error
		emb, resolvedMode, rerr = w.embedder.Resolve(job.EmbeddingMode)
		if rerr != nil {
			return rerr
		}
	}

	pgVec := w.pgVector
	if pgVec == nil {
		dim := search.DefaultPgVectorDim
		if w.embedder != nil {
			dim = w.embedder.Dimensions()
		}
		pgVec = search.NewPgVectorSink(w.pool, dim)
	}
	store := objstore.New(w.pool)

	afterPK := job.LastPK
	batchSize := job.BatchSize
	if batchSize <= 0 {
		batchSize = DefaultVectorBackfillBatchSize
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Check whether an operator paused or cancelled the job between batches.
		var curStatus string
		if err := tenant.WithReadTx(orgCtx, w.pool, func(tx pgx.Tx) error {
			return tx.QueryRow(orgCtx, `SELECT status FROM oms.vector_backfill_job WHERE id = $1 AND org_id = $2`, job.ID, job.OrgID).Scan(&curStatus)
		}); err != nil {
			return err
		}
		if curStatus == VectorBackfillStatusPaused || curStatus == VectorBackfillStatusCancelled {
			return nil
		}

		batchStart := time.Now()
		var afterPos *objstore.Position
		if afterPK != "" {
			afterPos = &objstore.Position{PK: afterPK}
		}
		objs, more, serr := store.Search(orgCtx, ont, ot.APIName, objstore.SearchQuery{
			After: afterPos,
			Limit: batchSize,
		})
		if serr != nil {
			return fmt.Errorf("scan batch for %s after %q: %w", ot.APIName, afterPK, serr)
		}
		if len(objs) == 0 {
			break
		}

		texts := make([]string, len(objs))
		for i, o := range objs {
			texts[i] = buildVectorBackfillText(ot, o, job.Property)
		}

		var vecs [][]float32
		if emb != nil {
			var eerr error
			vecs, eerr = emb.Embed(orgCtx, texts)
			if eerr != nil {
				return fmt.Errorf("embed batch (%d rows): %w", len(objs), eerr)
			}
			if len(vecs) != len(objs) {
				return fmt.Errorf("embedder returned %d vectors for %d rows", len(vecs), len(objs))
			}
		}

		docs := make([]search.PgVectorDoc, len(objs))
		for i, o := range objs {
			var vec []float32
			if len(vecs) > i {
				vec = vecs[i]
			}
			docs[i] = search.PgVectorDoc{
				PK:         o.Ref.PK,
				SourceText: texts[i],
				Vector:     vec,
			}
		}
		ix := search.PgVectorIndex{
			Ontology:   ont.APIName,
			ObjectType: ot.APIName,
			Mode:       resolvedMode,
		}
		if err := pgVec.UpsertForProperty(orgCtx, ix, job.Property, docs); err != nil {
			return fmt.Errorf("upsert pgvector batch: %w", err)
		}

		lastPK := objs[len(objs)-1].Ref.PK
		afterPK = lastPK
		if err := tenant.WithTx(orgCtx, w.pool, func(tx pgx.Tx) error {
			_, uerr := tx.Exec(orgCtx, `
UPDATE oms.vector_backfill_job
SET last_pk = $3,
    processed_rows = processed_rows + $4,
    updated_at = now()
WHERE id = $1 AND org_id = $2`, job.ID, job.OrgID, lastPK, int64(len(objs)))
			return uerr
		}); err != nil {
			return err
		}

		if !more {
			break
		}
		// Enforce optional rate_limit_rps pacing between batches.
		if job.RateLimitRPS > 0 {
			targetDur := time.Duration(float64(len(objs)) / float64(job.RateLimitRPS) * float64(time.Second))
			if elapsed := time.Since(batchStart); targetDur > elapsed {
				t := time.NewTimer(targetDur - elapsed)
				select {
				case <-ctx.Done():
					t.Stop()
					return ctx.Err()
				case <-t.C:
				}
			}
		}
	}

	return tenant.WithTx(orgCtx, w.pool, func(tx pgx.Tx) error {
		_, uerr := tx.Exec(orgCtx, `
UPDATE oms.vector_backfill_job
SET status = 'SUCCEEDED', finished_at = now(), updated_at = now()
WHERE id = $1 AND org_id = $2 AND status = 'RUNNING'`, job.ID, job.OrgID)
		return uerr
	})
}

func buildVectorBackfillText(ot *spec.ObjectType, o *objstore.Object, property string) string {
	prop := strings.TrimSpace(property)
	if prop != "" && prop != "_default" {
		if v := o.Props[prop]; v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	var fields []string
	if ot.Search != nil && len(ot.Search.TextFields) > 0 {
		fields = ot.Search.TextFields
	} else {
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p != nil && p.Type.Base == spec.TString && p.Cipher == nil {
				fields = append(fields, pn)
			}
		}
	}
	parts := make([]string, 0, len(fields)+1)
	for _, fn := range fields {
		if v, ok := o.Props[fn]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" {
				parts = append(parts, s)
			}
		}
	}
	if len(parts) == 0 {
		return o.Ref.PK
	}
	return strings.Join(parts, " ")
}

// ---------- Service Methods for Resumable Vector Backfill ----------

// StartVectorBackfill validates target ontology/type/embedder readiness (failing closed with
// 503 EMBEDDER_NOT_CONFIGURED when mode="live" without a configured live provider) and enqueues a job.
func (s *Service) StartVectorBackfill(ctx context.Context, ontology string, req StartVectorBackfillRequest, actor string) (*VectorBackfillJob, error) {
	ont, err := s.GetBranchCompiled(ctx, ontology, tenant.DefaultBranch)
	if err != nil {
		return nil, err
	}
	otName := strings.TrimSpace(req.ObjectType)
	if otName == "" {
		return nil, apperr.BadRequest("INVALID_REQUEST", "objectType is required")
	}
	ot := ont.ObjectTypes[otName]
	if ot == nil {
		return nil, apperr.NotFound("object type %q not found in ontology %q", otName, ontology)
	}
	if !ot.HasMaterializedTable() {
		return nil, apperr.BadRequest("INVALID_REQUEST", "object type %q is not materialized and cannot run vector backfill", otName)
	}
	propName := strings.TrimSpace(req.Property)
	if propName == "" {
		propName = "_default"
	} else if propName != "_default" {
		if ot.Properties[propName] == nil {
			return nil, apperr.BadRequest("INVALID_REQUEST", "property %q not found on %s", propName, otName)
		}
	}

	mode := strings.ToLower(strings.TrimSpace(req.EmbeddingMode))
	if mode == "" {
		mode = media.EmbeddingModeLive
	}
	switch mode {
	case media.EmbeddingModeLive:
		if s.vectorBackfillWorker == nil || s.vectorBackfillWorker.embedder == nil || s.vectorBackfillWorker.embedder.Live == nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "EMBEDDER_NOT_CONFIGURED",
				"live vector embedding provider is not configured (set ONTO_EMBEDDING_URL/ONTO_EMBEDDING_API_KEY, or explicitly opt in with embeddingMode='deterministic' or 'text')")
		}
	case media.EmbeddingModeDeterministic, search.IndexModeText:
	default:
		return nil, apperr.BadRequest("INVALID_EMBEDDING_MODE", "embeddingMode must be 'live', 'deterministic', or 'text', got %q", req.EmbeddingMode)
	}

	batchSize := req.BatchSize
	if batchSize <= 0 {
		batchSize = DefaultVectorBackfillBatchSize
	}
	if batchSize > MaxVectorBackfillBatchSize {
		return nil, apperr.BadRequest("INVALID_REQUEST", "batchSize must be between 1 and %d", MaxVectorBackfillBatchSize)
	}
	rateLimit := DefaultVectorBackfillRateLimitRPS
	if req.RateLimitRPS != nil {
		if *req.RateLimitRPS < 0 {
			return nil, apperr.BadRequest("INVALID_REQUEST", "rateLimitRps must be >= 0")
		}
		rateLimit = *req.RateLimitRPS
	}

	orgID := tenant.OrgFrom(ctx)
	var estTotal int64
	if err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		_, est, eerr := objstore.EstimateObjectTableRows(ctx, tx, ont, ot.APIName, 1<<30)
		estTotal = est
		return eerr
	}); err != nil {
		return nil, err
	}

	jobID := newVectorBackfillJobID()
	var created VectorBackfillJob
	if err := s.withWriteTx(ctx, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
INSERT INTO oms.vector_backfill_job
  (id, org_id, ontology, ontology_version, object_type, property, embedding_mode, batch_size,
   rate_limit_rps, total_estimated, status, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'PENDING',$11)
RETURNING `+vectorBackfillSelectCols,
			jobID, orgID, ontology, ont.Version, ot.APIName, propName, mode, batchSize, rateLimit, estTotal, actor)
		var serr error
		created, serr = scanVectorBackfillJob(row)
		return serr
	}); err != nil {
		return nil, err
	}
	if s.vectorBackfillWorker != nil {
		s.vectorBackfillWorker.Wake()
	}
	return &created, nil
}

// ListVectorBackfillJobs returns recent vector backfill jobs for ontology under tenant RLS.
func (s *Service) ListVectorBackfillJobs(ctx context.Context, ontology string, limit int) ([]VectorBackfillJob, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []VectorBackfillJob
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT `+vectorBackfillSelectCols+`
FROM oms.vector_backfill_job
WHERE org_id = $1 AND ontology = $2
ORDER BY created_at DESC
LIMIT $3`, tenant.OrgFrom(ctx), ontology, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			j, serr := scanVectorBackfillJob(rows)
			if serr != nil {
				return serr
			}
			out = append(out, j)
		}
		return rows.Err()
	})
	if out == nil {
		out = []VectorBackfillJob{}
	}
	return out, err
}

// GetVectorBackfillJob fetches one vector backfill job by ID.
func (s *Service) GetVectorBackfillJob(ctx context.Context, ontology, jobID string) (*VectorBackfillJob, error) {
	var job VectorBackfillJob
	err := s.withReadTx(ctx, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT `+vectorBackfillSelectCols+`
FROM oms.vector_backfill_job
WHERE org_id = $1 AND ontology = $2 AND id = $3`, tenant.OrgFrom(ctx), ontology, jobID)
		var serr error
		job, serr = scanVectorBackfillJob(row)
		return serr
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperr.NotFound("vector backfill job %q not found", jobID)
	}
	if err != nil {
		return nil, err
	}
	return &job, nil
}

// TransitionVectorBackfillJob executes pause, resume, or cancel on a vector backfill job.
func (s *Service) TransitionVectorBackfillJob(ctx context.Context, ontology, jobID, action string) (*VectorBackfillJob, error) {
	var updated VectorBackfillJob
	err := s.withWriteTx(ctx, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT `+vectorBackfillSelectCols+`
FROM oms.vector_backfill_job
WHERE org_id = $1 AND ontology = $2 AND id = $3
FOR UPDATE`, tenant.OrgFrom(ctx), ontology, jobID)
		cur, serr := scanVectorBackfillJob(row)
		if errors.Is(serr, pgx.ErrNoRows) {
			return apperr.NotFound("vector backfill job %q not found", jobID)
		}
		if serr != nil {
			return serr
		}
		var nextStatus string
		setFinished := false
		clearErr := false
		switch action {
		case "pause":
			if cur.Status != VectorBackfillStatusPending && cur.Status != VectorBackfillStatusRunning {
				return apperr.Conflict("INVALID_STATE", "cannot pause job in status %s", cur.Status)
			}
			nextStatus = VectorBackfillStatusPaused
		case "resume":
			if cur.Status != VectorBackfillStatusPaused && cur.Status != VectorBackfillStatusFailed {
				return apperr.Conflict("INVALID_STATE", "cannot resume job in status %s", cur.Status)
			}
			nextStatus = VectorBackfillStatusPending
			clearErr = true
		case "cancel":
			if cur.Status == VectorBackfillStatusSucceeded || cur.Status == VectorBackfillStatusCancelled {
				return apperr.Conflict("INVALID_STATE", "cannot cancel job in status %s", cur.Status)
			}
			nextStatus = VectorBackfillStatusCancelled
			setFinished = true
		default:
			return apperr.BadRequest("INVALID_REQUEST", "unsupported vector backfill action %q", action)
		}
		errSummary := cur.ErrorSummary
		if clearErr {
			errSummary = ""
		}
		var uRow pgx.Row
		if setFinished {
			uRow = tx.QueryRow(ctx, `
UPDATE oms.vector_backfill_job
SET status = $4, error_summary = $5, finished_at = now(), updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING `+vectorBackfillSelectCols, tenant.OrgFrom(ctx), ontology, jobID, nextStatus, errSummary)
		} else {
			uRow = tx.QueryRow(ctx, `
UPDATE oms.vector_backfill_job
SET status = $4, error_summary = $5, finished_at = NULL, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING `+vectorBackfillSelectCols, tenant.OrgFrom(ctx), ontology, jobID, nextStatus, errSummary)
		}
		updated, serr = scanVectorBackfillJob(uRow)
		return serr
	})
	if err != nil {
		return nil, err
	}
	if action == "resume" && s.vectorBackfillWorker != nil {
		s.vectorBackfillWorker.Wake()
	}
	return &updated, nil
}

// ---------- HTTP Handlers for Resumable Vector Backfill ----------

func (h *Handler) startVectorBackfill(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	var req StartVectorBackfillRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := principalFrom(r)
	job, err := h.svc.StartVectorBackfill(r.Context(), ont, req, p.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, job)
}

func (h *Handler) listVectorBackfills(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	jobs, err := h.svc.ListVectorBackfillJobs(r.Context(), ont, 50)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

func (h *Handler) getVectorBackfill(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	jobID := chi.URLParam(r, "jobId")
	job, err := h.svc.GetVectorBackfillJob(r.Context(), ont, jobID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, job)
}

func (h *Handler) pauseVectorBackfill(w http.ResponseWriter, r *http.Request) {
	h.transitionVectorBackfill(w, r, "pause")
}

func (h *Handler) resumeVectorBackfill(w http.ResponseWriter, r *http.Request) {
	h.transitionVectorBackfill(w, r, "resume")
}

func (h *Handler) cancelVectorBackfill(w http.ResponseWriter, r *http.Request) {
	h.transitionVectorBackfill(w, r, "cancel")
}

func (h *Handler) transitionVectorBackfill(w http.ResponseWriter, r *http.Request, action string) {
	ont := chi.URLParam(r, "ont")
	jobID := chi.URLParam(r, "jobId")
	job, err := h.svc.TransitionVectorBackfillJob(r.Context(), ont, jobID, action)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, job)
}
