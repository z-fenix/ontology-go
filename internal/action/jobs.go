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
	ImportFilename  string     `json:"importFilename,omitempty"`
	SourceFormat    string     `json:"sourceFormat,omitempty"`
	ScenarioID      string     `json:"scenarioId,omitempty"`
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
	Items            []map[string]any       `json:"items"`
	OntologyVersion  *int64                 `json:"ontologyVersion,omitempty"`
	NotifyOnComplete bool                   `json:"notifyOnComplete"`
	SourceHeaders    []string               `json:"sourceHeaders,omitempty"`
	RowNumbers       []int                  `json:"rowNumbers,omitempty"`
	RawRows          [][]string             `json:"rawRows,omitempty"`
	PreParseErrors   map[int]ImportRowError `json:"preParseErrors,omitempty"`
}

type actionJobStored struct {
	Job       ActionJob
	Actor     Actor
	Payload   actionJobPayload
	ErrorsCSV string
	Claim     jobClaim
	Attempts  int // claims since progress was last recorded, this one included

	BlockedSince *time.Time // since when the job waits for its ontology
	Interrupted  bool       // it was RUNNING when it was claimed
	Unleased     bool       // it was started by a service that did not know leases, idempotency keys of atomic batches and fixed versions yet
}

// ActionJobStore persists and manages edits.action_job rows under tenant RLS.
type ActionJobStore interface {
	CreateJob(ctx context.Context, rec actionJobStored) (*ActionJob, error)
	GetJob(ctx context.Context, ontology, jobID string) (*actionJobStored, error)
	ListJobs(ctx context.Context, ontology, actorFilter, statusFilter string, limit int) ([]ActionJob, error)
	RequestCancel(ctx context.Context, ontology, jobID string) (*ActionJob, error)
	// ClaimJob gives the job to one worker for as long as it renews the lease, and returns it with the progress that
	// was recorded. It returns nil if the job neither waits nor was left by its worker.
	ClaimJob(ctx context.Context, ontology, jobID string, lease time.Duration) (*actionJobStored, error)
	// The methods that take a claim return errJobTaken if the worker does not have the job any more.
	RenewClaim(ctx context.Context, claim jobClaim, lease time.Duration) error
	UpdateProgress(ctx context.Context, claim jobClaim, processed, succeeded, failed int, actionRIDs []string, errorsCSV string) (cancelRequested bool, err error)
	// FixVersion makes every later worker use the version for a job that was created without one.
	FixVersion(ctx context.Context, claim jobClaim, version int64) error
	// Postpone gives the claim up. The job can be claimed again after a while, and it is not counted as interrupted.
	Postpone(ctx context.Context, claim jobClaim, status string, after time.Duration, blockedSince time.Time, summary string) error
	FinishJob(ctx context.Context, claim jobClaim, status string, processed, succeeded, failed int, actionRIDs []string, errorsCSV, errorSummary, notifID string) error
	// ListClaimableJobs returns the jobs of any active organization that wait or were left by their worker, oldest first
	// and at most limit of each organization. Together with an error it returns those of the organizations that could
	// be read.
	ListClaimableJobs(ctx context.Context, limit int) ([]actionJobStored, error)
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
  (id, org_id, ontology, branch, action_type, actor_id, actor_snapshot, mode, chunk_size, status, total_items, payload, import_filename, source_format, scenario_id)
VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb,$8,$9,$10,$11,$12::jsonb,$13,$14,$15)
RETURNING created_at, updated_at`,
			rec.Job.ID, orgID, rec.Job.Ontology, rec.Job.Branch, rec.Job.ActionType, rec.Job.ActorID,
			string(actorRaw), rec.Job.Mode, rec.Job.ChunkSize, rec.Job.Status, rec.Job.TotalItems, string(payloadRaw),
			rec.Job.ImportFilename, rec.Job.SourceFormat, rec.Job.ScenarioID).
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

// scanActionJobRow reads actionJobCols and any columns after them.
func scanActionJobRow(row pgx.Row, more ...any) (*actionJobStored, error) {
	var st actionJobStored
	var actorRaw, payloadRaw, ridsRaw []byte
	err := row.Scan(append([]any{
		&st.Job.ID, &st.Job.OrgID, &st.Job.Ontology, &st.Job.Branch, &st.Job.ActionType, &st.Job.ActorID,
		&actorRaw, &st.Job.Mode, &st.Job.ChunkSize, &st.Job.Status,
		&st.Job.TotalItems, &st.Job.ProcessedItems, &st.Job.SucceededItems, &st.Job.FailedItems,
		&payloadRaw, &ridsRaw, &st.ErrorsCSV, &st.Job.ErrorSummary, &st.Job.NotificationID, &st.Job.CancelRequested,
		&st.Job.StartedAt, &st.Job.FinishedAt, &st.Job.CreatedAt, &st.Job.UpdatedAt, &st.Claim.token, &st.Attempts, &st.BlockedSince,
		&st.Job.ImportFilename, &st.Job.SourceFormat, &st.Job.ScenarioID,
	}, more...)...)
	if err != nil {
		return nil, err
	}
	st.Claim.jobID = st.Job.ID
	_ = json.Unmarshal(actorRaw, &st.Actor)
	_ = json.Unmarshal(payloadRaw, &st.Payload)
	_ = json.Unmarshal(ridsRaw, &st.Job.ActionRIDs)
	return &st, nil
}

const (
	actionJobCols = `id, org_id, ontology, branch, action_type, actor_id, actor_snapshot, mode, chunk_size, status,
       total_items, processed_items, succeeded_items, failed_items, payload, action_rids, errors_csv,
       error_summary, notification_id, cancel_requested, started_at, finished_at, created_at, updated_at,
       claim_token, claim_attempts, blocked_since, import_filename, source_format, scenario_id`
	selectActionJobCols = `
