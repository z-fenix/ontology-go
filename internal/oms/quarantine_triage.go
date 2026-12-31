package oms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	quarantineSourceIndexer  = "indexer"
	quarantineSourcePipeline = "pipeline"
	quarantineRedactedToken  = "[REDACTED]"
	minDiscardReasonRunes    = 8
)

// QuarantineTriageItem is one unified steward triage record from either indexer.sync_quarantine
// or pipeline.quarantine_row, with unauthorized properties redacted to "[REDACTED]".
type QuarantineTriageItem struct {
	ID               string         `json:"id"`
	Source           string         `json:"source"`
	OrgID            string         `json:"orgId"`
	Ontology         string         `json:"ontology"`
	ObjectType       string         `json:"objectType"`
	SourceID         string         `json:"sourceId,omitempty"`
	PipelineID       string         `json:"pipelineId,omitempty"`
	PipelineName     string         `json:"pipelineName,omitempty"`
	RunID            string         `json:"runId,omitempty"`
	NodeID           string         `json:"nodeId,omitempty"`
	RuleName         string         `json:"ruleName,omitempty"`
	FromState        string         `json:"fromState,omitempty"`
	ToState          string         `json:"toState,omitempty"`
	RowPK            string         `json:"rowPk"`
	RowPayload       map[string]any `json:"rowPayload"`
	PatchedPayload   map[string]any `json:"patchedPayload,omitempty"`
	RedactedFields   []string       `json:"redactedFields,omitempty"`
	FailureReason    string         `json:"failureReason"`
	Status           string         `json:"status"`
	ResolutionReason string         `json:"resolutionReason,omitempty"`
	ResolvedBy       string         `json:"resolvedBy,omitempty"`
	ResolvedAt       *time.Time     `json:"resolvedAt,omitempty"`
	ReplayedVersion  *int64         `json:"replayedVersion,omitempty"`
	CreatedAt        time.Time      `json:"createdAt"`
}

type quarantineReplayRequest struct {
	Source string         `json:"source,omitempty"`
	Patch  map[string]any `json:"patch,omitempty"`
	Reason string         `json:"reason,omitempty"`
}

type quarantineBatchReplayItem struct {
	ID     string         `json:"id"`
	Source string         `json:"source,omitempty"`
	Patch  map[string]any `json:"patch,omitempty"`
}

type quarantineBatchReplayRequest struct {
	Items  []quarantineBatchReplayItem `json:"items"`
	Reason string                      `json:"reason,omitempty"`
}

type quarantineBatchReplayOutcome struct {
	ID         string                `json:"id"`
	Source     string                `json:"source"`
	Status     string                `json:"status"` // REPLAYED | REJECTED | ERROR
	ErrorCode  string                `json:"errorCode,omitempty"`
	Error      string                `json:"error,omitempty"`
	Violations []string              `json:"violations,omitempty"`
	Item       *QuarantineTriageItem `json:"item,omitempty"`
}

type quarantineDiscardRequest struct {
	Source string `json:"source,omitempty"`
	Reason string `json:"reason"`
}

func (h *Handler) effectiveClearances() authz.Clearances {
	if raw := strings.TrimSpace(os.Getenv("ONTO_CLEARANCE_GROUPS")); raw != "" {
		if c, err := authz.ParseClearances(raw); err == nil {
			return c
		}
	}
	return authz.Clearances{}
}

func (h *Handler) checkQuarantineObjectTypeAccess(
	r *http.Request,
	ont *spec.CompiledOntology,
	objectType string,
	p auth.Principal,
) (allowed bool, errCode, errMsg string) {
	if objectType == "" {
		return h.isOwner(r), "PERMISSION_DENIED", "objectType is unknown and requires ontology owner membership"
	}
	ot := ont.ObjectTypes[objectType]
	if ot == nil {
		return h.isOwner(r), "PERMISSION_DENIED", fmt.Sprintf("objectType %q is not active in ontology %q", objectType, ont.APIName)
	}
	if !authz.ObjectTypePermittedByMarkings(ot, p.Markings) {
		missing := authz.MissingMarkings(p.Markings, ot.Markings)
		return false, "MARKING_REQUIRED", fmt.Sprintf("objectType %q requires markings %v", ot.APIName, missing)
	}
	activePurposes := p.AuthorizedPurposesForOntology(ont.APIName)
	if ok, reason := authz.ObjectTypePermittedByPurpose(ot, activePurposes); !ok {
		return false, "PURPOSE_REQUIRED", reason
	}
	if ot.Authz != nil && !h.isOwner(r) && p.EmergencySessionID == "" {
		prot := h.loadProtection(r)
		if !prot.CanContribute(p, h.ownerGroups) {
			return false, "PERMISSION_DENIED", fmt.Sprintf("read permission on protected objectType %q required", ot.APIName)
		}
	}
	return true, "", ""
}

