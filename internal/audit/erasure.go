package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/tenant"
)

// HeaderJustification is the HTTP header carrying mandatory Checkpoints justification text.
const HeaderJustification = "X-Justification"

// HeaderCheckpointJustification is the explicit Checkpoint justification header alias accepted alongside X-Justification.
const HeaderCheckpointJustification = "X-Onto-Checkpoint-Justification"

// JustificationFromHeaders reads justification text from X-Onto-Checkpoint-Justification or X-Justification.
// Supports optional "uri:" percent-encoded values sent by browsers for non-ISO-8859-1 (e.g. Chinese) justifications.
func JustificationFromHeaders(h http.Header) string {
	if h == nil {
		return ""
	}
	v := strings.TrimSpace(h.Get(HeaderCheckpointJustification))
	if v == "" {
		v = strings.TrimSpace(h.Get(HeaderJustification))
	}
	if strings.HasPrefix(v, "uri:") {
		if decoded, err := url.QueryUnescape(strings.TrimPrefix(v, "uri:")); err == nil {
			return strings.TrimSpace(decoded)
		}
	}
	return v
}

// ErasureReceipt is an immutable tamper-evident record proving physical erasure of an Object or IAM User.
type ErasureReceipt struct {
	ID             string         `json:"id"`
	OrgID          string         `json:"orgId"`
	TargetKind     string         `json:"targetKind"` // OBJECT | USER
	Ontology       string         `json:"ontology,omitempty"`
	ObjectType     string         `json:"objectType,omitempty"`
	TargetID       string         `json:"targetId"`
	Actor          string         `json:"actor"`
	Justification  string         `json:"justification"`
	SuppressResync bool           `json:"suppressResync"`
	Summary        map[string]any `json:"summary,omitempty"`
	ReceiptSHA256  string         `json:"receiptSha256"`
	HashAlg        string         `json:"hashAlg,omitempty"`
	RecordedAt     time.Time      `json:"recordedAt"`
}

// ComputeErasureReceiptSHA256 computes a deterministic tamper-evident digest over an ErasureReceipt
// using r.HashAlg (SHA-256 by default, SM3 in gm mode).
func ComputeErasureReceiptSHA256(r ErasureReceipt) string {
	sumBytes, _ := json.Marshal(r.Summary)
	if len(sumBytes) == 0 {
		sumBytes = []byte("{}")
	}
	payload := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%t|%s|%s",
		r.OrgID, r.TargetKind, r.Ontology, r.ObjectType, r.TargetID,
		r.Actor, r.Justification, r.SuppressResync, string(sumBytes), CanonicalTime(r.RecordedAt))
	return ontocrypto.HashHex(ontocrypto.NormalizeHashAlg(r.HashAlg), []byte(payload))
}

// DataErasurePolicyRequirement queries active DATA_ERASURE checkpoint policies in PostgreSQL and returns
// the effective minimum justification length (never less than 12) and matched policy ID.
func DataErasurePolicyRequirement(ctx context.Context, pool *pgxpool.Pool, orgID string) (minLen int, policyID string) {
	return checkpointScopePolicyRequirement(ctx, pool, orgID, "DATA_ERASURE", 12)
}

// HealthCircuitOverridePolicyRequirement queries active HEALTH_CIRCUIT_OVERRIDE checkpoint policies in PostgreSQL
// and returns the effective minimum justification length (never less than 10) and matched policy ID.
func HealthCircuitOverridePolicyRequirement(ctx context.Context, pool *pgxpool.Pool, orgID string) (minLen int, policyID string) {
	return checkpointScopePolicyRequirement(ctx, pool, orgID, "HEALTH_CIRCUIT_OVERRIDE", 10)
}

