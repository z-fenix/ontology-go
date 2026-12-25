package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	ScheduledStatusPendingApproval = "PENDING_APPROVAL"
	ScheduledStatusScheduled       = "SCHEDULED"
	ScheduledStatusExecuting       = "EXECUTING"
	ScheduledStatusCommitted       = "COMMITTED"
	ScheduledStatusCancelled       = "CANCELLED"
	ScheduledStatusFailedConflict  = "FAILED_CONFLICT"
	ScheduledStatusFailed          = "FAILED"
)

// ScheduledAction mirrors one row of edits.scheduled_action.
type ScheduledAction struct {
	ID             string           `json:"id"`
	OrgID          string           `json:"orgId"`
	Ontology       string           `json:"ontology"`
	ActionType     string           `json:"actionType"`
	Parameters     map[string]any   `json:"parameters"`
	TargetVersions map[string]int64 `json:"targetVersions,omitempty"`
	ActorID        string           `json:"actorId"`
	ActorKind      ActorKind        `json:"actorKind"`
	ActorGroups    []string         `json:"actorGroups,omitempty"`
	ActorRoles     []string         `json:"actorRoles,omitempty"`
	ActorClearance string           `json:"actorClearance,omitempty"`
	ActorMarkings  []string         `json:"actorMarkings,omitempty"`
	ApprovalID     string           `json:"approvalId,omitempty"`
	ScheduledAt    time.Time        `json:"scheduledAt"`
	Status         string           `json:"status"`
	CancelReason   string           `json:"cancelReason,omitempty"`
	CancelledBy    string           `json:"cancelledBy,omitempty"`
	CancelledAt    *time.Time       `json:"cancelledAt,omitempty"`
	ActionRunID    string           `json:"actionRunId,omitempty"`
	ErrorCode      string           `json:"errorCode,omitempty"`
	ErrorMessage   string           `json:"errorMessage,omitempty"`
	CreatedAt      time.Time        `json:"createdAt"`
	UpdatedAt      time.Time        `json:"updatedAt"`
}

// ScheduledActionStore persists deferred/cancellable actions under PostgreSQL 19 strict RLS.
type ScheduledActionStore interface {
	Create(ctx context.Context, rec *ScheduledAction) error
	Get(ctx context.Context, ontology, id string) (*ScheduledAction, error)
	FindByApprovalID(ctx context.Context, ontology, approvalID string) (*ScheduledAction, error)
	List(ctx context.Context, ontology, actorID, status string, includeAll bool, limit int) ([]*ScheduledAction, error)
	ActivateAfterApproval(ctx context.Context, ontology, approvalID string) (*ScheduledAction, error)
	CancelByApproval(ctx context.Context, ontology, approvalID, cancelledBy, reason string) error
	Cancel(ctx context.Context, ontology, id, cancelledBy, reason string) (*ScheduledAction, error)
	ClaimDue(ctx context.Context, ontology string, now time.Time, limit int) ([]*ScheduledAction, error)
	Complete(ctx context.Context, ontology, id, status, actionRunID, errCode, errMsg string) error
}

// PGScheduledActionStore implements ScheduledActionStore on PostgreSQL edits.scheduled_action.
type PGScheduledActionStore struct {
	DB *pgxpool.Pool
}