func (h *Handler) redactQuarantinePayload(
	ot *spec.ObjectType,
	ontName string,
	p auth.Principal,
	raw map[string]any,
) (map[string]any, []string) {
	if raw == nil {
		return map[string]any{}, nil
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		out[k] = v
	}
	if ot == nil {
		return out, nil
	}
	level := h.effectiveClearances().LevelFor(p.Groups, p.Clearance)
	activePurposes := p.AuthorizedPurposesForOntology(ontName)
	actor := authz.ActorFromPrincipal(p)
	redactedSet := map[string]bool{}

	for k, val := range out {
		prop := ot.Properties[k]
		if prop == nil {
			continue
		}
		if val == nil {
			// Still protect Cipher/Markings/PBAC/sensitivity metadata if key is present with non-nil value;
			// nil stays nil unless Cipher/Markings/sensitivity hides even presence.
			if prop.Cipher != nil || authz.NeedsRedaction(prop, level) ||
				(len(prop.Markings) > 0 && !authz.SatisfiesMarkings(p.Markings, prop.Markings)) ||
				((prop.RequirePurpose || len(prop.AllowedPurposes) > 0) && !authz.PropertyPermittedByPurpose(prop, activePurposes)) {
				out[k] = quarantineRedactedToken
				redactedSet[k] = true
			}
			continue
		}
		redact := false
		if prop.Cipher != nil {
			redact = true
		}
		if !redact && authz.NeedsRedaction(prop, level) {
			redact = true
		}
		if !redact && len(prop.Markings) > 0 && !authz.SatisfiesMarkings(p.Markings, prop.Markings) {
			redact = true
		}
		if !redact && (prop.RequirePurpose || len(prop.AllowedPurposes) > 0) && !authz.PropertyPermittedByPurpose(prop, activePurposes) {
			redact = true
		}
		if !redact && prop.MaskingPolicy != nil && len(prop.MaskingPolicy.Rules) > 0 {
			unmasked, _, _, err := authz.MatchPropertyMasking(ot, prop, actor, raw)
			if err != nil || !unmasked {
				redact = true
			}
		}
		if redact {
			out[k] = quarantineRedactedToken
			redactedSet[k] = true
		}
	}
	redacted := make([]string, 0, len(redactedSet))
	for k := range redactedSet {
		redacted = append(redacted, k)
	}
	sort.Strings(redacted)
	return out, redacted
}

func (h *Handler) recordQuarantineReadAudit(
	r *http.Request,
	ontName, objectType, operation string,
	returnedCount int,
	markings []string,
	meta map[string]any,
) error {
	if h.readAudit == nil {
		return nil
	}
	p := principalFrom(r)
	evt := audit.ReadAuditEvent{
		OrgID:              tenant.OrgFrom(r.Context()),
		Ontology:           ontName,
		Channel:            audit.ChannelQuarantineTriage,
		Operation:          operation,
		Actor:              p.ID,
		ActorRoles:         p.Groups,
		IPAddr:             r.RemoteAddr,
		ObjectType:         objectType,
		Sensitivity:        "CONFIDENTIAL",
		Markings:           markings,
		PurposeID:          p.Purpose,
		EmergencySessionID: p.EmergencySessionID,
		QueryHash:          audit.QueryHash(meta),
		ReturnedCount:      returnedCount,
		Outcome:            "ALLOWED",
		Metadata:           meta,
	}
	if _, err := h.readAudit.RecordRead(r.Context(), evt); err != nil {
		mode := audit.ModeFromEnv()
		if pgAudit, ok := h.readAudit.(*audit.PGReadAuditStore); ok {
			mode = pgAudit.ReadAuditModeForOrg(r.Context(), evt.OrgID)
		}
		if audit.ShouldFailClosed(evt, mode) {
			return apperr.New(http.StatusServiceUnavailable, "READ_AUDIT_UNAVAILABLE", "mandatory quarantine triage read audit write failed")
		}
	}
	return nil
}

