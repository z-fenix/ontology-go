package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// IcebergDatasetWriter commits tabular rows into a managed Apache Iceberg v2 table.
// *RunnerClient implements this interface directly.
type IcebergDatasetWriter interface {
	WriteDatasetRows(ctx context.Context, req RunnerDatasetWriteRequest) (*RunnerDatasetWriteResult, error)
}

// MaterializationExecutor executes Ontology -> Apache Iceberg Materializations and
// declarative Object TTL Auto-Archiving with CBAC Marking inheritance and strict
// verify-before-prune safeguards.
type MaterializationExecutor struct {
	Pool              *pgxpool.Pool
	Store             MaterializationStore
	Datasets          DatasetStore
	Writer            IcebergDatasetWriter
	NowFn             func() time.Time
	OnDatasetSnapshot func(ctx context.Context, ontology, datasetName string, snapshotID int64)
}

// NewMaterializationExecutor constructs a MaterializationExecutor backed by PostgreSQL + RunnerClient.
func NewMaterializationExecutor(pool *pgxpool.Pool, writer IcebergDatasetWriter) *MaterializationExecutor {
	return &MaterializationExecutor{
		Pool:     pool,
		Store:    NewPGMaterializationStore(pool),
		Datasets: NewPGDatasetStore(pool),
		Writer:   writer,
	}
}

func (e *MaterializationExecutor) nowUTC() time.Time {
	if e.NowFn != nil {
		return e.NowFn().UTC()
	}
	return time.Now().UTC()
}

// IsSensitiveMaterializationProp reports whether a property must be stripped from materializations
// unless the job explicitly opts into IncludeSensitive = true.
func IsSensitiveMaterializationProp(p *spec.Property) bool {
	if p == nil {
		return false
	}
	if p.Sensitivity == spec.SensConfidential || p.Sensitivity == spec.SensRestricted {
		return true
	}
	return strings.TrimSpace(p.VisibleToRelation) != ""
}

