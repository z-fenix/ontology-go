package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

// Store persists channels, inbox items, user preferences, and outbound delivery jobs.
type Store interface {
	// Channels
	CreateChannel(ctx context.Context, ch Channel) error
	GetChannel(ctx context.Context, id string) (*Channel, error)
	ListChannels(ctx context.Context) ([]Channel, error)
	UpdateChannel(ctx context.Context, ch Channel) error
	DeleteChannel(ctx context.Context, id string) error

	// Inbox
	InsertInboxItem(ctx context.Context, item InboxItem) (created bool, err error)
	ListInbox(ctx context.Context, recipientID string, f InboxFilter) ([]InboxItem, int, error)
	MarkInboxRead(ctx context.Context, recipientID, id string) (*InboxItem, error)
	MarkAllInboxRead(ctx context.Context, recipientID string) (int64, error)

	// User Preferences
	ListPreferences(ctx context.Context, userID string) ([]UserPreference, error)
	UpsertPreferences(ctx context.Context, userID string, prefs []UserPreference) error

	// Outbound Deliveries
	EnqueueDelivery(ctx context.Context, d Delivery) (created bool, err error)
	ListDeliveries(ctx context.Context, f DeliveryFilter) ([]Delivery, error)
	ClaimPendingDeliveries(ctx context.Context, limit int, now time.Time) ([]Delivery, error)
	MarkDeliverySent(ctx context.Context, id string, sentAt time.Time) error
	ScheduleDeliveryRetry(ctx context.Context, id string, nextAttempt time.Time, lastErr string) error
	MarkDeliveryDeadLetter(ctx context.Context, id string, lastErr string) error
	RetryDeadLetter(ctx context.Context, id string) (*Delivery, error)
	CountDeadLetters(ctx context.Context) (int64, error)
}

// ============================================================================
// PostgreSQL Store (strict tenant RLS via app.current_org_id)
// ============================================================================

type PGStore struct {
	Pool *pgxpool.Pool
}

// NewPGStore returns a PostgreSQL-backed Store honoring strict tenant RLS.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{Pool: pool}
}