SELECT ` + actionJobCols + `
FROM edits.action_job`
	// claimableActionJob is true for a job that waits, and for one whose worker is gone.
	claimableActionJob = `(status = 'QUEUED' AND (lease_until IS NULL OR lease_until < now())
       OR status = 'RUNNING' AND COALESCE(lease_until, updated_at + interval '1 minute') < now())`
)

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
RETURNING `+actionJobCols,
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

func (s *PGActionJobStore) ClaimJob(ctx context.Context, ontology, jobID string, lease time.Duration) (*actionJobStored, error) {
	var out *actionJobStored
	var interrupted, unleased bool
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) (err error) {
		out, err = scanActionJobRow(tx.QueryRow(ctx, `
WITH due AS (
  SELECT id AS due_id, status = 'RUNNING' AS interrupted, status = 'RUNNING' AND lease_until IS NULL AS unleased
  FROM edits.action_job
  WHERE org_id = $1 AND ($2 = '' OR ontology = $2) AND id = $3 AND `+claimableActionJob+`
  FOR UPDATE SKIP LOCKED
)
UPDATE edits.action_job
SET status = 'RUNNING', started_at = COALESCE(started_at, now()), updated_at = now(),
    claim_token = claim_token + 1, claim_attempts = claim_attempts + 1,
    lease_until = clock_timestamp() + make_interval(secs => $4)
FROM due
WHERE org_id = $1 AND id = due_id
RETURNING `+actionJobCols+`, interrupted, unleased`, tenant.OrgFrom(ctx), ontology, jobID, lease.Seconds()), &interrupted, &unleased)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out.Interrupted, out.Unleased = interrupted, unleased
	return out, nil
}

func (s *PGActionJobStore) FixVersion(ctx context.Context, claim jobClaim, version int64) error {
	return s.updateClaimed(ctx, `
UPDATE edits.action_job SET payload = jsonb_set(payload, '{ontologyVersion}', to_jsonb($4::bigint)), updated_at = now()
WHERE org_id = $1 AND id = $2 AND claim_token = $3 AND status = 'RUNNING'`, claim, version)
}

func (s *PGActionJobStore) Postpone(ctx context.Context, claim jobClaim, status string, after time.Duration, blockedSince time.Time, summary string) error {
	return s.updateClaimed(ctx, `
UPDATE edits.action_job
SET status = $4, lease_until = clock_timestamp() + make_interval(secs => $5), blocked_since = $6, error_summary = $7,
    claim_attempts = GREATEST(claim_attempts - 1, 0), updated_at = now()
WHERE org_id = $1 AND id = $2 AND claim_token = $3 AND status = 'RUNNING'`,
		claim, status, after.Seconds(), blockedSince, summary)
}

func (s *PGActionJobStore) RenewClaim(ctx context.Context, claim jobClaim, lease time.Duration) error {
	return s.updateClaimed(ctx, `
UPDATE edits.action_job SET lease_until = clock_timestamp() + make_interval(secs => $4)
WHERE org_id = $1 AND id = $2 AND claim_token = $3 AND status = 'RUNNING'`, claim, lease.Seconds())
}

// updateClaimed runs sql, whose first arguments are the organization, the job and the token of the claim.
func (s *PGActionJobStore) updateClaimed(ctx context.Context, sql string, claim jobClaim, args ...any) error {
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sql, append([]any{tenant.OrgFrom(ctx), claim.jobID, claim.token}, args...)...)
		if err == nil && tag.RowsAffected() == 0 {
			return errJobTaken
		}
		return err
	})
}