func checkpointScopePolicyRequirement(ctx context.Context, pool *pgxpool.Pool, orgID, scopeKind string, floorLen int) (minLen int, policyID string) {
	minLen = floorLen
	if pool == nil {
		return minLen, ""
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	ctx = tenant.WithOrg(ctx, orgID)
	_ = tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, min_length
FROM iam.checkpoint_policy
WHERE org_id = $1 AND enabled = true AND scope_kind = $2 AND require_justification = true
ORDER BY updated_at DESC`, orgID, scopeKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var ml int
			if err := rows.Scan(&id, &ml); err != nil {
				return err
			}
			if ml > minLen {
				minLen = ml
			}
			if policyID == "" {
				policyID = id
			}
		}
		return rows.Err()
	})
	return minLen, policyID
}

// AppendDataErasureCheckpoint inserts a SHA-256 hash-chained DATA_ERASURE event into iam.checkpoint_event.
func AppendDataErasureCheckpoint(
	ctx context.Context,
	pool *pgxpool.Pool,
	orgID, policyID, actor string,
	actorRoles []string,
	resourceType, resourceID, actionName, justification string,
	metadata map[string]any,
) error {
	if pool == nil {
		return errors.New("checkpoint pool is nil")
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	if actorRoles == nil {
		actorRoles = []string{}
	}
	ctx = tenant.WithOrg(ctx, orgID)
	metaJSON := []byte("{}")
	if len(metadata) > 0 {
		if b, err := json.Marshal(metadata); err == nil {
			metaJSON = b
		}
	}
	id := "ckev_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	now := time.Now().UTC().Truncate(time.Microsecond)

	return tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "iam_checkpoint_event:"+orgID); err != nil {
			return err
		}
		var prevHash string
		var prevTime time.Time
		err := tx.QueryRow(ctx, `
SELECT entry_hash, recorded_at FROM iam.checkpoint_event
WHERE org_id = $1
ORDER BY recorded_at DESC, id DESC
LIMIT 1`, orgID).Scan(&prevHash, &prevTime)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		prevTime = prevTime.UTC().Truncate(time.Microsecond)
		if !prevTime.IsZero() && !now.After(prevTime) {
			now = prevTime.Add(time.Microsecond)
		}
		hashAlg := ontocrypto.DefaultHashAlg()
		entryHash := ComputeCheckpointHashWithAlg(
			hashAlg, prevHash, orgID, "DATA_ERASURE", actor, resourceType, resourceID,
			actionName, justification, "ALLOWED", now,
		)

		_, err = tx.Exec(ctx, `
INSERT INTO iam.checkpoint_event
  (id, org_id, policy_id, scope_kind, actor, actor_roles, resource_type, resource_id, action_name,
   justification, outcome, metadata, prev_hash, entry_hash, hash_alg, recorded_at)
VALUES ($1,$2,$3,'DATA_ERASURE',$4,$5,$6,$7,$8,$9,'ALLOWED',$10::jsonb,$11,$12,$13,$14)`,
			id, orgID, policyID, actor, actorRoles, resourceType, resourceID, actionName,
			justification, string(metaJSON), prevHash, entryHash, hashAlg, now)
		return err
	})
}

// InsertErasureReceipt persists an immutable ErasureReceipt into iam.erasure_receipt.
func InsertErasureReceipt(ctx context.Context, pool *pgxpool.Pool, rec ErasureReceipt) (*ErasureReceipt, error) {
	if pool == nil {
		return nil, errors.New("erasure receipt pool is nil")
	}
	if rec.OrgID == "" {
		rec.OrgID = tenant.DefaultOrgID
	}
	ctx = tenant.WithOrg(ctx, rec.OrgID)
	if rec.ID == "" {
		rec.ID = "ers_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if rec.RecordedAt.IsZero() {
		rec.RecordedAt = time.Now().UTC()
	}
	rec.RecordedAt = rec.RecordedAt.UTC().Truncate(time.Microsecond)
	if rec.Summary == nil {
		rec.Summary = map[string]any{}
	}
	if rec.HashAlg == "" {
		rec.HashAlg = ontocrypto.DefaultHashAlg()
	} else {
		rec.HashAlg = ontocrypto.NormalizeHashAlg(rec.HashAlg)
	}
	if rec.ReceiptSHA256 == "" {
		rec.ReceiptSHA256 = ComputeErasureReceiptSHA256(rec)
	}
	sumJSON, _ := json.Marshal(rec.Summary)
	var out ErasureReceipt
	var outSum []byte
	err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO iam.erasure_receipt
  (id, org_id, target_kind, ontology, object_type, target_id, actor, justification, suppress_resync, summary, receipt_sha256, hash_alg, recorded_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11,$12,$13)
RETURNING id, org_id, target_kind, ontology, object_type, target_id, actor, justification, suppress_resync, summary, receipt_sha256, hash_alg, recorded_at`,
			rec.ID, rec.OrgID, rec.TargetKind, rec.Ontology, rec.ObjectType, rec.TargetID,
			rec.Actor, rec.Justification, rec.SuppressResync, string(sumJSON), rec.ReceiptSHA256, rec.HashAlg, rec.RecordedAt,
		).Scan(&out.ID, &out.OrgID, &out.TargetKind, &out.Ontology, &out.ObjectType, &out.TargetID,
			&out.Actor, &out.Justification, &out.SuppressResync, &outSum, &out.ReceiptSHA256, &out.HashAlg, &out.RecordedAt)
	})
	if err != nil {
		return nil, err
	}
	if len(outSum) > 0 {
		_ = json.Unmarshal(outSum, &out.Summary)
	}
	return &out, nil
}
