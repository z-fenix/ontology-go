package oms

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	defaultReclaimRetainVersions = 5
	defaultReclaimLockTimeoutMs  = 2000
	minReclaimJustificationLen   = 10
)

// StorageReclaimRequest controls previewing or physically dropping soft-deleted columns in obj.* tables.
type StorageReclaimRequest struct {
	ObjectType     string `json:"objectType,omitempty"`
	RetainVersions *int   `json:"retainVersions,omitempty"`
	DryRun         *bool  `json:"dryRun,omitempty"`
	LockTimeoutMs  int    `json:"lockTimeoutMs,omitempty"`
	Justification  string `json:"justification,omitempty"`
}

// ReclaimColumnCandidate describes one physical column evaluated for space reclamation.
type ReclaimColumnCandidate struct {
	ObjectType       string `json:"objectType"`
	TableName        string `json:"tableName"`
	ColumnName       string `json:"columnName"`
	DataType         string `json:"dataType"`
	DroppedAtVersion int64  `json:"droppedAtVersion,omitempty"`
	Status           string `json:"status"` // ELIGIBLE | BLOCKED | RECLAIMED
	Reason           string `json:"reason,omitempty"`
}

// StorageReclaimResponse reports candidates scanned, blocked, and (when dryRun=false) reclaimed.
type StorageReclaimResponse struct {
	Ontology       string                   `json:"ontology"`
	ActiveVersion  int64                    `json:"activeVersion"`
	DryRun         bool                     `json:"dryRun"`
	RetainVersions int                      `json:"retainVersions"`
	LockTimeoutMs  int                      `json:"lockTimeoutMs"`
	CheckpointID   string                   `json:"checkpointId,omitempty"`
	Candidates     []ReclaimColumnCandidate `json:"candidates"`
	ReclaimedCount int                      `json:"reclaimedCount"`
	BlockedCount   int                      `json:"blockedCount"`
}

func isSystemObjectColumn(col string) bool {
	return strings.HasPrefix(col, "_") || col == "org_id" || col == "pk"
}

func splitObjTableName(raw string) (schema, bare string) {
	trimmed := strings.TrimSpace(raw)
	if dot := strings.IndexByte(trimmed, '.'); dot > 0 && dot < len(trimmed)-1 {
		return trimmed[:dot], trimmed[dot+1:]
	}
	return "obj", trimmed
}

func parseDroppedPropertyFromMigration(m AppliedMigration) (objectType, property string) {
	if m.Type != string(spec.MigDropProperty) {
		return "", ""
	}
	if m.Details != nil {
		if p, ok := m.Details["property"].(string); ok && strings.TrimSpace(p) != "" {
			return m.ObjectType, strings.TrimSpace(p)
		}
	}
	// Default key format from spec.Migration.Key() + recordKey(): dropProperty:<ObjectType>:<Property>::@<ver>
	key := m.Key
	if at := strings.LastIndex(key, "@"); at > 0 {
		key = key[:at]
	}
	parts := strings.Split(key, ":")
	if len(parts) >= 3 && parts[0] == string(spec.MigDropProperty) {
		return parts[1], parts[2]
	}
	return m.ObjectType, ""
}

