package automate

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// MuteWindowRecord mirrors one row of automate.mute_window.
type MuteWindowRecord struct {
	Ontology        string    `json:"ontology"`
	AutomationName  string    `json:"automationName"`
	ScopeKey        string    `json:"scopeKey"`
	MutedUntil      time.Time `json:"mutedUntil"`
	LastEventID     string    `json:"lastEventId,omitempty"`
	SuppressedCount int64     `json:"suppressedCount"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// DigestBucketItem is a sanitized, PII/secret-free summary item accumulated inside automate.digest_bucket.
type DigestBucketItem struct {
	Trigger    string    `json:"trigger"`
	ObjectType string    `json:"objectType,omitempty"`
	PK         string    `json:"pk,omitempty"`
	Cause      string    `json:"cause,omitempty"`
	RecordedAt time.Time `json:"recordedAt"`
}

// DigestBucketRecord mirrors one row of automate.digest_bucket.
type DigestBucketRecord struct {
	ID             string             `json:"id"`
	Ontology       string             `json:"ontology"`
	AutomationName string             `json:"automationName"`
	ScopeKey       string             `json:"scopeKey"`
	WindowEnd      time.Time          `json:"windowEnd"`
	Items          []DigestBucketItem `json:"items"`
	Status         string             `json:"status"` // OPEN | FLUSHING | SENT
	CreatedAt      time.Time          `json:"createdAt"`
	FlushedAt      *time.Time         `json:"flushedAt,omitempty"`
	claimedAt      time.Time          // when the flusher that has it took it
}

func automationScopeKey(at *spec.AutomationType, pk string) string {
	scope := strings.ToUpper(strings.TrimSpace(at.MuteScope))
	if scope == "AUTOMATION" || strings.TrimSpace(pk) == "" {
		return "__automation__"
	}
	return pk
}

// CheckAndRecordMuteWindow atomically enforces at.MuteWindowSeconds via automate.mute_window.
// When an active window already covers (org, ontology, automation, scopeKey) with muted_until > now,
// it increments suppressed_count and returns muted=true. Otherwise it starts a fresh mute window and returns muted=false.
func CheckAndRecordMuteWindow(
	ctx context.Context,
	pool *pgxpool.Pool,
	ontology string,
	at *spec.AutomationType,
	scopeKey, eventID string,
	now time.Time,
) (muted bool, suppressedCount int64, err error) {
	if pool == nil || at == nil || at.MuteWindowSeconds <= 0 {
		return false, 0, nil
	}
	orgID := tenant.OrgFrom(ctx)
	nextUntil := now.UTC().Add(time.Duration(at.MuteWindowSeconds) * time.Second)

	err = tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		var existingUntil time.Time
		var existingSuppressed int64
		qerr := tx.QueryRow(ctx, `
SELECT muted_until, suppressed_count
FROM automate.mute_window
WHERE org_id = $1 AND ontology = $2 AND automation_name = $3 AND scope_key = $4
FOR UPDATE`, orgID, ontology, at.APIName, scopeKey).Scan(&existingUntil, &existingSuppressed)
		if qerr == pgx.ErrNoRows {
			_, ierr := tx.Exec(ctx, `
INSERT INTO automate.mute_window (org_id, ontology, automation_name, scope_key, muted_until, last_event_id, suppressed_count, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, 0, $7)`,
				orgID, ontology, at.APIName, scopeKey, nextUntil, eventID, now.UTC())
			return ierr
		}
		if qerr != nil {
			return qerr
		}
		if existingUntil.After(now.UTC()) {
			muted = true
			suppressedCount = existingSuppressed + 1
			_, uerr := tx.Exec(ctx, `
UPDATE automate.mute_window
SET suppressed_count = suppressed_count + 1, last_event_id = $5, updated_at = $6
WHERE org_id = $1 AND ontology = $2 AND automation_name = $3 AND scope_key = $4`,
				orgID, ontology, at.APIName, scopeKey, eventID, now.UTC())
			return uerr
		}
		_, uerr := tx.Exec(ctx, `
UPDATE automate.mute_window
SET muted_until = $5, last_event_id = $6, suppressed_count = 0, updated_at = $7
WHERE org_id = $1 AND ontology = $2 AND automation_name = $3 AND scope_key = $4`,
			orgID, ontology, at.APIName, scopeKey, nextUntil, eventID, now.UTC())
		return uerr
	})
	return muted, suppressedCount, err
}

// EnqueueDigestItem appends one redacted event item to an active OPEN digest bucket (or creates a new one).
func EnqueueDigestItem(
	ctx context.Context,
	pool *pgxpool.Pool,
	ontology string,
	at *spec.AutomationType,
	scopeKey string,
	item DigestBucketItem,
	now time.Time,
) (bucketID string, err error) {
	if pool == nil || at == nil || at.DigestWindowSeconds <= 0 {
		return "", nil
	}
	orgID := tenant.OrgFrom(ctx)
	if item.RecordedAt.IsZero() {
		item.RecordedAt = now.UTC()
	}
	rawItem, err := json.Marshal([]DigestBucketItem{item})
	if err != nil {
		return "", err
	}
	err = tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		var existingID string
		qerr := tx.QueryRow(ctx, `
SELECT id
FROM automate.digest_bucket
WHERE org_id = $1 AND ontology = $2 AND automation_name = $3 AND scope_key = $4
  AND status = 'OPEN' AND window_end > $5
ORDER BY window_end ASC
LIMIT 1
FOR UPDATE`, orgID, ontology, at.APIName, scopeKey, now.UTC()).Scan(&existingID)
		if qerr == nil && existingID != "" {
			bucketID = existingID
			_, uerr := tx.Exec(ctx, `
UPDATE automate.digest_bucket
SET items_json = items_json || $2::jsonb
WHERE id = $1`, existingID, rawItem)
			return uerr
		}
		if qerr != nil && qerr != pgx.ErrNoRows {
			return qerr
		}
		bucketID = newAutoID("adig")
		windowEnd := now.UTC().Add(time.Duration(at.DigestWindowSeconds) * time.Second)
		_, ierr := tx.Exec(ctx, `
INSERT INTO automate.digest_bucket (id, org_id, ontology, automation_name, scope_key, window_end, items_json, status, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, 'OPEN', $8)`,
			bucketID, orgID, ontology, at.APIName, scopeKey, windowEnd, rawItem, now.UTC())
		return ierr
	})
	return bucketID, err
}

// digestClaimLease is how long a flusher has for a bucket before another one takes it over.
const digestClaimLease = 5 * time.Minute

// DigestFlusher polls due OPEN rows of automate.digest_bucket using FOR UPDATE SKIP LOCKED
// and emits a single consolidated redacted digest notification per closed window. A bucket whose flusher stopped is
// taken over by another one; the notification carries the bucket's ID, so nobody gets it twice.
type DigestFlusher struct {
	Store      *Store
	Ontologies OntologySource
	Notifier   StepNotifier
	Interval   time.Duration
	BatchSize  int
	Now        func() time.Time
}

func (f *DigestFlusher) now() time.Time {
	if f.Now != nil {
		return f.Now().UTC()
	}
	return time.Now().UTC()
}

// Run polls and flushes due digest buckets until ctx is cancelled.
func (f *DigestFlusher) Run(ctx context.Context) {
	interval := f.Interval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := f.FlushDueOnce(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "automate: digest flusher cycle failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// FlushDueOnce claims due digest buckets, and those left in FLUSHING, via FOR UPDATE SKIP LOCKED, emits consolidated notifications, and marks them SENT.
func (f *DigestFlusher) FlushDueOnce(ctx context.Context) (int, error) {
	if f.Store == nil || f.Store.Pool == nil || f.Ontologies == nil {
		return 0, nil
	}
	ont, err := f.Ontologies.Active(ctx)
	if err != nil {
		return 0, err
	}
	limit := f.BatchSize
	if limit <= 0 {
		limit = 25
	}
	now := f.now()
	orgID := tenant.OrgFrom(ctx)
	var claimed []DigestBucketRecord
	err = tenant.WithTx(ctx, f.Store.Pool, func(tx pgx.Tx) error {
		rows, qerr := tx.Query(ctx, `
WITH due AS (
  SELECT id
  FROM automate.digest_bucket
  WHERE org_id = $1 AND ontology = $2 AND window_end <= $3
    AND (status = 'OPEN' OR (status = 'FLUSHING' AND coalesce(claimed_at, window_end) <= $5))
  ORDER BY window_end ASC
  LIMIT $4
  FOR UPDATE SKIP LOCKED
)
UPDATE automate.digest_bucket b
SET status = 'FLUSHING', claimed_at = $3
FROM due
WHERE b.id = due.id
RETURNING b.id, b.ontology, b.automation_name, b.scope_key, b.window_end, b.items_json, b.status, b.created_at, b.flushed_at, b.claimed_at`,
			orgID, ont.APIName, now, limit, now.Add(-digestClaimLease))
		if qerr != nil {
			return qerr
		}
		claimed, qerr = pgx.CollectRows(rows, func(r pgx.CollectableRow) (rec DigestBucketRecord, err error) {
			var raw []byte
			if err := r.Scan(&rec.ID, &rec.Ontology, &rec.AutomationName, &rec.ScopeKey, &rec.WindowEnd, &raw, &rec.Status, &rec.CreatedAt, &rec.FlushedAt, &rec.claimedAt); err != nil {
				return rec, err
			}
			_ = json.Unmarshal(raw, &rec.Items)
			return rec, nil
		})
		return qerr
	})
	if err != nil || len(claimed) == 0 {
		return 0, err
	}

	flushed := 0
	for _, b := range claimed {
		at := ont.Automations[b.AutomationName]
		step := spec.AutomationNotifyStep{
			Channel:    "IN_APP",
			Recipients: []string{"ops"},
			Subject:    fmt.Sprintf("[%s] Digest: %d events", b.AutomationName, len(b.Items)),
		}
		if at != nil && at.DigestNotify != nil {
			step = *at.DigestNotify
		} else if at != nil {
			for _, ef := range at.Effects {
				if ef.Kind == "notify" && ef.Notify != nil {
					step = *ef.Notify
					break
				}
			}
		}
		samplePKs := make([]string, 0, min(len(b.Items), 10))
		for i, it := range b.Items {
			if i >= 10 {
				break
			}
			if it.PK != "" {
				samplePKs = append(samplePKs, fmt.Sprintf("%s/%s", it.ObjectType, it.PK))
			} else {
				samplePKs = append(samplePKs, it.Trigger)
			}
		}
		vars := map[string]any{
			"automation": b.AutomationName,
			"count":      len(b.Items),
			"scopeKey":   b.ScopeKey,
			"items":      strings.Join(samplePKs, ", "),
		}
		subj := step.Subject
		if subj == "" {
			subj = fmt.Sprintf("[%s] Digest (%d events)", b.AutomationName, len(b.Items))
		} else if rendered, rerr := renderOne(subj, vars); rerr == nil {
			subj = fmt.Sprint(rendered)
		}
		body := step.Body
		if body == "" {
			body = fmt.Sprintf("Aggregated %d events for %s (scope=%s): %s", len(b.Items), b.AutomationName, b.ScopeKey, strings.Join(samplePKs, ", "))
		} else if rendered, rerr := renderOne(body, vars); rerr == nil {
			body = fmt.Sprint(rendered)
		}
		if f.Notifier != nil {
			if nerr := f.Notifier.NotifyStep(ctx, ont.APIName, b.AutomationName, step, StepMessage{Subject: subj, Body: body, DedupeKey: "digest:" + b.ID}); nerr != nil {
				// Roll back bucket to OPEN so next cycle retries delivery.
				slog.WarnContext(ctx, "automate: digest not sent; it will be tried again", "bucket", b.ID, "err", nerr)
				if uerr := tenant.WithTx(ctx, f.Store.Pool, func(tx pgx.Tx) error {
					_, uerr := tx.Exec(ctx, `UPDATE automate.digest_bucket SET status = 'OPEN' WHERE id = $1 AND status = 'FLUSHING' AND claimed_at = $2`, b.ID, b.claimedAt)
					return uerr
				}); uerr != nil {
					slog.WarnContext(ctx, "automate: digest bucket stays claimed", "bucket", b.ID, "lease", digestClaimLease, "err", uerr)
				}
				continue
			}
		}
		if uerr := tenant.WithTx(ctx, f.Store.Pool, func(tx pgx.Tx) error {
			tag, uerr := tx.Exec(ctx, `UPDATE automate.digest_bucket SET status = 'SENT', flushed_at = $2 WHERE id = $1 AND status = 'FLUSHING'`, b.ID, f.now())
			if uerr != nil || tag.RowsAffected() == 0 { // recorded by whoever took the bucket over
				return uerr
			}
			if at == nil { // removed since; its history has no more use
				return nil
			}
			return insertRunHistory(ctx, tx, RunHistoryEntry{
				Ontology:       ont.APIName,
				AutomationName: b.AutomationName,
				TriggerKind:    TriggerKindOf(at),
				ActionType:     "digest",
				Status:         "SUCCEEDED",
				Summary:        fmt.Sprintf("flushed digest bucket %s (%d events)", b.ID, len(b.Items)),
			})
		}); uerr != nil {
			slog.WarnContext(ctx, "automate: sent digest not recorded; it will be looked at again", "bucket", b.ID, "err", uerr)
			continue
		}
		flushed++
	}
	return flushed, nil
}
