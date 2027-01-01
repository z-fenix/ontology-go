package automate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// RunHistoryEntry mirrors one row of automate.run_history.
type RunHistoryEntry struct {
	ID             string    `json:"id"`
	Ontology       string    `json:"ontology"`
	AutomationName string    `json:"automationName"`
	TriggerKind    string    `json:"triggerKind"` // EVENT | SCHEDULE | OBJECT_SET | TIMESERIES
	Status         string    `json:"status"`      // SUCCEEDED | PENDING_APPROVAL | FAILED | SKIPPED | DRY_RUN
	ObjectType     string    `json:"objectType,omitempty"`
	PK             string    `json:"pk,omitempty"`
	ActionType     string    `json:"actionType,omitempty"`
	ActionRID      string    `json:"actionRid,omitempty"`
	Summary        string    `json:"summary,omitempty"`
	ErrorMessage   string    `json:"errorMessage,omitempty"`
	CausalDepth    int       `json:"causalDepth"`
	DurationMs     int       `json:"durationMs"`
	ExecutedAt     time.Time `json:"executedAt"`
}

// DeadLetterEntry mirrors one row of automate.dead_letter.
type DeadLetterEntry struct {
	ID              string         `json:"id"`
	Ontology        string         `json:"ontology"`
	AutomationName  string         `json:"automationName"`
	TriggerKind     string         `json:"triggerKind"`
	ObjectType      string         `json:"objectType,omitempty"`
	PK              string         `json:"pk,omitempty"`
	ActionType      string         `json:"actionType"`
	RenderedParams  map[string]any `json:"renderedParams"`
	ErrorMessage    string         `json:"errorMessage"`
	Attempts        int            `json:"attempts"`
	MaxAttempts     int            `json:"maxAttempts"`
	Status          string         `json:"status"` // PENDING | RETRYING | REPLAYED | DISCARDED
	NextRetryAt     *time.Time     `json:"nextRetryAt,omitempty"`
	LastErrorCode   string         `json:"lastErrorCode,omitempty"`
	Retryable       bool           `json:"retryable"`
	FailedStepIndex int            `json:"failedStepIndex"`
	StepOutputs     map[string]any `json:"stepOutputs,omitempty"`
	OccasionVars    map[string]any `json:"occasionVars,omitempty"`
	RunKey          string         `json:"-"` // names the run that failed, see occasion.key
	CreatedAt       time.Time      `json:"createdAt"`
	ReplayedAt      *time.Time     `json:"replayedAt,omitempty"`
}

// TriggerKindOf classifies an AutomationType's trigger block.
func TriggerKindOf(at *spec.AutomationType) string {
	switch {
	case at.Trigger.Event != nil:
		return "EVENT"
	case at.Trigger.Schedule != nil:
		return "SCHEDULE"
	case at.Trigger.ObjectSet != nil:
		return "OBJECT_SET"
	case at.Trigger.TimeSeries != nil:
		return "TIMESERIES"
	case at.Trigger.Geofence != nil:
		return "GEOFENCE"
	case at.Trigger.PlatformEvent != nil:
		return "PLATFORM_EVENT"
	default:
		return "EVENT"
	}
}

// EvaluateObjectSetTransition checks whether an outbox edit causes an object to enter (ADDED)
// or leave (REMOVED) a CEL-defined ObjectSet.
func EvaluateObjectSetTransition(cc *conditionCache, at *spec.AutomationType, ev Event) (bool, error) {
	return EvaluateObjectSetTransitionInOntology(nil, cc, at, ev)
}

