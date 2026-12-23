package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/tenant"
)

// ComputeCheckpointHashWithAlg computes the deterministic SHA-256 or SM3 chain link for iam.checkpoint_event.
func ComputeCheckpointHashWithAlg(alg, prevHash, orgID, scopeKind, actor, resourceType, resourceID, actionName, justification, outcome string, recordedAt time.Time) string {
	payload := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s|%s|%s",
		prevHash, orgID, scopeKind, actor, resourceType, resourceID,
		actionName, justification, outcome, CanonicalTime(recordedAt))
	return ontocrypto.HashHex(ontocrypto.NormalizeHashAlg(alg), []byte(payload))
}

// CheckpointEventInput describes a single tamper-evident justification event written into iam.checkpoint_event.
type CheckpointEventInput struct {
	OrgID         string
	PolicyID      string
	ScopeKind     string // e.g. DATA_ERASURE, ONTOLOGY_PROPOSAL_MERGE
	Actor         string
	ActorRoles    []string
	ResourceType  string
	ResourceID    string
	ActionName    string
	Justification string
	Outcome       string // ALLOWED | DENIED (defaults to ALLOWED)
	Metadata      map[string]any
}

// AppendCheckpointEvent inserts a SHA-256 hash-chained event into iam.checkpoint_event in its own transaction.
func AppendCheckpointEvent(ctx context.Context, pool *pgxpool.Pool, in CheckpointEventInput) (string, error) {
	if pool == nil {
		return "", errors.New("checkpoint pool is nil")
	}
	orgID := in.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	in.OrgID = orgID
	ctx = tenant.WithOrg(ctx, orgID)
	var id string
	err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		id, err = AppendCheckpointEventTx(ctx, tx, in)
		return err
	})
	return id, err
}

// AppendCheckpointEventTx inserts a SHA-256 hash-chained event into iam.checkpoint_event inside an active tx.
// The payload format matches iam.ComputeCheckpointHash byte-for-byte so VerifyCheckpointChain validates it.
func AppendCheckpointEventTx(ctx context.Context, tx pgx.Tx, in CheckpointEventInput) (string, error) {
	if tx == nil {
		return "", errors.New("checkpoint tx is nil")
	}
	orgID := in.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	outcome := strings.TrimSpace(in.Outcome)
	if outcome == "" {
		outcome = "ALLOWED"
	}
	roles := in.ActorRoles
	if roles == nil {
		roles = []string{}
	}
	metaJSON := []byte("{}")
	if len(in.Metadata) > 0 {
		if b, err := json.Marshal(in.Metadata); err == nil {
			metaJSON = b
		}
	}
	id := "ckev_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	now := time.Now().UTC().Truncate(time.Microsecond)

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "iam_checkpoint_event:"+orgID); err != nil {
		return "", err
	}
	var prevHash string
	var prevTime time.Time
	err := tx.QueryRow(ctx, `
SELECT entry_hash, recorded_at FROM iam.checkpoint_event
WHERE org_id = $1
ORDER BY recorded_at DESC, id DESC
LIMIT 1`, orgID).Scan(&prevHash, &prevTime)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	prevTime = prevTime.UTC().Truncate(time.Microsecond)
	if !prevTime.IsZero() && !now.After(prevTime) {
		now = prevTime.Add(time.Microsecond)
	}
	hashAlg := ontocrypto.DefaultHashAlg()
	entryHash := ComputeCheckpointHashWithAlg(
		hashAlg, prevHash, orgID, in.ScopeKind, in.Actor, in.ResourceType, in.ResourceID,
		in.ActionName, in.Justification, outcome, now,
	)

	_, err = tx.Exec(ctx, `
INSERT INTO iam.checkpoint_event
  (id, org_id, policy_id, scope_kind, actor, actor_roles, resource_type, resource_id, action_name,
   justification, outcome, metadata, prev_hash, entry_hash, hash_alg, recorded_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,$14,$15,$16)`,
		id, orgID, in.PolicyID, in.ScopeKind, in.Actor, roles, in.ResourceType, in.ResourceID, in.ActionName,
		in.Justification, outcome, string(metaJSON), prevHash, entryHash, hashAlg, now)
	if err != nil {
		return "", err
	}
	return id, nil
}
