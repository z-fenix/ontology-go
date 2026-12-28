package iam

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

const HeaderJustification = audit.HeaderJustification

// CheckpointPolicy configures mandatory justification rules for sensitive operations.
type CheckpointPolicy struct {
	ID                   string    `json:"id"`
	OrgID                string    `json:"orgId"`
	APIName              string    `json:"apiName"`
	DisplayName          string    `json:"displayName"`
	ScopeKind            string    `json:"scopeKind"` // COMPLIANCE_EXPORT | ACTION_HIGH_RISK | SENSITIVE_READ | JIT_ELEVATION | SECRET_ACCESS
	TargetPattern        string    `json:"targetPattern"`
	MinClearance         string    `json:"minClearance,omitempty"`
	RequireJustification bool      `json:"requireJustification"`
	MinLength            int       `json:"minLength"`
	Enabled              bool      `json:"enabled"`
	UpdatedBy            string    `json:"updatedBy,omitempty"`
	CreatedAt            time.Time `json:"createdAt"`
	UpdatedAt            time.Time `json:"updatedAt"`
}

// CheckpointEvent is one immutable SHA-256 hash-chained justification audit record.
type CheckpointEvent struct {
	ID            string         `json:"id"`
	OrgID         string         `json:"orgId"`
	PolicyID      string         `json:"policyId,omitempty"`
	ScopeKind     string         `json:"scopeKind"`
	Actor         string         `json:"actor"`
	ActorRoles    []string       `json:"actorRoles"`
	ResourceType  string         `json:"resourceType,omitempty"`
	ResourceID    string         `json:"resourceId,omitempty"`
	ActionName    string         `json:"actionName,omitempty"`
	Justification string         `json:"justification"`
	Outcome       string         `json:"outcome"` // ALLOWED | DENIED
	Metadata      map[string]any `json:"metadata,omitempty"`
	PrevHash      string         `json:"prevHash"`
	EntryHash     string         `json:"entryHash"`
	HashAlg       string         `json:"hashAlg,omitempty"`
	RecordedAt    time.Time      `json:"recordedAt"`
}

// JITElevation represents a timed Just-In-Time temporary privilege elevation request and lifecycle.
type JITElevation struct {
	ID               string     `json:"id"`
	OrgID            string     `json:"orgId"`
	RequesterID      string     `json:"requesterId"`
	RequesterName    string     `json:"requesterName"`
	TargetRoles      []string   `json:"targetRoles"`
	TargetClearance  string     `json:"targetClearance,omitempty"`
	TargetMarkings   []string   `json:"targetMarkings"`
	DurationMinutes  int        `json:"durationMinutes"`
	Justification    string     `json:"justification"`
	Status           string     `json:"status"` // PENDING | ACTIVE | EXPIRED | REVOKED | REJECTED
	ApproverID       string     `json:"approverId,omitempty"`
	DecisionNote     string     `json:"decisionNote,omitempty"`
	ActivatedAt      *time.Time `json:"activatedAt,omitempty"`
	ExpiresAt        *time.Time `json:"expiresAt,omitempty"`
	RevokedAt        *time.Time `json:"revokedAt,omitempty"`
	RemainingSeconds int64      `json:"remainingSeconds,omitempty"`
	CreatedAt        time.Time  `json:"createdAt"`
	UpdatedAt        time.Time  `json:"updatedAt"`
}

// SecretAuditRecord captures a row from oms.secret_audit for compliance bundle export.
type SecretAuditRecord struct {
	ID         int64     `json:"id"`
	OrgID      string    `json:"orgId"`
	SecretName string    `json:"secretName"`
	Action     string    `json:"action"`
	Actor      string    `json:"actor"`
	Consumer   string    `json:"consumer"`
	Detail     string    `json:"detail"`
	PrevHash   string    `json:"prevHash,omitempty"`
	EntryHash  string    `json:"entryHash,omitempty"`
	HashAlg    string    `json:"hashAlg,omitempty"`
	RecordedAt time.Time `json:"recordedAt"`
}

// AuditRetentionPolicy configures per-tenant audit retention (>= 180 days statutory floor),
// automatic S3 Parquet cold-archiving schedule, and read audit mode.
type AuditRetentionPolicy struct {
	OrgID               string    `json:"orgId"`
	RetentionDays       int       `json:"retentionDays"`
	ArchiveS3Prefix     string    `json:"archiveS3Prefix,omitempty"`
	AutoArchiveEnabled  bool      `json:"autoArchiveEnabled"`
	ArchiveCron         string    `json:"archiveCron"`
	PruneAfterArchive   bool      `json:"pruneAfterArchive"`
	ArchiveStorageReady bool      `json:"archiveStorageReady"`
	ReadAuditMode       string    `json:"readAuditMode"` // sensitive | all_sync
	UpdatedBy           string    `json:"updatedBy,omitempty"`
	UpdatedAt           time.Time `json:"updatedAt"`
}

// AuditLedgerStatus reports SHA-256 / SM3 chain verification status, per-algorithm row counts, and time bounds for one compliance ledger.
type AuditLedgerStatus struct {
	Table         string         `json:"table"`
	TotalRows     int            `json:"totalRows"`
	HashedRows    int            `json:"hashedRows"`
	HashAlgCounts map[string]int `json:"hashAlgCounts,omitempty"`
	ChainVerified bool           `json:"chainVerified"`
	OldestRecord  *time.Time     `json:"oldestRecord,omitempty"`
	NewestRecord  *time.Time     `json:"newestRecord,omitempty"`
	LatestHash    string         `json:"latestHash,omitempty"`
	LatestHashAlg string         `json:"latestHashAlg,omitempty"`
}

// AuditIntegrityReport summarizes SHA-256 / SM3 tamper-evidence across all 4 compliance audit ledgers.
type AuditIntegrityReport struct {
	OrgID            string              `json:"orgId"`
	VerifiedAt       time.Time           `json:"verifiedAt"`
	AllChainsValid   bool                `json:"allChainsValid"`
	RetentionDays    int                 `json:"retentionDays"`
	ReadAuditMode    string              `json:"readAuditMode"`
	MinRetentionDays int                 `json:"minRetentionDays"`
	CryptoProfile    string              `json:"cryptoProfile"`
	ActiveHashAlg    string              `json:"activeHashAlg"`
	Cipher           string              `json:"cipher"`
	JWTSigningAlg    string              `json:"jwtSigningAlg"`
	ActiveKID        string              `json:"activeKid,omitempty"`
	Ledgers          []AuditLedgerStatus `json:"ledgers"`
}

// CryptoProfileBaseline describes the active deployment cryptographic baseline and audit-ledger algorithm distribution.
type CryptoProfileBaseline struct {
	Profile              string              `json:"profile"` // standard | gm
	Cipher               string              `json:"cipher"`  // AES-256-GCM | SM4-GCM
	CipherPrefix         string              `json:"cipherPrefix"`
	KMSProvider          string              `json:"kmsProvider"` // local | vault_transit | http_kms
	KMSKeyID             string              `json:"kmsKeyId,omitempty"`
	KMSEnvelopeActive    bool                `json:"kmsEnvelopeActive"`
	KMSFormat            string              `json:"kmsFormat,omitempty"`
	HashAlg              string              `json:"hashAlg"`       // SHA256 | SM3
	JWTSigningAlg        string              `json:"jwtSigningAlg"` // RS256 | ES256 | SM2
	ActiveKID            string              `json:"activeKid,omitempty"`
	SupportedSigningAlgs []string            `json:"supportedSigningAlgs"`
	GMSelfTestPassed     bool                `json:"gmSelfTestPassed"`
	AllChainsValid       bool                `json:"allChainsValid"`
	TotalByHashAlg       map[string]int      `json:"totalByHashAlg"`
	Ledgers              []AuditLedgerStatus `json:"ledgers"`
	CheckedAt            time.Time           `json:"checkedAt"`
}

// PurgeResult summarizes an authorized expired-audit purge (or dry-run) respecting the >=180-day floor.
type PurgeResult struct {
	OrgID          string           `json:"orgId"`
	DryRun         bool             `json:"dryRun"`
	RetentionDays  int              `json:"retentionDays"`
	Cutoff         time.Time        `json:"cutoff"`
	DeletedByTable map[string]int64 `json:"deletedByTable"`
	TotalDeleted   int64            `json:"totalDeleted"`
	AnchorCreated  bool             `json:"anchorCreated"`
}

// ErasureReceipt is an immutable tamper-evident record proving physical erasure of an Object or IAM User.
type ErasureReceipt = audit.ErasureReceipt

// ComplianceBundleManifest is written as manifest.json inside every exported compliance ZIP archive.
type ComplianceBundleManifest struct {
	SchemaVersion string                      `json:"schemaVersion"`
	OrgID         string                      `json:"orgId"`
	ExportedBy    string                      `json:"exportedBy"`
	ExportedAt    string                      `json:"exportedAt"`
	Justification string                      `json:"justification"`
	WindowFrom    string                      `json:"windowFrom,omitempty"`
	WindowTo      string                      `json:"windowTo,omitempty"`
	Watermark     string                      `json:"watermark"`
	CryptoProfile string                      `json:"cryptoProfile,omitempty"`
	HashAlg       string                      `json:"hashAlg,omitempty"`
	SignatureFile string                      `json:"signatureFile,omitempty"`
	SignatureAlg  string                      `json:"signatureAlg,omitempty"`
	SignerKID     string                      `json:"signerKid,omitempty"`
	ChainVerified bool                        `json:"chainVerified"`
	Files         map[string]ComplianceDigest `json:"files"`
	BundleSHA256  string                      `json:"bundleSha256"`
	BundleDigest  string                      `json:"bundleDigest,omitempty"`
}

// ComplianceDigest records the SHA-256 (and native SM3/SHA-256) digest and row count of one file in a compliance ZIP archive.
type ComplianceDigest struct {
	SHA256 string `json:"sha256"`
	Digest string `json:"digest,omitempty"`
	Bytes  int    `json:"bytes"`
	Rows   int    `json:"rows"`
}

// ComplianceStore abstracts PostgreSQL (strict PG 19 RLS) and in-memory persistence for Checkpoints, JIT, and Export.
type ComplianceStore interface {
	ListCheckpointPolicies(ctx context.Context, orgID string) ([]CheckpointPolicy, error)
	UpsertCheckpointPolicy(ctx context.Context, pol CheckpointPolicy) (*CheckpointPolicy, error)
	DeleteCheckpointPolicy(ctx context.Context, orgID, id string) error

	AppendCheckpointEvent(ctx context.Context, evt CheckpointEvent) (*CheckpointEvent, error)
	ListCheckpointEvents(ctx context.Context, orgID string, from, to *time.Time, limit int) ([]CheckpointEvent, error)

	CreateJITElevation(ctx context.Context, jit JITElevation) (*JITElevation, error)
	GetJITElevation(ctx context.Context, orgID, id string) (*JITElevation, error)
	ListJITElevations(ctx context.Context, orgID, requesterFilter, status string, from, to *time.Time, limit int) ([]JITElevation, error)
	ListActiveJITElevations(ctx context.Context, orgID, userID, username string) ([]JITElevation, error)
	DecideJITElevation(ctx context.Context, orgID, id, approver, decision, note string) (*JITElevation, error)
	RevokeJITElevation(ctx context.Context, orgID, id, actor, note string) (*JITElevation, error)
	SweepExpiredJIT(ctx context.Context) (int64, error)

	ListSecretAudits(ctx context.Context, orgID string, from, to *time.Time, limit int) ([]SecretAuditRecord, error)

	// Read-access audit ledger, >=180-day retention policy & authorized expired purge
	RecordReadAudit(ctx context.Context, evt audit.ReadAuditEvent) (*audit.ReadAuditEvent, error)
	ListReadAudits(ctx context.Context, f audit.ReadAuditFilter) ([]audit.ReadAuditEvent, error)
	GetRetentionPolicy(ctx context.Context, orgID string) (*AuditRetentionPolicy, error)
	UpsertRetentionPolicy(ctx context.Context, pol AuditRetentionPolicy) (*AuditRetentionPolicy, error)
	PurgeExpiredAudits(ctx context.Context, orgID, actor string, dryRun bool) (*PurgeResult, error)

	// Immutable physical data erasure receipts
	InsertErasureReceipt(ctx context.Context, rec ErasureReceipt) (*ErasureReceipt, error)
	ListErasureReceipts(ctx context.Context, orgID string, limit int) ([]ErasureReceipt, error)
	DeleteUserDomainMemories(ctx context.Context, orgID, userID, username string) (int64, error)
}

var ErrComplianceNotFound = errors.New("compliance resource not found")

// ComputeCheckpointHash computes the deterministic SHA-256 or SM3 chain link for a CheckpointEvent.
// Timestamps are canonicalized to UTC microsecond precision to match PostgreSQL TIMESTAMPTZ storage.
func ComputeCheckpointHash(e CheckpointEvent) string {
	return audit.ComputeCheckpointHashWithAlg(
		e.HashAlg, e.PrevHash, e.OrgID, e.ScopeKind, e.Actor, e.ResourceType, e.ResourceID,
		e.ActionName, e.Justification, e.Outcome, e.RecordedAt,
	)
}

// VerifyCheckpointChain checks SHA-256 link integrity across chronological events.
func VerifyCheckpointChain(events []CheckpointEvent) bool {
	if len(events) == 0 {
		return true
	}
	ordered := make([]CheckpointEvent, len(events))
	copy(ordered, events)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].RecordedAt.Equal(ordered[j].RecordedAt) {
			return ordered[i].ID < ordered[j].ID
		}
		return ordered[i].RecordedAt.Before(ordered[j].RecordedAt)
	})
	for i, ev := range ordered {
		if ev.EntryHash != ComputeCheckpointHash(ev) {
			return false
		}
		if i > 0 && ev.PrevHash != "" && ev.PrevHash != ordered[i-1].EntryHash {
			return false
		}
	}
	return true
}

