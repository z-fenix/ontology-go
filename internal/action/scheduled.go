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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/exactjson"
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
	Parameters     KeptParameters   `json:"parameters"`
	TargetVersions map[string]int64 `json:"targetVersions,omitempty"`
	ActorID        string           `json:"actorId"`
	ActorKind      ActorKind        `json:"actorKind"`
	// ActorOnBehalfOf is the user an agent submitted the action for.
	ActorOnBehalfOf string     `json:"actorOnBehalfOf,omitempty"`
	ActorGroups     []string   `json:"actorGroups,omitempty"`
	ActorRoles      []string   `json:"actorRoles,omitempty"`
	ActorClearance  string     `json:"actorClearance,omitempty"`
	ActorMarkings   []string   `json:"actorMarkings,omitempty"`
	ApprovalID      string     `json:"approvalId,omitempty"`
	ScheduledAt     time.Time  `json:"scheduledAt"`
	Status          string     `json:"status"`
	CancelReason    string     `json:"cancelReason,omitempty"`
	CancelledBy     string     `json:"cancelledBy,omitempty"`
	CancelledAt     *time.Time `json:"cancelledAt,omitempty"`
	ActionRunID     string     `json:"actionRunId,omitempty"`
	ErrorCode       string     `json:"errorCode,omitempty"`
	ErrorMessage    string     `json:"errorMessage,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	// RequestKey is the idempotency key of the call that scheduled the action, RequestHash what it asked for. Both
	// are empty for an action that needs approval: its approval request has them.
	RequestKey  string `json:"-"`
	RequestHash string `json:"-"`
}

// ScheduledActionStore persists deferred/cancellable actions under PostgreSQL 19 strict RLS.
type ScheduledActionStore interface {
	// Create stores rec. It returns ErrIdempotencyRace if the actor already scheduled an action with its RequestKey.
	Create(ctx context.Context, rec *ScheduledAction) error
	// FindByKey returns the action an actor scheduled with an idempotency key, or nil.
	FindByKey(ctx context.Context, ontology, actionType, actorID, key string) (*ScheduledAction, error)
	Get(ctx context.Context, ontology, id string) (*ScheduledAction, error)
	FindByApprovalID(ctx context.Context, ontology, approvalID string) (*ScheduledAction, error)
	List(ctx context.Context, ontology, actorID, status string, includeAll bool, limit int) ([]*ScheduledAction, error)
	ActivateAfterApproval(ctx context.Context, ontology, approvalID string) (*ScheduledAction, error)
	CancelByApproval(ctx context.Context, ontology, approvalID, cancelledBy, reason string) error
	Cancel(ctx context.Context, ontology, id, cancelledBy, reason string) (*ScheduledAction, error)
	// ClaimDue takes on up to limit actions: those that are due, and those claimed longer than scheduledClaimLease ago.
	ClaimDue(ctx context.Context, ontology string, now time.Time, limit int) ([]*ScheduledAction, error)
	// Complete records the result of an action that ClaimDue returned. It returns false if another worker has taken
	// the action over since, whose result counts.
	Complete(ctx context.Context, rec *ScheduledAction, status, actionRunID, errCode, errMsg string) (bool, error)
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
		&rec.ActorID, &kindStr, &rec.ActorOnBehalfOf, &rec.ActorGroups, &rec.ActorRoles, &rec.ActorClearance, &rec.ActorMarkings,
		&rec.ApprovalID, &rec.ScheduledAt, &rec.Status,
		&rec.CancelReason, &rec.CancelledBy, &rec.CancelledAt,
		&rec.ActionRunID, &rec.ErrorCode, &rec.ErrorMessage,
		&rec.CreatedAt, &rec.UpdatedAt, &rec.RequestKey, &rec.RequestHash,
	); err != nil {
		return nil, err
	}
	rec.ActorKind = ActorKind(strings.ToUpper(strings.TrimSpace(kindStr)))
	if rec.ActorKind == "" {
		rec.ActorKind = ActorUser
	}
	rec.Parameters = KeptParameters{}
	if len(rawParams) > 0 {
		_ = exactjson.Unmarshal(rawParams, &rec.Parameters)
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
actor_id, actor_kind, actor_on_behalf_of, actor_groups, actor_roles, actor_clearance, actor_markings,
approval_id, scheduled_at, status, cancel_reason, cancelled_by, cancelled_at,
action_run_id, error_code, error_message, created_at, updated_at, request_key, request_hash`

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
	rawParams, err := rec.Parameters.storageJSON()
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
		err := tx.QueryRow(ctx, `
INSERT INTO edits.scheduled_action (
  id, org_id, ontology, action_type, parameters_json, target_versions_json,
  actor_id, actor_kind, actor_groups, actor_roles, actor_clearance, actor_markings,
  approval_id, scheduled_at, status, actor_on_behalf_of, request_key, request_hash
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
RETURNING created_at, updated_at`,
			rec.ID, rec.OrgID, rec.Ontology, rec.ActionType, rawParams, rawVers,
			rec.ActorID, kind, groups, roles, rec.ActorClearance, marks,
			rec.ApprovalID, rec.ScheduledAt.UTC(), rec.Status, rec.ActorOnBehalfOf, rec.RequestKey, rec.RequestHash,
		).Scan(&rec.CreatedAt, &rec.UpdatedAt)
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.ConstraintName == "ux_edits_scheduled_action_key" {
			return ErrIdempotencyRace
		}
		return err
	})
}

