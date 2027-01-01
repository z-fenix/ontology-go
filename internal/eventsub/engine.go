package eventsub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

// WakeNotifyChannel wakes automate-service immediately when OMS queues a flush or DLQ replay.
const WakeNotifyChannel = "onto_event_sub_wake"

// Dead-letter statuses stored in edits.event_subscription_dlq.
const (
	DLQStatusPending             = "PENDING"
	DLQStatusReplayRequested     = "REPLAY_REQUESTED"
	DLQStatusReplayed            = "REPLAYED"
	DLQStatusDroppedUnauthorized = "DROPPED_UNAUTHORIZED"
	DLQStatusDiscarded           = "DISCARDED"
)

// SubscriptionPartitionCursor summarizes one leased virtual partition cursor row.
type SubscriptionPartitionCursor struct {
	PartitionID    int       `json:"partitionId"`
	LastOutboxID   int64     `json:"lastOutboxId"`
	DeliveredCount int64     `json:"deliveredCount"`
	DroppedCount   int64     `json:"droppedCount"`
	DLQCount       int64     `json:"dlqCount"`
	LastError      string    `json:"lastError,omitempty"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// SubscriptionStatus combines a declared EventSubscription with live cursor lag and DLQ counts.
type SubscriptionStatus struct {
	APIName        string                        `json:"apiName"`
	DisplayName    string                        `json:"displayName"`
	Description    string                        `json:"description,omitempty"`
	Enabled        bool                          `json:"enabled"`
	ObjectType     string                        `json:"objectType"`
	PrincipalID    string                        `json:"principalId"`
	Events         []string                      `json:"events"`
	TargetKind     string                        `json:"targetKind"` // webhook | kafka
	TargetRef      string                        `json:"targetRef"`
	Partitions     int                           `json:"partitions"`
	LastOutboxID   int64                         `json:"lastOutboxId"`
	LatestOutboxID int64                         `json:"latestOutboxId"`
	Lag            int64                         `json:"lag"`
	DeliveredCount int64                         `json:"deliveredCount"`
	DroppedCount   int64                         `json:"droppedCount"`
	PendingDLQ     int64                         `json:"pendingDlq"`
	LastError      string                        `json:"lastError,omitempty"`
	Cursors        []SubscriptionPartitionCursor `json:"cursors,omitempty"`
}

// DLQEntry mirrors one row in edits.event_subscription_dlq.
type DLQEntry struct {
	ID               int64      `json:"id"`
	OrgID            string     `json:"orgId"`
	Ontology         string     `json:"ontology"`
	SubscriptionName string     `json:"subscriptionName"`
	PartitionID      int        `json:"partitionId"`
	OutboxID         int64      `json:"outboxId"`
	ObjectType       string     `json:"objectType"`
	PK               string     `json:"pk"`
	PrincipalID      string     `json:"principalId"`
	Attempts         int        `json:"attempts"`
	Status           string     `json:"status"`
	LastError        string     `json:"lastError,omitempty"`
	CreatedAt        time.Time  `json:"createdAt"`
	UpdatedAt        time.Time  `json:"updatedAt"`
	ReplayedAt       *time.Time `json:"replayedAt,omitempty"`
}

// FlushResult summarizes one FlushOntology pass.
type FlushResult struct {
	Delivered int64 `json:"delivered"`
	Dropped   int64 `json:"dropped"`
	DeadLet   int64 `json:"deadLettered"`
}

// Engine consumes edits.outbox for governed eventSubscriptions and executes replay-time re-auth DLQ replays.
type Engine struct {
	Pool       *pgxpool.Pool
	Principals serviceprincipal.Resolver
	Evaluator  Evaluator
	Targets    TargetOpener
	ReadAudit  audit.ReadAuditStore
	OwnerID    string
	LeaseTTL   time.Duration
}

// NewEngine constructs an Engine wired with PostgreSQL IAM resolution, OpenFGA, Compass, egress, secrets, and fail-closed read auditing.
func NewEngine(pool *pgxpool.Pool, az authz.Authorizer, clearances authz.Clearances,
	egress *secrets.EgressStore, secretProv webhook.SecretProvider,
	compass *compassguard.Guard, readAudit audit.ReadAuditStore) *Engine {
	host, _ := os.Hostname()
	owner := fmt.Sprintf("%s-%d", host, os.Getpid())
	var cc CompassChecker
	if compass != nil {
		cc = compass
	}
	return &Engine{
		Pool:       pool,
		Principals: serviceprincipal.NewPGResolver(pool),
		Evaluator: Evaluator{
			Authorizer: az,
			Clearances: clearances,
			Compass:    cc,
		},
		Targets:   &Connectors{Egress: egress, Secrets: secretProv},
		ReadAudit: readAudit,
		OwnerID:   owner,
		LeaseTTL:  30 * time.Second,
	}
}

func (e *Engine) ownerID() string {
	if strings.TrimSpace(e.OwnerID) != "" {
		return e.OwnerID
	}
	return fmt.Sprintf("eventsub-%d", os.Getpid())
}

func (e *Engine) leaseTTL() time.Duration {
	if e.LeaseTTL > 0 {
		return e.LeaseTTL
	}
	return 30 * time.Second
}

func partitionForPK(pk string, partitions int) int {
	if partitions <= 1 {
		return 0
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(pk))
	return int(h.Sum32() % uint32(partitions))
}

type outboxRow struct {
	id        int64
	aggregate string
	pk        string
	payload   objstore.ObjectEditedPayload
	createdAt time.Time
}

// FlushOntology advances every enabled eventSubscription in ont over its leased virtual partitions. A subscription whose
// account is not granted to ont keeps its position, and the error is serviceprincipal.ErrNotGranted.
func (e *Engine) FlushOntology(ctx context.Context, ont *spec.CompiledOntology) (FlushResult, error) {
	var res FlushResult
	if e == nil || e.Pool == nil || ont == nil || len(ont.EventSubscriptions) == 0 {
		return res, nil
	}
	names := make([]string, 0, len(ont.EventSubscriptions))
	for k := range ont.EventSubscriptions {
		names = append(names, k)
	}
	sort.Strings(names)
	var errs []error
	for _, name := range names {
		sub := ont.EventSubscriptions[name]
		if sub == nil || !sub.Enabled || sub.Target.Stream != nil {
			continue
		}
		subRes, err := e.flushSubscription(ctx, ont, sub)
		res.Delivered += subRes.Delivered
		res.Dropped += subRes.Dropped
		res.DeadLet += subRes.DeadLet
		if err != nil {
			errs = append(errs, fmt.Errorf("event subscription %s: %w", name, err))
		}
	}
	return res, errors.Join(errs...)
}

func (e *Engine) flushSubscription(ctx context.Context, ont *spec.CompiledOntology, sub *spec.EventSubscription) (FlushResult, error) {
	var res FlushResult
	ot := ont.ObjectTypes[sub.ObjectType]
	if ot == nil {
		return res, nil
	}
	partitions := sub.Partitions
	if partitions <= 0 {
		partitions = 1
	}
	batchSize := sub.BatchSize
	if batchSize <= 0 {
		batchSize = 100
	}
	orgID := tenant.OrgFrom(ctx)
	owner := e.ownerID()
	leaseUntil := time.Now().UTC().Add(e.leaseTTL())
	apiNames := ot.AllAPINames()

	var target Target
	defer func() {
		if target != nil {
			target.Close()
		}
	}()
	openTarget := func() (Target, error) {
		if target != nil {
			return target, nil
		}
		if e.Targets == nil {
			return nil, errors.New("event subscription target opener is not configured")
		}
		t, err := e.Targets.Open(ctx, ont, sub)
		if err != nil {
			return nil, err
		}
		target = t
		return t, nil
	}

	for part := 0; part < partitions; part++ {
		lastID, acquired, err := e.acquirePartitionCursor(ctx, orgID, ont.APIName, sub.APIName, part, owner, leaseUntil)
		if err != nil {
			return res, err
		}
		if !acquired {
			continue
		}

		rows, err := e.readOutboxBatch(ctx, orgID, ont.APIName, apiNames, lastID, batchSize)
		if err != nil {
			return res, err
		}
		if len(rows) == 0 {
			continue
		}

		var advancedID int64 = lastID
		var dDelivered, dDropped, dDLQ int64
		var lastErrMsg string

		// Resolve the principal once per batch (live IAM check). The events of an account that is not active are dropped.
		// Those of one that is not granted wait for the grant.
		principal, err := e.resolvePrincipal(ctx, ont, sub)
		if errors.Is(err, serviceprincipal.ErrNotActive) {
			lastErrMsg = err.Error()
		} else if err != nil {
			_ = e.recordCursorError(ctx, orgID, ont.APIName, sub.APIName, part, owner, err.Error())
			return res, err
		}

		for _, row := range rows {
			if partitionForPK(row.pk, partitions) != part {
				advancedID = row.id
				continue
			}
			if row.payload.Op != objstore.OpCreate && row.payload.Op != objstore.OpModify && row.payload.Op != objstore.OpDelete {
				advancedID = row.id
				continue
			}
			tr, err := e.hydrateTransition(ctx, ont, ot, row)
			if err != nil {
				lastErrMsg = err.Error()
				break
			}
			ev, err := e.Evaluator.Evaluate(ctx, ont, sub, principal, tr)
			if err != nil {
				// Fail closed on authorization backend unavailability — do NOT advance cursor or leak.
				lastErrMsg = err.Error()
				break
			}
			if ev == nil {
				dDropped++
				advancedID = row.id
				continue
			}

			// Fail-closed read audit BEFORE outbound delivery.
			if err := e.recordReadAudit(ctx, orgID, ont.APIName, sub, principal, ev, "EVENT_SUBSCRIPTION_PUSH"); err != nil {
				lastErrMsg = err.Error()
				break
			}

			tgt, openErr := openTarget()
			var deliverErr error
			if openErr != nil {
				deliverErr = openErr
			} else {
				deliverErr = tgt.Deliver(ctx, *ev)
			}
			if deliverErr != nil {
				if dlqErr := e.insertDLQ(ctx, orgID, ont.APIName, sub.APIName, part, sub.PrincipalID, tr, deliverErr.Error()); dlqErr != nil {
					lastErrMsg = dlqErr.Error()
					break
				}
				dDLQ++
				lastErrMsg = deliverErr.Error()
				advancedID = row.id
				continue
			}

			dDelivered++
			advancedID = row.id
		}

		if err := e.advancePartitionCursor(ctx, orgID, ont.APIName, sub.APIName, part, owner, advancedID, dDelivered, dDropped, dDLQ, lastErrMsg); err != nil {
			return res, err
		}
		res.Delivered += dDelivered
		res.Dropped += dDropped
		res.DeadLet += dDLQ
	}
	return res, nil
}

// resolvePrincipal returns the account that sub reads as, if it is active and granted to ont.
func (e *Engine) resolvePrincipal(ctx context.Context, ont *spec.CompiledOntology, sub *spec.EventSubscription) (*serviceprincipal.Profile, error) {
	if e.Principals == nil {
		return nil, errors.New("event subscription service principal resolver is not configured")
	}
	return e.Principals.ResolveGranted(ctx, ont.APIName, sub.PrincipalID)
}

func (e *Engine) hydrateTransition(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, row outboxRow) (RawObjectTransition, error) {
	tr := RawObjectTransition{
		OutboxID:       row.id,
		Ontology:       ont.APIName,
		ObjectType:     ot.APIName,
		PK:             row.pk,
		Op:             string(row.payload.Op),
		Source:         row.payload.Source,
		ActionRID:      row.payload.ActionRID,
		Before:         row.payload.Before,
		After:          row.payload.After,
		BeforeMarkings: row.payload.BeforeMarkings,
		AfterMarkings:  row.payload.AfterMarkings,
		OccurredAt:     row.createdAt.UTC(),
	}
	// Backwards-compatible fallback for older outbox rows lacking embedded After state.
	if tr.After == nil && row.payload.Op != objstore.OpDelete && e.Pool != nil {
		objs, err := objstore.New(e.Pool).GetMany(ctx, ont, []objstore.ObjectRef{{Type: ot.APIName, PK: row.pk}})
		if err != nil {
			return tr, err
		}
		if o := objs[objstore.ObjectRef{Type: ot.APIName, PK: row.pk}]; o != nil {
			tr.After = o.Props
			if len(tr.AfterMarkings) == 0 {
				tr.AfterMarkings = o.Markings
			}
		}
	}
	return tr, nil
}

func (e *Engine) recordReadAudit(ctx context.Context, orgID, ontology string, sub *spec.EventSubscription,
	principal *serviceprincipal.Profile, ev *DeliveredEvent, operation string) error {
	if e.ReadAudit == nil {
		return errors.New("fail-closed read audit store is not configured for event_subscription delivery")
	}
	roles := []string(nil)
	actorID := sub.PrincipalID
	if principal != nil {
		roles = principal.Roles
		if principal.Username != "" {
			actorID = principal.Username
		}
	}
	_, err := e.ReadAudit.RecordRead(ctx, audit.ReadAuditEvent{
		OrgID:          orgID,
		Ontology:       ontology,
		Channel:        "event_subscription",
		Operation:      operation,
		Actor:          actorID,
		ActorRoles:     roles,
		ObjectType:     ev.ObjectType,
		ObjectPK:       ev.PK,
		ReturnedCount:  1,
		SamplePKs:      []string{ev.PK},
		RedactedFields: ev.Redacted,
		PurposeID:      sub.Purpose,
		Outcome:        "ALLOWED",
		Metadata: map[string]any{
			"subscription": sub.APIName,
			"eventType":    ev.EventType,
			"outboxId":     ev.OutboxID,
			"deliveryId":   ev.DeliveryID,
		},
	})
	return err
}

func (e *Engine) acquirePartitionCursor(ctx context.Context, orgID, ontology, subName string, part int, owner string, leaseUntil time.Time) (int64, bool, error) {
	var lastID int64
	acquired := false
	err := tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
INSERT INTO edits.event_subscription_cursor
  (org_id, ontology, subscription_name, partition_id, last_outbox_id, lease_owner, lease_until, updated_at)
VALUES ($1, $2, $3, $4, 0, $5, $6, now())
ON CONFLICT (org_id, ontology, subscription_name, partition_id) DO UPDATE
SET lease_owner = EXCLUDED.lease_owner,
    lease_until = EXCLUDED.lease_until,
    updated_at  = now()
WHERE edits.event_subscription_cursor.lease_until IS NULL
   OR edits.event_subscription_cursor.lease_until < now()
   OR edits.event_subscription_cursor.lease_owner = EXCLUDED.lease_owner
RETURNING last_outbox_id`, orgID, ontology, subName, part, owner, leaseUntil).Scan(&lastID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		acquired = true
		return nil
	})
	return lastID, acquired, err
}