// VerifyIAMAuditChain verifies SHA-256 hash-chain integrity across chronological iam.audit_log rows.
// Pre-migration legacy rows with empty EntryHash are skipped so upgraded databases remain verifiable.
func VerifyIAMAuditChain(logs []AuditLog) bool {
	if len(logs) == 0 {
		return true
	}
	byChain := map[string][]AuditLog{}
	for _, lg := range logs {
		chainOrg := lg.OrgID
		if chainOrg == "" {
			chainOrg = platformOrgID
		}
		byChain[chainOrg] = append(byChain[chainOrg], lg)
	}
	for _, group := range byChain {
		sort.Slice(group, func(i, j int) bool {
			if group[i].CreatedAt.Equal(group[j].CreatedAt) {
				return group[i].ID < group[j].ID
			}
			return group[i].CreatedAt.Before(group[j].CreatedAt)
		})
		var lastHashed string
		for _, lg := range group {
			if lg.EntryHash == "" {
				continue
			}
			want := audit.ComputeIAMAuditHashWithAlg(
				lg.HashAlg, lg.PrevHash, lg.OrgID, lg.ActorID, lg.Action, lg.TargetType, lg.TargetID, lg.Outcome, lg.IPAddr, lg.CreatedAt,
			)
			if lg.EntryHash != want {
				return false
			}
			if lastHashed != "" && lg.PrevHash != "" && lg.PrevHash != lastHashed {
				return false
			}
			lastHashed = lg.EntryHash
		}
	}
	return true
}

// VerifySecretAuditChain verifies SHA-256 hash-chain integrity across chronological oms.secret_audit rows.
func VerifySecretAuditChain(entries []SecretAuditRecord) bool {
	if len(entries) == 0 {
		return true
	}
	ordered := make([]SecretAuditRecord, len(entries))
	copy(ordered, entries)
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
		want := audit.ComputeSecretAuditHashWithAlg(
			ev.HashAlg, ev.PrevHash, ev.OrgID, ev.SecretName, ev.Action, ev.Actor, ev.Consumer, ev.Detail, ev.RecordedAt,
		)
		if ev.EntryHash != want {
			return false
		}
		if lastHashed != "" && ev.PrevHash != "" && ev.PrevHash != lastHashed {
			return false
		}
		lastHashed = ev.EntryHash
	}
	return true
}

// ComputeErasureReceiptSHA256 computes a deterministic tamper-evident digest over an ErasureReceipt.
func ComputeErasureReceiptSHA256(r ErasureReceipt) string {
	return audit.ComputeErasureReceiptSHA256(r)
}

// StartJITExpirySweeper periodically transitions expired ACTIVE JIT elevations to EXPIRED.
func (s *Service) StartJITExpirySweeper(ctx context.Context, interval time.Duration) {
	if s.Compliance == nil {
		return
	}
	if interval <= 0 {
		interval = 15 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, _ = s.Compliance.SweepExpiredJIT(ctx)
		}
	}
}

// EvaluateAndRecordCheckpoint enforces matching active CheckpointPolicies for scopeKind and logs a hash-chained event.
// Returns HTTP 428 JUSTIFICATION_REQUIRED when justification is missing or shorter than policy minLength.
func (s *Service) EvaluateAndRecordCheckpoint(
	ctx context.Context,
	res *ResolvedIdentity,
	scopeKind, resourceType, resourceID, actionName, justification string,
	metadata map[string]any,
) (*CheckpointEvent, int, string, error) {
	if s.Compliance == nil {
		return nil, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", errors.New("compliance store is not configured")
	}
	orgID := res.User.OrgID
	ctx = tenant.WithOrg(ctx, orgID)
	policies, err := s.Compliance.ListCheckpointPolicies(ctx, orgID)
	if err != nil {
		return nil, http.StatusInternalServerError, "CHECKPOINT_POLICY_FAILED", err
	}
	required := false
	minLen := 6
	matchedPolID := ""
	for _, pol := range policies {
		if !pol.Enabled || !strings.EqualFold(pol.ScopeKind, scopeKind) {
			continue
		}
		if pol.RequireJustification {
			required = true
			if pol.MinLength > minLen {
				minLen = pol.MinLength
			}
			if matchedPolID == "" {
				matchedPolID = pol.ID
			}
		}
	}
	// Built-in baseline safety for compliance export, JIT elevation & physical data erasure even if no custom policy row exists yet.
	if scopeKind == "COMPLIANCE_EXPORT" || scopeKind == "JIT_ELEVATION" {
		required = true
	}
	if scopeKind == "DATA_ERASURE" {
		required = true
		if minLen < 12 {
			minLen = 12
		}
	}
	trimmed := strings.TrimSpace(justification)
	if required && len([]rune(trimmed)) < minLen {
		return nil, http.StatusPreconditionRequired, "JUSTIFICATION_REQUIRED",
			fmt.Errorf("mandatory compliance justification (X-Justification) must be at least %d characters for %s", minLen, scopeKind)
	}
	if trimmed == "" {
		trimmed = "(no justification required by policy)"
	}
	evt, err := s.Compliance.AppendCheckpointEvent(ctx, CheckpointEvent{
		OrgID:         orgID,
		PolicyID:      matchedPolID,
		ScopeKind:     scopeKind,
		Actor:         res.User.Username,
		ActorRoles:    res.Roles,
		ResourceType:  resourceType,
		ResourceID:    resourceID,
		ActionName:    actionName,
		Justification: trimmed,
		Outcome:       "ALLOWED",
		Metadata:      metadata,
		RecordedAt:    time.Now().UTC(),
	})
	if err != nil {
		return nil, http.StatusInternalServerError, "CHECKPOINT_RECORD_FAILED", err
	}
	return evt, http.StatusCreated, "", nil
}

