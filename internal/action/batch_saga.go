package action

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

// BatchWritebackStep represents one ordered post-commit WRITEBACK side effect belonging to an
// atomic batch (edits.side_effect_run WHERE batch_id = ... AND mode = 'WRITEBACK').
type BatchWritebackStep struct {
	ID                 int64            `json:"id"`
	OrgID              string           `json:"orgId"`
	Ontology           string           `json:"ontology"`
	ActionRID          string           `json:"actionRid"`
	BatchID            string           `json:"batchId"`
	BatchStepIndex     int              `json:"batchStepIndex"`
	Kind               string           `json:"kind"`
	Name               string           `json:"name"`
	Status             string           `json:"status"`
	CompensationStatus string           `json:"compensationStatus,omitempty"`
	Attempt            int              `json:"attempt"`
	Request            *webhook.Request `json:"request,omitempty"`
	Compensate         *webhook.Request `json:"compensate,omitempty"`
	TouchedObjects     []RefJSON        `json:"touchedObjects,omitempty"`
}

// BatchWritebackStore persists and updates ordered post-commit WRITEBACK saga rows.
type BatchWritebackStore interface {
	LoadBatchWritebacks(ctx context.Context, batchID string) ([]BatchWritebackStep, error)
	MarkBatchWritebackStep(ctx context.Context, step BatchWritebackStep, status, compStatus string, attempt int, resp *webhook.Response, errMsg string) error
	RecordBatchCompensation(ctx context.Context, step BatchWritebackStep, status string, attempt int, resp *webhook.Response, errMsg string) error
	UpsertWebhookWritebackStatus(ctx context.Context, orgID, ontology, sinkName string, touched []RefJSON, status, errMsg string) error
}

// BatchWritebackDispatcher is an optional extension of Dispatcher for durable post-commit atomic
// batch WRITEBACK saga orchestration (e.g. Temporal BatchWritebackSagaWorkflow).
type BatchWritebackDispatcher interface {
	StartBatchWriteback(ctx context.Context, batchID string, wait time.Duration) error
}

// webhookSinkName returns the canonical sink_name recorded in edits.object_writeback_status
// for an ActionType WRITEBACK webhook delivered via an atomic batch outbox saga.
func webhookSinkName(webhookName string) string {
	return "webhook:" + strings.TrimSpace(webhookName)
}

func touchedObjectRefsForEdits(edits []objstore.Edit) []RefJSON {
	seen := map[string]bool{}
	out := make([]RefJSON, 0, len(edits))
	for _, ed := range edits {
		if ed.Op != objstore.OpCreate && ed.Op != objstore.OpModify && ed.Op != objstore.OpDelete {
			continue
		}
		key := ed.Ref.Type + "\x00" + ed.Ref.PK
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, RefJSON{Type: ed.Ref.Type, PK: ed.Ref.PK})
	}
	return out
}

