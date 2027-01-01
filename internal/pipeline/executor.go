package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ConnectorResolver resolves least-privilege decrypted credentials for a connector referenced by a pipeline.
type ConnectorResolver func(ctx context.Context, ont *spec.CompiledOntology, connectorName string) (RunnerConnectorSecret, error)

// PythonTargetResolver resolves the HTTP base URL and auth token for a registered Python function runtime.
type PythonTargetResolver func(ctx context.Context, ontology, runtimeName string) (RunnerPythonTarget, error)

// Executor compiles Pipeline Builder DAGs, dispatches execution to the standalone DuckDB/Iceberg
// pipeline-runner service, evaluates Data Quality Expectations, persists Quarantine rows, and
// materializes valid rows into Ontology object tables.
type Executor struct {
	Pool              *pgxpool.Pool
	Store             Store
	Datasets          DatasetStore
	Objects           *objstore.Store
	RefChecker        RefExistenceChecker
	Runner            *RunnerClient
	RequireRunner     bool // true in production services (oms, automate-service): refuses silent PG fallback
	Connectors        ConnectorResolver
	PythonTargets     PythonTargetResolver
	AgentBaseURL      string // agent-service base URL (ONTO_AGENT_URL) for AIP_LOGIC batch nodes
	AgentServiceToken string // optional fallback bearer token for scheduled/background pipeline runs
	CallbackBaseURL   string // OMS base URL reachable by pipeline-runner for /internal/pipelines/runs/{id}/materialize
	CallbackToken     string
	OnDatasetSnapshot func(ctx context.Context, ontology, datasetName string, snapshotID int64)
}

// NewExecutor creates a Pipeline Builder executor backed by PostgreSQL & objstore.
func NewExecutor(pool *pgxpool.Pool, store Store) *Executor {
	var objs *objstore.Store
	var ds DatasetStore
	if pool != nil {
		objs = objstore.New(pool)
		ds = NewPGDatasetStore(pool)
	} else {
		ds = NewMemoryDatasetStore()
	}
	return &Executor{Pool: pool, Store: store, Datasets: ds, Objects: objs}
}

// fetchRows is how many rows a run holds in memory at once.
const fetchRows = 1000

