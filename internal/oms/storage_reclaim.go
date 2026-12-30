package oms

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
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

	var candidates []ReclaimColumnCandidate
	err = tenant.WithReadTx(r.Context(), pool, func(tx pgx.Tx) error {
		orgs, err := organizationsWithOntology(r.Context(), tx, ontName, false)
		if err != nil {
			return err
		}
		candidates, err = scanReclaimableColumns(r.Context(), tx, orgs, ontName, filterOT, retainVersions)
		return err
	})
	if err != nil {
		httpx.WriteError(w, r, columnUseUnknown(err))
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

	// Drop the eligible columns table by table under a strict short lock_timeout guard.
	var tables []string
	eligible := map[string][]*ReclaimColumnCandidate{}
	for i := range resp.Candidates {
		cand := &resp.Candidates[i]
		if cand.Status != "ELIGIBLE" {
			continue
		}
		if eligible[cand.TableName] == nil {
			tables = append(tables, cand.TableName)
		}
		eligible[cand.TableName] = append(eligible[cand.TableName], cand)
	}
	for _, table := range tables {
		reclaimTableColumns(r.Context(), pool, ontName, retainVersions, lockTimeoutMs, eligible[table])
		for _, cand := range eligible[table] {
			if cand.Status == "RECLAIMED" {
				resp.ReclaimedCount++
			} else {
				resp.BlockedCount++
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

const columnUseUnknownCode = "COLUMN_USE_UNKNOWN"

// columnUseUnknown is the answer when a check of who uses the columns failed. The cause may name another organization,
// so it goes to the log only.
func columnUseUnknown(err error) error {
	return apperr.New(http.StatusServiceUnavailable, columnUseUnknownCode,
		"cannot check whether the columns are still in use, so none was dropped").Wrap(err)
}

// reclaimTableColumns drops columns, which are eligible and belong to one table, and sets their status. Since they were
// scanned, any organization may have published, so it checks them again while nobody can publish or activate a version.
func reclaimTableColumns(ctx context.Context, pool *pgxpool.Pool, ontName string, retainVersions, lockTimeoutMs int, columns []*ReclaimColumnCandidate) {
	ctx = tenant.WithStrictRLS(ctx, false) // only the owner of a table may change it
	type outcome struct{ status, reason string }
	outcomes := make([]outcome, len(columns))
	err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", lockTimeoutMs)); err != nil {
			return err
		}
		orgs, err := organizationsWithOntology(ctx, tx, ontName, true)
		if err != nil {
			return columnUseUnknown(err)
		}
		scanned, err := scanReclaimableColumns(ctx, tx, orgs, ontName, columns[0].ObjectType, retainVersions)
		if err != nil {
			return columnUseUnknown(err)
		}
		now := map[string]ReclaimColumnCandidate{}
		for _, c := range scanned {
			now[c.ColumnName] = c
		}
		schemaName, bareTable := splitObjTableName(columns[0].TableName)
		table := pgx.Identifier{schemaName, bareTable}.Sanitize()
		if _, err := tx.Exec(ctx, "LOCK TABLE "+table+" IN ACCESS EXCLUSIVE MODE"); err != nil {
			return err
		}
		// An ontology that is new since then was not locked. One that comes later finds the table without the columns.
		switch again, err := organizationsWithOntology(ctx, tx, ontName, false); {
		case err != nil:
			return columnUseUnknown(err)
		case !slices.Equal(orgs, again):
			return columnUseUnknown(errors.New("another organization has just published the ontology for the first time"))
		}
		for i, cand := range columns {
			c, found := now[cand.ColumnName]
			if !found || c.TableName != cand.TableName {
				outcomes[i] = outcome{"BLOCKED", "changed_since_scan"}
				continue
			}
			if c.Status != "ELIGIBLE" {
				outcomes[i] = outcome{c.Status, c.Reason}
				continue
			}
			err := pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "ALTER TABLE "+table+" DROP COLUMN IF EXISTS "+pgx.Identifier{cand.ColumnName}.Sanitize())
				return err
			})
			if err != nil {
				outcomes[i] = outcome{"BLOCKED", "ddl_lock_or_exec_error: " + err.Error()}
				continue
			}
			outcomes[i] = outcome{"RECLAIMED", "dropped_under_lock_timeout"}
		}
		return nil
	})
	for i, cand := range columns {
		switch {
		case err == nil:
			cand.Status, cand.Reason = outcomes[i].status, outcomes[i].reason
		case apperr.As(err).Code == columnUseUnknownCode:
			cand.Status, cand.Reason = "BLOCKED", "column_use_check_failed"
		default:
			cand.Status, cand.Reason = "BLOCKED", "ddl_lock_or_exec_error: "+err.Error()
		}
	}
	if err != nil {
		slog.WarnContext(ctx, "storage reclaim: columns kept", "ontology", ontName, "table", columns[0].TableName, "err", err)
	}
}

