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

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/tenant"
)

const HeaderJustification = "X-Justification"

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
	RecordedAt time.Time `json:"recordedAt"`
}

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
	ChainVerified bool                        `json:"chainVerified"`
	Files         map[string]ComplianceDigest `json:"files"`
	BundleSHA256  string                      `json:"bundleSha256"`
}

// ComplianceDigest records the SHA-256 digest and row count of one file in a compliance ZIP archive.
type ComplianceDigest struct {
	SHA256 string `json:"sha256"`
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
}

var ErrComplianceNotFound = errors.New("compliance resource not found")

// ComputeCheckpointHash computes the deterministic SHA-256 chain link for a CheckpointEvent.
// Timestamps are canonicalized to UTC microsecond precision to match PostgreSQL TIMESTAMPTZ storage.
func ComputeCheckpointHash(e CheckpointEvent) string {
	payload := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s|%s|%s",
		e.PrevHash, e.OrgID, e.ScopeKind, e.Actor, e.ResourceType, e.ResourceID,
		e.ActionName, e.Justification, e.Outcome, e.RecordedAt.UTC().Truncate(time.Microsecond).Format("2006-01-02T15:04:05.000000Z"))
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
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
	// Built-in baseline safety for compliance export & JIT elevation even if no custom policy row exists yet.
	if scopeKind == "COMPLIANCE_EXPORT" || scopeKind == "JIT_ELEVATION" {
		required = true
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

	fileData := map[string]struct {
		bytes []byte
		rows  int
	}{
		"iam_audit_log.jsonl":     {toJSONL(auditAny), len(auditAny)},
		"checkpoint_events.jsonl": {toJSONL(ckAny), len(ckAny)},
		"jit_elevations.jsonl":    {toJSONL(jitAny), len(jitAny)},
		"secret_audit.jsonl":      {toJSONL(secAny), len(secAny)},
	}

	manifest := &ComplianceBundleManifest{
		SchemaVersion: "1.0",
		OrgID:         orgID,
		ExportedBy:    res.User.Username,
		ExportedAt:    now.Format(time.RFC3339),
		Justification: justification,
		Watermark:     watermark,
		ChainVerified: VerifyCheckpointChain(ckEvents),
		Files:         map[string]ComplianceDigest{},
	}
	if from != nil {
		manifest.WindowFrom = from.UTC().Format(time.RFC3339)
	}
	if to != nil {
		manifest.WindowTo = to.UTC().Format(time.RFC3339)
	}

	fileNames := []string{"iam_audit_log.jsonl", "checkpoint_events.jsonl", "jit_elevations.jsonl", "secret_audit.jsonl"}
	bundleHash := sha256.New()
	bundleHash.Write([]byte(watermark))
	for _, fn := range fileNames {
		fd := fileData[fn]
		sum := sha256.Sum256(fd.bytes)
		hexSum := hex.EncodeToString(sum[:])
		manifest.Files[fn] = ComplianceDigest{SHA256: hexSum, Bytes: len(fd.bytes), Rows: fd.rows}
		bundleHash.Write([]byte(fn + ":" + hexSum + "\n"))
	}
	manifest.BundleSHA256 = hex.EncodeToString(bundleHash.Sum(nil))
	manifestBytes, _ := json.MarshalIndent(manifest, "", "  ")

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
	if err := zw.Close(); err != nil {
		return nil, nil, err
	}
	return zipBuf.Bytes(), manifest, nil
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
	if !h.Svc.IsPlatformAdmin(ctx, cc.Identity) {
		requesterFilter = cc.Identity.User.ID
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	list, err := h.Svc.Compliance.ListJITElevations(ctx, cc.Identity.User.OrgID, requesterFilter, status, nil, nil, 100)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "JIT_LIST_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"elevations": list})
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
	updated, err := h.Svc.Compliance.DecideJITElevation(ctx, cc.Identity.User.OrgID, id, cc.Identity.User.Username, in.Decision, in.Note)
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
		"note":      in.Note,
	})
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
	if !h.Svc.IsPlatformAdmin(ctx, cc.Identity) && cur.RequesterID != cc.Identity.User.ID {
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
	w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition, X-Compliance-Bundle-SHA256, X-Compliance-Watermark")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(zipBytes)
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
		var prevHash string
		err := tx.QueryRow(ctx, `
SELECT entry_hash FROM iam.checkpoint_event
WHERE org_id = $1
ORDER BY recorded_at DESC, id DESC
LIMIT 1`, evt.OrgID).Scan(&prevHash)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		evt.PrevHash = prevHash
		evt.EntryHash = ComputeCheckpointHash(evt)
		return tx.QueryRow(ctx, `
INSERT INTO iam.checkpoint_event
  (id, org_id, policy_id, scope_kind, actor, actor_roles, resource_type, resource_id, action_name,
   justification, outcome, metadata, prev_hash, entry_hash, recorded_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::jsonb, $13, $14, $15)
RETURNING id, org_id, policy_id, scope_kind, actor, actor_roles, resource_type, resource_id, action_name,
          justification, outcome, metadata, prev_hash, entry_hash, recorded_at`,
			evt.ID, evt.OrgID, evt.PolicyID, evt.ScopeKind, evt.Actor, evt.ActorRoles,
			evt.ResourceType, evt.ResourceID, evt.ActionName, evt.Justification, evt.Outcome,
			string(metaJSON), evt.PrevHash, evt.EntryHash, evt.RecordedAt,
		).Scan(&out.ID, &out.OrgID, &out.PolicyID, &out.ScopeKind, &out.Actor, &out.ActorRoles,
			&out.ResourceType, &out.ResourceID, &out.ActionName, &out.Justification, &out.Outcome,
			&outMeta, &out.PrevHash, &out.EntryHash, &out.RecordedAt)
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
       justification, outcome, metadata, prev_hash, entry_hash, recorded_at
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
				&metaRaw, &e.PrevHash, &e.EntryHash, &e.RecordedAt); err != nil {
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
SELECT id, org_id, secret_name, action, actor, consumer, detail, recorded_at
FROM oms.secret_audit
WHERE org_id = $1
  AND ($2::timestamptz IS NULL OR recorded_at >= $2)
  AND ($3::timestamptz IS NULL OR recorded_at <= $3)
ORDER BY recorded_at DESC
LIMIT $4`, orgID, from, to, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r SecretAuditRecord
			if err := rows.Scan(&r.ID, &r.OrgID, &r.SecretName, &r.Action, &r.Actor, &r.Consumer, &r.Detail, &r.RecordedAt); err != nil {
				return err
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
	mu       sync.Mutex
	policies map[string]CheckpointPolicy
	events   []CheckpointEvent
	jits     map[string]JITElevation
}

func NewMemoryComplianceStore() *MemoryComplianceStore {
	return &MemoryComplianceStore{
		policies: map[string]CheckpointPolicy{
			"ckp_default_export": {
				ID: "ckp_default_export", OrgID: "default", APIName: "compliance_export_justification",
				DisplayName: "Export Justification", ScopeKind: "COMPLIANCE_EXPORT", TargetPattern: "*",
				RequireJustification: true, MinLength: 6, Enabled: true,
			},
		},
		jits: map[string]JITElevation{},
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
	for i := len(m.events) - 1; i >= 0; i-- {
		if m.events[i].OrgID == evt.OrgID {
			evt.PrevHash = m.events[i].EntryHash
			break
		}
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