// previewSourceRows is how many rows of the pipeline result a preview looks at.
const previewSourceRows = 500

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
	if e.Runner != nil {
		return e.previewViaRunner(ctx, ont, dag, limit)
	}
	if e.RequireRunner || dag.RequiresRunner() {
		return nil, ErrRunnerUnavailable
	}
	if err := CheckPlatformTables(ctx, def); err != nil {
		return nil, err
	}
	from := Watermark{Value: def.WatermarkValue}
	if from.Lookback, err = parseLookback(def.WatermarkLookback); err != nil {
		return nil, err
	}
	compiled, err := CompileCTE(dag, ont, from)
	if err != nil {
		return nil, err
	}
	out, err := newOutput(ont, dag)
	if err != nil {
		return nil, err
	}
	rows, cols, wmAfter := []map[string]any{}, []string{}, ""
	if e.Pool != nil {
		err = tenant.WithReadTx(ctx, e.Pool, func(tx pgx.Tx) error {
			// Like a run, a preview of the saved pipeline shows late rows.
			var rowsAt, lookback string
			err := tx.QueryRow(ctx, `SELECT watermark_rows_at, watermark_rows_lookback FROM pipeline.definition WHERE id = $1`,
				def.ID).Scan(&rowsAt, &lookback)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err := from.recorded(rowsAt, lookback); err != nil {
				return err
			}
			if compiled, err = CompileCTE(dag, ont, from); err != nil {
				return err
			}
			if err := from.Lookback.check(ctx, tx, compiled.sources); err != nil {
				return err
			}
			q, err := resultQuery(ctx, tx, compiled, def.WatermarkColumn, previewSourceRows)
			if err != nil {
				return err
			}
			cols = q.columns
			res, err := tx.Query(ctx, q.sql, append([]any{pgx.QueryExecModeDescribeExec}, q.args...)...)
			if err != nil {
				return err
			}
			b, err := collectRows(res)
			rows, wmAfter = b.rows, b.watermark
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("execute read-only pipeline CTE: %w", err)
		}
	}
	if wmAfter == "" {
		wmAfter = def.WatermarkValue
	}
	qo, err := newExpectations(dag, "preview", e.refChecker(e.Objects, ont), out).outcome(ctx, rows)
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

// Run executes the pipeline end to end over every row its sources have past the watermark. Rows, quarantine
// entries, watermark and run record commit in one transaction, so a run that fails leaves nothing behind but
// its FAILED record and the next one starts at the same watermark. Runs of one pipeline wait for each other.
func (e *Executor) Run(ctx context.Context, ont *spec.CompiledOntology, def *PipelineDefinition, actor string) (*PipelineRun, error) {
	return e.run(ctx, ont, def, actor, true)
}

// ErrRunning means that another run of the same pipeline is in progress.
var ErrRunning = errors.New("the pipeline is already running")

// TryRun is Run for a caller that comes back anyway: it returns ErrRunning instead of waiting for another run.
func (e *Executor) TryRun(ctx context.Context, ont *spec.CompiledOntology, def *PipelineDefinition, actor string) (*PipelineRun, error) {
	return e.run(ctx, ont, def, actor, false)
}

func (e *Executor) run(ctx context.Context, ont *spec.CompiledOntology, def *PipelineDefinition, actor string, wait bool) (*PipelineRun, error) {
	dag, err := ValidateAndSortDAG(def, ont)
	if err != nil {
		return nil, err
	}
	if e.Runner != nil {
		return e.startRunViaRunner(ctx, ont, dag, actor)
	}
	if e.RequireRunner || dag.RequiresRunner() {
		return nil, ErrRunnerUnavailable
	}
	if err := CheckPlatformTables(ctx, def); err != nil {
		return nil, err
	}
	out, err := newOutput(ont, dag)
	if err != nil {
		return nil, err
	}
	run := &PipelineRun{
		ID:               "prun_" + uuid.NewString()[:16],
		PipelineID:       def.ID,
		Ontology:         def.Ontology,
		PipelineName:     def.APIName,
		Mode:             "RUN",
		TargetObjectType: targetObjectType(dag),
		WatermarkBefore:  def.WatermarkValue,
		WatermarkAfter:   def.WatermarkValue,
		TriggeredBy:      actor,
		StartedAt:        time.Now().UTC(),
	}
	finish := func(status string) {
		now := time.Now().UTC()
		run.Status, run.FinishedAt = status, &now
		run.DurationMs = int(now.Sub(run.StartedAt).Milliseconds())
		metrics.CountPipelineRun(status, run.QuarantinedRows)
	}
	if e.Pool == nil { // no database to read from or write to
		finish("SUCCEEDED")
		if e.Store != nil {
			err = e.Store.InsertRun(ctx, *run)
		}
		return run, err
	}
	err = tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		if err := lockPipeline(ctx, tx, def.ID, wait); err != nil {
			return err
		}
		if err := e.runTx(ctx, tx, ont, dag, out, run); err != nil {
			return err
		}
		if run.QualityReport.Blocked {
			run.ErrorMessage = fmt.Sprintf("blocked by %d FAIL quality violation(s); zero rows materialized", run.QualityReport.BlockingErrors)
			finish("BLOCKED_BY_QUALITY")
		} else {
			finish("SUCCEEDED")
		}
		if out != nil && dag.OutputNode != nil {
			wm := dag.OutputNode.Config.WriteMode
			if wm == "" {
				wm = WriteModeUpsert
			}
			run.Outputs = []PipelineRunOutput{{
				ID:              "prout_" + uuid.NewString()[:16],
				OrgID:           tenant.OrgFrom(ctx),
				RunID:           run.ID,
				PipelineID:      run.PipelineID,
				Ontology:        run.Ontology,
				NodeID:          dag.OutputNode.ID,
				NodeLabel:       dag.OutputNode.Label,
				TargetKind:      TargetObjectType,
				TargetName:      out.ot.APIName,
				WriteMode:       wm,
				InputRows:       int64(run.InputRows),
				OutputRows:      int64(run.OutputRows),
				InsertedRows:    int64(run.InsertedRows),
				UpdatedRows:     int64(run.UpdatedRows),
				QuarantinedRows: int64(run.QuarantinedRows),
				Status:          run.Status,
				ErrorMessage:    run.ErrorMessage,
				DurationMs:      run.DurationMs,
				CreatedAt:       time.Now().UTC(),
			}}
		}
		return insertRun(ctx, tx, *run)
	})
	if errors.Is(err, ErrRunning) {
		return nil, err
	}
	if err != nil {
		run.InsertedRows, run.UpdatedRows = 0, 0
		run.WatermarkAfter = run.WatermarkBefore
		run.ErrorMessage = err.Error()
		finish("FAILED")
		if e.Store != nil {
			if rerr := e.Store.InsertRun(context.WithoutCancel(ctx), *run); rerr != nil {
				slog.ErrorContext(ctx, "pipeline: cannot record failed run", "pipeline", def.APIName, "err", rerr)
			}
		}
		return run, err
	}
	return run, nil
}