func scanScheduledAction(row pgx.CollectableRow) (*ScheduledAction, error) {
	var rec ScheduledAction
	var rawParams, rawVers []byte
	var kindStr string
	if err := row.Scan(
		&rec.ID, &rec.OrgID, &rec.Ontology, &rec.ActionType,
		&rawParams, &rawVers,
		&rec.ActorID, &kindStr, &rec.ActorGroups, &rec.ActorRoles, &rec.ActorClearance, &rec.ActorMarkings,
		&rec.ApprovalID, &rec.ScheduledAt, &rec.Status,
		&rec.CancelReason, &rec.CancelledBy, &rec.CancelledAt,
		&rec.ActionRunID, &rec.ErrorCode, &rec.ErrorMessage,
		&rec.CreatedAt, &rec.UpdatedAt,
	); err != nil {
		return nil, err
	}
	rec.ActorKind = ActorKind(strings.ToUpper(strings.TrimSpace(kindStr)))
	if rec.ActorKind == "" {
		rec.ActorKind = ActorUser
	}
	rec.Parameters = map[string]any{}
	if len(rawParams) > 0 {
		_ = json.Unmarshal(rawParams, &rec.Parameters)
	}
	rec.TargetVersions = map[string]int64{}
	if len(rawVers) > 0 {
		_ = json.Unmarshal(rawVers, &rec.TargetVersions)
	}
	if rec.ActorGroups == nil {
		rec.ActorGroups = []string{}
	}
	if rec.ActorRoles == nil {
		rec.ActorRoles = []string{}
	}
	if rec.ActorMarkings == nil {
		rec.ActorMarkings = []string{}
	}
	return &rec, nil
}

const scheduledSelectCols = `
id, org_id, ontology, action_type, parameters_json, target_versions_json,
actor_id, actor_kind, actor_groups, actor_roles, actor_clearance, actor_markings,
approval_id, scheduled_at, status, cancel_reason, cancelled_by, cancelled_at,
action_run_id, error_code, error_message, created_at, updated_at`

func (s *PGScheduledActionStore) Create(ctx context.Context, rec *ScheduledAction) error {
	if s == nil || s.DB == nil {
		return apperr.New(http.StatusNotImplemented, "SCHEDULED_ACTION_STORE_UNAVAILABLE", "scheduled action store is not configured")
	}
	if rec.ID == "" {
		rec.ID = "sched_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if rec.OrgID == "" {
		rec.OrgID = tenant.OrgFrom(ctx)
	}
	kind := strings.ToLower(string(rec.ActorKind))
	if kind == "" {
		kind = "user"
	}
	rawParams, err := json.Marshal(rec.Parameters)
	if err != nil {
		return err
	}
	vers := rec.TargetVersions
	if vers == nil {
		vers = map[string]int64{}
	}
	rawVers, err := json.Marshal(vers)
	if err != nil {
		return err
	}
	groups := rec.ActorGroups
	if groups == nil {
		groups = []string{}
	}
	roles := rec.ActorRoles
	if roles == nil {
		roles = []string{}
	}
	marks := rec.ActorMarkings
	if marks == nil {
		marks = []string{}
	}
	return tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO edits.scheduled_action (
  id, org_id, ontology, action_type, parameters_json, target_versions_json,
  actor_id, actor_kind, actor_groups, actor_roles, actor_clearance, actor_markings,
  approval_id, scheduled_at, status
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
RETURNING created_at, updated_at`,
			rec.ID, rec.OrgID, rec.Ontology, rec.ActionType, rawParams, rawVers,
			rec.ActorID, kind, groups, roles, rec.ActorClearance, marks,
			rec.ApprovalID, rec.ScheduledAt.UTC(), rec.Status,
		).Scan(&rec.CreatedAt, &rec.UpdatedAt)
	})
}

func (s *PGScheduledActionStore) Get(ctx context.Context, ontology, id string) (*ScheduledAction, error) {
	if s == nil || s.DB == nil {
		return nil, nil
	}
	var out []*ScheduledAction
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+scheduledSelectCols+`
FROM edits.scheduled_action
WHERE org_id = $1 AND ontology = $2 AND id = $3`, tenant.OrgFrom(ctx), ontology, id)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanScheduledAction)
		return err
	})
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return out[0], nil
}

func (s *PGScheduledActionStore) FindByApprovalID(ctx context.Context, ontology, approvalID string) (*ScheduledAction, error) {
	if s == nil || s.DB == nil || strings.TrimSpace(approvalID) == "" {
		return nil, nil
	}
	var out []*ScheduledAction
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+scheduledSelectCols+`
FROM edits.scheduled_action
WHERE org_id = $1 AND ontology = $2 AND approval_id = $3
ORDER BY created_at DESC LIMIT 1`, tenant.OrgFrom(ctx), ontology, approvalID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanScheduledAction)
		return err
	})
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return out[0], nil
}

func (s *PGScheduledActionStore) List(ctx context.Context, ontology, actorID, status string, includeAll bool, limit int) ([]*ScheduledAction, error) {
	if s == nil || s.DB == nil {
		return []*ScheduledAction{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	var (
		clauses = []string{"org_id = $1", "ontology = $2"}
		args    = []any{orgID, ontology}
		idx     = 3
	)
	if !includeAll {
		clauses = append(clauses, fmt.Sprintf("actor_id = $%d", idx))
		args = append(args, actorID)
		idx++
	}
	if st := strings.ToUpper(strings.TrimSpace(status)); st != "" {
		clauses = append(clauses, fmt.Sprintf("status = $%d", idx))
		args = append(args, st)
		idx++
	}
	args = append(args, limit)
	q := fmt.Sprintf(`SELECT %s FROM edits.scheduled_action WHERE %s ORDER BY scheduled_at ASC, created_at DESC LIMIT $%d`,
		scheduledSelectCols, strings.Join(clauses, " AND "), idx)
	out := []*ScheduledAction{}
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanScheduledAction)
		return err
	})
	if out == nil {
		out = []*ScheduledAction{}
	}
	return out, err
}

func (s *PGScheduledActionStore) ActivateAfterApproval(ctx context.Context, ontology, approvalID string) (*ScheduledAction, error) {
	if s == nil || s.DB == nil || strings.TrimSpace(approvalID) == "" {
		return nil, nil
	}
	var out []*ScheduledAction
	err := tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
UPDATE edits.scheduled_action
SET status = 'SCHEDULED', updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND approval_id = $3 AND status = 'PENDING_APPROVAL'
RETURNING `+scheduledSelectCols, tenant.OrgFrom(ctx), ontology, approvalID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanScheduledAction)
		return err
	})
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return out[0], nil
}