func (h *Handler) listQuarantineTriage(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := principalFrom(r)
	sourceFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("source")))
	if sourceFilter == "" {
		sourceFilter = "all"
	}
	if sourceFilter != "all" && sourceFilter != quarantineSourceIndexer && sourceFilter != quarantineSourcePipeline {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_SOURCE", "source must be all, indexer, or pipeline"))
		return
	}
	objectTypeFilter := strings.TrimSpace(r.URL.Query().Get("objectType"))
	statusFilter := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))
	if statusFilter != "" && statusFilter != "QUARANTINED" && statusFilter != "REPLAYED" && statusFilter != "DISCARDED" {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_STATUS", "status must be QUARANTINED, REPLAYED, or DISCARDED"))
		return
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
	if limit <= 0 || limit > 500 {
		limit = 100
	}

	if objectTypeFilter != "" {
		if ok, code, msg := h.checkQuarantineObjectTypeAccess(r, ont, objectTypeFilter, p); !ok {
			httpx.WriteError(w, r, apperr.New(http.StatusForbidden, code, "%s", msg))
			return
		}
	}

	orgID := tenant.OrgFrom(r.Context())
	var rawItems []QuarantineTriageItem
	err = tenant.WithReadTx(r.Context(), pool, func(tx pgx.Tx) error {
		if sourceFilter == "all" || sourceFilter == quarantineSourceIndexer {
			q := `
SELECT id, org_id, ontology, object_type, source_id, row_pk, from_state, to_state,
       row_payload, patched_payload, failure_reason, status, resolution_reason,
       resolved_by, resolved_at, replayed_version, created_at
FROM indexer.sync_quarantine
WHERE org_id = $1 AND ontology = $2`
			args := []any{orgID, ont.APIName}
			if objectTypeFilter != "" {
				args = append(args, objectTypeFilter)
				q += fmt.Sprintf(" AND object_type = $%d", len(args))
			}
			if statusFilter != "" {
				args = append(args, statusFilter)
				q += fmt.Sprintf(" AND status = $%d", len(args))
			}
			args = append(args, limit)
			q += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))
			rows, qerr := tx.Query(r.Context(), q, args...)
			if qerr != nil {
				return qerr
			}
			for rows.Next() {
				var it QuarantineTriageItem
				var rawPayload, rawPatched []byte
				if serr := rows.Scan(
					&it.ID, &it.OrgID, &it.Ontology, &it.ObjectType, &it.SourceID,
					&it.RowPK, &it.FromState, &it.ToState, &rawPayload, &rawPatched,
					&it.FailureReason, &it.Status, &it.ResolutionReason,
					&it.ResolvedBy, &it.ResolvedAt, &it.ReplayedVersion, &it.CreatedAt,
				); serr != nil {
					rows.Close()
					return serr
				}
				it.Source = quarantineSourceIndexer
				_ = json.Unmarshal(rawPayload, &it.RowPayload)
				if len(rawPatched) > 0 {
					_ = json.Unmarshal(rawPatched, &it.PatchedPayload)
				}
				rawItems = append(rawItems, it)
			}
			if rerr := rows.Err(); rerr != nil {
				rows.Close()
				return rerr
			}
			rows.Close()
		}

		if sourceFilter == "all" || sourceFilter == quarantineSourcePipeline {
			q := `
SELECT id, org_id, ontology, target_object_type, pipeline_id, pipeline_name, run_id,
       node_id, rule_name, row_pk, row_payload, patched_payload, failure_reason, status,
       resolution_reason, COALESCE(NULLIF(resolved_by, ''), replayed_by),
       COALESCE(resolved_at, replayed_at), replayed_version, created_at
FROM pipeline.quarantine_row
WHERE org_id = $1 AND ontology = $2`
			args := []any{orgID, ont.APIName}
			if objectTypeFilter != "" {
				args = append(args, objectTypeFilter)
				q += fmt.Sprintf(" AND target_object_type = $%d", len(args))
			}
			if statusFilter != "" {
				args = append(args, statusFilter)
				q += fmt.Sprintf(" AND status = $%d", len(args))
			}
			args = append(args, limit)
			q += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args))
			rows, qerr := tx.Query(r.Context(), q, args...)
			if qerr != nil {
				return qerr
			}
			for rows.Next() {
				var it QuarantineTriageItem
				var rawPayload, rawPatched []byte
				if serr := rows.Scan(
					&it.ID, &it.OrgID, &it.Ontology, &it.ObjectType, &it.PipelineID, &it.PipelineName,
					&it.RunID, &it.NodeID, &it.RuleName, &it.RowPK, &rawPayload, &rawPatched,
					&it.FailureReason, &it.Status, &it.ResolutionReason,
					&it.ResolvedBy, &it.ResolvedAt, &it.ReplayedVersion, &it.CreatedAt,
				); serr != nil {
					rows.Close()
					return serr
				}
				it.Source = quarantineSourcePipeline
				_ = json.Unmarshal(rawPayload, &it.RowPayload)
				if len(rawPatched) > 0 {
					_ = json.Unmarshal(rawPatched, &it.PatchedPayload)
				}
				rawItems = append(rawItems, it)
			}
			if rerr := rows.Err(); rerr != nil {
				rows.Close()
				return rerr
			}
			rows.Close()
		}
		return nil
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	sort.SliceStable(rawItems, func(i, j int) bool {
		return rawItems[i].CreatedAt.After(rawItems[j].CreatedAt)
	})

	visible := make([]QuarantineTriageItem, 0, len(rawItems))
	hiddenByAuth := 0
	var markingsUnion []string
	for _, it := range rawItems {
		if ok, _, _ := h.checkQuarantineObjectTypeAccess(r, ont, it.ObjectType, p); !ok {
			hiddenByAuth++
			continue
		}
		ot := ont.ObjectTypes[it.ObjectType]
		if ot != nil && len(ot.Markings) > 0 {
			markingsUnion = authz.UnionMarkings(markingsUnion, ot.Markings)
		}
		sanitizedPayload, redacted1 := h.redactQuarantinePayload(ot, ont.APIName, p, it.RowPayload)
		it.RowPayload = sanitizedPayload
		redactedSet := map[string]bool{}
		for _, f := range redacted1 {
			redactedSet[f] = true
		}
		if len(it.PatchedPayload) > 0 {
			sanitizedPatched, redacted2 := h.redactQuarantinePayload(ot, ont.APIName, p, it.PatchedPayload)
			it.PatchedPayload = sanitizedPatched
			for _, f := range redacted2 {
				redactedSet[f] = true
			}
		}
		if len(redactedSet) > 0 {
			it.RedactedFields = make([]string, 0, len(redactedSet))
			for f := range redactedSet {
				it.RedactedFields = append(it.RedactedFields, f)
			}
			sort.Strings(it.RedactedFields)
		}
		visible = append(visible, it)
		if len(visible) >= limit {
			break
		}
	}

	auditObjType := objectTypeFilter
	if auditObjType == "" {
		auditObjType = "*"
	}
	if aerr := h.recordQuarantineReadAudit(r, ont.APIName, auditObjType, "LIST_QUARANTINE", len(visible), markingsUnion, map[string]any{
		"source":       sourceFilter,
		"objectType":   objectTypeFilter,
		"status":       statusFilter,
		"limit":        limit,
		"hiddenByAuth": hiddenByAuth,
	}); aerr != nil {
		httpx.WriteError(w, r, aerr)
		return
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology":     ont.APIName,
		"items":        visible,
		"total":        len(visible),
		"hiddenByAuth": hiddenByAuth,
	})
}

func (h *Handler) replayQuarantineTriage(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	var req quarantineReplayRequest
	if r.ContentLength > 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	item, violations, err := h.replayOneQuarantineItem(r, pool, ont, id, req.Source, req.Patch, req.Reason)
	if err != nil {
		if len(violations) > 0 {
			httpx.WriteJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"error": map[string]any{
					"code":       "QUARANTINE_REPLAY_REJECTED",
					"message":    err.Error(),
					"violations": violations,
				},
			})
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"item": item,
	})
}

