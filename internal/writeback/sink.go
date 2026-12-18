// Package writeback consumes edits.outbox ObjectEdited events and idempotently delivers mapped
// payloads to external PostgreSQL, MySQL, Kafka, or HTTP Webhook Writeback Sinks, recording
// cursors in edits.writeback_sink_cursor and routing failed deliveries to edits.writeback_dlq.
package writeback

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// SinkCursor mirrors one row of edits.writeback_sink_cursor.
type SinkCursor struct {
	Ontology       string    `json:"ontology"`
	SinkName       string    `json:"sinkName"`
	LastOutboxID   int64     `json:"lastOutboxId"`
	DeliveredCount int64     `json:"deliveredCount"`
	FailedCount    int64     `json:"failedCount"`
	LastError      string    `json:"lastError,omitempty"`
	UpdatedAt      time.Time `json:"updatedAt"`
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

// DeliveryAdapter transmits one mapped writeback event to an external target.
type DeliveryAdapter interface {
	Deliver(ctx context.Context, ont *spec.CompiledOntology, sink *spec.WritebackSink, ev DeliveryEvent) error
}

// SinkStatusView combines a declared WritebackSink with live cursor & pending DLQ counts.
type SinkStatusView struct {
	Sink           *spec.WritebackSink `json:"sink"`
	LastOutboxID   int64               `json:"lastOutboxId"`
	DeliveredCount int64               `json:"deliveredCount"`
	FailedCount    int64               `json:"failedCount"`
	PendingDLQ     int64               `json:"pendingDlq"`
	LastError      string              `json:"lastError,omitempty"`
	UpdatedAt      *time.Time          `json:"updatedAt,omitempty"`
}

// FlushResult summarizes one on-demand or periodic writeback run across an ontology's sinks.
type FlushResult struct {
	Ontology  string `json:"ontology"`
	Processed int    `json:"processed"`
	Delivered int    `json:"delivered"`
	Failed    int    `json:"failed"`
}

// Engine drives idempotent writeback delivery and DLQ replay for an ontology.
type Engine struct {
	Pool       *pgxpool.Pool
	Store      *objstore.Store
	Adapter    DeliveryAdapter
	MaxRetries int
}

// NewEngine builds a writeback Engine backed by pool. Webhook sinks deliver within egress, the policy of the
// tenant; a nil one refuses them.
func NewEngine(pool *pgxpool.Pool, egress *secrets.EgressStore) *Engine {
	var st *objstore.Store
	if pool != nil {
		st = objstore.New(pool)
	}
	return &Engine{
		Pool:       pool,
		Store:      st,
		Adapter:    &DefaultAdapter{HTTPClient: egress.Client(10 * time.Second), PGPool: pool},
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

// ProcessOnce advances every enabled WritebackSink in ont through pending edits.outbox events.
func (e *Engine) ProcessOnce(ctx context.Context, ont *spec.CompiledOntology) (*FlushResult, error) {
	if e.Pool == nil || ont == nil {
		return &FlushResult{}, nil
	}
	res := &FlushResult{Ontology: ont.APIName}
	orgID := tenant.OrgFrom(ctx)
	adapter := e.Adapter
	if adapter == nil {
		adapter = &DefaultAdapter{PGPool: e.Pool}
	}
	maxRetries := e.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 3
	}

	sinkNames := make([]string, 0, len(ont.WritebackSinks))
	for k := range ont.WritebackSinks {
		sinkNames = append(sinkNames, k)
	}
	sort.Strings(sinkNames)

	for _, name := range sinkNames {
		sink := ont.WritebackSinks[name]
		if sink == nil || !sink.Enabled {
			continue
		}
		ot := ont.ObjectTypes[sink.ObjectType]
		cur, err := e.loadCursor(ctx, ont.APIName, sink.APIName)
		if err != nil {
			return res, err
		}
		batchLimit := sink.BatchSize
		if batchLimit <= 0 {
			batchLimit = 100
		}

		rows, err := e.Pool.Query(ctx, `
SELECT id, aggregate_id, payload, created_at
FROM edits.outbox
WHERE org_id = $1 AND ontology = $2 AND event_type = 'ObjectEdited' AND id > $3
ORDER BY id ASC
LIMIT $4`, orgID, ont.APIName, cur.LastOutboxID, batchLimit)
		if err != nil {
			return res, err
		}

		type rawEvt struct {
			id      int64
			aggID   string
			payload []byte
			created time.Time
		}
		var batch []rawEvt
		for rows.Next() {
			var re rawEvt
			if serr := rows.Scan(&re.id, &re.aggID, &re.payload, &re.created); serr != nil {
				rows.Close()
				return res, serr
			}
			batch = append(batch, re)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return res, err
		}

		for _, re := range batch {
			var payload objstore.ObjectEditedPayload
			if err := json.Unmarshal(re.payload, &payload); err != nil {
				cur.LastOutboxID = re.id
				continue
			}
			typ, pk, ok := strings.Cut(re.aggID, "/")
			if !ok || typ != sink.ObjectType {
				cur.LastOutboxID = re.id
				continue
			}
			op := strings.ToUpper(string(payload.Op))
			if !sinkAcceptsOp(sink, op) {
				cur.LastOutboxID = re.id
				continue
			}
			res.Processed++

			props := map[string]any{}
			if op != "DELETE" && e.Store != nil {
				if objs, gerr := e.Store.GetMany(ctx, ont, []objstore.ObjectRef{{Type: typ, PK: pk}}); gerr == nil {
					if obj := objs[objstore.ObjectRef{Type: typ, PK: pk}]; obj != nil {
						props = obj.Props
					}
				}
			}
			mapped := MapPayload(ot, sink, pk, props)
			ev := DeliveryEvent{
				Ontology:       ont.APIName,
				SinkName:       sink.APIName,
				OutboxID:       re.id,
				IdempotencyKey: fmt.Sprintf("%s:%s:%d", ont.APIName, sink.APIName, re.id),
				ObjectType:     typ,
				PK:             pk,
				Op:             op,
				MappedProps:    mapped,
				OccurredAt:     re.created,
			}

			var delErr error
			for attempt := 1; attempt <= maxRetries; attempt++ {
				if delErr = adapter.Deliver(ctx, ont, sink, ev); delErr == nil {
					break
				}
				if attempt < maxRetries {
					select {
					case <-ctx.Done():
						return res, ctx.Err()
					case <-time.After(time.Duration(attempt*100) * time.Millisecond):
					}
				}
			}
			cur.LastOutboxID = re.id
			if delErr != nil {
				res.Failed++
				cur.FailedCount++
				cur.LastError = delErr.Error()
				_ = e.upsertDLQ(ctx, ev, delErr.Error(), maxRetries)
			} else {
				res.Delivered++
				cur.DeliveredCount++
				cur.LastError = ""
			}
		}
		if err := e.saveCursor(ctx, cur); err != nil {
			return res, err
		}
	}
	return res, nil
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
		rows, err := e.Pool.Query(ctx, `
SELECT sink_name, last_outbox_id, delivered_count, failed_count, last_error, updated_at
FROM edits.writeback_sink_cursor
WHERE org_id = $1 AND ontology = $2`, orgID, ont.APIName)
		if err == nil {
			for rows.Next() {
				var c SinkCursor
				c.Ontology = ont.APIName
				if serr := rows.Scan(&c.SinkName, &c.LastOutboxID, &c.DeliveredCount, &c.FailedCount, &c.LastError, &c.UpdatedAt); serr == nil {
					cursors[c.SinkName] = c
				}
			}
			rows.Close()
		}
		drows, derr := e.Pool.Query(ctx, `
SELECT sink_name, COUNT(*) FROM edits.writeback_dlq
WHERE org_id = $1 AND ontology = $2 AND status = 'PENDING'
GROUP BY sink_name`, orgID, ont.APIName)
		if derr == nil {
			for drows.Next() {
				var sname string
				var cnt int64
				if serr := drows.Scan(&sname, &cnt); serr == nil {
					pendingCounts[sname] = cnt
				}
			}
			drows.Close()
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
			v.LastError = c.LastError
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
	rows, err := e.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]DLQEntry, 0)
	for rows.Next() {
		var d DLQEntry
		var rawPayload []byte
		if err := rows.Scan(&d.ID, &d.Ontology, &d.SinkName, &d.OutboxID, &d.ObjectType, &d.PK, &d.Op,
			&rawPayload, &d.ErrorMessage, &d.Attempts, &d.Status, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		if len(rawPayload) > 0 {
			_ = json.Unmarshal(rawPayload, &d.Payload)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ReplayDLQ re-attempts delivery of one dead-letter entry and updates its status atomically.
func (e *Engine) ReplayDLQ(ctx context.Context, ont *spec.CompiledOntology, id string) (*DLQEntry, error) {
	if e.Pool == nil {
		return nil, errors.New("database unavailable")
	}
	orgID := tenant.OrgFrom(ctx)
	var d DLQEntry
	var rawPayload []byte
	err := e.Pool.QueryRow(ctx, `
SELECT id, ontology, sink_name, outbox_id, object_type, pk, op, payload, error_message, attempts, status, created_at, updated_at
FROM edits.writeback_dlq
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ont.APIName, id).
		Scan(&d.ID, &d.Ontology, &d.SinkName, &d.OutboxID, &d.ObjectType, &d.PK, &d.Op,
			&rawPayload, &d.ErrorMessage, &d.Attempts, &d.Status, &d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if len(rawPayload) > 0 {
		_ = json.Unmarshal(rawPayload, &d.Payload)
	}
	sink := ont.WritebackSinks[d.SinkName]
	if sink == nil {
		return nil, fmt.Errorf("writebackSink %q not found in active ontology", d.SinkName)
	}
	adapter := e.Adapter
	if adapter == nil {
		adapter = &DefaultAdapter{PGPool: e.Pool}
	}
	ev := DeliveryEvent{
		Ontology:       d.Ontology,
		SinkName:       d.SinkName,
		OutboxID:       d.OutboxID,
		IdempotencyKey: fmt.Sprintf("%s:%s:%d", d.Ontology, d.SinkName, d.OutboxID),
		ObjectType:     d.ObjectType,
		PK:             d.PK,
		Op:             d.Op,
		MappedProps:    d.Payload,
		OccurredAt:     d.CreatedAt,
	}
	delErr := adapter.Deliver(ctx, ont, sink, ev)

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
	} else {
		d.Status = "REPLAYED"
		d.ErrorMessage = ""
		_, err = tx.Exec(ctx, `UPDATE edits.writeback_dlq SET status = 'REPLAYED', attempts = $1, error_message = '', updated_at = now() WHERE org_id = $2 AND id = $3`,
			d.Attempts, orgID, d.ID)
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &d, delErr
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
	tag, err := tx.Exec(ctx, `UPDATE edits.writeback_dlq SET status = 'DISCARDED', updated_at = now() WHERE org_id = $1 AND ontology = $2 AND id = $3`,
		orgID, ontology, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return tx.Commit(ctx)
}

func (e *Engine) loadCursor(ctx context.Context, ontology, sinkName string) (SinkCursor, error) {
	orgID := tenant.OrgFrom(ctx)
	cur := SinkCursor{Ontology: ontology, SinkName: sinkName}
	err := e.Pool.QueryRow(ctx, `
SELECT last_outbox_id, delivered_count, failed_count, last_error, updated_at
FROM edits.writeback_sink_cursor
WHERE org_id = $1 AND ontology = $2 AND sink_name = $3`, orgID, ontology, sinkName).
		Scan(&cur.LastOutboxID, &cur.DeliveredCount, &cur.FailedCount, &cur.LastError, &cur.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return cur, nil
	}
	return cur, err
}

func (e *Engine) saveCursor(ctx context.Context, cur SinkCursor) error {
	orgID := tenant.OrgFrom(ctx)
	tx, err := e.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
INSERT INTO edits.writeback_sink_cursor (org_id, ontology, sink_name, last_outbox_id, delivered_count, failed_count, last_error, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,now())
ON CONFLICT (org_id, ontology, sink_name) DO UPDATE SET
  last_outbox_id = EXCLUDED.last_outbox_id,
  delivered_count = EXCLUDED.delivered_count,
  failed_count = EXCLUDED.failed_count,
  last_error = EXCLUDED.last_error,
  updated_at = now()`,
		orgID, cur.Ontology, cur.SinkName, cur.LastOutboxID, cur.DeliveredCount, cur.FailedCount, cur.LastError)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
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
	return tx.Commit(ctx)
}

// DefaultAdapter delivers writeback events via HTTP Webhook or PostgreSQL target table.
type DefaultAdapter struct {
	HTTPClient *http.Client // applies the egress policy; webhook sinks need it
	PGPool     *pgxpool.Pool
}

// Deliver dispatches ev to either sink.Webhook (HTTP JSON with X-Onto-Idempotency-Key) or SQL targetTable.
func (a *DefaultAdapter) Deliver(ctx context.Context, ont *spec.CompiledOntology, sink *spec.WritebackSink, ev DeliveryEvent) error {
	if sink.Webhook != "" {
		wh := ont.Webhooks[sink.Webhook]
		if wh == nil {
			return fmt.Errorf("webhook %q not found", sink.Webhook)
		}
		body, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		method := wh.Method
		if method == "" {
			method = http.MethodPost
		}
		req, err := http.NewRequestWithContext(ctx, method, wh.URL, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Onto-Idempotency-Key", ev.IdempotencyKey)
		client := a.HTTPClient
		if client == nil {
			return fmt.Errorf("writeback sink %q has no HTTP client", sink.APIName)
		}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			return fmt.Errorf("webhook %s returned HTTP %d: %s", sink.Webhook, resp.StatusCode, strings.TrimSpace(string(msg)))
		}
		return nil
	}

	if sink.Connector != "" && sink.TargetTable != "" && a.PGPool != nil {
		// Execute idempotent upsert/delete against the target PostgreSQL table.
		tbl := sanitizeTableIdent(sink.TargetTable)
		ot := ont.ObjectTypes[sink.ObjectType]
		pkCol := "id"
		if ot != nil && ot.PrimaryKey != "" {
			if mapped, ok := sink.ColumnMapping[ot.PrimaryKey]; ok && mapped != "" {
				pkCol = mapped
			} else {
				pkCol = spec.ToSnake(ot.PrimaryKey)
			}
		}
		if ev.Op == "DELETE" {
			_, err := a.PGPool.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE %s = $1`, tbl, pgx.Identifier{pkCol}.Sanitize()), ev.PK)
			return err
		}
		cols := make([]string, 0, len(ev.MappedProps))
		for k := range ev.MappedProps {
			cols = append(cols, k)
		}
		sort.Strings(cols)
		if len(cols) == 0 {
			return nil
		}
		identCols := make([]string, len(cols))
		placeholders := make([]string, len(cols))
		updates := make([]string, 0, len(cols))
		args := make([]any, len(cols))
		for i, c := range cols {
			ic := pgx.Identifier{c}.Sanitize()
			identCols[i] = ic
			placeholders[i] = fmt.Sprintf("$%d", i+1)
			args[i] = ev.MappedProps[c]
			if c != pkCol {
				updates = append(updates, fmt.Sprintf("%s = EXCLUDED.%s", ic, ic))
			}
		}
		conflictClause := "DO NOTHING"
		if len(updates) > 0 {
			conflictClause = "DO UPDATE SET " + strings.Join(updates, ", ")
		}
		q := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) %s`,
			tbl, strings.Join(identCols, ", "), strings.Join(placeholders, ", "),
			pgx.Identifier{pkCol}.Sanitize(), conflictClause)
		_, err := a.PGPool.Exec(ctx, q, args...)
		return err
	}
	return fmt.Errorf("writeback sink %q has no active delivery adapter configured", sink.APIName)
}

func sanitizeTableIdent(raw string) string {
	if s, t, ok := strings.Cut(raw, "."); ok {
		return pgx.Identifier{s, t}.Sanitize()
	}
	return pgx.Identifier{raw}.Sanitize()
}

func newDLQID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "wbdlq_" + hex.EncodeToString(b[:])
}
