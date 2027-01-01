package oms

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	DefaultMigrationPreviewLimit = 20
	MaxMigrationPreviewLimit     = 50
)

// MigrationPreviewRequest selects a candidate branch, proposal, or inline YAML files for zero-side-effect sample preview.
type MigrationPreviewRequest struct {
	Branch      string       `json:"branch,omitempty"`
	ProposalID  string       `json:"proposalId,omitempty"`
	Files       []SourceFile `json:"files,omitempty"`
	SampleLimit int          `json:"sampleLimit,omitempty"`
}

// MigrationSampleRow shows one caller-visible row's before/after transformation result or error.
type MigrationSampleRow struct {
	PK     string `json:"pk"`
	Before any    `json:"before"`
	After  any    `json:"after"`
	Error  string `json:"error,omitempty"`
}

// MigrationStepPreview reports sample execution outcomes for one declared migration step.
type MigrationStepPreview struct {
	Key         string               `json:"key"`
	Type        spec.MigrationKind   `json:"type"`
	ObjectType  string               `json:"objectType,omitempty"`
	Property    string               `json:"property,omitempty"`
	From        string               `json:"from,omitempty"`
	To          string               `json:"to,omitempty"`
	Expr        string               `json:"expr,omitempty"`
	SampledRows int                  `json:"sampledRows"`
	ChangedRows int                  `json:"changedRows"`
	ErrorRows   int                  `json:"errorRows"`
	Truncated   bool                 `json:"truncated,omitempty"`
	Skipped     bool                 `json:"skipped,omitempty"`
	SkipReason  string               `json:"skipReason,omitempty"`
	Samples     []MigrationSampleRow `json:"samples"`
}

// MigrationPreviewResult is returned by POST /api/v1/ontologies/{ont}/migrations/preview.
type MigrationPreviewResult struct {
	Ontology    string                 `json:"ontology"`
	Branch      string                 `json:"branch,omitempty"`
	ProposalID  string                 `json:"proposalId,omitempty"`
	BaseVersion int64                  `json:"baseVersion"`
	SampleLimit int                    `json:"sampleLimit"`
	ZeroEffect  bool                   `json:"zeroSideEffects"`
	Steps       []MigrationStepPreview `json:"steps"`
	Diagnostics spec.Diagnostics       `json:"diagnostics,omitempty"`
}

// PreviewMigrations evaluates declared transformProperty, castProperty, renameProperty, and backfill
// migrations against up to 50 caller-visible live rows inside a rolled-back PostgreSQL Savepoint.
func (s *Service) PreviewMigrations(ctx context.Context, ontology string, caller auth.Principal, req MigrationPreviewRequest) (*MigrationPreviewResult, error) {
	limit := req.SampleLimit
	if limit <= 0 {
		limit = DefaultMigrationPreviewLimit
	}
	if limit > MaxMigrationPreviewLimit {
		limit = MaxMigrationPreviewLimit
	}

	activeOnt, err := s.store.GetActiveCompiled(ctx, ontology)
	if err != nil {
		return nil, err
	}
	if activeOnt == nil {
		return nil, apperr.NotFound("ontology %q has no active version", ontology)
	}

	branchName := strings.TrimSpace(req.Branch)
	files := req.Files
	if strings.TrimSpace(req.ProposalID) != "" && len(files) == 0 {
		prop, perr := s.store.GetProposal(ctx, ontology, strings.TrimSpace(req.ProposalID))
		if perr != nil {
			return nil, perr
		}
		if prop == nil {
			return nil, apperr.NotFound("proposal %q not found", req.ProposalID)
		}
		branchName = prop.SourceBranch
	}
	if len(files) == 0 && branchName != "" {
		bf, berr := s.GetBranchFiles(ctx, ontology, branchName)
		if berr != nil {
			return nil, berr
		}
		files = bf.Files
	}
	if len(files) == 0 {
		return nil, apperr.BadRequest("INVALID_PREVIEW_REQUEST", "specify branch, proposalId, or non-empty files")
	}

	candidateOnt, diags := compileFiles(files)
	if diags.HasErrors(false) || candidateOnt == nil {
		return &MigrationPreviewResult{
			Ontology:    ontology,
			Branch:      branchName,
			ProposalID:  strings.TrimSpace(req.ProposalID),
			BaseVersion: activeOnt.Version,
			SampleLimit: limit,
			ZeroEffect:  true,
			Steps:       []MigrationStepPreview{},
			Diagnostics: diags,
		}, nil
	}

	plan := spec.PlanMigrations(activeOnt, candidateOnt)
	res := &MigrationPreviewResult{
		Ontology:    ontology,
		Branch:      branchName,
		ProposalID:  strings.TrimSpace(req.ProposalID),
		BaseVersion: activeOnt.Version,
		SampleLimit: limit,
		ZeroEffect:  true,
		Steps:       make([]MigrationStepPreview, 0, len(plan.Apply)),
		Diagnostics: append(diags, plan.Diagnostics...),
	}
	if len(plan.Apply) == 0 {
		return res, nil
	}

	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	// Strictly zero side effects: ALWAYS rollback!
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "SAVEPOINT migration_preview_sp"); err != nil {
		return nil, err
	}

	for _, m := range plan.Apply {
		stepPrev := previewOneMigrationStep(ctx, tx, activeOnt, candidateOnt, caller, m, limit)
		res.Steps = append(res.Steps, stepPrev)
		// Restore clean savepoint between steps so no state leaks across previews.
		_, _ = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT migration_preview_sp")
	}
	return res, nil
}