func (h *Handler) replayQuarantineTriageBatch(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var req quarantineBatchReplayRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if len(req.Items) == 0 {
		httpx.WriteError(w, r, apperr.BadRequest("EMPTY_BATCH", "items must contain at least one quarantine record"))
		return
	}
	if len(req.Items) > 200 {
		httpx.WriteError(w, r, apperr.BadRequest("BATCH_TOO_LARGE", "at most 200 quarantine records can be replayed in one batch"))
		return
	}

	results := make([]quarantineBatchReplayOutcome, 0, len(req.Items))
	replayed, rejected := 0, 0
	for _, entry := range req.Items {
		item, violations, rerr := h.replayOneQuarantineItem(r, pool, ont, strings.TrimSpace(entry.ID), entry.Source, entry.Patch, req.Reason)
		if rerr != nil {
			rejected++
			code := "QUARANTINE_REPLAY_REJECTED"
			status := "REJECTED"
			var ae *apperr.Error
			if errors.As(rerr, &ae) {
				code = ae.Code
				if ae.HTTPStatus != http.StatusUnprocessableEntity {
					status = "ERROR"
				}
			}
			results = append(results, quarantineBatchReplayOutcome{
				ID:         entry.ID,
				Source:     entry.Source,
				Status:     status,
				ErrorCode:  code,
				Error:      rerr.Error(),
				Violations: violations,
			})
			continue
		}
		replayed++
		results = append(results, quarantineBatchReplayOutcome{
			ID:     item.ID,
			Source: item.Source,
			Status: "REPLAYED",
			Item:   item,
		})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology": ont.APIName,
		"replayed": replayed,
		"rejected": rejected,
		"results":  results,
	})
}

func (h *Handler) discardQuarantineTriage(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	var req quarantineDiscardRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if utf8.RuneCountInString(reason) < minDiscardReasonRunes {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_DISCARD_REASON", "discard reason must be at least %d characters", minDiscardReasonRunes))
		return
	}
	p := principalFrom(r)
	orgID := tenant.OrgFrom(r.Context())

	var updated QuarantineTriageItem
	var resolvedSource string
	err = tenant.WithTx(r.Context(), pool, func(tx pgx.Tx) error {
		item, src, lerr := loadQuarantineRowForUpdate(r.Context(), tx, orgID, ont.APIName, id, req.Source)
		if lerr != nil {
			return lerr
		}
		resolvedSource = src
		if ok, code, msg := h.checkQuarantineObjectTypeAccess(r, ont, item.ObjectType, p); !ok {
			return apperr.New(http.StatusForbidden, code, "%s", msg)
		}
		if item.Status != "QUARANTINED" {
			return apperr.New(http.StatusConflict, "QUARANTINE_ALREADY_RESOLVED", "quarantine row %q is already %s", id, item.Status)
		}
		now := time.Now().UTC()
		if src == quarantineSourceIndexer {
			_, uerr := tx.Exec(r.Context(), `
UPDATE indexer.sync_quarantine
SET status = 'DISCARDED', resolution_reason = $1, resolved_by = $2, resolved_at = $3
WHERE org_id = $4 AND ontology = $5 AND id = $6`,
				reason, p.ID, now, orgID, ont.APIName, id)
			if uerr != nil {
				return uerr
			}
		} else {
			_, uerr := tx.Exec(r.Context(), `
UPDATE pipeline.quarantine_row
SET status = 'DISCARDED', resolution_reason = $1, resolved_by = $2, resolved_at = $3,
    replayed_by = $2, replayed_at = $3
WHERE org_id = $4 AND ontology = $5 AND id = $6`,
				reason, p.ID, now, orgID, ont.APIName, id)
			if uerr != nil {
				return uerr
			}
		}
		item.Status = "DISCARDED"
		item.ResolutionReason = reason
		item.ResolvedBy = p.ID
		item.ResolvedAt = &now
		updated = item
		return nil
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	ot := ont.ObjectTypes[updated.ObjectType]
	updated.RowPayload, updated.RedactedFields = h.redactQuarantinePayload(ot, ont.APIName, p, updated.RowPayload)
	if len(updated.PatchedPayload) > 0 {
		updated.PatchedPayload, _ = h.redactQuarantinePayload(ot, ont.APIName, p, updated.PatchedPayload)
	}
	var markings []string
	if ot != nil {
		markings = ot.Markings
	}
	_ = h.recordQuarantineReadAudit(r, ont.APIName, updated.ObjectType, "DISCARD_QUARANTINE", 1, markings, map[string]any{
		"id":     id,
		"source": resolvedSource,
		"reason": reason,
	})
	if h.svc != nil {
		h.svc.recordStudioAudit(r.Context(), ont.APIName, tenant.DefaultBranch, "QUARANTINE_DISCARD", p.ID,
			fmt.Sprintf("discarded %s quarantine row %s (%s/%s)", resolvedSource, id, updated.ObjectType, updated.RowPK),
			map[string]any{"id": id, "source": resolvedSource, "objectType": updated.ObjectType, "rowPk": updated.RowPK, "reason": reason})
	}
	refreshQuarantineBacklogMetric(r.Context(), pool, orgID, ont.APIName, resolvedSource)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"item": updated})
}