func (e *Engine) advancePartitionCursor(ctx context.Context, orgID, ontology, subName string, part int, owner string,
	lastID, dDelivered, dDropped, dDLQ int64, lastErr string) error {
	return tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE edits.event_subscription_cursor
SET last_outbox_id  = GREATEST(last_outbox_id, $5),
    delivered_count = delivered_count + $6,
    dropped_count   = dropped_count + $7,
    dlq_count       = dlq_count + $8,
    last_error      = $9,
    lease_until     = now() + interval '1 second',
    updated_at      = now()
WHERE org_id = $1 AND ontology = $2 AND subscription_name = $3 AND partition_id = $4 AND lease_owner = $10`,
			orgID, ontology, subName, part, lastID, dDelivered, dDropped, dDLQ, lastErr, owner)
		return err
	})
}

func (e *Engine) recordCursorError(ctx context.Context, orgID, ontology, subName string, part int, owner, errMsg string) error {
	return tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE edits.event_subscription_cursor
SET last_error = $6, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND subscription_name = $3 AND partition_id = $4 AND lease_owner = $5`,
			orgID, ontology, subName, part, owner, errMsg)
		return err
	})
}

func (e *Engine) readOutboxBatch(ctx context.Context, orgID, ontology string, apiNames []string, afterID int64, limit int) ([]outboxRow, error) {
	var out []outboxRow
	err := tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, aggregate, aggregate_id, payload, created_at
FROM edits.outbox
WHERE org_id = $1 AND ontology = $2 AND event_type = 'ObjectEdited' AND aggregate = ANY($3::text[]) AND id > $4
ORDER BY id ASC
LIMIT $5`, orgID, ontology, apiNames, afterID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r outboxRow
			var raw []byte
			if err := rows.Scan(&r.id, &r.aggregate, &r.pk, &raw, &r.createdAt); err != nil {
				return err
			}
			_ = exactjson.Unmarshal(raw, &r.payload)
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (e *Engine) insertDLQ(ctx context.Context, orgID, ontology, subName string, part int, principalID string, tr RawObjectTransition, lastErr string) error {
	raw, err := json.Marshal(tr)
	if err != nil {
		return err
	}
	return tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO edits.event_subscription_dlq
  (org_id, ontology, subscription_name, partition_id, outbox_id, object_type, pk, principal_id, raw_event, attempts, status, last_error)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, 1, $10, $11)`,
			orgID, ontology, subName, part, tr.OutboxID, tr.ObjectType, tr.PK, principalID, string(raw), DLQStatusPending, lastErr)
		return err
	})
}

