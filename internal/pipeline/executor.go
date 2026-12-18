package pipeline

import (
	"context"
	"encoding/json"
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

// Executor compiles Pipeline Builder DAGs, executes read-only CTE queries, evaluates Data Quality
// Expectations, persists Quarantine rows, and materializes valid rows into Ontology object tables.
type Executor struct {
	Pool       *pgxpool.Pool
	Store      Store
	Objects    *objstore.Store
	RefChecker RefExistenceChecker
}

// NewExecutor creates a Pipeline Builder executor backed by PostgreSQL & objstore.
func NewExecutor(pool *pgxpool.Pool, store Store) *Executor {
	var objs *objstore.Store
	if pool != nil {
		objs = objstore.New(pool)
	}
	return &Executor{Pool: pool, Store: store, Objects: objs}
}

// Preview compiles and runs the pipeline inside a strictly read-only transaction (no target writes, no watermark mutation).
func (e *Executor) Preview(ctx context.Context, ont *spec.CompiledOntology, def *PipelineDefinition, limit int) (*PreviewResult, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	start := time.Now()
	dag, err := ValidateAndSortDAG(def, ont)
	if err != nil {
		return nil, err
	}
	compiled, err := CompileCTE(dag, ont, def.WatermarkValue)
	if err != nil {
		return nil, err
	}
	rows, cols, err := e.queryCTE(ctx, compiled.SQL, compiled.Args, 500)
	if err != nil {
		return nil, fmt.Errorf("execute read-only pipeline CTE: %w", err)
	}
	qo, err := EvaluateExpectations(ctx, dag, rows, "preview", e.refChecker(ont))
	if err != nil {
		return nil, err
	}

	previewRows := qo.ValidRows
	if len(previewRows) > limit {
		previewRows = previewRows[:limit]
	}
	qSample := qo.QuarantineRows
	if len(qSample) > limit {
		qSample = qSample[:limit]
	}
	metrics := buildNodeMetrics(dag, len(rows), len(qo.ValidRows), qo.NodeMetrics, int(time.Since(start).Milliseconds()))
	wmAfter := computeMaxWatermark(rows, def.WatermarkColumn, def.WatermarkValue)

	return &PreviewResult{
		PipelineID:      def.ID,
		PipelineName:    def.APIName,
		CompiledSQL:     compiled.SQL,
		Columns:         cols,
		PreviewRows:     previewRows,
		QuarantineRows:  qSample,
		NodeMetrics:     metrics,
		QualityReport:   qo.Report,
		WatermarkBefore: def.WatermarkValue,
		WatermarkAfter:  wmAfter,
		DurationMs:      int(time.Since(start).Milliseconds()),
	}, nil
}

// Run executes the pipeline end-to-end: compiles read-only CTE, evaluates Data Quality Expectations,
// blocks on FAIL rules, isolates QUARANTINE rows, materializes valid rows into the target ObjectType,
// advances incremental Watermark, and persists the PipelineRun telemetry record.
func (e *Executor) Run(ctx context.Context, ont *spec.CompiledOntology, def *PipelineDefinition, actor string) (*PipelineRun, error) {
	started := time.Now().UTC()
	runID := "prun_" + uuid.NewString()[:16]
	dag, err := ValidateAndSortDAG(def, ont)
	if err != nil {
		return nil, err
	}
	compiled, err := CompileCTE(dag, ont, def.WatermarkValue)
	if err != nil {
		return nil, err
	}
	targetOT := def.TargetObjectType
	if dag.OutputNode != nil && dag.OutputNode.Config.TargetObjectType != "" {
		targetOT = dag.OutputNode.Config.TargetObjectType
	}

	rows, _, err := e.queryCTE(ctx, compiled.SQL, compiled.Args, 10000)
	if err != nil {
		now := time.Now().UTC()
		failedRun := PipelineRun{
			ID:               runID,
			PipelineID:       def.ID,
			Ontology:         def.Ontology,
			PipelineName:     def.APIName,
			Mode:             "RUN",
			Status:           "FAILED",
			TargetObjectType: targetOT,
			CompiledSQL:      compiled.SQL,
			WatermarkBefore:  def.WatermarkValue,
			WatermarkAfter:   def.WatermarkValue,
			ErrorMessage:     err.Error(),
			TriggeredBy:      actor,
			DurationMs:       int(time.Since(started).Milliseconds()),
			StartedAt:        started,
			FinishedAt:       &now,
		}
		if e.Store != nil {
			_ = e.Store.InsertRun(ctx, failedRun)
		}
		return &failedRun, err
	}

	qo, err := EvaluateExpectations(ctx, dag, rows, runID, e.refChecker(ont))
	if err != nil {
		return nil, err
	}

	// Persist quarantined/blocking rows regardless so operators can inspect and repair them.
	if e.Store != nil && len(qo.QuarantineRows) > 0 {
		if qerr := e.Store.InsertQuarantineRows(ctx, qo.QuarantineRows); qerr != nil {
			return nil, fmt.Errorf("persist quarantine rows: %w", qerr)
		}
	}

	metrics := buildNodeMetrics(dag, len(rows), len(qo.ValidRows), qo.NodeMetrics, int(time.Since(started).Milliseconds()))
	if qo.Report.Blocked {
		now := time.Now().UTC()
		blockedRun := PipelineRun{
			ID:               runID,
			PipelineID:       def.ID,
			Ontology:         def.Ontology,
			PipelineName:     def.APIName,
			Mode:             "RUN",
			Status:           "BLOCKED_BY_QUALITY",
			TargetObjectType: targetOT,
			InputRows:        len(rows),
			OutputRows:       0,
			WarningRows:      qo.Report.WarningRows,
			QuarantinedRows:  len(qo.QuarantineRows),
			CompiledSQL:      compiled.SQL,
			NodeMetrics:      metrics,
			QualityReport:    qo.Report,
			WatermarkBefore:  def.WatermarkValue,
			WatermarkAfter:   def.WatermarkValue,
			ErrorMessage:     fmt.Sprintf("blocked by %d FAIL quality violation(s); zero rows materialized", qo.Report.BlockingErrors),
			TriggeredBy:      actor,
			DurationMs:       int(time.Since(started).Milliseconds()),
			StartedAt:        started,
			FinishedAt:       &now,
		}
		if e.Store != nil {
			if err := e.Store.InsertRun(ctx, blockedRun); err != nil {
				return nil, err
			}
		}
		return &blockedRun, nil
	}

	inserted, updated, matErr := e.materializeRows(ctx, ont, dag, targetOT, qo.ValidRows, actor)
	if matErr != nil {
		now := time.Now().UTC()
		failedRun := PipelineRun{
			ID:               runID,
			PipelineID:       def.ID,
			Ontology:         def.Ontology,
			PipelineName:     def.APIName,
			Mode:             "RUN",
			Status:           "FAILED",
			TargetObjectType: targetOT,
			InputRows:        len(rows),
			OutputRows:       len(qo.ValidRows),
			WarningRows:      qo.Report.WarningRows,
			QuarantinedRows:  len(qo.QuarantineRows),
			CompiledSQL:      compiled.SQL,
			NodeMetrics:      metrics,
			QualityReport:    qo.Report,
			WatermarkBefore:  def.WatermarkValue,
			WatermarkAfter:   def.WatermarkValue,
			ErrorMessage:     matErr.Error(),
			TriggeredBy:      actor,
			DurationMs:       int(time.Since(started).Milliseconds()),
			StartedAt:        started,
			FinishedAt:       &now,
		}
		if e.Store != nil {
			_ = e.Store.InsertRun(ctx, failedRun)
		}
		return &failedRun, matErr
	}

	wmAfter := computeMaxWatermark(qo.ValidRows, def.WatermarkColumn, def.WatermarkValue)
	if e.Store != nil && wmAfter != "" && wmAfter != def.WatermarkValue {
		_ = e.Store.UpdateWatermark(ctx, def.ID, wmAfter)
	}

	now := time.Now().UTC()
	okRun := PipelineRun{
		ID:               runID,
		PipelineID:       def.ID,
		Ontology:         def.Ontology,
		PipelineName:     def.APIName,
		Mode:             "RUN",
		Status:           "SUCCEEDED",
		TargetObjectType: targetOT,
		InputRows:        len(rows),
		OutputRows:       len(qo.ValidRows),
		InsertedRows:     inserted,
		UpdatedRows:      updated,
		WarningRows:      qo.Report.WarningRows,
		QuarantinedRows:  len(qo.QuarantineRows),
		CompiledSQL:      compiled.SQL,
		NodeMetrics:      metrics,
		QualityReport:    qo.Report,
		WatermarkBefore:  def.WatermarkValue,
		WatermarkAfter:   wmAfter,
		TriggeredBy:      actor,
		DurationMs:       int(time.Since(started).Milliseconds()),
		StartedAt:        started,
		FinishedAt:       &now,
	}
	if e.Store != nil {
		if err := e.Store.InsertRun(ctx, okRun); err != nil {
			return nil, err
		}
	}
	return &okRun, nil
}

// ReplayQuarantineRow patches a quarantined record, re-checks it against the pipeline's EXPECTATIONS
// rules (refusing to bypass quality gates), materializes it into targetObjectType, and marks it REPLAYED.
func (e *Executor) ReplayQuarantineRow(
	ctx context.Context,
	ont *spec.CompiledOntology,
	ontology, rowID string,
	patchedPayload map[string]any,
	actor string,
) (*QuarantineRow, error) {
	if e.Store == nil {
		return nil, fmt.Errorf("pipeline store not configured")
	}
	qr, err := e.Store.GetQuarantineRow(ctx, ontology, rowID)
	if err != nil {
		return nil, err
	}
	merged := cloneRow(qr.RowPayload)
	for k, v := range patchedPayload {
		merged[k] = v
	}

	def, err := e.Store.GetDefinition(ctx, ontology, qr.PipelineID)
	if err != nil {
		return nil, fmt.Errorf("load owning pipeline %q: %w", qr.PipelineID, err)
	}
	dag, err := ValidateAndSortDAG(def, ont)
	if err != nil {
		return nil, err
	}
	qo, err := EvaluateExpectations(ctx, dag, []map[string]any{merged}, "replay-"+rowID, e.refChecker(ont))
	if err != nil {
		return nil, err
	}
	if qo.Report.Blocked || len(qo.ValidRows) == 0 {
		reason := "patched row still violates pipeline expectations"
		if len(qo.QuarantineRows) > 0 {
			reason = qo.QuarantineRows[0].FailureReason
		}
		return nil, fmt.Errorf("QUALITY_GATE_FAILED: %s", reason)
	}

	targetOT := qr.TargetObjectType
	if targetOT == "" && dag.OutputNode != nil {
		targetOT = dag.OutputNode.Config.TargetObjectType
	}
	if _, _, err := e.materializeRows(ctx, ont, dag, targetOT, qo.ValidRows, actor); err != nil {
		return nil, err
	}
	return e.Store.UpdateQuarantineStatus(ctx, rowID, "REPLAYED", actor, merged)
}

func (e *Executor) queryCTE(ctx context.Context, sqlStr string, args []any, maxRows int) ([]map[string]any, []string, error) {
	if e.Pool == nil {
		return []map[string]any{}, []string{}, nil
	}
	limited := fmt.Sprintf("SELECT * FROM (%s) AS _pipe_out LIMIT %d", sqlStr, maxRows)
	out := []map[string]any{}
	var cols []string
	err := tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, limited, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		fds := rows.FieldDescriptions()
		cols = make([]string, len(fds))
		for i, fd := range fds {
			cols[i] = string(fd.Name)
		}
		for rows.Next() {
			vals, err := rows.Values()
			if err != nil {
				return err
			}
			m := make(map[string]any, len(cols))
			for i, col := range cols {
				m[col] = normalizeDBValue(vals[i])
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, cols, err
}

func normalizeDBValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case time.Time:
		return x.UTC().Format(time.RFC3339)
	case []byte:
		return string(x)
	default:
		// Ensure JSON-safe scalar/structured conversion (e.g. pgtype.Numeric).
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		var clean any
		if json.Unmarshal(b, &clean) == nil {
			return clean
		}
		return fmt.Sprint(x)
	}
}

func (e *Executor) refChecker(ont *spec.CompiledOntology) RefExistenceChecker {
	if e.RefChecker != nil {
		return e.RefChecker
	}
	if e.Objects == nil || ont == nil {
		return nil
	}
	return func(ctx context.Context, objectType string, pks []string) (map[string]bool, error) {
		refs := make([]objstore.ObjectRef, 0, len(pks))
		for _, pk := range pks {
			refs = append(refs, objstore.ObjectRef{Type: objectType, PK: pk})
		}
		got, err := e.Objects.GetMany(ctx, ont, refs)
		if err != nil {
			return nil, err
		}
		exists := make(map[string]bool, len(got))
		for ref, obj := range got {
			if obj != nil && !obj.Deleted {
				exists[ref.PK] = true
			}
		}
		return exists, nil
	}
}

func (e *Executor) materializeRows(
	ctx context.Context,
	ont *spec.CompiledOntology,
	dag *CompiledDAG,
	targetOT string,
	rows []map[string]any,
	actor string,
) (inserted int, updated int, err error) {
	if targetOT == "" || len(rows) == 0 || e.Pool == nil || e.Objects == nil || ont == nil {
		return 0, 0, nil
	}
	ot := ont.ObjectTypes[targetOT]
	if ot == nil {
		return 0, 0, fmt.Errorf("target objectType %q not found in ontology %q", targetOT, ont.APIName)
	}
	var pkField string
	var mapping map[string]string
	if dag.OutputNode != nil {
		pkField = dag.OutputNode.Config.PKField
		mapping = dag.OutputNode.Config.ColumnMapping
	}
	if pkField == "" {
		pkField = ot.PrimaryKey
	}

	now := time.Now().UTC()
	sourceRows := make([]objstore.SourceRow, 0, len(rows))
	for _, r := range rows {
		mapped := map[string]any{}
		if len(mapping) > 0 {
			for srcCol, dstProp := range mapping {
				if v, ok := r[srcCol]; ok && ot.Properties[dstProp] != nil {
					mapped[dstProp] = coercePropValue(ot.Properties[dstProp], v)
				}
			}
		} else {
			for k, v := range r {
				if ot.Properties[k] != nil && objstore.Stored(ot.Properties[k]) {
					mapped[k] = coercePropValue(ot.Properties[k], v)
				}
			}
		}
		pk := nonEmptyStr(r[pkField])
		if pk == "" {
			pk = nonEmptyStr(mapped[ot.PrimaryKey])
		}
		if pk == "" {
			continue
		}
		mapped[ot.PrimaryKey] = coercePropValue(ot.Properties[ot.PrimaryKey], pk)
		sourceRows = append(sourceRows, objstore.SourceRow{PK: pk, Props: mapped, TS: now})
	}
	if len(sourceRows) == 0 {
		return 0, 0, nil
	}

	err = pgx.BeginFunc(ctx, e.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		if ot.Datasource != nil {
			st, uerr := e.Objects.UpsertFromSourceWith(ctx, tx, ont, targetOT, sourceRows, objstore.SyncOptions{EmitOutbox: true})
			if uerr != nil {
				return uerr
			}
			inserted = st.Inserted
			updated = st.Updated
			return nil
		}
		// Fallback for action-only ObjectTypes without a datasource block: use objstore.ApplyEdits.
		refs := make([]objstore.ObjectRef, len(sourceRows))
		for i, sr := range sourceRows {
			refs[i] = objstore.ObjectRef{Type: targetOT, PK: sr.PK}
		}
		existing, gerr := objstore.New(tx).GetMany(ctx, ont, refs)
		if gerr != nil {
			return gerr
		}
		edits := make([]objstore.Edit, 0, len(sourceRows))
		for _, sr := range sourceRows {
			ref := objstore.ObjectRef{Type: targetOT, PK: sr.PK}
			if cur := existing[ref]; cur != nil && !cur.Deleted {
				edits = append(edits, objstore.Edit{Op: objstore.OpModify, Ref: ref, Changes: sr.Props})
				updated++
			} else {
				edits = append(edits, objstore.Edit{Op: objstore.OpCreate, Ref: ref, Changes: sr.Props})
				inserted++
			}
		}
		if _, aerr := e.Objects.ApplyEdits(ctx, tx, ont, edits); aerr != nil {
			return aerr
		}
		for _, sr := range sourceRows {
			_ = objstore.RecordObjectSnapshot(ctx, tx, objstore.ObjectSnapshot{
				Ontology:   ont.APIName,
				ObjectType: targetOT,
				PK:         sr.PK,
				Op:         "SYNC",
				Source:     "PIPELINE",
				Actor:      actor,
				AfterProps: sr.Props,
			})
		}
		return nil
	})
	return inserted, updated, err
}

