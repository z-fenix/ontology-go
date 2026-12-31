package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	duckdb "github.com/duckdb/duckdb-go/v2"
)

// IcebergBackend abstracts catalog.Manager so engine has no circular dependency on catalog.
type IcebergBackend interface {
	WriteRows(
		ctx context.Context,
		orgID, ontology, namespace, dataset, branch, mode, schemaEvolution, runID string,
		columns []string,
		types map[string]string,
		rows []map[string]any,
	) (snapshotID int64, rowsWritten int64, err error)
	ScanDataset(
		ctx context.Context,
		namespace, dataset, branch string,
		snapshotID int64,
		limit int,
	) (*DatasetPreviewResult, error)
	ScanDatasetIncremental(
		ctx context.Context,
		namespace, dataset, branch string,
		lastSnapshotID int64,
	) (rows []map[string]any, schema []DatasetSchemaField, currentSnapshotID int64, fallbackFull bool, err error)
}

// IcebergOptionsBackend is an optional extension of IcebergBackend supporting Copy-on-Write MERGE,
// SCD_TYPE_2 history tracking, and optimistic concurrency conflict checks.
type IcebergOptionsBackend interface {
	WriteRowsWithOptions(
		ctx context.Context,
		orgID, ontology, namespace, dataset, branch, mode, schemaEvolution, runID string,
		columns []string,
		types map[string]string,
		rows []map[string]any,
		opts IcebergWriteOptions,
	) (snapshotID int64, rowsWritten int64, err error)
}

// Config configures DuckDB resource limits and extension loading for each pipeline job.
type Config struct {
	MemoryLimit  string // e.g. "1536MB" or "2GB"
	MaxTempSize  string // e.g. "20GB"
	Threads      int    // e.g. 4
	TempBaseDir  string // scratch directory mounted as PVC/volume
	ExtensionDir string // pre-bundled offline extensions directory
	LocalPGDSN   string // address of the platform's own database, for OBJECT_TYPE / PG_TABLE sources
	StrictRLS    bool   // read objects as the role that row-level security applies to (ONTO_STRICT_RLS)
	RunnerID     string
}

// Engine executes declarative Pipeline Builder DAGs in an isolated in-memory DuckDB instance.
type Engine struct {
	Cfg        Config
	Iceberg    IcebergBackend
	S3Exchange *ParquetExchanger
	HTTP       *http.Client
}

var (
	reSafeIdent   = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)
	reSafeTblPath = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}(\.[a-zA-Z_][a-zA-Z0-9_]{0,62})?$`)
	reBucket      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	reSQLBlockCmt = regexp.MustCompile(`(?s)/\*.*?\*/`)
	reSQLLineCmt  = regexp.MustCompile(`--[^\n]*`)
	reSQLStr      = regexp.MustCompile(`'(?:''|[^'])*'`)
	reSQLMutate   = regexp.MustCompile(`(?i)\b(INSERT|UPDATE|DELETE|DROP|ALTER|TRUNCATE|CREATE|GRANT|REVOKE|COPY|EXECUTE|CALL|DO|SET|VACUUM|LOCK|MERGE|PRAGMA|ATTACH|DETACH|INSTALL|LOAD|EXPORT|IMPORT|CHECKPOINT|SECRET|FORCE|USE)\b`)
)

// ValidateReadOnlySQL enforces that a SQL node contains a single read-only SELECT or WITH query.
func ValidateReadOnlySQL(raw string) error {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return NewAPIError(http.StatusBadRequest, "INVALID_SQL", "SQL node requires a non-empty SELECT or WITH query")
	}
	cleaned = reSQLBlockCmt.ReplaceAllString(cleaned, " ")
	cleaned = reSQLLineCmt.ReplaceAllString(cleaned, " ")
	cleaned = reSQLStr.ReplaceAllString(cleaned, "''")
	cleaned = strings.TrimSpace(cleaned)
	cleaned = strings.TrimSuffix(cleaned, ";")
	if strings.Contains(cleaned, ";") {
		return NewAPIError(http.StatusBadRequest, "INVALID_SQL", "SQL node must be a single statement without embedded semicolons")
	}
	upper := strings.ToUpper(cleaned)
	if !strings.HasPrefix(upper, "SELECT ") && !strings.HasPrefix(upper, "SELECT\n") &&
		!strings.HasPrefix(upper, "SELECT\t") && !strings.HasPrefix(upper, "WITH ") &&
		!strings.HasPrefix(upper, "WITH\n") && !strings.HasPrefix(upper, "WITH\t") {
		return NewAPIError(http.StatusBadRequest, "INVALID_SQL", "SQL node must start with SELECT or WITH")
	}
	if m := reSQLMutate.FindString(cleaned); m != "" {
		return NewAPIError(http.StatusBadRequest, "INVALID_SQL", "SQL node forbids mutating or administrative keyword %q", strings.ToUpper(m))
	}
	return nil
}

// RunResult summarizes the complete execution of a DAG in DuckDB.
type RunResult struct {
	Preview        *PreviewResult
	Run            *PipelineRun
	QuarantineRows []QuarantineRow
	Progress       *Progress // of a run that succeeded, for the next one
}