func (s *PGScheduledActionStore) FindByKey(ctx context.Context, ontology, actionType, actorID, key string) (*ScheduledAction, error) {
	if s == nil || s.DB == nil || key == "" {
		return nil, nil
	}
	var out []*ScheduledAction
	err := tenant.WithReadTx(ctx, s.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+scheduledSelectCols+`
FROM edits.scheduled_action
WHERE org_id = $1 AND ontology = $2 AND action_type = $3 AND actor_id = $4 AND request_key = $5 AND request_key <> ''`,
			tenant.OrgFrom(ctx), ontology, actionType, actorID, key)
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
  WHERE org_id = $1 AND ontology = $2 AND scheduled_at <= $3
    AND (status = 'SCHEDULED' OR (status = 'EXECUTING' AND updated_at <= $5))
  ORDER BY scheduled_at ASC
  LIMIT $4
  FOR UPDATE SKIP LOCKED
)
UPDATE edits.scheduled_action s
SET status = 'EXECUTING', updated_at = $3
FROM due
WHERE s.id = due.id
RETURNING s.id, s.org_id, s.ontology, s.action_type, s.parameters_json, s.target_versions_json,
          s.actor_id, s.actor_kind, s.actor_on_behalf_of, s.actor_groups, s.actor_roles, s.actor_clearance, s.actor_markings,
          s.approval_id, s.scheduled_at, s.status, s.cancel_reason, s.cancelled_by, s.cancelled_at,
          s.action_run_id, s.error_code, s.error_message, s.created_at, s.updated_at, s.request_key, s.request_hash`,
			tenant.OrgFrom(ctx), ontology, now.UTC(), limit, now.UTC().Add(-scheduledClaimLease))
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanScheduledAction)
		return err
	})
	return out, err
}

func (s *PGScheduledActionStore) Complete(ctx context.Context, rec *ScheduledAction, status, actionRunID, errCode, errMsg string) (recorded bool, err error) {
	if s == nil || s.DB == nil {
		return false, nil
	}
	err = tenant.WithTx(ctx, s.DB, func(tx pgx.Tx) error {
		// updated_at tells the claim of this worker from a later one.
		tag, err := tx.Exec(ctx, `