// inOrganization runs fn with tx scoped to org, and scopes tx to the organization of ctx again.
func inOrganization(ctx context.Context, tx pgx.Tx, org string, fn func(context.Context) error) error {
	octx := tenant.WithOrg(ctx, org)
	if err := tenant.ApplyTx(octx, tx); err != nil {
		return err
	}
	if err := fn(octx); err != nil {
		return fmt.Errorf("organization %s: %w", org, err)
	}
	return tenant.ApplyTx(ctx, tx)
}

// organizationsWithOntology returns the organizations that have an ontology of that name, sorted. They share its object
// tables, whose names do not contain the organization. Suspended ones count: they keep their data. With lock, none of
// them can publish or activate a version of it before tx ends.
func organizationsWithOntology(ctx context.Context, tx pgx.Tx, ontName string, lock bool) ([]string, error) {
	// Row-level security shows the ontologies of one organization at a time, unless the login is exempt from it.
	rows, err := tx.Query(ctx, `
SELECT id FROM iam.organization UNION SELECT $1 UNION SELECT org_id FROM oms.ontology WHERE api_name = $2`, tenant.DefaultOrgID, ontName)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var candidates []string
	for _, id := range ids {
		if org, err := tenant.NormalizeOrgID(id); err == nil { // nobody can work in an organization with an invalid ID
			candidates = append(candidates, org)
		}
	}
	slices.Sort(candidates)
	query := `SELECT org_id FROM oms.ontology WHERE org_id = $1 AND api_name = $2`
	if lock {
		// Publish and Activate need the row for themselves. FOR UPDATE would also hold off the foreign key checks of a
		// publish that is changing the table, which is a deadlock.
		query += ` FOR SHARE`
	}
	var orgs []string
	for _, org := range slices.Compact(candidates) {
		if err := inOrganization(ctx, tx, org, func(ctx context.Context) error {
			rows, err := tx.Query(ctx, query, org, ontName)
			if err != nil {
				return err
			}
			orgs, err = pgx.AppendRows(orgs, rows, pgx.RowTo[string])
			return err
		}); err != nil {
			return nil, err
		}
	}
	return orgs, nil
}

// columnsInUse are the columns that one organization needs, by what needs them.
type columnsInUse struct {
	active, publishing, proposals, branches, retained map[string]bool // "table|column", in lower case
	backfilling                                       map[string]bool // tables
}

// named tells whether a definition of the organization has the column.
func (u *columnsInUse) named(table, column string) bool {
	key := table + "|" + column
	return u.active[key] || u.publishing[key] || u.proposals[key] || u.branches[key] || u.retained[key]
}

// blockedBy returns why the column must stay, or "".
func (u *columnsInUse) blockedBy(table, column string) string {
	key := table + "|" + column
	switch {
	case u.active[key]:
		return "used_by_active_version"
	case u.backfilling[table]:
		return "active_migration_backfill"
	case u.publishing[key]:
		return "publish_in_progress"
	case u.proposals[key]:
		return "referenced_by_active_proposal"
	case u.branches[key]:
		return "referenced_by_open_branch"
	case u.retained[key]:
		return "within_retention_window"
	}
	return ""
}

// columnsInUse collects the columns that the organization of ctx needs. A definition that cannot be read is an error:
// its columns must not pass for unused.
func (s *Service) columnsInUse(ctx context.Context, ontName string, retainVersions int) (*columnsInUse, error) {
	orgID, db := tenant.OrgFrom(ctx), s.store.db
	use := &columnsInUse{active: map[string]bool{}, publishing: map[string]bool{}, proposals: map[string]bool{},
		branches: map[string]bool{}, retained: map[string]bool{}, backfilling: map[string]bool{}}
	compiled := func(version int64) (*spec.CompiledOntology, error) {
		comp, err := s.store.GetCompiled(ctx, ontName, version)
		if err == nil && comp == nil {
			err = errors.New("not found")
		}
		if err != nil {
			return nil, fmt.Errorf("version %d: %w", version, err)
		}
		return comp, nil
	}

	var activeVersion int64
	err := db.QueryRow(ctx, `SELECT COALESCE(active_version, 0) FROM oms.ontology WHERE org_id = $1 AND api_name = $2`, orgID, ontName).Scan(&activeVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return use, nil // it works with an ontology that another organization shares
	}
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, `SELECT version, status FROM oms.ontology_version
WHERE org_id = $1 AND ontology = $2 AND branch = $3 AND status <> $4 ORDER BY version DESC`, orgID, ontName, MainBranch, StatusFailed)
	if err != nil {
		return nil, err
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (v Version, err error) {
		return v, row.Scan(&v.Version, &v.Status)
	})
	if err != nil {
		return nil, err
	}
	retained := 0
	for _, v := range versions {
		var columns map[string]bool
		switch {
		case v.Version == activeVersion:
			columns = use.active
		case v.Status == StatusPending && v.Version > activeVersion:
			columns = use.publishing
		case v.Status != StatusPending && retained < retainVersions:
			columns = use.retained
			retained++
		default:
			continue
		}
		comp, err := compiled(v.Version)
		if err != nil {
			return nil, err
		}
		markReferencedColumns(columns, comp)
	}

	rows, err = db.Query(ctx, `SELECT source_branch FROM oms.change_proposal WHERE org_id = $1 AND ontology = $2 AND status = ANY($3)`,
		orgID, ontName, []string{ProposalDraft, ProposalInReview, ProposalChangesRequested, ProposalApproved})
	if err != nil {
		return nil, err
	}
	proposed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	branches, err := s.store.ListBranches(ctx, ontName)
	if err != nil {
		return nil, err
	}
	for _, br := range branches {
		if br.Status != "OPEN" {
			continue
		}
		comp, err := s.branchCompiled(ctx, ontName, br.Name, br.HeadVersion)
		if err != nil {
			return nil, fmt.Errorf("branch %s: %w", br.Name, err)
		}
		markReferencedColumns(use.branches, comp)
		if slices.Contains(proposed, br.Name) {
			markReferencedColumns(use.proposals, comp)
		}
	}

	rows, err = db.Query(ctx, `SELECT DISTINCT ontology_version, object_type FROM oms.migration_backfill_job
WHERE org_id = $1 AND ontology = $2 AND status IN ('PENDING', 'RUNNING')`, orgID, ontName)
	if err != nil {
		return nil, err
	}
	type backfill struct {
		version    int64
		objectType string
	}
	backfills, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (b backfill, err error) {
		return b, row.Scan(&b.version, &b.objectType)
	})
	if err != nil {
		return nil, err
	}
	for _, b := range backfills {
		comp, err := compiled(b.version)
		if err != nil {
			return nil, err
		}
		ot := comp.ObjectTypes[b.objectType]
		if ot == nil {
			return nil, fmt.Errorf("backfill of version %d: object type %s not found", b.version, b.objectType)
		}
		_, table := splitObjTableName(ot.TableName)
		use.backfilling[table] = true
	}
	return use, nil
}