// Execute runs either a read-only PREVIEW or a full RUN inside an isolated DuckDB instance.
func (e *Engine) Execute(ctx context.Context, req JobRequest) (*RunResult, error) {
	start := time.Now()
	isPreview := strings.EqualFold(req.Mode, "PREVIEW")
	limit := req.Limit
	if isPreview && (limit <= 0 || limit > 200) {
		limit = 50
	}

	order, inputs, err := sortDAG(req.Definition)
	if err != nil {
		return nil, NewAPIError(http.StatusBadRequest, "INVALID_PIPELINE_DAG", "%s", err.Error())
	}

	baseTmp := e.Cfg.TempBaseDir
	if baseTmp == "" {
		baseTmp = os.TempDir()
	}
	if err := os.MkdirAll(baseTmp, 0o755); err != nil {
		return nil, fmt.Errorf("create temp base dir: %w", err)
	}
	jobDir, err := os.MkdirTemp(baseTmp, "pipeline-job-*")
	if err != nil {
		return nil, fmt.Errorf("create job temp dir: %w", err)
	}
	defer os.RemoveAll(jobDir)
	spillDir := filepath.Join(jobDir, "spill")
	_ = os.MkdirAll(spillDir, 0o755)

	db, err := sql.Open("duckdb", "")
	if err != nil {
		return nil, fmt.Errorf("open duckdb: %w", err)
	}
	defer db.Close()
	// Pin a single connection so TEMP tables, TEMP views, TEMPORARY SECRETs, and enable_external_access stay consistent.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := e.configureDuckDB(ctx, db, spillDir); err != nil {
		return nil, err
	}

	var compiledLog []string
	nodeTables := map[string]string{}
	nodeMetrics := make([]NodeMetric, 0, len(order))
	sourceCursors := map[string]int64{}
	var allQuarantine []QuarantineRow
	var combinedQuality QualityReport
	combinedQuality.Rules = []RuleResult{}
	var totalInputRows int
	var watermarkAfter string
	read, err := newIncrementalRead(req, jobDir)
	if err != nil {
		return nil, err
	}

	// Controlled source loading: materialize ALL SOURCE nodes first while declared external connectors are reachable.
	sources, ofPlatform := sourceNodes(order)
	platform := &platformSession{engine: e, db: db}
	if ofPlatform > 1 {
		if err := platform.begin(ctx); err != nil {
			return nil, err
		}
	}
	for i, n := range sources {
		if i == ofPlatform {
			if err := platform.end(ctx); err != nil {
				return nil, err
			}
		}
		nStart := time.Now()
		tblName := safeTempTableName("src", n.ID)
		rowCount, sqlDesc, srcSnapID, err := e.loadSourceNode(ctx, db, jobDir, req, n, tblName, read, platform)
		if err == nil {
			err = read.noteTimes(ctx, db, tblName, read.watermarkOf(n).column)
		}
		if err != nil {
			return nil, fmt.Errorf("source node %q: %w", n.ID, err)
		}
		nodeTables[n.ID] = tblName
		compiledLog = append(compiledLog, sqlDesc)
		totalInputRows += rowCount
		if srcSnapID > 0 {
			sourceCursors[n.ID] = srcSnapID
		}
		nodeMetrics = append(nodeMetrics, NodeMetric{
			NodeID:     n.ID,
			Kind:       n.Kind,
			Label:      n.Label,
			InputRows:  rowCount,
			OutputRows: rowCount,
			DurationMs: int(time.Since(nStart).Milliseconds()),
			Status:     "OK",
		})
	}

	if err := platform.end(ctx); err != nil {
		return nil, err
	}

	// HARD SECURITY BARRIER: Permanently disable all DuckDB filesystem, HTTP, S3, and external database access
	// before executing any FILTER, JOIN, UNION, DERIVE, or user-authored SQL node.
	if _, err := db.ExecContext(ctx, `SET enable_external_access = false`); err != nil {
		return nil, fmt.Errorf("enable DuckDB external-access sandbox: %w", err)
	}

	// Execute all non-SOURCE, non-OUTPUT transformation and expectation nodes in topological order.
	var outputNodes []*PipelineNode
	var lastDataNodeID string
	var checked []string // tables whose rows a rule may have rejected
	for _, n := range order {
		if n.Kind == NodeSource {
			lastDataNodeID = n.ID
			continue
		}
		if n.Kind == NodeOutput {
			outputNodes = append(outputNodes, n)
			continue
		}
		nStart := time.Now()
		ups := inputs[n.ID]
		tblName := safeTempTableName("node", n.ID)
		var sqlStmt string
		var inRows, outRows int

		if len(ups) > 0 {
			inRows = countTableRows(ctx, db, nodeTables[ups[0]])
		}

		switch n.Kind {
		case NodeFilter:
			sqlStmt, err = buildFilterSQL(nodeTables[ups[0]], tblName, n.Config)
			if err != nil {
				return nil, fmt.Errorf("filter node %q: %w", n.ID, err)
			}
			if _, err = db.ExecContext(ctx, sqlStmt); err != nil {
				return nil, fmt.Errorf("filter node %q: %w", n.ID, err)
			}
			outRows = countTableRows(ctx, db, tblName)
		case NodeJoin:
			leftID, rightID := ups[0], ups[1]
			if n.Config.LeftNodeID != "" && n.Config.RightNodeID != "" {
				leftID, rightID = n.Config.LeftNodeID, n.Config.RightNodeID
			}
			sqlStmt, err = buildJoinSQL(ctx, db, nodeTables[leftID], nodeTables[rightID], tblName, n.Config)
			if err != nil {
				return nil, fmt.Errorf("join node %q: %w", n.ID, err)
			}
			if _, err = db.ExecContext(ctx, sqlStmt); err != nil {
				return nil, fmt.Errorf("join node %q: %w", n.ID, err)
			}
			outRows = countTableRows(ctx, db, tblName)
		case NodeUnion:
			upTbls := make([]string, 0, len(ups))
			for _, u := range ups {
				upTbls = append(upTbls, nodeTables[u])
			}
			sqlStmt = buildUnionSQL(upTbls, tblName, n.Config.UnionMode)
			if _, err = db.ExecContext(ctx, sqlStmt); err != nil {
				return nil, fmt.Errorf("union node %q: %w", n.ID, err)
			}
			outRows = countTableRows(ctx, db, tblName)
		case NodeDerive:
			sqlStmt, err = buildDeriveSQL(nodeTables[ups[0]], tblName, n.Config.Expressions)
			if err != nil {
				return nil, fmt.Errorf("derive node %q: %w", n.ID, err)
			}
			if _, err = db.ExecContext(ctx, sqlStmt); err != nil {
				return nil, fmt.Errorf("derive node %q: %w", n.ID, err)
			}
			outRows = countTableRows(ctx, db, tblName)
		case NodeSQL:
			if err = ValidateReadOnlySQL(n.Config.SQL); err != nil {
				return nil, err
			}
			// Bind every upstream node as a read-only TEMP VIEW under both its sanitized ID and configured alias.
			var boundViews []string
			for _, u := range ups {
				upTbl := nodeTables[u]
				sanitized := sanitizeViewIdent(u)
				if _, err = db.ExecContext(ctx, fmt.Sprintf(`CREATE OR REPLACE TEMP VIEW %s AS SELECT * FROM %s`, qIdent(sanitized), upTbl)); err != nil {
					return nil, fmt.Errorf("bind upstream view %q: %w", sanitized, err)
				}
				boundViews = append(boundViews, sanitized)
				if alias := strings.TrimSpace(n.Config.InputAliases[u]); alias != "" && alias != sanitized {
					if !reSafeIdent.MatchString(alias) {
						return nil, NewAPIError(http.StatusBadRequest, "INVALID_SQL", "invalid SQL view alias %q", alias)
					}
					if _, err = db.ExecContext(ctx, fmt.Sprintf(`CREATE OR REPLACE TEMP VIEW %s AS SELECT * FROM %s`, qIdent(alias), upTbl)); err != nil {
						return nil, fmt.Errorf("bind upstream alias %q: %w", alias, err)
					}
					boundViews = append(boundViews, alias)
				}
			}
			userQuery := strings.TrimSuffix(strings.TrimSpace(n.Config.SQL), ";")
			sqlStmt = fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT * FROM (%s) AS _sql_node`, tblName, userQuery)
			if _, err = db.ExecContext(ctx, sqlStmt); err != nil {
				return nil, NewAPIError(http.StatusBadRequest, "SQL_EXECUTION_FAILED", "SQL node %q failed: %v", n.ID, err)
			}
			for _, v := range boundViews {
				_, _ = db.ExecContext(ctx, fmt.Sprintf(`DROP VIEW IF EXISTS %s`, qIdent(v)))
			}
			outRows = countTableRows(ctx, db, tblName)
		case NodePython:
			cols, rows, rerr := queryTableRows(ctx, db, nodeTables[ups[0]], 0)
			if rerr != nil {
				return nil, fmt.Errorf("read input for python node %q: %w", n.ID, rerr)
			}
			outRowsData, outCols, perr := e.invokePythonTransform(ctx, req, n, cols, rows)
			if perr != nil {
				return nil, fmt.Errorf("python node %q: %w", n.ID, perr)
			}
			if err = insertRowsIntoTempTable(ctx, db, tblName, outCols, outRowsData); err != nil {
				return nil, fmt.Errorf("materialize python node %q result: %w", n.ID, err)
			}
			sqlStmt = fmt.Sprintf("-- PYTHON transform %s/%s (%d -> %d rows)", n.Config.RuntimeName, n.Config.FunctionRef, len(rows), len(outRowsData))
			outRows = len(outRowsData)
		case NodeAIPLogic:
			checked = append(checked, nodeTables[ups[0]])
			cols, rows, rerr := queryTableRows(ctx, db, nodeTables[ups[0]], 0)
			if rerr != nil {
				return nil, fmt.Errorf("read input for AIP_LOGIC node %q: %w", n.ID, rerr)
			}
			validRows, outCols, qRows, lerr := e.invokeAIPLogicTransform(ctx, req, n, cols, rows, isPreview, limit)
			if lerr != nil {
				return nil, lerr
			}
			if len(qRows) > 0 {
				allQuarantine = append(allQuarantine, qRows...)
				combinedQuality.QuarantinedRows += len(qRows)
			}
			if err = insertRowsIntoTempTable(ctx, db, tblName, outCols, validRows); err == nil {
				err = keepTypes(ctx, db, nodeTables[ups[0]], tblName, slices.Collect(maps.Values(n.Config.OutputColumns))...)
			}
			if err != nil {
				return nil, fmt.Errorf("materialize AIP_LOGIC node %q result: %w", n.ID, err)
			}
			nodeTables[n.ID] = tblName
			lastDataNodeID = n.ID
			compiledLog = append(compiledLog, fmt.Sprintf("-- AIP_LOGIC %s (%d -> %d valid, %d quarantined)", n.Config.LogicFunction, len(rows), len(validRows), len(qRows)))
			st := "OK"
			if len(qRows) > 0 {
				st = "QUARANTINE"
			}
			nodeMetrics = append(nodeMetrics, NodeMetric{
				NodeID:      n.ID,
				Kind:        n.Kind,
				Label:       n.Label,
				InputRows:   len(rows),
				OutputRows:  len(validRows),
				Quarantined: len(qRows),
				DurationMs:  int(time.Since(nStart).Milliseconds()),
				Status:      st,
			})
			continue
		case NodeExpectations:
			checked = append(checked, nodeTables[ups[0]])
			cols, rows, rerr := queryTableRows(ctx, db, nodeTables[ups[0]], 0)
			if rerr != nil {
				return nil, fmt.Errorf("read input for expectations node %q: %w", n.ID, rerr)
			}
			validRows, qRows, qr, expMetrics := EvaluateExpectations(req, []*PipelineNode{n}, rows)
			allQuarantine = append(allQuarantine, qRows...)
			combinedQuality.TotalInputRows = maxInt(combinedQuality.TotalInputRows, qr.TotalInputRows)
			combinedQuality.WarningRows += qr.WarningRows
			combinedQuality.QuarantinedRows += qr.QuarantinedRows
			combinedQuality.BlockingErrors += qr.BlockingErrors
			if qr.Blocked {
				combinedQuality.Blocked = true
			}
			combinedQuality.Rules = append(combinedQuality.Rules, qr.Rules...)
			if err = insertRowsIntoTempTable(ctx, db, tblName, cols, validRows); err == nil {
				err = keepTypes(ctx, db, nodeTables[ups[0]], tblName)
			}
			if err != nil {
				return nil, fmt.Errorf("materialize expectations node %q: %w", n.ID, err)
			}
			nodeTables[n.ID] = tblName
			lastDataNodeID = n.ID
			compiledLog = append(compiledLog, fmt.Sprintf("-- EXPECTATIONS node %s (%d -> %d valid, %d quarantined)", n.ID, len(rows), len(validRows), len(qRows)))
			if m, ok := expMetrics[n.ID]; ok {
				nodeMetrics = append(nodeMetrics, m)
			}
			continue
		default:
			return nil, NewAPIError(http.StatusBadRequest, "UNSUPPORTED_NODE", "unsupported node kind %q", n.Kind)
		}

		nodeTables[n.ID] = tblName
		lastDataNodeID = n.ID
		compiledLog = append(compiledLog, sqlStmt)
		nodeMetrics = append(nodeMetrics, NodeMetric{
			NodeID:     n.ID,
			Kind:       n.Kind,
			Label:      n.Label,
			InputRows:  inRows,
			OutputRows: outRows,
			DurationMs: int(time.Since(nStart).Milliseconds()),
			Status:     "OK",
		})
	}

	if lastDataNodeID != "" {
		if watermarkAfter, err = read.next(ctx, db, len(sources), nodeTables[lastDataNodeID], checked); err != nil {
			return nil, fmt.Errorf("find the next watermark: %w", err)
		}
	}

	compiledSQL := strings.Join(compiledLog, ";\n")

	// PREVIEW MODE: sample rows from terminal node without writing to Iceberg or OMS.
	if isPreview {
		terminalTbl := ""
		if len(outputNodes) > 0 {
			if ups := inputs[outputNodes[0].ID]; len(ups) > 0 {
				terminalTbl = nodeTables[ups[0]]
			}
		}
		if terminalTbl == "" && lastDataNodeID != "" {
			terminalTbl = nodeTables[lastDataNodeID]
		}
		cols, previewRows := []string{}, []map[string]any{}
		if terminalTbl != "" {
			cols, previewRows, err = queryTableRows(ctx, db, terminalTbl, limit)
			if err != nil {
				return nil, fmt.Errorf("sample preview output: %w", err)
			}
		}
		if len(combinedQuality.Rules) == 0 {
			combinedQuality.TotalInputRows = totalInputRows
			combinedQuality.ValidRows = len(previewRows)
		} else if !combinedQuality.Blocked {
			combinedQuality.ValidRows = len(previewRows)
		}
		qSample := allQuarantine
		if len(qSample) > limit {
			qSample = qSample[:limit]
		}
		return &RunResult{
			Preview: &PreviewResult{
				PipelineID:      req.Definition.ID,
				PipelineName:    req.Definition.APIName,
				CompiledSQL:     compiledSQL,
				Columns:         cols,
				PreviewRows:     previewRows,
				QuarantineRows:  qSample,
				NodeMetrics:     nodeMetrics,
				QualityReport:   combinedQuality,
				WatermarkBefore: req.Definition.WatermarkValue,
				WatermarkAfter:  watermarkAfter,
				DurationMs:      int(time.Since(start).Milliseconds()),
			},
		}, nil
	}

	// RUN MODE: write to Iceberg datasets and/or callback OMS for OBJECT_TYPE materialization.
	run := &PipelineRun{
		ID:              req.RunID,
		OrgID:           req.OrgID,
		PipelineID:      req.Definition.ID,
		Ontology:        req.Ontology,
		PipelineName:    req.Definition.APIName,
		Mode:            "RUN",
		Status:          "SUCCEEDED",
		InputRows:       totalInputRows,
		WarningRows:     combinedQuality.WarningRows,
		QuarantinedRows: len(allQuarantine),
		CompiledSQL:     compiledSQL,
		NodeMetrics:     nodeMetrics,
		QualityReport:   combinedQuality,
		WatermarkBefore: req.Definition.WatermarkValue,
		WatermarkAfter:  watermarkAfter,
		TriggeredBy:     req.TriggeredBy,
		RunnerID:        e.Cfg.RunnerID,
		IcebergCommits:  []IcebergCommitRef{},
		SourceCursors:   sourceCursors,
		StartedAt:       start.UTC(),
	}

	if combinedQuality.Blocked {
		run.Status = "BLOCKED_BY_QUALITY"
		run.WatermarkAfter = run.WatermarkBefore
		run.ErrorMessage = fmt.Sprintf("blocked by %d FAIL quality violation(s); zero rows materialized", combinedQuality.BlockingErrors)
		fin := time.Now().UTC()
		run.FinishedAt = &fin
		run.DurationMs = int(fin.Sub(start).Milliseconds())
		return &RunResult{Run: run, QuarantineRows: allQuarantine}, nil
	}
	progress, err := read.progress(ctx, db, watermarkAfter, req.Definition.WatermarkLookback)
	if err != nil {
		return nil, fmt.Errorf("record the rows that were read: %w", err)
	}

	for _, outNode := range outputNodes {
		oStart := time.Now()
		ups := inputs[outNode.ID]
		if len(ups) == 0 {
			continue
		}
		upTbl := nodeTables[ups[0]]
		targetKind := strings.ToUpper(strings.TrimSpace(outNode.Config.TargetKind))
		if targetKind == "" {
			if outNode.Config.DatasetName != "" && outNode.Config.TargetObjectType == "" {
				targetKind = "ICEBERG_DATASET"
			} else {
				targetKind = "OBJECT_TYPE"
			}
		}

		switch targetKind {
		case "ICEBERG_DATASET":
			if e.Iceberg == nil {
				return nil, NewAPIError(http.StatusServiceUnavailable, "ICEBERG_UNAVAILABLE", "iceberg catalog manager is not configured")
			}
			cols, rows, qerr := queryTableRows(ctx, db, upTbl, 0)
			if qerr != nil {
				return nil, fmt.Errorf("read output node %q rows: %w", outNode.ID, qerr)
			}
			if len(rows) == 0 && slices.Equal(cols, []string{noColumns}) {
				cols = nil
			}
			types, terr := valueTypes(ctx, db, upTbl)
			if terr != nil {
				return nil, fmt.Errorf("read types of output node %q: %w", outNode.ID, terr)
			}
			branch := strings.TrimSpace(outNode.Config.DatasetBranch)
			if branch == "" {
				branch = "main"
			}
			mode := strings.ToUpper(strings.TrimSpace(outNode.Config.DatasetWriteMode))
			if mode == "" {
				mode = "APPEND"
			}
			evo := strings.ToUpper(strings.TrimSpace(outNode.Config.SchemaEvolution))
			if evo == "" {
				evo = "STRICT"
			}
			var snapID, written int64
			var werr error
			if optBackend, ok := e.Iceberg.(IcebergOptionsBackend); ok {
				snapID, written, werr = optBackend.WriteRowsWithOptions(
					ctx, req.OrgID, req.Ontology, req.CatalogNamespace,
					outNode.Config.DatasetName, branch, mode, evo, req.RunID,
					cols, types, rows,
					IcebergWriteOptions{
						MergeKeys:                outNode.Config.MergeKeys,
						DeleteWhen:               outNode.Config.DeleteWhen,
						PartialUpdate:            outNode.Config.PartialUpdate,
						BusinessKeys:             outNode.Config.BusinessKeys,
						OrderByColumn:            outNode.Config.OrderByColumn,
						CloseDeletedRows:         outNode.Config.CloseDeletedRows,
						ExpectedParentSnapshotID: outNode.Config.ExpectedParentSnapshotID,
					},
				)
			} else {
				snapID, written, werr = e.Iceberg.WriteRows(
					ctx, req.OrgID, req.Ontology, req.CatalogNamespace,
					outNode.Config.DatasetName, branch, mode, evo, req.RunID,
					cols, types, rows,
				)
			}
			if werr != nil {
				return nil, fmt.Errorf("write iceberg dataset %q: %w", outNode.Config.DatasetName, werr)
			}
			run.OutputRows += int(written)
			run.InsertedRows += int(written)
			if snapID != 0 {
				run.IcebergCommits = append(run.IcebergCommits, IcebergCommitRef{
					Dataset:     outNode.Config.DatasetName,
					Branch:      branch,
					SnapshotID:  SnapshotID(snapID),
					RowsWritten: written,
					Mode:        mode,
				})
			}
			run.NodeMetrics = append(run.NodeMetrics, NodeMetric{
				NodeID:     outNode.ID,
				Kind:       outNode.Kind,
				Label:      outNode.Label,
				InputRows:  len(rows),
				OutputRows: int(written),
				DurationMs: int(time.Since(oStart).Milliseconds()),
				Status:     "OK",
			})
		default: // OBJECT_TYPE -> callback OMS internal materialize endpoint
			run.TargetObjectType = outNode.Config.TargetObjectType
			if req.CallbackURL == "" {
				return nil, NewAPIError(http.StatusBadGateway, "CALLBACK_URL_MISSING", "OBJECT_TYPE materialization requires OMS callbackUrl")
			}
			out, qerr := read.oldestFirst(ctx, db, upTbl)
			if qerr != nil {
				return nil, fmt.Errorf("read output node %q rows: %w", outNode.ID, qerr)
			}
			matRes, merr := e.callbackMaterialize(ctx, req, MaterializeRequest{
				TargetObjectType: outNode.Config.TargetObjectType,
				OutputNodeID:     outNode.ID,
				Rows:             out.rows,
				RowWatermarks:    out.watermarks,
				WatermarkType:    out.typ,
				LookbackKnown:    read.lookback.on() && read.complete,
				WatermarkAfter:   watermarkAfter,
				IcebergCommits:   run.IcebergCommits,
				SourceCursors:    sourceCursors,
				CompiledSQL:      compiledSQL,
				NodeMetrics:      run.NodeMetrics,
			})
			if merr != nil {
				return nil, fmt.Errorf("materialize OBJECT_TYPE %q: %w", outNode.Config.TargetObjectType, merr)
			}
			run.OutputRows += matRes.OutputRows
			run.InsertedRows += matRes.InsertedRows
			run.UpdatedRows += matRes.UpdatedRows
			run.WarningRows += matRes.WarningRows
			run.QuarantinedRows += matRes.QuarantinedRows
			if matRes.Status == "BLOCKED_BY_QUALITY" {
				run.Status = "BLOCKED_BY_QUALITY"
				run.WatermarkAfter = run.WatermarkBefore
			}
			if len(matRes.QualityReport.Rules) > 0 {
				run.QualityReport = matRes.QualityReport
			}
			run.NodeMetrics = append(run.NodeMetrics, NodeMetric{
				NodeID:     outNode.ID,
				Kind:       outNode.Kind,
				Label:      outNode.Label,
				InputRows:  len(out.rows),
				OutputRows: matRes.OutputRows,
				DurationMs: int(time.Since(oStart).Milliseconds()),
				Status:     "OK",
			})
		}
	}

	if len(run.QualityReport.Rules) == 0 {
		run.QualityReport.TotalInputRows = run.InputRows
		run.QualityReport.ValidRows = run.OutputRows
	}
	fin := time.Now().UTC()
	run.FinishedAt = &fin
	run.DurationMs = int(fin.Sub(start).Milliseconds())
	return &RunResult{Run: run, QuarantineRows: allQuarantine, Progress: progress}, nil
}

func (e *Engine) configureDuckDB(ctx context.Context, db *sql.DB, spillDir string) error {
	mem := e.Cfg.MemoryLimit
	if mem == "" {
		mem = "1536MB"
	}
	maxTmp := e.Cfg.MaxTempSize
	if maxTmp == "" {
		maxTmp = "20GB"
	}
	threads := e.Cfg.Threads
	if threads <= 0 {
		threads = 4
	}
	stmts := []string{
		fmt.Sprintf(`SET memory_limit = '%s'`, escLit(mem)),
		fmt.Sprintf(`SET temp_directory = '%s'`, escLit(spillDir)),
		fmt.Sprintf(`SET max_temp_directory_size = '%s'`, escLit(maxTmp)),
		fmt.Sprintf(`SET threads = %d`, threads),
		`SET preserve_insertion_order = false`,
		`SET autoinstall_known_extensions = false`,
		`SET autoload_known_extensions = false`,
	}
	if e.Cfg.ExtensionDir != "" {
		stmts = append(stmts, fmt.Sprintf(`SET extension_directory = '%s'`, escLit(e.Cfg.ExtensionDir)))
	}
	for _, s := range stmts {
		if _, err := db.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("configure duckdb (%s): %w", s, err)
		}
	}
	return nil
}

func (e *Engine) loadSourceNode(
	ctx context.Context,
	db *sql.DB,
	jobDir string,
	req JobRequest,
	n *PipelineNode,
	tblName string,
	read *incrementalRead,
	platform *platformSession,
) (int, string, int64, error) {
	sk := strings.ToUpper(strings.TrimSpace(n.Config.SourceKind))
	if sk == "" {
		sk = "OBJECT_TYPE"
	}
	wm := read.watermarkOf(n)

	switch sk {
	case "INLINE":
		cols := append([]string(nil), n.Config.Columns...)
		if err := loadJSONRowsIntoTempTable(ctx, db, jobDir, tblName, cols, n.Config.InlineRows); err != nil {
			return 0, "", 0, err
		}
		return len(n.Config.InlineRows), fmt.Sprintf("-- SOURCE INLINE %s (%d rows)", n.ID, len(n.Config.InlineRows)), 0, nil

	case "OBJECT_TYPE":
		if e.Cfg.LocalPGDSN == "" {
			return 0, "", 0, fmt.Errorf("local PG DSN not configured for OBJECT_TYPE source")
		}
		meta, ok := req.ObjectSources[n.Config.ObjectType]
		if !ok || meta.TableName == "" {
			return 0, "", 0, fmt.Errorf("missing object source metadata for %q", n.Config.ObjectType)
		}
		selectCols, err := selectProperties(meta)
		if err != nil {
			return 0, "", 0, err
		}
		loaded, named := tblName, wm.column
		if wm.hidden = strings.HasPrefix(named, "_"); wm.hidden { // the columns of the platform, such as _updated_at, are no properties
			selectCols += ", " + qIdent(named)
			loaded += "_all"
		} else {
			wm.column = meta.ColumnNames[named]
		}
		org, err := organizationOf(req)
		if err != nil {
			return 0, "", 0, err
		}
		conditions := []string{ofOrganization(org), `NOT COALESCE("_deleted", false)`}
		if err := platform.read(ctx, org, true, func(alias string) error {
			return read.copyUnread(ctx, db, n.ID, loaded, selectCols, qualifyAttachedTable(alias, meta.TableName), conditions, wm, named)
		}); err != nil {
			return 0, "", 0, fmt.Errorf("read ontology postgres: %w", err)
		}
		if wm.hidden {
			if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TEMP VIEW %s AS SELECT * EXCLUDE (%s) FROM %s`, tblName, qIdent(named), loaded)); err != nil {
				return 0, "", 0, err
			}
		}
		return countTableRows(ctx, db, tblName), fmt.Sprintf("-- SOURCE OBJECT_TYPE %s.%s", req.Ontology, n.Config.ObjectType), 0, nil

	case "PG_TABLE":
		if e.Cfg.LocalPGDSN == "" {
			return 0, "", 0, fmt.Errorf("local PG DSN not configured for PG_TABLE source")
		}
		if !reSafeTblPath.MatchString(n.Config.TableName) {
			return 0, "", 0, fmt.Errorf("unsafe tableName %q", n.Config.TableName)
		}
		org, err := organizationOf(req)
		if err != nil {
			return 0, "", 0, err
		}
		ofObjects, err := platformTable(org, n.Config.TableName)
		if err != nil {
			return 0, "", 0, err
		}
		var conditions []string
		if ofObjects {
			conditions = append(conditions, ofOrganization(org))
		}
		if err := platform.read(ctx, org, ofObjects, func(alias string) error {
			return read.copyUnread(ctx, db, n.ID, tblName, "*", qualifyAttachedTable(alias, n.Config.TableName), conditions, wm, wm.column)
		}); err != nil {
			return 0, "", 0, fmt.Errorf("read local postgres: %w", err)
		}
		return countTableRows(ctx, db, tblName), fmt.Sprintf("-- SOURCE PG_TABLE %s", n.Config.TableName), 0, nil

	case "CONNECTOR":
		sec, ok := req.Connectors[n.Config.ConnectorName]
		if !ok {
			return 0, "", 0, fmt.Errorf("connector credentials for %q not supplied", n.Config.ConnectorName)
		}
		gate := newEgressGate(ctx, req)
		defer gate.close()
		rowCount, sqlDesc, snapID, err := e.loadConnectorSource(ctx, db, jobDir, n, sec, gate, tblName, read)
		return rowCount, sqlDesc, snapID, gate.explain(sec.Name, err)

	case "ICEBERG_DATASET":
		if e.Iceberg == nil {
			return 0, "", 0, NewAPIError(http.StatusServiceUnavailable, "ICEBERG_UNAVAILABLE", "iceberg catalog manager is not configured")
		}
		branch := strings.TrimSpace(n.Config.DatasetBranch)
		if branch == "" {
			branch = "main"
		}
		incMode := strings.ToUpper(strings.TrimSpace(n.Config.IncrementalMode))
		var (
			rows      []map[string]any
			schema    []DatasetSchemaField
			snapID    int64
			scanErr   error
			descExtra string
		)
		if incMode == "SNAPSHOT" && n.Config.DatasetSnapshotID == 0 {
			lastSnap := req.Definition.SnapshotCursors[n.ID]
			var fallback bool
			rows, schema, snapID, fallback, scanErr = e.Iceberg.ScanDatasetIncremental(ctx, req.CatalogNamespace, n.Config.DatasetName, branch, lastSnap)
			if fallback {
				descExtra = " (incremental fallback->full)"
			}
		} else {
			prev, serr := e.Iceberg.ScanDataset(ctx, req.CatalogNamespace, n.Config.DatasetName, branch, int64(n.Config.DatasetSnapshotID), 0)
			if serr != nil {
				scanErr = serr
			} else {
				rows, schema, snapID = prev.Rows, prev.Schema, int64(prev.SnapshotID)
			}
		}
		if scanErr != nil {
			return 0, "", 0, scanErr
		}
		cols, types := datasetTypes(schema)
		if err := loadJSONRowsIntoTempTable(ctx, db, jobDir, tblName, cols, rows); err != nil {
			return 0, "", 0, err
		}
		if err := setTypes(ctx, db, tblName, types); err != nil {
			return 0, "", 0, err
		}
		if incMode == "WATERMARK" {
			if err := read.keepUnread(ctx, db, n.ID, tblName, wm); err != nil {
				return 0, "", 0, err
			}
		}
		return countTableRows(ctx, db, tblName), fmt.Sprintf("-- SOURCE ICEBERG_DATASET %s@%s (snap=%d)%s", n.Config.DatasetName, branch, snapID, descExtra), snapID, nil

	default:
		return 0, "", 0, fmt.Errorf("unsupported sourceKind %q", sk)
	}
}

