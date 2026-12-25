// Package secrets provides a dual-mode (AES-256-GCM / SM4-GCM) tenant-isolated Secrets Vault,
// outbound Egress Allowlist enforcement, and HMAC-SHA256 webhook payload signing.
package secrets

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

const (
	// EnvMasterKey is the 32-byte KEK (64 hex chars or standard/raw base64) encrypting oms.tenant_secret rows.
	EnvMasterKey = "ONTO_SECRETS_MASTER_KEY"
	// EnvMasterKeyPrevious holds comma-separated retired 32-byte KEKs kept for zero-downtime decryption during rotation.
	EnvMasterKeyPrevious = "ONTO_SECRETS_MASTER_KEY_PREVIOUS"

	ScopeGlobal    = "GLOBAL"
	ScopeConnector = "CONNECTOR"
	ScopeWebhook   = "WEBHOOK"
	ScopeLLM       = "LLM"
)

var validSecretNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]{0,127}$`)

// ErrNotFound is returned when a secret name does not exist in the active tenant.
var ErrNotFound = errors.New("secret not found")

// ErrMasterKeyNotConfigured is returned when an operation requires AES-256-GCM encryption/decryption
// but ONTO_SECRETS_MASTER_KEY is unset.
var ErrMasterKeyNotConfigured = errors.New("ONTO_SECRETS_MASTER_KEY is not configured")

// ErrNotOrganizationSecret is returned for a reference that does not name a secret an organization can store.
var ErrNotOrganizationSecret = errors.New("it does not name a secret of the organization (vault://<name>)")

// ParseMasterKey decodes a 32-byte AES-256 key from 64-character hex or base64 encoding.
func ParseMasterKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, ErrMasterKeyNotConfigured
	}
	if len(s) == 64 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	return nil, fmt.Errorf("invalid %s: must be 32 bytes encoded as 64-char hex or base64", EnvMasterKey)
}

// ParsePreviousMasterKeys decodes a comma-separated list of retired 32-byte KEKs.
func ParsePreviousMasterKeys(raw string) ([][]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var out [][]byte
	for idx, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, err := ParseMasterKey(part)
		if err != nil {
			return nil, fmt.Errorf("%s entry #%d: %w", EnvMasterKeyPrevious, idx+1, err)
		}
		out = append(out, k)
	}
	return out, nil
}

// Encrypt seals plaintext using the active ONTO_CRYPTO_PROFILE ("v1:" AES-256-GCM or "gm1:" SM4-GCM)
// with a freshly generated 12-byte random nonce.
func Encrypt(key, plaintext []byte) (ciphertext, nonce []byte, err error) {
	return EncryptWithProfile(ontocrypto.CurrentProfile(), key, plaintext)
}

// EncryptWithProfile seals plaintext using an explicit cryptographic profile ("standard" or "gm").
func EncryptWithProfile(profile ontocrypto.Profile, key, plaintext []byte) (ciphertext, nonce []byte, err error) {
	return ontocrypto.SealSplit(profile, key, plaintext)
}

// Decrypt opens a versioned ("v1:" / "gm1:") or pre-versioned legacy AES-256-GCM ciphertext using key and nonce.
func Decrypt(key, ciphertext, nonce []byte) ([]byte, error) {
	pt, _, _, err := ontocrypto.OpenSplitWithKeyring(ontocrypto.CurrentProfile(), key, nil, ciphertext, nonce)
	return pt, err
}

// DecryptWithKeyring tries primary first, then falls back through previous keys during KEK or crypto-profile rotation.
// When a previous key is used OR the ciphertext profile differs from active, usedLegacy is true and
// onto_crypto_legacy_key_decrypts_total{scope="secrets"} is incremented.
func DecryptWithKeyring(primary []byte, previous [][]byte, ciphertext, nonce []byte) (plaintext []byte, usedLegacy bool, err error) {
	return DecryptWithKeyringProfile(ontocrypto.CurrentProfile(), primary, previous, ciphertext, nonce)
}

// DecryptWithKeyringProfile decrypts ciphertext/nonce against an explicit active profile and keyring.
func DecryptWithKeyringProfile(profile ontocrypto.Profile, primary []byte, previous [][]byte, ciphertext, nonce []byte) (plaintext []byte, usedLegacy bool, err error) {
	pt, usedLegacy, _, err := ontocrypto.OpenSplitWithKeyring(profile, primary, previous, ciphertext, nonce)
	if err != nil {
		return nil, false, err
	}
	if usedLegacy {
		metrics.CountCryptoLegacyDecrypt("secrets")
	}
	return pt, usedLegacy, nil
}

// MaskSecret returns a safe display preview that never leaks the full secret value.
func MaskSecret(plaintext string) string {
	s := strings.TrimSpace(plaintext)
	n := len(s)
	switch {
	case n == 0:
		return "****"
	case n < 10:
		return "****"
	default:
		return s[:3] + "•••" + s[n-4:]
	}
}

// ValidateSecretName validates a vault secret key name.
func ValidateSecretName(name string) error {
	name = strings.TrimSpace(name)
	if !validSecretNameRe.MatchString(name) || strings.Contains(name, "..") {
		return apperr.BadRequest("INVALID_SECRET_NAME", "secret name %q must match %s and must not contain '..'", name, validSecretNameRe.String())
	}
	return nil
}

// NormalizeScope validates and normalizes a secret scope.
func NormalizeScope(scope string) (string, error) {
	s := strings.ToUpper(strings.TrimSpace(scope))
	if s == "" {
		return ScopeGlobal, nil
	}
	switch s {
	case ScopeGlobal, ScopeConnector, ScopeWebhook, ScopeLLM:
		return s, nil
	default:
		return "", apperr.BadRequest("INVALID_SECRET_SCOPE", "scope must be GLOBAL, CONNECTOR, WEBHOOK, or LLM")
	}
}

// SecretMeta is the non-sensitive view of a stored tenant secret (plaintext is never serialized).
type SecretMeta struct {
	ID            string         `json:"id"`
	OrgID         string         `json:"orgId"`
	Name          string         `json:"name"`
	Description   string         `json:"description,omitempty"`
	Scope         string         `json:"scope"`
	KeyVersion    int            `json:"keyVersion"`
	MaskedPreview string         `json:"maskedPreview"`
	Metadata      map[string]any `json:"metadata,omitempty"`
	CreatedBy     string         `json:"createdBy,omitempty"`
	UpdatedBy     string         `json:"updatedBy,omitempty"`
	CreatedAt     time.Time      `json:"createdAt"`
	UpdatedAt     time.Time      `json:"updatedAt"`
}

// SetSecretRequest creates or rotates an encrypted tenant secret.
type SetSecretRequest struct {
	Name        string         `json:"name"`
	Value       string         `json:"value"`
	Description string         `json:"description,omitempty"`
	Scope       string         `json:"scope,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