// LoadBatchWritebacks loads every ordered WRITEBACK outbox step for batchID under tenant RLS.
func (c *PGCommitter) LoadBatchWritebacks(ctx context.Context, batchID string) ([]BatchWritebackStep, error) {
	queryOrg := func(orgID string) ([]BatchWritebackStep, error) {
		orgCtx := tenant.WithOrg(ctx, orgID)
		var steps []BatchWritebackStep
		err := tenant.WithReadTx(orgCtx, c.Pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(orgCtx, `
SELECT s.id, s.org_id, r.ontology, s.action_rid, s.batch_id, COALESCE(s.batch_step_index, 0),
       s.kind, s.name, s.status, COALESCE(s.compensation_status, ''), s.attempt,
       s.request, s.compensate_request, s.touched_objects
FROM edits.side_effect_run s
JOIN edits.action_run r ON r.action_rid = s.action_rid
WHERE s.org_id = $1 AND s.batch_id = $2 AND s.mode = 'WRITEBACK'
ORDER BY COALESCE(s.batch_step_index, 0) ASC, s.id ASC`,
				orgID, batchID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var st BatchWritebackStep
				var reqRaw, compRaw, touchedRaw []byte
				if err := rows.Scan(
					&st.ID, &st.OrgID, &st.Ontology, &st.ActionRID, &st.BatchID, &st.BatchStepIndex,
					&st.Kind, &st.Name, &st.Status, &st.CompensationStatus, &st.Attempt,
					&reqRaw, &compRaw, &touchedRaw,
				); err != nil {
					return err
				}
				if len(reqRaw) > 0 && string(reqRaw) != "null" {
					var req webhook.Request
					if err := exactjson.Unmarshal(reqRaw, &req); err != nil {
						return fmt.Errorf("decode batch writeback request %s: %w", st.Name, err)
					}
					st.Request = &req
				}
				if len(compRaw) > 0 && string(compRaw) != "null" {
					var comp webhook.Request
					if err := exactjson.Unmarshal(compRaw, &comp); err != nil {
						return fmt.Errorf("decode batch compensate request %s: %w", st.Name, err)
					}
					st.Compensate = &comp
				}
				if len(touchedRaw) > 0 && string(touchedRaw) != "null" {
					_ = json.Unmarshal(touchedRaw, &st.TouchedObjects)
				}
				steps = append(steps, st)
			}
			return rows.Err()
		})
		return steps, err
	}
	if explicitOrg := tenant.OrgFromExplicit(ctx); explicitOrg != "" {
		return queryOrg(explicitOrg)
	}
	orgs, err := tenant.Organizations(ctx, c.Pool)
	if err != nil {
		return queryOrg(tenant.OrgFrom(ctx))
	}
	for _, org := range orgs {
		steps, qerr := queryOrg(org)
		if qerr != nil {
			return nil, qerr
		}
		if len(steps) > 0 {
			return steps, nil
		}
	}
	return nil, nil
}

// MarkBatchWritebackStep updates status/compensation_status/response/error on one WRITEBACK row.
func (c *PGCommitter) MarkBatchWritebackStep(ctx context.Context, step BatchWritebackStep, status, compStatus string, attempt int, resp *webhook.Response, errMsg string) error {
	orgID := step.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithOrg(ctx, orgID)
	respJSON, err := marshal(resp)
	if err != nil {
		return err
	}
	var errJSON []byte
	if errMsg != "" {
		errJSON, _ = json.Marshal(map[string]string{"message": errMsg})
	}
	return tenant.WithTx(ctx, c.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE edits.side_effect_run
SET status = $3,
    compensation_status = CASE WHEN $4 <> '' THEN $4 ELSE compensation_status END,
    attempt = GREATEST(attempt, $5),
    response = COALESCE($6, response),
    error = COALESCE($7, error),
    updated_at = now()
WHERE org_id = $1 AND id = $2`,
			orgID, step.ID, status, compStatus, attempt, respJSON, errJSON)
		return err
	})
}

// RecordBatchCompensation records a COMPENSATE audit row in edits.side_effect_run for step.
func (c *PGCommitter) RecordBatchCompensation(ctx context.Context, step BatchWritebackStep, status string, attempt int, resp *webhook.Response, errMsg string) error {
	orgID := step.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithOrg(ctx, orgID)
	reqJSON, err := marshal(step.Compensate)
	if err != nil {
		return err
	}
	respJSON, err := marshal(resp)
	if err != nil {
		return err
	}
	var errJSON []byte
	if errMsg != "" {
		errJSON, _ = json.Marshal(map[string]string{"message": errMsg})
	}
	return tenant.WithTx(ctx, c.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO edits.side_effect_run
  (org_id, action_rid, kind, name, mode, attempt, status, request, response, error, batch_id, batch_step_index, compensation_status)
VALUES ($1, $2, $3, $4, 'COMPENSATE', $5, $6, $7, $8, $9, $10, $11, $6)
ON CONFLICT (action_rid, name, mode) DO UPDATE SET
  attempt = EXCLUDED.attempt,
  status = EXCLUDED.status,
  response = EXCLUDED.response,
  error = EXCLUDED.error,
  compensation_status = EXCLUDED.compensation_status,
  updated_at = now()`,
			orgID, step.ActionRID, step.Kind, step.Name, attempt, status, reqJSON, respJSON, errJSON, step.BatchID, step.BatchStepIndex)
		return err
	})
}