// lockPipeline holds back other runs of the pipeline until tx ends, so that each starts at the watermark the run
// before it stored.
func lockPipeline(ctx context.Context, tx pgx.Tx, id string, wait bool) error {
	key := "pipeline:" + tenant.OrgFrom(ctx) + ":" + id
	if wait {
		_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key)
		return err
	}
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`, key).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return ErrRunning
	}
	return nil
}

// runTx reads the pipeline result twice through one cursor: first to check the quality rules on all of it,
// then, unless a FAIL rule blocks the run, to write the accepted rows. Nothing is written before every row
// has passed the rules.
func (e *Executor) runTx(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, dag *CompiledDAG, out *output, run *PipelineRun) error {
	def := dag.Def
	var from Watermark
	var rowsAt, recordedLookback string
	err := tx.QueryRow(ctx, `SELECT watermark_value, watermark_rows_at, watermark_rows_lookback
FROM pipeline.definition WHERE id = $1`, def.ID).Scan(&from.Value, &rowsAt, &recordedLookback)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("pipeline %q: %w", def.ID, ErrNotFound)
	}
	if err != nil {
		return err
	}
	if from.Lookback, err = parseLookback(def.WatermarkLookback); err != nil {
		return err
	}
	if err := from.recorded(rowsAt, recordedLookback); err != nil {
		return err
	}
	run.WatermarkBefore, run.WatermarkAfter = from.Value, from.Value
	compiled, err := CompileCTE(dag, ont, from)
	if err != nil {
		return err
	}
	run.CompiledSQL = compiled.SQL
	if err := from.Lookback.check(ctx, tx, compiled.sources); err != nil {
		return err
	}
	q, err := resultQuery(ctx, tx, compiled, def.WatermarkColumn, 0)
	if err != nil {
		return err
	}
	// The cursor shows the data as it is now, also when the pipeline writes to a table it reads from.
	if _, err := tx.Exec(ctx, "DECLARE pipeline_rows SCROLL CURSOR FOR "+q.sql,
		append([]any{pgx.QueryExecModeDescribeExec}, q.args...)...); err != nil {
		return from.Lookback.fitsError(err)
	}

	rules := newExpectations(dag, run.ID, e.refChecker(objstore.New(tx), ont), out)
	var rejected bitmap
	var atWatermark [][][16]byte
	err = eachBatch(ctx, tx, func(first int, b rowBatch) error {
		rows := b.rows
		if b.atWatermark != nil {
			atWatermark = b.atWatermark
		}
		valid, quarantined, err := rules.evaluate(ctx, rows)
		if err != nil {
			return err
		}
		run.InputRows += len(rows)
		run.QuarantinedRows += len(quarantined)
		if b.watermark != "" {
			run.WatermarkAfter = b.watermark
		}
		next := 0
		for i := range rows {
			if next < len(valid) && valid[next] == i {
				next++
			} else {
				rejected.set(first + i)
			}
		}
		if err := insertQuarantineRows(ctx, tx, quarantined); err != nil {
			return fmt.Errorf("persist quarantine rows: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	run.QualityReport = rules.finalReport()
	run.WarningRows = run.QualityReport.WarningRows
	defer func() {
		run.NodeMetrics = buildNodeMetrics(dag, run.InputRows, run.QualityReport.ValidRows, rules.nodeMetrics(),
			int(time.Since(run.StartedAt).Milliseconds()))
	}()
	if run.QualityReport.Blocked {
		run.WatermarkAfter = run.WatermarkBefore
		return nil
	}

	run.OutputRows = run.QualityReport.ValidRows
	objects := written{pipelineID: def.ID, lookback: from.Lookback, last: run.WatermarkAfter, typ: q.watermarkType}
	if !from.LookbackKnown { // the rows are read again from the start of the look-back, or a chosen watermark
		if err := objects.forget(ctx, tx); err != nil {
			return err
		}
	}
	if out != nil && run.OutputRows > 0 {
		if _, err := tx.Exec(ctx, `MOVE ABSOLUTE 0 IN pipeline_rows`); err != nil {
			return err
		}
		err := eachBatch(ctx, tx, func(first int, b rowBatch) error {
			accepted := rowBatch{rows: make([]map[string]any, 0, len(b.rows))}
			for i, row := range b.rows {
				if rejected.has(first + i) {
					continue
				}
				accepted.rows = append(accepted.rows, row)
				if b.values != nil {
					accepted.values = append(accepted.values, b.values[i])
				}
			}
			if accepted.values != nil {
				var err error
				if accepted.rows, err = objects.newest(ctx, tx, out, accepted); err != nil {
					return err
				}
			}
			inserted, updated, smQuarantined, err := e.materializeRowsWithQuarantine(ctx, tx, ont, dag, run.ID, out, accepted.rows, run.TriggeredBy, run.StartedAt)
			run.InsertedRows += inserted
			run.UpdatedRows += updated
			if len(smQuarantined) > 0 {
				if qerr := insertQuarantineRows(ctx, tx, smQuarantined); qerr != nil {
					return fmt.Errorf("persist state machine quarantine rows: %w", qerr)
				}
				run.QuarantinedRows += len(smQuarantined)
				run.OutputRows -= len(smQuarantined)
				if run.OutputRows < 0 {
					run.OutputRows = 0
				}
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	if err := objstore.ReleaseHeldEvents(ctx, tx); err != nil {
		return err
	}
	if atWatermark == nil { // no new rows, or none with a watermark
		return nil
	}
	if from.Lookback.on() {
		if err := objects.prune(ctx, tx); err != nil {
			return err
		}
	}
	// A watermark that an operator changed while this run was under way stays as they set it.
	tag, err := tx.Exec(ctx, `UPDATE pipeline.definition