func (s *PGScheduledActionStore) CancelByApproval(ctx context.Context, ontology, approvalID, cancelledBy, reason string) error {
	if s == nil || s.DB == nil || strings.TrimSpace(approvalID) == "" {
		return nil
	}
	return tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE edits.scheduled_action
SET status = 'CANCELLED', cancelled_by = $4, cancel_reason = $5, cancelled_at = now(), updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND approval_id = $3 AND status IN ('PENDING_APPROVAL', 'SCHEDULED')`,
			tenant.OrgFrom(ctx), ontology, approvalID, cancelledBy, reason)
		return err
	})
}

func (s *PGScheduledActionStore) Cancel(ctx context.Context, ontology, id, cancelledBy, reason string) (*ScheduledAction, error) {
	if s == nil || s.DB == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SCHEDULED_ACTION_STORE_UNAVAILABLE", "scheduled action store is not configured")
	}
	var out []*ScheduledAction
	err := tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
UPDATE edits.scheduled_action
SET status = 'CANCELLED', cancelled_by = $4, cancel_reason = $5, cancelled_at = now(), updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3 AND status IN ('PENDING_APPROVAL', 'SCHEDULED')
RETURNING `+scheduledSelectCols,
			tenant.OrgFrom(ctx), ontology, id, cancelledBy, reason)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanScheduledAction)
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out[0], nil
}

func (s *PGScheduledActionStore) ClaimDue(ctx context.Context, ontology string, now time.Time, limit int) ([]*ScheduledAction, error) {
	if s == nil || s.DB == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 25
	}
	var out []*ScheduledAction
	err := tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
