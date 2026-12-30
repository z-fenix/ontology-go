package action

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Action job modes and statuses persisted in edits.action_job.
const (
	ActionJobModeChunked = "CHUNKED"
	ActionJobModeAtomic  = "ATOMIC"

	ActionJobStatusQueued        = "QUEUED"
	ActionJobStatusRunning       = "RUNNING"
	ActionJobStatusSucceeded     = "SUCCEEDED"
	ActionJobStatusPartialFailed = "PARTIAL_FAILED"
	ActionJobStatusFailed        = "FAILED"
	ActionJobStatusCancelled     = "CANCELLED"
)

// ActionJob mirrors one persistent asynchronous bulk action job row in edits.action_job.
type ActionJob struct {
	ID              string     `json:"id"`
	OrgID           string     `json:"orgId,omitempty"`
	Ontology        string     `json:"ontology"`
	Branch          string     `json:"branch"`
	ActionType      string     `json:"actionType"`
	ActorID         string     `json:"actorId"`
	Mode            string     `json:"mode"`
	ChunkSize       int        `json:"chunkSize"`
	Status          string     `json:"status"`
	TotalItems      int        `json:"totalItems"`
	ProcessedItems  int        `json:"processedItems"`
	SucceededItems  int        `json:"succeededItems"`
	FailedItems     int        `json:"failedItems"`
	ActionRIDs      []string   `json:"actionRids,omitempty"`
	ErrorSummary    string     `json:"errorSummary,omitempty"`
	NotificationID  string     `json:"notificationId,omitempty"`
	CancelRequested bool       `json:"cancelRequested,omitempty"`
	StartedAt       *time.Time `json:"startedAt,omitempty"`
	FinishedAt      *time.Time `json:"finishedAt,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

// CreateActionJobRequest is the HTTP payload for POST /api/v1/ontologies/{ont}/actions/{action}/jobs.
type CreateActionJobRequest struct {
	Mode             string                 `json:"mode,omitempty"`      // CHUNKED (default) | ATOMIC
	ChunkSize        int                    `json:"chunkSize,omitempty"` // default 100
	Items            []map[string]any       `json:"items,omitempty"`     // explicit parameter objects per item (<= 10000)
	ObjectSetParam   string                 `json:"objectSetParam,omitempty"`
	ObjectSet        *objstore.ObjectSetDef `json:"objectSet,omitempty"`
	Parameters       map[string]any         `json:"parameters,omitempty"` // shared parameters merged with each objectSet ref
	OntologyVersion  *int64                 `json:"ontologyVersion,omitempty"`
	NotifyOnComplete *bool                  `json:"notifyOnComplete,omitempty"`
}

type actionJobPayload struct {
	Items            []map[string]any `json:"items"`
	OntologyVersion  *int64           `json:"ontologyVersion,omitempty"`
	NotifyOnComplete bool             `json:"notifyOnComplete"`
}

type actionJobStored struct {
	Job       ActionJob
	Actor     Actor
	Payload   actionJobPayload
	ErrorsCSV string
}

// ActionJobStore persists and manages edits.action_job rows under tenant RLS.
type ActionJobStore interface {
	CreateJob(ctx context.Context, rec actionJobStored) (*ActionJob, error)
	GetJob(ctx context.Context, ontology, jobID string) (*actionJobStored, error)
	ListJobs(ctx context.Context, ontology, actorFilter, statusFilter string, limit int) ([]ActionJob, error)
	RequestCancel(ctx context.Context, ontology, jobID string) (*ActionJob, error)
	MarkRunning(ctx context.Context, jobID string) error
	UpdateProgress(ctx context.Context, jobID string, processed, succeeded, failed int, actionRIDs []string, errorsCSV string) (cancelRequested bool, err error)
	FinishJob(ctx context.Context, jobID, status string, processed, succeeded, failed int, actionRIDs []string, errorsCSV, errorSummary, notifID string) error
	ListQueuedJobs(ctx context.Context, limit int) ([]actionJobStored, error)
}

// PGActionJobStore implements ActionJobStore on PostgreSQL 19 edits.action_job.
type PGActionJobStore struct {
	Pool *pgxpool.Pool
}

func newActionJobID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "ajob_" + hex.EncodeToString(b[:])
}

func sanitizeActorSnapshot(a Actor) Actor {
	a.RawAuthHeader = "" // never persist bearer credentials in PostgreSQL
	return a
}

func (s *PGActionJobStore) CreateJob(ctx context.Context, rec actionJobStored) (*ActionJob, error) {
	orgID := tenant.OrgFrom(ctx)
	if rec.Job.ID == "" {
		rec.Job.ID = newActionJobID()
	}
	if rec.Job.Branch == "" {
		rec.Job.Branch = tenant.DefaultBranch
	}
	if rec.Job.Mode == "" {
		rec.Job.Mode = ActionJobModeChunked
	}
	if rec.Job.ChunkSize <= 0 {
		rec.Job.ChunkSize = 100
	}
	if rec.Job.Status == "" {
		rec.Job.Status = ActionJobStatusQueued
	}
	actorRaw, err := json.Marshal(sanitizeActorSnapshot(rec.Actor))
	if err != nil {
		return nil, err
	}
	payloadRaw, err := json.Marshal(rec.Payload)
	if err != nil {
		return nil, err
	}
	var created, updated time.Time
	err = tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO edits.action_job
  (id, org_id, ontology, branch, action_type, actor_id, actor_snapshot, mode, chunk_size, status, total_items, payload)
VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,$8,$9,$10,$11,$12::jsonb)
RETURNING created_at, updated_at`,
			rec.Job.ID, orgID, rec.Job.Ontology, rec.Job.Branch, rec.Job.ActionType, rec.Job.ActorID,
			string(actorRaw), rec.Job.Mode, rec.Job.ChunkSize, rec.Job.Status, rec.Job.TotalItems, string(payloadRaw)).
			Scan(&created, &updated)
	})
	if err != nil {
		return nil, err
	}
	rec.Job.OrgID = orgID
	rec.Job.CreatedAt = created
	rec.Job.UpdatedAt = updated
	return &rec.Job, nil
}