SET watermark_value = $2, watermark_rows_at = $2, watermark_rows_lookback = $4, updated_at = now()
WHERE id = $1 AND watermark_value = $3`, def.ID, run.WatermarkAfter, run.WatermarkBefore, def.WatermarkLookback)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	nodes := make([]string, 0, len(compiled.sources))
	for i, digests := range atWatermark { // most rows of a look-back are still the same
		node := compiled.sources[i].nodeID
		nodes = append(nodes, node)
		if _, err := tx.Exec(ctx, `DELETE FROM pipeline.watermark_row AS w WHERE pipeline_id = $1 AND node_id = $2
  AND NOT EXISTS (SELECT 1 FROM unnest($3::uuid[]) AS d(digest) WHERE d.digest = w.digest)`, def.ID, node, digests); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO pipeline.watermark_row (org_id, pipeline_id, node_id, digest)
SELECT $1, $2, $3, unnest($4::uuid[]) ON CONFLICT DO NOTHING`, tenant.OrgFrom(ctx), def.ID, node, digests); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `DELETE FROM pipeline.watermark_row WHERE pipeline_id = $1 AND node_id <> ALL($2)`, def.ID, nodes)
	return err
}

// eachBatch calls fn with the remaining rows of the cursor. first is the position of the batch in the result.
func eachBatch(ctx context.Context, tx pgx.Tx, fn func(first int, b rowBatch) error) error {
	for first := 0; ; {
		// The result of FETCH depends on the cursor, so its description must not come from pgx's statement cache.
		res, err := tx.Query(ctx, fmt.Sprintf("FETCH FORWARD %d FROM pipeline_rows", fetchRows), pgx.QueryExecModeDescribeExec)
		if err != nil {
			return err
		}
		b, err := collectRows(res)
		if err != nil {
			return err
		}
		if len(b.rows) > 0 {
			if err := fn(first, b); err != nil {
				return err
			}
		}
		if len(b.rows) < fetchRows {
			return nil
		}
		first += len(b.rows)
	}
}