WITH due AS (
  SELECT id
  FROM edits.scheduled_action
  WHERE org_id = $1 AND ontology = $2 AND status = 'SCHEDULED' AND scheduled_at <= $3
  ORDER BY scheduled_at ASC
  LIMIT $4
  FOR UPDATE SKIP LOCKED
)
UPDATE edits.scheduled_action s
SET status = 'EXECUTING', updated_at = now()
FROM due
WHERE s.id = due.id
RETURNING s.id, s.org_id, s.ontology, s.action_type, s.parameters_json, s.target_versions_json,
          s.actor_id, s.actor_kind, s.actor_groups, s.actor_roles, s.actor_clearance, s.actor_markings,
          s.approval_id, s.scheduled_at, s.status, s.cancel_reason, s.cancelled_by, s.cancelled_at,
          s.action_run_id, s.error_code, s.error_message, s.created_at, s.updated_at`,
			tenant.OrgFrom(ctx), ontology, now.UTC(), limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanScheduledAction)
		return err
	})
	return out, err
}

func (s *PGScheduledActionStore) Complete(ctx context.Context, ontology, id, status, actionRunID, errCode, errMsg string) error {
	if s == nil || s.DB == nil {
		return nil
	}
	return tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE edits.scheduled_action
SET status = $4, action_run_id = $5, error_code = $6, error_message = $7, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3`,
			tenant.OrgFrom(ctx), ontology, id, status, actionRunID, errCode, errMsg)
		return err
	})
}

func captureTargetVersions(objs map[objstore.ObjectRef]*objstore.Object, edits []objstore.Edit) map[string]int64 {
	vers := map[string]int64{}
	for ref, o := range objs {
		if o != nil {
			vers[ref.Type+":"+ref.PK] = o.Version
		}
	}
	for _, ed := range edits {
		if ed.ExpectedVersion > 0 {
			vers[ed.Ref.Type+":"+ed.Ref.PK] = ed.ExpectedVersion
		}
	}
	return vers
}

func (e *Engine) createScheduledAction(
	ctx context.Context,
	ont *spec.CompiledOntology,
	at *spec.ActionType,
	req ApplyRequest,
	val Validation,
	edits []objstore.Edit,
	objs map[objstore.ObjectRef]*objstore.Object,
	approvalID string,
	status string,
) (*ScheduledAction, *ApplyResult, error) {
	if e.ScheduledActions == nil {
		return nil, nil, apperr.New(http.StatusNotImplemented, "SCHEDULED_ACTION_STORE_UNAVAILABLE",
			"scheduled actions store is not configured")
	}
	when := req.ScheduledAt.UTC()
	rec := &ScheduledAction{
		OrgID:          tenant.OrgFrom(ctx),
		Ontology:       ont.APIName,
		ActionType:     at.APIName,
		Parameters:     req.Parameters,
		TargetVersions: captureTargetVersions(objs, edits),
		ActorID:        req.Actor.ID,
		ActorKind:      req.Actor.Kind,
		ActorGroups:    slices.Clone(req.Actor.Groups),
		ActorRoles:     slices.Clone(req.Actor.Roles),
		ActorClearance: req.Actor.Clearance,
		ActorMarkings:  slices.Clone(req.Actor.Markings),
		ApprovalID:     approvalID,
		ScheduledAt:    when,
		Status:         status,
	}
	if err := e.ScheduledActions.Create(ctx, rec); err != nil {
		return nil, nil, apperr.New(http.StatusInternalServerError, "SCHEDULED_ACTION_CREATE_FAILED",
			"cannot persist scheduled action").Wrap(err)
	}
	resStatus := StatusScheduled
	if status == ScheduledStatusPendingApproval {
		resStatus = StatusPendingApproval
	}
	return rec, &ApplyResult{
		Status:            resStatus,
		ApprovalID:        approvalID,
		ScheduledActionID: rec.ID,
		ScheduledAt:       &rec.ScheduledAt,
		OntologyVersion:   ont.Version,
		Validation:        val,
		Edits:             summarize(edits),
	}, nil
}

func isPlatformAdminActor(actor Actor) bool {
	for _, r := range actor.Roles {
		if strings.EqualFold(r, "platform_admin") || strings.EqualFold(r, "ontology_admin") {
			return true
		}
	}
	for _, g := range actor.Groups {
		if strings.EqualFold(g, "sys_admin") || strings.EqualFold(g, "admins") {
			return true
		}
	}
	return false
}

