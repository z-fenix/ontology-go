// Package writeback sends object changes to external systems. For every sink an ontology declares it reads the
// changes of the sink's object type from edits.outbox and delivers the object's current state, at least once
// and in order, to the PostgreSQL or MySQL table, Kafka topic or webhook the sink names.
//
// A change the target rejects goes to edits.writeback_dlq, where an administrator replays or discards it. A
// target that cannot be used at all (not configured, unreachable, refused by the egress policy) holds the sink:
// nothing is skipped, and delivery goes on from the same change once the target works.
package writeback

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/outbox"
	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

// SinkCursor mirrors one row of edits.writeback_sink_cursor.
type SinkCursor struct {
	Ontology       string `json:"ontology"`
	SinkName       string `json:"sinkName"`
	LastOutboxID   int64  `json:"lastOutboxId"`
	DeliveredCount int64  `json:"deliveredCount"`
	FailedCount    int64  `json:"failedCount"`
	LastError      string `json:"lastError,omitempty"`
	// StartedAt is when delivery began; nil until the first run after the sink was declared.
	StartedAt *time.Time `json:"startedAt,omitempty"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

// DLQEntry mirrors one row of edits.writeback_dlq.
type DLQEntry struct {
	ID           string         `json:"id"`
	Ontology     string         `json:"ontology"`
	SinkName     string         `json:"sinkName"`
	OutboxID     int64          `json:"outboxId"`
	ObjectType   string         `json:"objectType"`
	PK           string         `json:"pk"`
	Op           string         `json:"op"`
	Payload      map[string]any `json:"payload"`
	ErrorMessage string         `json:"errorMessage"`
	Attempts     int            `json:"attempts"`
	Status       string         `json:"status"` // PENDING | REPLAYED | DISCARDED
	CreatedAt    time.Time      `json:"createdAt"`
	UpdatedAt    time.Time      `json:"updatedAt"`
}

// DeliveryEvent is the normalized outbox event handed to a DeliveryAdapter.
type DeliveryEvent struct {
	Ontology       string         `json:"ontology"`
	SinkName       string         `json:"sinkName"`
	OutboxID       int64          `json:"outboxId"`
	IdempotencyKey string         `json:"idempotencyKey"`
	ObjectType     string         `json:"objectType"`
	PK             string         `json:"pk"`
	Op             string         `json:"op"` // CREATE | MODIFY | DELETE
	MappedProps    map[string]any `json:"mappedProps"`
	OccurredAt     time.Time      `json:"occurredAt"`
}

// Target is an open connection to the external system of one sink.
type Target interface {
	// Deliver applies one change. Delivering the same change twice has the effect of delivering it once, or
	// carries the same idempotency key.
	Deliver(ctx context.Context, ev DeliveryEvent) error
	Close()
}

// TargetOpener connects to the system a sink names.
type TargetOpener interface {
	Open(ctx context.Context, ont *spec.CompiledOntology, sink *spec.WritebackSink) (Target, error)
}

// SinkStatusView combines a declared WritebackSink with live cursor & pending DLQ counts.
type SinkStatusView struct {
	Sink           *spec.WritebackSink `json:"sink"`
	LastOutboxID   int64               `json:"lastOutboxId"`
	DeliveredCount int64               `json:"deliveredCount"`
	FailedCount    int64               `json:"failedCount"`
	PendingDLQ     int64               `json:"pendingDlq"`
	Failing        bool                `json:"failing"` // the last delivery ended with an error
	LastError      string              `json:"lastError,omitempty"`
	StartedAt      *time.Time          `json:"startedAt,omitempty"`
	UpdatedAt      *time.Time          `json:"updatedAt,omitempty"`
}

// FlushResult summarizes one on-demand or periodic writeback run across an ontology's sinks.
type FlushResult struct {
	Ontology  string     `json:"ontology"`
	Processed int        `json:"processed"`
	Delivered int        `json:"delivered"`
	Failed    int        `json:"failed"` // rejected by the target and now in the dead-letter queue
	Held      []HeldSink `json:"held,omitempty"`
	// More reports that changes are left to deliver.
	More bool `json:"more,omitempty"`
}

// HeldSink is a sink whose target cannot be used at the moment. Its changes wait.
type HeldSink struct {
	SinkName string `json:"sinkName"`
	Reason   string `json:"reason"`
}

// Engine drives idempotent writeback delivery and DLQ replay for an ontology.
type Engine struct {
	Pool       *pgxpool.Pool
	Store      *objstore.Store
	Targets    TargetOpener
	MaxRetries int
	// SettleWait is how long a run waits for transactions that are still writing changes (default 2s).
	SettleWait time.Duration
}

// NewEngine builds a writeback Engine on the platform database pool. Deliveries stay within egress, the policy
// of the tenant (a nil one refuses them), and use the credentials secrets resolves.
func NewEngine(pool *pgxpool.Pool, egress *secrets.EgressStore, provider webhook.SecretProvider) *Engine {
	return &Engine{
		Pool:       pool,
		Store:      objstore.New(pool),
		Targets:    &Connectors{Egress: egress, Secrets: provider},
		MaxRetries: 3,
	}
}

// MapPayload projects raw object properties through sink.ColumnMapping (falling back to snake_case).
func MapPayload(ot *spec.ObjectType, sink *spec.WritebackSink, pk string, props map[string]any) map[string]any {
	out := map[string]any{}
	if len(sink.ColumnMapping) > 0 {
		for propName, col := range sink.ColumnMapping {
			if ot != nil && propName == ot.PrimaryKey {
				out[col] = pk
			} else if v, ok := props[propName]; ok {
				out[col] = v
			}
		}
		return out
	}
	for k, v := range props {
		out[spec.ToSnake(k)] = v
	}
	if ot != nil && ot.PrimaryKey != "" {
		out[spec.ToSnake(ot.PrimaryKey)] = pk
	}
	return out
}

func sinkAcceptsOp(sink *spec.WritebackSink, op string) bool {
	if len(sink.Operations) == 0 {
		return true
	}
	u := strings.ToUpper(op)
	for _, allowed := range sink.Operations {
		if strings.ToUpper(allowed) == u {
			return true
		}
	}
	return false
}

// ProcessOnce delivers the next batch of changes to every enabled sink of ont.
func (e *Engine) ProcessOnce(ctx context.Context, ont *spec.CompiledOntology) (*FlushResult, error) {
	return e.process(ctx, ont, nil)
}

// process is ProcessOnce without the sinks skip names.
func (e *Engine) process(ctx context.Context, ont *spec.CompiledOntology, skip func(sink string) bool) (*FlushResult, error) {
	res := &FlushResult{Ontology: ont.APIName}
	var sinks []*spec.WritebackSink
	for _, name := range slices.Sorted(maps.Keys(ont.WritebackSinks)) {
		if sink := ont.WritebackSinks[name]; sink.Enabled && (skip == nil || !skip(name)) {
			sinks = append(sinks, sink)
		}
	}
	if len(sinks) == 0 {
		return res, nil
	}
	tail, err := e.outboxTail(ctx, ont.APIName)
	if err != nil {
		return res, err
	}
	var pending []*spec.WritebackSink
	for _, sink := range sinks {
		cur, err := e.loadCursor(ctx, ont.APIName, sink.APIName)
		if err != nil {
			return res, err
		}
		if cur.StartedAt == nil {
			if err := e.startCursor(ctx, ont.APIName, sink.APIName, tail); err != nil {
				return res, err
			}
		} else if cur.LastOutboxID < tail {
			pending = append(pending, sink)
		}
	}
	if len(pending) == 0 {
		return res, nil
	}
	if settled, err := outbox.WaitForWriters(ctx, e.Pool, e.SettleWait); err != nil || !settled {
		return res, err
	}
	unlock, locked, err := e.lock(ctx, ont.APIName, false)
	if err != nil || !locked {
		return res, err // another process is delivering
	}
	defer unlock()
	for _, sink := range pending {
		if err := e.processSink(ctx, ont, sink, tail, res); err != nil {
			return res, fmt.Errorf("sink %s: %w", sink.APIName, err)
		}
	}
	return res, nil
}

type outboxEvent struct {
	id      int64
	pk      string
	op      string
	created time.Time
}

// processSink delivers the sink's next batch of changes up to the outbox position tail.
func (e *Engine) processSink(ctx context.Context, ont *spec.CompiledOntology, sink *spec.WritebackSink, tail int64, res *FlushResult) (err error) {
	cur, err := e.loadCursor(ctx, ont.APIName, sink.APIName)
	if err != nil || cur.LastOutboxID >= tail {
		return err
	}
	limit := sink.BatchSize
	if limit <= 0 {
		limit = 100
	}
	batch, err := e.readEvents(ctx, ont.APIName, sink.ObjectType, cur.LastOutboxID, tail, limit)
	if err != nil {
		return err
	}
	// What was delivered is recorded even when the run is cut short.
	defer func() {
		err = errors.Join(err, e.saveCursor(context.WithoutCancel(ctx), cur))
	}()

	var target Target
	defer func() {
		if target != nil {
			target.Close()
		}
	}()
	hold := func(cause error) {
		cur.LastError = cause.Error()
		res.Held = append(res.Held, HeldSink{SinkName: sink.APIName, Reason: cause.Error()})
	}
	for _, change := range batch {
		ev := DeliveryEvent{
			Ontology:       ont.APIName,
			SinkName:       sink.APIName,
			OutboxID:       change.id,
			IdempotencyKey: fmt.Sprintf("%s:%s:%d", ont.APIName, sink.APIName, change.id),
			ObjectType:     sink.ObjectType,
			PK:             change.pk,
			Op:             change.op,
			OccurredAt:     change.created,
		}
		needed := sinkAcceptsOp(sink, ev.Op)
		if needed {
			if needed, err = e.currentState(ctx, ont, sink, &ev); err != nil {
				return err
			}
		}
		if !needed {
			cur.LastOutboxID = change.id
			continue
		}
		if target == nil {
			if target, err = e.Targets.Open(ctx, ont, sink); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				_ = e.recordObjectStatus(ctx, ev, StatusRetrying, 0, err.Error())
				hold(err)
				return nil
			}
		}
		attempts, delErr := e.deliver(ctx, target, ev)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case delErr == nil:
			if err := e.recordObjectStatus(ctx, ev, StatusSynced, attempts, ""); err != nil {
				return err
			}
			res.Delivered++
			cur.DeliveredCount++
			cur.LastError = ""
		case holdsSink(delErr):
			_ = e.recordObjectStatus(ctx, ev, StatusRetrying, attempts, delErr.Error())
			hold(delErr)
			return nil
		default:
			if err := e.upsertDLQ(ctx, ev, delErr.Error(), attempts); err != nil {
				return err
			}
			res.Failed++
			cur.FailedCount++
			cur.LastError = delErr.Error()
		}
		res.Processed++
		cur.LastOutboxID = change.id
	}
	if len(batch) < limit {
		cur.LastOutboxID = tail
	} else if cur.LastOutboxID < tail {
		res.More = true
	}
	return nil
}

// deliver tries to deliver ev until it succeeds, retrying cannot help, or the attempts are used up.
func (e *Engine) deliver(ctx context.Context, target Target, ev DeliveryEvent) (attempts int, err error) {
	for {
		attempts++
		if err = target.Deliver(ctx, ev); err == nil || attempts >= max(e.MaxRetries, 1) || !retryable(err) {
			return attempts, err
		}
		_ = e.recordObjectStatus(ctx, ev, StatusRetrying, attempts, err.Error())
		select {
		case <-ctx.Done():
			return attempts, ctx.Err()
		case <-time.After(time.Duration(attempts*100) * time.Millisecond):
		}
	}
}

// currentState sets the properties of ev from the object as it is now. It reports false when a later change
// makes ev obsolete: the object was deleted since, or created again.
func (e *Engine) currentState(ctx context.Context, ont *spec.CompiledOntology, sink *spec.WritebackSink, ev *DeliveryEvent) (bool, error) {
	ref := objstore.ObjectRef{Type: ev.ObjectType, PK: ev.PK}
	found, err := e.Store.GetManyScoped(ctx, ont, []objstore.ObjectRef{ref}, nil)
	if err != nil {
		return false, err
	}
	obj := found[ref]
	if (obj == nil) != (ev.Op == string(objstore.OpDelete)) {
		return false, nil
	}
	var props map[string]any
	if obj != nil {
		props = obj.Props
	}
	ev.MappedProps = MapPayload(ont.ObjectTypes[ev.ObjectType], sink, ev.PK, props)
	return true, nil
}

// outboxTail returns the position of the ontology's latest committed change.
func (e *Engine) outboxTail(ctx context.Context, ontology string) (tail int64, err error) {
	err = tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT COALESCE(max(id), 0) FROM edits.outbox WHERE org_id = $1 AND ontology = $2`,
			tenant.OrgFrom(ctx), ontology).Scan(&tail)
	})
	return tail, err
}