// bitmap marks row positions.
type bitmap []uint64

func (b *bitmap) set(i int) {
	for len(*b) <= i/64 {
		*b = append(*b, 0)
	}
	(*b)[i/64] |= 1 << (i % 64)
}

func (b bitmap) has(i int) bool { return i/64 < len(b) && b[i/64]&(1<<(i%64)) != 0 }

// ValidateQuarantineRowPayload checks a merged quarantine row payload against the owning pipeline's
// declarative EXPECTATIONS rules without writing to PostgreSQL.
func (e *Executor) ValidateQuarantineRowPayload(
	ctx context.Context,
	ont *spec.CompiledOntology,
	ontology, pipelineID, rowID string,
	merged map[string]any,
) error {
	if e == nil || e.Store == nil || strings.TrimSpace(pipelineID) == "" {
		return nil
	}
	def, err := e.Store.GetDefinition(ctx, ontology, pipelineID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return fmt.Errorf("load owning pipeline %q: %w", pipelineID, err)
	}
	dag, err := ValidateAndSortDAG(def, ont)
	if err != nil {
		return err
	}
	out, err := newOutput(ont, dag)
	if err != nil {
		return err
	}
	qo, err := newExpectations(dag, "replay-"+rowID, e.refChecker(e.Objects, ont), out).outcome(ctx, []map[string]any{merged})
	if err != nil {
		return err
	}
	if qo.Report.Blocked || len(qo.ValidRows) == 0 {
		reason := "patched row still violates pipeline expectations"
		if len(qo.QuarantineRows) > 0 {
			reason = qo.QuarantineRows[0].FailureReason
		}
		return fmt.Errorf("QUALITY_GATE_FAILED: %s", reason)
	}
	return nil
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
	out, err := newOutput(ont, dag)
	if err != nil {
		return nil, err
	}
	qo, err := newExpectations(dag, "replay-"+rowID, e.refChecker(e.Objects, ont), out).outcome(ctx, []map[string]any{merged})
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

	if out != nil && e.Pool != nil {
		err = tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
			if _, _, err := e.materializeRows(ctx, tx, ont, out, qo.ValidRows, actor, time.Now().UTC()); err != nil {
				return err
			}
			return objstore.ReleaseHeldEvents(ctx, tx)
		})
		if err != nil {
			return nil, err
		}
	}
	return e.Store.UpdateQuarantineStatus(ctx, rowID, "REPLAYED", actor, merged)
}

// Extra columns of a result query. Every row has the watermark the run ends at and, with a look-back, its own. The
// first row also lists, for each source, which of its rows have the former or lie within the look-back from it; they
// come from the same snapshot as the result.
const (
	watermarkColumn    = "_pipeline_watermark"
	rowWatermarkColumn = "_pipeline_row_watermark"
	atWatermarkPrefix  = "_pipeline_at_watermark_"
)

type compiledResult struct {
	sql           string
	args          []any
	columns       []string
	watermarkType string // with a look-back only
}