// ListScheduledActions returns scheduled actions visible to actor (initiators see their own; admins see all).
func (e *Engine) ListScheduledActions(ctx context.Context, ontology string, actor Actor, status string, limit int) ([]*ScheduledAction, error) {
	if e.ScheduledActions == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SCHEDULED_ACTION_STORE_UNAVAILABLE", "scheduled actions store is not configured")
	}
	return e.ScheduledActions.List(ctx, ontology, actor.ID, status, isPlatformAdminActor(actor), limit)
}

// CancelScheduledAction cancels a PENDING_APPROVAL or SCHEDULED action prior to execution.
func (e *Engine) CancelScheduledAction(ctx context.Context, ontology, id string, actor Actor, reason string) (*ScheduledAction, error) {
	if e.ScheduledActions == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SCHEDULED_ACTION_STORE_UNAVAILABLE", "scheduled actions store is not configured")
	}
	existing, err := e.ScheduledActions.Get(ctx, ontology, id)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, apperr.NotFound("scheduled action %q not found", id)
	}
	if existing.ActorID != actor.ID && !isPlatformAdminActor(actor) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
			"only the initiator (%s) or a platform administrator may cancel scheduled action %s", existing.ActorID, id)
	}
	if existing.Status != ScheduledStatusPendingApproval && existing.Status != ScheduledStatusScheduled {
		return nil, apperr.Conflict("SCHEDULED_ACTION_NOT_CANCELLABLE",
			"scheduled action %s is already %s and cannot be cancelled", id, existing.Status)
	}
	cancelled, err := e.ScheduledActions.Cancel(ctx, ontology, id, actor.ID, strings.TrimSpace(reason))
	if err != nil {
		return nil, err
	}
	if cancelled == nil {
		return nil, apperr.Conflict("SCHEDULED_ACTION_NOT_CANCELLABLE",
			"scheduled action %s is already executing or finalized", id)
	}
	// If linked to a pending approval request, close the approval request as REJECTED/cancelled.
	if cancelled.ApprovalID != "" && e.Approvals != nil {
		if ar, aerr := e.Approvals.Get(ctx, ontology, cancelled.ApprovalID); aerr == nil && ar != nil && ar.Status == StatusPendingApproval {
			ar.Status = ApprovalRejected
			ar.ErrorMessage = "cancelled by " + actor.ID
			ar.UpdatedAt = e.nowTime()
			_ = e.Approvals.Update(ctx, ar)
		}
	}
	if e.Notify != nil {
		_, _ = e.Notify.Emit(ctx, notify.Event{
			Ontology:       ontology,
			Category:       notify.CategoryActionNotify,
			Severity:       notify.SeverityInfo,
			Title:          fmt.Sprintf("Scheduled action cancelled: %s", cancelled.ActionType),
			Body:           fmt.Sprintf("Scheduled action %s was cancelled by %s (%s).", cancelled.ID, actor.ID, cancelled.CancelReason),
			ResourceKind:   "scheduled_action",
			ResourceID:     cancelled.ID,
			RequesterID:    actor.ID,
			RecipientUsers: []string{cancelled.ActorID},
		})
	}
	return cancelled, nil
}

// ScheduledActionWorker polls due SCHEDULED rows of edits.scheduled_action using FOR UPDATE SKIP LOCKED
// and re-executes them through Engine.Apply with live permission, stateMachine, criteria, and optimistic _version checks.
type ScheduledActionWorker struct {
	Engine    *Engine
	Ontology  string
	Interval  time.Duration
	BatchSize int
	Now       func() time.Time
}

func (w *ScheduledActionWorker) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

