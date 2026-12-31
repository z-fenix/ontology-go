package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/tenant"
)

// SubscriptionNotifyChannel is the PostgreSQL LISTEN/NOTIFY channel used to synchronize
// MCP resource subscriptions and session revocations across stateless replicas.
const SubscriptionNotifyChannel = "mcp_subscriptions"

const revokedSessionSentinelURI = "__session_revoked__"

// StoredSubscription is one persisted MCP resource subscription row.
type StoredSubscription struct {
	URI          string
	ResourceKind string // SCHEMA | OBJECT_TYPE | OBJECT
	Ontology     string
	ObjectType   string
	PK           string
	Fingerprint  string
	PrincipalID  string
	ExpiresAt    time.Time
	CreatedAt    time.Time
}

// SubscriptionChangeEvent is broadcast over PostgreSQL NOTIFY when any replica mutates
// mcp.resource_subscription or revokes an Mcp-Session-Id.
type SubscriptionChangeEvent struct {
	Kind          string `json:"kind"` // subscriptions | revoked
	OrgID         string `json:"orgId,omitempty"`
	SessionDigest string `json:"sessionDigest,omitempty"`
	Ontology      string `json:"ontology,omitempty"`
}

// SubscriptionStore persists MCP resource subscriptions and cross-replica session revocations.
// Implementations must respect the organization carried on ctx via tenant.WithOrg.
type SubscriptionStore interface {
	Subscribe(ctx context.Context, sessionDigest string, sub StoredSubscription, maxRes int) error
	Unsubscribe(ctx context.Context, sessionDigest, uri string) (bool, error)
	ClearSession(ctx context.Context, sessionDigest string) error
	RevokeSession(ctx context.Context, sessionDigest, principalID string, expiresAt time.Time) error
	IsSessionRevoked(ctx context.Context, sessionDigest string, now time.Time) (bool, error)
	ListSession(ctx context.Context, sessionDigest string, now time.Time) ([]StoredSubscription, error)
	UpdateFingerprint(ctx context.Context, sessionDigest, uri, fp string) error
}

// PGSubscriptionStore stores MCP resource subscriptions in PostgreSQL (mcp.resource_subscription)
// under strict PG 19 tenant RLS so any mcp-server replica can handle POST/GET/DELETE without stickiness.
type PGSubscriptionStore struct {
	Pool *pgxpool.Pool
}

// NewPGSubscriptionStore constructs a PostgreSQL-backed SubscriptionStore.
func NewPGSubscriptionStore(pool *pgxpool.Pool) *PGSubscriptionStore {
	if pool == nil {
		return nil
	}
	return &PGSubscriptionStore{Pool: pool}
}

func ctxWithPrincipalOrg(ctx context.Context, p auth.Principal) context.Context {
	org := strings.TrimSpace(p.OrgID)
	if org == "" {
		org = tenant.OrgFrom(ctx)
	}
	if org == "" {
		org = tenant.DefaultOrgID
	}
	return tenant.WithOrg(ctx, org)
}

func hashSessionKey(sessionKey string) string {
	sum := sha256.Sum256([]byte(sessionKey))
	return hex.EncodeToString(sum[:])
}

func resourceKindString(k resourceKind) string {
	switch k {
	case resSchema:
		return "SCHEMA"
	case resObjectType:
		return "OBJECT_TYPE"
	case resObject:
		return "OBJECT"
	default:
		return "UNKNOWN"
	}
}

func parseResourceKindString(s string) resourceKind {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "SCHEMA":
		return resSchema
	case "OBJECT_TYPE":
		return resObjectType
	case "OBJECT":
		return resObject
	default:
		return 0
	}
}

func notifySubscriptionEvent(ctx context.Context, tx pgx.Tx, evt SubscriptionChangeEvent) {
	raw, err := json.Marshal(evt)
	if err != nil {
		return
	}
	_, _ = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, SubscriptionNotifyChannel, string(raw))
}