// MergeInheritedMarkings computes the non-downgrading union of source ObjectType CBAC Markings
// and any existing target Dataset Markings.
func MergeInheritedMarkings(existing, source []string) []string {
	seen := make(map[string]struct{}, len(existing)+len(source))
	for _, m := range existing {
		if s := strings.TrimSpace(m); s != "" {
			seen[s] = struct{}{}
		}
	}
	for _, m := range source {
		if s := strings.TrimSpace(m); s != "" {
			seen[s] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for m := range seen {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

func (e *MaterializationExecutor) ensureInheritedDataset(ctx context.Context, ontName, datasetName, displayName, actor string, sourceMarkings []string) ([]string, error) {
	if e.Datasets == nil {
		return MergeInheritedMarkings(nil, sourceMarkings), nil
	}
	var existingMarkings []string
	var existingRec *DatasetRecord
	if rec, err := e.Datasets.GetDataset(ctx, ontName, datasetName); err == nil && rec != nil {
		existingRec = rec
		existingMarkings = rec.Markings
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	merged := MergeInheritedMarkings(existingMarkings, sourceMarkings)
	rec := DatasetRecord{
		Ontology:              ontName,
		Name:                  datasetName,
		DisplayName:           displayName,
		CatalogNamespace:      CatalogNamespaceFor(tenant.OrgFrom(ctx), ontName),
		TableName:             datasetName,
		DefaultBranch:         "main",
		Markings:              merged,
		SchemaEvolutionPolicy: SchemaEvolutionAddColumns,
		CreatedBy:             actor,
	}
	if existingRec != nil {
		rec.ID = existingRec.ID
		rec.DisplayName = existingRec.DisplayName
		rec.Description = existingRec.Description
		rec.WarehouseLocation = existingRec.WarehouseLocation
		rec.DefaultBranch = existingRec.DefaultBranch
		rec.LastSnapshotID = existingRec.LastSnapshotID
		rec.LastRunID = existingRec.LastRunID
		rec.CreatedBy = existingRec.CreatedBy
	}
	if _, err := e.Datasets.UpsertDataset(ctx, rec); err != nil {
		return nil, fmt.Errorf("ensure dataset %q with inherited markings: %w", datasetName, err)
	}
	return merged, nil
}

// RunJob executes one Ontology ObjectType -> Iceberg Dataset materialization job.
func (e *MaterializationExecutor) RunJob(ctx context.Context, ont *spec.CompiledOntology, job *MaterializationJob, actor string) (*MaterializationRun, error) {
	if ont == nil || job == nil {
		return nil, errors.New("compiled ontology and materialization job are required")
	}
	ot := ont.ObjectTypes[job.ObjectType]
	if ot == nil {
		return nil, fmt.Errorf("object type %q not found in ontology %q", job.ObjectType, ont.APIName)
	}
	if ot.IsVirtual() {
		return nil, fmt.Errorf("object type %q is virtual and cannot be materialized from obj.*", job.ObjectType)
	}
	if e.Writer == nil {
		return nil, ErrRunnerUnavailable
	}

	now := e.nowUTC()
	run := MaterializationRun{
		ID:          "mrun_" + uuid.NewString()[:16],
		OrgID:       tenant.OrgFrom(ctx),
		JobID:       job.ID,
		Ontology:    ont.APIName,
		ObjectType:  job.ObjectType,
		DatasetName: job.DatasetName,
		Kind:        MaterializationKindMaterialize,
		Mode:        job.Mode,
		Status:      "RUNNING",
		TriggeredBy: actor,
		StartedAt:   now,
	}
	if e.Store != nil {
		if err := e.Store.InsertRun(ctx, run); err != nil {
			return nil, err
		}
	}

	fail := func(err error) (*MaterializationRun, error) {
		fin := e.nowUTC()
		run.Status = "FAILED"
		run.ErrorMessage = err.Error()
		run.FinishedAt = &fin
		if e.Store != nil {
			_ = e.Store.FinishRun(ctx, run)
			_ = e.Store.UpdateJobResult(ctx, ont.APIName, job.ID, 0, nil, 0, err.Error())
		}
		return &run, err
	}

	markings, err := e.ensureInheritedDataset(ctx, ont.APIName, job.DatasetName,
		fmt.Sprintf("%s Materialization", ot.APIName), actor, ot.Markings)
	if err != nil {
		return fail(err)
	}
	run.MarkingsInherited = markings

	var filterWhere *objstore.Where
	if len(job.FilterJSON) > 0 {
		raw, _ := json.Marshal(job.FilterJSON)
		var w objstore.Where
		if err := json.Unmarshal(raw, &w); err != nil {
			return fail(fmt.Errorf("invalid filterJson: %w", err))
		}
		filterWhere = &w
	}

	var since *time.Time
	includeDeleted := false
	writeMode := "OVERWRITE"
	if job.Mode == MaterializationModeIncremental {
		writeMode = "APPEND"
		since = job.LastCursorTS
		includeDeleted = since != nil // emit tombstones on incremental runs
	}

	cols, rows, maxTS, err := e.readObjectRows(ctx, ot, readObjectOpts{
		includeSensitive:  job.IncludeSensitive,
		includeSystemCols: job.IncludeSystemCols,
		includeDeleted:    includeDeleted,
		updatedAfter:      since,
		filter:            filterWhere,
	})
	if err != nil {
		return fail(err)
	}

	var snapID int64
	if len(rows) > 0 {
		writeRes, err := e.Writer.WriteDatasetRows(ctx, RunnerDatasetWriteRequest{
			OrgID:           tenant.OrgFrom(ctx),
			Ontology:        ont.APIName,
			Namespace:       CatalogNamespaceFor(tenant.OrgFrom(ctx), ont.APIName),
			Dataset:         job.DatasetName,
			Branch:          "main",
			Mode:            writeMode,
			SchemaEvolution: SchemaEvolutionAddColumns,
			RunID:           run.ID,
			Columns:         cols,
			ColumnTypes:     datasetColumnTypes(ot, cols),
			Rows:            rows,
		})
		if err != nil {
			return fail(err)
		}
		if writeRes == nil || int64(writeRes.SnapshotID) <= 0 {
			return fail(errors.New("iceberg write returned invalid snapshotId <= 0"))
		}
		if writeRes.WrittenRows != int64(len(rows)) {
			return fail(fmt.Errorf("iceberg write row count mismatch: committed %d != exported %d", writeRes.WrittenRows, len(rows)))
		}
		snapID = int64(writeRes.SnapshotID)
		if e.Datasets != nil {
			_ = e.Datasets.UpdateDatasetSnapshot(ctx, ont.APIName, job.DatasetName, snapID, run.ID)
			NoteBranchSnapshot(ctx, e.Datasets, ont.APIName, job.DatasetName, "main", snapID)
		}
		if e.OnDatasetSnapshot != nil && snapID > 0 {
			e.OnDatasetSnapshot(ctx, ont.APIName, job.DatasetName, snapID)
		}
	}

	fin := e.nowUTC()
	run.SnapshotID = SnapshotID(snapID)
	run.ExportedRows = int64(len(rows))
	run.Status = "SUCCEEDED"
	run.FinishedAt = &fin
	if e.Store != nil {
		if err := e.Store.FinishRun(ctx, run); err != nil {
			return &run, err
		}
		if err := e.Store.UpdateJobResult(ctx, ont.APIName, job.ID, snapID, maxTS, int64(len(rows)), ""); err != nil {
			return &run, err
		}
	}
	return &run, nil
}

// RunTTLArchive executes declarative Object TTL Archiving & Pruning for an ObjectType:
//  1. Selects expired hot objects older than retention.ttlDays (and matching optional filterExpr).
//  2. Protects objects referenced by active non-deleted FK or M2M links (SkippedReferencedRows)
//     and objects touched by open Scenarios or pending Approval requests (SkippedActiveRows).
//  3. Materializes safe expired objects to retention.archiveDataset (inheriting ot.Markings).
//  4. Strictly verifies snapshotId > 0 AND writtenRows == len(safeRows) BEFORE pruning hot table.
//  5. Executes controlled SOFT_DELETE or HARD_DELETE + transactional edits.outbox tombstones.
func (e *MaterializationExecutor) RunTTLArchive(ctx context.Context, ont *spec.CompiledOntology, objectType, actor string) (*MaterializationRun, error) {
	if ont == nil {
		return nil, errors.New("compiled ontology is required")
	}
	ot := ont.ObjectTypes[objectType]
	if ot == nil {
		return nil, fmt.Errorf("object type %q not found in ontology %q", objectType, ont.APIName)
	}
	if ot.Retention == nil || ot.Retention.TTLDays <= 0 || strings.TrimSpace(ot.Retention.ArchiveDataset) == "" {
		return nil, fmt.Errorf("object type %q has no declarative retention TTL policy", objectType)
	}
	if e.Writer == nil {
		return nil, ErrRunnerUnavailable
	}

	retMode := strings.ToUpper(strings.TrimSpace(ot.Retention.Mode))
	if retMode == "" {
		retMode = "SOFT_DELETE"
	}
	now := e.nowUTC()
	cutoff := now.Add(-time.Duration(ot.Retention.TTLDays) * 24 * time.Hour)
	datasetName := strings.TrimSpace(ot.Retention.ArchiveDataset)

	run := MaterializationRun{
		ID:          "mrun_" + uuid.NewString()[:16],
		OrgID:       tenant.OrgFrom(ctx),
		Ontology:    ont.APIName,
		ObjectType:  objectType,
		DatasetName: datasetName,
		Kind:        MaterializationKindTTLArchive,
		Mode:        retMode,
		Status:      "RUNNING",
		TriggeredBy: actor,
		StartedAt:   now,
	}
	if e.Store != nil {
		if err := e.Store.InsertRun(ctx, run); err != nil {
			return nil, err
		}
	}

	fail := func(err error) (*MaterializationRun, error) {
		fin := e.nowUTC()
		run.Status = "FAILED"
		run.ErrorMessage = err.Error()
		run.FinishedAt = &fin
		if e.Store != nil {
			_ = e.Store.FinishRun(ctx, run)
		}
		return &run, err
	}

	markings, err := e.ensureInheritedDataset(ctx, ont.APIName, datasetName,
		fmt.Sprintf("%s TTL Cold Archive", ot.APIName), actor, ot.Markings)
	if err != nil {
		return fail(err)
	}
	run.MarkingsInherited = markings

	var filterWhere *objstore.Where
	if expr := strings.TrimSpace(ot.Retention.FilterExpr); expr != "" {
		if strings.HasPrefix(expr, "{") {
			var w objstore.Where
			if err := json.Unmarshal([]byte(expr), &w); err != nil {
				return fail(fmt.Errorf("invalid retention.filterExpr JSON: %w", err))
			}
			filterWhere = &w
		}
	}

	cols, candidates, _, err := e.readObjectRows(ctx, ot, readObjectOpts{
		includeSensitive:  true, // lossless cold archive governed by inherited CBAC Markings
		includeSystemCols: true,
		includeDeleted:    false,
		updatedBefore:     &cutoff,
		filter:            filterWhere,
	})
	if err != nil {
		return fail(err)
	}
	if len(candidates) == 0 {
		fin := e.nowUTC()
		run.Status = "SUCCEEDED"
		run.FinishedAt = &fin
		if e.Store != nil {
			_ = e.Store.FinishRun(ctx, run)
		}
		return &run, nil
	}

	candidatePKs := make([]string, 0, len(candidates))
	for _, row := range candidates {
		pk := fmt.Sprint(row[ot.PrimaryKey])
		if pk != "" && pk != "<nil>" {
			candidatePKs = append(candidatePKs, pk)
		}
	}

	referencedPKs, activePKs, err := e.findProtectedPKs(ctx, ont, ot, candidatePKs)
	if err != nil {
		return fail(err)
	}

	safeRows := make([]map[string]any, 0, len(candidates))
	safePKs := make([]string, 0, len(candidates))
	var skippedRef, skippedActive int64
	for _, row := range candidates {
		pk := fmt.Sprint(row[ot.PrimaryKey])
		if referencedPKs[pk] {
			skippedRef++
			continue
		}
		if activePKs[pk] {
			skippedActive++
			continue
		}
		safeRows = append(safeRows, row)
		safePKs = append(safePKs, pk)
	}
	run.SkippedReferencedRows = skippedRef
	run.SkippedActiveRows = skippedActive

	if len(safeRows) == 0 {
		fin := e.nowUTC()
		run.Status = "SUCCEEDED"
		run.FinishedAt = &fin
		if e.Store != nil {
			_ = e.Store.FinishRun(ctx, run)
		}
		return &run, nil
	}

	// Step 1: Write safe expired rows to Apache Iceberg cold archive FIRST.
	writeRes, err := e.Writer.WriteDatasetRows(ctx, RunnerDatasetWriteRequest{
		OrgID:           tenant.OrgFrom(ctx),
		Ontology:        ont.APIName,
		Namespace:       CatalogNamespaceFor(tenant.OrgFrom(ctx), ont.APIName),
		Dataset:         datasetName,
		Branch:          "main",
		Mode:            "APPEND",
		SchemaEvolution: SchemaEvolutionAddColumns,
		RunID:           run.ID,
		Columns:         cols,
		ColumnTypes:     datasetColumnTypes(ot, cols),
		Rows:            safeRows,
	})
	if err != nil {
		return fail(fmt.Errorf("archive to iceberg before prune failed (hot table untouched): %w", err))
	}
	// Step 2: STRICT VERIFY-BEFORE-PRUNE invariant (Q8).
	if writeRes == nil || int64(writeRes.SnapshotID) <= 0 {
		return fail(errors.New("iceberg archive verification failed: snapshotId <= 0 (hot table untouched)"))
	}
	if writeRes.WrittenRows != int64(len(safeRows)) {
		return fail(fmt.Errorf("iceberg archive verification failed: committed %d rows != expected %d (hot table untouched)",
			writeRes.WrittenRows, len(safeRows)))
	}
	snapID := int64(writeRes.SnapshotID)
	if e.Datasets != nil {
		_ = e.Datasets.UpdateDatasetSnapshot(ctx, ont.APIName, datasetName, snapID, run.ID)
		NoteBranchSnapshot(ctx, e.Datasets, ont.APIName, datasetName, "main", snapID)
	}

	// Step 3: Prune verified archived rows from hot obj.* table and emit edits.outbox tombstones.
	var pruned int64
	err = tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		tbl := quoteTableIdent(ot.TableName)
		pkCol := pgx.Identifier{objstore.ColumnName(ot.Properties[ot.PrimaryKey])}.Sanitize()
		var q string
		if retMode == "HARD_DELETE" {
			q = fmt.Sprintf(`DELETE FROM %s WHERE %s::text = ANY($1::text[]) AND NOT "_deleted" RETURNING %s::text`, tbl, pkCol, pkCol)
		} else {
			q = fmt.Sprintf(`UPDATE %s SET "_deleted" = true, "_version" = "_version" + 1, "_updated_at" = now() WHERE %s::text = ANY($1::text[]) AND NOT "_deleted" RETURNING %s::text`, tbl, pkCol, pkCol)
		}
		rows, qErr := tx.Query(ctx, q, safePKs)
		if qErr != nil {
			return qErr
		}
		var prunedPKs []string
		for rows.Next() {
			var pk string
			if err := rows.Scan(&pk); err != nil {
				rows.Close()
				return err
			}
			prunedPKs = append(prunedPKs, pk)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, pk := range prunedPKs {
			if err := objstore.EmitObjectEdited(ctx, tx, ot.APIName, pk, objstore.ObjectEditedPayload{
				Ontology:        ont.APIName,
				Source:          "TTL_ARCHIVE",
				Op:              objstore.OpDelete,
				OntologyVersion: ont.Version,
			}); err != nil {
				return err
			}
		}
		pruned = int64(len(prunedPKs))
		return nil
	})
	if err != nil {
		return fail(fmt.Errorf("hot table prune after archive snapshot %d failed: %w", snapID, err))
	}

	fin := e.nowUTC()
	run.SnapshotID = SnapshotID(snapID)
	run.ExportedRows = int64(len(safeRows))
	run.PrunedRows = pruned
	run.Status = "SUCCEEDED"
	run.FinishedAt = &fin
	if e.Store != nil {
		if err := e.Store.FinishRun(ctx, run); err != nil {
			return &run, err
		}
	}
	return &run, nil
}

type readObjectOpts struct {
	includeSensitive  bool
	includeSystemCols bool
	includeDeleted    bool
	updatedAfter      *time.Time
	updatedBefore     *time.Time
	filter            *objstore.Where
}

// datasetColumnTypes returns the types that columns of an object type have in a dataset, where this is not text.
// All numbers of a JSON request arrive as double at pipeline-runner, so columns of integers have that type as well.
func datasetColumnTypes(ot *spec.ObjectType, cols []string) map[string]string {
	types := map[string]string{}
	for _, col := range cols {
		p := ot.Properties[col]
		if p == nil {
			continue
		}
		switch p.Type.Base {
		case spec.TInteger, spec.TLong, spec.TDouble:
			types[col] = "double"
		case spec.TBoolean:
			types[col] = "boolean"
		}
	}
	return types
}

func (e *MaterializationExecutor) readObjectRows(ctx context.Context, ot *spec.ObjectType, opts readObjectOpts) ([]string, []map[string]any, *time.Time, error) {
	type colSpec struct {
		propName string
		expr     string
		base     spec.BaseType
		keepOut  bool
	}
	var selectSpecs []colSpec
	outCols := []string{}
	for _, pname := range ot.PropertyOrder {
		prop := ot.Properties[pname]
		if prop == nil || !objstore.Stored(prop) {
			continue
		}
		keepOut := opts.includeSensitive || !IsSensitiveMaterializationProp(prop)
		// If filter references a sensitive property, still read it for EvalWhere, then omit from output.
		if !keepOut && opts.filter == nil {
			continue
		}
		col := pgx.Identifier{objstore.ColumnName(prop)}.Sanitize()
		expr := col
		switch prop.Type.Base {
		case spec.TGeoPoint, spec.TGeoShape:
			expr = fmt.Sprintf("ST_AsGeoJSON(%s::geometry)", col)
		case spec.TUUID, spec.TDecimal, spec.TDate:
			expr = col + "::text"
		case spec.TArray, spec.TStruct:
			expr = col + "::text"
		}
		selectSpecs = append(selectSpecs, colSpec{propName: pname, expr: expr, base: prop.Type.Base, keepOut: keepOut})
		if keepOut {
			outCols = append(outCols, pname)
		}
	}
	if opts.includeSystemCols {
		outCols = append(outCols, "_version", "_updated_at", "_deleted", "_markings")
	}

	selectExprs := make([]string, 0, len(selectSpecs)+4)
	for _, s := range selectSpecs {
		selectExprs = append(selectExprs, s.expr)
	}
	selectExprs = append(selectExprs, `"_version"`, `"_updated_at"`, `"_deleted"`, `COALESCE("_markings", ARRAY[]::text[])`)

	var conds []string
	var args []any
	if !opts.includeDeleted {
		conds = append(conds, `NOT "_deleted"`)
	}
	if opts.updatedAfter != nil {
		args = append(args, opts.updatedAfter.UTC())
		conds = append(conds, fmt.Sprintf(`"_updated_at" > $%d`, len(args)))
	}
	if opts.updatedBefore != nil {
		args = append(args, opts.updatedBefore.UTC())
		conds = append(conds, fmt.Sprintf(`"_updated_at" < $%d`, len(args)))
	}
	whereSQL := "TRUE"
	if len(conds) > 0 {
		whereSQL = strings.Join(conds, " AND ")
	}
	pkCol := pgx.Identifier{objstore.ColumnName(ot.Properties[ot.PrimaryKey])}.Sanitize()
	q := fmt.Sprintf(`SELECT %s FROM %s WHERE %s ORDER BY "_updated_at" ASC, %s::text ASC`,
		strings.Join(selectExprs, ", "), quoteTableIdent(ot.TableName), whereSQL, pkCol)

	var outRows []map[string]any
	var maxTS *time.Time
	err := tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			vals := make([]any, len(selectSpecs))
			dest := make([]any, 0, len(selectSpecs)+4)
			for i := range vals {
				dest = append(dest, &vals[i])
			}
			var version int64
			var updatedAt time.Time
			var deleted bool
			var markings []string
			dest = append(dest, &version, &updatedAt, &deleted, &markings)
			if err := rows.Scan(dest...); err != nil {
				return err
			}

			evalProps := make(map[string]any, len(selectSpecs))
			outRow := make(map[string]any, len(outCols))
			for i, cs := range selectSpecs {
				v := vals[i]
				if cs.base == spec.TGeoPoint && v != nil {
					if s, ok := v.(string); ok {
						if gp, gerr := objstore.ParseGeoPointValue(s); gerr == nil {
							evalProps[cs.propName] = map[string]any{"lat": gp.Lat, "lon": gp.Lon}
						}
					}
				} else if cs.base == spec.TGeoShape && v != nil {
					if s, ok := v.(string); ok {
						if gs, gerr := objstore.ParseGeoShapeValue(s); gerr == nil {
							evalProps[cs.propName] = gs.ToMap()
						}
					}
				} else if (cs.base == spec.TArray || cs.base == spec.TStruct) && v != nil {
					if s, ok := v.(string); ok {
						var decoded any
						if json.Unmarshal([]byte(s), &decoded) == nil {
							evalProps[cs.propName] = decoded
						}
					}
				} else {
					evalProps[cs.propName] = v
				}
				if cs.keepOut {
					// Keep JSON/GeoJSON strings tabular for Iceberg Arrow encoding.
					if t, ok := v.(time.Time); ok {
						outRow[cs.propName] = t.UTC().Format(time.RFC3339Nano)
					} else {
						outRow[cs.propName] = v
					}
				}
			}

			if opts.filter != nil {
				ok, err := objstore.EvalWhere(ot, evalProps, opts.filter)
				if err != nil {
					return fmt.Errorf("evaluate materialization filter: %w", err)
				}
				if !ok {
					continue
				}
			}
			if opts.includeSystemCols {
				outRow["_version"] = version
				outRow["_updated_at"] = updatedAt.UTC().Format(time.RFC3339Nano)
				outRow["_deleted"] = deleted
				outRow["_markings"] = strings.Join(markings, ",")
			}
			tsUTC := updatedAt.UTC()
			if maxTS == nil || tsUTC.After(*maxTS) {
				tCopy := tsUTC
				maxTS = &tCopy
			}
			outRows = append(outRows, outRow)
		}
		return rows.Err()
	})
	return outCols, outRows, maxTS, err
}

// findProtectedPKs identifies candidate PKs that MUST NOT be pruned because they are either:
//  1. Referenced by an active (non-deleted) FK or M2M link in the ontology, OR
//  2. Touched by an active CoW Scenario overlay or a pending Action Approval request.
func (e *MaterializationExecutor) findProtectedPKs(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, pks []string) (referenced, active map[string]bool, err error) {
	referenced = map[string]bool{}
	active = map[string]bool{}
	if len(pks) == 0 {
		return referenced, active, nil
	}
	err = tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) error {
		// 1. Check all LinkTypes touching ot (incoming FK links & M2M join tables).
		for _, lt := range ont.LinkTypes {
			if lt == nil {
				continue
			}
			if lt.JoinTable != nil {
				tbl := quoteTableIdent(objstore.LinkTableName(lt))
				if lt.From.ObjectType == ot.APIName {
					if err := collectMatchedText(ctx, tx, fmt.Sprintf(`SELECT DISTINCT "from_pk" FROM %s WHERE NOT "_deleted" AND "from_pk" = ANY($1::text[])`, tbl), pks, referenced); err != nil {
						return err
					}
				}
				if lt.To.ObjectType == ot.APIName {
					if err := collectMatchedText(ctx, tx, fmt.Sprintf(`SELECT DISTINCT "to_pk" FROM %s WHERE NOT "_deleted" AND "to_pk" = ANY($1::text[])`, tbl), pks, referenced); err != nil {
						return err
					}
				}
			} else if lt.ForeignKey != nil {
				// Find which side holds the FK referencing ot.
				holderType := lt.From.ObjectType
				targetType := lt.To.ObjectType
				if lt.ForeignKey.On == lt.To.ObjectType {
					holderType, targetType = lt.To.ObjectType, lt.From.ObjectType
				}
				if targetType == ot.APIName {
					holderOT := ont.ObjectTypes[holderType]
					if holderOT != nil && !holderOT.IsVirtual() {
						if fkProp := holderOT.Properties[lt.ForeignKey.Property]; fkProp != nil && objstore.Stored(fkProp) {
							fkCol := pgx.Identifier{objstore.ColumnName(fkProp)}.Sanitize()
							q := fmt.Sprintf(`SELECT DISTINCT %s::text FROM %s WHERE NOT "_deleted" AND %s::text = ANY($1::text[])`,
								fkCol, quoteTableIdent(holderOT.TableName), fkCol)
							if err := collectMatchedText(ctx, tx, q, pks, referenced); err != nil {
								return err
							}
						}
					}
				}
			}
		}

		// 2. Check open/pending CoW Scenarios touching any candidate PK.
		if err := collectMatchedText(ctx, tx, `
SELECT DISTINCT o.object_pk
FROM edits.scenario_object_overlay o
JOIN edits.scenario s ON s.scenario_id = o.scenario_id
WHERE s.ontology = $1
  AND s.status IN ('OPEN', 'PENDING_APPROVAL', 'SCHEMA_OUTDATED')
  AND o.object_type = $2
  AND o.object_pk = ANY($3::text[])`, []any{ont.APIName, ot.APIName, pks}, active); err != nil {
			return err
		}

		// 3. Check pending Approval Requests referencing any candidate PK in baseline_versions ("ObjectType:PK").
		keys := make([]string, len(pks))
		for i, pk := range pks {
			keys[i] = ot.APIName + ":" + pk
		}
		rows, qErr := tx.Query(ctx, `
SELECT DISTINCT k
FROM edits.approval_request r,
     LATERAL jsonb_object_keys(r.baseline_versions) AS k
WHERE r.ontology = $1
  AND r.status = 'PENDING_APPROVAL'
  AND k = ANY($2::text[])`, ont.APIName, keys)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		prefix := ot.APIName + ":"
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			active[strings.TrimPrefix(k, prefix)] = true
		}
		return rows.Err()
	})
	return referenced, active, err
}

func collectMatchedText(ctx context.Context, tx pgx.Tx, query string, arg any, dst map[string]bool) error {
	var args []any
	if list, ok := arg.([]any); ok {
		args = list
	} else {
		args = []any{arg}
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var val string
		if err := rows.Scan(&val); err != nil {
			return err
		}
		dst[val] = true
	}
	return rows.Err()
}

func quoteTableIdent(name string) string {
	if s, t, ok := strings.Cut(name, "."); ok {
		return pgx.Identifier{s, t}.Sanitize()
	}
	return pgx.Identifier{name}.Sanitize()
}
