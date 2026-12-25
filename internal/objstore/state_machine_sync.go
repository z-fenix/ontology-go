package objstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// StateMachineDriftSample captures one sync row that violated an ObjectType's declarative stateMachine.
type StateMachineDriftSample struct {
	PK        string         `json:"pk"`
	FromState string         `json:"fromState"`
	ToState   string         `json:"toState"`
	Reason    string         `json:"reason"`
	Payload   map[string]any `json:"-"`
}

func formatStateMachineValue(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

// CheckStateMachineSyncTransition evaluates whether syncing nextWrite onto an object (new or existing)
// violates ot.StateMachine. Action-type restrictions are ignored for datasource/pipeline syncs; only
// initial state and directed transition edges (with zero outgoing edges from terminalStates) apply.
func CheckStateMachineSyncTransition(ot *spec.ObjectType, prevProps map[string]any, prevDeleted bool, isNew bool, nextWrite map[string]any) (violated bool, fromState, toState, reason string) {
	if ot == nil || ot.StateMachine == nil {
		return false, "", "", ""
	}
	sm := ot.StateMachine
	if isNew || prevDeleted {
		toState = formatStateMachineValue(nextWrite[sm.Property])
		if toState != sm.Initial {
			return true, "", toState, fmt.Sprintf("initial state on %s.%s must be %q, got %q", ot.APIName, sm.Property, sm.Initial, toState)
		}
		return false, "", toState, ""
	}
	fromState = formatStateMachineValue(prevProps[sm.Property])
	rawNext, touched := nextWrite[sm.Property]
	if !touched {
		return false, fromState, fromState, ""
	}
	toState = formatStateMachineValue(rawNext)
	if toState == fromState {
		return false, fromState, toState, ""
	}
	if ok, _ := sm.ValidateTransition(fromState, toState, ""); !ok {
		return true, fromState, toState, fmt.Sprintf("invalid sync state transition on %s.%s: %q -> %q", ot.APIName, sm.Property, fromState, toState)
	}
	return false, fromState, toState, ""
}

// RecordStateMachineDriftAlert upserts an OPEN STATE_MACHINE_DRIFT alert in ops.health_alert inside tx
// and notifies listeners via pg_notify('onto_health_alert', ...).
func RecordStateMachineDriftAlert(ctx context.Context, tx DB, ontology string, ot *spec.ObjectType, driftCount, quarantinedCount int, samples []StateMachineDriftSample) error {
	if tx == nil || ot == nil || ot.StateMachine == nil || (driftCount == 0 && quarantinedCount == 0 && len(samples) == 0) {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	sm := ot.StateMachine
	policy := sm.EffectiveEnforceOnSync()
	severity := "WARNING"
	if policy == "BLOCK" {
		severity = "CRITICAL"
	}
	checkName := "stateMachine:" + sm.Property
	checkKind := "STATE_MACHINE_DRIFT"
	total := driftCount + quarantinedCount
	if total == 0 {
		total = len(samples)
	}
	var msg string
	if policy == "BLOCK" {
		msg = fmt.Sprintf("state machine %s.%s blocked and quarantined %d sync row(s)", ot.APIName, sm.Property, total)
	} else {
		msg = fmt.Sprintf("state machine %s.%s detected %d sync drift row(s) (enforceOnSync=WARN)", ot.APIName, sm.Property, total)
	}
	capped := samples
	if len(capped) > 10 {
		capped = capped[:10]
	}
	details := map[string]any{
		"property":         sm.Property,
		"enforceOnSync":    policy,
		"driftCount":       driftCount,
		"quarantinedCount": quarantinedCount,
		"samples":          capped,
	}
	detailsJSON, _ := json.Marshal(details)
	if len(detailsJSON) == 0 {
		detailsJSON = []byte("{}")
	}

	tag, err := tx.Exec(ctx, `
UPDATE ops.health_alert
SET severity = $1, message = $2, details = $3::jsonb, updated_at = now()
WHERE org_id = $4 AND ontology = $5 AND object_type = $6 AND check_name = $7
  AND status IN ('OPEN','ACKNOWLEDGED')`,
		severity, msg, string(detailsJSON), orgID, ontology, ot.APIName, checkName)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		alertID := "halert_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		if _, err := tx.Exec(ctx, `
INSERT INTO ops.health_alert
  (id, org_id, ontology, object_type, check_name, check_kind, severity, status, message, details)
VALUES ($1,$2,$3,$4,$5,$6,$7,'OPEN',$8,$9::jsonb)`,
			alertID, orgID, ontology, ot.APIName, checkName, checkKind, severity, msg, string(detailsJSON)); err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{
			"alertId":    alertID,
			"orgId":      orgID,
			"ontology":   ontology,
			"objectType": ot.APIName,
			"checkName":  checkName,
			"checkKind":  checkKind,
			"severity":   severity,
			"message":    msg,
		})
		_, _ = tx.Exec(ctx, `SELECT pg_notify('onto_health_alert', $1)`, string(payload))
	}
	return nil
}

func insertSyncQuarantineRows(ctx context.Context, tx DB, ontology, objectType, sourceID string, rows []StateMachineDriftSample) error {
	if tx == nil || len(rows) == 0 {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	for _, r := range rows {
		id := "sq_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		rawPayload, _ := json.Marshal(nonNilMap(r.Payload))
		if _, err := tx.Exec(ctx, `
INSERT INTO indexer.sync_quarantine
  (id, org_id, ontology, object_type, source_id, row_pk, from_state, to_state, row_payload, failure_reason, status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10,'QUARANTINED')`,
			id, orgID, ontology, objectType, sourceID, r.PK, r.FromState, r.ToState, string(rawPayload), r.Reason); err != nil {
			return err
		}
	}
	return nil
}