// AuditEntry records every secret lifecycle or runtime resolution event.
type AuditEntry struct {
	ID         int64     `json:"id"`
	OrgID      string    `json:"orgId"`
	SecretName string    `json:"secretName"`
	Action     string    `json:"action"` // SET | ROTATE | ROTATE_KEK | DELETE | RESOLVE | DENIED | PURGE_ANCHOR
	Actor      string    `json:"actor"`
	Consumer   string    `json:"consumer"`
	Detail     string    `json:"detail,omitempty"`
	PrevHash   string    `json:"prevHash,omitempty"`
	EntryHash  string    `json:"entryHash,omitempty"`
	HashAlg    string    `json:"hashAlg,omitempty"`
	RecordedAt time.Time `json:"recordedAt"`
}

// InsertSecretAudit appends a SHA-256 or SM3 hash-chained row into oms.secret_audit within tx.
func InsertSecretAudit(ctx context.Context, tx pgx.Tx, orgID, secretName, action, actor, consumer, detail string) error {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "oms_secret_audit:"+orgID); err != nil {
		return err
	}
	var prevHash string
	var prevTime time.Time
	err := tx.QueryRow(ctx, `
SELECT entry_hash, recorded_at FROM oms.secret_audit
WHERE org_id = $1 AND entry_hash <> ''
ORDER BY recorded_at DESC, id DESC
LIMIT 1`, orgID).Scan(&prevHash, &prevTime)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	prevTime = prevTime.UTC().Truncate(time.Microsecond)
	if !prevTime.IsZero() && !now.After(prevTime) {
		now = prevTime.Add(time.Microsecond)
	}
	hashAlg := ontocrypto.DefaultHashAlg()
	entryHash := audit.ComputeSecretAuditHashWithAlg(hashAlg, prevHash, orgID, secretName, action, actor, consumer, detail, now)
	_, err = tx.Exec(ctx, `
INSERT INTO oms.secret_audit (org_id, secret_name, action, actor, consumer, detail, prev_hash, entry_hash, hash_alg, recorded_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		orgID, secretName, action, actor, consumer, detail, prevHash, entryHash, hashAlg, now)
	return err
}

// Store persists tenant-isolated AES-256-GCM, SM4-GCM, or KMS-envelope encrypted secrets in PostgreSQL (oms.tenant_secret).
type Store struct {
	Pool         *pgxpool.Pool
	MasterKey    []byte
	PreviousKeys [][]byte
	Profile      ontocrypto.Profile
	KMS          ontocrypto.KeyWrapper
	FallbackKMS  ontocrypto.KeyWrapper
}

func (s *Store) activeProfile() ontocrypto.Profile {
	if s != nil && s.Profile != "" {
		return s.Profile
	}
	return ontocrypto.CurrentProfile()
}

// NewStore builds a Store with an explicit 32-byte AES-256 master key.
func NewStore(pool *pgxpool.Pool, masterKey []byte) (*Store, error) {
	return NewStoreWithPrevious(pool, masterKey, nil)
}

// NewStoreWithPrevious builds a Store with a primary master key and optional retired previous keys for fallback reads.
func NewStoreWithPrevious(pool *pgxpool.Pool, masterKey []byte, previousKeys [][]byte) (*Store, error) {
	if len(masterKey) != 32 {
		return nil, fmt.Errorf("master key must be 32 bytes")
	}
	cp := make([]byte, 32)
	copy(cp, masterKey)
	prev := make([][]byte, 0, len(previousKeys))
	for i, pk := range previousKeys {
		if len(pk) != 32 {
			return nil, fmt.Errorf("previous master key #%d must be 32 bytes", i+1)
		}
		pcp := make([]byte, 32)
		copy(pcp, pk)
		prev = append(prev, pcp)
	}
	return &Store{Pool: pool, MasterKey: cp, PreviousKeys: prev}, nil
}

// StoreFromEnv builds a Store from ONTO_SECRETS_MASTER_KEY (and optional ONTO_SECRETS_MASTER_KEY_PREVIOUS
// and ONTO_KMS_PROVIDER / ONTO_KMS_* envelope wrapper).
// Returns (nil, nil) if primary key is unset and KMS is local, or an explicit error if configuration is malformed.
func StoreFromEnv(pool *pgxpool.Pool) (*Store, error) {
	kmsWrapper, err := ontocrypto.NewKMSFromEnv()
	if err != nil {
		return nil, err
	}
	fallbackKMS, err := ontocrypto.NewFallbackKMSFromEnv()
	if err != nil {
		return nil, err
	}
	raw := strings.TrimSpace(os.Getenv(EnvMasterKey))
	if raw == "" {
		if kmsWrapper == nil {
			return nil, nil
		}
		return &Store{Pool: pool, KMS: kmsWrapper, FallbackKMS: fallbackKMS}, nil
	}
	key, err := ParseMasterKey(raw)
	if err != nil {
		return nil, err
	}
	prev, err := ParsePreviousMasterKeys(os.Getenv(EnvMasterKeyPrevious))
	if err != nil {
		return nil, err
	}
	st, err := NewStoreWithPrevious(pool, key, prev)
	if err != nil {
		return nil, err
	}
	st.KMS = kmsWrapper
	st.FallbackKMS = fallbackKMS
	return st, nil
}

// EncryptSecret encrypts plaintext using the Store's active KMS envelope wrapper when configured,
// or local AES-256-GCM / SM4-GCM under MasterKey.
func (s *Store) EncryptSecret(ctx context.Context, plaintext []byte) (ciphertext, nonce []byte, err error) {
	if s.KMS != nil {
		return ontocrypto.SealEnvelopeSplit(ctx, s.KMS, s.activeProfile(), plaintext)
	}
	if len(s.MasterKey) != 32 {
		return nil, nil, ErrMasterKeyNotConfigured
	}
	return EncryptWithProfile(s.activeProfile(), s.MasterKey, plaintext)
}

// DecryptSecret decrypts a stored (ciphertext, nonce) pair across kms1: envelopes, active local key, and previous keys.
// needsRotate is true when the row should be re-encrypted by `recovery rotate-keys`.
func (s *Store) DecryptSecret(ctx context.Context, ciphertext, nonce []byte) (plaintext []byte, needsRotate bool, err error) {
	if ontocrypto.IsEnvelopeBlob(ciphertext) {
		if s.KMS != nil {
			pt, mismatch, _, derr := ontocrypto.OpenEnvelopeSplit(ctx, s.KMS, s.activeProfile(), ciphertext, nonce)
			return pt, mismatch, derr
		}
		pt, _, _, derr := ontocrypto.OpenEnvelopeSplit(ctx, s.FallbackKMS, s.activeProfile(), ciphertext, nonce)
		if derr != nil {
			return nil, false, derr
		}
		return pt, true, nil
	}
	if len(s.MasterKey) != 32 {
		return nil, false, ErrMasterKeyNotConfigured
	}
	pt, usedLegacy, derr := DecryptWithKeyringProfile(s.activeProfile(), s.MasterKey, s.PreviousKeys, ciphertext, nonce)
	if derr != nil {
		return nil, false, derr
	}
	if s.KMS != nil {
		return pt, true, nil
	}
	return pt, usedLegacy, nil
}

// Set inserts a new encrypted secret or rotates an existing secret for the active tenant.
func (s *Store) Set(ctx context.Context, actor string, req SetSecretRequest) (*SecretMeta, error) {
	if s == nil || s.Pool == nil || (len(s.MasterKey) != 32 && s.KMS == nil) {
		return nil, apperr.New(http.StatusServiceUnavailable, "SECRETS_VAULT_UNAVAILABLE", "%v", ErrMasterKeyNotConfigured)
	}
	req.Name = strings.TrimSpace(req.Name)
	if err := ValidateSecretName(req.Name); err != nil {
		return nil, err
	}
	if req.Value == "" {
		return nil, apperr.BadRequest("INVALID_SECRET_VALUE", "secret value must not be empty")
	}
	scope, err := NormalizeScope(req.Scope)
	if err != nil {
		return nil, err
	}
	ct, nonce, err := s.EncryptSecret(ctx, []byte(req.Value))
	if err != nil {
		return nil, fmt.Errorf("encrypt secret: %w", err)
	}
	masked := MaskSecret(req.Value)
	metaJSON := []byte("{}")
	if len(req.Metadata) > 0 {
		if b, merr := json.Marshal(req.Metadata); merr == nil {
			metaJSON = b
		}
	}
	orgID := tenant.OrgFrom(ctx)
	var out SecretMeta
	var metaRaw []byte
	err = tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var existingVersion int
		qerr := tx.QueryRow(ctx,
			`SELECT key_version FROM oms.tenant_secret WHERE org_id = $1 AND name = $2`,
			orgID, req.Name).Scan(&existingVersion)
		action := "SET"
		if qerr == nil {
			action = "ROTATE"
		} else if !errors.Is(qerr, pgx.ErrNoRows) {
			return qerr
		}
		id := "sec_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		if err := tx.QueryRow(ctx, `
INSERT INTO oms.tenant_secret
  (id, org_id, name, description, scope, ciphertext, nonce, key_version, masked_preview, metadata, created_by, updated_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, 1, $8, $9::jsonb, $10, $10, now(), now())
ON CONFLICT (org_id, name) DO UPDATE SET
  description = EXCLUDED.description,
  scope = EXCLUDED.scope,
  ciphertext = EXCLUDED.ciphertext,
  nonce = EXCLUDED.nonce,
  key_version = oms.tenant_secret.key_version + 1,
  masked_preview = EXCLUDED.masked_preview,
  metadata = EXCLUDED.metadata,
  updated_by = EXCLUDED.updated_by,
  updated_at = now()
RETURNING id, org_id, name, description, scope, key_version, masked_preview, metadata, created_by, updated_by, created_at, updated_at`,
			id, orgID, req.Name, strings.TrimSpace(req.Description), scope, ct, nonce, masked, string(metaJSON), actor,
		).Scan(&out.ID, &out.OrgID, &out.Name, &out.Description, &out.Scope, &out.KeyVersion,
			&out.MaskedPreview, &metaRaw, &out.CreatedBy, &out.UpdatedBy, &out.CreatedAt, &out.UpdatedAt); err != nil {
			return err
		}
		return InsertSecretAudit(ctx, tx, orgID, req.Name, action, actor, "oms-api", fmt.Sprintf("scope=%s version=%d", scope, out.KeyVersion))
	})
	if err != nil {
		return nil, err
	}
	if len(metaRaw) > 0 {
		_ = json.Unmarshal(metaRaw, &out.Metadata)
	}
	return &out, nil
}

// List returns metadata and masked previews for all secrets in the active tenant.
func (s *Store) List(ctx context.Context) ([]SecretMeta, error) {
	if s == nil || s.Pool == nil {
		return []SecretMeta{}, nil
	}
	orgID := tenant.OrgFrom(ctx)
	out := []SecretMeta{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, name, description, scope, key_version, masked_preview, metadata, created_by, updated_by, created_at, updated_at
FROM oms.tenant_secret
WHERE org_id = $1
ORDER BY name ASC`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m SecretMeta
			var metaRaw []byte
			if err := rows.Scan(&m.ID, &m.OrgID, &m.Name, &m.Description, &m.Scope, &m.KeyVersion,
				&m.MaskedPreview, &metaRaw, &m.CreatedBy, &m.UpdatedBy, &m.CreatedAt, &m.UpdatedAt); err != nil {
				return err
			}
			if len(metaRaw) > 0 {
				_ = json.Unmarshal(metaRaw, &m.Metadata)
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

// Delete removes a secret from the active tenant and logs a DELETE audit entry.
func (s *Store) Delete(ctx context.Context, actor, name string) error {
	if s == nil || s.Pool == nil {
		return apperr.New(http.StatusServiceUnavailable, "SECRETS_VAULT_UNAVAILABLE", "%v", ErrMasterKeyNotConfigured)
	}
	name = strings.TrimSpace(name)
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM oms.tenant_secret WHERE org_id = $1 AND name = $2`, orgID, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "SECRET_NOT_FOUND", "secret %q not found", name)
		}
		return InsertSecretAudit(ctx, tx, orgID, name, "DELETE", actor, "oms-api", "deleted")
	})
}

// ListAudit returns the most recent secret audit entries for the active tenant.
func (s *Store) ListAudit(ctx context.Context, limit int) ([]AuditEntry, error) {
	if s == nil || s.Pool == nil {
		return []AuditEntry{}, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	orgID := tenant.OrgFrom(ctx)
	out := []AuditEntry{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, secret_name, action, actor, consumer, detail, prev_hash, entry_hash, hash_alg, recorded_at
FROM oms.secret_audit
WHERE org_id = $1
ORDER BY recorded_at DESC, id DESC
LIMIT $2`, orgID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e AuditEntry
			if err := rows.Scan(&e.ID, &e.OrgID, &e.SecretName, &e.Action, &e.Actor, &e.Consumer, &e.Detail, &e.PrevHash, &e.EntryHash, &e.HashAlg, &e.RecordedAt); err != nil {
				return err
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}

// Resolve decrypts a secret by name (with optional `#field` JSON extraction) for the active tenant
// and writes a RESOLVE audit record.
func (s *Store) Resolve(ctx context.Context, refName, actor, consumer string) (string, error) {
	value, _, err := s.ResolveSince(ctx, refName, actor, consumer, "")
	return value, err
}

// ResolveSince is Resolve for a consumer that reads a secret over and over, such as for every batch it sends. It writes
// the audit record only if the secret is no longer at knownVersion, the version that an earlier call returned. The
// version also comes with an error if the read was recorded, but the secret cannot be decrypted or lacks the field.
func (s *Store) ResolveSince(ctx context.Context, refName, actor, consumer, knownVersion string) (value, version string, err error) {
	if s == nil || s.Pool == nil || (len(s.MasterKey) != 32 && s.KMS == nil) {
		return "", "", ErrMasterKeyNotConfigured
	}
	name, field, _ := strings.Cut(strings.Trim(strings.TrimSpace(refName), "/"), "#")
	if err := ValidateSecretName(name); err != nil {
		return "", "", err
	}
	orgID := tenant.OrgFrom(ctx)
	var ct, nonce []byte
	var keyVer int
	err = tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
SELECT ciphertext, nonce, key_version, `+secretVersion+`
FROM oms.tenant_secret
WHERE org_id = $1 AND name = $2`, orgID, name).Scan(&ct, &nonce, &keyVer, &version)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if version == knownVersion {
			return nil
		}
		if consumer == "" {
			consumer = "runtime"
		}
		_ = InsertSecretAudit(ctx, tx, orgID, name, "RESOLVE", actor, consumer, fmt.Sprintf("version=%d", keyVer))
		return nil
	})
	if err != nil {
		return "", "", err
	}
	pt, _, err := s.DecryptSecret(ctx, ct, nonce)
	if err != nil {
		return "", version, err
	}
	value, err = extractField(string(pt), name, field)
	return value, version, err
}

// secretVersion is an SQL expression over oms.tenant_secret that changes whenever a secret gets a new value.
const secretVersion = `id || '/' || key_version || '/' || updated_at`

// Version returns a value that changes whenever the secret behind refName gets a new value. Unlike Resolve it does not
// reveal anything, so it leaves no trace in the audit log.
func (s *Store) Version(ctx context.Context, refName string) (string, error) {
	if s == nil || s.Pool == nil || (len(s.MasterKey) != 32 && s.KMS == nil) {
		return "", ErrMasterKeyNotConfigured
	}
	name, _, _ := strings.Cut(strings.Trim(strings.TrimSpace(refName), "/"), "#")
	if err := ValidateSecretName(name); err != nil {
		return "", err
	}
	var version string
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT `+secretVersion+` FROM oms.tenant_secret WHERE org_id = $1 AND name = $2`,
			tenant.OrgFrom(ctx), name).Scan(&version)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return version, err
}

func extractField(plaintext, name, field string) (string, error) {
	if field == "" {
		return plaintext, nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(plaintext), &obj); err != nil {
		return "", fmt.Errorf("secret %q is not a JSON object (cannot extract #%s)", name, field)
	}
	val, ok := obj[field]
	if !ok {
		return "", fmt.Errorf("secret %q has no field %q", name, field)
	}
	if val == nil { // an error for every consumer, like a field that is missing
		return "", fmt.Errorf("secret %q has no value in field %q", name, field)
	}
	if s, ok := val.(string); ok {
		return s, nil
	}
	b, err := json.Marshal(val)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Provider implements webhook.SecretProvider by resolving vault:// from the built-in tenant
// AES-256-GCM vault first, optional external HashiCorp Vault second, and env:// from environment.
type Provider struct {
	BuiltIn  *Store
	External webhook.SecretProvider // optional HashiCorp Vault provider
	Env      webhook.SecretProvider // defaults to webhook.EnvSecrets{}
	Consumer string
}

// ProviderFromEnv resolves secrets for a service: the built-in vault (ONTO_SECRETS_MASTER_KEY), an external
// HashiCorp Vault when one is configured, and the environment.
func ProviderFromEnv(pool *pgxpool.Pool, consumer string) (*Provider, error) {
	builtIn, err := StoreFromEnv(pool)
	if err != nil {
		return nil, fmt.Errorf("secrets vault: %w", err)
	}
	p := &Provider{BuiltIn: builtIn, Consumer: consumer}
	external, err := webhook.VaultFromEnv()
	if err != nil {
		return nil, fmt.Errorf("external vault: %w", err)
	}
	if external != nil {
		p.External = external
	}
	return p, nil
}

// Secret implements webhook.SecretProvider.
func (p *Provider) Secret(ctx context.Context, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if strings.HasPrefix(ref, "vault://") {
		rest := strings.TrimPrefix(ref, "vault://")
		if p.BuiltIn != nil {
			val, err := p.BuiltIn.Resolve(ctx, rest, "system", p.Consumer)
			if err == nil {
				return val, nil
			}
			if !errors.Is(err, ErrNotFound) || p.External == nil {
				return "", fmt.Errorf("vault secret %q: %w", rest, err)
			}
		}
		if p.External != nil {
			return p.External.Secret(ctx, ref)
		}
		return "", fmt.Errorf("vault secret %q: %w", rest, ErrMasterKeyNotConfigured)
	}
	env := p.Env
	if env == nil {
		env = webhook.EnvSecrets{}
	}
	return env.Secret(ctx, ref)
}

// OrganizationSecret implements webhook.OrganizationSecrets: it resolves a vault:// reference to a secret that the
// active tenant has stored itself. Unlike Secret it uses nothing that belongs to the deployment, neither the
// environment nor an external Vault.
func (p *Provider) OrganizationSecret(ctx context.Context, ref string) (string, error) {
	value, _, err := p.OrganizationSecretSince(ctx, ref, "")
	return value, err
}

// OrganizationSecretSince is OrganizationSecret with the audit records of Store.ResolveSince.
func (p *Provider) OrganizationSecretSince(ctx context.Context, ref, knownVersion string) (value, version string, err error) {
	name, ok := strings.CutPrefix(strings.TrimSpace(ref), "vault://")
	if !ok {
		return "", "", ErrNotOrganizationSecret
	}
	if p == nil {
		return "", "", ErrMasterKeyNotConfigured
	}
	return p.BuiltIn.ResolveSince(ctx, name, "system", p.Consumer, knownVersion)
}

// ResolveValue resolves raw if it starts with vault:// or env://; otherwise returns raw unchanged.
func (p *Provider) ResolveValue(ctx context.Context, raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "vault://") || strings.HasPrefix(s, "env://") {
		return p.Secret(ctx, s)
	}
	return raw, nil
}