func (e *Engine) readEvents(ctx context.Context, ontology, objectType string, after, upTo int64, limit int) (out []outboxEvent, err error) {
	err = tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, aggregate_id, upper(COALESCE(payload->>'op', '')), created_at
FROM edits.outbox
WHERE org_id = $1 AND ontology = $2 AND event_type = 'ObjectEdited' AND aggregate = $3 AND id > $4 AND id <= $5
ORDER BY id
LIMIT $6`, tenant.OrgFrom(ctx), ontology, objectType, after, upTo, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (ev outboxEvent, err error) {
			err = row.Scan(&ev.id, &ev.pk, &ev.op, &ev.created)
			return ev, err
		})
		return err
	})
	return out, err
}

// lock makes the caller the only one delivering the ontology's changes, so that changes of an object arrive in
// order. The lock has its own connection: it must not compete with the work it protects for the pool.
func (e *Engine) lock(ctx context.Context, ontology string, wait bool) (unlock func(), locked bool, err error) {
	conn, err := pgx.ConnectConfig(ctx, e.Pool.Config().ConnConfig)
	if err != nil {
		return nil, false, err
	}
	unlock = func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = conn.Close(ctx) // releases the lock
	}
	key := "writeback:" + tenant.OrgFrom(ctx) + ":" + ontology
	if wait {
		_, err = conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key)
		locked = err == nil
	} else {
		err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, key).Scan(&locked)
	}
	if err != nil || !locked {
		unlock()
		return nil, false, err
	}
	return unlock, true, nil
}

// ListStatus returns all declared WritebackSinks for ont merged with live cursor and DLQ counts.
func (e *Engine) ListStatus(ctx context.Context, ont *spec.CompiledOntology) ([]SinkStatusView, error) {
	if ont == nil {
		return []SinkStatusView{}, nil
	}
	orgID := tenant.OrgFrom(ctx)
	cursors := map[string]SinkCursor{}
	pendingCounts := map[string]int64{}

	if e.Pool != nil {
		err := tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `
SELECT sink_name, last_outbox_id, delivered_count, failed_count, last_error, started_at, updated_at
FROM edits.writeback_sink_cursor
WHERE org_id = $1 AND ontology = $2`, orgID, ont.APIName)
			if err != nil {
				return err
			}
			c := SinkCursor{Ontology: ont.APIName}
			if _, err := pgx.ForEachRow(rows, []any{&c.SinkName, &c.LastOutboxID, &c.DeliveredCount, &c.FailedCount, &c.LastError, &c.StartedAt, &c.UpdatedAt}, func() error {
				cursors[c.SinkName] = c
				return nil
			}); err != nil {
				return err
			}
			rows, err = tx.Query(ctx, `
SELECT sink_name, COUNT(*) FROM edits.writeback_dlq
WHERE org_id = $1 AND ontology = $2 AND status = 'PENDING'
GROUP BY sink_name`, orgID, ont.APIName)
			if err != nil {
				return err
			}
			var name string
			var n int64
			_, err = pgx.ForEachRow(rows, []any{&name, &n}, func() error {
				pendingCounts[name] = n
				return nil
			})
			return err
		})
		if err != nil {
			return nil, err
		}
	}

	names := make([]string, 0, len(ont.WritebackSinks))
	for k := range ont.WritebackSinks {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]SinkStatusView, 0, len(names))
	for _, n := range names {
		v := SinkStatusView{
			Sink:       ont.WritebackSinks[n],
			PendingDLQ: pendingCounts[n],
		}
		if c, ok := cursors[n]; ok {
			v.LastOutboxID = c.LastOutboxID
			v.DeliveredCount = c.DeliveredCount
			v.FailedCount = c.FailedCount
			v.LastError, v.Failing = c.LastError, c.LastError != ""
			v.StartedAt = c.StartedAt
			ts := c.UpdatedAt
			v.UpdatedAt = &ts
		}
		out = append(out, v)
	}
	return out, nil
}

// ListDLQ lists writeback dead-letter entries for the current tenant and ontology.
func (e *Engine) ListDLQ(ctx context.Context, ontology, status string, limit int) ([]DLQEntry, error) {
	if e.Pool == nil {
		return []DLQEntry{}, nil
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
SELECT id, ontology, sink_name, outbox_id, object_type, pk, op, payload, error_message, attempts, status, created_at, updated_at
FROM edits.writeback_dlq
WHERE org_id = $1 AND ontology = $2 AND status = $3
ORDER BY created_at DESC LIMIT $4`
		args = []any{orgID, ontology, strings.ToUpper(status), limit}
	} else {
		query = `
SELECT id, ontology, sink_name, outbox_id, object_type, pk, op, payload, error_message, attempts, status, created_at, updated_at
FROM edits.writeback_dlq
WHERE org_id = $1 AND ontology = $2
ORDER BY created_at DESC LIMIT $3`
		args = []any{orgID, ontology, limit}
	}
	out := make([]DLQEntry, 0)
	err := tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, err := scanDLQ(rows)
			if err != nil {
				return err
			}
			out = append(out, *d)
		}
		return rows.Err()
	})
	return out, err
}