func scanActionJobRow(row pgx.Row) (*actionJobStored, error) {
	var st actionJobStored
	var actorRaw, payloadRaw, ridsRaw []byte
	err := row.Scan(
		&st.Job.ID, &st.Job.OrgID, &st.Job.Ontology, &st.Job.Branch, &st.Job.ActionType, &st.Job.ActorID,
		&actorRaw, &st.Job.Mode, &st.Job.ChunkSize, &st.Job.Status,
		&st.Job.TotalItems, &st.Job.ProcessedItems, &st.Job.SucceededItems, &st.Job.FailedItems,
		&payloadRaw, &ridsRaw, &st.ErrorsCSV, &st.Job.ErrorSummary, &st.Job.NotificationID, &st.Job.CancelRequested,
		&st.Job.StartedAt, &st.Job.FinishedAt, &st.Job.CreatedAt, &st.Job.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(actorRaw, &st.Actor)
	_ = json.Unmarshal(payloadRaw, &st.Payload)
	_ = json.Unmarshal(ridsRaw, &st.Job.ActionRIDs)
	return &st, nil
}

const selectActionJobCols = `
SELECT id, org_id, ontology, branch, action_type, actor_id, actor_snapshot, mode, chunk_size, status,
       total_items, processed_items, succeeded_items, failed_items, payload, action_rids, errors_csv,
       error_summary, notification_id, cancel_requested, started_at, finished_at, created_at, updated_at
FROM edits.action_job`

func (s *PGActionJobStore) GetJob(ctx context.Context, ontology, jobID string) (*actionJobStored, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *actionJobStored
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		st, qerr := scanActionJobRow(tx.QueryRow(ctx,
			selectActionJobCols+` WHERE org_id = $1 AND ($2 = '' OR ontology = $2) AND id = $3`,
			orgID, ontology, jobID))
		if qerr != nil {
			return qerr
		}
		out = st
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return out, err
}

func (s *PGActionJobStore) ListJobs(ctx context.Context, ontology, actorFilter, statusFilter string, limit int) ([]ActionJob, error) {
	orgID := tenant.OrgFrom(ctx)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := make([]ActionJob, 0)
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx,
			selectActionJobCols+`
WHERE org_id = $1 AND ontology = $2
  AND ($3 = '' OR actor_id = $3)
  AND ($4 = '' OR status = $4)
ORDER BY created_at DESC LIMIT $5`,
			orgID, ontology, actorFilter, statusFilter, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			st, serr := scanActionJobRow(rows)
			if serr != nil {
				return serr
			}
			out = append(out, st.Job)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGActionJobStore) RequestCancel(ctx context.Context, ontology, jobID string) (*ActionJob, error) {
	orgID := tenant.OrgFrom(ctx)
	var out *ActionJob
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		st, qerr := scanActionJobRow(tx.QueryRow(ctx, `
UPDATE edits.action_job
SET cancel_requested = TRUE,
    status = CASE WHEN status = 'QUEUED' THEN 'CANCELLED' ELSE status END,
    finished_at = CASE WHEN status = 'QUEUED' THEN now() ELSE finished_at END,
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING id, org_id, ontology, branch, action_type, actor_id, actor_snapshot, mode, chunk_size, status,
          total_items, processed_items, succeeded_items, failed_items, payload, action_rids, errors_csv,
          error_summary, notification_id, cancel_requested, started_at, finished_at, created_at, updated_at`,
			orgID, ontology, jobID))
		if qerr != nil {
			return qerr
		}
		out = &st.Job
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return out, err
}

func (s *PGActionJobStore) MarkRunning(ctx context.Context, jobID string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE edits.action_job
SET status = 'RUNNING', started_at = now(), updated_at = now()
WHERE org_id = $1 AND id = $2 AND status = 'QUEUED' AND cancel_requested = FALSE`,
			orgID, jobID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrRunState
		}
		return nil
	})
}

func (s *PGActionJobStore) UpdateProgress(ctx context.Context, jobID string, processed, succeeded, failed int, actionRIDs []string, errorsCSV string) (bool, error) {
	orgID := tenant.OrgFrom(ctx)
	ridsRaw, _ := json.Marshal(actionRIDs)
	var cancelReq bool
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
UPDATE edits.action_job
SET processed_items = $3, succeeded_items = $4, failed_items = $5,
    action_rids = $6::jsonb, errors_csv = $7, updated_at = now()
WHERE org_id = $1 AND id = $2
RETURNING cancel_requested`,
			orgID, jobID, processed, succeeded, failed, string(ridsRaw), errorsCSV).Scan(&cancelReq)
	})
	return cancelReq, err
}