// ReplayDLQ re-evaluates one DLQ row against the subscription's service principal's LIVE permissions
// at replay time. If permissions were revoked or the event is no longer visible/matched, it marks
// the entry DROPPED_UNAUTHORIZED without pushing externally. While the principal is not granted to ont, the entry
// stays PENDING.
func (e *Engine) ReplayDLQ(ctx context.Context, ont *spec.CompiledOntology, id int64) (*DLQEntry, error) {
	if e == nil || e.Pool == nil || ont == nil {
		return nil, errors.New("eventsub engine not configured")
	}
	orgID := tenant.OrgFrom(ctx)
	entry, rawEvent, err := loadDLQWithRaw(ctx, e.Pool, orgID, ont.APIName, id)
	if err != nil {
		return nil, err
	}
	if entry.Status == DLQStatusReplayed || entry.Status == DLQStatusDiscarded || entry.Status == DLQStatusDroppedUnauthorized {
		return entry, nil
	}
	return e.executeReplay(ctx, ont, orgID, entry, rawEvent)
}

// ProcessRequestedReplays picks up DLQ entries marked REPLAY_REQUESTED by OMS and executes replay-time re-authorization.
func (e *Engine) ProcessRequestedReplays(ctx context.Context, ont *spec.CompiledOntology) (int, error) {
	if e == nil || e.Pool == nil || ont == nil {
		return 0, nil
	}
	orgID := tenant.OrgFrom(ctx)
	type item struct {
		entry DLQEntry
		raw   []byte
	}
	var items []item
	err := tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, subscription_name, partition_id, outbox_id, object_type, pk, principal_id,
       raw_event, attempts, status, last_error, created_at, updated_at, replayed_at
FROM edits.event_subscription_dlq
WHERE org_id = $1 AND ontology = $2 AND status = $3
ORDER BY id ASC
LIMIT 50`, orgID, ont.APIName, DLQStatusReplayRequested)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.entry.ID, &it.entry.OrgID, &it.entry.Ontology, &it.entry.SubscriptionName,
				&it.entry.PartitionID, &it.entry.OutboxID, &it.entry.ObjectType, &it.entry.PK, &it.entry.PrincipalID,
				&it.raw, &it.entry.Attempts, &it.entry.Status, &it.entry.LastError,
				&it.entry.CreatedAt, &it.entry.UpdatedAt, &it.entry.ReplayedAt); err != nil {
				return err
			}
			items = append(items, it)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}
	processed := 0
	for i := range items {
		if _, err := e.executeReplay(ctx, ont, orgID, &items[i].entry, items[i].raw); err == nil {
			processed++
		}
	}
	return processed, nil
}

func (e *Engine) executeReplay(ctx context.Context, ont *spec.CompiledOntology, orgID string, entry *DLQEntry, rawEvent []byte) (*DLQEntry, error) {
	sub := ont.EventSubscriptions[entry.SubscriptionName]
	if sub == nil || !sub.Enabled {
		return updateDLQOutcome(ctx, e.Pool, orgID, ont.APIName, entry.ID, DLQStatusDroppedUnauthorized,
			"subscription removed or disabled at replay time", true)
	}
	var tr RawObjectTransition
	if err := exactjson.Unmarshal(rawEvent, &tr); err != nil {
		return updateDLQOutcome(ctx, e.Pool, orgID, ont.APIName, entry.ID, DLQStatusPending,
			fmt.Sprintf("invalid stored raw_event: %v", err), false)
	}

	principal, err := e.resolvePrincipal(ctx, ont, sub)
	switch {
	case errors.Is(err, serviceprincipal.ErrNotActive):
		return updateDLQOutcome(ctx, e.Pool, orgID, ont.APIName, entry.ID, DLQStatusDroppedUnauthorized,
			fmt.Sprintf("dropped on replay: %v", err), true)
	case errors.Is(err, serviceprincipal.ErrNotGranted):
		return updateDLQOutcome(ctx, e.Pool, orgID, ont.APIName, entry.ID, DLQStatusPending,
			fmt.Sprintf("not replayed: %v", err), false)
	case err != nil:
		return updateDLQOutcome(ctx, e.Pool, orgID, ont.APIName, entry.ID, DLQStatusPending,
			fmt.Sprintf("IAM resolution unavailable: %v", err), false)
	}

	ev, err := e.Evaluator.Evaluate(ctx, ont, sub, principal, tr)
	if err != nil {
		return updateDLQOutcome(ctx, e.Pool, orgID, ont.APIName, entry.ID, DLQStatusPending,
			fmt.Sprintf("authorization check unavailable: %v", err), false)
	}
	if ev == nil {
		return updateDLQOutcome(ctx, e.Pool, orgID, ont.APIName, entry.ID, DLQStatusDroppedUnauthorized,
			"dropped on replay: service principal no longer authorized or filter no longer matched", true)
	}

	if err := e.recordReadAudit(ctx, orgID, ont.APIName, sub, principal, ev, "EVENT_SUBSCRIPTION_REPLAY"); err != nil {
		return updateDLQOutcome(ctx, e.Pool, orgID, ont.APIName, entry.ID, DLQStatusPending,
			fmt.Sprintf("fail-closed read audit failed: %v", err), false)
	}

	if e.Targets == nil {
		return updateDLQOutcome(ctx, e.Pool, orgID, ont.APIName, entry.ID, DLQStatusPending,
			"target opener unavailable", false)
	}
	tgt, err := e.Targets.Open(ctx, ont, sub)
	if err != nil {
		return updateDLQOutcome(ctx, e.Pool, orgID, ont.APIName, entry.ID, DLQStatusPending, err.Error(), false)
	}
	defer tgt.Close()
	if err := tgt.Deliver(ctx, *ev); err != nil {
		return updateDLQOutcome(ctx, e.Pool, orgID, ont.APIName, entry.ID, DLQStatusPending, err.Error(), false)
	}
	return updateDLQOutcome(ctx, e.Pool, orgID, ont.APIName, entry.ID, DLQStatusReplayed, "", true)
}

func loadDLQWithRaw(ctx context.Context, pool *pgxpool.Pool, orgID, ontology string, id int64) (*DLQEntry, []byte, error) {
	var e DLQEntry
	var raw []byte
	err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT id, org_id, ontology, subscription_name, partition_id, outbox_id, object_type, pk, principal_id,
       raw_event, attempts, status, last_error, created_at, updated_at, replayed_at
FROM edits.event_subscription_dlq
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id).Scan(
			&e.ID, &e.OrgID, &e.Ontology, &e.SubscriptionName, &e.PartitionID, &e.OutboxID, &e.ObjectType, &e.PK,
			&e.PrincipalID, &raw, &e.Attempts, &e.Status, &e.LastError, &e.CreatedAt, &e.UpdatedAt, &e.ReplayedAt)
	})
	if err != nil {
		return nil, nil, err
	}
	return &e, raw, nil
}

func updateDLQOutcome(ctx context.Context, pool *pgxpool.Pool, orgID, ontology string, id int64, status, lastErr string, setReplayed bool) (*DLQEntry, error) {
	var out DLQEntry
	err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		var replayedExpr = "replayed_at"
		if setReplayed {
			replayedExpr = "now()"
		}
		return tx.QueryRow(ctx, `
UPDATE edits.event_subscription_dlq
SET status = $4,
    last_error = $5,
    attempts = attempts + 1,
    replayed_at = `+replayedExpr+`,
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING id, org_id, ontology, subscription_name, partition_id, outbox_id, object_type, pk, principal_id,
          attempts, status, last_error, created_at, updated_at, replayed_at`,
			orgID, ontology, id, status, lastErr).Scan(
			&out.ID, &out.OrgID, &out.Ontology, &out.SubscriptionName, &out.PartitionID, &out.OutboxID,
			&out.ObjectType, &out.PK, &out.PrincipalID, &out.Attempts, &out.Status, &out.LastError,
			&out.CreatedAt, &out.UpdatedAt, &out.ReplayedAt)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ---------- Standalone OMS Read / Control-Plane Helpers (zero OpenFGA credentials needed) ----------

// ListSubscriptionStatuses combines declared eventSubscriptions on ont with cursor lag and DLQ counts.
func ListSubscriptionStatuses(ctx context.Context, pool *pgxpool.Pool, ont *spec.CompiledOntology) ([]SubscriptionStatus, error) {
	if ont == nil {
		return []SubscriptionStatus{}, nil
	}
	orgID := tenant.OrgFrom(ctx)
	latestByAgg := map[string]int64{}
	cursorsBySub := map[string][]SubscriptionPartitionCursor{}
	streamCursorsBySub := map[string][]ConsumerCursor{}
	pendingDLQBySub := map[string]int64{}

	if pool != nil {
		err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
			arows, err := tx.Query(ctx, `
SELECT aggregate, COALESCE(MAX(id), 0)
FROM edits.outbox
WHERE org_id = $1 AND ontology = $2 AND event_type = 'ObjectEdited'
GROUP BY aggregate`, orgID, ont.APIName)
			if err != nil {
				return err
			}
			for arows.Next() {
				var agg string
				var maxID int64
				if err := arows.Scan(&agg, &maxID); err != nil {
					arows.Close()
					return err
				}
				latestByAgg[agg] = maxID
			}
			arows.Close()
			if err := arows.Err(); err != nil {
				return err
			}

			rows, err := tx.Query(ctx, `
SELECT subscription_name, partition_id, last_outbox_id, delivered_count, dropped_count, dlq_count, last_error, updated_at
FROM edits.event_subscription_cursor
WHERE org_id = $1 AND ontology = $2
ORDER BY subscription_name, partition_id`, orgID, ont.APIName)
			if err != nil {
				return err
			}
			for rows.Next() {
				var subName string
				var c SubscriptionPartitionCursor
				if err := rows.Scan(&subName, &c.PartitionID, &c.LastOutboxID, &c.DeliveredCount, &c.DroppedCount, &c.DLQCount, &c.LastError, &c.UpdatedAt); err != nil {
					rows.Close()
					return err
				}
				cursorsBySub[subName] = append(cursorsBySub[subName], c)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}

			drows, err := tx.Query(ctx, `
SELECT subscription_name, count(*)
FROM edits.event_subscription_dlq
WHERE org_id = $1 AND ontology = $2 AND status IN ('PENDING', 'REPLAY_REQUESTED')
GROUP BY subscription_name`, orgID, ont.APIName)
			if err != nil {
				return err
			}
			for drows.Next() {
				var subName string
				var cnt int64
				if err := drows.Scan(&subName, &cnt); err != nil {
					drows.Close()
					return err
				}
				pendingDLQBySub[subName] = cnt
			}
			drows.Close()
			if err := drows.Err(); err != nil {
				return err
			}

			srows, err := tx.Query(ctx, `
SELECT org_id, ontology, subscription_name, consumer_group, last_outbox_id, acked_by, delivered_count, updated_at
FROM eventsub.consumer_cursor
WHERE org_id = $1 AND ontology = $2
ORDER BY subscription_name, consumer_group`, orgID, ont.APIName)
			if err != nil {
				return err
			}
			for srows.Next() {
				var cc ConsumerCursor
				if err := srows.Scan(&cc.OrgID, &cc.Ontology, &cc.SubscriptionName, &cc.ConsumerGroup,
					&cc.LastOutboxID, &cc.AckedBy, &cc.DeliveredCount, &cc.UpdatedAt); err != nil {
					srows.Close()
					return err
				}
				streamCursorsBySub[cc.SubscriptionName] = append(streamCursorsBySub[cc.SubscriptionName], cc)
			}
			srows.Close()
			return srows.Err()
		})
		if err != nil {
			return nil, err
		}
	}

	names := make([]string, 0, len(ont.EventSubscriptions))
	for k := range ont.EventSubscriptions {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]SubscriptionStatus, 0, len(names))
	for _, name := range names {
		sub := ont.EventSubscriptions[name]
		if sub == nil {
			continue
		}
		targetKind, targetRef := "webhook", sub.Target.Webhook
		if sub.Target.Kafka != nil {
			targetKind = "kafka"
			targetRef = sub.Target.Kafka.Connector + "/" + sub.Target.Kafka.Topic
		} else if sub.Target.Stream != nil {
			targetKind = "stream"
			targetRef = fmt.Sprintf("/api/v1/ontologies/%s/event-subscriptions/%s/stream", ont.APIName, sub.APIName)
		}
		cursors := cursorsBySub[name]
		var minOutbox, delivered, dropped int64
		var lastErr string
		if targetKind == "stream" {
			for i, sc := range streamCursorsBySub[name] {
				if i == 0 || sc.LastOutboxID < minOutbox {
					minOutbox = sc.LastOutboxID
				}
				delivered += sc.DeliveredCount
			}
		} else {
			for i, c := range cursors {
				if i == 0 || c.LastOutboxID < minOutbox {
					minOutbox = c.LastOutboxID
				}
				delivered += c.DeliveredCount
				dropped += c.DroppedCount
				if c.LastError != "" {
					lastErr = c.LastError
				}
			}
		}
		var subLatest int64
		if ot := ont.ObjectTypes[sub.ObjectType]; ot != nil {
			for _, alias := range ot.AllAPINames() {
				if latestByAgg[alias] > subLatest {
					subLatest = latestByAgg[alias]
				}
			}
		} else {
			subLatest = latestByAgg[sub.ObjectType]
		}
		lag := subLatest - minOutbox
		if lag < 0 {
			lag = 0
		}
		out = append(out, SubscriptionStatus{
			APIName:        sub.APIName,
			DisplayName:    sub.DisplayName,
			Description:    sub.Description,
			Enabled:        sub.Enabled,
			ObjectType:     sub.ObjectType,
			PrincipalID:    sub.PrincipalID,
			Events:         append([]string(nil), sub.Events...),
			TargetKind:     targetKind,
			TargetRef:      targetRef,
			Partitions:     sub.Partitions,
			LastOutboxID:   minOutbox,
			LatestOutboxID: subLatest,
			Lag:            lag,
			DeliveredCount: delivered,
			DroppedCount:   dropped,
			PendingDLQ:     pendingDLQBySub[name],
			LastError:      lastErr,
			Cursors:        cursors,
		})
	}
	return out, nil
}

// MaxOutboxID returns the highest ObjectEdited edits.outbox.id for the current organization and ontology.
func MaxOutboxID(ctx context.Context, pool *pgxpool.Pool, ontology string) (int64, error) {
	if pool == nil {
		return 0, nil
	}
	var maxID int64
	err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT COALESCE(MAX(id), 0) FROM edits.outbox WHERE org_id = $1 AND ontology = $2 AND event_type = 'ObjectEdited'`,
			tenant.OrgFrom(ctx), ontology).Scan(&maxID)
	})
	return maxID, err
}