UPDATE edits.scheduled_action
SET status = $4, action_run_id = $5, error_code = $6, error_message = $7, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3 AND status = 'EXECUTING' AND updated_at = $8`,
			tenant.OrgFrom(ctx), rec.Ontology, rec.ID, status, actionRunID, errCode, errMsg, rec.UpdatedAt)
		recorded = tag.RowsAffected() == 1
		return err
	})
	return recorded && err == nil, err
}

func captureTargetVersions(ont *spec.CompiledOntology, objs map[objstore.ObjectRef]*objstore.Object, edits []objstore.Edit) map[string]int64 {
	vers := map[string]int64{}
	for ref, o := range objs {
		if o != nil {
			vers[ref.Type+":"+ref.PK] = o.Version
		}
	}
	for _, ed := range edits {
		if ed.ExpectedVersion > 0 {
			ref := objstore.EditedObject(ont, ed)
			vers[ref.Type+":"+ref.PK] = ed.ExpectedVersion
		}
	}
	return vers
}

// scheduledBefore returns the answer to a request whose idempotency key already scheduled an action, or nil.
func (e *Engine) scheduledBefore(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, req ApplyRequest, hash string) (*ApplyResult, error) {
	if e.ScheduledActions == nil {
		return nil, nil
	}
	rec, err := e.ScheduledActions.FindByKey(ctx, ont.APIName, at.APIName, req.Actor.ID, req.IdempotencyKey)
	if err != nil || rec == nil {
		return nil, err
	}
	if rec.RequestHash != hash {
		return nil, idempotencyKeyReused()
	}
	res := &ApplyResult{Status: StatusScheduled, ScheduledActionID: rec.ID, ScheduledAt: &rec.ScheduledAt, OntologyVersion: ont.Version,
		Validation: Validation{Result: StatusValid, Criteria: []CriterionResult{}}, Edits: summarize(nil)}
	switch rec.Status {
	case ScheduledStatusCommitted:
		res.Status, res.ActionRID = StatusCommitted, rec.ActionRunID
	case ScheduledStatusCancelled, ScheduledStatusFailed, ScheduledStatusFailedConflict:
		return nil, apperr.New(http.StatusConflict, "ACTION_RUN_FAILED",
			"the action scheduled with this idempotency key ended as %s; use a new key to schedule it again", rec.Status).
			WithDetails(map[string]any{"scheduledActionId": rec.ID})
	}
	return res, nil
}

func (e *Engine) createScheduledAction(
	ctx context.Context,
	ont *spec.CompiledOntology,
	at *spec.ActionType,
	req ApplyRequest,
	hash string,
	val Validation,
	edits []objstore.Edit,
	objs map[objstore.ObjectRef]*objstore.Object,
	sealedMasks map[string]string,
	approvalID string,
	status string,
) (*ApplyResult, error) {
	if e.ScheduledActions == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SCHEDULED_ACTION_STORE_UNAVAILABLE",
			"scheduled actions store is not configured")
	}
	params, err := e.keepParams(ctx, ont, at, req.Parameters, sealedMasks)
	if err != nil {
		return nil, err
	}
	when := req.ScheduledAt.UTC()
	rec := &ScheduledAction{
		OrgID:           tenant.OrgFrom(ctx),
		Ontology:        ont.APIName,
		ActionType:      at.APIName,
		Parameters:      params,
		TargetVersions:  captureTargetVersions(ont, objs, edits),
		ActorID:         req.Actor.ID,
		ActorKind:       req.Actor.Kind,
		ActorOnBehalfOf: req.Actor.OnBehalfOf,
		ActorGroups:     slices.Clone(req.Actor.Groups),
		ActorRoles:      slices.Clone(req.Actor.Roles),
		ActorClearance:  req.Actor.Clearance,
		ActorMarkings:   slices.Clone(req.Actor.Markings),
		ApprovalID:      approvalID,
		ScheduledAt:     when,
		Status:          status,
	}
	if approvalID == "" && req.IdempotencyKey != "" {
		rec.RequestKey, rec.RequestHash = req.IdempotencyKey, hash
	}
	if err := e.ScheduledActions.Create(ctx, rec); errors.Is(err, ErrIdempotencyRace) {
		return nil, err
	} else if err != nil {
		return nil, apperr.New(http.StatusInternalServerError, "SCHEDULED_ACTION_CREATE_FAILED",
			"cannot persist scheduled action").Wrap(err)
	}
	resStatus := StatusScheduled
	if status == ScheduledStatusPendingApproval {
		resStatus = StatusPendingApproval
	}
	return &ApplyResult{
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
	// Close the approval request first: if that fails, nothing has changed and the caller can cancel again.
	if existing.ApprovalID != "" && e.Approvals != nil {
		ar, err := e.Approvals.Get(ctx, ontology, existing.ApprovalID)
		if err != nil {
			return nil, err
		}
		if ar != nil && ar.Status == StatusPendingApproval {
			ar.Status = ApprovalRejected
			ar.ErrorMessage = "cancelled by " + actor.ID
			ar.UpdatedAt = e.nowTime()
			if err := e.Approvals.Update(ctx, ar); err != nil {
				return nil, err
			}
		}
	}
	cancelled, err := e.ScheduledActions.Cancel(ctx, ontology, id, actor.ID, strings.TrimSpace(reason))
	if err != nil {
		return nil, err
	}
	if cancelled == nil {
		return nil, apperr.Conflict("SCHEDULED_ACTION_NOT_CANCELLABLE",
			"scheduled action %s is already executing or finalized", id)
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

// SchedulingRefusal returns why actions cannot be scheduled in a deployment, or nil if they can. automate-service
// carries them out when they are due, and iam-service tells it which rights their initiators have by then.
func SchedulingRefusal(automateEnabled bool, tokens *auth.RequesterTokens) error {
	if !automateEnabled {
		return apperr.New(http.StatusNotImplemented, "SCHEDULED_ACTIONS_DISABLED",
			"actions cannot be scheduled here: automate-service, which carries them out, is not enabled (ONTO_AUTOMATE_ENABLED)")
	}
	if !tokens.Available() {
		return apperr.New(http.StatusNotImplemented, "SCHEDULED_ACTIONS_NEED_IAM",
			"actions cannot be scheduled here: without the built-in IAM nothing tells which rights you have when they are due")
	}
	return nil
}

// checkSchedule returns why the action of req cannot be scheduled for the time it asks for, or nil if it can or asks
// for none.
func (e *Engine) checkSchedule(req ApplyRequest) error {
	switch {
	case req.ScheduledAt == nil:
		return nil
	case req.ScenarioID != "":
		return apperr.BadRequest("SCENARIO_SCHEDULING_UNSUPPORTED",
			"an action cannot be scheduled inside a scenario; omit scheduledAt to simulate it, or leave out %s to schedule it", ScenarioHeader)
	case e.SchedulingRefused != nil:
		return e.SchedulingRefused
	case !req.ScheduledAt.After(e.nowTime()):
		return apperr.BadRequest("INVALID_SCHEDULED_AT", "scheduledAt must be a future RFC3339 timestamp")
	}
	return nil
}

const (
	// scheduledClaimLease is how long a worker has for an action before another one takes it over.
	scheduledClaimLease = 5 * time.Minute
	// scheduledGiveUpAfter is how late an action may run whose execution keeps being impossible.
	scheduledGiveUpAfter = 24 * time.Hour
)

// ScheduledActionWorker carries out the scheduled actions that are due, through Engine.Apply and so with every check
// an action that takes effect at once undergoes. Several may run at the same time; what one of them leaves
// unfinished, another takes over, and the idempotency key keeps it from being carried out twice.
type ScheduledActionWorker struct {
	Engine *Engine
	// Requester returns the initiator of an action with the rights they have now. It returns
	// auth.ErrRequesterRefused if they may not act any more; after any other error the action is tried again.
	Requester func(ctx context.Context, rec *ScheduledAction) (Actor, error)
	Ontology  string
	Interval  time.Duration
	BatchSize int
	Now       func() time.Time
}

// PresentRequester asks iam-service about the initiators of scheduled actions. In development mode, where nothing
// knows the accounts, they keep the rights they had when they submitted the action.
func PresentRequester(tokens *auth.RequesterTokens) func(context.Context, *ScheduledAction) (Actor, error) {
	return func(ctx context.Context, rec *ScheduledAction) (Actor, error) {
		if tokens.Unverified {
			return rec.recordedActor(), nil
		}
		p, header, err := tokens.Requester(ctx, auth.ScheduledExecution, rec.ID)
		if err != nil {
			return Actor{}, err
		}
		actor := actorOf(p, header)
		if actor.ID != rec.ActorID || actor.OnBehalfOf != rec.ActorOnBehalfOf || actor.OrgID != rec.OrgID {
			return Actor{}, fmt.Errorf("%w: the account of %q has changed", auth.ErrRequesterRefused, rec.ActorID)
		}
		return actor, nil
	}
}

// recordedActor returns the initiator as they were when they submitted the action.
func (rec *ScheduledAction) recordedActor() Actor {
	return Actor{
		ID:         rec.ActorID,
		OrgID:      rec.OrgID,
		Kind:       rec.ActorKind,
		OnBehalfOf: rec.ActorOnBehalfOf,
		Groups:     rec.ActorGroups,
		Roles:      rec.ActorRoles,
		Clearance:  rec.ActorClearance,
		Markings:   rec.ActorMarkings,
	}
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

// ProcessDueOnce takes on the actions that are due, and those another worker left unfinished, and carries them out.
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
		w.executeClaimed(tenant.WithOrg(ctx, rec.OrgID), rec)
		processed++
	}
	return processed, nil
}

// executeClaimed carries out rec and records the result. While the result is open, rec stays claimed, so that it is
// taken on again after scheduledClaimLease.
func (w *ScheduledActionWorker) executeClaimed(ctx context.Context, rec *ScheduledAction) {
	res, err := w.execute(ctx, rec)
	if err == nil && res.Status == StatusCommitted {
		w.complete(ctx, rec, ScheduledStatusCommitted, res.ActionRID, "", "")
		return
	}
	if err == nil { // its write-back is still in flight
		slog.InfoContext(ctx, "scheduled action not finished yet", "scheduledActionId", rec.ID, "actionRid", res.ActionRID, "status", res.Status)
		return
	}
	if ctx.Err() != nil || (undecided(err) && w.now().Before(rec.ScheduledAt.Add(scheduledGiveUpAfter))) {
		slog.WarnContext(ctx, "scheduled action will be tried again", "scheduledActionId", rec.ID, "err", err)
		return
	}
	ae := apperr.As(err)
	status, title := ScheduledStatusFailed, "Scheduled action failed: "+rec.ActionType
	switch ae.Code {
	case "APPROVAL_VERSION_CONFLICT", "STALE_OBJECT", "INVALID_STATE_TRANSITION", "CONFLICT":
		status, title = ScheduledStatusFailedConflict, "Scheduled action conflict: "+rec.ActionType
	}
	if !w.complete(ctx, rec, status, "", ae.Code, ae.Message) || w.Engine.Notify == nil {
		return
	}
	if _, err := w.Engine.Notify.Emit(ctx, notify.Event{
		Ontology:       rec.Ontology,
		Category:       notify.CategoryActionNotify,
		Severity:       notify.SeverityWarning,
		Title:          title,
		Body:           fmt.Sprintf("Scheduled action %s ended with %s (%s): %s", rec.ID, status, ae.Code, ae.Message),
		ResourceKind:   "scheduled_action",
		ResourceID:     rec.ID,
		RequesterID:    "scheduled-action-worker",
		RecipientUsers: []string{person(rec.recordedActor())},
		DedupeKey:      "scheduled-action:" + rec.ID + ":" + status,
	}); err != nil {
		slog.WarnContext(ctx, "initiator of a failed scheduled action not notified", "scheduledActionId", rec.ID, "err", err)
	}
}

// complete records the result of rec, and reports whether it did: not if another worker has taken rec over.
func (w *ScheduledActionWorker) complete(ctx context.Context, rec *ScheduledAction, status, actionRID, code, message string) bool {
	recorded, err := w.Engine.ScheduledActions.Complete(ctx, rec, status, actionRID, code, message)
	if err != nil {
		slog.WarnContext(ctx, "result of a scheduled action not recorded; it will be looked up again", "scheduledActionId", rec.ID, "status", status, "err", err)
	}
	return recorded && err == nil
}

// execute runs the action of rec with the present rights of its initiator, or returns what became of it if an earlier
// attempt already ran it.
func (w *ScheduledActionWorker) execute(ctx context.Context, rec *ScheduledAction) (*ApplyResult, error) {
	key := "scheduled:" + rec.ID
	prior, err := w.Engine.Committer.FindByIdempotency(ctx, rec.ActorID, rec.ActionType, key)
	if err != nil {
		return nil, err
	}
	actor := rec.recordedActor()
	if prior == nil {
		if w.Requester == nil {
			return nil, errors.New("the worker cannot check the rights of initiators")
		}
		if actor, err = w.Requester(ctx, rec); errors.Is(err, auth.ErrRequesterRefused) {
			return nil, apperr.New(http.StatusForbidden, "REQUESTER_NOT_PERMITTED", "%v", err)
		} else if err != nil {
			return nil, err
		}
	}
	params, err := w.Engine.openParams(ctx, rec.Parameters)
	if err != nil {
		return nil, err
	}
	return w.Engine.Apply(objstore.WithCallerMarkings(ctx, actor.Markings), ApplyRequest{
		ActionType:               rec.ActionType,
		Parameters:               params,
		IdempotencyKey:           key,
		Actor:                    actor,
		Mode:                     ModeApply,
		BypassApproval:           true,
		ExpectedBaselineVersions: rec.TargetVersions,
	})
}

// undecided reports whether err leaves open what becomes of an action: the platform did not answer, or it is unknown
// whether the action was carried out. Any other error is an answer that another attempt would only repeat.
func undecided(err error) bool {
	var ae *apperr.Error
	if !errors.As(err, &ae) {
		return true
	}
	switch ae.Code {
	case "AUTHZ_UNAVAILABLE", "ONTOLOGY_UNAVAILABLE", "CIPHER_KEY_UNAVAILABLE", "CIPHER_LICENSE_UNAVAILABLE", "IAM_UNAVAILABLE", "READ_AUDIT_UNAVAILABLE":
		return true
	}
	return false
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