// BuildComplianceExportZIP generates a watermarked, SHA-256-manifested compliance archive ZIP over [from, to].
func (s *Service) BuildComplianceExportZIP(
	ctx context.Context,
	res *ResolvedIdentity,
	justification string,
	from, to *time.Time,
) ([]byte, *ComplianceBundleManifest, error) {
	orgID := res.User.OrgID
	ctx = tenant.WithOrg(ctx, orgID)

	auditOrg := orgID
	if orgID == platformOrgID {
		auditOrg = "" // events without an organization (sign-ins with unknown names) belong in the platform's bundle
	}
	iamLogs, err := s.Store.ListAuditLogs(ctx, auditOrg, 500, "", "")
	if err != nil {
		return nil, nil, err
	}
	filteredAudit := make([]AuditLog, 0, len(iamLogs))
	for _, lg := range iamLogs {
		if lg.OrgID != orgID && !(lg.OrgID == "" && orgID == platformOrgID) {
			continue
		}
		if from != nil && lg.CreatedAt.Before(*from) {
			continue
		}
		if to != nil && lg.CreatedAt.After(*to) {
			continue
		}
		filteredAudit = append(filteredAudit, lg)
	}
	ckEvents, err := s.Compliance.ListCheckpointEvents(ctx, orgID, from, to, 1000)
	if err != nil {
		return nil, nil, err
	}
	jitRows, err := s.Compliance.ListJITElevations(ctx, orgID, "", "", from, to, 1000)
	if err != nil {
		return nil, nil, err
	}
	secAudits, err := s.Compliance.ListSecretAudits(ctx, orgID, from, to, 1000)
	if err != nil {
		secAudits = []SecretAuditRecord{}
	}
	readAudits, err := s.Compliance.ListReadAudits(ctx, audit.ReadAuditFilter{
		OrgID: orgID, From: from, To: to, Limit: 1000,
	})
	if err != nil {
		readAudits = []audit.ReadAuditEvent{}
	}

	now := time.Now().UTC()
	watermark := fmt.Sprintf("ONTOLOGY-COMPLIANCE|%s|%s|%s", orgID, res.User.Username, now.Format(time.RFC3339))

	toJSONL := func(items []any) []byte {
		var b bytes.Buffer
		for _, it := range items {
			line, _ := json.Marshal(it)
			b.Write(line)
			b.WriteByte('\n')
		}
		return b.Bytes()
	}

	auditAny := make([]any, len(filteredAudit))
	for i, v := range filteredAudit {
		auditAny[i] = v
	}
	ckAny := make([]any, len(ckEvents))
	for i, v := range ckEvents {
		ckAny[i] = v
	}
	jitAny := make([]any, len(jitRows))
	for i, v := range jitRows {
		jitAny[i] = v
	}
	secAny := make([]any, len(secAudits))
	for i, v := range secAudits {
		secAny[i] = v
	}
	readAny := make([]any, len(readAudits))
	for i, v := range readAudits {
		readAny[i] = v
	}

	fileData := map[string]struct {
		bytes []byte
		rows  int
	}{
		"iam_audit_log.jsonl":     {toJSONL(auditAny), len(auditAny)},
		"checkpoint_events.jsonl": {toJSONL(ckAny), len(ckAny)},
		"jit_elevations.jsonl":    {toJSONL(jitAny), len(jitAny)},
		"secret_audit.jsonl":      {toJSONL(secAny), len(secAny)},
		"read_audit_log.jsonl":    {toJSONL(readAny), len(readAny)},
	}

	allChainsOK := VerifyCheckpointChain(ckEvents) &&
		VerifyIAMAuditChain(filteredAudit) &&
		VerifySecretAuditChain(secAudits) &&
		audit.VerifyReadLogChain(readAudits)

	prof := s.Box.Profile()
	hashAlg := prof.DefaultHashAlg()
	s.keyMu.RLock()
	sk, signer := s.activeKey, s.activeSign
	s.keyMu.RUnlock()

	sigFile := "signature.sig"
	sigAlg := ""
	signerKID := ""
	if sk != nil {
		sigAlg = sk.Alg
		signerKID = sk.KID
		if sk.Alg == ontocrypto.AlgSM2 {
			sigFile = "signature.sm2"
		}
	}

	manifest := &ComplianceBundleManifest{
		SchemaVersion: "1.2",
		OrgID:         orgID,
		ExportedBy:    res.User.Username,
		ExportedAt:    now.Format(time.RFC3339),
		Justification: justification,
		Watermark:     watermark,
		CryptoProfile: string(prof),
		HashAlg:       hashAlg,
		SignatureFile: sigFile,
		SignatureAlg:  sigAlg,
		SignerKID:     signerKID,
		ChainVerified: allChainsOK,
		Files:         map[string]ComplianceDigest{},
	}
	if from != nil {
		manifest.WindowFrom = from.UTC().Format(time.RFC3339)
	}
	if to != nil {
		manifest.WindowTo = to.UTC().Format(time.RFC3339)
	}

	fileNames := []string{"iam_audit_log.jsonl", "checkpoint_events.jsonl", "jit_elevations.jsonl", "secret_audit.jsonl", "read_audit_log.jsonl"}
	bundleHash := sha256.New()
	bundleHash.Write([]byte(watermark))
	nativeBundleHash := ontocrypto.NewHash(hashAlg)
	nativeBundleHash.Write([]byte(watermark))
	for _, fn := range fileNames {
		fd := fileData[fn]
		sum := sha256.Sum256(fd.bytes)
		hexSum := hex.EncodeToString(sum[:])
		nativeHex := ontocrypto.HashHex(hashAlg, fd.bytes)
		manifest.Files[fn] = ComplianceDigest{SHA256: hexSum, Digest: nativeHex, Bytes: len(fd.bytes), Rows: fd.rows}
		bundleHash.Write([]byte(fn + ":" + hexSum + "\n"))
		nativeBundleHash.Write([]byte(fn + ":" + nativeHex + "\n"))
	}
	manifest.BundleSHA256 = hex.EncodeToString(bundleHash.Sum(nil))
	manifest.BundleDigest = hex.EncodeToString(nativeBundleHash.Sum(nil))
	manifestBytes, _ := json.MarshalIndent(manifest, "", "  ")

	var sigBytes []byte
	if sk != nil && signer != nil {
		sigDoc, resolvedSigFile, serr := signManifestBytes(sk, signer, hashAlg, manifestBytes)
		if serr != nil {
			return nil, nil, fmt.Errorf("sign compliance bundle: %w", serr)
		}
		sigFile = resolvedSigFile
		sigBytes, _ = json.MarshalIndent(sigDoc, "", "  ")
	}

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for _, fn := range fileNames {
		w, err := zw.Create(fn)
		if err != nil {
			return nil, nil, err
		}
		if _, err := w.Write(fileData[fn].bytes); err != nil {
			return nil, nil, err
		}
	}
	mw, err := zw.Create("manifest.json")
	if err != nil {
		return nil, nil, err
	}
	if _, err := mw.Write(manifestBytes); err != nil {
		return nil, nil, err
	}
	if len(sigBytes) > 0 {
		sw, err := zw.Create(sigFile)
		if err != nil {
			return nil, nil, err
		}
		if _, err := sw.Write(sigBytes); err != nil {
			return nil, nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, nil, err
	}
	return zipBuf.Bytes(), manifest, nil
}

// VerifyAllAuditChains checks SHA-256 hash-chain integrity across all 4 Level-3 MLPS compliance ledgers.
func (s *Service) VerifyAllAuditChains(ctx context.Context, orgID string) (*AuditIntegrityReport, error) {
	if s.Compliance == nil {
		return nil, errors.New("compliance store is not configured")
	}
	if orgID == "" {
		orgID = platformOrgID
	}
	ctx = tenant.WithOrg(ctx, orgID)
	pol, err := s.Compliance.GetRetentionPolicy(ctx, orgID)
	if err != nil {
		pol = &AuditRetentionPolicy{OrgID: orgID, RetentionDays: audit.MinRetentionDays, ReadAuditMode: audit.ModeFromEnv()}
	}

	auditOrg := orgID
	if orgID == platformOrgID {
		auditOrg = ""
	}
	iamLogs, err := s.Store.ListAuditLogs(ctx, auditOrg, 500, "", "")
	if err != nil {
		return nil, err
	}
	filteredIAM := make([]AuditLog, 0, len(iamLogs))
	for _, lg := range iamLogs {
		if lg.OrgID == orgID || (lg.OrgID == "" && orgID == platformOrgID) {
			filteredIAM = append(filteredIAM, lg)
		}
	}
	secAudits, err := s.Compliance.ListSecretAudits(ctx, orgID, nil, nil, 1000)
	if err != nil {
		return nil, err
	}
	ckEvents, err := s.Compliance.ListCheckpointEvents(ctx, orgID, nil, nil, 1000)
	if err != nil {
		return nil, err
	}
	readEvents, err := s.Compliance.ListReadAudits(ctx, audit.ReadAuditFilter{OrgID: orgID, Limit: 1000})
	if err != nil {
		return nil, err
	}

	iamStatus := AuditLedgerStatus{Table: "iam.audit_log", TotalRows: len(filteredIAM), HashAlgCounts: map[string]int{}, ChainVerified: VerifyIAMAuditChain(filteredIAM)}
	for _, r := range filteredIAM {
		t := r.CreatedAt
		if r.EntryHash != "" {
			iamStatus.HashedRows++
			iamStatus.HashAlgCounts[ontocrypto.NormalizeHashAlg(r.HashAlg)]++
		}
		if iamStatus.OldestRecord == nil || t.Before(*iamStatus.OldestRecord) {
			cp := t
			iamStatus.OldestRecord = &cp
		}
		if iamStatus.NewestRecord == nil || t.After(*iamStatus.NewestRecord) {
			cp := t
			iamStatus.NewestRecord = &cp
			if r.EntryHash != "" {
				iamStatus.LatestHash = r.EntryHash
				iamStatus.LatestHashAlg = ontocrypto.NormalizeHashAlg(r.HashAlg)
			}
		}
	}

	secStatus := AuditLedgerStatus{Table: "oms.secret_audit", TotalRows: len(secAudits), HashAlgCounts: map[string]int{}, ChainVerified: VerifySecretAuditChain(secAudits)}
	for _, r := range secAudits {
		t := r.RecordedAt
		if r.EntryHash != "" {
			secStatus.HashedRows++
			secStatus.HashAlgCounts[ontocrypto.NormalizeHashAlg(r.HashAlg)]++
		}
		if secStatus.OldestRecord == nil || t.Before(*secStatus.OldestRecord) {
			cp := t
			secStatus.OldestRecord = &cp
		}
		if secStatus.NewestRecord == nil || t.After(*secStatus.NewestRecord) {
			cp := t
			secStatus.NewestRecord = &cp
			if r.EntryHash != "" {
				secStatus.LatestHash = r.EntryHash
				secStatus.LatestHashAlg = ontocrypto.NormalizeHashAlg(r.HashAlg)
			}
		}
	}

	ckStatus := AuditLedgerStatus{Table: "iam.checkpoint_event", TotalRows: len(ckEvents), HashAlgCounts: map[string]int{}, ChainVerified: VerifyCheckpointChain(ckEvents)}
	for _, r := range ckEvents {
		t := r.RecordedAt
		if r.EntryHash != "" {
			ckStatus.HashedRows++
			ckStatus.HashAlgCounts[ontocrypto.NormalizeHashAlg(r.HashAlg)]++
		}
		if ckStatus.OldestRecord == nil || t.Before(*ckStatus.OldestRecord) {
			cp := t
			ckStatus.OldestRecord = &cp
		}
		if ckStatus.NewestRecord == nil || t.After(*ckStatus.NewestRecord) {
			cp := t
			ckStatus.NewestRecord = &cp
			if r.EntryHash != "" {
				ckStatus.LatestHash = r.EntryHash
				ckStatus.LatestHashAlg = ontocrypto.NormalizeHashAlg(r.HashAlg)
			}
		}
	}

	readStatus := AuditLedgerStatus{Table: "audit.read_log", TotalRows: len(readEvents), HashAlgCounts: map[string]int{}, ChainVerified: audit.VerifyReadLogChain(readEvents)}
	for _, r := range readEvents {
		t := r.RecordedAt
		if r.EntryHash != "" {
			readStatus.HashedRows++
			readStatus.HashAlgCounts[ontocrypto.NormalizeHashAlg(r.HashAlg)]++
		}
		if readStatus.OldestRecord == nil || t.Before(*readStatus.OldestRecord) {
			cp := t
			readStatus.OldestRecord = &cp
		}
		if readStatus.NewestRecord == nil || t.After(*readStatus.NewestRecord) {
			cp := t
			readStatus.NewestRecord = &cp
			if r.EntryHash != "" {
				readStatus.LatestHash = r.EntryHash
				readStatus.LatestHashAlg = ontocrypto.NormalizeHashAlg(r.HashAlg)
			}
		}
	}

	ledgers := []AuditLedgerStatus{iamStatus, secStatus, ckStatus, readStatus}
	allValid := true
	for _, l := range ledgers {
		if !l.ChainVerified {
			allValid = false
		}
	}
	prof := s.Box.Profile()
	kid, signingAlg := s.ActiveSigningKeyInfo()
	return &AuditIntegrityReport{
		OrgID:            orgID,
		VerifiedAt:       time.Now().UTC(),
		AllChainsValid:   allValid,
		RetentionDays:    pol.RetentionDays,
		ReadAuditMode:    pol.ReadAuditMode,
		MinRetentionDays: audit.MinRetentionDays,
		CryptoProfile:    string(prof),
		ActiveHashAlg:    prof.DefaultHashAlg(),
		Cipher:           prof.CipherName(),
		JWTSigningAlg:    signingAlg,
		ActiveKID:        kid,
		Ledgers:          ledgers,
	}, nil
}

// CryptoProfileBaseline inspects the active cryptographic baseline, runs GM power-on self-test verification,
// and aggregates per-ledger SHA256 vs SM3 row counts for orgID.
func (s *Service) CryptoProfileBaseline(ctx context.Context, orgID string) (*CryptoProfileBaseline, error) {
	prof := s.Box.Profile()
	kid, signingAlg := s.ActiveSigningKeyInfo()
	selfTestOK := ontocrypto.SelfTest(ontocrypto.ProfileGM) == nil
	totals := map[string]int{
		ontocrypto.HashAlgSHA256: 0,
		ontocrypto.HashAlgSM3:    0,
	}
	var ledgers []AuditLedgerStatus
	allValid := true
	if s.Compliance != nil {
		if rep, err := s.VerifyAllAuditChains(ctx, orgID); err == nil && rep != nil {
			ledgers = rep.Ledgers
			allValid = rep.AllChainsValid
			for _, lg := range rep.Ledgers {
				for alg, cnt := range lg.HashAlgCounts {
					totals[alg] += cnt
				}
			}
		}
	}
	kmsProvider := string(ontocrypto.KMSProviderLocal)
	kmsKeyID := ""
	kmsEnvelope := false
	kmsFormat := string(prof.CipherPrefix()) + "<nonce+ct>"
	if w := s.Box.KMS(); w != nil {
		kmsProvider = string(w.Provider())
		kmsKeyID = w.KeyID()
		kmsEnvelope = true
		kmsFormat = "kms1:<b64url(wrappedDEK)>:" + string(prof.CipherPrefix()) + "<nonce+ct>"
	}
	return &CryptoProfileBaseline{
		Profile:              string(prof),
		Cipher:               prof.CipherName(),
		CipherPrefix:         string(prof.CipherPrefix()),
		KMSProvider:          kmsProvider,
		KMSKeyID:             kmsKeyID,
		KMSEnvelopeActive:    kmsEnvelope,
		KMSFormat:            kmsFormat,
		HashAlg:              prof.DefaultHashAlg(),
		JWTSigningAlg:        signingAlg,
		ActiveKID:            kid,
		SupportedSigningAlgs: []string{"RS256", "ES256", ontocrypto.AlgSM2},
		GMSelfTestPassed:     selfTestOK,
		AllChainsValid:       allValid,
		TotalByHashAlg:       totals,
		Ledgers:              ledgers,
		CheckedAt:            time.Now().UTC(),
	}, nil
}

// EraseUser irreversibly scrubs PII, credentials, MFA secrets, sessions, PATs, external links,
// and active privilege assignments for targetUserID while keeping audit actor references intact.
func (s *Service) EraseUser(
	ctx context.Context,
	actor *ResolvedIdentity,
	targetUserID, justification, ip, ua string,
) (*ErasureReceipt, int, string, error) {
	if s.Compliance == nil {
		return nil, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", errors.New("compliance store is not configured")
	}
	target, err := s.Store.GetUser(ctx, targetUserID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, http.StatusNotFound, "USER_NOT_FOUND", fmt.Errorf("user %q not found", targetUserID)
		}
		return nil, http.StatusInternalServerError, "USER_LOOKUP_FAILED", err
	}
	if target.ID == actor.User.ID {
		return nil, http.StatusBadRequest, "SELF_ERASURE_FORBIDDEN", errors.New("administrators cannot erase their own account")
	}
	if target.Status == UserStatusErased {
		return nil, http.StatusConflict, "USER_ALREADY_ERASED", fmt.Errorf("user %q is already erased", target.ID)
	}

	// Enforce mandatory DATA_ERASURE Checkpoint justification gate (HTTP 428).
	if _, st, code, err := s.EvaluateAndRecordCheckpoint(
		ctx, actor, "DATA_ERASURE", "IAMUser", target.ID, "erase_user", justification,
		map[string]any{"targetUsername": target.Username, "targetOrg": target.OrgID},
	); err != nil {
		return nil, st, code, err
	}

	// Protect against erasing the last active administrator in the target organization.
	isAdminIdentity := func(r *ResolvedIdentity) bool {
		if r == nil {
			return false
		}
		for _, role := range r.Roles {
			if role == "sys_admin" || role == "org_admin" || role == "platform_admin" {
				return true
			}
		}
		return false
	}
	targetRes, _ := s.ResolveIdentity(ctx, target.ID)
	if isAdminIdentity(targetRes) {
		orgUsers, uerr := s.Store.ListUsers(ctx, target.OrgID)
		if uerr != nil {
			return nil, http.StatusInternalServerError, "USER_LIST_FAILED", uerr
		}
		otherActiveAdmins := 0
		for _, cand := range orgUsers {
			if cand.ID == target.ID || cand.Status != UserStatusActive {
				continue
			}
			if cr, rerr := s.ResolveIdentity(ctx, cand.ID); rerr == nil && isAdminIdentity(cr) {
				otherActiveAdmins++
			}
		}
		if otherActiveAdmins == 0 {
			return nil, http.StatusConflict, "LAST_ADMIN_ERASURE_FORBIDDEN",
				errors.New("cannot erase the last active administrator in the organization")
		}
	}

	// Revoke active sessions, PATs, JIT elevations, external identities, groups, roles, and markings.
	activeSessions, _ := s.Store.ListSessions(ctx, target.ID, true)
	_ = s.Store.RevokeAllUserSessions(ctx, target.ID)

	pats, _ := s.Store.ListPATs(ctx, target.ID)
	revokedPATs := 0
	for _, p := range pats {
		if p.RevokedAt == nil {
			if err := s.Store.RevokePAT(ctx, p.ID); err == nil {
				revokedPATs++
			}
		}
	}

	orgCtx := tenant.WithOrg(ctx, target.OrgID)
	jits, _ := s.Compliance.ListJITElevations(orgCtx, target.OrgID, target.ID, "", nil, nil, 200)
	revokedJITs := 0
	for _, j := range jits {
		if j.Status == "PENDING" || j.Status == "ACTIVE" {
			if _, err := s.Compliance.RevokeJITElevation(orgCtx, target.OrgID, j.ID, actor.User.Username, "user physically erased"); err == nil {
				revokedJITs++
			}
		}
	}

	extIDs, _ := s.Store.ListUserIdentities(ctx, "", target.ID)
	unlinkedIdentities := 0
	for _, ei := range extIDs {
		if err := s.Store.DeleteUserIdentity(ctx, ei.ProviderID, ei.ExternalSubject); err == nil {
			unlinkedIdentities++
		}
	}

	removedRoles := 0
	if roles, err := s.Store.ListRoles(ctx, target.OrgID); err == nil {
		for _, role := range roles {
			if err := s.Store.RemoveRoleAssignment(ctx, role.ID, "user", target.ID); err == nil {
				removedRoles++
			}
		}
	}
	removedMarkings := 0
	if markings, err := s.Store.ListMarkings(ctx, target.OrgID); err == nil {
		for _, mk := range markings {
			if err := s.Store.RemoveMarkingAssignment(ctx, mk.ID, "user", target.ID); err == nil {
				removedMarkings++
			}
		}
	}
	_ = s.Store.SetUserGroups(ctx, target.ID, []string{})

	// Irreversibly scrub PII & credentials while preserving the ID & username reference for immutable audit ledgers.
	target.Email = ""
	target.Phone = ""
	target.DisplayName = "Erased User"
	target.AvatarURL = ""
	target.PrimaryGroupID = ""
	target.Clearance = ClearancePublic
	target.PasswordHash = ""
	target.MFAEnabled = false
	target.MFASecretEnc = nil
	target.MFARecoveryHashes = []string{}
	target.FailedLoginCount = 0
	target.LockedUntil = nil
	target.Status = UserStatusErased
	target.Attributes = map[string]any{"erased": true, "erasedAt": time.Now().UTC().Format(time.RFC3339)}
	if err := s.Store.UpsertUser(ctx, target); err != nil {
		return nil, http.StatusInternalServerError, "USER_SCRUB_FAILED", err
	}
	_, _ = s.SyncAllToOpenFGA(ctx)
	s.notifyIAM(ctx, "user_erased:"+target.Username)

	domainMemoriesDeleted, err := s.Compliance.DeleteUserDomainMemories(orgCtx, target.OrgID, target.ID, target.Username)
	if err != nil {
		return nil, http.StatusInternalServerError, "MEMORY_ERASURE_FAILED", err
	}

	summary := map[string]any{
		"username":              target.Username,
		"revokedSessions":       len(activeSessions),
		"revokedPats":           revokedPATs,
		"revokedJits":           revokedJITs,
		"unlinkedIdentities":    unlinkedIdentities,
		"removedRoles":          removedRoles,
		"removedMarkings":       removedMarkings,
		"domainMemoriesDeleted": domainMemoriesDeleted,
		"scrubbedFields":        []string{"email", "phone", "displayName", "avatarUrl", "passwordHash", "mfaSecret", "mfaRecoveryHashes", "attributes"},
	}
	receipt, err := s.Compliance.InsertErasureReceipt(orgCtx, ErasureReceipt{
		OrgID:          target.OrgID,
		TargetKind:     "USER",
		TargetID:       target.ID,
		Actor:          actor.User.Username,
		Justification:  strings.TrimSpace(justification),
		SuppressResync: false,
		Summary:        summary,
		RecordedAt:     time.Now().UTC(),
	})
	if err != nil {
		return nil, http.StatusInternalServerError, "RECEIPT_RECORD_FAILED", err
	}
	s.audit(ctx, target.OrgID, actor.User.Username, "user.erased", "user", target.ID, "SUCCESS", ip, ua, map[string]any{
		"receiptId":     receipt.ID,
		"receiptSha256": receipt.ReceiptSHA256,
		"username":      target.Username,
	})
	return receipt, http.StatusOK, "", nil
}