// NotifyWake emits a PostgreSQL NOTIFY onto_event_sub_wake so automate-service wakes immediately.
func NotifyWake(ctx context.Context, pool *pgxpool.Pool, ontology string) error {
	if pool == nil {
		return nil
	}
	return tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, WakeNotifyChannel, tenant.OrgFrom(ctx)+":"+ontology)
		return err
	})
}

// ListDLQ lists event subscription dead-letter entries for the current organization and ontology.
func ListDLQ(ctx context.Context, pool *pgxpool.Pool, ontology, status string, limit int) ([]DLQEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	status = strings.ToUpper(strings.TrimSpace(status))
	out := make([]DLQEntry, 0)
	err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		var rows pgx.Rows
		var err error
		if status != "" {
			rows, err = tx.Query(ctx, `
SELECT id, org_id, ontology, subscription_name, partition_id, outbox_id, object_type, pk, principal_id,
       attempts, status, last_error, created_at, updated_at, replayed_at
FROM edits.event_subscription_dlq
WHERE org_id = $1 AND ontology = $2 AND status = $3
ORDER BY created_at DESC, id DESC
LIMIT $4`, orgID, ontology, status, limit)
		} else {
			rows, err = tx.Query(ctx, `
SELECT id, org_id, ontology, subscription_name, partition_id, outbox_id, object_type, pk, principal_id,
       attempts, status, last_error, created_at, updated_at, replayed_at
FROM edits.event_subscription_dlq
WHERE org_id = $1 AND ontology = $2
ORDER BY created_at DESC, id DESC
LIMIT $3`, orgID, ontology, limit)
		}
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it DLQEntry
			if err := rows.Scan(&it.ID, &it.OrgID, &it.Ontology, &it.SubscriptionName, &it.PartitionID,
				&it.OutboxID, &it.ObjectType, &it.PK, &it.PrincipalID, &it.Attempts, &it.Status,
				&it.LastError, &it.CreatedAt, &it.UpdatedAt, &it.ReplayedAt); err != nil {
				return err
			}
			out = append(out, it)
		}
		return rows.Err()
	})
	return out, err
}