// EvaluateObjectSetTransitionInOntology checks whether an outbox edit causes an object (concrete
// ObjectType or any type implementing trigger.objectSet.interfaceType) to enter or leave a CEL-defined ObjectSet.
func EvaluateObjectSetTransitionInOntology(ont *spec.CompiledOntology, cc *conditionCache, at *spec.AutomationType, ev Event) (bool, error) {
	tr := at.Trigger.ObjectSet
	if tr == nil || !triggerMatchesObjectType(ont, tr.ObjectType, tr.InterfaceType, ev.ObjectType) {
		return false, nil
	}
	mode := strings.ToUpper(tr.Mode)
	if mode != "ADDED" && mode != "REMOVED" {
		return false, nil
	}
	curMatch := false
	if ev.Op != "DELETE" {
		ok, err := cc.eval(at.APIName, tr.Condition, ev.Object)
		if err != nil {
			return false, err
		}
		curMatch = ok
	}
	prevMatch := false
	if ev.Op != "CREATE" && len(ev.Previous) > 0 {
		ok, err := cc.eval(at.APIName, tr.Condition, ev.Previous)
		if err != nil {
			return false, err
		}
		prevMatch = ok
	}
	if mode == "ADDED" {
		return !prevMatch && curMatch, nil
	}
	return prevMatch && !curMatch, nil
}

// CompareThreshold evaluates val <op> threshold for gt/gte/lt/lte/eq.
func CompareThreshold(val float64, op string, threshold float64) bool {
	switch strings.ToLower(strings.TrimSpace(op)) {
	case "gt":
		return val > threshold
	case "gte":
		return val >= threshold
	case "lt":
		return val < threshold
	case "lte":
		return val <= threshold
	case "eq":
		return math.Abs(val-threshold) < 1e-9
	default:
		return false
	}
}

// RecordRunHistory inserts one entry into automate.run_history under tenant RLS.
func RecordRunHistory(ctx context.Context, pool *pgxpool.Pool, entry RunHistoryEntry) error {
	if pool == nil {
		return nil
	}
	return tenant.WithTx(ctx, pool, func(tx pgx.Tx) error { return insertRunHistory(ctx, tx, entry) })
}