// selectProperties lists the columns of an object table under the names of their properties, which the other nodes use.
func selectProperties(meta ObjectSourceMeta) (string, error) {
	list := make([]string, 0, len(meta.Columns))
	for _, property := range meta.Columns {
		if column := meta.ColumnNames[property]; column != "" {
			list = append(list, qIdent(column)+" AS "+qIdent(property))
		}
	}
	if len(list) == 0 || len(list) < len(meta.Columns) {
		return "", NewAPIError(http.StatusBadGateway, "OBJECT_COLUMNS_MISSING",
			"the request does not name the database columns of object type %q: upgrade oms and automate-service to the version of pipeline-runner", meta.ObjectType)
	}
	return strings.Join(list, ", "), nil
}

// readDatabase attaches a database under alias while read runs. Its errors do not contain the address.
func readDatabase(ctx context.Context, db *sql.DB, kind, dsn, alias string, read func() error) error {
	if err := attachDatabase(ctx, db, kind, dsn, alias); err != nil {
		return err
	}
	defer db.ExecContext(ctx, fmt.Sprintf(`DETACH %s`, alias))
	return withoutAddressOf(read(), kind, dsn)
}

func attachDatabase(ctx context.Context, db *sql.DB, kind, dsn, alias string) error {
	if _, err := db.ExecContext(ctx, `LOAD `+kind); err != nil {
		return fmt.Errorf("load %s extension: %w", kind, err)
	}
	_, err := db.ExecContext(ctx, fmt.Sprintf(`ATTACH '%s' AS %s (TYPE %s, READ_ONLY)`, escLit(dsn), alias, kind))
	return withoutAddress(err, kind, dsn)
}