func (p *PGStore) withTx(ctx context.Context, readOnly bool, fn func(pgx.Tx, string) error) error {
	orgID := tenant.OrgFrom(ctx)
	opts := pgx.TxOptions{}
	if readOnly {
		opts.AccessMode = pgx.ReadOnly
	}
	tx, err := p.Pool.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	if err := fn(tx, orgID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *PGStore) CreateChannel(ctx context.Context, ch Channel) error {
	cfgRaw, err := json.Marshal(nonNilMap(ch.Config))
	if err != nil {
		return err
	}
	return p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		_, err := tx.Exec(ctx, `
INSERT INTO notify.channel (
  id, org_id, name, kind, enabled, event_types, ontology_scope, config, secret_ref,
  created_by, updated_by, created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
			ch.ID, orgID, ch.Name, ch.Kind, ch.Enabled,
			nonNilSlice(ch.EventTypes), nonNilSlice(ch.OntologyScope),
			cfgRaw, ch.SecretRef, ch.CreatedBy, ch.UpdatedBy, ch.CreatedAt, ch.UpdatedAt)
		if err != nil {
			if strings.Contains(err.Error(), "duplicate key") {
				return apperr.New(http.StatusConflict, "CHANNEL_NAME_EXISTS", "notification channel %q already exists", ch.Name)
			}
			return err
		}
		return nil
	})
}

func scanChannel(scan func(dest ...any) error) (Channel, error) {
	var ch Channel
	var cfgRaw []byte
	if err := scan(
		&ch.ID, &ch.OrgID, &ch.Name, &ch.Kind, &ch.Enabled,
		&ch.EventTypes, &ch.OntologyScope, &cfgRaw, &ch.SecretRef,
		&ch.CreatedBy, &ch.UpdatedBy, &ch.CreatedAt, &ch.UpdatedAt,
	); err != nil {
		return ch, err
	}
	ch.EventTypes = nonNilSlice(ch.EventTypes)
	ch.OntologyScope = nonNilSlice(ch.OntologyScope)
	ch.Config = map[string]any{}
	if len(cfgRaw) > 0 {
		_ = json.Unmarshal(cfgRaw, &ch.Config)
	}
	return ch, nil
}

func (p *PGStore) GetChannel(ctx context.Context, id string) (*Channel, error) {
	var ch Channel
	err := p.withTx(ctx, true, func(tx pgx.Tx, orgID string) error {
		row := tx.QueryRow(ctx, `
SELECT id, org_id, name, kind, enabled, event_types, ontology_scope, config, secret_ref,
       created_by, updated_by, created_at, updated_at
FROM notify.channel
WHERE org_id = $1 AND id = $2`, orgID, id)
		var serr error
		ch, serr = scanChannel(row.Scan)
		if errors.Is(serr, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "CHANNEL_NOT_FOUND", "notification channel %q not found", id)
		}
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &ch, nil
}

func (p *PGStore) ListChannels(ctx context.Context) ([]Channel, error) {
	out := []Channel{}
	err := p.withTx(ctx, true, func(tx pgx.Tx, orgID string) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, name, kind, enabled, event_types, ontology_scope, config, secret_ref,
       created_by, updated_by, created_at, updated_at
FROM notify.channel
WHERE org_id = $1
ORDER BY created_at DESC`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			ch, serr := scanChannel(rows.Scan)
			if serr != nil {
				return serr
			}
			out = append(out, ch)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGStore) UpdateChannel(ctx context.Context, ch Channel) error {
	cfgRaw, err := json.Marshal(nonNilMap(ch.Config))
	if err != nil {
		return err
	}
	return p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		tag, err := tx.Exec(ctx, `
UPDATE notify.channel
SET name = $3, kind = $4, enabled = $5, event_types = $6, ontology_scope = $7,
    config = $8, secret_ref = $9, updated_by = $10, updated_at = $11
WHERE org_id = $1 AND id = $2`,
			orgID, ch.ID, ch.Name, ch.Kind, ch.Enabled,
			nonNilSlice(ch.EventTypes), nonNilSlice(ch.OntologyScope),
			cfgRaw, ch.SecretRef, ch.UpdatedBy, ch.UpdatedAt)
		if err != nil {
			if strings.Contains(err.Error(), "duplicate key") {
				return apperr.New(http.StatusConflict, "CHANNEL_NAME_EXISTS", "notification channel %q already exists", ch.Name)
			}
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "CHANNEL_NOT_FOUND", "notification channel %q not found", ch.ID)
		}
		return nil
	})
}

func (p *PGStore) DeleteChannel(ctx context.Context, id string) error {
	return p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		tag, err := tx.Exec(ctx, `DELETE FROM notify.channel WHERE org_id = $1 AND id = $2`, orgID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "CHANNEL_NOT_FOUND", "notification channel %q not found", id)
		}
		return nil
	})
}

func (p *PGStore) InsertInboxItem(ctx context.Context, item InboxItem) (bool, error) {
	metaRaw, err := json.Marshal(nonNilMap(item.Metadata))
	if err != nil {
		return false, err
	}
	var created bool
	err = p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		tag, err := tx.Exec(ctx, `
INSERT INTO notify.inbox_item (
  id, org_id, recipient_id, ontology, category, severity, title, body, deep_link,
  resource_kind, resource_id, requester_id, metadata, dedupe_key, created_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
ON CONFLICT (org_id, recipient_id, dedupe_key) WHERE dedupe_key <> '' DO NOTHING`,
			item.ID, orgID, item.RecipientID, item.Ontology, item.Category, item.Severity,
			item.Title, item.Body, item.DeepLink, item.ResourceKind, item.ResourceID,
			item.RequesterID, metaRaw, item.DedupeKey, item.CreatedAt)
		if err != nil {
			return err
		}
		created = tag.RowsAffected() > 0
		if created {
			evRaw, _ := json.Marshal(StreamEvent{
				OrgID:       orgID,
				RecipientID: item.RecipientID,
				ItemID:      item.ID,
				Category:    item.Category,
				Severity:    item.Severity,
				Title:       item.Title,
				Ontology:    item.Ontology,
			})
			_, _ = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, PGNotifyChannel, string(evRaw))
		}
		return nil
	})
	return created, err
}

