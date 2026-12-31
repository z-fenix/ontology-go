package automate

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	defaultRetryInterval  = 5 * time.Second
	defaultRetryBatchSize = 25
	retryClaimLease       = 2 * time.Minute
)

// retryJitter adds bounded positive jitter in [0, maxJitter]. Overrideable in tests.
var retryJitter = func(maxJitter time.Duration) time.Duration {
	if maxJitter <= 0 {
		return 0
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0
	}
	return time.Duration(binary.LittleEndian.Uint64(b[:]) % uint64(maxJitter+1))
}

var permanentErrorCodes = map[string]bool{
	"PERMISSION_DENIED":          true,
	"FORBIDDEN":                  true,
	"UNAUTHORIZED":               true,
	"VALIDATION_FAILED":          true,
	"SUBMISSION_CRITERIA_FAILED": true,
	"CRITERIA_NOT_MET":           true,
	"INVALID_PARAMETER":          true,
	"INVALID_PARAMETERS":         true,
	"BAD_REQUEST":                true,
	"MARKING_REQUIRED":           true,
	"NOT_FOUND":                  true,
	"OBJECT_NOT_FOUND":           true,
	"CONFLICT":                   true,
	"STALE_OBJECT":               true,
	"OBJECT_ALREADY_EXISTS":      true,
	"IDEMPOTENCY_KEY_REUSED":     true,
}

var transientErrorCodes = map[string]bool{
	"WRITEBACK_FAILED":            true,
	"WEBHOOK_FAILED":              true,
	"RUNTIME_UNAVAILABLE":         true,
	"AUTHZ_UNAVAILABLE":           true,
	"ONTOLOGY_UNAVAILABLE":        true,
	"FUNCTION_TIMEOUT":            true,
	"FUNCTION_UNAVAILABLE":        true,
	"RATE_LIMITED":                true,
	"TOO_MANY_REQUESTS":           true,
	"TIMEOUT":                     true,
	"UPSTREAM_UNAVAILABLE":        true,
	"SERVICE_UNAVAILABLE":         true,
	"BAD_GATEWAY":                 true,
	"GATEWAY_TIMEOUT":             true,
	"INTERNAL_ERROR":              true,
	"TEMPORAL_UNAVAILABLE":        true,
	"TIMESERIES_QUERY_FAIL":       true,
	"LLM_PROVIDER_NOT_CONFIGURED": true,
}