// Run polls and executes due scheduled actions until ctx is cancelled.
func (w *ScheduledActionWorker) Run(ctx context.Context) {
	interval := w.Interval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := w.ProcessDueOnce(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "scheduled-action worker cycle failed", "ontology", w.Ontology, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ProcessDueOnce claims due SCHEDULED actions and executes each with full live re-validation and optimistic locking.
func (w *ScheduledActionWorker) ProcessDueOnce(ctx context.Context) (int, error) {
	if w.Engine == nil || w.Engine.ScheduledActions == nil || w.Ontology == "" {
		return 0, nil
	}
	claimed, err := w.Engine.ScheduledActions.ClaimDue(ctx, w.Ontology, w.now(), w.BatchSize)
	if err != nil || len(claimed) == 0 {
		return 0, err
	}
	processed := 0
	for _, rec := range claimed {
		if ctx.Err() != nil {
			return processed, ctx.Err()
		}
		w.executeClaimed(ctx, rec)
		processed++
	}
	return processed, nil
}

func (w *ScheduledActionWorker) executeClaimed(ctx context.Context, rec *ScheduledAction) {
	actor := Actor{
		ID:        rec.ActorID,
		OrgID:     rec.OrgID,
		Kind:      rec.ActorKind,
		Groups:    rec.ActorGroups,
		Roles:     rec.ActorRoles,
		Clearance: rec.ActorClearance,
		Markings:  rec.ActorMarkings,
	}
	execCtx := tenant.WithOrg(ctx, rec.OrgID)
	execCtx = objstore.WithCallerMarkings(execCtx, actor.Markings)
	res, err := w.Engine.Apply(execCtx, ApplyRequest{
		ActionType:               rec.ActionType,
		Parameters:               rec.Parameters,
		IdempotencyKey:           "scheduled:" + rec.ID,
		Actor:                    actor,
		Mode:                     ModeApply,
		BypassApproval:           true,
		ExpectedBaselineVersions: rec.TargetVersions,
	})
	if err == nil && res != nil {
		_ = w.Engine.ScheduledActions.Complete(execCtx, rec.Ontology, rec.ID, ScheduledStatusCommitted, res.ActionRID, "", "")
		return
	}
	finalStatus := ScheduledStatusFailed
	errCode := "SCHEDULED_ACTION_FAILED"
	errMsg := "action returned empty result"
	if err != nil {
		errMsg = err.Error()
		var ae *apperr.Error
		if errors.As(err, &ae) {
			errCode = ae.Code
			errMsg = ae.Message
			switch ae.Code {
			case "APPROVAL_VERSION_CONFLICT", "STALE_OBJECT", "INVALID_STATE_TRANSITION", "CONFLICT":
				finalStatus = ScheduledStatusFailedConflict
			}
		}
	}
	_ = w.Engine.ScheduledActions.Complete(execCtx, rec.Ontology, rec.ID, finalStatus, "", errCode, errMsg)
	if w.Engine.Notify != nil {
		severity := notify.SeverityWarning
		title := fmt.Sprintf("Scheduled action failed: %s", rec.ActionType)
		if finalStatus == ScheduledStatusFailedConflict {
			title = fmt.Sprintf("Scheduled action conflict: %s", rec.ActionType)
		}
		_, _ = w.Engine.Notify.Emit(execCtx, notify.Event{
			Ontology:       rec.Ontology,
			Category:       notify.CategoryActionNotify,
			Severity:       severity,
			Title:          title,
			Body:           fmt.Sprintf("Scheduled action %s ended with %s (%s): %s", rec.ID, finalStatus, errCode, errMsg),
			ResourceKind:   "scheduled_action",
			ResourceID:     rec.ID,
			RequesterID:    "scheduled-action-worker",
			RecipientUsers: []string{rec.ActorID},
		})
	}
}

func (h *Handler) listScheduledActions(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := h.Engine.ListScheduledActions(r.Context(), h.requestOntology(r), actor, r.URL.Query().Get("status"), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"scheduledActions": items})
}

func (h *Handler) cancelScheduledAction(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	var body struct {
		Reason string `json:"reason,omitempty"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		_ = decode(w, r, &body)
	}
	rec, err := h.Engine.CancelScheduledAction(r.Context(), h.requestOntology(r), chi.URLParam(r, "id"), actor, body.Reason)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}