// ============================================================================
// HTTP Handlers mounted under /api/v1/iam/compliance/*
// ============================================================================

func (h *Handler) handleListCheckpointPolicies(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeJSON(w, http.StatusOK, map[string]any{"policies": []CheckpointPolicy{}})
		return
	}
	cc := callerFrom(r.Context())
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	list, err := h.Svc.Compliance.ListCheckpointPolicies(ctx, cc.Identity.User.OrgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "CHECKPOINT_LIST_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policies": list})
}

func (h *Handler) handleUpsertCheckpointPolicy(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeErr(w, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", "compliance store unavailable")
		return
	}
	cc := callerFrom(r.Context())
	var in CheckpointPolicy
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	in.OrgID = cc.Identity.User.OrgID
	in.UpdatedBy = cc.Identity.User.Username
	ctx := tenant.WithOrg(r.Context(), in.OrgID)
	saved, err := h.Svc.Compliance.UpsertCheckpointPolicy(ctx, in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "CHECKPOINT_SAVE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (h *Handler) handleDeleteCheckpointPolicy(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeErr(w, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", "compliance store unavailable")
		return
	}
	cc := callerFrom(r.Context())
	id := chi.URLParam(r, "id")
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	if err := h.Svc.Compliance.DeleteCheckpointPolicy(ctx, cc.Identity.User.OrgID, id); err != nil {
		if errors.Is(err, ErrComplianceNotFound) {
			writeErr(w, http.StatusNotFound, "NOT_FOUND", "checkpoint policy not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "CHECKPOINT_DELETE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (h *Handler) handleVerifyCheckpoint(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	var in struct {
		ScopeKind     string         `json:"scopeKind"`
		ResourceType  string         `json:"resourceType"`
		ResourceID    string         `json:"resourceId"`
		ActionName    string         `json:"actionName"`
		Justification string         `json:"justification"`
		Metadata      map[string]any `json:"metadata"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	just := strings.TrimSpace(in.Justification)
	if just == "" {
		just = strings.TrimSpace(r.Header.Get(HeaderJustification))
	}
	if in.ScopeKind == "" {
		in.ScopeKind = "ACTION_HIGH_RISK"
	}
	evt, status, code, err := h.Svc.EvaluateAndRecordCheckpoint(
		r.Context(), cc.Identity, in.ScopeKind, in.ResourceType, in.ResourceID, in.ActionName, just, in.Metadata,
	)
	if err != nil {
		writeErr(w, status, code, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, evt)
}

func (h *Handler) handleListCheckpointEvents(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeJSON(w, http.StatusOK, map[string]any{"events": []CheckpointEvent{}, "chainVerified": true})
		return
	}
	cc := callerFrom(r.Context())
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	from := parseOptionalRFC3339(r.URL.Query().Get("from"))
	to := parseOptionalRFC3339(r.URL.Query().Get("to"))
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	events, err := h.Svc.Compliance.ListCheckpointEvents(ctx, cc.Identity.User.OrgID, from, to, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "CHECKPOINT_EVENTS_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events":        events,
		"chainVerified": VerifyCheckpointChain(events),
	})
}

func (h *Handler) handleListJITElevations(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeJSON(w, http.StatusOK, map[string]any{"elevations": []JITElevation{}})
		return
	}
	cc := callerFrom(r.Context())
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	_, _ = h.Svc.Compliance.SweepExpiredJIT(ctx)
	requesterFilter := ""
	if !h.isAdmin(ctx) {
		requesterFilter = cc.Identity.User.ID
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	list, err := h.Svc.Compliance.ListJITElevations(ctx, cc.Identity.User.OrgID, requesterFilter, status, nil, nil, 100)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "JIT_LIST_FAILED", err.Error())
		return
	}
	type jitElevationView struct {
		JITElevation
		CanDecide             bool     `json:"canDecide"`
		CannotDecideReasons   []string `json:"cannotDecideReasons,omitempty"`
		CurrentStageAssignees []string `json:"currentStageAssignees,omitempty"`
	}
	callerIsAdmin := h.isAdmin(ctx)
	views := make([]jitElevationView, 0, len(list))
	for _, item := range list {
		v := jitElevationView{
			JITElevation:          item,
			CurrentStageAssignees: []string{"platform_admin", "org_admin"},
		}
		if strings.EqualFold(item.Status, "PENDING") {
			var reasons []string
			if item.RequesterID == cc.Identity.User.ID || strings.EqualFold(item.RequesterName, cc.Identity.User.Username) {
				reasons = append(reasons, "SELF_APPROVAL_FORBIDDEN")
			}
			if !callerIsAdmin {
				reasons = append(reasons, "STAGE_NOT_ASSIGNED")
			}
			v.CannotDecideReasons = reasons
			v.CanDecide = len(reasons) == 0
		}
		views = append(views, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"elevations": views, "total": len(views)})
}

func (h *Handler) handleListActiveJIT(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeJSON(w, http.StatusOK, map[string]any{"elevations": []JITElevation{}})
		return
	}
	cc := callerFrom(r.Context())
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	_, _ = h.Svc.Compliance.SweepExpiredJIT(ctx)
	list, err := h.Svc.Compliance.ListActiveJITElevations(ctx, cc.Identity.User.OrgID, cc.Identity.User.ID, cc.Identity.User.Username)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "JIT_ACTIVE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"elevations": list})
}

func (h *Handler) handleCreateJITElevation(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeErr(w, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", "compliance store unavailable")
		return
	}
	cc := callerFrom(r.Context())
	var in struct {
		TargetRoles     []string `json:"targetRoles"`
		TargetClearance string   `json:"targetClearance"`
		TargetMarkings  []string `json:"targetMarkings"`
		DurationMinutes int      `json:"durationMinutes"`
		Justification   string   `json:"justification"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	just := strings.TrimSpace(in.Justification)
	if just == "" {
		just = strings.TrimSpace(r.Header.Get(HeaderJustification))
	}
	if in.DurationMinutes <= 0 {
		in.DurationMinutes = 30
	}
	if in.DurationMinutes > 1440 {
		writeErr(w, http.StatusBadRequest, "INVALID_DURATION", "durationMinutes must be between 1 and 1440")
		return
	}
	if len(in.TargetRoles) == 0 && strings.TrimSpace(in.TargetClearance) == "" && len(in.TargetMarkings) == 0 {
		writeErr(w, http.StatusBadRequest, "INVALID_JIT_REQUEST", "at least one of targetRoles, targetClearance, or targetMarkings is required")
		return
	}
	if _, st, code, err := h.Svc.EvaluateAndRecordCheckpoint(
		r.Context(), cc.Identity, "JIT_ELEVATION", "JITElevation", cc.Identity.User.Username, "request_jit", just,
		map[string]any{"targetRoles": in.TargetRoles, "targetClearance": in.TargetClearance, "durationMinutes": in.DurationMinutes},
	); err != nil {
		writeErr(w, st, code, err.Error())
		return
	}

	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	created, err := h.Svc.Compliance.CreateJITElevation(ctx, JITElevation{
		OrgID:           cc.Identity.User.OrgID,
		RequesterID:     cc.Identity.User.ID,
		RequesterName:   cc.Identity.User.Username,
		TargetRoles:     in.TargetRoles,
		TargetClearance: strings.ToUpper(strings.TrimSpace(in.TargetClearance)),
		TargetMarkings:  authz.NormalizeMarkings(in.TargetMarkings),
		DurationMinutes: in.DurationMinutes,
		Justification:   just,
		Status:          "PENDING",
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "JIT_CREATE_FAILED", err.Error())
		return
	}
	h.Svc.audit(ctx, cc.Identity.User.OrgID, cc.Identity.User.ID, "jit.requested", "jit_elevation", created.ID, "SUCCESS", "", "", map[string]any{
		"targetRoles":     created.TargetRoles,
		"targetClearance": created.TargetClearance,
		"durationMinutes": created.DurationMinutes,
	})
	if h.Svc.Notify != nil {
		_, _ = h.Svc.Notify.Emit(ctx, notify.Event{
			Category:        notify.CategoryActionApproval,
			Severity:        notify.SeverityWarning,
			Title:           fmt.Sprintf("临时提权待审批：%s", created.RequesterName),
			Body:            fmt.Sprintf("%s 申请临时提权（%d 分钟）。理由：%s", created.RequesterName, created.DurationMinutes, created.Justification),
			DeepLink:        fmt.Sprintf("?page=approvals&id=%s", created.ID),
			ResourceKind:    "JITElevation",
			ResourceID:      created.ID,
			RequesterID:     created.RequesterName,
			ExcludeActorID:  created.RequesterName,
			RecipientGroups: []string{"sys_admin", "platform_admin", "org_admin"},
			DedupeKey:       fmt.Sprintf("jit-requested:%s", created.ID),
		})
	}
	writeJSON(w, http.StatusCreated, created)
}

func (h *Handler) handleDecideJITElevation(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeErr(w, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", "compliance store unavailable")
		return
	}
	cc := callerFrom(r.Context())
	id := chi.URLParam(r, "id")
	var in struct {
		Decision string `json:"decision"` // APPROVE | REJECT
		Note     string `json:"note"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	cur, err := h.Svc.Compliance.GetJITElevation(ctx, cc.Identity.User.OrgID, id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "JIT elevation not found")
		return
	}
	if cur.RequesterID == cc.Identity.User.ID {
		writeErr(w, http.StatusForbidden, "SELF_APPROVAL_FORBIDDEN", "another administrator must decide your own elevation request")
		return
	}
	isApprove := strings.EqualFold(strings.TrimSpace(in.Decision), "APPROVE")
	trimmedNote, noteCode, noteErr := validateApprovalComment(isApprove, false, in.Note)
	if noteErr != nil {
		writeErr(w, http.StatusBadRequest, noteCode, noteErr.Error())
		return
	}
	updated, err := h.Svc.Compliance.DecideJITElevation(ctx, cc.Identity.User.OrgID, id, cc.Identity.User.Username, in.Decision, trimmedNote)
	if err != nil {
		if errors.Is(err, ErrComplianceNotFound) {
			writeErr(w, http.StatusNotFound, "NOT_FOUND", "JIT elevation not found")
			return
		}
		writeErr(w, http.StatusBadRequest, "JIT_DECIDE_FAILED", err.Error())
		return
	}
	h.Svc.audit(ctx, cc.Identity.User.OrgID, cc.Identity.User.ID, "jit."+strings.ToLower(updated.Status), "jit_elevation", updated.ID, "SUCCESS", "", "", map[string]any{
		"requester": updated.RequesterName,
		"expiresAt": updated.ExpiresAt,
		"note":      trimmedNote,
	})
	if h.Svc.Notify != nil && strings.TrimSpace(updated.RequesterName) != "" {
		title := fmt.Sprintf("临时提权已驳回：%s", updated.ID)
		sev := notify.SeverityWarning
		if isApprove {
			title = fmt.Sprintf("临时提权已批准：%s", updated.ID)
			sev = notify.SeverityInfo
		}
		body := fmt.Sprintf("管理员 %s 已处理您的临时提权申请（状态：%s）。", cc.Identity.User.Username, updated.Status)
		if trimmedNote != "" {
			body += " 意见：" + trimmedNote
		}
		_, _ = h.Svc.Notify.Emit(ctx, notify.Event{
			Category:       notify.CategoryActionApproval,
			Severity:       sev,
			Title:          title,
			Body:           body,
			DeepLink:       fmt.Sprintf("?page=approvals&id=%s", updated.ID),
			ResourceKind:   "JITElevation",
			ResourceID:     updated.ID,
			RequesterID:    cc.Identity.User.Username,
			ExcludeActorID: cc.Identity.User.Username,
			RecipientUsers: []string{updated.RequesterName},
			DedupeKey:      fmt.Sprintf("jit-decided:%s:%s", updated.ID, updated.Status),
		})
	}
	writeJSON(w, http.StatusOK, updated)
}

func (h *Handler) handleRevokeJITElevation(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeErr(w, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", "compliance store unavailable")
		return
	}
	cc := callerFrom(r.Context())
	id := chi.URLParam(r, "id")
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	cur, err := h.Svc.Compliance.GetJITElevation(ctx, cc.Identity.User.OrgID, id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "NOT_FOUND", "JIT elevation not found")
		return
	}
	if !h.isAdmin(ctx) && cur.RequesterID != cc.Identity.User.ID {
		writeErr(w, http.StatusForbidden, "FORBIDDEN", "only requester or platform admin may revoke JIT elevation")
		return
	}
	var in struct {
		Note string `json:"note"`
	}
	if r.ContentLength > 0 {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in)
	}
	updated, err := h.Svc.Compliance.RevokeJITElevation(ctx, cc.Identity.User.OrgID, id, cc.Identity.User.Username, in.Note)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "JIT_REVOKE_FAILED", err.Error())
		return
	}
	h.Svc.audit(ctx, cc.Identity.User.OrgID, cc.Identity.User.ID, "jit.revoked", "jit_elevation", updated.ID, "SUCCESS", "", "", map[string]any{
		"note": in.Note,
	})
	writeJSON(w, http.StatusOK, updated)
}

func (h *Handler) handleExportComplianceBundle(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeErr(w, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", "compliance store unavailable")
		return
	}
	cc := callerFrom(r.Context())
	var in struct {
		From          string `json:"from"`
		To            string `json:"to"`
		Justification string `json:"justification"`
	}
	if r.ContentLength > 0 {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in)
	}
	just := strings.TrimSpace(in.Justification)
	if just == "" {
		just = strings.TrimSpace(r.Header.Get(HeaderJustification))
	}
	from := parseOptionalRFC3339(firstNonEmpty(in.From, r.URL.Query().Get("from")))
	to := parseOptionalRFC3339(firstNonEmpty(in.To, r.URL.Query().Get("to")))

	if _, st, code, err := h.Svc.EvaluateAndRecordCheckpoint(
		r.Context(), cc.Identity, "COMPLIANCE_EXPORT", "ComplianceBundle", cc.Identity.User.OrgID, "export_zip", just,
		map[string]any{"from": in.From, "to": in.To},
	); err != nil {
		writeErr(w, st, code, err.Error())
		return
	}

	zipBytes, manifest, err := h.Svc.BuildComplianceExportZIP(r.Context(), cc.Identity, just, from, to)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "COMPLIANCE_EXPORT_FAILED", err.Error())
		return
	}
	filename := fmt.Sprintf("compliance-audit-%s-%s.zip", cc.Identity.User.OrgID, time.Now().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("X-Compliance-Bundle-SHA256", manifest.BundleSHA256)
	w.Header().Set("X-Compliance-Watermark", manifest.Watermark)
	w.Header().Set("X-Compliance-Hash-Alg", manifest.HashAlg)
	w.Header().Set("X-Compliance-Signature-Alg", manifest.SignatureAlg)
	w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition, X-Compliance-Bundle-SHA256, X-Compliance-Watermark, X-Compliance-Hash-Alg, X-Compliance-Signature-Alg")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(zipBytes)
}

func (h *Handler) handleListReadAudits(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeJSON(w, http.StatusOK, map[string]any{"events": []audit.ReadAuditEvent{}, "chainVerified": true})
		return
	}
	cc := callerFrom(r.Context())
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	filter := audit.ReadAuditFilter{
		OrgID:      cc.Identity.User.OrgID,
		Ontology:   strings.TrimSpace(q.Get("ontology")),
		Actor:      strings.TrimSpace(q.Get("actor")),
		ObjectType: strings.TrimSpace(q.Get("objectType")),
		ObjectPK:   strings.TrimSpace(q.Get("objectPk")),
		Operation:  strings.TrimSpace(q.Get("operation")),
		Outcome:    strings.TrimSpace(q.Get("outcome")),
		From:       parseOptionalRFC3339(q.Get("from")),
		To:         parseOptionalRFC3339(q.Get("to")),
		Limit:      limit,
	}
	ctx := tenant.WithOrg(r.Context(), filter.OrgID)
	events, err := h.Svc.Compliance.ListReadAudits(ctx, filter)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "READ_AUDIT_LIST_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events":        events,
		"chainVerified": audit.VerifyReadLogChain(events),
	})
}

func (h *Handler) handleVerifyAuditIntegrity(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeErr(w, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", "compliance store unavailable")
		return
	}
	cc := callerFrom(r.Context())
	report, err := h.Svc.VerifyAllAuditChains(r.Context(), cc.Identity.User.OrgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "INTEGRITY_CHECK_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (h *Handler) handleGetCryptoProfile(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	baseline, err := h.Svc.CryptoProfileBaseline(r.Context(), cc.Identity.User.OrgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "CRYPTO_PROFILE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, baseline)
}

func (h *Handler) handleGetRetentionPolicy(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeErr(w, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", "compliance store unavailable")
		return
	}
	cc := callerFrom(r.Context())
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	pol, err := h.Svc.Compliance.GetRetentionPolicy(ctx, cc.Identity.User.OrgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "RETENTION_GET_FAILED", err.Error())
		return
	}
	pol.ArchiveStorageReady = h.Svc.Archiver != nil && h.Svc.Archiver.Blobs != nil
	writeJSON(w, http.StatusOK, pol)
}

func (h *Handler) handleUpsertRetentionPolicy(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeErr(w, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", "compliance store unavailable")
		return
	}
	cc := callerFrom(r.Context())
	var raw struct {
		RetentionDays      int     `json:"retentionDays"`
		ArchiveS3Prefix    *string `json:"archiveS3Prefix"`
		AutoArchiveEnabled *bool   `json:"autoArchiveEnabled"`
		ArchiveCron        *string `json:"archiveCron"`
		PruneAfterArchive  *bool   `json:"pruneAfterArchive"`
		ReadAuditMode      string  `json:"readAuditMode"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&raw); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	if raw.RetentionDays < audit.MinRetentionDays {
		writeErr(w, http.StatusBadRequest, "INVALID_RETENTION_DAYS",
			fmt.Sprintf("retentionDays must be >= %d days (6-month statutory compliance floor)", audit.MinRetentionDays))
		return
	}
	mode := strings.ToLower(strings.TrimSpace(raw.ReadAuditMode))
	if mode == "" {
		mode = audit.ModeSensitive
	}
	if mode != audit.ModeSensitive && mode != audit.ModeAllSync {
		writeErr(w, http.StatusBadRequest, "INVALID_READ_AUDIT_MODE", "readAuditMode must be 'sensitive' or 'all_sync'")
		return
	}
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	existing, _ := h.Svc.Compliance.GetRetentionPolicy(ctx, cc.Identity.User.OrgID)
	in := AuditRetentionPolicy{
		OrgID:             cc.Identity.User.OrgID,
		RetentionDays:     raw.RetentionDays,
		ReadAuditMode:     mode,
		ArchiveCron:       audit.DefaultArchiveCron,
		PruneAfterArchive: true,
		UpdatedBy:         cc.Identity.User.Username,
	}
	if existing != nil {
		in.ArchiveS3Prefix = existing.ArchiveS3Prefix
		in.AutoArchiveEnabled = existing.AutoArchiveEnabled
		if strings.TrimSpace(existing.ArchiveCron) != "" {
			in.ArchiveCron = existing.ArchiveCron
		}
		in.PruneAfterArchive = existing.PruneAfterArchive
	}
	if raw.ArchiveS3Prefix != nil {
		in.ArchiveS3Prefix = strings.TrimSpace(*raw.ArchiveS3Prefix)
	}
	if raw.AutoArchiveEnabled != nil {
		in.AutoArchiveEnabled = *raw.AutoArchiveEnabled
	}
	if raw.ArchiveCron != nil {
		cronExpr := strings.TrimSpace(*raw.ArchiveCron)
		if cronExpr == "" {
			cronExpr = audit.DefaultArchiveCron
		}
		if err := audit.ValidateArchiveCron(cronExpr); err != nil {
			writeErr(w, http.StatusBadRequest, "INVALID_ARCHIVE_CRON", fmt.Sprintf("invalid archiveCron %q: %v", cronExpr, err))
			return
		}
		in.ArchiveCron = cronExpr
	}
	if raw.PruneAfterArchive != nil {
		in.PruneAfterArchive = *raw.PruneAfterArchive
	}
	if in.AutoArchiveEnabled && in.ArchiveS3Prefix == "" {
		writeErr(w, http.StatusBadRequest, "ARCHIVE_PREFIX_REQUIRED", "archiveS3Prefix is required when autoArchiveEnabled is true")
		return
	}
	if h.maybeGuardSecurityChange(w, r, in.OrgID, SecChangeAuditRetention, in.OrgID, map[string]any{
		"retentionDays":      in.RetentionDays,
		"readAuditMode":      in.ReadAuditMode,
		"archiveS3Prefix":    in.ArchiveS3Prefix,
		"autoArchiveEnabled": in.AutoArchiveEnabled,
		"archiveCron":        in.ArchiveCron,
		"pruneAfterArchive":  in.PruneAfterArchive,
	}, fmt.Sprintf("Update audit retention policy (retentionDays=%d, readAuditMode=%s, autoArchive=%v)",
		in.RetentionDays, in.ReadAuditMode, in.AutoArchiveEnabled)) {
		return
	}

	saved, err := h.Svc.Compliance.UpsertRetentionPolicy(ctx, in)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "RETENTION_SAVE_FAILED", err.Error())
		return
	}
	saved.ArchiveStorageReady = h.Svc.Archiver != nil && h.Svc.Archiver.Blobs != nil
	h.Svc.audit(ctx, in.OrgID, cc.Identity.User.Username, "compliance.retention_updated", "audit_retention_policy", in.OrgID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"retentionDays":      saved.RetentionDays,
		"readAuditMode":      saved.ReadAuditMode,
		"archiveS3Prefix":    saved.ArchiveS3Prefix,
		"autoArchiveEnabled": saved.AutoArchiveEnabled,
		"archiveCron":        saved.ArchiveCron,
		"pruneAfterArchive":  saved.PruneAfterArchive,
	})
	writeJSON(w, http.StatusOK, saved)
}

func (h *Handler) handlePurgeExpiredAudits(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeErr(w, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", "compliance store unavailable")
		return
	}
	cc := callerFrom(r.Context())
	var in struct {
		DryRun        bool   `json:"dryRun"`
		Justification string `json:"justification"`
	}
	if r.ContentLength > 0 {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in)
	}
	if !in.DryRun {
		just := strings.TrimSpace(in.Justification)
		if just == "" {
			just = strings.TrimSpace(r.Header.Get(HeaderJustification))
		}
		if _, st, code, err := h.Svc.EvaluateAndRecordCheckpoint(
			r.Context(), cc.Identity, "DATA_ERASURE", "AuditLedger", cc.Identity.User.OrgID, "purge_expired_audits", just,
			map[string]any{"dryRun": false},
		); err != nil {
			writeErr(w, st, code, err.Error())
			return
		}
	}
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	res, err := h.Svc.Compliance.PurgeExpiredAudits(ctx, cc.Identity.User.OrgID, cc.Identity.User.Username, in.DryRun)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "AUDIT_PURGE_FAILED", err.Error())
		return
	}
	if !in.DryRun && res.TotalDeleted > 0 {
		h.Svc.audit(ctx, cc.Identity.User.OrgID, cc.Identity.User.Username, "audit.purge_anchor", "audit_ledger", cc.Identity.User.OrgID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
			"cutoff":         res.Cutoff.Format(time.RFC3339),
			"retentionDays":  res.RetentionDays,
			"deletedByTable": res.DeletedByTable,
			"totalDeleted":   res.TotalDeleted,
		})
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleListArchiveReceipts(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Archiver == nil {
		writeJSON(w, http.StatusOK, map[string]any{"receipts": []audit.ArchiveReceipt{}, "storageReady": false})
		return
	}
	cc := callerFrom(r.Context())
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	receipts, err := h.Svc.Archiver.ListReceipts(ctx, audit.ArchiveReceiptFilter{
		OrgID:     cc.Identity.User.OrgID,
		TableName: r.URL.Query().Get("table"),
		Status:    r.URL.Query().Get("status"),
		Limit:     limit,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "ARCHIVE_RECEIPTS_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"receipts":     receipts,
		"storageReady": h.Svc.Archiver.Blobs != nil,
	})
}