func (p *PGSubscriptionStore) Subscribe(ctx context.Context, sessionDigest string, sub StoredSubscription, maxRes int) error {
	if maxRes <= 0 {
		maxRes = 100
	}
	orgID := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	if sub.ExpiresAt.IsZero() {
		sub.ExpiresAt = now.Add(DefaultSessionTTL)
	}
	return tenant.WithTx(ctx, p.Pool, func(tx pgx.Tx) error {
		// Evict expired rows for this session first so old subscriptions never consume quota.
		_, _ = tx.Exec(ctx, `
DELETE FROM mcp.resource_subscription
WHERE org_id = $1 AND session_digest = $2 AND expires_at < $3`, orgID, sessionDigest, now)

		var existingID string
		err := tx.QueryRow(ctx, `
SELECT id FROM mcp.resource_subscription
WHERE org_id = $1 AND session_digest = $2 AND uri = $3`, orgID, sessionDigest, sub.URI).Scan(&existingID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if existingID == "" {
			var count int
			if err := tx.QueryRow(ctx, `
SELECT count(*) FROM mcp.resource_subscription
WHERE org_id = $1 AND session_digest = $2 AND uri <> $3 AND expires_at >= $4`,
				orgID, sessionDigest, revokedSessionSentinelURI, now).Scan(&count); err != nil {
				return err
			}
			if count >= maxRes {
				return errors.New("resource subscription limit exceeded")
			}
			id := "mcpsub_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
			if _, err := tx.Exec(ctx, `
INSERT INTO mcp.resource_subscription
  (id, org_id, session_digest, principal_id, uri, resource_kind, ontology, object_type, pk, last_fingerprint, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
				id, orgID, sessionDigest, sub.PrincipalID, sub.URI, sub.ResourceKind,
				sub.Ontology, sub.ObjectType, sub.PK, sub.Fingerprint, sub.ExpiresAt.UTC()); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(ctx, `
UPDATE mcp.resource_subscription
SET resource_kind = $4,
    ontology = $5,
    object_type = $6,
    pk = $7,
    last_fingerprint = CASE WHEN $8 <> '' THEN $8 ELSE last_fingerprint END,
    expires_at = GREATEST(expires_at, $9)
WHERE org_id = $1 AND session_digest = $2 AND uri = $3`,
				orgID, sessionDigest, sub.URI, sub.ResourceKind, sub.Ontology, sub.ObjectType, sub.PK, sub.Fingerprint, sub.ExpiresAt.UTC()); err != nil {
				return err
			}
		}
		notifySubscriptionEvent(ctx, tx, SubscriptionChangeEvent{
			Kind:          "subscriptions",
			OrgID:         orgID,
			SessionDigest: sessionDigest,
			Ontology:      sub.Ontology,
		})
		return nil
	})
}

func (p *PGSubscriptionStore) Unsubscribe(ctx context.Context, sessionDigest, uri string) (bool, error) {
	orgID := tenant.OrgFrom(ctx)
	var removed bool
	err := tenant.WithTx(ctx, p.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
DELETE FROM mcp.resource_subscription
WHERE org_id = $1 AND session_digest = $2 AND uri = $3 AND uri <> $4`,
			orgID, sessionDigest, uri, revokedSessionSentinelURI)
		if err != nil {
			return err
		}
		removed = tag.RowsAffected() > 0
		if removed {
			notifySubscriptionEvent(ctx, tx, SubscriptionChangeEvent{
				Kind:          "subscriptions",
				OrgID:         orgID,
				SessionDigest: sessionDigest,
			})
		}
		return nil
	})
	return removed, err
}

func (p *PGSubscriptionStore) ClearSession(ctx context.Context, sessionDigest string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, p.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
DELETE FROM mcp.resource_subscription
WHERE org_id = $1 AND session_digest = $2 AND uri <> $3`,
			orgID, sessionDigest, revokedSessionSentinelURI)
		return err
	})
}

func (p *PGSubscriptionStore) RevokeSession(ctx context.Context, sessionDigest, principalID string, expiresAt time.Time) error {
	orgID := tenant.OrgFrom(ctx)
	if expiresAt.IsZero() {
		expiresAt = time.Now().UTC().Add(DefaultSessionTTL)
	}
	return tenant.WithTx(ctx, p.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
DELETE FROM mcp.resource_subscription
WHERE org_id = $1 AND session_digest = $2 AND uri <> $3`,
			orgID, sessionDigest, revokedSessionSentinelURI); err != nil {
			return err
		}
		id := "mcprev_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		if _, err := tx.Exec(ctx, `
INSERT INTO mcp.resource_subscription
  (id, org_id, session_digest, principal_id, uri, resource_kind, ontology, object_type, pk, last_fingerprint, expires_at)
VALUES ($1, $2, $3, $4, $5, 'REVOKED', '', '', '', '', $6)
ON CONFLICT (org_id, session_digest, uri)
DO UPDATE SET expires_at = GREATEST(mcp.resource_subscription.expires_at, EXCLUDED.expires_at)`,
			id, orgID, sessionDigest, principalID, revokedSessionSentinelURI, expiresAt.UTC()); err != nil {
			return err
		}
		notifySubscriptionEvent(ctx, tx, SubscriptionChangeEvent{
			Kind:          "revoked",
			OrgID:         orgID,
			SessionDigest: sessionDigest,
		})
		return nil
	})
}

func (p *PGSubscriptionStore) IsSessionRevoked(ctx context.Context, sessionDigest string, now time.Time) (bool, error) {
	orgID := tenant.OrgFrom(ctx)
	var revoked bool
	err := tenant.WithReadTx(ctx, p.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM mcp.resource_subscription
  WHERE org_id = $1 AND session_digest = $2 AND uri = $3 AND expires_at >= $4
)`, orgID, sessionDigest, revokedSessionSentinelURI, now.UTC()).Scan(&revoked)
	})
	return revoked, err
}

