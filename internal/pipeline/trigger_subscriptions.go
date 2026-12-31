package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// TriggerSubscription represents one persisted row in pipeline.trigger_subscription.
type TriggerSubscription struct {
	ID                   string     `json:"id"`
	OrgID                string     `json:"orgId,omitempty"`
	Ontology             string     `json:"ontology"`
	DownstreamPipelineID string     `json:"downstreamPipelineId"`
	UpstreamKind         string     `json:"upstreamKind"` // ICEBERG_DATASET | OBJECT_TYPE
	UpstreamName         string     `json:"upstreamName"`
	UpstreamBranch       string     `json:"upstreamBranch"`
	DebounceSeconds      int        `json:"debounceSeconds"`
	Enabled              bool       `json:"enabled"`
	LastEventToken       string     `json:"lastEventToken,omitempty"`
	LastTriggeredAt      *time.Time `json:"lastTriggeredAt,omitempty"`
	CreatedAt            time.Time  `json:"createdAt"`
	UpdatedAt            time.Time  `json:"updatedAt"`
}

// SyncTriggerSubscriptions makes the subscriptions of a pipeline of main match its triggers. Whatever writes the triggers
// of such a pipeline calls it in the same transaction. A subscription that stays keeps what it last ran for, so that
// saving a pipeline does not run it.
func SyncTriggerSubscriptions(ctx context.Context, tx pgx.Tx, def PipelineDefinition) error {
	kept := []string{}
	seen := map[string]bool{}
	for _, up := range def.Triggers.Upstreams {
		kind := strings.ToUpper(strings.TrimSpace(up.Kind))
		name := strings.TrimSpace(up.Name)
		if name == "" || (kind != TriggerUpstreamIcebergDataset && kind != TriggerUpstreamObjectType) {
			continue
		}
		br := up.effectiveBranch()
		k := kind + "|" + name + "|" + br
		if seen[k] {
			continue
		}
		seen[k] = true
		debounce := min(up.DebounceSeconds, 86400)
		if debounce <= 0 {
			debounce = 15
		}
		var id string
		if err := tx.QueryRow(ctx, `
INSERT INTO pipeline.trigger_subscription
  (id, org_id, ontology, downstream_pipeline_id, upstream_kind, upstream_name, upstream_branch, debounce_seconds, enabled, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,now())
ON CONFLICT (org_id, ontology, downstream_pipeline_id, upstream_kind, upstream_name, upstream_branch) DO UPDATE SET
  debounce_seconds = EXCLUDED.debounce_seconds,
  enabled = EXCLUDED.enabled,
  updated_at = now()
RETURNING id`,
			"ptsub_"+strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
			def.OrgID, def.Ontology, def.ID, kind, name, br, debounce, up.EffectiveEnabled()).Scan(&id); err != nil {
			return fmt.Errorf("subscribe pipeline %q to %s %q: %w", def.APIName, kind, name, err)
		}
		kept = append(kept, id)
	}
	_, err := tx.Exec(ctx, `
DELETE FROM pipeline.trigger_subscription WHERE org_id = $1 AND downstream_pipeline_id = $2 AND NOT id = ANY($3)`,
		def.OrgID, def.ID, kept)
	return err
}