func (h *Handler) handleRunColdArchive(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Archiver == nil || h.Svc.Archiver.Blobs == nil {
		writeErr(w, http.StatusServiceUnavailable, "ARCHIVE_NOT_CONFIGURED", audit.ErrArchiveNotConfigured.Error())
		return
	}
	cc := callerFrom(r.Context())
	var in struct {
		Tables        []string `json:"tables"`
		BeforeDate    string   `json:"beforeDate"`
		Prune         *bool    `json:"prune"`
		DryRun        bool     `json:"dryRun"`
		Justification string   `json:"justification"`
	}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
	}
	var beforeDate *time.Time
	if raw := strings.TrimSpace(in.BeforeDate); raw != "" {
		if parsed, err := time.Parse("2006-01-02", raw); err == nil {
			u := parsed.UTC()
			beforeDate = &u
		} else if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
			u := parsed.UTC()
			beforeDate = &u
		} else {
			writeErr(w, http.StatusBadRequest, "INVALID_BEFORE_DATE", "beforeDate must be YYYY-MM-DD or RFC3339")
			return
		}
	}

	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	wantPrune := false
	if in.Prune != nil {
		wantPrune = *in.Prune
	} else if h.Svc.Compliance != nil {
		if pol, err := h.Svc.Compliance.GetRetentionPolicy(ctx, cc.Identity.User.OrgID); err == nil && pol != nil {
			wantPrune = pol.PruneAfterArchive
		}
	}
	if !in.DryRun && wantPrune {
		just := strings.TrimSpace(in.Justification)
		if just == "" {
			just = strings.TrimSpace(r.Header.Get(HeaderJustification))
		}
		if _, st, code, err := h.Svc.EvaluateAndRecordCheckpoint(
			r.Context(), cc.Identity, "DATA_ERASURE", "AuditLedger", cc.Identity.User.OrgID, "cold_archive_prune", just,
			map[string]any{"dryRun": false, "prune": true},
		); err != nil {
			writeErr(w, st, code, err.Error())
			return
		}
	}

	summary, err := h.Svc.Archiver.RunOrgArchive(ctx, cc.Identity.User.OrgID, audit.ArchiveRunOptions{
		Tables:      in.Tables,
		BeforeDate:  beforeDate,
		Prune:       in.Prune,
		DryRun:      in.DryRun,
		TriggeredBy: cc.Identity.User.Username,
	})
	if err != nil {
		switch {
		case errors.Is(err, audit.ErrArchiveNotConfigured):
			writeErr(w, http.StatusBadRequest, "ARCHIVE_NOT_CONFIGURED", err.Error())
		case errors.Is(err, audit.ErrArchiveAlreadyRunning):
			writeErr(w, http.StatusConflict, "ARCHIVE_ALREADY_RUNNING", err.Error())
		default:
			writeErr(w, http.StatusBadRequest, "ARCHIVE_RUN_FAILED", err.Error())
		}
		return
	}
	if !in.DryRun {
		h.Svc.audit(ctx, cc.Identity.User.OrgID, cc.Identity.User.Username, "compliance.audit_archive_run", "audit_archive", cc.Identity.User.OrgID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
			"pruneRequested":     summary.PruneRequested,
			"beforeDate":         summary.BeforeDate,
			"totalArchivedRows":  summary.TotalArchived,
			"totalArchivedBytes": summary.TotalBytes,
			"totalPrunedRows":    summary.TotalPruned,
			"failures":           summary.Failures,
		})
	}
	writeJSON(w, http.StatusOK, summary)
}