// GetDLQ reads a single DLQ row by ID (returns pgx.ErrNoRows if absent).
func GetDLQ(ctx context.Context, pool *pgxpool.Pool, ontology string, id int64) (*DLQEntry, error) {
	var it DLQEntry
	err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT id, org_id, ontology, subscription_name, partition_id, outbox_id, object_type, pk, principal_id,
       attempts, status, last_error, created_at, updated_at, replayed_at
FROM edits.event_subscription_dlq
WHERE org_id = $1 AND ontology = $2 AND id = $3`, tenant.OrgFrom(ctx), ontology, id).Scan(
			&it.ID, &it.OrgID, &it.Ontology, &it.SubscriptionName, &it.PartitionID, &it.OutboxID,
			&it.ObjectType, &it.PK, &it.PrincipalID, &it.Attempts, &it.Status, &it.LastError,
			&it.CreatedAt, &it.UpdatedAt, &it.ReplayedAt)
	})
	if err != nil {
		return nil, err
	}
	return &it, nil
}

// RequestReplayDLQ marks a PENDING DLQ entry as REPLAY_REQUESTED and emits pg_notify(onto_event_sub_wake).
func RequestReplayDLQ(ctx context.Context, pool *pgxpool.Pool, ontology string, id int64) (*DLQEntry, error) {
	orgID := tenant.OrgFrom(ctx)
	var it DLQEntry
	err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
UPDATE edits.event_subscription_dlq
SET status = CASE WHEN status = 'PENDING' THEN 'REPLAY_REQUESTED' ELSE status END,
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING id, org_id, ontology, subscription_name, partition_id, outbox_id, object_type, pk, principal_id,
          attempts, status, last_error, created_at, updated_at, replayed_at`, orgID, ontology, id).Scan(
			&it.ID, &it.OrgID, &it.Ontology, &it.SubscriptionName, &it.PartitionID, &it.OutboxID,
			&it.ObjectType, &it.PK, &it.PrincipalID, &it.Attempts, &it.Status, &it.LastError,
			&it.CreatedAt, &it.UpdatedAt, &it.ReplayedAt)
		if err != nil {
			return err
		}
		_, _ = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, WakeNotifyChannel, orgID+":"+ontology)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &it, nil
}

// DiscardDLQ marks a DLQ entry as DISCARDED (returns pgx.ErrNoRows if absent).
func DiscardDLQ(ctx context.Context, pool *pgxpool.Pool, ontology string, id int64) (*DLQEntry, error) {
	var it DLQEntry
	err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
UPDATE edits.event_subscription_dlq
SET status = $4, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING id, org_id, ontology, subscription_name, partition_id, outbox_id, object_type, pk, principal_id,
          attempts, status, last_error, created_at, updated_at, replayed_at`,
			tenant.OrgFrom(ctx), ontology, id, DLQStatusDiscarded).Scan(
			&it.ID, &it.OrgID, &it.Ontology, &it.SubscriptionName, &it.PartitionID, &it.OutboxID,
			&it.ObjectType, &it.PK, &it.PrincipalID, &it.Attempts, &it.Status, &it.LastError,
			&it.CreatedAt, &it.UpdatedAt, &it.ReplayedAt)
	})
	if err != nil {
		return nil, err
	}
	return &it, nil
}

// ParseDLQID parses a positive integer DLQ ID string.
func ParseDLQID(raw string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid event subscription DLQ id %q", raw)
	}
	return id, nil
}