// ListTriggerSubscriptions returns active and disabled trigger subscriptions for an ontology under tenant RLS.
func (o *Orchestrator) ListTriggerSubscriptions(ctx context.Context, ontology string) ([]TriggerSubscription, error) {
	if o == nil || o.Pool == nil {
		return []TriggerSubscription{}, nil
	}
	orgID := tenant.OrgFrom(ctx)
	out := []TriggerSubscription{}
	err := tenant.WithReadTx(ctx, o.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, downstream_pipeline_id, upstream_kind, upstream_name,
       upstream_branch, debounce_seconds, enabled, last_event_token, last_triggered_at,
       created_at, updated_at
FROM pipeline.trigger_subscription
WHERE org_id = $1 AND ontology = $2
ORDER BY created_at ASC`, orgID, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sub TriggerSubscription
			if err := rows.Scan(
				&sub.ID, &sub.OrgID, &sub.Ontology, &sub.DownstreamPipelineID,
				&sub.UpstreamKind, &sub.UpstreamName, &sub.UpstreamBranch,
				&sub.DebounceSeconds, &sub.Enabled, &sub.LastEventToken,
				&sub.LastTriggeredAt, &sub.CreatedAt, &sub.UpdatedAt,
			); err != nil {
				return err
			}
			out = append(out, sub)
		}
		return rows.Err()
	})
	return out, err
}

// NoteBranchSnapshot records a snapshot for the pipelines with a trigger on its branch. The snapshot itself is written
// already, so a failure is only logged; those pipelines then wait for the next one.
func NoteBranchSnapshot(ctx context.Context, datasets DatasetStore, ontology, name, branch string, snapshotID int64) {
	if snapshotID <= 0 {
		return
	}
	if err := datasets.RecordBranchSnapshot(ctx, ontology, name, branch, snapshotID); err != nil {
		slog.WarnContext(ctx, "dataset snapshot does not trigger pipelines", "ontology", ontology, "dataset", name, "branch", branch, "snapshotId", snapshotID, "err", err)
	}
}

// ReconcileTriggerSubscriptions claims due rows in pipeline.trigger_subscription via PostgreSQL
// FOR UPDATE SKIP LOCKED (multi-replica mutual exclusion) and enqueues downstream runs when upstream ICEBERG_DATASET
// snapshots or OBJECT_TYPE sync runs advance. A subscription is due debounce_seconds after it last triggered, and then
// for the newest upstream event only. What it triggered for is saved together with the run, so that none is lost.
func (o *Orchestrator) ReconcileTriggerSubscriptions(ctx context.Context, ont *spec.CompiledOntology) (int, error) {
	if o == nil || o.Pool == nil || ont == nil {
		return 0, nil
	}
	now := o.nowUTC()
	orgID := tenant.OrgFrom(ctx)
	enqueued := 0
	err := tenant.WithTx(ctx, o.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT s.id, s.downstream_pipeline_id, d.api_name, s.upstream_kind, s.upstream_name, s.upstream_branch, s.last_event_token
FROM pipeline.trigger_subscription s
JOIN pipeline.definition d ON d.id = s.downstream_pipeline_id AND d.org_id = s.org_id
WHERE s.org_id = $1 AND s.ontology = $2 AND s.enabled AND d.status = 'ACTIVE' AND NOT d.deleted_in_branch
  AND (s.last_triggered_at IS NULL OR s.last_triggered_at + s.debounce_seconds * interval '1 second' <= $3)
FOR UPDATE OF s SKIP LOCKED`, orgID, ont.APIName, now)
		if err != nil {
			return err
		}
		type subscription struct{ ID, PipelineID, PipelineName, Kind, Name, Branch, LastToken string }
		due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[subscription])
		if err != nil {
			return err
		}
		for _, s := range due {
			ev := OrchestrationEvent{
				Ontology: ont.APIName, UpstreamDataset: s.Name, TargetKind: OrchestrationTargetPipeline,
				TargetID: s.PipelineID, TargetName: s.PipelineName, Status: OrchestrationEventPending,
			}
			var token string
			switch s.Kind {
			case TriggerUpstreamIcebergDataset:
				var snapshot int64
				err = tx.QueryRow(ctx, `
SELECT (branch_snapshots->>$4)::bigint FROM pipeline.dataset
WHERE org_id = $1 AND ontology = $2 AND name = $3 AND branch_snapshots ? $4`, orgID, ont.APIName, s.Name, s.Branch).Scan(&snapshot)
				token = "snap:" + strconv.FormatInt(snapshot, 10)
				ev.UpstreamSnapshotID = SnapshotID(snapshot)
			case TriggerUpstreamObjectType:
				// A sync that the drift policy stopped has an error. Others than the indexer only inspect the source.
				var syncID string
				err = tx.QueryRow(ctx, `
SELECT id FROM oms.sync_run
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND triggered_by = 'indexer'
  AND status IN ('SUCCEEDED', 'DRIFT_DETECTED') AND error_message = ''
ORDER BY started_at DESC LIMIT 1`, orgID, ont.APIName, s.Name).Scan(&syncID)
				token = "sync:" + syncID
				ev.UpstreamDataset = "objectType:" + s.Name
				ev.UpstreamSnapshotID = SnapshotID(now.UnixNano())
			}
			if errors.Is(err, pgx.ErrNoRows) { // no event so far
				continue
			}
			if err != nil {
				return fmt.Errorf("newest event of %s %q: %w", s.Kind, s.Name, err)
			}
			if token == s.LastToken {
				continue
			}
			ev.Reason = fmt.Sprintf("trigger_subscription:%s(%s)", s.Kind, token)
			inserted, err := enqueueEvent(ctx, tx, ev)
			if err != nil {
				return fmt.Errorf("trigger pipeline %q: %w", s.PipelineName, err)
			}
			if inserted {
				enqueued++
			}
			if _, err := tx.Exec(ctx, `
UPDATE pipeline.trigger_subscription
SET last_event_token = $3, last_triggered_at = $4, updated_at = now()
WHERE org_id = $1 AND id = $2`, orgID, s.ID, token, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return enqueued, nil
}