func (h *Handler) handleDownloadArchiveReceipt(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Archiver == nil || h.Svc.Archiver.Blobs == nil {
		writeErr(w, http.StatusServiceUnavailable, "ARCHIVE_NOT_CONFIGURED", audit.ErrArchiveNotConfigured.Error())
		return
	}
	cc := callerFrom(r.Context())
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	if kind == "" {
		kind = "parquet"
	}
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	info, err := h.Svc.Archiver.PresignReceiptDownload(ctx, cc.Identity.User.OrgID, id, kind, 15*time.Minute)
	if err != nil {
		if errors.Is(err, audit.ErrArchiveReceiptNotFound) {
			writeErr(w, http.StatusNotFound, "ARCHIVE_RECEIPT_NOT_FOUND", err.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, "ARCHIVE_DOWNLOAD_FAILED", err.Error())
		return
	}
	h.Svc.audit(ctx, cc.Identity.User.OrgID, cc.Identity.User.Username, "compliance.audit_archive_download", "audit_archive_receipt", id, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"kind":   info.Kind,
		"sha256": info.SHA256,
	})
	writeJSON(w, http.StatusOK, info)
}

func (h *Handler) handleListErasureReceipts(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeJSON(w, http.StatusOK, map[string]any{"receipts": []ErasureReceipt{}})
		return
	}
	cc := callerFrom(r.Context())
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ctx := tenant.WithOrg(r.Context(), cc.Identity.User.OrgID)
	receipts, err := h.Svc.Compliance.ListErasureReceipts(ctx, cc.Identity.User.OrgID, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "ERASURE_RECEIPTS_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"receipts": receipts})
}

func (h *Handler) handleEraseUser(w http.ResponseWriter, r *http.Request) {
	if h.Svc.Compliance == nil {
		writeErr(w, http.StatusServiceUnavailable, "COMPLIANCE_UNAVAILABLE", "compliance store unavailable")
		return
	}
	cc := callerFrom(r.Context())
	targetUserID := strings.TrimSpace(chi.URLParam(r, "userId"))
	target, err := h.Svc.Store.GetUser(r.Context(), targetUserID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "USER_NOT_FOUND", err.Error())
		return
	}
	if !requireOrg(w, cc, target.OrgID) {
		return
	}
	var in struct {
		Justification string `json:"justification"`
	}
	if r.ContentLength > 0 {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in)
	}
	just := strings.TrimSpace(in.Justification)
	if just == "" {
		just = strings.TrimSpace(r.Header.Get(HeaderJustification))
	}
	receipt, st, code, err := h.Svc.EraseUser(r.Context(), cc.Identity, targetUserID, just, clientIP(r), r.UserAgent())
	if err != nil {
		writeErr(w, st, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, receipt)
}

func parseOptionalRFC3339(raw string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return &t
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return &t
	}
	return nil
}

// ============================================================================
// PostgreSQL ComplianceStore (Strict PG 19 Tenant RLS)
// ============================================================================

type PGComplianceStore struct {
	Pool *pgxpool.Pool
}

func NewPGComplianceStore(pool *pgxpool.Pool) *PGComplianceStore {
	return &PGComplianceStore{Pool: pool}
}

func (s *PGComplianceStore) ListCheckpointPolicies(ctx context.Context, orgID string) ([]CheckpointPolicy, error) {
	ctx = tenant.WithOrg(ctx, orgID)
	out := []CheckpointPolicy{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, api_name, display_name, scope_kind, target_pattern, min_clearance,
       require_justification, min_length, enabled, updated_by, created_at, updated_at
FROM iam.checkpoint_policy
WHERE org_id = $1
ORDER BY updated_at DESC`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p CheckpointPolicy
			if err := rows.Scan(&p.ID, &p.OrgID, &p.APIName, &p.DisplayName, &p.ScopeKind, &p.TargetPattern,
				&p.MinClearance, &p.RequireJustification, &p.MinLength, &p.Enabled, &p.UpdatedBy, &p.CreatedAt, &p.UpdatedAt); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGComplianceStore) UpsertCheckpointPolicy(ctx context.Context, pol CheckpointPolicy) (*CheckpointPolicy, error) {
	ctx = tenant.WithOrg(ctx, pol.OrgID)
	if strings.TrimSpace(pol.APIName) == "" {
		return nil, errors.New("apiName is required")
	}
	if pol.DisplayName == "" {
		pol.DisplayName = pol.APIName
	}
	if pol.TargetPattern == "" {
		pol.TargetPattern = "*"
	}
	if pol.ID == "" {
		pol.ID = "ckp_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	var out CheckpointPolicy
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO iam.checkpoint_policy
  (id, org_id, api_name, display_name, scope_kind, target_pattern, min_clearance, require_justification, min_length, enabled, updated_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (org_id, api_name) DO UPDATE SET
  display_name = EXCLUDED.display_name,
  scope_kind = EXCLUDED.scope_kind,
  target_pattern = EXCLUDED.target_pattern,
  min_clearance = EXCLUDED.min_clearance,
  require_justification = EXCLUDED.require_justification,
  min_length = EXCLUDED.min_length,
  enabled = EXCLUDED.enabled,
  updated_by = EXCLUDED.updated_by,
  updated_at = now()
RETURNING id, org_id, api_name, display_name, scope_kind, target_pattern, min_clearance,
          require_justification, min_length, enabled, updated_by, created_at, updated_at`,
			pol.ID, pol.OrgID, pol.APIName, pol.DisplayName, pol.ScopeKind, pol.TargetPattern,
			pol.MinClearance, pol.RequireJustification, pol.MinLength, pol.Enabled, pol.UpdatedBy,
		).Scan(&out.ID, &out.OrgID, &out.APIName, &out.DisplayName, &out.ScopeKind, &out.TargetPattern,
			&out.MinClearance, &out.RequireJustification, &out.MinLength, &out.Enabled, &out.UpdatedBy, &out.CreatedAt, &out.UpdatedAt)
	})
	return &out, err
}

func (s *PGComplianceStore) DeleteCheckpointPolicy(ctx context.Context, orgID, id string) error {
	ctx = tenant.WithOrg(ctx, orgID)
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM iam.checkpoint_policy WHERE org_id = $1 AND (id = $2 OR api_name = $2)`, orgID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrComplianceNotFound
		}
		return nil
	})
}

func (s *PGComplianceStore) AppendCheckpointEvent(ctx context.Context, evt CheckpointEvent) (*CheckpointEvent, error) {
	ctx = tenant.WithOrg(ctx, evt.OrgID)
	if evt.ID == "" {
		evt.ID = "ckev_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if evt.RecordedAt.IsZero() {
		evt.RecordedAt = time.Now().UTC()
	}
	evt.RecordedAt = evt.RecordedAt.UTC().Truncate(time.Microsecond)
	if evt.ActorRoles == nil {
		evt.ActorRoles = []string{}
	}
	if evt.Outcome == "" {
		evt.Outcome = "ALLOWED"
	}
	metaJSON := []byte("{}")
	if len(evt.Metadata) > 0 {
		if b, err := json.Marshal(evt.Metadata); err == nil {
			metaJSON = b
		}
	}
	var out CheckpointEvent
	var outMeta []byte
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "iam_checkpoint_event:"+evt.OrgID); err != nil {
			return err
		}
		var prevHash string
		var prevTime time.Time
		err := tx.QueryRow(ctx, `
SELECT entry_hash, recorded_at FROM iam.checkpoint_event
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
		evt.EntryHash = ComputeCheckpointHash(evt)
		return tx.QueryRow(ctx, `
INSERT INTO iam.checkpoint_event
  (id, org_id, policy_id, scope_kind, actor, actor_roles, resource_type, resource_id, action_name,
   justification, outcome, metadata, prev_hash, entry_hash, hash_alg, recorded_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::jsonb, $13, $14, $15, $16)
RETURNING id, org_id, policy_id, scope_kind, actor, actor_roles, resource_type, resource_id, action_name,
          justification, outcome, metadata, prev_hash, entry_hash, hash_alg, recorded_at`,
			evt.ID, evt.OrgID, evt.PolicyID, evt.ScopeKind, evt.Actor, evt.ActorRoles,
			evt.ResourceType, evt.ResourceID, evt.ActionName, evt.Justification, evt.Outcome,
			string(metaJSON), evt.PrevHash, evt.EntryHash, evt.HashAlg, evt.RecordedAt,
		).Scan(&out.ID, &out.OrgID, &out.PolicyID, &out.ScopeKind, &out.Actor, &out.ActorRoles,
			&out.ResourceType, &out.ResourceID, &out.ActionName, &out.Justification, &out.Outcome,
			&outMeta, &out.PrevHash, &out.EntryHash, &out.HashAlg, &out.RecordedAt)
	})
	if err != nil {
		return nil, err
	}
	if len(outMeta) > 0 && string(outMeta) != "{}" {
		_ = json.Unmarshal(outMeta, &out.Metadata)
	}
	return &out, nil
}

func (s *PGComplianceStore) ListCheckpointEvents(ctx context.Context, orgID string, from, to *time.Time, limit int) ([]CheckpointEvent, error) {
	ctx = tenant.WithOrg(ctx, orgID)
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	out := []CheckpointEvent{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, policy_id, scope_kind, actor, actor_roles, resource_type, resource_id, action_name,
       justification, outcome, metadata, prev_hash, entry_hash, hash_alg, recorded_at
FROM iam.checkpoint_event
WHERE org_id = $1
  AND ($2::timestamptz IS NULL OR recorded_at >= $2)
  AND ($3::timestamptz IS NULL OR recorded_at <= $3)
ORDER BY recorded_at DESC, id DESC
LIMIT $4`, orgID, from, to, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e CheckpointEvent
			var metaRaw []byte
			if err := rows.Scan(&e.ID, &e.OrgID, &e.PolicyID, &e.ScopeKind, &e.Actor, &e.ActorRoles,
				&e.ResourceType, &e.ResourceID, &e.ActionName, &e.Justification, &e.Outcome,
				&metaRaw, &e.PrevHash, &e.EntryHash, &e.HashAlg, &e.RecordedAt); err != nil {
				return err
			}
			if len(metaRaw) > 0 && string(metaRaw) != "{}" {
				_ = json.Unmarshal(metaRaw, &e.Metadata)
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGComplianceStore) CreateJITElevation(ctx context.Context, jit JITElevation) (*JITElevation, error) {
	ctx = tenant.WithOrg(ctx, jit.OrgID)
	if jit.ID == "" {
		jit.ID = "jit_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if jit.TargetRoles == nil {
		jit.TargetRoles = []string{}
	}
	if jit.TargetMarkings == nil {
		jit.TargetMarkings = []string{}
	}
	var out JITElevation
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO iam.jit_elevation
  (id, org_id, requester_id, requester_name, target_roles, target_clearance, target_markings, duration_minutes, justification, status)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'PENDING')
RETURNING id, org_id, requester_id, requester_name, target_roles, target_clearance, target_markings,
          duration_minutes, justification, status, approver_id, decision_note, activated_at, expires_at, revoked_at, created_at, updated_at`,
			jit.ID, jit.OrgID, jit.RequesterID, jit.RequesterName, jit.TargetRoles, jit.TargetClearance,
			jit.TargetMarkings, jit.DurationMinutes, jit.Justification,
		).Scan(&out.ID, &out.OrgID, &out.RequesterID, &out.RequesterName, &out.TargetRoles, &out.TargetClearance,
			&out.TargetMarkings, &out.DurationMinutes, &out.Justification, &out.Status, &out.ApproverID,
			&out.DecisionNote, &out.ActivatedAt, &out.ExpiresAt, &out.RevokedAt, &out.CreatedAt, &out.UpdatedAt)
	})
	return &out, err
}