// withoutAddressOf is withoutAddress for errors that may also be refusals, which do not come from the database.
func withoutAddressOf(err error, kind, dsn string) error {
	if isRefusal(err) {
		return err
	}
	return withoutAddress(err, kind, dsn)
}

func (e *Engine) loadConnectorSource(
	ctx context.Context,
	db *sql.DB,
	jobDir string,
	n *PipelineNode,
	sec ConnectorSecret,
	gate *egressGate,
	tblName string,
	read *incrementalRead,
) (int, string, int64, error) {
	kind := strings.ToLower(strings.TrimSpace(sec.Kind))
	if kind == "" {
		kind = "postgres"
	}
	resPath := strings.TrimSpace(n.Config.ResourcePath)
	if resPath == "" {
		resPath = strings.TrimSpace(n.Config.TableName)
	}

	wm := read.watermarkOf(n)
	switch kind {
	case "postgres", "mysql":
		if !reSafeTblPath.MatchString(resPath) {
			return 0, "", 0, fmt.Errorf("invalid %s table path %q", kind, resPath)
		}
		address := sec.DSN
		if !sec.DeploymentAddress {
			var err error
			if address, err = relayedAddress(kind, sec.DSN, gate.relayTCP); err != nil {
				return 0, "", 0, NewAPIError(http.StatusBadRequest, "CONNECTOR_ADDRESS_INVALID", "connector %q cannot be used: %s", sec.Name, err)
			}
		}
		alias := "conn_" + kind + "_" + sanitizeViewIdent(n.ID)
		if err := readDatabase(ctx, db, kind, address, alias, func() error {
			return read.copyUnread(ctx, db, n.ID, tblName, "*", qualifyAttachedTable(alias, resPath), nil, wm, wm.column)
		}); err != nil {
			return 0, "", 0, fmt.Errorf("read %s connector %q: %w", kind, sec.Name, err)
		}
		return countTableRows(ctx, db, tblName), fmt.Sprintf("-- SOURCE CONNECTOR(%s) %s.%s", kind, sec.Name, resPath), 0, nil

	case "s3_parquet":
		if _, err := db.ExecContext(ctx, `LOAD httpfs`); err != nil {
			return 0, "", 0, fmt.Errorf("load httpfs extension: %w", err)
		}
		secName := "tmp_s3_" + sanitizeViewIdent(n.ID)
		endpointHost := sec.S3Endpoint
		useSSL := true
		if u, err := url.Parse(sec.S3Endpoint); err == nil && u.Host != "" {
			endpointHost = u.Host
			useSSL = u.Scheme == "https"
		}
		urlStyle := "vhost"
		if sec.S3PathStyle {
			urlStyle = "path"
		}
		region := sec.S3Region
		if region == "" {
			region = "us-east-1"
		}
		path := resPath
		if path == "" {
			path = sec.S3Prefix
		}
		uri := path
		if !strings.HasPrefix(uri, "s3://") {
			uri = fmt.Sprintf("s3://%s/%s", sec.S3Bucket, strings.TrimLeft(path, "/"))
		}
		// The bucket may become a part of the host name.
		if bucket, _, _ := strings.Cut(strings.TrimPrefix(uri, "s3://"), "/"); bucket == "" {
			return 0, "", 0, NewAPIError(http.StatusBadRequest, "CONNECTOR_ADDRESS_INVALID", "connector %q has no bucket", sec.Name)
		} else if !reBucket.MatchString(bucket) {
			return 0, "", 0, NewAPIError(http.StatusBadRequest, "CONNECTOR_ADDRESS_INVALID", "connector %q has an invalid bucket name", sec.Name)
		}
		if !sec.DeploymentAddress {
			address, password, err := gate.relayHTTP(useSSL)
			if err != nil {
				return 0, "", 0, err
			}
			useSSL = false // the relay adds TLS
			for _, setting := range [][2]string{
				{"httpfs_client_implementation", "httplib"}, // the other one goes past the proxy for hosts in NO_PROXY
				{"httpfs_connection_caching", "false"},      // the connections of other sources did not use the proxy
				{"http_proxy", address},
				{"http_proxy_username", relayUser},
				{"http_proxy_password", password},
			} {
				defer db.ExecContext(context.WithoutCancel(ctx), `RESET `+setting[0])
				if _, err := db.ExecContext(ctx, fmt.Sprintf(`SET %s = '%s'`, setting[0], setting[1])); err != nil {
					return 0, "", 0, fmt.Errorf("configure the relay to connector %q: %w", sec.Name, err)
				}
			}
		}
		secretSQL := fmt.Sprintf(`CREATE OR REPLACE TEMPORARY SECRET %s (TYPE S3, KEY_ID '%s', SECRET '%s', REGION '%s', ENDPOINT '%s', URL_STYLE '%s', USE_SSL %v)`,
			secName, escLit(sec.S3AccessKey), escLit(sec.S3SecretKey), escLit(region), escLit(endpointHost), urlStyle, useSSL)
		if _, err := db.ExecContext(ctx, secretSQL); err != nil {
			return 0, "", 0, fmt.Errorf("register temporary S3 secret: %w", err)
		}
		defer db.ExecContext(ctx, fmt.Sprintf(`DROP TEMPORARY SECRET IF EXISTS %s`, secName))

		format := strings.ToLower(strings.TrimSpace(n.Config.ConnectorFormat))
		if format == "" {
			switch {
			case strings.HasSuffix(strings.ToLower(uri), ".csv"):
				format = "csv"
			case strings.HasSuffix(strings.ToLower(uri), ".json"), strings.HasSuffix(strings.ToLower(uri), ".ndjson"):
				format = "json"
			default:
				format = "parquet"
			}
		}
		var readerFn string
		switch format {
		case "csv":
			readerFn = fmt.Sprintf("read_csv_auto('%s')", escLit(uri))
		case "json":
			readerFn = fmt.Sprintf("read_json_auto('%s')", escLit(uri))
		default:
			readerFn = fmt.Sprintf("read_parquet('%s')", escLit(uri))
		}
		if err := read.copyUnread(ctx, db, n.ID, tblName, "*", readerFn, nil, wm, wm.column); err != nil {
			return 0, "", 0, err
		}
		return countTableRows(ctx, db, tblName), fmt.Sprintf("-- SOURCE CONNECTOR(s3/%s) %s", format, sec.Name), 0, nil

	case "rest":
		targetURL := strings.TrimRight(sec.BaseURL, "/")
		if resPath != "" {
			targetURL = targetURL + "/" + strings.TrimLeft(resPath, "/")
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if err != nil {
			return 0, "", 0, err
		}
		if sec.AuthHeader != "" {
			httpReq.Header.Set("Authorization", sec.AuthHeader)
		}
		for k, v := range sec.Headers {
			httpReq.Header.Set(k, v)
		}
		if sec.DeploymentAddress {
			gate.deploymentHost = httpReq.URL.Host
		}
		cli := &http.Client{Timeout: 30 * time.Second, Transport: gate}
		resp, err := cli.Do(httpReq)
		if err != nil {
			var urlErr *url.Error
			if errors.As(err, &urlErr) {
				err = urlErr.Err // the URL may come from a secret
			}
			return 0, "", 0, fmt.Errorf("fetch REST connector %q: %w", sec.Name, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if err != nil {
			return 0, "", 0, err
		}
		if resp.StatusCode >= 400 {
			return 0, "", 0, fmt.Errorf("REST connector %q returned HTTP %d", sec.Name, resp.StatusCode)
		}
		rows, err := decodeRESTRows(body)
		if err != nil {
			return 0, "", 0, fmt.Errorf("decode REST connector %q: %w", sec.Name, err)
		}
		if err := loadJSONRowsIntoTempTable(ctx, db, jobDir, tblName, nil, rows); err != nil {
			return 0, "", 0, err
		}
		if err := read.keepUnread(ctx, db, n.ID, tblName, wm); err != nil {
			return 0, "", 0, err
		}
		return countTableRows(ctx, db, tblName), fmt.Sprintf("-- SOURCE CONNECTOR(rest) %s", sec.Name), 0, nil

	default:
		return 0, "", 0, fmt.Errorf("unsupported connector kind %q", kind)
	}
}

func (e *Engine) invokePythonTransform(
	ctx context.Context,
	req JobRequest,
	n *PipelineNode,
	inCols []string,
	inRows []map[string]any,
) ([]map[string]any, []string, error) {
	target, ok := req.PythonTargets[n.Config.RuntimeName]
	if !ok || strings.TrimSpace(target.BaseURL) == "" {
		return nil, nil, NewAPIError(http.StatusBadGateway, "PYTHON_RUNTIME_NOT_FOUND", "python runtime %q is not registered", n.Config.RuntimeName)
	}
	batchSize := n.Config.BatchSize
	if batchSize <= 0 || batchSize > 20000 {
		batchSize = 5000
	}
	timeout := time.Duration(n.Config.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	cli := &http.Client{Timeout: timeout}
	endpoint := strings.TrimRight(target.BaseURL, "/") + "/transforms/" + url.PathEscape(n.Config.FunctionRef)

	if len(inRows) == 0 {
		return []map[string]any{}, inCols, nil
	}
	mode := strings.ToUpper(strings.TrimSpace(n.Config.TransferMode))
	if mode == "S3_PARQUET" || ((mode == "" || mode == "AUTO") && len(inRows) >= 10000 && e.S3Exchange != nil) {
		if e.S3Exchange == nil {
			return nil, nil, NewAPIError(http.StatusServiceUnavailable, "S3_EXCHANGE_UNAVAILABLE",
				"S3_PARQUET transferMode requires S3 exchange configuration on pipeline-runner")
		}
		return e.S3Exchange.Exchange(ctx, cli, target, req, n, inCols, inRows)
	}
	var allOut []map[string]any
	for i := 0; i < len(inRows); i += batchSize {
		end := i + batchSize
		if end > len(inRows) {
			end = len(inRows)
		}
		payload := map[string]any{
			"ref":      n.Config.FunctionRef,
			"mode":     "JSON_BATCH",
			"ontology": req.Ontology,
			"params":   n.Config.Params,
			"rows":     inRows[i:end],
		}
		raw, _ := json.Marshal(payload)
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
		if err != nil {
			return nil, nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if target.Token != "" {
			httpReq.Header.Set("Authorization", "Bearer "+target.Token)
		}
		resp, err := cli.Do(httpReq)
		if err != nil {
			return nil, nil, fmt.Errorf("call python transform %s/%s: %w", n.Config.RuntimeName, n.Config.FunctionRef, err)
		}
		respBytes, rerr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if rerr != nil {
			return nil, nil, rerr
		}
		if resp.StatusCode >= 400 {
			return nil, nil, NewAPIError(http.StatusBadGateway, "PYTHON_TRANSFORM_FAILED", "python transform %s returned HTTP %d: %s", n.Config.FunctionRef, resp.StatusCode, strings.TrimSpace(string(respBytes)))
		}
		var parsed struct {
			Rows []map[string]any `json:"rows"`
		}
		if err := json.Unmarshal(respBytes, &parsed); err != nil {
			return nil, nil, fmt.Errorf("decode python transform response: %w", err)
		}
		allOut = append(allOut, parsed.Rows...)
	}

	outCols := inCols
	if len(allOut) > 0 {
		seen := map[string]bool{}
		outCols = make([]string, 0, len(allOut[0]))
		for k := range allOut[0] {
			if !seen[k] {
				seen[k] = true
				outCols = append(outCols, k)
			}
		}
		sort.Strings(outCols)
	}
	return allOut, outCols, nil
}

func (e *Engine) callbackMaterialize(
	ctx context.Context,
	req JobRequest,
	matReq MaterializeRequest,
) (*MaterializeResult, error) {
	matReq.RunID = req.RunID
	matReq.OrgID = req.OrgID
	matReq.Ontology = req.Ontology
	matReq.PipelineID = req.Definition.ID
	matReq.PipelineName = req.Definition.APIName
	matReq.TriggeredBy = req.TriggeredBy
	raw, err := json.Marshal(matReq)
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(req.CallbackURL, "/") + "/internal/pipelines/runs/" + url.PathEscape(req.RunID) + "/materialize"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if req.CallbackToken != "" {
		httpReq.Header.Set("Authorization", "Bearer "+req.CallbackToken)
	}
	cli := e.HTTP
	if cli == nil {
		cli = &http.Client{Timeout: 120 * time.Second}
	}
	resp, err := cli.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("callback OMS materialize: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("OMS materialize callback returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out MaterializeResult
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode OMS materialize response: %w", err)
	}
	return &out, nil
}

// --- SQL builders & DuckDB helpers ---

func sortDAG(def PipelineDefinition) ([]*PipelineNode, map[string][]string, error) {
	if len(def.Nodes) == 0 {
		return nil, nil, fmt.Errorf("pipeline has no nodes")
	}
	byID := map[string]*PipelineNode{}
	inDeg := map[string]int{}
	inputs := map[string][]string{}
	outputs := map[string][]string{}
	for i := range def.Nodes {
		n := &def.Nodes[i]
		byID[n.ID] = n
		inDeg[n.ID] = 0
	}
	seen := map[string]bool{}
	for _, ed := range def.Edges {
		if byID[ed.Source] == nil || byID[ed.Target] == nil || ed.Source == ed.Target {
			return nil, nil, fmt.Errorf("invalid edge %s -> %s", ed.Source, ed.Target)
		}
		k := ed.Source + "->" + ed.Target
		if seen[k] {
			continue
		}
		seen[k] = true
		outputs[ed.Source] = append(outputs[ed.Source], ed.Target)
		inputs[ed.Target] = append(inputs[ed.Target], ed.Source)
		inDeg[ed.Target]++
	}
	queue := []string{}
	for _, n := range def.Nodes {
		if inDeg[n.ID] == 0 {
			queue = append(queue, n.ID)
		}
	}
	sort.Strings(queue)
	order := make([]*PipelineNode, 0, len(def.Nodes))
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		order = append(order, byID[cur])
		nxts := append([]string(nil), outputs[cur]...)
		sort.Strings(nxts)
		for _, nxt := range nxts {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				queue = append(queue, nxt)
				sort.Strings(queue)
			}
		}
	}
	if len(order) != len(def.Nodes) {
		return nil, nil, fmt.Errorf("pipeline DAG contains a cycle")
	}
	return order, inputs, nil
}

func buildFilterSQL(inTbl, outTbl string, cfg NodeConfig) (string, error) {
	if !reSafeIdent.MatchString(cfg.Field) {
		return "", fmt.Errorf("invalid filter field %q", cfg.Field)
	}
	col := qIdent(cfg.Field)
	var cond string
	switch strings.ToLower(strings.TrimSpace(cfg.Op)) {
	case "eq", "":
		cond = fmt.Sprintf(`CAST(%s AS VARCHAR) = '%s'`, col, escLit(cfg.Value))
	case "neq":
		cond = fmt.Sprintf(`CAST(%s AS VARCHAR) <> '%s'`, col, escLit(cfg.Value))
	case "gt":
		cond = fmt.Sprintf(`TRY_CAST(%s AS DOUBLE) > TRY_CAST('%s' AS DOUBLE)`, col, escLit(cfg.Value))
	case "gte":
		cond = fmt.Sprintf(`TRY_CAST(%s AS DOUBLE) >= TRY_CAST('%s' AS DOUBLE)`, col, escLit(cfg.Value))
	case "lt":
		cond = fmt.Sprintf(`TRY_CAST(%s AS DOUBLE) < TRY_CAST('%s' AS DOUBLE)`, col, escLit(cfg.Value))
	case "lte":
		cond = fmt.Sprintf(`TRY_CAST(%s AS DOUBLE) <= TRY_CAST('%s' AS DOUBLE)`, col, escLit(cfg.Value))
	case "contains":
		cond = fmt.Sprintf(`CONTAINS(LOWER(CAST(%s AS VARCHAR)), LOWER('%s'))`, col, escLit(cfg.Value))
	case "starts_with":
		cond = fmt.Sprintf(`STARTS_WITH(LOWER(CAST(%s AS VARCHAR)), LOWER('%s'))`, col, escLit(cfg.Value))
	case "is_null":
		cond = fmt.Sprintf(`%s IS NULL`, col)
	case "not_null":
		cond = fmt.Sprintf(`%s IS NOT NULL`, col)
	case "in":
		lits := make([]string, 0, len(cfg.Values))
		for _, v := range cfg.Values {
			lits = append(lits, fmt.Sprintf(`'%s'`, escLit(v)))
		}
		if len(lits) == 0 {
			cond = "FALSE"
		} else {
			cond = fmt.Sprintf(`CAST(%s AS VARCHAR) IN (%s)`, col, strings.Join(lits, ", "))
		}
	default:
		return "", fmt.Errorf("unsupported filter operator %q", cfg.Op)
	}
	return fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT * FROM %s WHERE %s`, outTbl, inTbl, cond), nil
}

func buildJoinSQL(ctx context.Context, db *sql.DB, leftTbl, rightTbl, outTbl string, cfg NodeConfig) (string, error) {
	if !reSafeIdent.MatchString(cfg.LeftKey) || !reSafeIdent.MatchString(cfg.RightKey) {
		return "", fmt.Errorf("invalid join keys")
	}
	jt := "INNER JOIN"
	if strings.EqualFold(cfg.JoinType, "LEFT") {
		jt = "LEFT JOIN"
	}
	rightCols := cfg.SelectRightColumns
	if len(rightCols) == 0 {
		rightCols = tableColumnNames(ctx, db, rightTbl)
	}
	leftColsSet := map[string]bool{}
	for _, c := range tableColumnNames(ctx, db, leftTbl) {
		leftColsSet[c] = true
	}
	sel := []string{"l.*"}
	for _, rc := range rightCols {
		if !reSafeIdent.MatchString(rc) {
			continue
		}
		if rc == cfg.RightKey && cfg.RightPrefix == "" && leftColsSet[rc] {
			continue
		}
		alias := rc
		if cfg.RightPrefix != "" {
			alias = cfg.RightPrefix + rc
		} else if leftColsSet[rc] {
			alias = "right_" + rc
		}
		sel = append(sel, fmt.Sprintf(`r.%s AS %s`, qIdent(rc), qIdent(alias)))
	}
	return fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT %s FROM %s l %s %s r ON CAST(l.%s AS VARCHAR) = CAST(r.%s AS VARCHAR)`,
		outTbl, strings.Join(sel, ", "), leftTbl, jt, rightTbl, qIdent(cfg.LeftKey), qIdent(cfg.RightKey)), nil
}

func buildUnionSQL(upTbls []string, outTbl, mode string) string {
	op := "UNION ALL BY NAME"
	if strings.EqualFold(mode, "UNION") {
		op = "UNION BY NAME"
	}
	parts := make([]string, 0, len(upTbls))
	for _, t := range upTbls {
		parts = append(parts, fmt.Sprintf(`SELECT * FROM %s`, t))
	}
	return fmt.Sprintf(`CREATE TEMP TABLE %s AS %s`, outTbl, strings.Join(parts, " "+op+" "))
}

func buildDeriveSQL(inTbl, outTbl string, exprs []DeriveExpr) (string, error) {
	sel := []string{"*"}
	for _, ex := range exprs {
		if !reSafeIdent.MatchString(ex.OutputField) {
			return "", fmt.Errorf("invalid outputField %q", ex.OutputField)
		}
		outCol := qIdent(ex.OutputField)
		l := qIdent(ex.LeftField)
		r := qIdent(ex.RightField)
		var sqlExpr string
		switch strings.ToUpper(strings.TrimSpace(ex.Op)) {
		case "COALESCE":
			if ex.RightField != "" {
				sqlExpr = fmt.Sprintf(`COALESCE(%s, %s)`, l, r)
			} else {
				sqlExpr = fmt.Sprintf(`COALESCE(CAST(%s AS VARCHAR), '%s')`, l, escLit(ex.Literal))
			}
		case "CONCAT":
			if ex.RightField != "" {
				sqlExpr = fmt.Sprintf(`CONCAT(COALESCE(CAST(%s AS VARCHAR), ''), COALESCE(CAST(%s AS VARCHAR), ''))`, l, r)
			} else {
				sqlExpr = fmt.Sprintf(`CONCAT(COALESCE(CAST(%s AS VARCHAR), ''), '%s')`, l, escLit(ex.Literal))
			}
		case "UPPER":
			sqlExpr = fmt.Sprintf(`UPPER(CAST(%s AS VARCHAR))`, l)
		case "LOWER":
			sqlExpr = fmt.Sprintf(`LOWER(CAST(%s AS VARCHAR))`, l)
		case "ADD":
			sqlExpr = arithExpr("+", l, r, ex.Literal)
		case "SUB":
			sqlExpr = arithExpr("-", l, r, ex.Literal)
		case "MUL":
			sqlExpr = arithExpr("*", l, r, ex.Literal)
		case "DIV":
			sqlExpr = fmt.Sprintf(`CASE WHEN %s = 0 THEN NULL ELSE TRY_CAST(%s AS DOUBLE) / %s END`, rhsNum(r, ex.Literal), l, rhsNum(r, ex.Literal))
		case "LITERAL":
			sqlExpr = fmt.Sprintf(`'%s'`, escLit(ex.Literal))
		case "RENAME":
			sqlExpr = l
		case "CAST_TEXT":
			sqlExpr = fmt.Sprintf(`CAST(%s AS VARCHAR)`, l)
		case "CAST_NUM":
			sqlExpr = fmt.Sprintf(`TRY_CAST(%s AS DOUBLE)`, l)
		default:
			return "", fmt.Errorf("unsupported derive op %q", ex.Op)
		}
		sel = append(sel, fmt.Sprintf(`%s AS %s`, sqlExpr, outCol))
	}
	return fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT %s FROM %s`, outTbl, strings.Join(sel, ", "), inTbl), nil
}

func arithExpr(op, l, r, lit string) string {
	return fmt.Sprintf(`TRY_CAST(%s AS DOUBLE) %s %s`, l, op, rhsNum(r, lit))
}

func rhsNum(r, lit string) string {
	if r != `""` && lit == "" {
		return fmt.Sprintf(`TRY_CAST(%s AS DOUBLE)`, r)
	}
	return fmt.Sprintf(`TRY_CAST('%s' AS DOUBLE)`, escLit(lit))
}

func loadJSONRowsIntoTempTable(ctx context.Context, db *sql.DB, jobDir, tblName string, cols []string, rows []map[string]any) error {
	if len(rows) == 0 {
		if len(cols) == 0 {
			cols = []string{noColumns}
		}
		defs := make([]string, 0, len(cols))
		for _, c := range cols {
			if reSafeIdent.MatchString(c) {
				defs = append(defs, fmt.Sprintf(`%s VARCHAR`, qIdent(c)))
			}
		}
		if len(defs) == 0 {
			defs = []string{qIdent(noColumns) + ` VARCHAR`}
		}
		_, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TEMP TABLE %s (%s)`, tblName, strings.Join(defs, ", ")))
		return err
	}
	ndjsonPath := filepath.Join(jobDir, tblName+".ndjson")
	f, err := os.Create(ndjsonPath)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT * FROM read_json_auto('%s')`, tblName, escLit(ndjsonPath)))
	return err
}

// insertRowsIntoTempTable works completely in-memory with zero external file I/O (safe under enable_external_access=false).
func insertRowsIntoTempTable(ctx context.Context, db *sql.DB, tblName string, cols []string, rows []map[string]any) error {
	if len(cols) == 0 && len(rows) > 0 {
		for k := range rows[0] {
			cols = append(cols, k)
		}
		sort.Strings(cols)
	}
	if len(cols) == 0 {
		_, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TEMP TABLE %s (%s VARCHAR)`, tblName, qIdent(noColumns)))
		return err
	}
	colDefs := make([]string, 0, len(cols))
	colIdents := make([]string, 0, len(cols))
	placeholders := make([]string, 0, len(cols))
	for _, c := range cols {
		colDefs = append(colDefs, fmt.Sprintf(`%s %s`, qIdent(c), inferDuckDBColType(c, rows)))
		colIdents = append(colIdents, qIdent(c))
		placeholders = append(placeholders, "?")
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TEMP TABLE %s (%s)`, tblName, strings.Join(colDefs, ", "))); err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	stmt, err := db.PrepareContext(ctx, fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s)`,
		tblName, strings.Join(colIdents, ", "), strings.Join(placeholders, ", ")))
	if err != nil {
		return err
	}
	defer stmt.Close()
	vals := make([]any, len(cols))
	for _, r := range rows {
		for i, c := range cols {
			vals[i] = normalizeInsertValue(r[c])
		}
		if _, err := stmt.ExecContext(ctx, vals...); err != nil {
			return err
		}
	}
	return nil
}

