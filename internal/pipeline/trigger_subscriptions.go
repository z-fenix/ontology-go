package pipeline

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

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

// ReconcileTriggerSubscriptions claims due rows in pipeline.trigger_subscription via PostgreSQL
// FOR UPDATE SKIP LOCKED (multi-replica mutual exclusion) with debounce protection and enqueues
// downstream runs when upstream ICEBERG_DATASET snapshots or OBJECT_TYPE sync runs advance.
func (o *Orchestrator) ReconcileTriggerSubscriptions(ctx context.Context, ont *spec.CompiledOntology) (int, error) {
	if o == nil || o.Pool == nil || ont == nil {
		return 0, nil
	}
	now := o.nowUTC()
	var toDispatch []struct {
		subID        string
		pipelineID   string
		upstreamKind string
		upstreamName string
		eventToken   string
		snapshotID   int64
	}

	orgID := tenant.OrgFrom(ctx)
	err := tenant.WithTx(ctx, o.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT s.id, s.downstream_pipeline_id, s.upstream_kind, s.upstream_name, s.upstream_branch,
       s.debounce_seconds, s.last_event_token, s.last_triggered_at, d.status
FROM pipeline.trigger_subscription s
JOIN pipeline.definition d ON d.id = s.downstream_pipeline_id AND d.org_id = s.org_id
WHERE s.org_id = $1 AND s.ontology = $2 AND s.enabled = true AND d.deleted_in_branch = false
FOR UPDATE OF s SKIP LOCKED`, orgID, ont.APIName)
		if err != nil {
			return err
		}
		type lockedSub struct {
			id, pipeID, kind, name, branch, lastToken, pipeStatus string
			debounce                                              int
			lastTriggered                                         *time.Time
		}
		var subs []lockedSub
		for rows.Next() {
			var ls lockedSub
			if err := rows.Scan(&ls.id, &ls.pipeID, &ls.kind, &ls.name, &ls.branch,
				&ls.debounce, &ls.lastToken, &ls.lastTriggered, &ls.pipeStatus); err != nil {
				rows.Close()
				return err
			}
			subs = append(subs, ls)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, ls := range subs {
			if ls.pipeStatus != "ACTIVE" {
				continue
			}
			if ls.lastTriggered != nil && ls.debounce > 0 {
				if now.Sub(*ls.lastTriggered) < time.Duration(ls.debounce)*time.Second {
					continue
				}
			}
			var token string
			var snapID int64
			switch ls.kind {
			case TriggerUpstreamIcebergDataset:
				var lastSnap int64
				qerr := tx.QueryRow(ctx, `
SELECT COALESCE(last_snapshot_id, 0) FROM pipeline.dataset
WHERE org_id = $1 AND ontology = $2 AND name = $3 LIMIT 1`, orgID, ont.APIName, ls.name).Scan(&lastSnap)
				if qerr != nil || lastSnap <= 0 {
					continue
				}
				snapID = lastSnap
				token = "snap:" + strconv.FormatInt(lastSnap, 10)
			case TriggerUpstreamObjectType:
				var syncID string
				qerr := tx.QueryRow(ctx, `
SELECT id FROM oms.sync_run
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND status = 'SUCCEEDED'
ORDER BY started_at DESC LIMIT 1`, orgID, ont.APIName, ls.name).Scan(&syncID)
				if qerr != nil || strings.TrimSpace(syncID) == "" {
					continue
				}
				token = "sync:" + syncID
				snapID = now.UnixNano()
			default:
				continue
			}
			if token == "" || token == ls.lastToken {
				continue
			}
			if _, err := tx.Exec(ctx, `
UPDATE pipeline.trigger_subscription
SET last_event_token = $3, last_triggered_at = $4, updated_at = now()
WHERE org_id = $1 AND id = $2`, orgID, ls.id, token, now); err != nil {
				return err
			}
			toDispatch = append(toDispatch, struct {
				subID        string
				pipelineID   string
				upstreamKind string
				upstreamName string
				eventToken   string
				snapshotID   int64
			}{
				subID:        ls.id,
				pipelineID:   ls.pipeID,
				upstreamKind: ls.kind,
				upstreamName: ls.name,
				eventToken:   token,
				snapshotID:   snapID,
			})
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	dispatched := 0
	for _, item := range toDispatch {
		if o.Store != nil {
			upstreamLabel := item.upstreamName
			if item.upstreamKind == TriggerUpstreamObjectType {
				upstreamLabel = "objectType:" + item.upstreamName
			}
			targetName := item.pipelineID
			if o.Pipelines != nil && o.Pipelines.Store != nil {
				if def, derr := o.Pipelines.Store.GetDefinition(ctx, ont.APIName, item.pipelineID); derr == nil && def != nil {
					targetName = def.APIName
				}
			}
			inserted, eerr := o.Store.EnqueueEvent(ctx, OrchestrationEvent{
				Ontology:           ont.APIName,
				UpstreamDataset:    upstreamLabel,
				UpstreamSnapshotID: SnapshotID(item.snapshotID),
				TargetKind:         OrchestrationTargetPipeline,
				TargetID:           item.pipelineID,
				TargetName:         targetName,
				CascadeDepth:       0,
				Status:             OrchestrationEventPending,
				Reason:             fmt.Sprintf("trigger_subscription:%s(%s)", item.upstreamKind, item.eventToken),
			})
			if eerr == nil && inserted {
				dispatched++
			}
		}
	}
	return dispatched, nil
}