func scanInboxItem(scan func(dest ...any) error) (InboxItem, error) {
	var it InboxItem
	var metaRaw []byte
	if err := scan(
		&it.ID, &it.OrgID, &it.RecipientID, &it.Ontology, &it.Category, &it.Severity,
		&it.Title, &it.Body, &it.DeepLink, &it.ResourceKind, &it.ResourceID,
		&it.RequesterID, &metaRaw, &it.DedupeKey, &it.ReadAt, &it.CreatedAt,
	); err != nil {
		return it, err
	}
	it.Metadata = map[string]any{}
	if len(metaRaw) > 0 {
		_ = json.Unmarshal(metaRaw, &it.Metadata)
	}
	return it, nil
}

func (p *PGStore) ListInbox(ctx context.Context, recipientID string, f InboxFilter) ([]InboxItem, int, error) {
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	items := []InboxItem{}
	var unreadCount int
	err := p.withTx(ctx, true, func(tx pgx.Tx, orgID string) error {
		if err := tx.QueryRow(ctx, `
SELECT count(*) FROM notify.inbox_item
WHERE org_id = $1 AND recipient_id = $2 AND read_at IS NULL`,
			orgID, recipientID).Scan(&unreadCount); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT id, org_id, recipient_id, ontology, category, severity, title, body, deep_link,
       resource_kind, resource_id, requester_id, metadata, dedupe_key, read_at, created_at
FROM notify.inbox_item
WHERE org_id = $1
  AND recipient_id = $2
  AND ($3::boolean = FALSE OR read_at IS NULL)
  AND ($4 = '' OR category = $4)
  AND ($5 = '' OR ontology = $5)
ORDER BY created_at DESC
LIMIT $6`, orgID, recipientID, f.UnreadOnly, strings.TrimSpace(f.Category), strings.TrimSpace(f.Ontology), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			it, serr := scanInboxItem(rows.Scan)
			if serr != nil {
				return serr
			}
			items = append(items, it)
		}
		return rows.Err()
	})
	return items, unreadCount, err
}

func (p *PGStore) MarkInboxRead(ctx context.Context, recipientID, id string) (*InboxItem, error) {
	var it InboxItem
	err := p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		row := tx.QueryRow(ctx, `
UPDATE notify.inbox_item
SET read_at = COALESCE(read_at, now())
WHERE org_id = $1 AND recipient_id = $2 AND id = $3
RETURNING id, org_id, recipient_id, ontology, category, severity, title, body, deep_link,
          resource_kind, resource_id, requester_id, metadata, dedupe_key, read_at, created_at`,
			orgID, recipientID, id)
		var serr error
		it, serr = scanInboxItem(row.Scan)
		if errors.Is(serr, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "NOTIFICATION_NOT_FOUND", "notification %q not found", id)
		}
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &it, nil
}

func (p *PGStore) MarkAllInboxRead(ctx context.Context, recipientID string) (int64, error) {
	var updated int64
	err := p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		tag, err := tx.Exec(ctx, `
UPDATE notify.inbox_item
SET read_at = now()
WHERE org_id = $1 AND recipient_id = $2 AND read_at IS NULL`, orgID, recipientID)
		if err != nil {
			return err
		}
		updated = tag.RowsAffected()
		return nil
	})
	return updated, err
}

func (p *PGStore) ListPreferences(ctx context.Context, userID string) ([]UserPreference, error) {
	byCat := map[string]UserPreference{}
	err := p.withTx(ctx, true, func(tx pgx.Tx, orgID string) error {
		rows, err := tx.Query(ctx, `
SELECT org_id, user_id, category, in_app_enabled, email_enabled, feishu_enabled, dingtalk_enabled, wecom_enabled, webhook_enabled, updated_at
FROM notify.user_preference
WHERE org_id = $1 AND user_id = $2`, orgID, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pref UserPreference
			if err := rows.Scan(&pref.OrgID, &pref.UserID, &pref.Category,
				&pref.InAppEnabled, &pref.EmailEnabled, &pref.FeishuEnabled, &pref.DingTalkEnabled,
				&pref.WeComEnabled, &pref.WebhookEnabled, &pref.UpdatedAt); err != nil {
				return err
			}
			byCat[pref.Category] = pref
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	out := make([]UserPreference, 0, len(AllCategories))
	for _, cat := range AllCategories {
		if pref, ok := byCat[cat]; ok {
			out = append(out, pref)
		} else {
			out = append(out, DefaultPreference(orgID, userID, cat))
		}
	}
	return out, nil
}

func (p *PGStore) UpsertPreferences(ctx context.Context, userID string, prefs []UserPreference) error {
	return p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		for _, pref := range prefs {
			if !ValidCategory(pref.Category) {
				return apperr.BadRequest("INVALID_PREFERENCE", "unsupported notification category %q", pref.Category)
			}
			if _, err := tx.Exec(ctx, `
INSERT INTO notify.user_preference (
  org_id, user_id, category, in_app_enabled, email_enabled, feishu_enabled, dingtalk_enabled, wecom_enabled, webhook_enabled, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,now())
ON CONFLICT (org_id, user_id, category) DO UPDATE SET
  in_app_enabled = EXCLUDED.in_app_enabled,
  email_enabled = EXCLUDED.email_enabled,
  feishu_enabled = EXCLUDED.feishu_enabled,
  dingtalk_enabled = EXCLUDED.dingtalk_enabled,
  wecom_enabled = EXCLUDED.wecom_enabled,
  webhook_enabled = EXCLUDED.webhook_enabled,
  updated_at = now()`,
				orgID, userID, pref.Category,
				pref.InAppEnabled, pref.EmailEnabled, pref.FeishuEnabled, pref.DingTalkEnabled,
				pref.WeComEnabled, pref.WebhookEnabled); err != nil {
				return err
			}
		}
		return nil
	})
}

func (p *PGStore) EnqueueDelivery(ctx context.Context, d Delivery) (bool, error) {
	payloadRaw, err := json.Marshal(nonNilMap(d.Payload))
	if err != nil {
		return false, err
	}
	var created bool
	var inboxRef *string
	if d.InboxItemID != "" {
		inboxRef = &d.InboxItemID
	}
	err = p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		tag, err := tx.Exec(ctx, `
INSERT INTO notify.delivery (
  id, org_id, inbox_item_id, channel_id, channel_kind, recipient_id, recipient_target,
  subject, payload, status, attempts, max_attempts, next_attempt_at, last_error, dedupe_key, created_at, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
ON CONFLICT (org_id, channel_id, recipient_target, dedupe_key) WHERE dedupe_key <> '' DO NOTHING`,
			d.ID, orgID, inboxRef, d.ChannelID, d.ChannelKind, d.RecipientID, d.RecipientTarget,
			d.Subject, payloadRaw, d.Status, d.Attempts, d.MaxAttempts, d.NextAttemptAt,
			d.LastError, d.DedupeKey, d.CreatedAt, d.UpdatedAt)
		if err != nil {
			return err
		}
		created = tag.RowsAffected() > 0
		return nil
	})
	return created, err
}

func scanDelivery(scan func(dest ...any) error) (Delivery, error) {
	var d Delivery
	var inboxID *string
	var payloadRaw []byte
	if err := scan(
		&d.ID, &d.OrgID, &inboxID, &d.ChannelID, &d.ChannelKind, &d.RecipientID, &d.RecipientTarget,
		&d.Subject, &payloadRaw, &d.Status, &d.Attempts, &d.MaxAttempts, &d.NextAttemptAt,
		&d.LastError, &d.DedupeKey, &d.SentAt, &d.CreatedAt, &d.UpdatedAt,
	); err != nil {
		return d, err
	}
	if inboxID != nil {
		d.InboxItemID = *inboxID
	}
	d.Payload = map[string]any{}
	if len(payloadRaw) > 0 {
		_ = json.Unmarshal(payloadRaw, &d.Payload)
	}
	return d, nil
}

func (p *PGStore) ListDeliveries(ctx context.Context, f DeliveryFilter) ([]Delivery, error) {
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []Delivery{}
	err := p.withTx(ctx, true, func(tx pgx.Tx, orgID string) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, inbox_item_id, channel_id, channel_kind, recipient_id, recipient_target,
       subject, payload, status, attempts, max_attempts, next_attempt_at,
       last_error, dedupe_key, sent_at, created_at, updated_at
FROM notify.delivery
WHERE org_id = $1
  AND ($2 = '' OR status = $2)
  AND ($3 = '' OR channel_id = $3)
ORDER BY created_at DESC
LIMIT $4`, orgID, strings.TrimSpace(f.Status), strings.TrimSpace(f.ChannelID), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, serr := scanDelivery(rows.Scan)
			if serr != nil {
				return serr
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGStore) ClaimPendingDeliveries(ctx context.Context, limit int, now time.Time) ([]Delivery, error) {
	if limit <= 0 {
		limit = 20
	}
	out := []Delivery{}
	err := p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		rows, err := tx.Query(ctx, `
WITH claimed AS (
  SELECT id
  FROM notify.delivery
  WHERE org_id = $1
    AND status = 'PENDING'
    AND next_attempt_at <= $2
  ORDER BY next_attempt_at ASC
  LIMIT $3
  FOR UPDATE SKIP LOCKED
)
UPDATE notify.delivery d
SET status = 'SENDING', attempts = d.attempts + 1, updated_at = $2
FROM claimed
WHERE d.id = claimed.id
RETURNING d.id, d.org_id, d.inbox_item_id, d.channel_id, d.channel_kind, d.recipient_id, d.recipient_target,
          d.subject, d.payload, d.status, d.attempts, d.max_attempts, d.next_attempt_at,
          d.last_error, d.dedupe_key, d.sent_at, d.created_at, d.updated_at`, orgID, now, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d, serr := scanDelivery(rows.Scan)
			if serr != nil {
				return serr
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGStore) MarkDeliverySent(ctx context.Context, id string, sentAt time.Time) error {
	return p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		_, err := tx.Exec(ctx, `
UPDATE notify.delivery
SET status = 'SENT', sent_at = $3, last_error = '', updated_at = $3
WHERE org_id = $1 AND id = $2`, orgID, id, sentAt)
		return err
	})
}

func (p *PGStore) ScheduleDeliveryRetry(ctx context.Context, id string, nextAttempt time.Time, lastErr string) error {
	return p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		_, err := tx.Exec(ctx, `
UPDATE notify.delivery
SET status = 'PENDING', next_attempt_at = $3, last_error = $4, updated_at = now()
WHERE org_id = $1 AND id = $2`, orgID, id, nextAttempt, truncateErr(lastErr))
		return err
	})
}

func (p *PGStore) MarkDeliveryDeadLetter(ctx context.Context, id string, lastErr string) error {
	return p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		_, err := tx.Exec(ctx, `
UPDATE notify.delivery
SET status = 'DEAD_LETTER', last_error = $3, updated_at = now()
WHERE org_id = $1 AND id = $2`, orgID, id, truncateErr(lastErr))
		return err
	})
}