func inferDuckDBColType(col string, rows []map[string]any) string {
	var seen string
	for _, r := range rows {
		v := r[col]
		if v == nil {
			continue
		}
		var t string
		switch v.(type) {
		case bool:
			t = "BOOLEAN"
		case int, int8, int16, int32, int64:
			t = "BIGINT"
		case float32, float64:
			t = "DOUBLE"
		default:
			t = "VARCHAR"
		}
		if seen == "" {
			seen = t
		} else if seen != t {
			if (seen == "BIGINT" && t == "DOUBLE") || (seen == "DOUBLE" && t == "BIGINT") {
				seen = "DOUBLE"
			} else {
				return "VARCHAR"
			}
		}
	}
	if seen == "" {
		return "VARCHAR"
	}
	return seen
}

func normalizeInsertValue(v any) any {
	switch x := v.(type) {
	case nil, bool, int, int64, float64, string:
		return x
	case int32:
		return int64(x)
	case float32:
		return float64(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	default:
		return JSONText(x)
	}
}

func queryTableRows(ctx context.Context, db *sql.DB, tblName string, limit int) ([]string, []map[string]any, error) {
	q := fmt.Sprintf(`SELECT * FROM %s`, tblName)
	if limit > 0 {
		q += fmt.Sprintf(` LIMIT %d`, limit)
	}
	return queryRows(ctx, db, q)
}

func queryRows(ctx context.Context, db *sql.DB, q string) ([]string, []map[string]any, error) {
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, nil, err
	}
	read, err := rowReader(rows)
	if err != nil {
		return nil, nil, err
	}
	out := []map[string]any{}
	for rows.Next() {
		vals, err := read()
		if err != nil {
			return nil, nil, err
		}
		m := make(map[string]any, len(cols))
		for i, c := range cols {
			m[c] = vals[i]
		}
		out = append(out, m)
	}
	return cols, out, rows.Err()
}

