// Package audit implements Level-3 MLPS read-access audit logging, canonical SHA-256
// hash chains across compliance ledgers, and 180-day minimum retention enforcement.
package audit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// EnvReadAuditMode controls read-access audit strictness: "sensitive" (default) or "all_sync".
	EnvReadAuditMode = "ONTO_READ_AUDIT_MODE"

	// HeaderChannel identifies the upstream access channel forwarded to query-service (rest|graphql|mcp|workbench).
	HeaderChannel = "X-Onto-Channel"

	// ChannelFunctionSystemRead marks reads of functions as a service account.
	ChannelFunctionSystemRead = "function_system_read"

	// ChannelQuarantineTriage marks steward reads of quarantined rows in the triage workbench.
	ChannelQuarantineTriage = "quarantine_triage"

	ModeSensitive = "sensitive"
	ModeAllSync   = "all_sync"

	// MinRetentionDays is the hard statutory floor (6 months) enforced in both Go and PostgreSQL.
	MinRetentionDays = 180

	// CanonicalTimeFormat matches PostgreSQL TIMESTAMPTZ microsecond precision in UTC.
	CanonicalTimeFormat = "2006-01-02T15:04:05.000000Z"

	// MaxSamplePKs caps primary keys captured for bulk Search/ObjectSet audit records.
	MaxSamplePKs = 20
)

// ReadAuditEvent is one tamper-evident row in audit.read_log.
type ReadAuditEvent struct {
	ID                 string         `json:"id"`
	OrgID              string         `json:"orgId"`
	Ontology           string         `json:"ontology"`
	Channel            string         `json:"channel"`
	Operation          string         `json:"operation"`
	Actor              string         `json:"actor"`
	ActorRoles         []string       `json:"actorRoles"`
	IPAddr             string         `json:"ipAddr,omitempty"`
	ObjectType         string         `json:"objectType,omitempty"`
	ObjectPK           string         `json:"objectPk,omitempty"`
	Sensitivity        string         `json:"sensitivity,omitempty"`
	Markings           []string       `json:"markings,omitempty"`
	QueryHash          string         `json:"queryHash,omitempty"`
	ReturnedCount      int            `json:"returnedCount"`
	SamplePKs          []string       `json:"samplePks,omitempty"`
	RedactedFields     []string       `json:"redactedFields,omitempty"`
	PurposeID          string         `json:"purposeId,omitempty"`
	EmergencySessionID string         `json:"emergencySessionId,omitempty"`
	Outcome            string         `json:"outcome"` // ALLOWED | DENIED
	Metadata           map[string]any `json:"metadata,omitempty"`
	PrevHash           string         `json:"prevHash"`
	EntryHash          string         `json:"entryHash"`
	HashAlg            string         `json:"hashAlg,omitempty"`
	RecordedAt         time.Time      `json:"recordedAt"`
}

// ReadAuditFilter constrains read-access audit log queries.
type ReadAuditFilter struct {
	OrgID              string
	Ontology           string
	Channel            string
	Actor              string
	ObjectType         string
	ObjectTypes        []string
	ObjectPK           string
	Operation          string
	Outcome            string
	PurposeID          string
	EmergencySessionID string
	From               *time.Time
	To                 *time.Time
	Limit              int
}

// CanonicalTime formats t in UTC truncated to microsecond precision to match PostgreSQL TIMESTAMPTZ.
func CanonicalTime(t time.Time) string {
	return t.UTC().Truncate(time.Microsecond).Format(CanonicalTimeFormat)
}

// ComputeReadLogHash computes the deterministic SHA-256 or SM3 link for one ReadAuditEvent
// based on e.HashAlg (empty defaults to SHA256 for backwards compatibility).
func ComputeReadLogHash(e ReadAuditEvent) string {
	payload := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%d|%s|%s",
		e.PrevHash, e.OrgID, e.Ontology, e.Channel, e.Operation, e.Actor,
		e.ObjectType, e.ObjectPK, e.Sensitivity, e.QueryHash,
		e.ReturnedCount, e.Outcome, CanonicalTime(e.RecordedAt))
	if e.PurposeID != "" || e.EmergencySessionID != "" {
		payload += fmt.Sprintf("|%s|%s", e.PurposeID, e.EmergencySessionID)
	}
	return ontocrypto.HashHex(ontocrypto.NormalizeHashAlg(e.HashAlg), []byte(payload))
}

