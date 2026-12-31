package oms

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// StorageReconcileRequest controls previewing or applying idempotent additive storage schema reconciliation.
type StorageReconcileRequest struct {
	ObjectType string `json:"objectType,omitempty"`
	DryRun     bool   `json:"dryRun,omitempty"`
}

// ReconcileAction describes one additive table, column, index, or RLS grant planned or applied during reconciliation.
type ReconcileAction struct {
	Kind         string `json:"kind"` // CREATE_TABLE | ADD_COLUMN | CREATE_INDEX | GRANT_RLS
	ObjectType   string `json:"objectType,omitempty"`
	LinkType     string `json:"linkType,omitempty"`
	TableName    string `json:"tableName"`
	ColumnName   string `json:"columnName,omitempty"`
	IndexName    string `json:"indexName,omitempty"`
	ExpectedType string `json:"expectedType,omitempty"`
	Statement    string `json:"statement,omitempty"`
	Status       string `json:"status"` // PLANNED | APPLIED
}

// ReconcileTypeConflict records a physical column whose PostgreSQL type conflicts with the active compiled ontology.
type ReconcileTypeConflict struct {
	ObjectType   string `json:"objectType,omitempty"`
	LinkType     string `json:"linkType,omitempty"`
	TableName    string `json:"tableName"`
	ColumnName   string `json:"columnName"`
	ExpectedType string `json:"expectedType"`
	ActualType   string `json:"actualType"`
}

// StorageReconcileResponse summarizes physical schema inspection and reconciliation results.
type StorageReconcileResponse struct {
	Ontology              string                  `json:"ontology"`
	ActiveVersion         int64                   `json:"activeVersion"`
	DryRun                bool                    `json:"dryRun"`
	CheckedTables         int                     `json:"checkedTables"`
	MissingTables         int                     `json:"missingTables"`
	MissingColumns        int                     `json:"missingColumns"`
	MissingIndexes        int                     `json:"missingIndexes"`
	AppliedCount          int                     `json:"appliedCount"`
	Conflicts             []ReconcileTypeConflict `json:"conflicts"`
	Actions               []ReconcileAction       `json:"actions"`
	IndexBuilderTriggered bool                    `json:"indexBuilderTriggered"`
}

type expectedSysCol struct {
	name string
	def  string
}

var reconcileObjectSystemCols = []expectedSysCol{
	{"_org_id", `"_org_id" TEXT NOT NULL DEFAULT 'default'`},
	{"_pk", `"_pk" TEXT NOT NULL DEFAULT ''`},
	{"_rid", `"_rid" TEXT NOT NULL DEFAULT ''`},
	{"_version", `"_version" BIGINT NOT NULL DEFAULT 1`},
	{"_markings", `"_markings" TEXT[] NOT NULL DEFAULT '{}'`},
	{"_source_ts", `"_source_ts" TIMESTAMPTZ`},
	{"_edit_ts", `"_edit_ts" TIMESTAMPTZ`},
	{"_edited_props", `"_edited_props" JSONB NOT NULL DEFAULT '{}'::jsonb`},
	{"_source_states", `"_source_states" JSONB NOT NULL DEFAULT '{}'::jsonb`},
	{"_pipeline_ids", `"_pipeline_ids" TEXT[] NOT NULL DEFAULT '{}'`},
	{"_pipeline_props", `"_pipeline_props" JSONB`},
	{"_unsourced_props", `"_unsourced_props" TEXT[] NOT NULL DEFAULT '{}'`},
	{"_deleted", `"_deleted" BOOLEAN NOT NULL DEFAULT false`},
	{"_created_at", `"_created_at" TIMESTAMPTZ NOT NULL DEFAULT now()`},
	{"_updated_at", `"_updated_at" TIMESTAMPTZ NOT NULL DEFAULT now()`},
}

func reconcileCatalogType(typ string) string {
	if strings.EqualFold(strings.TrimSpace(typ), "TIMESTAMPTZ") {
		return "timestamp with time zone"
	}
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(typ), ", ", ","))
}

func reconcileNamedIndex(prefix, table, col string) string {
	const maxIdentLen = 63
	name := prefix + "_" + table + "_" + col
	if len(name) <= maxIdentLen {
		return name
	}
	sum := sha1.Sum([]byte(name))
	return name[:maxIdentLen-9] + "_" + hex.EncodeToString(sum[:4])
}