func (h *Handler) reclaimStorageColumns(w http.ResponseWriter, r *http.Request) {
	ontName := chi.URLParam(r, "ont")
	active, err := h.svc.store.GetActiveCompiled(r.Context(), ontName)
	if err != nil || active == nil {
		httpx.WriteError(w, r, errOrNotFound(err, ontName))
		return
	}
	var req StorageReclaimRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	dryRun := true
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	retainVersions := defaultReclaimRetainVersions
	if req.RetainVersions != nil {
		if *req.RetainVersions < 0 || *req.RetainVersions > 100 {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_RETAIN_VERSIONS", "retainVersions must be between 0 and 100"))
			return
		}
		retainVersions = *req.RetainVersions
	}
	lockTimeoutMs := req.LockTimeoutMs
	if lockTimeoutMs <= 0 {
		lockTimeoutMs = defaultReclaimLockTimeoutMs
	}
	if lockTimeoutMs < 100 || lockTimeoutMs > 10000 {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_LOCK_TIMEOUT", "lockTimeoutMs must be between 100 and 10000"))
		return
	}
	filterOT := strings.TrimSpace(req.ObjectType)
	if filterOT != "" && active.ObjectTypes[filterOT] == nil {
		httpx.WriteError(w, r, apperr.NotFound("object type %q not found in ontology %q", filterOT, ontName))
		return
	}

	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	// Non-dry-run execution requires mandatory compliance justification (HTTP 428) BEFORE mutating any schema.
	justification := strings.TrimSpace(req.Justification)
	if justification == "" {
		justification = audit.JustificationFromHeaders(r.Header)
	}
	if !dryRun && len([]rune(justification)) < minReclaimJustificationLen {
		httpx.WriteError(w, r, apperr.New(http.StatusPreconditionRequired, "JUSTIFICATION_REQUIRED",
			"mandatory compliance justification (justification or X-Justification, >= %d characters) is required to physically drop soft-deleted columns",
			minReclaimJustificationLen))
		return
	}

	candidates, err := h.svc.scanReclaimableColumns(r.Context(), pool, active, filterOT, retainVersions)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	resp := StorageReclaimResponse{
		Ontology:       ontName,
		ActiveVersion:  active.Version,
		DryRun:         dryRun,
		RetainVersions: retainVersions,
		LockTimeoutMs:  lockTimeoutMs,
		Candidates:     candidates,
	}
	for _, c := range candidates {
		if c.Status == "BLOCKED" {
			resp.BlockedCount++
		}
	}
	if dryRun {
		httpx.WriteJSON(w, http.StatusOK, resp)
		return
	}

	// Record hash-chained checkpoint event in iam.checkpoint_event before executing DDL.
	p := principalFrom(r)
	orgID := tenant.OrgFrom(r.Context())
	eligibleCols := []string{}
	for _, c := range candidates {
		if c.Status == "ELIGIBLE" {
			eligibleCols = append(eligibleCols, c.TableName+"."+c.ColumnName)
		}
	}
	checkpointID, err := audit.AppendCheckpointEvent(r.Context(), pool, audit.CheckpointEventInput{
		OrgID:         orgID,
		ScopeKind:     "STORAGE_RECLAIM_COLUMNS",
		Actor:         p.ID,
		ActorRoles:    p.Roles,
		ResourceType:  "Ontology",
		ResourceID:    ontName,
		ActionName:    "reclaim_soft_deleted_columns",
		Justification: justification,
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"ontology":       ontName,
			"objectType":     filterOT,
			"retainVersions": retainVersions,
			"lockTimeoutMs":  lockTimeoutMs,
			"columns":        eligibleCols,
		},
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	resp.CheckpointID = checkpointID

	// Execute DROP COLUMN IF EXISTS under a strict short lock_timeout guard.
	for i := range resp.Candidates {
		cand := &resp.Candidates[i]
		if cand.Status != "ELIGIBLE" {
			continue
		}
		derr := pgx.BeginFunc(r.Context(), pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(r.Context(), fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", lockTimeoutMs)); err != nil {
				return err
			}
			schemaName, bareTable := splitObjTableName(cand.TableName)
			stmt := fmt.Sprintf("ALTER TABLE %s DROP COLUMN IF EXISTS %s",
				pgx.Identifier{schemaName, bareTable}.Sanitize(),
				pgx.Identifier{cand.ColumnName}.Sanitize())
			_, err := tx.Exec(r.Context(), stmt)
			return err
		})
		if derr != nil {
			cand.Status = "BLOCKED"
			cand.Reason = "ddl_lock_or_exec_error: " + derr.Error()
			resp.BlockedCount++
			continue
		}
		cand.Status = "RECLAIMED"
		cand.Reason = "dropped_under_lock_timeout"
		resp.ReclaimedCount++
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func (s *Service) scanReclaimableColumns(
	ctx context.Context,
	pool *pgxpool.Pool,
	active *spec.CompiledOntology,
	filterOT string,
	retainVersions int,
) ([]ReclaimColumnCandidate, error) {
	ontName := active.APIName
	orgID := tenant.OrgFrom(ctx)

	// 1. Collect soft-deleted columns from oms.applied_migration (kind = dropProperty).
	migs, err := s.store.ListMigrations(ctx, ontName, 0)
	if err != nil {
		return nil, err
	}
	droppedAtVersion := map[string]int64{} // "ObjectType|colLower" -> highest version where dropProperty applied
	for _, m := range migs {
		otName, prop := parseDroppedPropertyFromMigration(m)
		if otName == "" || prop == "" {
			continue
		}
		for _, colCand := range []string{strings.ToLower(prop), strings.ToLower(spec.ToSnake(prop))} {
			k := otName + "|" + colCand
			if m.Version > droppedAtVersion[k] {
				droppedAtVersion[k] = m.Version
			}
		}
	}

	// 2. Collect columns referenced by the retention buffer of recent published versions.
	versions, err := s.store.ListVersions(ctx, ontName, retainVersions+2)
	if err != nil {
		return nil, err
	}
	retainedCols := map[string]bool{} // "table|colLower"
	var retainedVersions []int64
	if retainVersions > 0 {
		for _, v := range versions {
			if v.Version == active.Version {
				continue
			}
			retainedVersions = append(retainedVersions, v.Version)
			if len(retainedVersions) >= retainVersions {
				break
			}
		}
	}
	for _, vNum := range retainedVersions {
		comp, cerr := s.store.GetCompiled(ctx, ontName, vNum)
		if cerr != nil || comp == nil {
			continue
		}
		markReferencedColumns(retainedCols, comp)
	}

	// 3. Collect columns referenced by OPEN draft branches & active Change Proposals.
	openBranchCols := map[string]bool{}
	openProposalCols := map[string]bool{}
	branches, _ := s.store.ListBranches(ctx, ontName)
	proposalBranches := map[string]bool{}
	if props, perr := s.store.ListProposals(ctx, ontName, ProposalFilter{Limit: 200}); perr == nil {
		for _, pr := range props {
			if isProposalActive(pr.Status) {
				proposalBranches[pr.SourceBranch] = true
			}
		}
	}
	for _, br := range branches {
		if br.Status != "OPEN" {
			continue
		}
		comp, berr := s.branchCompiled(ctx, ontName, br.Name, br.HeadVersion)
		if berr != nil || comp == nil {
			continue
		}
		markReferencedColumns(openBranchCols, comp)
		if proposalBranches[br.Name] {
			markReferencedColumns(openProposalCols, comp)
		}
	}

	// 4. Check running/pending migration backfill jobs on any ObjectType in this ontology.
	busyBackfillOTs := map[string]bool{}
	_ = tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		rows, qerr := tx.Query(ctx, `
SELECT DISTINCT object_type FROM oms.migration_backfill_job
WHERE org_id = $1 AND ontology = $2 AND status IN ('PENDING', 'RUNNING')`, orgID, ontName)
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var ot string
			if rows.Scan(&ot) == nil && ot != "" {
				busyBackfillOTs[ot] = true
			}
		}
		return rows.Err()
	})

	// 5. Inspect physical columns in obj.* tables for every materialized ObjectType.
	otNames := make([]string, 0, len(active.ObjectTypes))
	for name := range active.ObjectTypes {
		if filterOT != "" && name != filterOT {
			continue
		}
		otNames = append(otNames, name)
	}
	sort.Strings(otNames)

	candidates := []ReclaimColumnCandidate{}
	for _, otName := range otNames {
		ot := active.ObjectTypes[otName]
		if ot == nil || ot.IsVirtual() || strings.TrimSpace(ot.TableName) == "" {
			continue
		}
		activeCols := map[string]bool{}
		for _, propName := range ot.PropertyOrder {
			if prop := ot.Properties[propName]; prop != nil && objstore.Stored(prop) {
				activeCols[strings.ToLower(objstore.ColumnName(prop))] = true
			}
		}

		schemaName, bareTable := splitObjTableName(ot.TableName)
		rows, qerr := pool.Query(ctx, `
SELECT column_name, data_type
FROM information_schema.columns
WHERE table_schema = $1 AND table_name = $2
ORDER BY ordinal_position`, schemaName, bareTable)
		if qerr != nil {
			return nil, fmt.Errorf("inspect physical columns of %s.%s: %w", schemaName, bareTable, qerr)
		}
		type physCol struct{ name, dtype string }
		var phys []physCol
		for rows.Next() {
			var pc physCol
			if rows.Scan(&pc.name, &pc.dtype) == nil {
				phys = append(phys, pc)
			}
		}
		rows.Close()

		for _, pc := range phys {
			lc := strings.ToLower(pc.name)
			if isSystemObjectColumn(lc) || activeCols[lc] {
				continue
			}
			tableColKey := bareTable + "|" + lc
			dropVer := droppedAtVersion[otName+"|"+lc]
			cand := ReclaimColumnCandidate{
				ObjectType:       otName,
				TableName:        schemaName + "." + bareTable,
				ColumnName:       pc.name,
				DataType:         pc.dtype,
				DroppedAtVersion: dropVer,
				Status:           "ELIGIBLE",
			}
			switch {
			case busyBackfillOTs[otName]:
				cand.Status = "BLOCKED"
				cand.Reason = "active_migration_backfill"
			case openProposalCols[tableColKey]:
				cand.Status = "BLOCKED"
				cand.Reason = "referenced_by_active_proposal"
			case openBranchCols[tableColKey]:
				cand.Status = "BLOCKED"
				cand.Reason = "referenced_by_open_branch"
			case retainedCols[tableColKey]:
				cand.Status = "BLOCKED"
				cand.Reason = "within_retention_window"
			case dropVer == 0:
				cand.Status = "BLOCKED"
				cand.Reason = "not_soft_deleted_via_drop_property"
			}
			candidates = append(candidates, cand)
		}
	}
	return candidates, nil
}

func markReferencedColumns(dst map[string]bool, comp *spec.CompiledOntology) {
	if comp == nil {
		return
	}
	for _, ot := range comp.ObjectTypes {
		if ot == nil || ot.IsVirtual() || ot.TableName == "" {
			continue
		}
		_, bareTable := splitObjTableName(ot.TableName)
		for _, propName := range ot.PropertyOrder {
			if prop := ot.Properties[propName]; prop != nil && objstore.Stored(prop) {
				dst[bareTable+"|"+strings.ToLower(objstore.ColumnName(prop))] = true
			}
		}
	}
}