// ComputeIAMAuditHash computes the deterministic SHA-256 link for one iam.audit_log row.
func ComputeIAMAuditHash(prevHash, orgID, actorID, action, targetType, targetID, outcome, ipAddr string, createdAt time.Time) string {
	return ComputeIAMAuditHashWithAlg(ontocrypto.HashAlgSHA256, prevHash, orgID, actorID, action, targetType, targetID, outcome, ipAddr, createdAt)
}

// ComputeIAMAuditHashWithAlg computes the deterministic SHA-256 or SM3 link for one iam.audit_log row.
func ComputeIAMAuditHashWithAlg(alg, prevHash, orgID, actorID, action, targetType, targetID, outcome, ipAddr string, createdAt time.Time) string {
	payload := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s|%s",
		prevHash, orgID, actorID, action, targetType, targetID, outcome, ipAddr, CanonicalTime(createdAt))
	return ontocrypto.HashHex(ontocrypto.NormalizeHashAlg(alg), []byte(payload))
}

// ComputeSecretAuditHash computes the deterministic SHA-256 link for one oms.secret_audit row.
func ComputeSecretAuditHash(prevHash, orgID, secretName, action, actor, consumer, detail string, recordedAt time.Time) string {
	return ComputeSecretAuditHashWithAlg(ontocrypto.HashAlgSHA256, prevHash, orgID, secretName, action, actor, consumer, detail, recordedAt)
}

// ComputeSecretAuditHashWithAlg computes the deterministic SHA-256 or SM3 link for one oms.secret_audit row.
func ComputeSecretAuditHashWithAlg(alg, prevHash, orgID, secretName, action, actor, consumer, detail string, recordedAt time.Time) string {
	payload := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s",
		prevHash, orgID, secretName, action, actor, consumer, detail, CanonicalTime(recordedAt))
	return ontocrypto.HashHex(ontocrypto.NormalizeHashAlg(alg), []byte(payload))
}

// VerifyReadLogChain verifies chronological SHA-256 hash-chain integrity across ReadAuditEvents.
func VerifyReadLogChain(events []ReadAuditEvent) bool {
	if len(events) == 0 {
		return true
	}
	ordered := make([]ReadAuditEvent, len(events))
	copy(ordered, events)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].RecordedAt.Equal(ordered[j].RecordedAt) {
			return ordered[i].ID < ordered[j].ID
		}
		return ordered[i].RecordedAt.Before(ordered[j].RecordedAt)
	})
	var lastHashed string
	for _, ev := range ordered {
		if ev.EntryHash == "" {
			continue
		}
		if ev.EntryHash != ComputeReadLogHash(ev) {
			return false
		}
		if lastHashed != "" && ev.PrevHash != "" && ev.PrevHash != lastHashed {
			return false
		}
		lastHashed = ev.EntryHash
	}
	return true
}

// ModeFromEnv returns the process-wide default read audit mode ("sensitive" or "all_sync").
func ModeFromEnv() string {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(EnvReadAuditMode)))
	if v == ModeAllSync {
		return ModeAllSync
	}
	return ModeSensitive
}

// IsSensitiveRead reports whether an operation or object classification requires mandatory fail-closed read auditing.
func IsSensitiveRead(operation, sensitivity string, markings []string) bool {
	if len(markings) > 0 {
		return true
	}
	switch strings.ToUpper(strings.TrimSpace(sensitivity)) {
	case "CONFIDENTIAL", "RESTRICTED":
		return true
	}
	switch strings.ToUpper(strings.TrimSpace(operation)) {
	case "ATTACHMENT_DOWNLOAD", "MEDIA_DOWNLOAD", "MEDIA_REFERENCE_READ", "AIP_MULTIMODAL_READ", "HISTORY", "PURGE_ANCHOR", "EVENT_SUBSCRIPTION_PUSH", "EVENT_SUBSCRIPTION_REPLAY":
		return true
	}
	return false
}