func reconcileColumnDef(colName string, typ spec.TypeRef) (string, string, error) {
	pgTyp, err := objstore.PGType(typ)
	if err != nil {
		return "", "", err
	}
	def := pgx.Identifier{colName}.Sanitize() + " " + pgTyp
	if typ.Base == spec.TGeoShape {
		def += fmt.Sprintf(" CHECK (%s IS NULL OR ST_IsValid(%s))", pgx.Identifier{colName}.Sanitize(), pgx.Identifier{colName}.Sanitize())
	}
	return def, pgTyp, nil
}

func loadPhysicalTableState(ctx context.Context, tx pgx.Tx, fullTable string) (exists bool, cols map[string]string, indexes map[string]bool, err error) {
	schemaName, bareTable := splitObjTableName(fullTable)
	identStr := pgx.Identifier{schemaName, bareTable}.Sanitize()
	var reg *string
	if err = tx.QueryRow(ctx, `SELECT to_regclass($1)::text`, identStr).Scan(&reg); err != nil {
		return false, nil, nil, err
	}
	if reg == nil || *reg == "" {
		return false, nil, nil, nil
	}
	cols = map[string]string{}
	rows, err := tx.Query(ctx, `
SELECT a.attname, lower(format_type(a.atttypid, a.atttypmod))
FROM pg_attribute a
WHERE a.attrelid = to_regclass($1)
  AND a.attnum > 0
  AND NOT a.attisdropped`, identStr)
	if err != nil {
		return true, nil, nil, err
	}
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			rows.Close()
			return true, nil, nil, err
		}
		cols[name] = strings.ToLower(strings.TrimSpace(typ))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return true, nil, nil, err
	}
	indexes = map[string]bool{}
	ixRows, err := tx.Query(ctx, `
SELECT indexname
FROM pg_indexes
WHERE schemaname = $1 AND tablename = $2`, schemaName, bareTable)
	if err != nil {
		return true, nil, nil, err
	}
	for ixRows.Next() {
		var name string
		if err := ixRows.Scan(&name); err != nil {
			ixRows.Close()
			return true, nil, nil, err
		}
		indexes[name] = true
	}
	ixRows.Close()
	return true, cols, indexes, ixRows.Err()
}