func (h *Handler) replayOneQuarantineItem(
	r *http.Request,
	pool *pgxpool.Pool,
	ont *spec.CompiledOntology,
	id, sourceHint string,
	patch map[string]any,
	reason string,
) (*QuarantineTriageItem, []string, error) {
	if id == "" {
		return nil, nil, apperr.BadRequest("INVALID_ID", "quarantine row id is required")
	}
	p := principalFrom(r)
	orgID := tenant.OrgFrom(r.Context())
	objStore := objstore.New(pool)
	if h.secrets != nil && h.secrets.BuiltIn != nil {
		objStore.CipherSealer = h.secrets.BuiltIn.SealCipherUpdate
	}

	var result QuarantineTriageItem
	var resolvedSource string
	var violations []string

	err := tenant.WithTx(r.Context(), pool, func(tx pgx.Tx) error {
		item, src, lerr := loadQuarantineRowForUpdate(r.Context(), tx, orgID, ont.APIName, id, sourceHint)
		if lerr != nil {
			return lerr
		}
		resolvedSource = src
		if ok, code, msg := h.checkQuarantineObjectTypeAccess(r, ont, item.ObjectType, p); !ok {
			return apperr.New(http.StatusForbidden, code, "%s", msg)
		}
		if item.Status != "QUARANTINED" {
			return apperr.New(http.StatusConflict, "QUARANTINE_ALREADY_RESOLVED", "quarantine row %q is already %s", id, item.Status)
		}
		ot := ont.ObjectTypes[item.ObjectType]
		if ot == nil {
			return apperr.BadRequest("UNKNOWN_OBJECT_TYPE", "objectType %q is not active in ontology %q", item.ObjectType, ont.APIName)
		}

		// Determine fields redacted from this steward so placeholder echo is ignored while blind overwrites are blocked.
		_, redactedFields := h.redactQuarantinePayload(ot, ont.APIName, p, item.RowPayload)
		redactedSet := map[string]bool{}
		for _, f := range redactedFields {
			redactedSet[f] = true
		}

		merged := make(map[string]any, len(item.RowPayload)+len(patch))
		for k, v := range item.RowPayload {
			merged[k] = v
		}
		appliedPatch := map[string]any{}
		for k, v := range patch {
			if redactedSet[k] {
				if sv, ok := v.(string); ok && sv == quarantineRedactedToken {
					continue
				}
				return apperr.New(http.StatusForbidden, "REDACTED_FIELD_FORBIDDEN", "cannot modify redacted property %q without clearance/markings/purpose", k)
			}
			merged[k] = v
			appliedPatch[k] = v
		}

		pk := strings.TrimSpace(item.RowPK)
		if rawPK, ok := merged[ot.PrimaryKey]; ok && rawPK != nil && strings.TrimSpace(fmt.Sprint(rawPK)) != "" {
			pk = strings.TrimSpace(fmt.Sprint(rawPK))
		}
		if pk == "" {
			violations = append(violations, fmt.Sprintf("primary key %s.%s is required", ot.APIName, ot.PrimaryKey))
			return fmt.Errorf("quarantine replay validation failed: %s", strings.Join(violations, "; "))
		}
		merged[ot.PrimaryKey] = pk

		// 1. Validate required fields, scalar types, and declarative Constraints.
		violations = append(violations, validateQuarantineRowSchema(ont, ot, merged)...)

		// 2. Pipeline EXPECTATIONS validation when replaying a pipeline quarantine row.
		if src == quarantineSourcePipeline && h.pipelines != nil && item.PipelineID != "" {
			if perr := h.pipelines.ValidateQuarantineRowPayload(r.Context(), ont, ont.APIName, item.PipelineID, item.ID, merged); perr != nil {
				violations = append(violations, perr.Error())
			}
		}

		// 3. Load existing object (if any) to verify StateMachine transition rules.
		ref := objstore.ObjectRef{Type: ot.APIName, PK: pk}
		var prevProps map[string]any
		prevDeleted := false
		isNew := true
		existing, gerr := loadObjectInTx(r.Context(), tx, ont, ot, orgID, pk)
		if gerr != nil {
			return gerr
		}
		if existing != nil {
			isNew = false
			prevProps = existing.props
			prevDeleted = existing.deleted
		}
		if violated, _, _, smReason := objstore.CheckStateMachineSyncTransition(ot, prevProps, prevDeleted, isNew, merged); violated {
			violations = append(violations, smReason)
		}

		// 4. Declarative row-level HealthChecks (completeness, numericBounds, distribution, customPredicates).
		violations = append(violations, validateQuarantineRowHealthChecks(ot, merged)...)

		if len(violations) > 0 {
			return fmt.Errorf("quarantine replay validation failed (%d violation(s)): %s", len(violations), strings.Join(violations, "; "))
		}

		// Build materialized write payload (skipping derived & vector properties).
		writeProps := make(map[string]any, len(merged))
		for _, pn := range ot.PropertyOrder {
			prop := ot.Properties[pn]
			if prop == nil || prop.IsDerived() || prop.Type.Base == spec.TVector {
				continue
			}
			if val, ok := merged[pn]; ok {
				writeProps[pn] = val
			}
		}

		editOp := objstore.OpCreate
		restore := false
		expectedVer := int64(0)
		if !isNew {
			if prevDeleted {
				editOp = objstore.OpCreate
				restore = true
				expectedVer = existing.version
			} else {
				editOp = objstore.OpModify
				expectedVer = existing.version
				delete(writeProps, ot.PrimaryKey)
			}
		}

		vers, aerr := objStore.ApplyEdits(r.Context(), tx, ont, []objstore.Edit{{
			Op:              editOp,
			Ref:             ref,
			Changes:         writeProps,
			Restore:         restore,
			ExpectedVersion: expectedVer,
		}})
		if aerr != nil {
			violations = append(violations, aerr.Error())
			return fmt.Errorf("quarantine replay write validation failed: %w", aerr)
		}
		newVer := vers[ref]

		// 5. Post-upsert CrossObjectInvariants check inside the SAME PG transaction (rolls back on violation).
		if ot.HealthChecks != nil {
			for _, inv := range ot.HealthChecks.CrossObjectInvariants {
				_, violCount, samplePKs, ierr := objstore.CountCrossObjectInvariantViolations(r.Context(), tx, ont, ot.APIName, inv)
				if ierr != nil {
					violations = append(violations, fmt.Sprintf("crossObjectInvariant %q evaluation failed: %v", inv.Name, ierr))
					return fmt.Errorf("quarantine replay invariant evaluation failed: %w", ierr)
				}
				if violCount > 0 && slices.Contains(samplePKs, pk) {
					violations = append(violations, fmt.Sprintf("crossObjectInvariant %q (%s via %s) violated by replayed %s/%s",
						inv.Name, inv.Kind, inv.Link, ot.APIName, pk))
					return fmt.Errorf("quarantine replay violated crossObjectInvariant %q", inv.Name)
				}
			}
		}

		// 6. Emit edits.outbox with source='QUARANTINE_REPLAY'.
		changed := make([]string, 0, len(writeProps))
		for k := range writeProps {
			changed = append(changed, k)
		}
		sort.Strings(changed)
		if oerr := objstore.EmitObjectEdited(r.Context(), tx, ot.APIName, pk, objstore.ObjectEditedPayload{
			OrgID:           orgID,
			Ontology:        ont.APIName,
			Source:          objstore.OutboxSourceQuarantineReplay,
			Op:              editOp,
			OntologyVersion: ont.Version,
			ChangedFields:   changed,
			Before:          prevProps,
			After:           merged,
		}); oerr != nil {
			return oerr
		}

		// 7. Persist REPLAYED status & audit columns on the quarantine record.
		now := time.Now().UTC()
		patchedJSON, _ := json.Marshal(appliedPatch)
		mergedJSON, _ := json.Marshal(merged)
		resReason := strings.TrimSpace(reason)
		if resReason == "" {
			resReason = "replayed after steward triage"
		}
		if src == quarantineSourceIndexer {
			_, uerr := tx.Exec(r.Context(), `
UPDATE indexer.sync_quarantine
SET status = 'REPLAYED', patched_payload = $1::jsonb, resolution_reason = $2,
    resolved_by = $3, resolved_at = $4, replayed_version = $5
WHERE org_id = $6 AND ontology = $7 AND id = $8`,
				string(patchedJSON), resReason, p.ID, now, newVer, orgID, ont.APIName, id)
			if uerr != nil {
				return uerr
			}
		} else {
			_, uerr := tx.Exec(r.Context(), `
UPDATE pipeline.quarantine_row
SET status = 'REPLAYED', row_payload = $1::jsonb, patched_payload = $2::jsonb,
    resolution_reason = $3, resolved_by = $4, resolved_at = $5,
    replayed_by = $4, replayed_at = $5, replayed_version = $6
WHERE org_id = $7 AND ontology = $8 AND id = $9`,
				string(mergedJSON), string(patchedJSON), resReason, p.ID, now, newVer, orgID, ont.APIName, id)
			if uerr != nil {
				return uerr
			}
		}

		item.RowPK = pk
		item.RowPayload = merged
		item.PatchedPayload = appliedPatch
		item.Status = "REPLAYED"
		item.ResolutionReason = resReason
		item.ResolvedBy = p.ID
		item.ResolvedAt = &now
		item.ReplayedVersion = &newVer
		result = item
		return nil
	})
	if err != nil {
		return nil, violations, err
	}

	ot := ont.ObjectTypes[result.ObjectType]
	result.RowPayload, result.RedactedFields = h.redactQuarantinePayload(ot, ont.APIName, p, result.RowPayload)
	if len(result.PatchedPayload) > 0 {
		result.PatchedPayload, _ = h.redactQuarantinePayload(ot, ont.APIName, p, result.PatchedPayload)
	}
	var markings []string
	if ot != nil {
		markings = ot.Markings
	}
	_ = h.recordQuarantineReadAudit(r, ont.APIName, result.ObjectType, "REPLAY_QUARANTINE", 1, markings, map[string]any{
		"id":      id,
		"source":  resolvedSource,
		"rowPk":   result.RowPK,
		"version": result.ReplayedVersion,
	})
	if h.svc != nil {
		h.svc.recordStudioAudit(r.Context(), ont.APIName, tenant.DefaultBranch, "QUARANTINE_REPLAY", p.ID,
			fmt.Sprintf("replayed %s quarantine row %s (%s/%s)", resolvedSource, id, result.ObjectType, result.RowPK),
			map[string]any{"id": id, "source": resolvedSource, "objectType": result.ObjectType, "rowPk": result.RowPK, "reason": result.ResolutionReason})
	}
	refreshQuarantineBacklogMetric(r.Context(), pool, orgID, ont.APIName, resolvedSource)
	return &result, nil, nil
}