// ShouldFailClosed returns true when a failure to persist the read audit record must abort the read.
func ShouldFailClosed(evt ReadAuditEvent, mode string) bool {
	if strings.EqualFold(mode, ModeAllSync) {
		return true
	}
	if strings.TrimSpace(evt.EmergencySessionID) != "" || strings.TrimSpace(evt.PurposeID) != "" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(evt.Channel)) {
	case "media_reference", "virtual_table", "aip_multimodal", "event_subscription", ChannelFunctionSystemRead, ChannelQuarantineTriage:
		return true
	}
	return IsSensitiveRead(evt.Operation, evt.Sensitivity, evt.Markings)
}

// QueryHash deterministically hashes an arbitrary filter/query payload for concise read audit logs.
func QueryHash(v any) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil || len(b) == 0 || string(b) == "null" || string(b) == "{}" {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// ChannelFromRequest reads X-Onto-Channel, defaulting to "rest".
func ChannelFromRequest(r *http.Request) string {
	if r == nil {
		return "rest"
	}
	ch := strings.ToLower(strings.TrimSpace(r.Header.Get(HeaderChannel)))
	switch ch {
	case "graphql", "mcp", "workbench", "rest":
		return ch
	default:
		return "rest"
	}
}

// ReadAuditStore persists and queries audit.read_log.
type ReadAuditStore interface {
	RecordRead(ctx context.Context, evt ReadAuditEvent) (*ReadAuditEvent, error)
	ListReads(ctx context.Context, f ReadAuditFilter) ([]ReadAuditEvent, error)
}

// PGReadAuditStore persists audit.read_log in PostgreSQL under strict PG 19 tenant RLS.
type PGReadAuditStore struct {
	Pool *pgxpool.Pool
}

// NewPGReadAuditStore creates a PostgreSQL-backed ReadAuditStore.
func NewPGReadAuditStore(pool *pgxpool.Pool) *PGReadAuditStore {
	return &PGReadAuditStore{Pool: pool}
}

// RecordRead appends evt into audit.read_log inside a per-org advisory-locked transaction to keep the SHA-256 chain linear.
func (s *PGReadAuditStore) RecordRead(ctx context.Context, evt ReadAuditEvent) (*ReadAuditEvent, error) {
	if s == nil || s.Pool == nil {
		return nil, errors.New("read audit store pool is nil")
	}
	if strings.TrimSpace(evt.OrgID) == "" {
		evt.OrgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithOrg(ctx, evt.OrgID)
	normalizeReadEvent(&evt)

	metaJSON := []byte("{}")
	if len(evt.Metadata) > 0 {
		if b, err := json.Marshal(evt.Metadata); err == nil {
			metaJSON = b
		}
	}

	var out ReadAuditEvent
	var outMeta []byte
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "audit_read_log:"+evt.OrgID); err != nil {
			return err
		}
		var prevHash string
		var prevTime time.Time
		err := tx.QueryRow(ctx, `
SELECT entry_hash, recorded_at FROM audit.read_log
WHERE org_id = $1
ORDER BY recorded_at DESC, id DESC
LIMIT 1`, evt.OrgID).Scan(&prevHash, &prevTime)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		prevTime = prevTime.UTC().Truncate(time.Microsecond)
		if !prevTime.IsZero() && !evt.RecordedAt.After(prevTime) {
			evt.RecordedAt = prevTime.Add(time.Microsecond)
		}
		evt.PrevHash = prevHash
		if evt.HashAlg == "" {
			evt.HashAlg = ontocrypto.DefaultHashAlg()
		} else {
			evt.HashAlg = ontocrypto.NormalizeHashAlg(evt.HashAlg)
		}
		evt.EntryHash = ComputeReadLogHash(evt)
		var nullablePurpose, nullableEmergency any
		if p := strings.TrimSpace(evt.PurposeID); p != "" {
			nullablePurpose = p
		}
		if emg := strings.TrimSpace(evt.EmergencySessionID); emg != "" {
			nullableEmergency = emg
		}
		var outPurpose, outEmergency *string
		if err := tx.QueryRow(ctx, `
INSERT INTO audit.read_log
  (id, org_id, ontology, channel, operation, actor, actor_roles, ip_addr, object_type, object_pk,
   sensitivity, markings, query_hash, returned_count, sample_pks, redacted_fields, outcome, metadata,
   purpose_id, emergency_session_id, prev_hash, entry_hash, hash_alg, recorded_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18::jsonb,$19,$20,$21,$22,$23,$24)
RETURNING id, org_id, ontology, channel, operation, actor, actor_roles, ip_addr, object_type, object_pk,
          sensitivity, markings, query_hash, returned_count, sample_pks, redacted_fields, outcome, metadata,
          purpose_id, emergency_session_id, prev_hash, entry_hash, hash_alg, recorded_at`,
			evt.ID, evt.OrgID, evt.Ontology, evt.Channel, evt.Operation, evt.Actor, evt.ActorRoles,
			evt.IPAddr, evt.ObjectType, evt.ObjectPK, evt.Sensitivity, evt.Markings, evt.QueryHash,
			evt.ReturnedCount, evt.SamplePKs, evt.RedactedFields, evt.Outcome, string(metaJSON),
			nullablePurpose, nullableEmergency, evt.PrevHash, evt.EntryHash, evt.HashAlg, evt.RecordedAt,
		).Scan(
			&out.ID, &out.OrgID, &out.Ontology, &out.Channel, &out.Operation, &out.Actor, &out.ActorRoles,
			&out.IPAddr, &out.ObjectType, &out.ObjectPK, &out.Sensitivity, &out.Markings, &out.QueryHash,
			&out.ReturnedCount, &out.SamplePKs, &out.RedactedFields, &out.Outcome, &outMeta,
			&outPurpose, &outEmergency, &out.PrevHash, &out.EntryHash, &out.HashAlg, &out.RecordedAt,
		); err != nil {
			return err
		}
		if outPurpose != nil {
			out.PurposeID = *outPurpose
		}
		if outEmergency != nil {
			out.EmergencySessionID = *outEmergency
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(outMeta) > 0 && string(outMeta) != "{}" {
		_ = json.Unmarshal(outMeta, &out.Metadata)
	}
	return &out, nil
}

// ListReads queries audit.read_log for the active tenant ordered newest first.
func (s *PGReadAuditStore) ListReads(ctx context.Context, f ReadAuditFilter) ([]ReadAuditEvent, error) {
	if s == nil || s.Pool == nil {
		return []ReadAuditEvent{}, nil
	}
	orgID := strings.TrimSpace(f.OrgID)
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithOrg(ctx, orgID)
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	out := []ReadAuditEvent{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		q := `
SELECT id, org_id, ontology, channel, operation, actor, actor_roles, ip_addr, object_type, object_pk,
       sensitivity, markings, query_hash, returned_count, sample_pks, redacted_fields, outcome, metadata,
       purpose_id, emergency_session_id, prev_hash, entry_hash, hash_alg, recorded_at
FROM audit.read_log
WHERE org_id = $1`
		args := []any{orgID}
		if f.Ontology != "" {
			args = append(args, f.Ontology)
			q += fmt.Sprintf(" AND ontology = $%d", len(args))
		}
		if f.Channel != "" {
			args = append(args, strings.ToLower(strings.TrimSpace(f.Channel)))
			q += fmt.Sprintf(" AND channel = $%d", len(args))
		}
		if f.Actor != "" {
			args = append(args, f.Actor)
			q += fmt.Sprintf(" AND actor = $%d", len(args))
		}
		if len(f.ObjectTypes) > 0 {
			args = append(args, f.ObjectTypes)
			q += fmt.Sprintf(" AND object_type = ANY($%d::text[])", len(args))
		} else if f.ObjectType != "" {
			args = append(args, f.ObjectType)
			q += fmt.Sprintf(" AND object_type = $%d", len(args))
		}
		if f.ObjectPK != "" {
			args = append(args, f.ObjectPK)
			q += fmt.Sprintf(" AND object_pk = $%d", len(args))
		}
		if f.Operation != "" {
			args = append(args, strings.ToUpper(f.Operation))
			q += fmt.Sprintf(" AND operation = $%d", len(args))
		}
		if f.Outcome != "" {
			args = append(args, strings.ToUpper(f.Outcome))
			q += fmt.Sprintf(" AND outcome = $%d", len(args))
		}
		if f.PurposeID != "" {
			args = append(args, f.PurposeID)
			q += fmt.Sprintf(" AND purpose_id = $%d", len(args))
		}
		if f.EmergencySessionID != "" {
			args = append(args, f.EmergencySessionID)
			q += fmt.Sprintf(" AND emergency_session_id = $%d", len(args))
		}
		if f.From != nil {
			args = append(args, *f.From)
			q += fmt.Sprintf(" AND recorded_at >= $%d", len(args))
		}
		if f.To != nil {
			args = append(args, *f.To)
			q += fmt.Sprintf(" AND recorded_at <= $%d", len(args))
		}
		args = append(args, limit)
		q += fmt.Sprintf(" ORDER BY recorded_at DESC, id DESC LIMIT $%d", len(args))

		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev ReadAuditEvent
			var meta []byte
			var purposeID, emergencyID *string
			if err := rows.Scan(
				&ev.ID, &ev.OrgID, &ev.Ontology, &ev.Channel, &ev.Operation, &ev.Actor, &ev.ActorRoles,
				&ev.IPAddr, &ev.ObjectType, &ev.ObjectPK, &ev.Sensitivity, &ev.Markings, &ev.QueryHash,
				&ev.ReturnedCount, &ev.SamplePKs, &ev.RedactedFields, &ev.Outcome, &meta,
				&purposeID, &emergencyID, &ev.PrevHash, &ev.EntryHash, &ev.HashAlg, &ev.RecordedAt,
			); err != nil {
				return err
			}
			if purposeID != nil {
				ev.PurposeID = *purposeID
			}
			if emergencyID != nil {
				ev.EmergencySessionID = *emergencyID
			}
			if len(meta) > 0 && string(meta) != "{}" {
				_ = json.Unmarshal(meta, &ev.Metadata)
			}
			out = append(out, ev)
		}
		return rows.Err()
	})
	return out, err
}

