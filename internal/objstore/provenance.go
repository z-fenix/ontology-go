package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ObjectRowProvenanceMeta carries raw per-cell system provenance columns stored on a materialized object row.
type ObjectRowProvenanceMeta struct {
	EditedProps   map[string]time.Time
	SourceStates  map[string]json.RawMessage
	PipelineIDs   []string
	PipelineProps map[string]json.RawMessage
	SourceTS      *time.Time
	EditTS        *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// GetObjectRowProvenanceMeta reads the row-level system provenance columns for one live materialized object.
func (s *Store) GetObjectRowProvenanceMeta(ctx context.Context, ont *spec.CompiledOntology, typ, pk string) (*ObjectRowProvenanceMeta, error) {
	if s == nil || s.db == nil || ont == nil {
		return nil, nil
	}
	ot := ont.ObjectTypes[typ]
	if ot == nil || !ot.HasMaterializedTable() {
		return nil, nil
	}
	physTable := ot.TableName
	if mainOnt := MainCompiledFromContext(ctx); mainOnt != nil && !tenant.IsMainBranch(ctx) {
		if mainOT := mainOnt.ObjectTypes[typ]; mainOT != nil && mainOT.HasMaterializedTable() {
			physTable = mainOT.TableName
		} else {
			return nil, nil
		}
	}
	if physTable == "" {
		return nil, nil
	}

	args := []any{pk}
	orgClause := ""
	if orgID := tenant.OrgFrom(ctx); orgID != "" && ot.TenantScope.Effective() != spec.TenantScopeShared {
		args = append(args, orgID)
		orgClause = fmt.Sprintf(` AND "_org_id" = $%d`, len(args))
	}
	q := fmt.Sprintf(`SELECT COALESCE("_edited_props", '{}'::jsonb)::text, COALESCE("_source_states", '{}'::jsonb)::text, COALESCE("_pipeline_ids", '{}'::text[]), COALESCE("_pipeline_props", '{}'::jsonb)::text, "_source_ts", "_edit_ts", "_created_at", "_updated_at" FROM %s WHERE "_pk" = $1 AND NOT "_deleted"%s LIMIT 1`,
		tableIdent(physTable), orgClause)

	var rawEdited, rawSourceStates, rawPipelineProps string
	var meta ObjectRowProvenanceMeta
	err := s.db.QueryRow(ctx, q, args...).Scan(
		&rawEdited,
		&rawSourceStates,
		&meta.PipelineIDs,
		&rawPipelineProps,
		&meta.SourceTS,
		&meta.EditTS,
		&meta.CreatedAt,
		&meta.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	_, meta.EditedProps = decodeEditedProps(rawEdited)
	if rawSourceStates != "" && rawSourceStates != "{}" {
		_ = json.Unmarshal([]byte(rawSourceStates), &meta.SourceStates)
	}
	if rawPipelineProps != "" && rawPipelineProps != "{}" {
		_ = json.Unmarshal([]byte(rawPipelineProps), &meta.PipelineProps)
	}
	return &meta, nil
}