// UpsertWebhookWritebackStatus updates per-object writeback ledger rows for a batch WRITEBACK webhook.
func (c *PGCommitter) UpsertWebhookWritebackStatus(ctx context.Context, orgID, ontology, sinkName string, touched []RefJSON, status, errMsg string) error {
	if len(touched) == 0 || ontology == "" || sinkName == "" {
		return nil
	}
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithOrg(ctx, orgID)
	return tenant.WithTx(ctx, c.Pool, func(tx pgx.Tx) error {
		return upsertWebhookWritebackStatusTx(ctx, tx, orgID, ontology, sinkName, touched, status, errMsg)
	})
}

func upsertWebhookWritebackStatusTx(ctx context.Context, tx pgx.Tx, orgID, ontology, sinkName string, touched []RefJSON, status, errMsg string) error {
	for _, ref := range touched {
		if ref.Type == "" || ref.PK == "" {
			continue
		}
		_, err := tx.Exec(ctx, `
INSERT INTO edits.object_writeback_status
  (org_id, ontology, object_type, pk, sink_name, status, last_outbox_id, attempts, last_error, last_delivered_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, 0, CASE WHEN $6 = 'PENDING' THEN 0 ELSE 1 END, $7, CASE WHEN $6 = 'SYNCED' THEN now() ELSE NULL END, now())
ON CONFLICT (org_id, ontology, object_type, pk, sink_name) DO UPDATE SET
  status = EXCLUDED.status,
  attempts = CASE WHEN EXCLUDED.status = 'PENDING' THEN 0 ELSE edits.object_writeback_status.attempts + 1 END,
  last_error = EXCLUDED.last_error,
  last_delivered_at = CASE WHEN EXCLUDED.status = 'SYNCED' THEN now() ELSE edits.object_writeback_status.last_delivered_at END,
  updated_at = now()`,
			orgID, ontology, ref.Type, ref.PK, sinkName, status, errMsg)
		if err != nil {
			return err
		}
	}
	return nil
}

// ExecuteBatchWritebackSaga executes ordered post-commit WRITEBACK delivery for batchID with
// retry and reverse compensation on terminal unrecoverable failure.
func (e *Engine) ExecuteBatchWritebackSaga(ctx context.Context, batchID string) error {
	store, ok := e.Committer.(BatchWritebackStore)
	if !ok || store == nil || e.Webhooks == nil || batchID == "" {
		return nil
	}
	return ExecuteBatchWritebackSagaWith(ctx, store, e.Webhooks, batchID)
}