// resultQuery wraps the compiled pipeline. When the result has the watermark column, every row also carries the
// highest value of it, taken in the column's own type and order, and rows come oldest first so that the newest
// version of an object is written last. The result does not have updatedAtColumn; its highest value among the objects
// that the sources read counts then, and rows come in any order, as each object has only one version. limit 0 means
// all rows, together with the source rows at the watermark.
func resultQuery(ctx context.Context, tx pgx.Tx, compiled *CompiledSQL, wmCol string, limit int) (*compiledResult, error) {
	inner := compiled.SQL
	if limit > 0 {
		inner = fmt.Sprintf("SELECT * FROM (%s) AS _pipe_rows LIMIT %d", inner, limit)
	}
	describe, err := tx.Query(ctx, fmt.Sprintf("SELECT * FROM (%s) AS _pipe_out LIMIT 0", inner),
		append([]any{pgx.QueryExecModeDescribeExec}, compiled.Args...)...)
	if err != nil {
		return nil, err
	}
	q := &compiledResult{sql: inner, args: slices.Clone(compiled.Args), columns: []string{}}
	wmCol = strings.TrimSpace(wmCol)
	var wmType uint32
	for _, fd := range describe.FieldDescriptions() {
		q.columns = append(q.columns, fd.Name)
		if fd.Name == wmCol {
			wmType = fd.DataTypeOID
		}
	}
	describe.Close()
	if err := describe.Err(); err != nil {
		return nil, err
	}
	var updates []string
	if wmCol == updatedAtColumn {
		for _, src := range compiled.sources {
			if src.updates != "" {
				updates = append(updates, src.updates)
			}
		}
	}
	if wmCol == "" || wmType == 0 && updates == nil {
		return q, nil
	}
	wm, lookback := compiled.watermark, compiled.watermark.Lookback
	arg := func(v any) string {
		q.args = append(q.args, v)
		return fmt.Sprintf("$%d", len(q.args))
	}
	col := "o." + qIdent(wmCol)
	if wmType == pgtype.TextOID && updates == nil { // UNION nodes return text, in which 9 is higher than 10
		typ, err := watermarkTypeOfSources(ctx, tx, compiled.sources)
		if err != nil {
			return nil, err
		}
		if typ != "" {
			col = fmt.Sprintf("CASE WHEN pg_input_is_valid(%[1]s, %[2]s) THEN %[1]s::%[3]s END", col, pgQuoteLiteral(typ), typ)
			if err := tx.QueryRow(ctx, `SELECT $1::text::regtype::oid`, typ).Scan(&wmType); err != nil {
				return nil, err
			}
		}
	}
	if updates != nil {
		if wmType == 0 {
			col = "NULL"
		}
		col += "::timestamptz" // as said, UNION nodes return text
		wmType = pgtype.TimestamptzOID
	}
	last := fmt.Sprintf("SELECT %[1]s AS v FROM _pipe_rows AS o WHERE %[1]s IS NOT NULL", col)
	for _, u := range updates {
		last += " UNION ALL " + u
	}
	extra := ""
	if lookback.on() {
		if err := tx.QueryRow(ctx, `SELECT $1::oid::regtype::text`, wmType).Scan(&q.watermarkType); err != nil {
			return nil, err
		}
		if wm.Value != "" { // a run that finds only late rows ends where it started
			last += " UNION ALL SELECT " + arg(wm.Value)
		}
		extra = fmt.Sprintf(", to_jsonb(%s) #>> '{}' AS %s", col, qIdent(rowWatermarkColumn))
	}
	if limit == 0 {
		for i, src := range compiled.sources {
			at := fmt.Sprintf("to_jsonb(%s) #>> '{}' = (SELECT value FROM _pipe_last)", src.column)
			if lookback.on() {
				at = fmt.Sprintf("%[1]s >= (SELECT %[2]s FROM _pipe_last) AND %[1]s <= (SELECT v FROM _pipe_last)",
					src.column, lookback.before("v"))
			} else if wm.Value != "" { // lets an index on the column narrow down the rows
				at = fmt.Sprintf("%s >= %s AND %s", src.column, arg(wm.Value), at)
			}
			extra += fmt.Sprintf(`,
  CASE WHEN row_number() OVER (ORDER BY %s NULLS FIRST) = 1 THEN ARRAY(
    SELECT DISTINCT %s FROM %s WHERE %s) END AS %s`,
				col, src.rowDigest(), src.from, at, qIdent(atWatermarkPrefix+strconv.Itoa(i)))
		}
	}
	q.sql = fmt.Sprintf(`WITH _pipe_rows AS MATERIALIZED (%[1]s), _pipe_last AS MATERIALIZED (
  SELECT v, to_jsonb(v) #>> '{}' AS value FROM (%[2]s) AS _pipe_values ORDER BY v DESC LIMIT 1)
SELECT o.*, (SELECT value FROM _pipe_last) AS %[3]s%[4]s
FROM _pipe_rows AS o ORDER BY %[5]s NULLS FIRST`, inner, last, qIdent(watermarkColumn), extra, col)
	return q, nil
}