func previewOneMigrationStep(
	ctx context.Context,
	tx pgx.Tx,
	activeOnt, candidateOnt *spec.CompiledOntology,
	caller auth.Principal,
	m spec.Migration,
	limit int,
) MigrationStepPreview {
	sp := MigrationStepPreview{
		Key:        m.Key(),
		Type:       m.Type,
		ObjectType: m.ObjectType,
		Property:   m.Property,
		From:       m.From,
		To:         m.To,
		Expr:       m.Expr,
		Samples:    []MigrationSampleRow{},
	}
	if m.Type == spec.MigRenameObjectType {
		sp.ObjectType = m.From
		sp.Skipped = true
		sp.SkipReason = "metadata-only table alias rename (no row values rewritten)"
		return sp
	}
	if m.Type == spec.MigDropObjectType || m.Type == spec.MigDropProperty || m.Type == spec.MigDropAllEdits {
		sp.Skipped = true
		sp.SkipReason = fmt.Sprintf("structural %s migration does not transform individual property values", m.Type)
		return sp
	}

	oldOT := activeOnt.ObjectTypes[m.ObjectType]
	newOT := candidateOnt.ObjectTypes[m.ObjectType]
	if oldOT == nil || newOT == nil {
		sp.Skipped = true
		sp.SkipReason = "objectType does not exist in active version yet"
		return sp
	}
	if oldOT.Virtual != nil {
		sp.Skipped = true
		sp.SkipReason = "virtual objectType has no local materialized table"
		return sp
	}

	rows, truncated, err := sampleCallerVisibleRows(ctx, tx, oldOT, caller, limit)
	if err != nil {
		sp.ErrorRows = 1
		sp.Samples = append(sp.Samples, MigrationSampleRow{PK: "*", Error: err.Error()})
		return sp
	}
	sp.SampledRows = len(rows)
	sp.Truncated = truncated

	switch m.Type {
	case spec.MigTransformProperty:
		prg, cerr := expr.CompileTransformExpr(newOT, m.Expr)
		if cerr != nil {
			sp.ErrorRows = len(rows)
			sp.Samples = append(sp.Samples, MigrationSampleRow{PK: "*", Error: cerr.Error()})
			return sp
		}
		for _, r := range rows {
			beforeVal := r.props[m.Property]
			afterVal, eerr := prg.Eval(r.props)
			rowOut := MigrationSampleRow{PK: r.pk, Before: beforeVal, After: afterVal}
			if eerr != nil {
				rowOut.Error = eerr.Error()
				sp.ErrorRows++
			} else if !reflect.DeepEqual(beforeVal, afterVal) {
				sp.ChangedRows++
			}
			sp.Samples = append(sp.Samples, rowOut)
		}

	case spec.MigBackfill:
		for _, r := range rows {
			beforeVal := r.props[m.Property]
			afterVal := beforeVal
			if beforeVal == nil {
				afterVal = m.Default
			}
			rowOut := MigrationSampleRow{PK: r.pk, Before: beforeVal, After: afterVal}
			if !reflect.DeepEqual(beforeVal, afterVal) {
				sp.ChangedRows++
			}
			sp.Samples = append(sp.Samples, rowOut)
		}

	case spec.MigRenameProperty:
		for _, r := range rows {
			beforeVal := r.props[m.From]
			rowOut := MigrationSampleRow{PK: r.pk, Before: beforeVal, After: beforeVal}
			if beforeVal != nil {
				sp.ChangedRows++
			}
			sp.Samples = append(sp.Samples, rowOut)
		}

	case spec.MigCastProperty:
		targetProp := newOT.Properties[m.Property]
		if targetProp == nil {
			sp.Skipped = true
			sp.SkipReason = "target property missing in candidate ontology"
			return sp
		}
		pgType, perr := objstore.PGType(targetProp.Type)
		if perr != nil {
			sp.ErrorRows = len(rows)
			sp.Samples = append(sp.Samples, MigrationSampleRow{PK: "*", Error: perr.Error()})
			return sp
		}
		for _, r := range rows {
			beforeVal := r.props[m.Property]
			if beforeVal == nil {
				sp.Samples = append(sp.Samples, MigrationSampleRow{PK: r.pk, Before: nil, After: nil})
				continue
			}
			_, _ = tx.Exec(ctx, "SAVEPOINT cast_row_sp")
			var castText string
			var castErr error
			if strings.TrimSpace(m.Timezone) != "" && targetProp.Type.Base == spec.TTimestamp {
				castErr = tx.QueryRow(ctx, "SELECT (($1::text)::timestamp AT TIME ZONE $2)::text", fmt.Sprint(beforeVal), strings.TrimSpace(m.Timezone)).Scan(&castText)
			} else {
				castErr = tx.QueryRow(ctx, fmt.Sprintf("SELECT ($1::text)::%s::text", pgType), fmt.Sprint(beforeVal)).Scan(&castText)
			}
			if castErr != nil {
				_, _ = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT cast_row_sp")
				sp.ErrorRows++
				sp.Samples = append(sp.Samples, MigrationSampleRow{PK: r.pk, Before: beforeVal, Error: castErr.Error()})
			} else {
				_, _ = tx.Exec(ctx, "RELEASE SAVEPOINT cast_row_sp")
				sp.ChangedRows++
				sp.Samples = append(sp.Samples, MigrationSampleRow{PK: r.pk, Before: beforeVal, After: castText})
			}
		}

	default:
		sp.Skipped = true
		sp.SkipReason = "unsupported preview migration kind"
	}

	return sp
}