func scanDLQ(row pgx.Row) (*DLQEntry, error) {
	var d DLQEntry
	var payload []byte
	if err := row.Scan(&d.ID, &d.Ontology, &d.SinkName, &d.OutboxID, &d.ObjectType, &d.PK, &d.Op,
		&payload, &d.ErrorMessage, &d.Attempts, &d.Status, &d.CreatedAt, &d.UpdatedAt); err != nil {
		return nil, err
	}
	if len(payload) > 0 {
		_ = exactjson.Unmarshal(payload, &d.Payload)
	}
	return &d, nil
}

// ReplayDLQ re-attempts delivery of one dead-letter entry and updates its status atomically.
func (e *Engine) ReplayDLQ(ctx context.Context, ont *spec.CompiledOntology, id string) (*DLQEntry, error) {
	if e.Pool == nil {
		return nil, errors.New("database unavailable")
	}
	orgID := tenant.OrgFrom(ctx)
	var d *DLQEntry
	err := tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) (err error) {
		d, err = scanDLQ(tx.QueryRow(ctx, `
SELECT id, ontology, sink_name, outbox_id, object_type, pk, op, payload, error_message, attempts, status, created_at, updated_at
FROM edits.writeback_dlq
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ont.APIName, id))
		return err
	})
	if err != nil {
		return nil, err
	}
	sink := ont.WritebackSinks[d.SinkName]
	if sink == nil {
		return nil, fmt.Errorf("writebackSink %q not found in active ontology", d.SinkName)
	}
	lockCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	unlock, _, err := e.lock(lockCtx, ont.APIName, true)
	if err != nil {
		return nil, fmt.Errorf("wait for the running delivery: %w", err)
	}
	defer unlock()

	ev := DeliveryEvent{
		Ontology:       d.Ontology,
		SinkName:       d.SinkName,
		OutboxID:       d.OutboxID,
		IdempotencyKey: fmt.Sprintf("%s:%s:%d", d.Ontology, d.SinkName, d.OutboxID),
		ObjectType:     d.ObjectType,
		PK:             d.PK,
		Op:             d.Op,
		OccurredAt:     d.CreatedAt,
	}
	// The stored payload may be older than what was delivered since, so the object's current state goes out.
	needed, err := e.currentState(ctx, ont, sink, &ev)
	if err != nil {
		return nil, err
	}
	if !needed {
		if err := e.DiscardDLQ(ctx, ont.APIName, d.ID); err != nil {
			return nil, err
		}
		d.Status, d.ErrorMessage = "DISCARDED", "a later change of the object made this one obsolete"
		return d, nil
	}
	target, delErr := e.Targets.Open(ctx, ont, sink)
	if delErr == nil {
		defer target.Close()
		_, delErr = e.deliver(ctx, target, ev)
	}

	tx, err := e.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	d.Attempts++
	if delErr != nil {
		d.ErrorMessage = delErr.Error()
		_, err = tx.Exec(ctx, `UPDATE edits.writeback_dlq SET attempts = $1, error_message = $2, updated_at = now() WHERE org_id = $3 AND id = $4`,
			d.Attempts, d.ErrorMessage, orgID, d.ID)
		if err == nil {
			err = upsertObjectStatusTx(ctx, tx, orgID, ev, StatusFailedDLQ, d.Attempts, d.ErrorMessage)
		}
	} else {
		d.Status = "REPLAYED"
		d.ErrorMessage = ""
		_, err = tx.Exec(ctx, `UPDATE edits.writeback_dlq SET status = 'REPLAYED', attempts = $1, error_message = '', updated_at = now() WHERE org_id = $2 AND id = $3`,
			d.Attempts, orgID, d.ID)
		if err == nil {
			err = upsertObjectStatusTx(ctx, tx, orgID, ev, StatusSynced, d.Attempts, "")
		}
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return d, delErr
}

// DiscardDLQ marks a dead-letter entry DISCARDED so it is no longer retried.
func (e *Engine) DiscardDLQ(ctx context.Context, ontology, id string) error {
	if e.Pool == nil {
		return errors.New("database unavailable")
	}
	orgID := tenant.OrgFrom(ctx)
	tx, err := e.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	var sinkName, objectType, pk string
	var outboxID int64
	var attempts int
	err = tx.QueryRow(ctx, `UPDATE edits.writeback_dlq SET status = 'DISCARDED', updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND id = $3
RETURNING sink_name, outbox_id, object_type, pk, attempts`,
		orgID, ontology, id).Scan(&sinkName, &outboxID, &objectType, &pk, &attempts)
	if err != nil {
		return err
	}
	if err := upsertObjectStatusTx(ctx, tx, orgID, DeliveryEvent{
		Ontology:   ontology,
		SinkName:   sinkName,
		OutboxID:   outboxID,
		ObjectType: objectType,
		PK:         pk,
	}, StatusDiscarded, attempts, ""); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (e *Engine) loadCursor(ctx context.Context, ontology, sinkName string) (SinkCursor, error) {
	cur := SinkCursor{Ontology: ontology, SinkName: sinkName}
	err := tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT last_outbox_id, delivered_count, failed_count, last_error, started_at, updated_at
FROM edits.writeback_sink_cursor
WHERE org_id = $1 AND ontology = $2 AND sink_name = $3`, tenant.OrgFrom(ctx), ontology, sinkName).
			Scan(&cur.LastOutboxID, &cur.DeliveredCount, &cur.FailedCount, &cur.LastError, &cur.StartedAt, &cur.UpdatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return cur, nil
	}
	return cur, err
}

// startCursor begins delivery of a sink after the outbox position tail.
func (e *Engine) startCursor(ctx context.Context, ontology, sinkName string, tail int64) error {
	return tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO edits.writeback_sink_cursor AS c (org_id, ontology, sink_name, last_outbox_id, started_at)
VALUES ($1,$2,$3,$4,now())
ON CONFLICT (org_id, ontology, sink_name) DO UPDATE SET
  last_outbox_id = EXCLUDED.last_outbox_id,
  started_at = now(),
  updated_at = now()
WHERE c.started_at IS NULL`, tenant.OrgFrom(ctx), ontology, sinkName, tail)
		return err
	})
}

// Backfill makes the sink deliver every recorded change again, beginning with the oldest, and returns how many
// there are. Objects are sent in their current state.
func (e *Engine) Backfill(ctx context.Context, ont *spec.CompiledOntology, sinkName string) (changes int64, err error) {
	sink := ont.WritebackSinks[sinkName]
	if sink == nil {
		return 0, pgx.ErrNoRows
	}
	lockCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	unlock, _, err := e.lock(lockCtx, ont.APIName, true)
	if err != nil {
		return 0, fmt.Errorf("wait for the running delivery: %w", err)
	}
	defer unlock()
	err = tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
INSERT INTO edits.writeback_sink_cursor (org_id, ontology, sink_name, last_outbox_id, started_at)
VALUES ($1,$2,$3,0,now())
ON CONFLICT (org_id, ontology, sink_name) DO UPDATE SET last_outbox_id = 0, started_at = now(), updated_at = now()`,
			tenant.OrgFrom(ctx), ont.APIName, sinkName); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
SELECT count(*) FROM edits.outbox
WHERE org_id = $1 AND ontology = $2 AND event_type = 'ObjectEdited' AND aggregate = $3`,
			tenant.OrgFrom(ctx), ont.APIName, sink.ObjectType).Scan(&changes)
	})
	return changes, err
}

func (e *Engine) saveCursor(ctx context.Context, cur SinkCursor) error {
	return tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE edits.writeback_sink_cursor
SET last_outbox_id = $4, delivered_count = $5, failed_count = $6, last_error = $7, updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND sink_name = $3`,
			tenant.OrgFrom(ctx), cur.Ontology, cur.SinkName, cur.LastOutboxID, cur.DeliveredCount, cur.FailedCount, cur.LastError)
		return err
	})
}