func (s *PGComplianceStore) GetJITElevation(ctx context.Context, orgID, id string) (*JITElevation, error) {
	ctx = tenant.WithOrg(ctx, orgID)
	var out JITElevation
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT id, org_id, requester_id, requester_name, target_roles, target_clearance, target_markings,
       duration_minutes, justification, status, approver_id, decision_note, activated_at, expires_at, revoked_at, created_at, updated_at
FROM iam.jit_elevation
WHERE org_id = $1 AND id = $2`, orgID, id,
		).Scan(&out.ID, &out.OrgID, &out.RequesterID, &out.RequesterName, &out.TargetRoles, &out.TargetClearance,
			&out.TargetMarkings, &out.DurationMinutes, &out.Justification, &out.Status, &out.ApproverID,
			&out.DecisionNote, &out.ActivatedAt, &out.ExpiresAt, &out.RevokedAt, &out.CreatedAt, &out.UpdatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrComplianceNotFound
	}
	if err != nil {
		return nil, err
	}
	populateRemaining(&out)
	return &out, nil
}

func (s *PGComplianceStore) ListJITElevations(ctx context.Context, orgID, requesterFilter, status string, from, to *time.Time, limit int) ([]JITElevation, error) {
	ctx = tenant.WithOrg(ctx, orgID)
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	out := []JITElevation{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, requester_id, requester_name, target_roles, target_clearance, target_markings,
       duration_minutes, justification, status, approver_id, decision_note, activated_at, expires_at, revoked_at, created_at, updated_at
FROM iam.jit_elevation
WHERE org_id = $1
  AND ($2 = '' OR requester_id = $2 OR requester_name = $2)
  AND ($3 = '' OR status = $3)
  AND ($4::timestamptz IS NULL OR created_at >= $4)
  AND ($5::timestamptz IS NULL OR created_at <= $5)
ORDER BY created_at DESC
LIMIT $6`, orgID, requesterFilter, status, from, to, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var j JITElevation
			if err := rows.Scan(&j.ID, &j.OrgID, &j.RequesterID, &j.RequesterName, &j.TargetRoles, &j.TargetClearance,
				&j.TargetMarkings, &j.DurationMinutes, &j.Justification, &j.Status, &j.ApproverID,
				&j.DecisionNote, &j.ActivatedAt, &j.ExpiresAt, &j.RevokedAt, &j.CreatedAt, &j.UpdatedAt); err != nil {
				return err
			}
			populateRemaining(&j)
			out = append(out, j)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGComplianceStore) ListActiveJITElevations(ctx context.Context, orgID, userID, username string) ([]JITElevation, error) {
	ctx = tenant.WithOrg(ctx, orgID)
	out := []JITElevation{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, requester_id, requester_name, target_roles, target_clearance, target_markings,
       duration_minutes, justification, status, approver_id, decision_note, activated_at, expires_at, revoked_at, created_at, updated_at
FROM iam.jit_elevation
WHERE org_id = $1
  AND (requester_id = $2 OR requester_name = $3)
  AND status = 'ACTIVE'
  AND expires_at > now()
ORDER BY expires_at ASC`, orgID, userID, username)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var j JITElevation
			if err := rows.Scan(&j.ID, &j.OrgID, &j.RequesterID, &j.RequesterName, &j.TargetRoles, &j.TargetClearance,
				&j.TargetMarkings, &j.DurationMinutes, &j.Justification, &j.Status, &j.ApproverID,
				&j.DecisionNote, &j.ActivatedAt, &j.ExpiresAt, &j.RevokedAt, &j.CreatedAt, &j.UpdatedAt); err != nil {
				return err
			}
			populateRemaining(&j)
			out = append(out, j)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGComplianceStore) DecideJITElevation(ctx context.Context, orgID, id, approver, decision, note string) (*JITElevation, error) {
	ctx = tenant.WithOrg(ctx, orgID)
	dec := strings.ToUpper(strings.TrimSpace(decision))
	if dec != "APPROVE" && dec != "REJECT" {
		return nil, fmt.Errorf("decision must be APPROVE or REJECT; got %q", decision)
	}
	var out JITElevation
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		var curStatus string
		var durMin int
		err := tx.QueryRow(ctx, `SELECT status, duration_minutes FROM iam.jit_elevation WHERE org_id = $1 AND id = $2 FOR UPDATE`,
			orgID, id).Scan(&curStatus, &durMin)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrComplianceNotFound
		}
		if err != nil {
			return err
		}
		if curStatus != "PENDING" {
			return fmt.Errorf("JIT elevation %q is in status %q (expected PENDING)", id, curStatus)
		}
		now := time.Now().UTC()
		if dec == "APPROVE" {
			exp := now.Add(time.Duration(durMin) * time.Minute)
			return tx.QueryRow(ctx, `
UPDATE iam.jit_elevation
SET status = 'ACTIVE', approver_id = $3, decision_note = $4, activated_at = $5, expires_at = $6, updated_at = now()
WHERE org_id = $1 AND id = $2
RETURNING id, org_id, requester_id, requester_name, target_roles, target_clearance, target_markings,
          duration_minutes, justification, status, approver_id, decision_note, activated_at, expires_at, revoked_at, created_at, updated_at`,
				orgID, id, approver, note, now, exp,
			).Scan(&out.ID, &out.OrgID, &out.RequesterID, &out.RequesterName, &out.TargetRoles, &out.TargetClearance,
				&out.TargetMarkings, &out.DurationMinutes, &out.Justification, &out.Status, &out.ApproverID,
				&out.DecisionNote, &out.ActivatedAt, &out.ExpiresAt, &out.RevokedAt, &out.CreatedAt, &out.UpdatedAt)
		}
		return tx.QueryRow(ctx, `
UPDATE iam.jit_elevation
SET status = 'REJECTED', approver_id = $3, decision_note = $4, updated_at = now()
WHERE org_id = $1 AND id = $2
RETURNING id, org_id, requester_id, requester_name, target_roles, target_clearance, target_markings,
          duration_minutes, justification, status, approver_id, decision_note, activated_at, expires_at, revoked_at, created_at, updated_at`,
			orgID, id, approver, note,
		).Scan(&out.ID, &out.OrgID, &out.RequesterID, &out.RequesterName, &out.TargetRoles, &out.TargetClearance,
			&out.TargetMarkings, &out.DurationMinutes, &out.Justification, &out.Status, &out.ApproverID,
			&out.DecisionNote, &out.ActivatedAt, &out.ExpiresAt, &out.RevokedAt, &out.CreatedAt, &out.UpdatedAt)
	})
	if err != nil {
		return nil, err
	}
	populateRemaining(&out)
	return &out, nil
}

func (s *PGComplianceStore) RevokeJITElevation(ctx context.Context, orgID, id, actor, note string) (*JITElevation, error) {
	ctx = tenant.WithOrg(ctx, orgID)
	var out JITElevation
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		return tx.QueryRow(ctx, `
UPDATE iam.jit_elevation
SET status = 'REVOKED', revoked_at = $3,
    decision_note = CASE WHEN $4 <> '' THEN $4 ELSE decision_note END,
    updated_at = now()
WHERE org_id = $1 AND id = $2 AND status IN ('PENDING', 'ACTIVE')
RETURNING id, org_id, requester_id, requester_name, target_roles, target_clearance, target_markings,
          duration_minutes, justification, status, approver_id, decision_note, activated_at, expires_at, revoked_at, created_at, updated_at`,
			orgID, id, now, strings.TrimSpace(actor+": "+note),
		).Scan(&out.ID, &out.OrgID, &out.RequesterID, &out.RequesterName, &out.TargetRoles, &out.TargetClearance,
			&out.TargetMarkings, &out.DurationMinutes, &out.Justification, &out.Status, &out.ApproverID,
			&out.DecisionNote, &out.ActivatedAt, &out.ExpiresAt, &out.RevokedAt, &out.CreatedAt, &out.UpdatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errors.New("JIT elevation is not active or pending")
	}
	return &out, err
}

func (s *PGComplianceStore) SweepExpiredJIT(ctx context.Context) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	var count int64
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE iam.jit_elevation
SET status = 'EXPIRED', updated_at = now()
WHERE org_id = $1 AND status = 'ACTIVE' AND expires_at <= now()`, orgID)
		if err != nil {
			return err
		}
		count = tag.RowsAffected()
		return nil
	})
	return count, err
}

func (s *PGComplianceStore) ListSecretAudits(ctx context.Context, orgID string, from, to *time.Time, limit int) ([]SecretAuditRecord, error) {
	ctx = tenant.WithOrg(ctx, orgID)
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	out := []SecretAuditRecord{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, secret_name, action, actor, consumer, detail, prev_hash, entry_hash, hash_alg, recorded_at
FROM oms.secret_audit
WHERE org_id = $1
  AND ($2::timestamptz IS NULL OR recorded_at >= $2)
  AND ($3::timestamptz IS NULL OR recorded_at <= $3)
ORDER BY recorded_at DESC, id DESC
LIMIT $4`, orgID, from, to, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r SecretAuditRecord
			if err := rows.Scan(&r.ID, &r.OrgID, &r.SecretName, &r.Action, &r.Actor, &r.Consumer, &r.Detail, &r.PrevHash, &r.EntryHash, &r.HashAlg, &r.RecordedAt); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGComplianceStore) RecordReadAudit(ctx context.Context, evt audit.ReadAuditEvent) (*audit.ReadAuditEvent, error) {
	return audit.NewPGReadAuditStore(s.Pool).RecordRead(ctx, evt)
}

func (s *PGComplianceStore) ListReadAudits(ctx context.Context, f audit.ReadAuditFilter) ([]audit.ReadAuditEvent, error) {
	return audit.NewPGReadAuditStore(s.Pool).ListReads(ctx, f)
}

func (s *PGComplianceStore) GetRetentionPolicy(ctx context.Context, orgID string) (*AuditRetentionPolicy, error) {
	if orgID == "" {
		orgID = platformOrgID
	}
	ctx = tenant.WithOrg(ctx, orgID)
	var pol AuditRetentionPolicy
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT org_id, retention_days, archive_s3_prefix, auto_archive_enabled, archive_cron, prune_after_archive, read_audit_mode, updated_by, updated_at
FROM iam.audit_retention_policy
WHERE org_id = $1`, orgID).Scan(
			&pol.OrgID, &pol.RetentionDays, &pol.ArchiveS3Prefix,
			&pol.AutoArchiveEnabled, &pol.ArchiveCron, &pol.PruneAfterArchive,
			&pol.ReadAuditMode, &pol.UpdatedBy, &pol.UpdatedAt,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return &AuditRetentionPolicy{
			OrgID:              orgID,
			RetentionDays:      audit.MinRetentionDays,
			AutoArchiveEnabled: false,
			ArchiveCron:        audit.DefaultArchiveCron,
			PruneAfterArchive:  true,
			ReadAuditMode:      audit.ModeFromEnv(),
			UpdatedBy:          "system",
		}, nil
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(pol.ArchiveCron) == "" {
		pol.ArchiveCron = audit.DefaultArchiveCron
	}
	return &pol, nil
}

func (s *PGComplianceStore) UpsertRetentionPolicy(ctx context.Context, pol AuditRetentionPolicy) (*AuditRetentionPolicy, error) {
	if pol.OrgID == "" {
		pol.OrgID = platformOrgID
	}
	if pol.RetentionDays < audit.MinRetentionDays {
		return nil, fmt.Errorf("retention_days must be >= %d", audit.MinRetentionDays)
	}
	if pol.ReadAuditMode == "" {
		pol.ReadAuditMode = audit.ModeSensitive
	}
	if strings.TrimSpace(pol.ArchiveCron) == "" {
		pol.ArchiveCron = audit.DefaultArchiveCron
	}
	if err := audit.ValidateArchiveCron(pol.ArchiveCron); err != nil {
		return nil, fmt.Errorf("invalid archive_cron: %w", err)
	}
	ctx = tenant.WithOrg(ctx, pol.OrgID)
	var out AuditRetentionPolicy
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO iam.audit_retention_policy
  (org_id, retention_days, archive_s3_prefix, auto_archive_enabled, archive_cron, prune_after_archive, read_audit_mode, updated_by, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
ON CONFLICT (org_id) DO UPDATE SET
  retention_days = EXCLUDED.retention_days,
  archive_s3_prefix = EXCLUDED.archive_s3_prefix,
  auto_archive_enabled = EXCLUDED.auto_archive_enabled,
  archive_cron = EXCLUDED.archive_cron,
  prune_after_archive = EXCLUDED.prune_after_archive,
  read_audit_mode = EXCLUDED.read_audit_mode,
  updated_by = EXCLUDED.updated_by,
  updated_at = now()
RETURNING org_id, retention_days, archive_s3_prefix, auto_archive_enabled, archive_cron, prune_after_archive, read_audit_mode, updated_by, updated_at`,
			pol.OrgID, pol.RetentionDays, strings.TrimSpace(pol.ArchiveS3Prefix),
			pol.AutoArchiveEnabled, strings.TrimSpace(pol.ArchiveCron), pol.PruneAfterArchive,
			pol.ReadAuditMode, pol.UpdatedBy,
		).Scan(
			&out.OrgID, &out.RetentionDays, &out.ArchiveS3Prefix,
			&out.AutoArchiveEnabled, &out.ArchiveCron, &out.PruneAfterArchive,
			&out.ReadAuditMode, &out.UpdatedBy, &out.UpdatedAt,
		)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *PGComplianceStore) PurgeExpiredAudits(ctx context.Context, orgID, actor string, dryRun bool) (*PurgeResult, error) {
	if orgID == "" {
		orgID = platformOrgID
	}
	pol, err := s.GetRetentionPolicy(ctx, orgID)
	if err != nil {
		return nil, err
	}
	days := pol.RetentionDays
	if days < audit.MinRetentionDays {
		days = audit.MinRetentionDays
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -days)
	res := &PurgeResult{
		OrgID:          orgID,
		DryRun:         dryRun,
		RetentionDays:  days,
		Cutoff:         cutoff,
		DeletedByTable: map[string]int64{},
	}
	ctx = tenant.WithOrg(ctx, orgID)
	err = tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if dryRun {
			var n int64
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM iam.audit_log WHERE (org_id = $1 OR ($1 = 'default' AND org_id = '')) AND created_at < $2`, orgID, cutoff).Scan(&n); err != nil {
				return err
			}
			res.DeletedByTable["iam.audit_log"] = n
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM oms.secret_audit WHERE org_id = $1 AND recorded_at < $2`, orgID, cutoff).Scan(&n); err != nil {
				return err
			}
			res.DeletedByTable["oms.secret_audit"] = n
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM iam.checkpoint_event WHERE org_id = $1 AND recorded_at < $2`, orgID, cutoff).Scan(&n); err != nil {
				return err
			}
			res.DeletedByTable["iam.checkpoint_event"] = n
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM audit.read_log WHERE org_id = $1 AND recorded_at < $2`, orgID, cutoff).Scan(&n); err != nil {
				return err
			}
			res.DeletedByTable["audit.read_log"] = n
			for _, c := range res.DeletedByTable {
				res.TotalDeleted += c
			}
			return nil
		}

		if _, err := tx.Exec(ctx, `SET LOCAL app.audit_purge_authorized = 'true'`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM iam.audit_log WHERE (org_id = $1 OR ($1 = 'default' AND org_id = '')) AND created_at < $2`, orgID, cutoff)
		if err != nil {
			return err
		}
		res.DeletedByTable["iam.audit_log"] = tag.RowsAffected()

		tag, err = tx.Exec(ctx, `DELETE FROM oms.secret_audit WHERE org_id = $1 AND recorded_at < $2`, orgID, cutoff)
		if err != nil {
			return err
		}
		res.DeletedByTable["oms.secret_audit"] = tag.RowsAffected()

		tag, err = tx.Exec(ctx, `DELETE FROM iam.checkpoint_event WHERE org_id = $1 AND recorded_at < $2`, orgID, cutoff)
		if err != nil {
			return err
		}
		res.DeletedByTable["iam.checkpoint_event"] = tag.RowsAffected()

		tag, err = tx.Exec(ctx, `DELETE FROM audit.read_log WHERE org_id = $1 AND recorded_at < $2`, orgID, cutoff)
		if err != nil {
			return err
		}
		res.DeletedByTable["audit.read_log"] = tag.RowsAffected()

		for _, c := range res.DeletedByTable {
			res.TotalDeleted += c
		}
		if res.DeletedByTable["oms.secret_audit"] > 0 {
			if err := secrets.InsertSecretAudit(ctx, tx, orgID, "_retention_purge", "PURGE_ANCHOR", actor, "compliance-purge",
				fmt.Sprintf("purged=%d cutoff=%s", res.DeletedByTable["oms.secret_audit"], cutoff.Format(time.RFC3339))); err != nil {
				return err
			}
			res.AnchorCreated = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !dryRun && res.DeletedByTable["audit.read_log"] > 0 {
		_, _ = s.RecordReadAudit(ctx, audit.ReadAuditEvent{
			OrgID:     orgID,
			Channel:   "rest",
			Operation: "PURGE_ANCHOR",
			Actor:     actor,
			Outcome:   "ALLOWED",
			Metadata: map[string]any{
				"purged":        res.DeletedByTable["audit.read_log"],
				"cutoff":        cutoff.Format(time.RFC3339),
				"retentionDays": days,
			},
		})
		res.AnchorCreated = true
	}
	return res, nil
}