// ExecuteBatchWritebackSagaWith runs the durable ordered post-commit WRITEBACK outbox saga:
// steps 0..N-1 execute in step order; if step k fails permanently (or exhausts retries), steps k..N-1
// are marked FAILED and prior succeeded steps k-1..0 with a compensation webhook are compensated
// in reverse order, updating edits.side_effect_run and edits.object_writeback_status accordingly.
func ExecuteBatchWritebackSagaWith(ctx context.Context, store BatchWritebackStore, exec *webhook.Executor, batchID string) error {
	steps, err := store.LoadBatchWritebacks(ctx, batchID)
	if err != nil {
		return err
	}
	if len(steps) == 0 {
		return nil
	}

	succeeded := make([]BatchWritebackStep, 0, len(steps))
	var failedIdx = -1
	var failCause error

	for idx, st := range steps {
		sink := webhookSinkName(st.Name)
		switch st.Status {
		case "SUCCEEDED":
			succeeded = append(succeeded, st)
			continue
		case "COMPENSATED":
			return nil
		case "FAILED":
			// A prior worker already hit terminal failure at idx; resume compensation for prior succeeded steps.
			failedIdx = idx
			failCause = fmt.Errorf("write-back step %d (%s) previously failed", st.BatchStepIndex, st.Name)
		}
		if failedIdx >= 0 {
			break
		}
		if st.Request == nil {
			_ = store.MarkBatchWritebackStep(ctx, st, "SUCCEEDED", "", 1, nil, "")
			_ = store.UpsertWebhookWritebackStatus(ctx, st.OrgID, st.Ontology, sink, st.TouchedObjects, "SYNCED", "")
			succeeded = append(succeeded, st)
			continue
		}
		resp, callErr := doWebhookWithRetry(ctx, exec, *st.Request, st.ActionRID+":"+st.Name+":WRITEBACK")
		attempts := st.Request.Retry.Max
		if attempts <= 0 {
			attempts = 1
		}
		if callErr == nil {
			if merr := store.MarkBatchWritebackStep(ctx, st, "SUCCEEDED", "", attempts, resp, ""); merr != nil {
				return merr
			}
			_ = store.UpsertWebhookWritebackStatus(ctx, st.OrgID, st.Ontology, sink, st.TouchedObjects, "SYNCED", "")
			succeeded = append(succeeded, st)
			continue
		}
		failedIdx = idx
		failCause = callErr
		_ = store.MarkBatchWritebackStep(ctx, st, "FAILED", "", attempts, resp, callErr.Error())
		_ = store.UpsertWebhookWritebackStatus(ctx, st.OrgID, st.Ontology, sink, st.TouchedObjects, "FAILED", callErr.Error())
		break
	}

	if failedIdx < 0 {
		return nil
	}

	// Mark remaining unexecuted steps (> failedIdx) FAILED.
	abortMsg := fmt.Sprintf("aborted after step %d (%s) failed: %v", steps[failedIdx].BatchStepIndex, steps[failedIdx].Name, failCause)
	for j := failedIdx + 1; j < len(steps); j++ {
		st := steps[j]
		if st.Status == "PENDING" {
			_ = store.MarkBatchWritebackStep(ctx, st, "FAILED", "", 0, nil, abortMsg)
			_ = store.UpsertWebhookWritebackStatus(ctx, st.OrgID, st.Ontology, webhookSinkName(st.Name), st.TouchedObjects, "FAILED", abortMsg)
		}
	}

	// Reverse-compensate all prior succeeded steps that declare a compensationWebhook.
	for i := len(succeeded) - 1; i >= 0; i-- {
		st := succeeded[i]
		sink := webhookSinkName(st.Name)
		if st.Compensate == nil {
			_ = store.MarkBatchWritebackStep(ctx, st, "SUCCEEDED", "NOT_CONFIGURED", st.Attempt, nil, "")
			continue
		}
		compReq := *st.Compensate
		if compReq.Retry.Max <= 0 {
			compReq.Retry.Max = 3
		}
		resp, cerr := doWebhookWithRetry(ctx, exec, compReq, st.ActionRID+":"+st.Name+":COMPENSATE")
		if cerr != nil {
			msg := fmt.Sprintf("compensation failed: %v", cerr)
			slog.ErrorContext(ctx, "batch writeback saga compensation failed", "batchId", batchID, "actionRid", st.ActionRID, "webhook", st.Name, "err", cerr)
			_ = store.RecordBatchCompensation(ctx, st, "FAILED", compReq.Retry.Max, resp, msg)
			_ = store.MarkBatchWritebackStep(ctx, st, "FAILED", "FAILED", st.Attempt, nil, msg)
			_ = store.UpsertWebhookWritebackStatus(ctx, st.OrgID, st.Ontology, sink, st.TouchedObjects, "FAILED", msg)
			continue
		}
		_ = store.RecordBatchCompensation(ctx, st, "SUCCEEDED", compReq.Retry.Max, resp, "")
		_ = store.MarkBatchWritebackStep(ctx, st, "COMPENSATED", "SUCCEEDED", st.Attempt, nil, "")
		_ = store.UpsertWebhookWritebackStatus(ctx, st.OrgID, st.Ontology, sink, st.TouchedObjects, "COMPENSATED", fmt.Sprintf("compensated after step %d failure", steps[failedIdx].BatchStepIndex))
	}

	return nil
}