func coercePropValue(p *spec.Property, v any) any {
	if p == nil || v == nil {
		return v
	}
	s := nonEmptyStr(v)
	switch p.Type.Base {
	case spec.TInteger, spec.TLong:
		if f, ok := toFloat(v); ok {
			return int64(f)
		}
	case spec.TDouble:
		if f, ok := toFloat(v); ok {
			return f
		}
	case spec.TBoolean:
		switch strings.ToLower(s) {
		case "true", "1", "yes":
			return true
		case "false", "0", "no":
			return false
		}
	}
	return v
}

func buildNodeMetrics(dag *CompiledDAG, inputRows, validRows int, expMetrics map[string]NodeMetric, totalMs int) []NodeMetric {
	out := make([]NodeMetric, 0, len(dag.Order))
	for _, n := range dag.Order {
		if m, ok := expMetrics[n.ID]; ok {
			out = append(out, m)
			continue
		}
		outRows := inputRows
		if n.Kind == NodeOutput {
			outRows = validRows
		}
		out = append(out, NodeMetric{
			NodeID:     n.ID,
			Kind:       n.Kind,
			Label:      n.Label,
			InputRows:  inputRows,
			OutputRows: outRows,
			DurationMs: totalMs / maxInt(1, len(dag.Order)),
			Status:     "OK",
		})
	}
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func computeMaxWatermark(rows []map[string]any, col, prev string) string {
	col = strings.TrimSpace(col)
	if col == "" || len(rows) == 0 {
		return prev
	}
	vals := make([]string, 0, len(rows))
	for _, r := range rows {
		if s := nonEmptyStr(r[col]); s != "" {
			vals = append(vals, s)
		}
	}
	if len(vals) == 0 {
		return prev
	}
	sort.Strings(vals)
	best := vals[len(vals)-1]
	if prev != "" && best < prev {
		return prev
	}
	return best
}