func (s *PGActionJobStore) UpdateProgress(ctx context.Context, claim jobClaim, processed, succeeded, failed int, actionRIDs []string, errorsCSV string) (bool, error) {
	ridsRaw, _ := json.Marshal(actionRIDs)
	var cancelReq bool
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
UPDATE edits.action_job
SET processed_items = $4, succeeded_items = $5, failed_items = $6,
    action_rids = $7::jsonb, errors_csv = $8, claim_attempts = 0, blocked_since = NULL, updated_at = now()
WHERE org_id = $1 AND id = $2 AND claim_token = $3 AND status = 'RUNNING'
RETURNING cancel_requested`,
			tenant.OrgFrom(ctx), claim.jobID, claim.token, processed, succeeded, failed, string(ridsRaw), errorsCSV).Scan(&cancelReq)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, errJobTaken
	}
	return cancelReq, err
}

func (s *PGActionJobStore) FinishJob(ctx context.Context, claim jobClaim, status string, processed, succeeded, failed int, actionRIDs []string, errorsCSV, errorSummary, notifID string) error {
	ridsRaw, _ := json.Marshal(actionRIDs)
	return s.updateClaimed(ctx, `
UPDATE edits.action_job
SET status = $4, processed_items = $5, succeeded_items = $6, failed_items = $7,
    action_rids = $8::jsonb, errors_csv = $9, error_summary = $10, notification_id = $11,
    lease_until = NULL, blocked_since = NULL, finished_at = now(), updated_at = now()
WHERE org_id = $1 AND id = $2 AND claim_token = $3 AND status = 'RUNNING'`,
		claim, status, processed, succeeded, failed, string(ridsRaw), errorsCSV, errorSummary, notifID)
}

func (s *PGActionJobStore) ListClaimableJobs(ctx context.Context, limit int) ([]actionJobStored, error) {
	if limit <= 0 {
		limit = 10
	}
	orgs, err := tenant.Organizations(ctx, s.Pool)
	if err != nil {
		return nil, err
	}
	var out []actionJobStored
	var failed []error
	for _, org := range orgs {
		orgCtx := tenant.WithOrg(ctx, org)
		err := tenant.WithReadTx(orgCtx, s.Pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(orgCtx,
				selectActionJobCols+` WHERE org_id = $1 AND `+claimableActionJob+` ORDER BY created_at ASC LIMIT $2`,
				org, limit)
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
		if err != nil {
			failed = append(failed, fmt.Errorf("organization %s: %w", org, err))
		}
	}
	return out, errors.Join(failed...)
}

// ActionJobWorker executes queued asynchronous bulk action jobs in the background.
type ActionJobWorker struct {
	Engine   *Engine
	Store    ActionJobStore
	Interval time.Duration
	Lease    time.Duration // actionJobLease if 0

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

// Run periodically takes on the jobs of every organization that wait or that a stopped service left unfinished.
// Several workers may run at the same time: ClaimJob lets only one of them have a job.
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
			jobs, err := w.Store.ListClaimableJobs(ctx, 10)
			if err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "cannot list the waiting action jobs of every organization", "err", err)
			}
			for _, q := range jobs {
				jCtx := omsclient.WithOntology(tenant.WithOrg(ctx, q.Job.OrgID), q.Job.Ontology)
				if err := w.ProcessJob(jCtx, q.Job.Ontology, q.Job.ID); err != nil && ctx.Err() == nil {
					slog.WarnContext(jCtx, "action job execution failed", "jobId", q.Job.ID, "err", err)
				}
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

// parseActionJobErrorsCSV is the inverse of formatActionJobErrorsCSV.
func parseActionJobErrorsCSV(text string) ([]jobErrorRow, error) {
	records, err := csv.NewReader(strings.NewReader(text)).ReadAll()
	if err != nil || len(records) == 0 {
		return nil, err
	}
	rows := make([]jobErrorRow, 0, len(records)-1)
	for _, r := range records[1:] {
		if len(r) != 4 {
			return nil, fmt.Errorf("a recorded error has %d fields instead of 4", len(r))
		}
		idx, err := strconv.Atoi(r[0])
		if err != nil {
			return nil, err
		}
		rows = append(rows, jobErrorRow{Index: idx, ObjectRef: r[1], Code: r[2], Message: r[3]})
	}
	return rows, nil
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

// ProcessJob claims an ActionJob that waits or was left by its worker, executes what is left of it and updates
// edits.action_job progress/status. It leaves the job to another worker when ctx is cancelled.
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

	st, err := w.Store.ClaimJob(ctx, ontology, jobID, w.lease())
	if err != nil || st == nil {
		return err
	}
	// An item is not cut off halfway when the service stops, so runCtx is not cancelled with ctx.
	runCtx := omsclient.WithOntology(tenant.WithOrg(context.WithoutCancel(ctx), st.Job.OrgID), st.Job.Ontology)
	runCtx = tenant.WithBranch(runCtx, st.Job.Branch)
	runCtx = objstore.WithCallerMarkings(runCtx, st.Actor.Markings)
	runCtx = withJobClaim(runCtx, st.Claim)
	lost, release := w.keepClaim(runCtx, st.Claim)
	defer release()

	err = w.runClaimed(ctx, runCtx, st, lost)
	switch {
	case errors.Is(err, errJobTaken):
		slog.InfoContext(runCtx, "another worker goes on with the action job", "jobId", jobID)
		return nil
	case errors.Is(err, errJobPostponed):
		return nil
	}
	return err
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
			OntologyVersion:  &ont.Version, // a version published meanwhile does not change what the job does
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
		if len(st.Payload.SourceHeaders) > 0 {
			csvBody = strings.Join(append(append([]string(nil), st.Payload.SourceHeaders...), "_row_number", "_error_code", "_error_message"), ",") + "\n"
		} else {
			csvBody = "item_index,object_ref,error_code,message\n"
		}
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