type existingObjSnapshot struct {
	version int64
	deleted bool
	props   map[string]any
}

func loadObjectInTx(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, ot *spec.ObjectType, orgID, pk string) (*existingObjSnapshot, error) {
	if ot == nil {
		return nil, nil
	}
	tableName := ot.TableName
	if tableName == "" {
		tableName = spec.ObjectTableName(ont.APIName, ot.APIName)
	}
	schema, tbl := objstore.Schema, tableName
	if s, t, ok := strings.Cut(tableName, "."); ok {
		schema, tbl = s, t
	}
	tableSQL := pgx.Identifier{schema, tbl}.Sanitize()
	colNames := make([]string, 0, len(ot.PropertyOrder))
	propNames := make([]string, 0, len(ot.PropertyOrder))
	for _, pn := range ot.PropertyOrder {
		prop := ot.Properties[pn]
		if prop == nil || prop.IsDerived() || prop.Type.Base == spec.TVector {
			continue
		}
		colNames = append(colNames, pgx.Identifier{objstore.ColumnName(prop)}.Sanitize())
		propNames = append(propNames, pn)
	}
	selectList := `"_version", "_deleted"`
	if len(colNames) > 0 {
		selectList += ", " + strings.Join(colNames, ", ")
	}
	row := tx.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE "_org_id" = $1 AND "_pk" = $2`, selectList, tableSQL), orgID, pk)
	vals := make([]any, 2+len(propNames))
	var ver int64
	var deleted bool
	vals[0] = &ver
	vals[1] = &deleted
	rawProps := make([]any, len(propNames))
	for i := range propNames {
		vals[2+i] = &rawProps[i]
	}
	if err := row.Scan(vals...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	props := make(map[string]any, len(propNames))
	for i, pn := range propNames {
		props[pn] = rawProps[i]
	}
	return &existingObjSnapshot{version: ver, deleted: deleted, props: props}, nil
}

func loadQuarantineRowForUpdate(
	ctx context.Context,
	tx pgx.Tx,
	orgID, ontology, id, sourceHint string,
) (QuarantineTriageItem, string, error) {
	hint := strings.ToLower(strings.TrimSpace(sourceHint))
	tryIndexer := hint == "" || hint == quarantineSourceIndexer
	tryPipeline := hint == "" || hint == quarantineSourcePipeline

	if tryIndexer {
		var it QuarantineTriageItem
		var rawPayload, rawPatched []byte
		err := tx.QueryRow(ctx, `
SELECT id, org_id, ontology, object_type, source_id, row_pk, from_state, to_state,
       row_payload, patched_payload, failure_reason, status, resolution_reason,
       resolved_by, resolved_at, replayed_version, created_at
FROM indexer.sync_quarantine
WHERE org_id = $1 AND ontology = $2 AND id = $3
FOR UPDATE`, orgID, ontology, id).Scan(
			&it.ID, &it.OrgID, &it.Ontology, &it.ObjectType, &it.SourceID,
			&it.RowPK, &it.FromState, &it.ToState, &rawPayload, &rawPatched,
			&it.FailureReason, &it.Status, &it.ResolutionReason,
			&it.ResolvedBy, &it.ResolvedAt, &it.ReplayedVersion, &it.CreatedAt,
		)
		if err == nil {
			it.Source = quarantineSourceIndexer
			_ = json.Unmarshal(rawPayload, &it.RowPayload)
			if len(rawPatched) > 0 {
				_ = json.Unmarshal(rawPatched, &it.PatchedPayload)
			}
			return it, quarantineSourceIndexer, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return QuarantineTriageItem{}, "", err
		}
	}

	if tryPipeline {
		var it QuarantineTriageItem
		var rawPayload, rawPatched []byte
		err := tx.QueryRow(ctx, `
SELECT id, org_id, ontology, target_object_type, pipeline_id, pipeline_name, run_id,
       node_id, rule_name, row_pk, row_payload, patched_payload, failure_reason, status,
       resolution_reason, COALESCE(NULLIF(resolved_by, ''), replayed_by),
       COALESCE(resolved_at, replayed_at), replayed_version, created_at
FROM pipeline.quarantine_row
WHERE org_id = $1 AND ontology = $2 AND id = $3
FOR UPDATE`, orgID, ontology, id).Scan(
			&it.ID, &it.OrgID, &it.Ontology, &it.ObjectType, &it.PipelineID, &it.PipelineName,
			&it.RunID, &it.NodeID, &it.RuleName, &it.RowPK, &rawPayload, &rawPatched,
			&it.FailureReason, &it.Status, &it.ResolutionReason,
			&it.ResolvedBy, &it.ResolvedAt, &it.ReplayedVersion, &it.CreatedAt,
		)
		if err == nil {
			it.Source = quarantineSourcePipeline
			_ = json.Unmarshal(rawPayload, &it.RowPayload)
			if len(rawPatched) > 0 {
				_ = json.Unmarshal(rawPatched, &it.PatchedPayload)
			}
			return it, quarantineSourcePipeline, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return QuarantineTriageItem{}, "", err
		}
	}

	return QuarantineTriageItem{}, "", apperr.NotFound("quarantine row %q not found", id)
}

func validateQuarantineRowSchema(ont *spec.CompiledOntology, ot *spec.ObjectType, payload map[string]any) []string {
	var errs []string
	for _, pn := range ot.PropertyOrder {
		p := ot.Properties[pn]
		if p == nil || p.IsDerived() || p.Type.Base == spec.TVector {
			continue
		}
		val, exists := payload[pn]
		isEmpty := !exists || val == nil
		if !isEmpty {
			if s, ok := val.(string); ok && strings.TrimSpace(s) == "" && p.Type.Base == spec.TString {
				isEmpty = true
			}
		}
		if p.Required && isEmpty {
			errs = append(errs, fmt.Sprintf("required property %s.%s is missing or empty", ot.APIName, pn))
			continue
		}
		if val == nil {
			continue
		}
		if err := validateQuarantinePropertyTypeAndConstraints(ont, ot.APIName, p, val); err != nil {
			errs = append(errs, err.Error())
		}
	}
	return errs
}

func validateQuarantinePropertyTypeAndConstraints(ont *spec.CompiledOntology, otName string, p *spec.Property, val any) error {
	switch p.Type.Base {
	case spec.TInteger, spec.TLong:
		n, ok := toNumericFloat64(val)
		if !ok || math.Trunc(n) != n {
			return fmt.Errorf("property %s.%s expects integer, got %v", otName, p.APIName, val)
		}
		if err := checkNumericConstraints(otName, p, n); err != nil {
			return err
		}
	case spec.TDouble, spec.TDecimal:
		n, ok := toNumericFloat64(val)
		if !ok {
			return fmt.Errorf("property %s.%s expects number, got %v", otName, p.APIName, val)
		}
		if err := checkNumericConstraints(otName, p, n); err != nil {
			return err
		}
	case spec.TBoolean:
		switch v := val.(type) {
		case bool:
		case string:
			if _, err := strconv.ParseBool(strings.TrimSpace(v)); err != nil {
				return fmt.Errorf("property %s.%s expects boolean, got %q", otName, p.APIName, v)
			}
		default:
			return fmt.Errorf("property %s.%s expects boolean, got %T", otName, p.APIName, val)
		}
	case spec.TString, spec.TUUID:
		s, ok := val.(string)
		if !ok {
			s = fmt.Sprint(val)
		}
		if len(p.Constraints.Enum) > 0 && !slices.Contains(p.Constraints.Enum, s) {
			return fmt.Errorf("property %s.%s value %q not in enum %v", otName, p.APIName, s, p.Constraints.Enum)
		}
		if p.Constraints.MinLen != nil && utf8.RuneCountInString(s) < *p.Constraints.MinLen {
			return fmt.Errorf("property %s.%s length < minLength %d", otName, p.APIName, *p.Constraints.MinLen)
		}
		if p.Constraints.MaxLen != nil && utf8.RuneCountInString(s) > *p.Constraints.MaxLen {
			return fmt.Errorf("property %s.%s length > maxLength %d", otName, p.APIName, *p.Constraints.MaxLen)
		}
		if p.Constraints.Regex != nil && *p.Constraints.Regex != "" {
			if re, err := regexp.Compile(*p.Constraints.Regex); err == nil && !re.MatchString(s) {
				return fmt.Errorf("property %s.%s value %q does not match regex %q", otName, p.APIName, s, *p.Constraints.Regex)
			}
		}
	case spec.TDate:
		if s, ok := val.(string); ok {
			if _, err := time.Parse("2006-01-02", strings.TrimSpace(s)); err != nil {
				return fmt.Errorf("property %s.%s expects YYYY-MM-DD date, got %q", otName, p.APIName, s)
			}
		}
	case spec.TTimestamp:
		if s, ok := val.(string); ok {
			if _, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s)); err != nil {
				if _, err2 := time.Parse(time.RFC3339, strings.TrimSpace(s)); err2 != nil {
					return fmt.Errorf("property %s.%s expects RFC3339 timestamp, got %q", otName, p.APIName, s)
				}
			}
		}
	case spec.TStruct:
		if _, err := objstore.ValidateStructValue(ont, p.Fields, val); err != nil {
			return fmt.Errorf("property %s.%s struct invalid: %w", otName, p.APIName, err)
		}
	case spec.TMediaReference:
		if _, err := objstore.ValidateMediaReferenceValue(val, p.MediaConstraint); err != nil {
			return fmt.Errorf("property %s.%s mediaReference invalid: %w", otName, p.APIName, err)
		}
	}
	return nil
}

func checkNumericConstraints(otName string, p *spec.Property, n float64) error {
	if p.Constraints.Min != nil && n < *p.Constraints.Min {
		return fmt.Errorf("property %s.%s value %v < min %v", otName, p.APIName, n, *p.Constraints.Min)
	}
	if p.Constraints.Max != nil && n > *p.Constraints.Max {
		return fmt.Errorf("property %s.%s value %v > max %v", otName, p.APIName, n, *p.Constraints.Max)
	}
	return nil
}

func validateQuarantineRowHealthChecks(ot *spec.ObjectType, payload map[string]any) []string {
	if ot == nil || ot.HealthChecks == nil {
		return nil
	}
	var errs []string
	for _, c := range ot.HealthChecks.Completeness {
		if c.MaxNullRatio <= 0 {
			v, ok := payload[c.Property]
			if !ok || v == nil || strings.TrimSpace(fmt.Sprint(v)) == "" {
				errs = append(errs, fmt.Sprintf("healthCheck completeness:%s requires non-null value", c.Property))
			}
		}
	}
	checkBounds := func(kind string, checks []spec.NumericBoundsCheck) {
		for _, nb := range checks {
			v, ok := payload[nb.Property]
			if !ok || v == nil {
				continue
			}
			n, nok := toNumericFloat64(v)
			if !nok {
				errs = append(errs, fmt.Sprintf("healthCheck %s:%s expects numeric value, got %v", kind, nb.Property, v))
				continue
			}
			if nb.Min != nil && n < *nb.Min {
				errs = append(errs, fmt.Sprintf("healthCheck %s:%s value %v < min %v", kind, nb.Property, n, *nb.Min))
			}
			if nb.Max != nil && n > *nb.Max {
				errs = append(errs, fmt.Sprintf("healthCheck %s:%s value %v > max %v", kind, nb.Property, n, *nb.Max))
			}
		}
	}
	checkBounds("numericBounds", ot.HealthChecks.NumericBounds)
	checkBounds("distribution", ot.HealthChecks.Distribution)

	for _, cp := range ot.HealthChecks.CustomPredicate {
		if len(cp.Where) == 0 {
			continue
		}
		raw, err := json.Marshal(cp.Where)
		if err != nil {
			continue
		}
		var w objstore.Where
		if err := json.Unmarshal(raw, &w); err != nil {
			continue
		}
		if ok, _ := objstore.EvalWhere(ot, payload, &w); !ok {
			errs = append(errs, fmt.Sprintf("healthCheck customPredicate:%s failed", cp.Name))
		}
	}
	return errs
}

func toNumericFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case float32:
		return float64(x), !math.IsNaN(float64(x)) && !math.IsInf(float64(x), 0)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func refreshQuarantineBacklogMetric(ctx context.Context, pool *pgxpool.Pool, orgID, ontology, source string) {
	if pool == nil || ontology == "" || source == "" {
		return
	}
	orgCtx := tenant.WithOrg(ctx, orgID)
	var cnt int64
	err := tenant.WithReadTx(orgCtx, pool, func(tx pgx.Tx) error {
		if source == quarantineSourceIndexer {
			return tx.QueryRow(orgCtx, `SELECT COUNT(*) FROM indexer.sync_quarantine WHERE org_id = $1 AND ontology = $2 AND status = 'QUARANTINED'`, orgID, ontology).Scan(&cnt)
		}
		return tx.QueryRow(orgCtx, `SELECT COUNT(*) FROM pipeline.quarantine_row WHERE org_id = $1 AND ontology = $2 AND status = 'QUARANTINED'`, orgID, ontology).Scan(&cnt)
	})
	if err == nil {
		metrics.SetQuarantineBacklogRows(orgID, ontology, source, cnt)
	}
}