func (s *PGActionJobStore) FinishJob(ctx context.Context, jobID, status string, processed, succeeded, failed int, actionRIDs []string, errorsCSV, errorSummary, notifID string) error {
	orgID := tenant.OrgFrom(ctx)
	ridsRaw, _ := json.Marshal(actionRIDs)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE edits.action_job
SET status = $3, processed_items = $4, succeeded_items = $5, failed_items = $6,
    action_rids = $7::jsonb, errors_csv = $8, error_summary = $9, notification_id = $10,
    finished_at = now(), updated_at = now()
WHERE org_id = $1 AND id = $2`,
			orgID, jobID, status, processed, succeeded, failed, string(ridsRaw), errorsCSV, errorSummary, notifID)
		return err
	})
}

func (s *PGActionJobStore) ListQueuedJobs(ctx context.Context, limit int) ([]actionJobStored, error) {
	if limit <= 0 {
		limit = 10
	}
	orgID := tenant.OrgFrom(ctx)
	var out []actionJobStored
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx,
			selectActionJobCols+` WHERE org_id = $1 AND status = 'QUEUED' AND cancel_requested = FALSE ORDER BY created_at ASC LIMIT $2`,
			orgID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			st, serr := scanActionJobRow(rows)
			if serr != nil {
				return serr
			}
			out = append(out, *st)
		}
		return rows.Err()
	})
	return out, err
}

// ActionJobWorker executes queued asynchronous bulk action jobs in the background.
type ActionJobWorker struct {
	Engine   *Engine
	Store    ActionJobStore
	Interval time.Duration

	mu     sync.Mutex
	active map[string]bool
	wakeup chan struct{}
}

// NewActionJobWorker constructs a background worker for edits.action_job.
func NewActionJobWorker(engine *Engine, store ActionJobStore) *ActionJobWorker {
	return &ActionJobWorker{
		Engine:   engine,
		Store:    store,
		Interval: 2 * time.Second,
		active:   map[string]bool{},
		wakeup:   make(chan struct{}, 16),
	}
}

// Trigger wakes up the worker immediately after a new job is enqueued.
func (w *ActionJobWorker) Trigger(ctx context.Context, orgID, ontology, jobID string) {
	if w == nil || w.Store == nil || w.Engine == nil {
		return
	}
	go func() {
		jobCtx := omsclient.WithOntology(tenant.WithOrg(context.WithoutCancel(ctx), orgID), ontology)
		if err := w.ProcessJob(jobCtx, ontology, jobID); err != nil {
			slog.Warn("action job execution failed", "jobId", jobID, "err", err)
		}
	}()
}

// Run polls default organization queued jobs periodically (for recovery after restart).
func (w *ActionJobWorker) Run(ctx context.Context) {
	if w == nil || w.Store == nil || w.Engine == nil {
		return
	}
	iv := w.Interval
	if iv <= 0 {
		iv = 2 * time.Second
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pollCtx := tenant.WithOrg(ctx, tenant.DefaultOrgID)
			queued, err := w.Store.ListQueuedJobs(pollCtx, 10)
			if err != nil {
				continue
			}
			for _, q := range queued {
				jCtx := omsclient.WithOntology(tenant.WithOrg(ctx, q.Job.OrgID), q.Job.Ontology)
				_ = w.ProcessJob(jCtx, q.Job.Ontology, q.Job.ID)
			}
		}
	}
}

type jobErrorRow struct {
	Index     int
	ObjectRef string
	Code      string
	Message   string
}

func formatActionJobErrorsCSV(rows []jobErrorRow) string {
	if len(rows) == 0 {
		return ""
	}
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	_ = cw.Write([]string{"item_index", "object_ref", "error_code", "message"})
	for _, r := range rows {
		_ = cw.Write([]string{strconv.Itoa(r.Index), r.ObjectRef, r.Code, r.Message})
	}
	cw.Flush()
	return buf.String()
}

func summarizeJobItemRef(params map[string]any) string {
	for _, k := range []string{"id", "pk", "target", "object", "workOrder", "order", "item"} {
		if v, ok := params[k]; ok && v != nil {
			return fmt.Sprint(v)
		}
	}
	raw, _ := json.Marshal(params)
	if len(raw) > 80 {
		return string(raw[:80])
	}
	return string(raw)
}

// ProcessJob executes one queued ActionJob end-to-end and updates edits.action_job progress/status.
func (w *ActionJobWorker) ProcessJob(ctx context.Context, ontology, jobID string) error {
	w.mu.Lock()
	if w.active[jobID] {
		w.mu.Unlock()
		return nil
	}
	w.active[jobID] = true
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.active, jobID)
		w.mu.Unlock()
	}()

	st, err := w.Store.GetJob(ctx, ontology, jobID)
	if err != nil || st == nil {
		return err
	}
	if st.Job.Status != ActionJobStatusQueued {
		return nil
	}
	if st.Job.CancelRequested {
		return w.Store.FinishJob(ctx, jobID, ActionJobStatusCancelled, 0, 0, 0, nil, "", "cancelled before start", "")
	}
	if err := w.Store.MarkRunning(ctx, jobID); err != nil {
		if errors.Is(err, ErrRunState) {
			return nil
		}
		return err
	}

	runCtx := omsclient.WithOntology(tenant.WithOrg(ctx, st.Job.OrgID), st.Job.Ontology)
	runCtx = tenant.WithBranch(runCtx, st.Job.Branch)
	runCtx = objstore.WithCallerMarkings(runCtx, st.Actor.Markings)

	items := st.Payload.Items
	var actionRIDs []string
	var errRows []jobErrorRow
	processed, succeeded, failed := 0, 0, 0
	finalStatus := ActionJobStatusSucceeded
	errorSummary := ""

	if st.Job.Mode == ActionJobModeAtomic {
		reqs := make([]ApplyRequest, len(items))
		for i, params := range items {
			reqs[i] = ApplyRequest{
				ActionType:      st.Job.ActionType,
				Parameters:      params,
				OntologyVersion: st.Payload.OntologyVersion,
				Actor:           st.Actor,
				Mode:            ModeApply,
			}
		}
		results, aerr := w.Engine.ApplyBatchAtomic(runCtx, reqs)
		processed = len(items)
		if aerr != nil {
			ae := apperr.As(aerr)
			failed = len(items)
			finalStatus = ActionJobStatusFailed
			errorSummary = ae.Message
			errRows = append(errRows, jobErrorRow{Index: 0, ObjectRef: "atomic_batch", Code: ae.Code, Message: ae.Message})
		} else {
			succeeded = len(results)
			for _, r := range results {
				if r != nil && r.ActionRID != "" {
					actionRIDs = append(actionRIDs, r.ActionRID)
				}
			}
		}
	} else {
		chunkSize := st.Job.ChunkSize
		if chunkSize <= 0 {
			chunkSize = 100
		}
		cancelled := false
		for start := 0; start < len(items); start += chunkSize {
			end := start + chunkSize
			if end > len(items) {
				end = len(items)
			}
			for idx := start; idx < end; idx++ {
				params := items[idx]
				res, aerr := w.Engine.Apply(runCtx, ApplyRequest{
					ActionType:      st.Job.ActionType,
					Parameters:      params,
					OntologyVersion: st.Payload.OntologyVersion,
					IdempotencyKey:  fmt.Sprintf("job:%s:%d", jobID, idx),
					Actor:           st.Actor,
					Mode:            ModeApply,
				})
				processed++
				if aerr != nil {
					ae := apperr.As(aerr)
					failed++
					if errorSummary == "" {
						errorSummary = fmt.Sprintf("item %d: %s", idx, ae.Message)
					}
					errRows = append(errRows, jobErrorRow{
						Index:     idx,
						ObjectRef: summarizeJobItemRef(params),
						Code:      ae.Code,
						Message:   ae.Message,
					})
				} else {
					succeeded++
					if res != nil && res.ActionRID != "" {
						actionRIDs = append(actionRIDs, res.ActionRID)
					}
				}
			}
			csvText := formatActionJobErrorsCSV(errRows)
			cancelReq, uerr := w.Store.UpdateProgress(runCtx, jobID, processed, succeeded, failed, actionRIDs, csvText)
			if uerr == nil && cancelReq && end < len(items) {
				cancelled = true
				break
			}
		}
		switch {
		case cancelled:
			finalStatus = ActionJobStatusCancelled
		case failed == 0:
			finalStatus = ActionJobStatusSucceeded
		case succeeded > 0:
			finalStatus = ActionJobStatusPartialFailed
		default:
			finalStatus = ActionJobStatusFailed
		}
	}

	csvText := formatActionJobErrorsCSV(errRows)
	notifID := ""
	if st.Payload.NotifyOnComplete && w.Engine.Notify != nil && st.Actor.ID != "" {
		emitRes, nerr := w.Engine.Notify.Emit(runCtx, notify.Event{
			Ontology:       st.Job.Ontology,
			Category:       notify.CategoryActionNotify,
			Severity:       notify.SeverityInfo,
			Title:          fmt.Sprintf("Action job %s (%s): %s", jobID, st.Job.ActionType, finalStatus),
			Body:           fmt.Sprintf("Processed %d/%d items (%d succeeded, %d failed).", processed, len(items), succeeded, failed),
			DeepLink:       "?page=platform-monitor",
			ResourceKind:   "ActionJob",
			ResourceID:     jobID,
			RecipientUsers: []string{st.Actor.ID},
			SummaryFields: map[string]string{
				"jobId":      jobID,
				"actionType": st.Job.ActionType,
				"status":     finalStatus,
				"succeeded":  strconv.Itoa(succeeded),
				"failed":     strconv.Itoa(failed),
			},
			DedupeKey: "action-job:" + jobID,
		})
		if nerr == nil && emitRes.InboxCreated > 0 {
			notifID = "notified:" + jobID
		}
	}
	return w.Store.FinishJob(runCtx, jobID, finalStatus, processed, succeeded, failed, actionRIDs, csvText, errorSummary, notifID)
}

// ---------- HTTP Handlers for Async Bulk Action Jobs ----------

func (h *Handler) canSeeActionJob(actor Actor, jobOwner string) bool {
	if actor.ID == jobOwner || (actor.OnBehalfOf != "" && actor.OnBehalfOf == jobOwner) {
		return true
	}
	return slices.ContainsFunc(actor.Groups, func(g string) bool {
		return g == "sys_admin" || g == "platform_admin" || slices.Contains(h.AuditGroups, g)
	})
}

func (h *Handler) createActionJob(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if h.JobStore == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "ACTION_JOBS_UNAVAILABLE", "async action job store is not configured"))
		return
	}
	var body CreateActionJobRequest
	if err := decode(w, r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	actionName := chi.URLParam(r, "action")
	ont, err := h.Engine.resolveOntology(r.Context(), body.OntologyVersion)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	at, exists := ont.ActionTypes[actionName]
	if !exists {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "ACTION_TYPE_NOT_FOUND", "action type %q not found", actionName))
		return
	}
	mode := strings.ToUpper(strings.TrimSpace(body.Mode))
	if mode == "" {
		mode = ActionJobModeChunked
	}
	if mode != ActionJobModeChunked && mode != ActionJobModeAtomic {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_JOB_MODE", "mode must be CHUNKED or ATOMIC"))
		return
	}
	chunkSize := body.ChunkSize
	if chunkSize <= 0 {
		chunkSize = 100
	}
	if chunkSize > MaxActionObjectSetSize {
		chunkSize = MaxActionObjectSetSize
	}

	items := body.Items
	if len(items) == 0 && body.ObjectSet != nil {
		// Expand ObjectSet under caller's live permissions now and fan out per-object parameter payloads.
		paramName := strings.TrimSpace(body.ObjectSetParam)
		if paramName == "" {
			for _, pn := range at.ParamOrder {
				pk := at.Parameters[pn].Type.Kind
				if pk == spec.KindObjectRef || pk == spec.KindObjectSet {
					paramName = pn
					break
				}
			}
		}
		ap := at.Parameters[paramName]
		if ap == nil {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_PARAMETER", "objectSetParam %q not found on action %q", paramName, actionName))
			return
		}
		refs, eerr := h.Engine.expandOneObjectSet(r.Context(), ont, ap, &objectSetSpec{def: body.ObjectSet}, actor)
		if eerr != nil {
			httpx.WriteError(w, r, eerr)
			return
		}
		if ap.Type.Kind == spec.KindObjectSet {
			merged := map[string]any{}
			for k, v := range body.Parameters {
				merged[k] = v
			}
			refMaps := make([]any, len(refs))
			for i, rf := range refs {
				if ap.Type.Interface != "" {
					refMaps[i] = map[string]any{"type": rf.Type, "pk": rf.PK}
				} else {
					refMaps[i] = rf.PK
				}
			}
			merged[paramName] = refMaps
			items = []map[string]any{merged}
		} else {
			items = make([]map[string]any, 0, len(refs))
			for _, rf := range refs {
				merged := map[string]any{}
				for k, v := range body.Parameters {
					merged[k] = v
				}
				if ap.Type.Interface != "" {
					merged[paramName] = map[string]any{"type": rf.Type, "pk": rf.PK}
				} else {
					merged[paramName] = rf.PK
				}
				items = append(items, merged)
			}
		}
	}

	if len(items) == 0 {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_JOB_ITEMS", "at least one item or non-empty objectSet is required"))
		return
	}
	if len(items) > MaxActionObjectSetSize {
		httpx.WriteError(w, r, apperr.New(http.StatusBadRequest, "ACTION_OBJECT_SET_LIMIT_EXCEEDED",
			"async action job cannot exceed %d items (got %d)", MaxActionObjectSetSize, len(items)))
		return
	}

	notifyComplete := true
	if body.NotifyOnComplete != nil {
		notifyComplete = *body.NotifyOnComplete
	}
	job, err := h.JobStore.CreateJob(r.Context(), actionJobStored{
		Job: ActionJob{
			Ontology:   ont.APIName,
			Branch:     tenant.BranchFrom(r.Context()),
			ActionType: actionName,
			ActorID:    actor.ID,
			Mode:       mode,
			ChunkSize:  chunkSize,
			Status:     ActionJobStatusQueued,
			TotalItems: len(items),
		},
		Actor: actor,
		Payload: actionJobPayload{
			Items:            items,
			OntologyVersion:  body.OntologyVersion,
			NotifyOnComplete: notifyComplete,
		},
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if h.JobWorker != nil {
		h.JobWorker.Trigger(r.Context(), tenant.OrgFrom(r.Context()), ont.APIName, job.ID)
	}
	httpx.WriteJSON(w, http.StatusAccepted, job)
}

func (h *Handler) listActionJobs(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if h.JobStore == nil {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"jobs": []ActionJob{}})
		return
	}
	actorFilter := actor.ID
	if h.canSeeActionJob(actor, "") {
		actorFilter = strings.TrimSpace(r.URL.Query().Get("actor"))
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	jobs, err := h.JobStore.ListJobs(r.Context(), h.requestOntology(r), actorFilter, strings.TrimSpace(r.URL.Query().Get("status")), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

func (h *Handler) getActionJob(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if h.JobStore == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "ACTION_JOBS_UNAVAILABLE", "async action job store is not configured"))
		return
	}
	st, err := h.JobStore.GetJob(r.Context(), h.requestOntology(r), chi.URLParam(r, "jobId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if st == nil || !h.canSeeActionJob(actor, st.Job.ActorID) {
		httpx.WriteError(w, r, apperr.NotFound("action job not found"))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, st.Job)
}

func (h *Handler) getActionJobErrorsCSV(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if h.JobStore == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "ACTION_JOBS_UNAVAILABLE", "async action job store is not configured"))
		return
	}
	st, err := h.JobStore.GetJob(r.Context(), h.requestOntology(r), chi.URLParam(r, "jobId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if st == nil || !h.canSeeActionJob(actor, st.Job.ActorID) {
		httpx.WriteError(w, r, apperr.NotFound("action job not found"))
		return
	}
	csvBody := st.ErrorsCSV
	if csvBody == "" {
		csvBody = "item_index,object_ref,error_code,message\n"
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-errors.csv"`, st.Job.ID))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(csvBody))
}

func (h *Handler) cancelActionJob(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	if h.JobStore == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "ACTION_JOBS_UNAVAILABLE", "async action job store is not configured"))
		return
	}
	ont := h.requestOntology(r)
	jobID := chi.URLParam(r, "jobId")
	st, err := h.JobStore.GetJob(r.Context(), ont, jobID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if st == nil || !h.canSeeActionJob(actor, st.Job.ActorID) {
		httpx.WriteError(w, r, apperr.NotFound("action job not found"))
		return
	}
	updated, err := h.JobStore.RequestCancel(r.Context(), ont, jobID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, updated)
}