func (s *PGComplianceStore) DeleteUserDomainMemories(ctx context.Context, orgID, userID, username string) (int64, error) {
	if orgID == "" {
		orgID = platformOrgID
	}
	ctx = tenant.WithOrg(ctx, orgID)
	var deleted int64
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
DELETE FROM agent.domain_memory
WHERE org_id = $1 AND created_by IN ($2, $3)`, orgID, userID, username)
		if err != nil {
			return err
		}
		deleted = tag.RowsAffected()
		return nil
	})
	return deleted, err
}

func (s *PGComplianceStore) InsertErasureReceipt(ctx context.Context, rec ErasureReceipt) (*ErasureReceipt, error) {
	if rec.OrgID == "" {
		rec.OrgID = platformOrgID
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
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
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

func (s *PGComplianceStore) ListErasureReceipts(ctx context.Context, orgID string, limit int) ([]ErasureReceipt, error) {
	if orgID == "" {
		orgID = platformOrgID
	}
	ctx = tenant.WithOrg(ctx, orgID)
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	out := []ErasureReceipt{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, target_kind, ontology, object_type, target_id, actor, justification, suppress_resync, summary, receipt_sha256, hash_alg, recorded_at
FROM iam.erasure_receipt
WHERE org_id = $1
ORDER BY recorded_at DESC, id DESC
LIMIT $2`, orgID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r ErasureReceipt
			var sumRaw []byte
			if err := rows.Scan(&r.ID, &r.OrgID, &r.TargetKind, &r.Ontology, &r.ObjectType, &r.TargetID,
				&r.Actor, &r.Justification, &r.SuppressResync, &sumRaw, &r.ReceiptSHA256, &r.HashAlg, &r.RecordedAt); err != nil {
				return err
			}
			if len(sumRaw) > 0 {
				_ = json.Unmarshal(sumRaw, &r.Summary)
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func populateRemaining(j *JITElevation) {
	if j.Status == "ACTIVE" && j.ExpiresAt != nil {
		rem := int64(time.Until(*j.ExpiresAt).Seconds())
		if rem < 0 {
			rem = 0
		}
		j.RemainingSeconds = rem
	}
}

// ============================================================================
// In-Memory ComplianceStore (for unit tests)
// ============================================================================

type MemoryComplianceStore struct {
	mu         sync.Mutex
	policies   map[string]CheckpointPolicy
	events     []CheckpointEvent
	jits       map[string]JITElevation
	readAudits *audit.MemoryReadAuditStore
	retention  map[string]AuditRetentionPolicy
	receipts   []ErasureReceipt
}

func NewMemoryComplianceStore() *MemoryComplianceStore {
	return &MemoryComplianceStore{
		policies: map[string]CheckpointPolicy{
			"ckp_default_export": {
				ID: "ckp_default_export", OrgID: "default", APIName: "compliance_export_justification",
				DisplayName: "Export Justification", ScopeKind: "COMPLIANCE_EXPORT", TargetPattern: "*",
				RequireJustification: true, MinLength: 6, Enabled: true,
			},
			"ckp_default_data_erasure": {
				ID: "ckp_default_data_erasure", OrgID: "default", APIName: "data_erasure_gate",
				DisplayName: "Data Erasure Justification", ScopeKind: "DATA_ERASURE", TargetPattern: "*",
				RequireJustification: true, MinLength: 12, Enabled: true,
			},
		},
		jits:       map[string]JITElevation{},
		readAudits: audit.NewMemoryReadAuditStore(),
		retention: map[string]AuditRetentionPolicy{
			"default": {
				OrgID:              "default",
				RetentionDays:      audit.MinRetentionDays,
				AutoArchiveEnabled: false,
				ArchiveCron:        audit.DefaultArchiveCron,
				PruneAfterArchive:  true,
				ReadAuditMode:      audit.ModeSensitive,
				UpdatedBy:          "system",
			},
		},
	}
}

func (m *MemoryComplianceStore) ListCheckpointPolicies(_ context.Context, orgID string) ([]CheckpointPolicy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []CheckpointPolicy{}
	for _, p := range m.policies {
		if p.OrgID == orgID {
			out = append(out, p)
		}
	}
	return out, nil
}

func (m *MemoryComplianceStore) UpsertCheckpointPolicy(_ context.Context, pol CheckpointPolicy) (*CheckpointPolicy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pol.ID == "" {
		pol.ID = "ckp_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	now := time.Now().UTC()
	pol.CreatedAt = now
	pol.UpdatedAt = now
	m.policies[pol.ID] = pol
	cp := pol
	return &cp, nil
}

func (m *MemoryComplianceStore) DeleteCheckpointPolicy(_ context.Context, orgID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, ok := m.policies[id]; ok && p.OrgID == orgID {
		delete(m.policies, id)
		return nil
	}
	return ErrComplianceNotFound
}

func (m *MemoryComplianceStore) AppendCheckpointEvent(_ context.Context, evt CheckpointEvent) (*CheckpointEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if evt.ID == "" {
		evt.ID = "ckev_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if evt.RecordedAt.IsZero() {
		evt.RecordedAt = time.Now().UTC()
	}
	evt.RecordedAt = evt.RecordedAt.UTC().Truncate(time.Microsecond)
	var prevTime time.Time
	for i := len(m.events) - 1; i >= 0; i-- {
		if m.events[i].OrgID == evt.OrgID {
			evt.PrevHash = m.events[i].EntryHash
			prevTime = m.events[i].RecordedAt
			break
		}
	}
	if !prevTime.IsZero() && !evt.RecordedAt.After(prevTime) {
		evt.RecordedAt = prevTime.Add(time.Microsecond)
	}
	if evt.HashAlg == "" {
		evt.HashAlg = ontocrypto.DefaultHashAlg()
	} else {
		evt.HashAlg = ontocrypto.NormalizeHashAlg(evt.HashAlg)
	}
	evt.EntryHash = ComputeCheckpointHash(evt)
	m.events = append(m.events, evt)
	cp := evt
	return &cp, nil
}

func (m *MemoryComplianceStore) ListCheckpointEvents(_ context.Context, orgID string, from, to *time.Time, limit int) ([]CheckpointEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []CheckpointEvent{}
	for i := len(m.events) - 1; i >= 0; i-- {
		e := m.events[i]
		if e.OrgID != orgID {
			continue
		}
		if from != nil && e.RecordedAt.Before(*from) {
			continue
		}
		if to != nil && e.RecordedAt.After(*to) {
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *MemoryComplianceStore) CreateJITElevation(_ context.Context, jit JITElevation) (*JITElevation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if jit.ID == "" {
		jit.ID = "jit_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	now := time.Now().UTC()
	jit.Status = "PENDING"
	jit.CreatedAt = now
	jit.UpdatedAt = now
	m.jits[jit.ID] = jit
	cp := jit
	return &cp, nil
}

func (m *MemoryComplianceStore) GetJITElevation(_ context.Context, orgID, id string) (*JITElevation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jits[id]
	if !ok || j.OrgID != orgID {
		return nil, ErrComplianceNotFound
	}
	populateRemaining(&j)
	return &j, nil
}

func (m *MemoryComplianceStore) ListJITElevations(_ context.Context, orgID, requesterFilter, status string, _, _ *time.Time, _ int) ([]JITElevation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []JITElevation{}
	for _, j := range m.jits {
		if j.OrgID != orgID {
			continue
		}
		if requesterFilter != "" && j.RequesterID != requesterFilter && j.RequesterName != requesterFilter {
			continue
		}
		if status != "" && j.Status != status {
			continue
		}
		populateRemaining(&j)
		out = append(out, j)
	}
	return out, nil
}

func (m *MemoryComplianceStore) ListActiveJITElevations(_ context.Context, orgID, userID, username string) ([]JITElevation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	out := []JITElevation{}
	for _, j := range m.jits {
		if j.OrgID == orgID && (j.RequesterID == userID || j.RequesterName == username) && j.Status == "ACTIVE" && j.ExpiresAt != nil && j.ExpiresAt.After(now) {
			populateRemaining(&j)
			out = append(out, j)
		}
	}
	return out, nil
}

func (m *MemoryComplianceStore) DecideJITElevation(_ context.Context, orgID, id, approver, decision, note string) (*JITElevation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jits[id]
	if !ok || j.OrgID != orgID {
		return nil, ErrComplianceNotFound
	}
	now := time.Now().UTC()
	j.ApproverID = approver
	j.DecisionNote = note
	if strings.ToUpper(decision) == "APPROVE" {
		j.Status = "ACTIVE"
		exp := now.Add(time.Duration(j.DurationMinutes) * time.Minute)
		j.ActivatedAt = &now
		j.ExpiresAt = &exp
	} else {
		j.Status = "REJECTED"
	}
	j.UpdatedAt = now
	m.jits[id] = j
	populateRemaining(&j)
	return &j, nil
}

func (m *MemoryComplianceStore) RevokeJITElevation(_ context.Context, orgID, id, actor, note string) (*JITElevation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jits[id]
	if !ok || j.OrgID != orgID {
		return nil, ErrComplianceNotFound
	}
	now := time.Now().UTC()
	j.Status = "REVOKED"
	j.RevokedAt = &now
	j.DecisionNote = actor + ": " + note
	j.UpdatedAt = now
	m.jits[id] = j
	return &j, nil
}

func (m *MemoryComplianceStore) SweepExpiredJIT(_ context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	var n int64
	for id, j := range m.jits {
		if j.Status == "ACTIVE" && j.ExpiresAt != nil && !j.ExpiresAt.After(now) {
			j.Status = "EXPIRED"
			j.UpdatedAt = now
			m.jits[id] = j
			n++
		}
	}
	return n, nil
}

func (m *MemoryComplianceStore) ListSecretAudits(_ context.Context, _ string, _, _ *time.Time, _ int) ([]SecretAuditRecord, error) {
	return []SecretAuditRecord{}, nil
}

func (m *MemoryComplianceStore) RecordReadAudit(ctx context.Context, evt audit.ReadAuditEvent) (*audit.ReadAuditEvent, error) {
	return m.readAudits.RecordRead(ctx, evt)
}

func (m *MemoryComplianceStore) ListReadAudits(ctx context.Context, f audit.ReadAuditFilter) ([]audit.ReadAuditEvent, error) {
	return m.readAudits.ListReads(ctx, f)
}

func (m *MemoryComplianceStore) GetRetentionPolicy(_ context.Context, orgID string) (*AuditRetentionPolicy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if orgID == "" {
		orgID = platformOrgID
	}
	if p, ok := m.retention[orgID]; ok {
		cp := p
		return &cp, nil
	}
	return &AuditRetentionPolicy{
		OrgID:              orgID,
		RetentionDays:      audit.MinRetentionDays,
		AutoArchiveEnabled: false,
		ArchiveCron:        audit.DefaultArchiveCron,
		PruneAfterArchive:  true,
		ReadAuditMode:      audit.ModeSensitive,
		UpdatedBy:          "system",
	}, nil
}

func (m *MemoryComplianceStore) UpsertRetentionPolicy(_ context.Context, pol AuditRetentionPolicy) (*AuditRetentionPolicy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pol.OrgID == "" {
		pol.OrgID = platformOrgID
	}
	if pol.RetentionDays < audit.MinRetentionDays {
		return nil, fmt.Errorf("retention_days must be >= %d", audit.MinRetentionDays)
	}
	if pol.ReadAuditMode == "" {
		pol.ReadAuditMode = audit.ModeSensitive
	}
	if strings.TrimSpace(pol.ArchiveCron) == "" {
		pol.ArchiveCron = audit.DefaultArchiveCron
	}
	if err := audit.ValidateArchiveCron(pol.ArchiveCron); err != nil {
		return nil, fmt.Errorf("invalid archive_cron: %w", err)
	}
	pol.UpdatedAt = time.Now().UTC()
	m.retention[pol.OrgID] = pol
	cp := pol
	return &cp, nil
}

func (m *MemoryComplianceStore) PurgeExpiredAudits(_ context.Context, orgID, _ string, dryRun bool) (*PurgeResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if orgID == "" {
		orgID = platformOrgID
	}
	days := audit.MinRetentionDays
	if p, ok := m.retention[orgID]; ok && p.RetentionDays >= audit.MinRetentionDays {
		days = p.RetentionDays
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -days)
	var ckDel int64
	kept := make([]CheckpointEvent, 0, len(m.events))
	for _, ev := range m.events {
		if ev.OrgID == orgID && ev.RecordedAt.Before(cutoff) {
			ckDel++
			if !dryRun {
				continue
			}
		}
		kept = append(kept, ev)
	}
	if !dryRun {
		m.events = kept
	}
	return &PurgeResult{
		OrgID:         orgID,
		DryRun:        dryRun,
		RetentionDays: days,
		Cutoff:        cutoff,
		DeletedByTable: map[string]int64{
			"iam.audit_log":        0,
			"oms.secret_audit":     0,
			"iam.checkpoint_event": ckDel,
			"audit.read_log":       0,
		},
		TotalDeleted: ckDel,
	}, nil
}

func (m *MemoryComplianceStore) DeleteUserDomainMemories(_ context.Context, _, _, _ string) (int64, error) {
	return 0, nil
}

func (m *MemoryComplianceStore) InsertErasureReceipt(_ context.Context, rec ErasureReceipt) (*ErasureReceipt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec.OrgID == "" {
		rec.OrgID = platformOrgID
	}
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
	m.receipts = append(m.receipts, rec)
	cp := rec
	return &cp, nil
}

func (m *MemoryComplianceStore) ListErasureReceipts(_ context.Context, orgID string, limit int) ([]ErasureReceipt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if orgID == "" {
		orgID = platformOrgID
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	out := []ErasureReceipt{}
	for i := len(m.receipts) - 1; i >= 0; i-- {
		if m.receipts[i].OrgID == orgID {
			out = append(out, m.receipts[i])
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}