// watermarkTypeOfSources returns the type that the watermark columns of all sources have, or "" if it is text or they
// have different types. Integers of any size count as bigint.
func watermarkTypeOfSources(ctx context.Context, tx pgx.Tx, sources []incrementalSource) (string, error) {
	common := ""
	for _, src := range sources {
		if src.text {
			return "", nil
		}
		var typ, category string
		if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT t.oid::regtype::text, t.typcategory::text
FROM pg_type AS t WHERE t.oid = pg_typeof((SELECT %s FROM %s WHERE false))::oid`, src.column, src.from)).Scan(&typ, &category); err != nil {
			return "", err
		}
		if typ == "smallint" || typ == "integer" {
			typ = "bigint"
		}
		if category == "S" || common != "" && typ != common {
			return "", nil
		}
		common = typ
	}
	return common, nil
}

// rowBatch is a part of a result.
type rowBatch struct {
	rows        []map[string]any
	watermark   string
	values      []string     // with a look-back only: the watermark value of each row
	atWatermark [][][16]byte // with the first row only: digests of the rows to record, by source
}

// collectRows reads res to its end and splits off the extra columns.
func collectRows(res pgx.Rows) (rowBatch, error) {
	defer res.Close()
	fds := res.FieldDescriptions()
	b := rowBatch{rows: []map[string]any{}}
	for res.Next() {
		vals, err := res.Values()
		if err != nil {
			return rowBatch{}, err
		}
		m := make(map[string]any, len(fds))
		for i, fd := range fds {
			switch {
			case fd.Name == watermarkColumn:
				b.watermark, _ = vals[i].(string)
			case fd.Name == rowWatermarkColumn:
				value, _ := vals[i].(string)
				b.values = append(b.values, value)
			case strings.HasPrefix(fd.Name, atWatermarkPrefix):
				if list, ok := vals[i].([]any); ok {
					digests := make([][16]byte, len(list))
					for j, d := range list {
						digests[j], _ = d.([16]byte)
					}
					b.atWatermark = append(b.atWatermark, digests)
				}
			default:
				m[fd.Name] = normalizeDBValue(vals[i])
			}
		}
		b.rows = append(b.rows, m)
	}
	return b, res.Err()
}

func normalizeDBValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	case [16]byte: // pgx returns UUID columns like this
		return uuid.UUID(x).String()
	case []byte:
		return string(x)
	case int16, int32, int64: // a JSON round trip would round large keys
		return x
	case pgtype.Numeric: // and the digits of a long decimal
		if b, err := x.MarshalJSON(); err == nil && x.Valid && !x.NaN && x.InfinityModifier == pgtype.Finite {
			return json.Number(b)
		}
		return nil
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

func (e *Executor) refChecker(objects *objstore.Store, ont *spec.CompiledOntology) RefExistenceChecker {
	if e.RefChecker != nil {
		return e.RefChecker
	}
	if objects == nil || ont == nil {
		return nil
	}
	return func(ctx context.Context, objectType string, pks []string) (map[string]bool, error) {
		refs := make([]objstore.ObjectRef, 0, len(pks))
		for _, pk := range pks {
			refs = append(refs, objstore.ObjectRef{Type: objectType, PK: pk})
		}
		got, err := objects.GetMany(ctx, ont, refs)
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

func coercePropValue(p *spec.Property, v any) any {
	if p == nil || v == nil {
		return v
	}
	s := nonEmptyStr(v)
	switch p.Type.Base {
	case spec.TInteger, spec.TLong:
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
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
	case spec.TArray, spec.TStruct:
		// Some nodes and datasets keep arrays and structs as their JSON text.
		if text, ok := v.(string); ok {
			var decoded any
			if json.Unmarshal([]byte(text), &decoded) != nil {
				return v
			}
			switch decoded.(type) {
			case []any, map[string]any:
				return decoded
			}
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