type previewSampleRow struct {
	pk    string
	props map[string]any
}

func sampleCallerVisibleRows(
	ctx context.Context,
	tx pgx.Tx,
	ot *spec.ObjectType,
	caller auth.Principal,
	limit int,
) ([]previewSampleRow, bool, error) {
	if ot == nil || strings.TrimSpace(ot.TableName) == "" {
		return nil, false, nil
	}
	actor := authz.ActorFromPrincipal(caller)
	// Enforce object-type markings before querying table.
	if len(ot.Markings) > 0 && !authz.SatisfiesMarkings(caller.Markings, ot.Markings) {
		return nil, false, nil
	}

	schema, tbl := "obj", ot.TableName
	if s, t, ok := strings.Cut(ot.TableName, "."); ok {
		schema, tbl = s, t
	}
	tableIdent := pgx.Identifier{schema, tbl}.Sanitize()

	// Build column list for stored properties.
	propNames := make([]string, 0, len(ot.PropertyOrder))
	colIdents := []string{`"_pk"::text`, `"_markings"`}
	for _, pn := range ot.PropertyOrder {
		p := ot.Properties[pn]
		if p == nil || !objstore.Stored(p) {
			continue
		}
		propNames = append(propNames, pn)
		colIdents = append(colIdents, fmt.Sprintf("to_jsonb(%s)", pgx.Identifier{objstore.ColumnName(p)}.Sanitize()))
	}

	fetchLimit := limit*3 + 1
	q := fmt.Sprintf("SELECT %s FROM %s WHERE _deleted = false ORDER BY _pk ASC LIMIT %d", strings.Join(colIdents, ", "), tableIdent, fetchLimit)
	rows, err := tx.Query(ctx, q)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	var out []previewSampleRow
	truncated := false
	for rows.Next() {
		dest := make([]any, len(colIdents))
		var pk string
		var rowMarkings []string
		rawProps := make([][]byte, len(propNames))
		dest[0] = &pk
		dest[1] = &rowMarkings
		for i := range propNames {
			dest[2+i] = &rawProps[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, false, err
		}
		if len(rowMarkings) > 0 && !authz.SatisfiesMarkings(caller.Markings, rowMarkings) {
			continue
		}
		props := make(map[string]any, len(propNames))
		for i, pn := range propNames {
			if len(rawProps[i]) == 0 {
				props[pn] = nil
				continue
			}
			var val any
			if err := json.Unmarshal(rawProps[i], &val); err == nil {
				props[pn] = val
			}
		}
		visible, _, _, rerr := authz.MatchRestrictedView(ot, actor, props)
		if rerr != nil || !visible {
			continue
		}
		// Redact properties the caller cannot view before returning or feeding expressions.
		for _, pn := range propNames {
			p := ot.Properties[pn]
			if p == nil {
				continue
			}
			if len(p.Markings) > 0 && !authz.SatisfiesMarkings(caller.Markings, p.Markings) {
				props[pn] = nil
			}
		}
		if len(out) >= limit {
			truncated = true
			break
		}
		out = append(out, previewSampleRow{pk: pk, props: props})
	}
	return out, truncated, rows.Err()
}

func (h *Handler) previewMigrations(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	var req MigrationPreviewRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.svc.PreviewMigrations(r.Context(), ont, principalFrom(r), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