func (p *PGSubscriptionStore) ListSession(ctx context.Context, sessionDigest string, now time.Time) ([]StoredSubscription, error) {
	orgID := tenant.OrgFrom(ctx)
	var out []StoredSubscription
	err := tenant.WithReadTx(ctx, p.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT uri, resource_kind, ontology, object_type, pk, last_fingerprint, principal_id, expires_at, created_at
FROM mcp.resource_subscription
WHERE org_id = $1 AND session_digest = $2 AND uri <> $3 AND expires_at >= $4
ORDER BY uri ASC`, orgID, sessionDigest, revokedSessionSentinelURI, now.UTC())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s StoredSubscription
			if err := rows.Scan(&s.URI, &s.ResourceKind, &s.Ontology, &s.ObjectType, &s.PK,
				&s.Fingerprint, &s.PrincipalID, &s.ExpiresAt, &s.CreatedAt); err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGSubscriptionStore) UpdateFingerprint(ctx context.Context, sessionDigest, uri, fp string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, p.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE mcp.resource_subscription
SET last_fingerprint = $4
WHERE org_id = $1 AND session_digest = $2 AND uri = $3`, orgID, sessionDigest, uri, fp)
		return err
	})
}

// ListenSubscriptions LISTENs on PostgreSQL channel mcp_subscriptions and invokes dispatch
// whenever any replica subscribes, unsubscribes, or revokes an MCP session.
func ListenSubscriptions(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), dispatch func(SubscriptionChangeEvent)) {
	for ctx.Err() == nil {
		if err := listenSubscriptionsOnce(ctx, connect, dispatch); err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.WarnContext(ctx, "mcp subscription listener error, reconnecting", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func listenSubscriptionsOnce(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), dispatch func(SubscriptionChangeEvent)) error {
	conn, err := connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "LISTEN "+SubscriptionNotifyChannel); err != nil {
		return err
	}
	for ctx.Err() == nil {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var evt SubscriptionChangeEvent
		if err := json.Unmarshal([]byte(n.Payload), &evt); err != nil {
			continue
		}
		if evt.Kind != "" {
			dispatch(evt)
		}
	}
	return ctx.Err()
}