// ReadAuditModeForOrg returns the effective read audit mode for orgID (DB policy overrides env when all_sync).
func (s *PGReadAuditStore) ReadAuditModeForOrg(ctx context.Context, orgID string) string {
	base := ModeFromEnv()
	if base == ModeAllSync || s == nil || s.Pool == nil {
		return base
	}
	if strings.TrimSpace(orgID) == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	ctx = tenant.WithOrg(ctx, orgID)
	var mode string
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT read_audit_mode FROM iam.audit_retention_policy WHERE org_id = $1`, orgID).Scan(&mode)
	})
	if err == nil && strings.EqualFold(mode, ModeAllSync) {
		return ModeAllSync
	}
	return base
}

// MemoryReadAuditStore is a concurrency-safe in-memory ReadAuditStore for unit tests.
type MemoryReadAuditStore struct {
	mu     sync.RWMutex
	events []ReadAuditEvent
}

// NewMemoryReadAuditStore creates an empty MemoryReadAuditStore.
func NewMemoryReadAuditStore() *MemoryReadAuditStore {
	return &MemoryReadAuditStore{}
}

func (m *MemoryReadAuditStore) RecordRead(ctx context.Context, evt ReadAuditEvent) (*ReadAuditEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(evt.OrgID) == "" {
		evt.OrgID = tenant.OrgFrom(ctx)
	}
	normalizeReadEvent(&evt)
	var prev string
	var prevTime time.Time
	for i := len(m.events) - 1; i >= 0; i-- {
		if m.events[i].OrgID == evt.OrgID {
			prev = m.events[i].EntryHash
			prevTime = m.events[i].RecordedAt
			break
		}
	}
	if !prevTime.IsZero() && !evt.RecordedAt.After(prevTime) {
		evt.RecordedAt = prevTime.Add(time.Microsecond)
	}
	evt.PrevHash = prev
	if evt.HashAlg == "" {
		evt.HashAlg = ontocrypto.DefaultHashAlg()
	} else {
		evt.HashAlg = ontocrypto.NormalizeHashAlg(evt.HashAlg)
	}
	evt.EntryHash = ComputeReadLogHash(evt)
	m.events = append(m.events, evt)
	cp := evt
	return &cp, nil
}

func (m *MemoryReadAuditStore) ListReads(ctx context.Context, f ReadAuditFilter) ([]ReadAuditEvent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	orgID := strings.TrimSpace(f.OrgID)
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
	}
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	out := []ReadAuditEvent{}
	for i := len(m.events) - 1; i >= 0; i-- {
		ev := m.events[i]
		if ev.OrgID != orgID {
			continue
		}
		if f.Ontology != "" && ev.Ontology != f.Ontology {
			continue
		}
		if f.Channel != "" && !strings.EqualFold(ev.Channel, f.Channel) {
			continue
		}
		if f.Actor != "" && ev.Actor != f.Actor {
			continue
		}
		if len(f.ObjectTypes) > 0 {
			matchedType := false
			for _, candidate := range f.ObjectTypes {
				if ev.ObjectType == candidate {
					matchedType = true
					break
				}
			}
			if !matchedType {
				continue
			}
		} else if f.ObjectType != "" && ev.ObjectType != f.ObjectType {
			continue
		}
		if f.ObjectPK != "" && ev.ObjectPK != f.ObjectPK {
			continue
		}
		if f.Operation != "" && !strings.EqualFold(ev.Operation, f.Operation) {
			continue
		}
		if f.Outcome != "" && !strings.EqualFold(ev.Outcome, f.Outcome) {
			continue
		}
		if f.PurposeID != "" && ev.PurposeID != f.PurposeID {
			continue
		}
		if f.EmergencySessionID != "" && ev.EmergencySessionID != f.EmergencySessionID {
			continue
		}
		if f.From != nil && ev.RecordedAt.Before(*f.From) {
			continue
		}
		if f.To != nil && ev.RecordedAt.After(*f.To) {
			continue
		}
		out = append(out, ev)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func normalizeReadEvent(evt *ReadAuditEvent) {
	if evt.ID == "" {
		evt.ID = "rlog_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if evt.OrgID == "" {
		evt.OrgID = tenant.DefaultOrgID
	}
	if evt.Channel == "" {
		evt.Channel = "rest"
	}
	evt.Operation = strings.ToUpper(strings.TrimSpace(evt.Operation))
	if evt.Operation == "" {
		evt.Operation = "GET"
	}
	if evt.Outcome == "" {
		evt.Outcome = "ALLOWED"
	}
	if evt.ActorRoles == nil {
		evt.ActorRoles = []string{}
	}
	if evt.Markings == nil {
		evt.Markings = []string{}
	}
	if evt.SamplePKs == nil {
		evt.SamplePKs = []string{}
	} else if len(evt.SamplePKs) > MaxSamplePKs {
		evt.SamplePKs = evt.SamplePKs[:MaxSamplePKs]
	}
	if evt.RedactedFields == nil {
		evt.RedactedFields = []string{}
	}
	if evt.RecordedAt.IsZero() {
		evt.RecordedAt = time.Now().UTC()
	}
	evt.RecordedAt = evt.RecordedAt.UTC().Truncate(time.Microsecond)
}