func (p *PGStore) RetryDeadLetter(ctx context.Context, id string) (*Delivery, error) {
	var d Delivery
	err := p.withTx(ctx, false, func(tx pgx.Tx, orgID string) error {
		row := tx.QueryRow(ctx, `
UPDATE notify.delivery
SET status = 'PENDING', attempts = 0, next_attempt_at = now(), last_error = '', updated_at = now()
WHERE org_id = $1 AND id = $2 AND status = 'DEAD_LETTER'
RETURNING id, org_id, inbox_item_id, channel_id, channel_kind, recipient_id, recipient_target,
          subject, payload, status, attempts, max_attempts, next_attempt_at,
          last_error, dedupe_key, sent_at, created_at, updated_at`, orgID, id)
		var serr error
		d, serr = scanDelivery(row.Scan)
		if errors.Is(serr, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "DELIVERY_NOT_FOUND", "dead-letter delivery %q not found", id)
		}
		return serr
	})
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (p *PGStore) CountDeadLetters(ctx context.Context) (int64, error) {
	var n int64
	err := p.withTx(ctx, true, func(tx pgx.Tx, orgID string) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM notify.delivery WHERE org_id = $1 AND status = 'DEAD_LETTER'`, orgID).Scan(&n)
	})
	return n, err
}

// ============================================================================
// In-Memory Store (for fast unit tests without PostgreSQL)
// ============================================================================

type MemStore struct {
	mu          sync.Mutex
	channels    map[string]Channel
	inbox       map[string]InboxItem
	prefs       map[string]UserPreference
	deliveries  map[string]Delivery
	inboxDedupe map[string]bool
	delivDedupe map[string]bool
}

// NewMemStore returns a thread-safe in-memory Store.
func NewMemStore() *MemStore {
	return &MemStore{
		channels:    map[string]Channel{},
		inbox:       map[string]InboxItem{},
		prefs:       map[string]UserPreference{},
		deliveries:  map[string]Delivery{},
		inboxDedupe: map[string]bool{},
		delivDedupe: map[string]bool{},
	}
}

func (m *MemStore) CreateChannel(ctx context.Context, ch Channel) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	for _, ex := range m.channels {
		if ex.OrgID == orgID && ex.Name == ch.Name {
			return apperr.New(http.StatusConflict, "CHANNEL_NAME_EXISTS", "notification channel %q already exists", ch.Name)
		}
	}
	ch.OrgID = orgID
	m.channels[orgID+"\x00"+ch.ID] = cloneChannel(ch)
	return nil
}

func (m *MemStore) GetChannel(ctx context.Context, id string) (*Channel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch, ok := m.channels[tenant.OrgFrom(ctx)+"\x00"+id]
	if !ok {
		return nil, apperr.New(http.StatusNotFound, "CHANNEL_NOT_FOUND", "notification channel %q not found", id)
	}
	cp := cloneChannel(ch)
	return &cp, nil
}

func (m *MemStore) ListChannels(ctx context.Context) ([]Channel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	var out []Channel
	for _, ch := range m.channels {
		if ch.OrgID == orgID {
			out = append(out, cloneChannel(ch))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemStore) UpdateChannel(ctx context.Context, ch Channel) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	key := orgID + "\x00" + ch.ID
	if _, ok := m.channels[key]; !ok {
		return apperr.New(http.StatusNotFound, "CHANNEL_NOT_FOUND", "notification channel %q not found", ch.ID)
	}
	for k, ex := range m.channels {
		if k != key && ex.OrgID == orgID && ex.Name == ch.Name {
			return apperr.New(http.StatusConflict, "CHANNEL_NAME_EXISTS", "notification channel %q already exists", ch.Name)
		}
	}
	ch.OrgID = orgID
	m.channels[key] = cloneChannel(ch)
	return nil
}

func (m *MemStore) DeleteChannel(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := tenant.OrgFrom(ctx) + "\x00" + id
	if _, ok := m.channels[key]; !ok {
		return apperr.New(http.StatusNotFound, "CHANNEL_NOT_FOUND", "notification channel %q not found", id)
	}
	delete(m.channels, key)
	return nil
}

func (m *MemStore) InsertInboxItem(ctx context.Context, item InboxItem) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	if item.DedupeKey != "" {
		dk := orgID + "\x00" + item.RecipientID + "\x00" + item.DedupeKey
		if m.inboxDedupe[dk] {
			return false, nil
		}
		m.inboxDedupe[dk] = true
	}
	item.OrgID = orgID
	m.inbox[orgID+"\x00"+item.ID] = item
	return true, nil
}

func (m *MemStore) ListInbox(ctx context.Context, recipientID string, f InboxFilter) ([]InboxItem, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	unread := 0
	var out []InboxItem
	for _, it := range m.inbox {
		if it.OrgID != orgID || it.RecipientID != recipientID {
			continue
		}
		if it.ReadAt == nil {
			unread++
		}
		if f.UnreadOnly && it.ReadAt != nil {
			continue
		}
		if f.Category != "" && it.Category != f.Category {
			continue
		}
		if f.Ontology != "" && it.Ontology != f.Ontology {
			continue
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, unread, nil
}

func (m *MemStore) MarkInboxRead(ctx context.Context, recipientID, id string) (*InboxItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := tenant.OrgFrom(ctx) + "\x00" + id
	it, ok := m.inbox[key]
	if !ok || it.RecipientID != recipientID {
		return nil, apperr.New(http.StatusNotFound, "NOTIFICATION_NOT_FOUND", "notification %q not found", id)
	}
	if it.ReadAt == nil {
		now := time.Now().UTC()
		it.ReadAt = &now
		m.inbox[key] = it
	}
	return &it, nil
}

func (m *MemStore) MarkAllInboxRead(ctx context.Context, recipientID string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	var count int64
	now := time.Now().UTC()
	for k, it := range m.inbox {
		if it.OrgID == orgID && it.RecipientID == recipientID && it.ReadAt == nil {
			it.ReadAt = &now
			m.inbox[k] = it
			count++
		}
	}
	return count, nil
}

func (m *MemStore) ListPreferences(ctx context.Context, userID string) ([]UserPreference, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	out := make([]UserPreference, 0, len(AllCategories))
	for _, cat := range AllCategories {
		if p, ok := m.prefs[orgID+"\x00"+userID+"\x00"+cat]; ok {
			out = append(out, p)
		} else {
			out = append(out, DefaultPreference(orgID, userID, cat))
		}
	}
	return out, nil
}

func (m *MemStore) UpsertPreferences(ctx context.Context, userID string, prefs []UserPreference) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	for _, p := range prefs {
		if !ValidCategory(p.Category) {
			return apperr.BadRequest("INVALID_PREFERENCE", "unsupported notification category %q", p.Category)
		}
		p.OrgID = orgID
		p.UserID = userID
		p.UpdatedAt = now
		m.prefs[orgID+"\x00"+userID+"\x00"+p.Category] = p
	}
	return nil
}

func (m *MemStore) EnqueueDelivery(ctx context.Context, d Delivery) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	if d.DedupeKey != "" {
		dk := orgID + "\x00" + d.ChannelID + "\x00" + d.RecipientTarget + "\x00" + d.DedupeKey
		if m.delivDedupe[dk] {
			return false, nil
		}
		m.delivDedupe[dk] = true
	}
	d.OrgID = orgID
	m.deliveries[orgID+"\x00"+d.ID] = d
	return true, nil
}

func (m *MemStore) ListDeliveries(ctx context.Context, f DeliveryFilter) ([]Delivery, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	var out []Delivery
	for _, d := range m.deliveries {
		if d.OrgID != orgID {
			continue
		}
		if f.Status != "" && d.Status != f.Status {
			continue
		}
		if f.ChannelID != "" && d.ChannelID != f.ChannelID {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemStore) ClaimPendingDeliveries(ctx context.Context, limit int, now time.Time) ([]Delivery, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	var due []Delivery
	for _, d := range m.deliveries {
		if d.OrgID == orgID && d.Status == DeliveryPending && !d.NextAttemptAt.After(now) {
			due = append(due, d)
		}
	}
	sort.Slice(due, func(i, j int) bool { return due[i].NextAttemptAt.Before(due[j].NextAttemptAt) })
	if limit > 0 && len(due) > limit {
		due = due[:limit]
	}
	for i := range due {
		due[i].Status = DeliverySending
		due[i].Attempts++
		due[i].UpdatedAt = now
		m.deliveries[orgID+"\x00"+due[i].ID] = due[i]
	}
	return due, nil
}

func (m *MemStore) MarkDeliverySent(ctx context.Context, id string, sentAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := tenant.OrgFrom(ctx) + "\x00" + id
	if d, ok := m.deliveries[key]; ok {
		d.Status = DeliverySent
		d.SentAt = &sentAt
		d.LastError = ""
		d.UpdatedAt = sentAt
		m.deliveries[key] = d
	}
	return nil
}

func (m *MemStore) ScheduleDeliveryRetry(ctx context.Context, id string, nextAttempt time.Time, lastErr string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := tenant.OrgFrom(ctx) + "\x00" + id
	if d, ok := m.deliveries[key]; ok {
		d.Status = DeliveryPending
		d.NextAttemptAt = nextAttempt
		d.LastError = truncateErr(lastErr)
		d.UpdatedAt = time.Now().UTC()
		m.deliveries[key] = d
	}
	return nil
}

func (m *MemStore) MarkDeliveryDeadLetter(ctx context.Context, id string, lastErr string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := tenant.OrgFrom(ctx) + "\x00" + id
	if d, ok := m.deliveries[key]; ok {
		d.Status = DeliveryDeadLetter
		d.LastError = truncateErr(lastErr)
		d.UpdatedAt = time.Now().UTC()
		m.deliveries[key] = d
	}
	return nil
}

func (m *MemStore) RetryDeadLetter(ctx context.Context, id string) (*Delivery, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := tenant.OrgFrom(ctx) + "\x00" + id
	d, ok := m.deliveries[key]
	if !ok || d.Status != DeliveryDeadLetter {
		return nil, apperr.New(http.StatusNotFound, "DELIVERY_NOT_FOUND", "dead-letter delivery %q not found", id)
	}
	now := time.Now().UTC()
	d.Status = DeliveryPending
	d.Attempts = 0
	d.NextAttemptAt = now
	d.LastError = ""
	d.UpdatedAt = now
	m.deliveries[key] = d
	return &d, nil
}

func (m *MemStore) CountDeadLetters(ctx context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	orgID := tenant.OrgFrom(ctx)
	var n int64
	for _, d := range m.deliveries {
		if d.OrgID == orgID && d.Status == DeliveryDeadLetter {
			n++
		}
	}
	return n, nil
}

// DefaultPreference returns the enabled-by-default preference for a category.
func DefaultPreference(orgID, userID, category string) UserPreference {
	return UserPreference{
		OrgID:           orgID,
		UserID:          userID,
		Category:        category,
		InAppEnabled:    true,
		EmailEnabled:    true,
		FeishuEnabled:   true,
		DingTalkEnabled: true,
		WeComEnabled:    true,
		WebhookEnabled:  true,
	}
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func cloneChannel(ch Channel) Channel {
	cp := ch
	cp.EventTypes = append([]string{}, ch.EventTypes...)
	cp.OntologyScope = append([]string{}, ch.OntologyScope...)
	cp.Config = map[string]any{}
	for k, v := range ch.Config {
		cp.Config[k] = v
	}
	return cp
}

func truncateErr(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 1024 {
		return s[:1024] + "..."
	}
	return s
}