func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (h *Handler) reconcileStorageSchema(w http.ResponseWriter, r *http.Request) {
	ontName := chi.URLParam(r, "ont")
	active, err := h.svc.store.GetActiveCompiled(r.Context(), ontName)
	if err != nil || active == nil {
		httpx.WriteError(w, r, errOrNotFound(err, ontName))
		return
	}
	var req StorageReconcileRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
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

	declaredIdx, err := objstore.DeclaredIndexes(active)
	if err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_DECLARED_INDEX", "%v", err))
		return
	}
	declaredByOT := map[string][]objstore.Index{}
	for _, ix := range declaredIdx {
		declaredByOT[ix.ObjectType] = append(declaredByOT[ix.ObjectType], ix)
	}

	resp := StorageReconcileResponse{
		Ontology:      ontName,
		ActiveVersion: active.Version,
		DryRun:        req.DryRun,
		Conflicts:     []ReconcileTypeConflict{},
		Actions:       []ReconcileAction{},
	}
	var txStmts []string
	var indexStmts []string
	needsPostGIS := false
	hasMissingTable := false

	inspectCtx := tenant.WithStrictRLS(r.Context(), false)
	err = tenant.WithReadTx(inspectCtx, pool, func(tx pgx.Tx) error {
		// 1. Inspect materialized ObjectTypes.
		for _, otName := range sortedMapKeys(active.ObjectTypes) {
			if filterOT != "" && otName != filterOT {
				continue
			}
			ot := active.ObjectTypes[otName]
			if ot == nil || !ot.HasMaterializedTable() {
				continue
			}
			resp.CheckedTables++
			schemaName, bareTable := splitObjTableName(ot.TableName)
			tblIdent := pgx.Identifier{schemaName, bareTable}.Sanitize()

			exists, cols, indexes, lerr := loadPhysicalTableState(inspectCtx, tx, ot.TableName)
			if lerr != nil {
				return lerr
			}
			if !exists {
				hasMissingTable = true
				resp.MissingTables++
				resp.Actions = append(resp.Actions, ReconcileAction{
					Kind:       "CREATE_TABLE",
					ObjectType: ot.APIName,
					TableName:  ot.TableName,
					Status:     "PLANNED",
				})
				continue
			}

			// Check system columns.
			for _, sc := range reconcileObjectSystemCols {
				if _, ok := cols[sc.name]; !ok {
					stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s", tblIdent, sc.def)
					resp.MissingColumns++
					resp.Actions = append(resp.Actions, ReconcileAction{
						Kind:       "ADD_COLUMN",
						ObjectType: ot.APIName,
						TableName:  ot.TableName,
						ColumnName: sc.name,
						Statement:  stmt,
						Status:     "PLANNED",
					})
					txStmts = append(txStmts, stmt)
				}
			}

			// Check active stored property columns & type compatibility.
			for _, propName := range ot.PropertyOrder {
				p := ot.Properties[propName]
				if p == nil || !objstore.Stored(p) {
					continue
				}
				colName := objstore.ColumnName(p)
				def, pgTyp, perr := reconcileColumnDef(colName, p.Type)
				if perr != nil {
					return perr
				}
				if p.Type.Base == spec.TGeoPoint || p.Type.Base == spec.TGeoShape {
					needsPostGIS = true
				}
				if actualType, ok := cols[colName]; ok {
					expectedCat := reconcileCatalogType(pgTyp)
					if actualType != expectedCat {
						resp.Conflicts = append(resp.Conflicts, ReconcileTypeConflict{
							ObjectType:   ot.APIName,
							TableName:    ot.TableName,
							ColumnName:   colName,
							ExpectedType: expectedCat,
							ActualType:   actualType,
						})
					}
				} else {
					stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s", tblIdent, def)
					resp.MissingColumns++
					resp.Actions = append(resp.Actions, ReconcileAction{
						Kind:         "ADD_COLUMN",
						ObjectType:   ot.APIName,
						TableName:    ot.TableName,
						ColumnName:   colName,
						ExpectedType: pgTyp,
						Statement:    stmt,
						Status:       "PLANNED",
					})
					txStmts = append(txStmts, stmt)
				}

				// Spatial GIST index.
				if p.Type.Base == spec.TGeoPoint || p.Type.Base == spec.TGeoShape {
					ixName := reconcileNamedIndex("ix", bareTable, colName+"_gist")
					if !indexes[ixName] {
						stmt := fmt.Sprintf("CREATE INDEX CONCURRENTLY IF NOT EXISTS %s ON %s USING GIST (%s)",
							pgx.Identifier{ixName}.Sanitize(), tblIdent, pgx.Identifier{colName}.Sanitize())
						resp.MissingIndexes++
						resp.Actions = append(resp.Actions, ReconcileAction{
							Kind:       "CREATE_INDEX",
							ObjectType: ot.APIName,
							TableName:  ot.TableName,
							ColumnName: colName,
							IndexName:  ixName,
							Statement:  stmt,
							Status:     "PLANNED",
						})
						indexStmts = append(indexStmts, stmt)
					}
				}
				// Unique / code-rule partial index.
				if (p.Unique || p.CodeRule != "") && p.APIName != ot.PrimaryKey {
					ixName := reconcileNamedIndex("ux", bareTable, colName)
					if !indexes[ixName] {
						stmt := fmt.Sprintf(`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS %s ON %s ("_org_id", %s) WHERE NOT "_deleted"`,
							pgx.Identifier{ixName}.Sanitize(), tblIdent, pgx.Identifier{colName}.Sanitize())
						resp.MissingIndexes++
						resp.Actions = append(resp.Actions, ReconcileAction{
							Kind:       "CREATE_INDEX",
							ObjectType: ot.APIName,
							TableName:  ot.TableName,
							ColumnName: colName,
							IndexName:  ixName,
							Statement:  stmt,
							Status:     "PLANNED",
						})
						indexStmts = append(indexStmts, stmt)
					}
				}
			}

			// Markings GIN index.
			mkIdx := reconcileNamedIndex("ix", bareTable, "markings")
			if !indexes[mkIdx] {
				stmt := fmt.Sprintf(`CREATE INDEX CONCURRENTLY IF NOT EXISTS %s ON %s USING GIN ("_markings")`,
					pgx.Identifier{mkIdx}.Sanitize(), tblIdent)
				resp.MissingIndexes++
				resp.Actions = append(resp.Actions, ReconcileAction{
					Kind:       "CREATE_INDEX",
					ObjectType: ot.APIName,
					TableName:  ot.TableName,
					IndexName:  mkIdx,
					Statement:  stmt,
					Status:     "PLANNED",
				})
				indexStmts = append(indexStmts, stmt)
			}

			// Declared object indexes from spec.ObjectIndex.
			for _, ix := range declaredByOT[ot.APIName] {
				if !indexes[ix.Name] {
					stmt := strings.Replace(ix.Create, "CREATE INDEX CONCURRENTLY ", "CREATE INDEX CONCURRENTLY IF NOT EXISTS ", 1)
					resp.MissingIndexes++
					resp.Actions = append(resp.Actions, ReconcileAction{
						Kind:       "CREATE_INDEX",
						ObjectType: ot.APIName,
						TableName:  ot.TableName,
						IndexName:  ix.Name,
						Statement:  stmt,
						Status:     "PLANNED",
					})
					indexStmts = append(indexStmts, stmt)
				}
			}
		}

		// 2. Inspect JoinTable LinkTypes (when no single ObjectType filter is set).
		if filterOT == "" {
			for _, ltName := range sortedMapKeys(active.LinkTypes) {
				lt := active.LinkTypes[ltName]
				if lt == nil || lt.IsVirtual() || lt.JoinTable == nil {
					continue
				}
				linkTbl := objstore.LinkTableName(lt)
				resp.CheckedTables++
				schemaName, bareTable := splitObjTableName(linkTbl)
				tblIdent := pgx.Identifier{schemaName, bareTable}.Sanitize()

				exists, cols, indexes, lerr := loadPhysicalTableState(inspectCtx, tx, linkTbl)
				if lerr != nil {
					return lerr
				}
				if !exists {
					hasMissingTable = true
					resp.MissingTables++
					resp.Actions = append(resp.Actions, ReconcileAction{
						Kind:      "CREATE_TABLE",
						LinkType:  lt.APIName,
						TableName: linkTbl,
						Status:    "PLANNED",
					})
					continue
				}
				if _, ok := cols["_edited_props"]; !ok {
					stmt := fmt.Sprintf(`ALTER TABLE %s ADD COLUMN IF NOT EXISTS "_edited_props" JSONB NOT NULL DEFAULT '{}'::jsonb`, tblIdent)
					resp.MissingColumns++
					resp.Actions = append(resp.Actions, ReconcileAction{
						Kind:       "ADD_COLUMN",
						LinkType:   lt.APIName,
						TableName:  linkTbl,
						ColumnName: "_edited_props",
						Statement:  stmt,
						Status:     "PLANNED",
					})
					txStmts = append(txStmts, stmt)
				}
				for _, propName := range lt.PropertyOrder {
					p := lt.Properties[propName]
					if p == nil || !objstore.Stored(p) {
						continue
					}
					colName := objstore.ColumnName(p)
					def, pgTyp, perr := reconcileColumnDef(colName, p.Type)
					if perr != nil {
						return perr
					}
					if actualType, ok := cols[colName]; ok {
						expectedCat := reconcileCatalogType(pgTyp)
						if actualType != expectedCat {
							resp.Conflicts = append(resp.Conflicts, ReconcileTypeConflict{
								LinkType:     lt.APIName,
								TableName:    linkTbl,
								ColumnName:   colName,
								ExpectedType: expectedCat,
								ActualType:   actualType,
							})
						}
					} else {
						stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN IF NOT EXISTS %s", tblIdent, def)
						resp.MissingColumns++
						resp.Actions = append(resp.Actions, ReconcileAction{
							Kind:         "ADD_COLUMN",
							LinkType:     lt.APIName,
							TableName:    linkTbl,
							ColumnName:   colName,
							ExpectedType: pgTyp,
							Statement:    stmt,
							Status:       "PLANNED",
						})
						txStmts = append(txStmts, stmt)
					}
				}
				toIdx := reconcileNamedIndex("ix", bareTable, "to_pk")
				if !indexes[toIdx] {
					stmt := fmt.Sprintf(`CREATE INDEX CONCURRENTLY IF NOT EXISTS %s ON %s ("_org_id", "to_pk")`,
						pgx.Identifier{toIdx}.Sanitize(), tblIdent)
					resp.MissingIndexes++
					resp.Actions = append(resp.Actions, ReconcileAction{
						Kind:      "CREATE_INDEX",
						LinkType:  lt.APIName,
						TableName: linkTbl,
						IndexName: toIdx,
						Statement: stmt,
						Status:    "PLANNED",
					})
					indexStmts = append(indexStmts, stmt)
				}
			}
		}
		return nil
	})
	if err != nil {
		httpx.WriteError(w, r, apperr.New(http.StatusInternalServerError, "RECONCILE_INSPECT_FAILED", "reconcile schema inspection failed").Wrap(err))
		return
	}

	p := principalFrom(r)
	if len(resp.Conflicts) > 0 {
		first := resp.Conflicts[0]
		_ = h.store.InsertStudioAudit(r.Context(), StudioAuditEntry{
			Ontology: ontName,
			Branch:   tenant.DefaultBranch,
			Action:   "STORAGE_RECONCILE_CONFLICT",
			Actor:    p.ID,
			Summary:  fmt.Sprintf("Schema reconcile blocked by %d column type conflict(s) (first: %s.%s)", len(resp.Conflicts), first.TableName, first.ColumnName),
			Details: map[string]any{
				"dryRun":    req.DryRun,
				"conflicts": resp.Conflicts,
			},
		})
		httpx.WriteError(w, r, apperr.New(http.StatusConflict, "COLUMN_TYPE_CONFLICT",
			"physical column %s.%s has type %q, incompatible with active ontology expected type %q",
			first.TableName, first.ColumnName, first.ActualType, first.ExpectedType).
			WithDetails(map[string]any{
				"ontology":     ontName,
				"table":        first.TableName,
				"column":       first.ColumnName,
				"expectedType": first.ExpectedType,
				"actualType":   first.ActualType,
				"conflicts":    resp.Conflicts,
			}))
		return
	}

	if req.DryRun {
		httpx.WriteJSON(w, http.StatusOK, resp)
		return
	}

	// Execute idempotent additive DDL (owner connection, strict lock_timeout).
	applyCtx := tenant.WithStrictRLS(r.Context(), false)
	if hasMissingTable || len(txStmts) > 0 {
		err = tenant.WithTx(applyCtx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(applyCtx, "SET LOCAL lock_timeout = '5000ms'"); err != nil {
				return err
			}
			if needsPostGIS {
				if _, err := tx.Exec(applyCtx, "CREATE EXTENSION IF NOT EXISTS postgis"); err != nil {
					return err
				}
			}
			if hasMissingTable {
				genStmts, gerr := objstore.GenerateDDL(active)
				if gerr != nil {
					return gerr
				}
				for _, s := range genStmts {
					if _, err := tx.Exec(applyCtx, s); err != nil {
						return err
					}
				}
			}
			for _, s := range txStmts {
				if _, err := tx.Exec(applyCtx, s); err != nil {
					return err
				}
			}
			// Re-affirm onto_tenant_rls grants on all reconciled tables.
			for _, otName := range sortedMapKeys(active.ObjectTypes) {
				if filterOT != "" && otName != filterOT {
					continue
				}
				ot := active.ObjectTypes[otName]
				if ot == nil || !ot.HasMaterializedTable() {
					continue
				}
				sName, bName := splitObjTableName(ot.TableName)
				tIdent := pgx.Identifier{sName, bName}.Sanitize()
				grantSQL := fmt.Sprintf(`DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN GRANT SELECT, INSERT, UPDATE, DELETE ON %s TO onto_tenant_rls; END IF; END $$`, tIdent)
				if _, err := tx.Exec(applyCtx, grantSQL); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			if msg, ok := objstore.ColumnTypeConflict(err); ok {
				httpx.WriteError(w, r, apperr.New(http.StatusConflict, "COLUMN_TYPE_CONFLICT", "%s", msg))
				return
			}
			httpx.WriteError(w, r, apperr.New(http.StatusInternalServerError, "RECONCILE_DDL_FAILED", "reconcile schema DDL failed").Wrap(err))
			return
		}
	}

	// Execute index creations outside a transaction so CREATE INDEX CONCURRENTLY IF NOT EXISTS never blocks writers.
	for _, s := range indexStmts {
		if _, err := pool.Exec(applyCtx, s); err != nil {
			httpx.WriteError(w, r, apperr.New(http.StatusInternalServerError, "RECONCILE_INDEX_FAILED", "reconcile index creation failed").Wrap(err))
			return
		}
	}
	for i := range resp.Actions {
		resp.Actions[i].Status = "APPLIED"
		resp.AppliedCount++
	}
	if h.svc != nil && h.svc.indexes != nil {
		h.svc.indexes.Wake()
		resp.IndexBuilderTriggered = true
	}
	_ = h.store.InsertStudioAudit(r.Context(), StudioAuditEntry{
		Ontology: ontName,
		Branch:   tenant.DefaultBranch,
		Action:   "STORAGE_RECONCILE_SCHEMA",
		Actor:    p.ID,
		Summary:  fmt.Sprintf("Reconciled physical storage schema (%d table(s) checked, %d action(s) applied)", resp.CheckedTables, resp.AppliedCount),
		Details: map[string]any{
			"objectType":     filterOT,
			"checkedTables":  resp.CheckedTables,
			"missingTables":  resp.MissingTables,
			"missingColumns": resp.MissingColumns,
			"missingIndexes": resp.MissingIndexes,
			"appliedCount":   resp.AppliedCount,
		},
	})
	httpx.WriteJSON(w, http.StatusOK, resp)
}