func insertRunHistory(ctx context.Context, tx pgx.Tx, entry RunHistoryEntry) error {
	if entry.ID == "" {
		entry.ID = newAutoID("arun")
	}
	_, err := tx.Exec(ctx, `
INSERT INTO automate.run_history
  (id, org_id, ontology, automation_name, trigger_kind, status, object_type, pk, action_type, action_rid, summary, error_message, causal_depth, duration_ms)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		entry.ID, tenant.OrgFrom(ctx), entry.Ontology, entry.AutomationName, entry.TriggerKind, entry.Status,
		entry.ObjectType, entry.PK, entry.ActionType, entry.ActionRID, entry.Summary, entry.ErrorMessage,
		entry.CausalDepth, entry.DurationMs,
	)
	if err == nil && entry.Status != "" {
		metrics.CountAutomateRun(entry.Status)
	}
	return err
}

// ListRunHistory lists recent automation executions for the active tenant and ontology.
func ListRunHistory(ctx context.Context, pool *pgxpool.Pool, ontology, automationName string, limit int) ([]RunHistoryEntry, error) {
	if pool == nil {
		return []RunHistoryEntry{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	var (
		query string
		args  []any
	)
	if strings.TrimSpace(automationName) != "" {
		query = `
SELECT id, ontology, automation_name, trigger_kind, status, object_type, pk, action_type,
       action_rid, summary, error_message, causal_depth, duration_ms, executed_at
FROM automate.run_history
WHERE org_id = $1 AND ontology = $2 AND automation_name = $3
ORDER BY executed_at DESC LIMIT $4`
		args = []any{orgID, ontology, automationName, limit}
	} else {
		query = `
SELECT id, ontology, automation_name, trigger_kind, status, object_type, pk, action_type,
       action_rid, summary, error_message, causal_depth, duration_ms, executed_at
FROM automate.run_history
WHERE org_id = $1 AND ontology = $2
ORDER BY executed_at DESC LIMIT $3`
		args = []any{orgID, ontology, limit}
	}
	return tenantRows(ctx, pool, query, args, func(row pgx.CollectableRow) (e RunHistoryEntry, err error) {
		err = row.Scan(&e.ID, &e.Ontology, &e.AutomationName, &e.TriggerKind, &e.Status,
			&e.ObjectType, &e.PK, &e.ActionType, &e.ActionRID, &e.Summary, &e.ErrorMessage,
			&e.CausalDepth, &e.DurationMs, &e.ExecutedAt)
		return e, err
	})
}

// tenantRows runs query for the tenant of ctx and returns its rows, never nil.
func tenantRows[T any](ctx context.Context, pool *pgxpool.Pool, query string, args []any, scan pgx.RowToFunc[T]) ([]T, error) {
	out := []T{}
	err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		out, err = pgx.AppendRows(out, rows, scan)
		return err
	})
	return out, err
}

func scanDeadLetter(row pgx.CollectableRow) (d DeadLetterEntry, err error) {
	var raw, rawSteps, rawVars []byte
	if err := row.Scan(&d.ID, &d.Ontology, &d.AutomationName, &d.TriggerKind,
		&d.ObjectType, &d.PK, &d.ActionType, &raw, &d.ErrorMessage,
		&d.Attempts, &d.MaxAttempts, &d.Status, &d.NextRetryAt, &d.LastErrorCode, &d.Retryable,
		&d.FailedStepIndex, &rawSteps, &rawVars, &d.RunKey,
		&d.CreatedAt, &d.ReplayedAt); err != nil {
		return d, err
	}
	if d.MaxAttempts <= 0 {
		d.MaxAttempts = 1
	}
	if len(raw) > 0 {
		_ = exactjson.Unmarshal(raw, &d.RenderedParams)
	}
	if len(rawSteps) > 0 {
		_ = json.Unmarshal(rawSteps, &d.StepOutputs)
	}
	if len(rawVars) > 0 {
		_ = json.Unmarshal(rawVars, &d.OccasionVars)
	}
	return d, nil
}

// RecordDeadLetter inserts a failed automation action invocation into automate.dead_letter.
func RecordDeadLetter(ctx context.Context, pool *pgxpool.Pool, entry DeadLetterEntry) (*DeadLetterEntry, error) {
	if pool == nil {
		return &entry, nil
	}
	err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error { return insertDeadLetter(ctx, tx, &entry) })
	if err != nil {
		return nil, err
	}
	return &entry, nil
}

func insertDeadLetter(ctx context.Context, tx pgx.Tx, entry *DeadLetterEntry) error {
	if entry.ID == "" {
		entry.ID = newAutoID("adlq")
	}
	if entry.Status == "" {
		entry.Status = "PENDING"
	}
	if entry.Attempts <= 0 {
		entry.Attempts = 1
	}
	if entry.MaxAttempts <= 0 {
		entry.MaxAttempts = 1
	}
	rawParams, err := json.Marshal(entry.RenderedParams)
	if err != nil {
		return err
	}
	stepOutputs := entry.StepOutputs
	if stepOutputs == nil {
		stepOutputs = map[string]any{}
	}
	rawSteps, err := json.Marshal(stepOutputs)
	if err != nil {
		return err
	}
	occVars := entry.OccasionVars
	if occVars == nil {
		occVars = map[string]any{}
	}
	rawVars, err := json.Marshal(occVars)
	if err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `
INSERT INTO automate.dead_letter
  (id, org_id, ontology, automation_name, trigger_kind, object_type, pk, action_type, rendered_params,
   error_message, attempts, max_attempts, status, next_retry_at, last_error_code, retryable,
   failed_step_index, step_outputs_json, occasion_vars_json, run_key)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
RETURNING created_at`,
		entry.ID, tenant.OrgFrom(ctx), entry.Ontology, entry.AutomationName, entry.TriggerKind,
		entry.ObjectType, entry.PK, entry.ActionType, rawParams, entry.ErrorMessage,
		entry.Attempts, entry.MaxAttempts, entry.Status, entry.NextRetryAt, entry.LastErrorCode, entry.Retryable,
		entry.FailedStepIndex, rawSteps, rawVars, entry.RunKey,
	).Scan(&entry.CreatedAt); err != nil {
		return err
	}
	metrics.CountAutomateDLQ()
	return nil
}

// ListDeadLetters returns dead-letter entries for the active tenant and ontology.
func ListDeadLetters(ctx context.Context, pool *pgxpool.Pool, ontology, status string, limit int) ([]DeadLetterEntry, error) {
	if pool == nil {
		return []DeadLetterEntry{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	var (
		query string
		args  []any
	)
	if strings.TrimSpace(status) != "" {
		query = `
SELECT id, ontology, automation_name, trigger_kind, object_type, pk, action_type,
       rendered_params, error_message, attempts, max_attempts, status,
       next_retry_at, last_error_code, retryable,
       failed_step_index, step_outputs_json, occasion_vars_json, run_key,
       created_at, replayed_at
FROM automate.dead_letter
WHERE org_id = $1 AND ontology = $2 AND status = $3
ORDER BY created_at DESC LIMIT $4`
		args = []any{orgID, ontology, strings.ToUpper(status), limit}
	} else {
		query = `
SELECT id, ontology, automation_name, trigger_kind, object_type, pk, action_type,
       rendered_params, error_message, attempts, max_attempts, status,
       next_retry_at, last_error_code, retryable,
       failed_step_index, step_outputs_json, occasion_vars_json, run_key,
       created_at, replayed_at
FROM automate.dead_letter
WHERE org_id = $1 AND ontology = $2
ORDER BY created_at DESC LIMIT $3`
		args = []any{orgID, ontology, limit}
	}
	return tenantRows(ctx, pool, query, args, scanDeadLetter)
}

// GetDeadLetter loads one dead-letter entry by ID under tenant RLS.
func GetDeadLetter(ctx context.Context, pool *pgxpool.Pool, ontology, id string) (*DeadLetterEntry, error) {
	found, err := tenantRows(ctx, pool, `
SELECT id, ontology, automation_name, trigger_kind, object_type, pk, action_type,
       rendered_params, error_message, attempts, max_attempts, status,
       next_retry_at, last_error_code, retryable,
       failed_step_index, step_outputs_json, occasion_vars_json, run_key,
       created_at, replayed_at
FROM automate.dead_letter
WHERE org_id = $1 AND ontology = $2 AND id = $3`, []any{tenant.OrgFrom(ctx), ontology, id}, scanDeadLetter)
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, pgx.ErrNoRows
	}
	return &found[0], nil
}

// UpdateDeadLetterStatus marks one DLQ entry REPLAYED, DISCARDED, or increments failed attempt.
func UpdateDeadLetterStatus(ctx context.Context, pool *pgxpool.Pool, ontology, id, status, errMsg string) error {
	orgID := tenant.OrgFrom(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	var q string
	var args []any
	if status == "REPLAYED" {
		q = `UPDATE automate.dead_letter SET status = 'REPLAYED', attempts = attempts + 1, error_message = '', last_error_code = '', next_retry_at = NULL, replayed_at = now() WHERE org_id = $1 AND ontology = $2 AND id = $3`
		args = []any{orgID, ontology, id}
	} else if status == "DISCARDED" {
		q = `UPDATE automate.dead_letter SET status = 'DISCARDED', next_retry_at = NULL WHERE org_id = $1 AND ontology = $2 AND id = $3`
		args = []any{orgID, ontology, id}
	} else {
		q = `UPDATE automate.dead_letter SET status = 'PENDING', attempts = attempts + 1, error_message = $1, next_retry_at = NULL WHERE org_id = $2 AND ontology = $3 AND id = $4`
		args = []any{errMsg, orgID, ontology, id}
	}
	ct, err := tx.Exec(ctx, q, args...)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return tx.Commit(ctx)
}

// RequeueDeadLetterForStepReplay schedules an immediate step-indexed replay from entry.FailedStepIndex
// preserving entry.StepOutputs so automate-service resumes the remaining effects[] pipeline cleanly.
func RequeueDeadLetterForStepReplay(ctx context.Context, pool *pgxpool.Pool, ontology, id string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, `
UPDATE automate.dead_letter
SET status = 'RETRYING',
    next_retry_at = now(),
    max_attempts = GREATEST(max_attempts, attempts + 1),
    retryable = TRUE
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id)
		if err != nil {
			return err
		}
		if ct.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		return nil
	})
}

func newAutoID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}