// scanReclaimableColumns evaluates the columns of the caller's object tables that its active version does not have.
// orgs are the organizations that share these tables.
func scanReclaimableColumns(ctx context.Context, tx pgx.Tx, orgs []string, ontName, filterOT string, retainVersions int) ([]ReclaimColumnCandidate, error) {
	svc := NewService(NewStore(tx))
	active, err := svc.store.GetActiveCompiled(ctx, ontName)
	if err != nil {
		return nil, err
	}

	// 1. Collect soft-deleted columns from oms.applied_migration (kind = dropProperty).
	migs, err := svc.store.ListMigrations(ctx, ontName, 0)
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

	// 2. Collect the columns that the caller's organization and the others still need. The caller decides how many
	// versions its own organization can go back to, but not to leave the others with fewer than the default.
	own, err := svc.columnsInUse(ctx, ontName, retainVersions)
	if err != nil {
		return nil, err
	}
	var others []*columnsInUse
	for _, org := range orgs {
		if org == tenant.OrgFrom(ctx) {
			continue
		}
		if err := inOrganization(ctx, tx, org, func(ctx context.Context) error {
			use, err := svc.columnsInUse(ctx, ontName, max(retainVersions, defaultReclaimRetainVersions))
			others = append(others, use)
			return err
		}); err != nil {
			return nil, err
		}
	}

	// 3. Inspect physical columns in obj.* tables for every materialized ObjectType.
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
		rows, err := tx.Query(ctx, `
SELECT column_name, data_type
FROM information_schema.columns
WHERE table_schema = $1 AND table_name = $2
ORDER BY ordinal_position`, schemaName, bareTable)
		if err != nil {
			return nil, fmt.Errorf("inspect physical columns of %s.%s: %w", schemaName, bareTable, err)
		}
		type physCol struct{ name, dtype string }
		phys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pc physCol, err error) {
			return pc, row.Scan(&pc.name, &pc.dtype)
		})
		if err != nil {
			return nil, fmt.Errorf("inspect physical columns of %s.%s: %w", schemaName, bareTable, err)
		}

		for _, pc := range phys {
			lc := strings.ToLower(pc.name)
			if isSystemObjectColumn(lc) || activeCols[lc] {
				continue
			}
			dropVer := droppedAtVersion[otName+"|"+lc]
			if dropVer == 0 && len(others) > 0 && !own.named(bareTable, lc) {
				continue // it may be a column of another organization, which the caller must not learn about
			}
			cand := ReclaimColumnCandidate{
				ObjectType:       otName,
				TableName:        schemaName + "." + bareTable,
				ColumnName:       pc.name,
				DataType:         pc.dtype,
				DroppedAtVersion: dropVer,
				Status:           "ELIGIBLE",
				Reason:           own.blockedBy(bareTable, lc),
			}
			if cand.Reason == "" && dropVer == 0 {
				cand.Reason = "not_soft_deleted_via_drop_property"
			}
			if cand.Reason == "" && slices.ContainsFunc(others, func(use *columnsInUse) bool { return use.blockedBy(bareTable, lc) != "" }) {
				cand.Reason = "used_by_another_organization"
			}
			if cand.Reason != "" {
				cand.Status = "BLOCKED"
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