// classifyActionError distinguishes transient failures worth retrying with backoff from permanent
// business, permission, validation, or conflict errors that should go straight to PENDING DLQ.
func classifyActionError(err error) (retryable bool, errCode string) {
	if err == nil {
		return false, ""
	}
	var ae *apperr.Error
	if errors.As(err, &ae) {
		code := strings.ToUpper(strings.TrimSpace(ae.Code))
		if permanentErrorCodes[code] {
			return false, code
		}
		if transientErrorCodes[code] {
			return true, code
		}
		switch ae.HTTPStatus {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity:
			return false, code
		case http.StatusRequestTimeout, http.StatusTooManyRequests:
			return true, code
		default:
			if ae.HTTPStatus >= 500 {
				return true, code
			}
			return false, code
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true, "TIMEOUT"
	}
	if unavailable(err) {
		return true, "TRANSIENT_UNAVAILABLE"
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true, "NETWORK_ERROR"
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{"http 400", "http 401", "http 403", "http 404", "http 409", "http 422", "permission denied", "validation failed", "submission criteria"} {
		if strings.Contains(msg, needle) {
			return false, "PERMANENT_ERROR"
		}
	}
	for _, needle := range []string{"http 408", "http 429", "http 500", "http 502", "http 503", "http 504", "timeout", "deadline exceeded", "connection refused", "connection reset", "temporarily unavailable", "rate limit"} {
		if strings.Contains(msg, needle) {
			return true, "UPSTREAM_TRANSIENT"
		}
	}
	return false, "ACTION_FAILED"
}

// nextRetryDelay computes exponential backoff for the next retry after `attemptsSoFar` (>= 1)
// failed attempts, adding up to 15% positive jitter while never exceeding MaxBackoffSeconds.
func nextRetryDelay(pol spec.AutomationRetryPolicy, attemptsSoFar int) time.Duration {
	if attemptsSoFar < 1 {
		attemptsSoFar = 1
	}
	initSec := float64(pol.InitialBackoffSeconds)
	if initSec <= 0 {
		initSec = 5
	}
	maxSec := float64(pol.MaxBackoffSeconds)
	if maxSec < initSec {
		maxSec = initSec
	}
	mult := pol.BackoffMultiplier
	if mult < 1.0 {
		mult = 2.0
	}
	baseSec := initSec * math.Pow(mult, float64(attemptsSoFar-1))
	if math.IsInf(baseSec, 0) || math.IsNaN(baseSec) || baseSec > maxSec {
		baseSec = maxSec
	}
	base := time.Duration(baseSec * float64(time.Second))
	maxDur := time.Duration(maxSec * float64(time.Second))
	jitterCap := time.Duration(float64(base) * 0.15)
	if base+jitterCap > maxDur {
		jitterCap = maxDur - base
	}
	return base + retryJitter(jitterCap)
}

// RetryWorker polls automate.dead_letter rows in status RETRYING whose next_retry_at has arrived,
// safely coordinating multiple automate-service replicas with FOR UPDATE SKIP LOCKED.
type RetryWorker struct {
	Store           *Store
	Ontologies      OntologySource
	Applier         Applier
	AgentDispatcher *AgentTaskDispatcher
	Functions       FunctionInvoker
	Notifier        StepNotifier
	Interval        time.Duration
	BatchSize       int
	Now             func() time.Time
}

func (w *RetryWorker) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

// Run polls and executes due retries until ctx is cancelled.
func (w *RetryWorker) Run(ctx context.Context) {
	interval := w.Interval
	if interval <= 0 {
		interval = defaultRetryInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := w.ProcessDueOnce(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "automate: retry worker cycle failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ProcessDueOnce claims up to BatchSize due RETRYING entries for the ontology of ctx and executes
// each retry attempt, updating status to REPLAYED, RETRYING (next backoff), or PENDING (exhausted/permanent).
func (w *RetryWorker) ProcessDueOnce(ctx context.Context) (int, error) {
	if w.Store == nil || w.Store.Pool == nil || w.Ontologies == nil || w.Applier == nil {
		return 0, nil
	}
	ont, err := w.Ontologies.Active(ctx)
	if err != nil {
		return 0, err
	}
	limit := w.BatchSize
	if limit <= 0 {
		limit = defaultRetryBatchSize
	}
	now := w.now()
	claimed, err := w.claimDue(ctx, ont.APIName, now, limit)
	if err != nil || len(claimed) == 0 {
		return 0, err
	}
	processed := 0
	for _, entry := range claimed {
		if ctx.Err() != nil {
			return processed, ctx.Err()
		}
		if err := w.executeOne(ctx, ont, entry); err != nil {
			slog.WarnContext(ctx, "automate: retry attempt persistence failed", "ontology", ont.APIName, "dlqId", entry.ID, "err", err)
		}
		processed++
	}
	return processed, nil
}

func (w *RetryWorker) claimDue(ctx context.Context, ontology string, now time.Time, limit int) ([]DeadLetterEntry, error) {
	orgID := tenant.OrgFrom(ctx)
	leaseUntil := now.Add(retryClaimLease)
	var out []DeadLetterEntry
	err := tenant.WithTx(ctx, w.Store.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
WITH due AS (
  SELECT id
  FROM automate.dead_letter
  WHERE org_id = $1
    AND ontology = $2
    AND status = 'RETRYING'
    AND next_retry_at IS NOT NULL
    AND next_retry_at <= $3
  ORDER BY next_retry_at ASC, created_at ASC
  LIMIT $4
  FOR UPDATE SKIP LOCKED
)
UPDATE automate.dead_letter d
SET next_retry_at = $5
FROM due
WHERE d.id = due.id
RETURNING d.id, d.ontology, d.automation_name, d.trigger_kind, d.object_type, d.pk, d.action_type,
          d.rendered_params, d.error_message, d.attempts, d.max_attempts, d.status,
          d.next_retry_at, d.last_error_code, d.retryable,
          d.failed_step_index, d.step_outputs_json, d.occasion_vars_json, d.run_key,
          d.created_at, d.replayed_at`,
			orgID, ontology, now, limit, leaseUntil)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanDeadLetter)
		return err
	})
	return out, err
}

func (w *RetryWorker) executeOne(ctx context.Context, ont *spec.CompiledOntology, entry DeadLetterEntry) error {
	started := w.now()
	orgID := tenant.OrgFrom(ctx)
	at := ont.Automations[entry.AutomationName]
	if at == nil || !at.Enabled {
		reason := "automation is disabled or no longer defined in the active ontology"
		return tenant.WithTx(ctx, w.Store.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
UPDATE automate.dead_letter
SET status = 'PENDING', error_message = $1, last_error_code = 'AUTOMATION_DISABLED', retryable = FALSE, next_retry_at = NULL
WHERE org_id = $2 AND ontology = $3 AND id = $4`, reason, orgID, ont.APIName, entry.ID); err != nil {
				return err
			}
			return insertRunHistory(ctx, tx, RunHistoryEntry{
				Ontology:       ont.APIName,
				AutomationName: entry.AutomationName,
				TriggerKind:    entry.TriggerKind,
				Status:         "FAILED",
				ObjectType:     entry.ObjectType,
				PK:             entry.PK,
				ActionType:     entry.ActionType,
				Summary:        "retry aborted: automation disabled or removed",
				ErrorMessage:   reason,
				DurationMs:     int(time.Since(started).Milliseconds()),
			})
		})
	}

	pol := at.RetryPolicy.Effective()
	maxAttempts := entry.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = pol.MaxAttempts
	}
	nextAttempt := entry.Attempts + 1
	idemKey := fmt.Sprintf("automate-retry:%s:%s:%d", ont.APIName, entry.ID, nextAttempt)

	var (
		done            RunOutcome
		callErr         error
		failedStepIndex = entry.FailedStepIndex
		stepOutputs     = entry.StepOutputs
	)
	if len(at.Effects) > 0 {
		l := launcher{
			store:     w.Store,
			applier:   w.Applier,
			agents:    w.AgentDispatcher,
			functions: w.Functions,
			notifier:  w.Notifier,
			nowFn:     w.Now,
		}
		vars := entry.OccasionVars
		if vars == nil {
			vars = map[string]any{"objectType": entry.ObjectType, "pk": entry.PK, "primaryKey": entry.PK}
		}
		pipeRes := l.executeEffectsPipeline(ctx, ont, at, occasion{
			cause:       "dlq:" + entry.ID,
			firstRun:    entry.RunKey,
			trigger:     "retry:" + entry.ID,
			triggerKind: entry.TriggerKind,
			objectType:  entry.ObjectType,
			pk:          entry.PK,
			vars:        vars,
		}, entry.FailedStepIndex, entry.StepOutputs)
		done = RunOutcome{
			Automation: at.APIName,
			Trigger:    "retry:" + entry.ID,
			ActionRID:  pipeRes.actionRID,
			ApprovalID: pipeRes.approvalID,
			Status:     pipeRes.status,
			Error:      pipeRes.errMsg,
		}
		callErr = pipeRes.err
		failedStepIndex = pipeRes.failedStepIndex
		stepOutputs = pipeRes.stepOutputs
	} else {
		params := entry.RenderedParams
		if params == nil {
			params = map[string]any{}
		}
		// Ensure JSON-roundtripped params remain clean maps.
		if raw, err := json.Marshal(params); err == nil {
			var cloned map[string]any
			if exactjson.Unmarshal(raw, &cloned) == nil && cloned != nil {
				params = cloned
			}
		}

		res, err := invoke(ctx, w.Applier, at, params, 1, idemKey)
		callErr = err
		done = outcomeOf(at, "retry:"+entry.ID, res, callErr)
	}
	durMs := int(w.now().Sub(started).Milliseconds())
	if durMs < 0 {
		durMs = 0
	}

	if done.Status == "COMMITTED" || done.Status == "PENDING" || done.Status == "PENDING_APPROVAL" {
		histStatus := "SUCCEEDED"
		summary := fmt.Sprintf("retry succeeded on attempt %d/%d", nextAttempt, maxAttempts)
		if done.Status == "PENDING_APPROVAL" {
			histStatus = "PENDING_APPROVAL"
			summary += "; approval request " + done.ApprovalID
		}
		rawSteps, _ := json.Marshal(stepOutputs)
		if len(rawSteps) == 0 {
			rawSteps = []byte("{}")
		}
		return tenant.WithTx(ctx, w.Store.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
UPDATE automate.dead_letter
SET status = 'REPLAYED', attempts = $1, error_message = '', last_error_code = '', next_retry_at = NULL,
    failed_step_index = 0, step_outputs_json = $2, replayed_at = now()
WHERE org_id = $3 AND ontology = $4 AND id = $5`, nextAttempt, rawSteps, orgID, ont.APIName, entry.ID); err != nil {
				return err
			}
			return insertRunHistory(ctx, tx, RunHistoryEntry{
				Ontology:       ont.APIName,
				AutomationName: entry.AutomationName,
				TriggerKind:    entry.TriggerKind,
				Status:         histStatus,
				ObjectType:     entry.ObjectType,
				PK:             entry.PK,
				ActionType:     entry.ActionType,
				ActionRID:      done.ActionRID,
				Summary:        summary,
				DurationMs:     durMs,
			})
		})
	}

	classifyErr := callErr
	if classifyErr == nil && done.Error != "" {
		classifyErr = errors.New(done.Error)
	}
	retryable, errCode := classifyActionError(classifyErr)
	rawSteps, _ := json.Marshal(stepOutputs)
	if len(rawSteps) == 0 {
		rawSteps = []byte("{}")
	}
	if retryable && nextAttempt < maxAttempts {
		nextAt := w.now().Add(nextRetryDelay(pol, nextAttempt))
		return tenant.WithTx(ctx, w.Store.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
UPDATE automate.dead_letter
SET status = 'RETRYING', attempts = $1, error_message = $2, last_error_code = $3, retryable = TRUE, next_retry_at = $4,
    failed_step_index = $5, step_outputs_json = $6
WHERE org_id = $7 AND ontology = $8 AND id = $9`,
				nextAttempt, done.Error, errCode, nextAt, failedStepIndex, rawSteps, orgID, ont.APIName, entry.ID); err != nil {
				return err
			}
			return insertRunHistory(ctx, tx, RunHistoryEntry{
				Ontology:       ont.APIName,
				AutomationName: entry.AutomationName,
				TriggerKind:    entry.TriggerKind,
				Status:         "FAILED",
				ObjectType:     entry.ObjectType,
				PK:             entry.PK,
				ActionType:     entry.ActionType,
				Summary:        fmt.Sprintf("retry attempt %d/%d failed (%s); next retry at %s", nextAttempt, maxAttempts, errCode, nextAt.Format(time.RFC3339)),
				ErrorMessage:   done.Error,
				DurationMs:     durMs,
			})
		})
	}

	// Exhausted retries or encountered a permanent failure: escalate to manual PENDING dead-letter.
	summary := fmt.Sprintf("retry exhausted on attempt %d/%d (%s); escalated to dead-letter", nextAttempt, maxAttempts, errCode)
	if !retryable {
		summary = fmt.Sprintf("permanent error on attempt %d/%d (%s); moved to dead-letter", nextAttempt, maxAttempts, errCode)
	}
	return tenant.WithTx(ctx, w.Store.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
UPDATE automate.dead_letter
SET status = 'PENDING', attempts = $1, error_message = $2, last_error_code = $3, retryable = $4, next_retry_at = NULL,
    failed_step_index = $5, step_outputs_json = $6
WHERE org_id = $7 AND ontology = $8 AND id = $9`,
			nextAttempt, done.Error, errCode, retryable, failedStepIndex, rawSteps, orgID, ont.APIName, entry.ID); err != nil {
			return err
		}
		return insertRunHistory(ctx, tx, RunHistoryEntry{
			Ontology:       ont.APIName,
			AutomationName: entry.AutomationName,
			TriggerKind:    entry.TriggerKind,
			Status:         "FAILED",
			ObjectType:     entry.ObjectType,
			PK:             entry.PK,
			ActionType:     entry.ActionType,
			Summary:        summary,
			ErrorMessage:   done.Error,
			DurationMs:     durMs,
		})
	})
}