func (e *Engine) upsertDLQ(ctx context.Context, ev DeliveryEvent, errMsg string, attempts int) error {
	orgID := tenant.OrgFrom(ctx)
	raw, _ := json.Marshal(ev.MappedProps)
	tx, err := e.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
INSERT INTO edits.writeback_dlq (id, org_id, ontology, sink_name, outbox_id, object_type, pk, op, payload, error_message, attempts, status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'PENDING')
ON CONFLICT (org_id, ontology, sink_name, outbox_id) DO UPDATE SET
  payload = EXCLUDED.payload,
  error_message = EXCLUDED.error_message,
  attempts = edits.writeback_dlq.attempts + EXCLUDED.attempts,
  status = 'PENDING',
  updated_at = now()`,
		newDLQID(), orgID, ev.Ontology, ev.SinkName, ev.OutboxID, ev.ObjectType, ev.PK, ev.Op, raw, errMsg, attempts)
	if err != nil {
		return err
	}
	if err := upsertObjectStatusTx(ctx, tx, orgID, ev, StatusFailedDLQ, attempts, errMsg); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	metrics.CountWritebackDLQ(ev.SinkName)
	return nil
}

// Object writeback synchronization statuses persisted in edits.object_writeback_status.
const (
	StatusPending   = "PENDING"
	StatusSynced    = "SYNCED"
	StatusRetrying  = "RETRYING"
	StatusFailedDLQ = "FAILED_DLQ"
	StatusDiscarded = "DISCARDED"
)

func (e *Engine) recordObjectStatus(ctx context.Context, ev DeliveryEvent, status string, attempts int, lastErr string) error {
	if e.Pool == nil {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		return upsertObjectStatusTx(ctx, tx, orgID, ev, status, attempts, lastErr)
	})
}

func upsertObjectStatusTx(ctx context.Context, tx pgx.Tx, orgID string, ev DeliveryEvent, status string, attempts int, lastErr string) error {
	if status == StatusSynced {
		_, err := tx.Exec(ctx, `
INSERT INTO edits.object_writeback_status
  (org_id, ontology, object_type, pk, sink_name, status, last_outbox_id, attempts, last_error, last_delivered_at, updated_at)
VALUES ($1, $2, $3, $4, $5, 'SYNCED', $6, $7, '', now(), now())
ON CONFLICT (org_id, ontology, object_type, pk, sink_name) DO UPDATE SET
  status = 'SYNCED',
  last_outbox_id = GREATEST(edits.object_writeback_status.last_outbox_id, EXCLUDED.last_outbox_id),
  attempts = EXCLUDED.attempts,
  last_error = '',
  last_delivered_at = now(),
  updated_at = now()
WHERE edits.object_writeback_status.last_outbox_id <= EXCLUDED.last_outbox_id`,
			orgID, ev.Ontology, ev.ObjectType, ev.PK, ev.SinkName, ev.OutboxID, attempts)
		return err
	}
	_, err := tx.Exec(ctx, `
INSERT INTO edits.object_writeback_status
  (org_id, ontology, object_type, pk, sink_name, status, last_outbox_id, attempts, last_error, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now())
ON CONFLICT (org_id, ontology, object_type, pk, sink_name) DO UPDATE SET
  status = EXCLUDED.status,
  last_outbox_id = GREATEST(edits.object_writeback_status.last_outbox_id, EXCLUDED.last_outbox_id),
  attempts = EXCLUDED.attempts,
  last_error = EXCLUDED.last_error,
  updated_at = now()
WHERE edits.object_writeback_status.last_outbox_id <= EXCLUDED.last_outbox_id`,
		orgID, ev.Ontology, ev.ObjectType, ev.PK, ev.SinkName, status, ev.OutboxID, attempts, lastErr)
	return err
}

func newDLQID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "wbdlq_" + hex.EncodeToString(b[:])
}