// QueryDataset scans an Apache Iceberg dataset snapshot into an ephemeral single-connection DuckDB
// instance, enforces `SET enable_external_access = false` (zero network / filesystem barrier), and
// executes a single validated read-only parameterized SELECT/WITH query over TEMP TABLE `iceberg_source`.
func (e *Engine) QueryDataset(ctx context.Context, req DatasetQueryRequest) (*DatasetQueryResult, error) {
	if e == nil || e.Iceberg == nil {
		return nil, NewAPIError(http.StatusServiceUnavailable, "ICEBERG_UNAVAILABLE", "iceberg catalog is not configured")
	}
	if strings.TrimSpace(req.Namespace) == "" || strings.TrimSpace(req.Dataset) == "" {
		return nil, NewAPIError(http.StatusBadRequest, "INVALID_REQUEST", "namespace and dataset are required")
	}
	if err := ValidateReadOnlySQL(req.SQL); err != nil {
		return nil, err
	}

	start := time.Now()
	branch := strings.TrimSpace(req.Branch)
	if branch == "" {
		branch = "main"
	}
	prev, err := e.Iceberg.ScanDataset(ctx, req.Namespace, req.Dataset, branch, int64(req.SnapshotID), 0)
	if err != nil {
		var apiErr *APIError
		if req.FallbackToMain && branch != "main" && errors.As(err, &apiErr) && apiErr.Code == "BRANCH_NOT_FOUND" {
			branch = "main"
			prev, err = e.Iceberg.ScanDataset(ctx, req.Namespace, req.Dataset, branch, int64(req.SnapshotID), 0)
		}
		if err != nil {
			return nil, err
		}
	}

	baseTmp := e.Cfg.TempBaseDir
	if baseTmp == "" {
		baseTmp = os.TempDir()
	}
	if err := os.MkdirAll(baseTmp, 0o755); err != nil {
		return nil, fmt.Errorf("create temp base dir: %w", err)
	}
	jobDir, err := os.MkdirTemp(baseTmp, "virtual-iceberg-*")
	if err != nil {
		return nil, fmt.Errorf("create query temp dir: %w", err)
	}
	defer os.RemoveAll(jobDir)
	spillDir := filepath.Join(jobDir, "spill")
	_ = os.MkdirAll(spillDir, 0o755)

	db, err := sql.Open("duckdb", "")
	if err != nil {
		return nil, fmt.Errorf("open duckdb: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := e.configureDuckDB(ctx, db, spillDir); err != nil {
		return nil, err
	}
	if err := loadJSONRowsIntoTempTable(ctx, db, jobDir, "iceberg_source", prev.Columns, prev.Rows); err != nil {
		return nil, fmt.Errorf("load iceberg snapshot into duckdb: %w", err)
	}
	if reSafeIdent.MatchString(req.Dataset) && req.Dataset != "iceberg_source" {
		_, _ = db.ExecContext(ctx, fmt.Sprintf(`CREATE OR REPLACE TEMP VIEW %s AS SELECT * FROM iceberg_source`, qIdent(req.Dataset)))
	}

	// HARD SECURITY BARRIER: disable all DuckDB filesystem, HTTP, S3, and external access before executing query SQL.
	if _, err := db.ExecContext(ctx, `SET enable_external_access = false`); err != nil {
		return nil, fmt.Errorf("enable DuckDB external-access sandbox: %w", err)
	}

	sqlText := strings.TrimSuffix(strings.TrimSpace(req.SQL), ";")
	rows, err := db.QueryContext(ctx, sqlText, req.Args...)
	if err != nil {
		return nil, NewAPIError(http.StatusBadRequest, "VIRTUAL_QUERY_FAILED", "duckdb query on iceberg dataset %q failed: %v", req.Dataset, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	read, err := rowReader(rows)
	if err != nil {
		return nil, err
	}
	outRows := [][]any{}
	for rows.Next() {
		row, err := read()
		if err != nil {
			return nil, err
		}
		outRows = append(outRows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &DatasetQueryResult{
		Dataset:    req.Dataset,
		Branch:     branch,
		SnapshotID: prev.SnapshotID,
		Columns:    cols,
		Rows:       outRows,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

func normalizeScanValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case []byte:
		return string(x)
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	case duckdb.Decimal:
		return x.Float64()
	case *duckdb.Decimal:
		if x == nil {
			return nil
		}
		return x.Float64()
	case *big.Int:
		if x == nil {
			return nil
		}
		if x.IsInt64() {
			return x.Int64()
		}
		f, _ := new(big.Float).SetInt(x).Float64()
		return f
	case big.Int:
		if x.IsInt64() {
			return x.Int64()
		}
		f, _ := new(big.Float).SetInt(&x).Float64()
		return f
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x)
		}
		return float64(x)
	default:
		return x
	}
}

func countTableRows(ctx context.Context, db *sql.DB, tblName string) int {
	var n int
	_ = db.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM %s`, tblName)).Scan(&n)
	return n
}

func tableColumnNames(ctx context.Context, db *sql.DB, tblName string) []string {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT * FROM %s LIMIT 0`, tblName))
	if err != nil {
		return nil
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	return cols
}

func decodeRESTRows(body []byte) ([]map[string]any, error) {
	var arr []map[string]any
	if err := json.Unmarshal(body, &arr); err == nil {
		return arr, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, err
	}
	for _, key := range []string{"data", "items", "rows", "records", "results"} {
		if list, ok := obj[key].([]any); ok {
			out := make([]map[string]any, 0, len(list))
			for _, it := range list {
				if m, ok := it.(map[string]any); ok {
					out = append(out, m)
				}
			}
			return out, nil
		}
	}
	return []map[string]any{obj}, nil
}

func safeTempTableName(prefix, nodeID string) string {
	return prefix + "_" + sanitizeViewIdent(nodeID)
}

func sanitizeViewIdent(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "n"
	}
	return out
}

func qualifyAttachedTable(alias, tablePath string) string {
	parts := strings.Split(tablePath, ".")
	if len(parts) == 2 {
		return fmt.Sprintf(`%s.%s.%s`, qIdent(alias), qIdent(parts[0]), qIdent(parts[1]))
	}
	return fmt.Sprintf(`%s.%s`, qIdent(alias), qIdent(tablePath))
}

func qIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func escLit(s string) string {
	return strings.ReplaceAll(s, `'`, `''`)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
