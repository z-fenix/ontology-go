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

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/arrow-go/v18/parquet"
	"github.com/apache/arrow-go/v18/parquet/compress"
	"github.com/apache/arrow-go/v18/parquet/pqarrow"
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

// IcebergParquetBackend is an optional streaming extension of IcebergBackend that avoids full-table
// Go slice materialization by exchanging local Zstd Parquet scratch files with the catalog manager.
type IcebergParquetBackend interface {
	WriteParquetWithOptions(
		ctx context.Context,
		orgID, ontology, namespace, dataset, branch, mode, schemaEvolution, runID string,
		parquetPath string,
		columns []string,
		types map[string]string,
		opts IcebergWriteOptions,
	) (snapshotID int64, rowsWritten int64, err error)
	ExportDatasetToParquet(
		ctx context.Context,
		namespace, dataset, branch string,
		snapshotID int64,
		destParquetPath string,
	) (schema []DatasetSchemaField, resolvedSnapshotID int64, rowCount int64, err error)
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
		case NodeAggregate:
			sqlStmt, err = buildAggregateSQL(nodeTables[ups[0]], tblName, n.Config)
			if err != nil {
				return nil, fmt.Errorf("aggregate node %q: %w", n.ID, err)
			}
			if _, err = db.ExecContext(ctx, sqlStmt); err != nil {
				return nil, fmt.Errorf("aggregate node %q: %w", n.ID, err)
			}
			outRows = countTableRows(ctx, db, tblName)
		case NodeWindow:
			sqlStmt, err = buildWindowSQL(nodeTables[ups[0]], tblName, n.Config)
			if err != nil {
				return nil, fmt.Errorf("window node %q: %w", n.ID, err)
			}
			if _, err = db.ExecContext(ctx, sqlStmt); err != nil {
				return nil, fmt.Errorf("window node %q: %w", n.ID, err)
			}
			outRows = countTableRows(ctx, db, tblName)
		case NodePivot, NodeUnpivot:
			sqlStmt, err = buildPivotOrUnpivotSQL(nodeTables[ups[0]], tblName, n.Kind, n.Config)
			if err != nil {
				return nil, fmt.Errorf("%s node %q: %w", n.Kind, n.ID, err)
			}
			if _, err = db.ExecContext(ctx, sqlStmt); err != nil {
				return nil, fmt.Errorf("%s node %q: %w", n.Kind, n.ID, err)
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
		case NodePython, NodeTransform:
			namedInputs := make([]NamedTableInput, 0, len(ups))
			totalUpRows := 0
			for _, u := range ups {
				cols, rows, rerr := queryTableRows(ctx, db, nodeTables[u], 0)
				if rerr != nil {
					return nil, fmt.Errorf("read input %q for %s node %q: %w", u, n.Kind, n.ID, rerr)
				}
				alias := strings.TrimSpace(n.Config.InputAliases[u])
				if alias == "" {
					alias = sanitizeTransformAlias(u)
				}
				namedInputs = append(namedInputs, NamedTableInput{
					NodeID:  u,
					Alias:   alias,
					Columns: cols,
					Rows:    rows,
				})
				totalUpRows += len(rows)
			}
			inRows = totalUpRows
			outRowsData, outCols, perr := e.invokeCodeTransform(ctx, req, n, namedInputs)
			if perr != nil {
				return nil, fmt.Errorf("%s node %q: %w", strings.ToLower(string(n.Kind)), n.ID, perr)
			}
			if err = insertRowsIntoTempTable(ctx, db, tblName, outCols, outRowsData); err != nil {
				return nil, fmt.Errorf("materialize %s node %q result: %w", strings.ToLower(string(n.Kind)), n.ID, err)
			}
			sqlStmt = fmt.Sprintf("-- %s transform %s/%s (%d inputs, %d -> %d rows)", n.Kind, n.Config.RuntimeName, n.Config.FunctionRef, len(namedInputs), totalUpRows, len(outRowsData))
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

	// PREVIEW MODE: sample rows from every OUTPUT node (plus primary previewRows) without writing to Iceberg or OMS.
	if isPreview {
		terminalTbl := ""
		outputPreviews := map[string][]map[string]any{}
		for idx, outNode := range outputNodes {
			ups := inputs[outNode.ID]
			if len(ups) == 0 {
				continue
			}
			upTbl := nodeTables[ups[0]]
			if idx == 0 {
				terminalTbl = upTbl
			}
			_, branchRows, berr := queryTableRows(ctx, db, upTbl, limit)
			if berr != nil {
				return nil, fmt.Errorf("sample preview output %q: %w", outNode.ID, berr)
			}
			outputPreviews[outNode.ID] = branchRows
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
		var outPrev map[string][]map[string]any
		if len(outputPreviews) > 0 {
			outPrev = outputPreviews
		}
		return &RunResult{
			Preview: &PreviewResult{
				PipelineID:      req.Definition.ID,
				PipelineName:    req.Definition.APIName,
				CompiledSQL:     compiledSQL,
				Columns:         cols,
				PreviewRows:     previewRows,
				OutputPreviews:  outPrev,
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
		Outputs:         []PipelineRunOutput{},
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
		for _, outNode := range outputNodes {
			tk := resolveOutputTargetKind(outNode)
			tName := outNode.Config.TargetObjectType
			br := ""
			wm := outNode.Config.WriteMode
			if tk == "ICEBERG_DATASET" {
				tName = outNode.Config.DatasetName
				br = strings.TrimSpace(outNode.Config.DatasetBranch)
				if br == "" {
					br = "main"
				}
				wm = strings.ToUpper(strings.TrimSpace(outNode.Config.DatasetWriteMode))
				if wm == "" {
					wm = "APPEND"
				}
			} else if wm == "" {
				wm = "UPSERT"
			}
			run.Outputs = append(run.Outputs, PipelineRunOutput{
				ID:            fmt.Sprintf("prout_%s_%s", req.RunID, sanitizeViewIdent(outNode.ID)),
				OrgID:         req.OrgID,
				RunID:         req.RunID,
				PipelineID:    req.Definition.ID,
				Ontology:      req.Ontology,
				NodeID:        outNode.ID,
				NodeLabel:     outNode.Label,
				TargetKind:    tk,
				TargetName:    tName,
				DatasetBranch: br,
				WriteMode:     wm,
				Status:        "BLOCKED_BY_QUALITY",
				ErrorMessage:  run.ErrorMessage,
				DurationMs:    run.DurationMs,
				CreatedAt:     fin,
			})
		}
		return &RunResult{Run: run, QuarantineRows: allQuarantine}, nil
	}
	progress, err := read.progress(ctx, db, watermarkAfter, req.Definition.WatermarkLookback)
	if err != nil {
		return nil, fmt.Errorf("record the rows that were read: %w", err)
	}

	reportedIcebergCommits := 0
	for _, outNode := range outputNodes {
		oStart := time.Now()
		ups := inputs[outNode.ID]
		if len(ups) == 0 {
			continue
		}
		upTbl := nodeTables[ups[0]]
		targetKind := resolveOutputTargetKind(outNode)

		switch targetKind {
		case "ICEBERG_DATASET":
			if e.Iceberg == nil {
				return nil, NewAPIError(http.StatusServiceUnavailable, "ICEBERG_UNAVAILABLE", "iceberg catalog manager is not configured")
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
			cowOpts := IcebergWriteOptions{
				MergeKeys:                outNode.Config.MergeKeys,
				DeleteWhen:               outNode.Config.DeleteWhen,
				PartialUpdate:            outNode.Config.PartialUpdate,
				BusinessKeys:             outNode.Config.BusinessKeys,
				OrderByColumn:            outNode.Config.OrderByColumn,
				CloseDeletedRows:         outNode.Config.CloseDeletedRows,
				ExpectedParentSnapshotID: outNode.Config.ExpectedParentSnapshotID,
				MemoryLimit:              e.Cfg.MemoryLimit,
				TempDir:                  jobDir,
			}

			var snapID, written, inRowCount int64
			var werr error
			if pqBackend, ok := e.Iceberg.(IcebergParquetBackend); ok {
				scratchPath := filepath.Join(jobDir, fmt.Sprintf("out_%s.parquet", sanitizeViewIdent(outNode.ID)))
				cols, types, exportedRows, eerr := exportTableToParquet(ctx, db, upTbl, scratchPath)
				if eerr != nil {
					return nil, fmt.Errorf("stream output node %q to parquet: %w", outNode.ID, eerr)
				}
				inRowCount = exportedRows
				parquetArg := scratchPath
				if len(cols) == 0 && exportedRows == 0 {
					parquetArg = ""
				}
				snapID, written, werr = pqBackend.WriteParquetWithOptions(
					ctx, req.OrgID, req.Ontology, req.CatalogNamespace,
					outNode.Config.DatasetName, branch, mode, evo, req.RunID,
					parquetArg, cols, types, cowOpts,
				)
			} else {
				cols, rows, qerr := queryTableRows(ctx, db, upTbl, 0)
				if qerr != nil {
					return nil, fmt.Errorf("read output node %q rows: %w", outNode.ID, qerr)
				}
				inRowCount = int64(len(rows))
				if len(rows) == 0 && slices.Equal(cols, []string{noColumns}) {
					cols = nil
				}
				types, terr := valueTypes(ctx, db, upTbl)
				if terr != nil {
					return nil, fmt.Errorf("read types of output node %q: %w", outNode.ID, terr)
				}
				if optBackend, ok := e.Iceberg.(IcebergOptionsBackend); ok {
					snapID, written, werr = optBackend.WriteRowsWithOptions(
						ctx, req.OrgID, req.Ontology, req.CatalogNamespace,
						outNode.Config.DatasetName, branch, mode, evo, req.RunID,
						cols, types, rows, cowOpts,
					)
				} else {
					snapID, written, werr = e.Iceberg.WriteRows(
						ctx, req.OrgID, req.Ontology, req.CatalogNamespace,
						outNode.Config.DatasetName, branch, mode, evo, req.RunID,
						cols, types, rows,
					)
				}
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
			durMs := int(time.Since(oStart).Milliseconds())
			run.Outputs = append(run.Outputs, PipelineRunOutput{
				ID:            fmt.Sprintf("prout_%s_%s", req.RunID, sanitizeViewIdent(outNode.ID)),
				OrgID:         req.OrgID,
				RunID:         req.RunID,
				PipelineID:    req.Definition.ID,
				Ontology:      req.Ontology,
				NodeID:        outNode.ID,
				NodeLabel:     outNode.Label,
				TargetKind:    "ICEBERG_DATASET",
				TargetName:    outNode.Config.DatasetName,
				DatasetBranch: branch,
				WriteMode:     mode,
				SnapshotID:    SnapshotID(snapID),
				InputRows:     inRowCount,
				OutputRows:    written,
				InsertedRows:  written,
				Status:        "SUCCEEDED",
				DurationMs:    durMs,
				CreatedAt:     time.Now().UTC(),
			})
			run.NodeMetrics = append(run.NodeMetrics, NodeMetric{
				NodeID:     outNode.ID,
				Kind:       outNode.Kind,
				Label:      outNode.Label,
				InputRows:  int(inRowCount),
				OutputRows: int(written),
				DurationMs: durMs,
				Status:     "OK",
			})
		default: // OBJECT_TYPE -> callback OMS internal materialize endpoint
			if run.TargetObjectType == "" {
				run.TargetObjectType = outNode.Config.TargetObjectType
			}
			if req.CallbackURL == "" {
				return nil, NewAPIError(http.StatusBadGateway, "CALLBACK_URL_MISSING", "OBJECT_TYPE materialization requires OMS callbackUrl")
			}
			out, qerr := read.oldestFirst(ctx, db, upTbl)
			if qerr != nil {
				return nil, fmt.Errorf("read output node %q rows: %w", outNode.ID, qerr)
			}
			var pendingCommits []IcebergCommitRef
			if reportedIcebergCommits < len(run.IcebergCommits) {
				pendingCommits = run.IcebergCommits[reportedIcebergCommits:]
				reportedIcebergCommits = len(run.IcebergCommits)
			}
			matRes, merr := e.callbackMaterialize(ctx, req, MaterializeRequest{
				TargetObjectType: outNode.Config.TargetObjectType,
				OutputNodeID:     outNode.ID,
				Rows:             out.rows,
				RowWatermarks:    out.watermarks,
				WatermarkType:    out.typ,
				LookbackKnown:    read.lookback.on() && read.complete,
				WatermarkAfter:   watermarkAfter,
				IcebergCommits:   pendingCommits,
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
			outStatus := matRes.Status
			if outStatus == "" {
				outStatus = "SUCCEEDED"
			}
			if matRes.Status == "BLOCKED_BY_QUALITY" {
				run.Status = "BLOCKED_BY_QUALITY"
				run.WatermarkAfter = run.WatermarkBefore
			}
			if len(matRes.QualityReport.Rules) > 0 {
				run.QualityReport = matRes.QualityReport
			}
			wm := outNode.Config.WriteMode
			if wm == "" {
				wm = "UPSERT"
			}
			durMs := int(time.Since(oStart).Milliseconds())
			run.Outputs = append(run.Outputs, PipelineRunOutput{
				ID:              fmt.Sprintf("prout_%s_%s", req.RunID, sanitizeViewIdent(outNode.ID)),
				OrgID:           req.OrgID,
				RunID:           req.RunID,
				PipelineID:      req.Definition.ID,
				Ontology:        req.Ontology,
				NodeID:          outNode.ID,
				NodeLabel:       outNode.Label,
				TargetKind:      "OBJECT_TYPE",
				TargetName:      outNode.Config.TargetObjectType,
				WriteMode:       wm,
				InputRows:       int64(len(out.rows)),
				OutputRows:      int64(matRes.OutputRows),
				InsertedRows:    int64(matRes.InsertedRows),
				UpdatedRows:     int64(matRes.UpdatedRows),
				QuarantinedRows: int64(matRes.QuarantinedRows),
				Status:          outStatus,
				DurationMs:      durMs,
				CreatedAt:       time.Now().UTC(),
			})
			run.NodeMetrics = append(run.NodeMetrics, NodeMetric{
				NodeID:     outNode.ID,
				Kind:       outNode.Kind,
				Label:      outNode.Label,
				InputRows:  len(out.rows),
				OutputRows: matRes.OutputRows,
				DurationMs: durMs,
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
		if incMode != "SNAPSHOT" {
			if pqBackend, ok := e.Iceberg.(IcebergParquetBackend); ok {
				srcParquet := filepath.Join(jobDir, tblName+".parquet")
				schema, snapID, rowCount, perr := pqBackend.ExportDatasetToParquet(ctx, req.CatalogNamespace, n.Config.DatasetName, branch, int64(n.Config.DatasetSnapshotID), srcParquet)
				if perr != nil {
					return 0, "", 0, perr
				}
				cols, types := datasetTypes(schema)
				if rowCount > 0 {
					if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT * FROM read_parquet('%s')`, tblName, escLit(srcParquet))); err != nil {
						return 0, "", 0, fmt.Errorf("load iceberg parquet %q into duckdb: %w", n.Config.DatasetName, err)
					}
				} else {
					if err := loadJSONRowsIntoTempTable(ctx, db, jobDir, tblName, cols, nil); err != nil {
						return 0, "", 0, err
					}
				}
				if err := setTypes(ctx, db, tblName, types); err != nil {
					return 0, "", 0, err
				}
				if incMode == "WATERMARK" {
					if err := read.keepUnread(ctx, db, n.ID, tblName, wm); err != nil {
						return 0, "", 0, err
					}
				}
				return countTableRows(ctx, db, tblName), fmt.Sprintf("-- SOURCE ICEBERG_DATASET %s@%s (snap=%d)", n.Config.DatasetName, branch, snapID), snapID, nil
			}
		}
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

func (e *Engine) invokeCodeTransform(
	ctx context.Context,
	req JobRequest,
	n *PipelineNode,
	inputs []NamedTableInput,
) ([]map[string]any, []string, error) {
	target, ok := req.PythonTargets[n.Config.RuntimeName]
	if !ok || strings.TrimSpace(target.BaseURL) == "" {
		return nil, nil, NewAPIError(http.StatusBadGateway, "PYTHON_RUNTIME_NOT_FOUND", "transform runtime %q is not registered", n.Config.RuntimeName)
	}
	if len(inputs) == 0 {
		return []map[string]any{}, nil, nil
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

	totalRows := 0
	for _, inp := range inputs {
		totalRows += len(inp.Rows)
	}
	if len(inputs) == 1 && len(inputs[0].Rows) == 0 {
		return []map[string]any{}, inputs[0].Columns, nil
	}

	mode := strings.ToUpper(strings.TrimSpace(n.Config.TransferMode))
	if mode == "S3_PARQUET" || ((mode == "" || mode == "AUTO") && totalRows >= 10000 && e.S3Exchange != nil) {
		if e.S3Exchange == nil {
			return nil, nil, NewAPIError(http.StatusServiceUnavailable, "S3_EXCHANGE_UNAVAILABLE",
				"S3_PARQUET transferMode requires S3 exchange configuration on pipeline-runner")
		}
		return e.S3Exchange.ExchangeMulti(ctx, cli, target, req, n, inputs)
	}

	var allOut []map[string]any
	if len(inputs) == 1 {
		inRows := inputs[0].Rows
		alias0 := inputs[0].Alias
		for i := 0; i < len(inRows); i += batchSize {
			end := i + batchSize
			if end > len(inRows) {
				end = len(inRows)
			}
			chunk := inRows[i:end]
			payload := map[string]any{
				"ref":      n.Config.FunctionRef,
				"mode":     "JSON_BATCH",
				"ontology": req.Ontology,
				"params":   n.Config.Params,
				"rows":     chunk,
				"inputs":   map[string]any{alias0: chunk},
			}
			batchOut, err := postJSONTransform(ctx, cli, endpoint, target.Token, n.Config.RuntimeName, n.Config.FunctionRef, payload)
			if err != nil {
				return nil, nil, err
			}
			allOut = append(allOut, batchOut...)
		}
	} else {
		inputsMap := make(map[string]any, len(inputs))
		for _, inp := range inputs {
			rows := inp.Rows
			if rows == nil {
				rows = []map[string]any{}
			}
			inputsMap[inp.Alias] = rows
		}
		primaryRows := inputs[0].Rows
		if primaryRows == nil {
			primaryRows = []map[string]any{}
		}
		payload := map[string]any{
			"ref":      n.Config.FunctionRef,
			"mode":     "JSON_BATCH",
			"ontology": req.Ontology,
			"params":   n.Config.Params,
			"rows":     primaryRows,
			"inputs":   inputsMap,
		}
		batchOut, err := postJSONTransform(ctx, cli, endpoint, target.Token, n.Config.RuntimeName, n.Config.FunctionRef, payload)
		if err != nil {
			return nil, nil, err
		}
		allOut = batchOut
	}

	outCols := inputs[0].Columns
	if len(allOut) > 0 {
		seen := map[string]bool{}
		outCols = make([]string, 0, len(allOut[0]))
		for _, r := range allOut {
			for k := range r {
				if !seen[k] {
					seen[k] = true
					outCols = append(outCols, k)
				}
			}
		}
		sort.Strings(outCols)
	}
	return allOut, outCols, nil
}

func postJSONTransform(
	ctx context.Context,
	cli *http.Client,
	endpoint, token, runtimeName, funcRef string,
	payload map[string]any,
) ([]map[string]any, error) {
	raw, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := cli.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("call transform %s/%s: %w", runtimeName, funcRef, err)
	}
	respBytes, rerr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	resp.Body.Close()
	if rerr != nil {
		return nil, rerr
	}
	if resp.StatusCode >= 400 {
		return nil, NewAPIError(http.StatusBadGateway, "PYTHON_TRANSFORM_FAILED", "transform %s returned HTTP %d: %s", funcRef, resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	var parsed struct {
		Rows []map[string]any `json:"rows"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, fmt.Errorf("decode transform response: %w", err)
	}
	return parsed.Rows, nil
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
	joinKind := strings.ToUpper(strings.TrimSpace(cfg.JoinType))
	if joinKind == "" {
		joinKind = "INNER"
	}
	if joinKind == "SEMI" || joinKind == "ANTI" {
		neg := ""
		if joinKind == "ANTI" {
			neg = "NOT "
		}
		return fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT l.* FROM %s l WHERE %sEXISTS (SELECT 1 FROM %s r WHERE CAST(l.%s AS VARCHAR) = CAST(r.%s AS VARCHAR))`,
			outTbl, leftTbl, neg, rightTbl, qIdent(cfg.LeftKey), qIdent(cfg.RightKey)), nil
	}
	var jt string
	switch joinKind {
	case "INNER":
		jt = "INNER JOIN"
	case "LEFT":
		jt = "LEFT JOIN"
	case "RIGHT":
		jt = "RIGHT JOIN"
	case "FULL":
		jt = "FULL OUTER JOIN"
	default:
		return "", fmt.Errorf("unsupported joinType %q", cfg.JoinType)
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
		if rc == cfg.RightKey && cfg.RightPrefix == "" && leftColsSet[rc] && (joinKind == "INNER" || joinKind == "LEFT") {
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

func normalizeAggregateOp(op string) string {
	u := strings.ToUpper(strings.TrimSpace(op))
	if u == "COUNTDISTINCT" {
		return "COUNT_DISTINCT"
	}
	return u
}

func buildAggregateSQL(inTbl, outTbl string, cfg NodeConfig) (string, error) {
	if len(cfg.Aggregations) == 0 {
		return "", fmt.Errorf("AGGREGATE requires at least one aggregation expression")
	}
	var sel, grp []string
	for _, g := range cfg.GroupBy {
		g = strings.TrimSpace(g)
		if !reSafeIdent.MatchString(g) {
			return "", fmt.Errorf("invalid groupBy column %q", g)
		}
		sel = append(sel, qIdent(g))
		grp = append(grp, qIdent(g))
	}
	for _, ag := range cfg.Aggregations {
		outField := strings.TrimSpace(ag.OutputField)
		if !reSafeIdent.MatchString(outField) {
			return "", fmt.Errorf("invalid outputField %q", ag.OutputField)
		}
		op := normalizeAggregateOp(ag.Op)
		f := strings.TrimSpace(ag.Field)
		var expr string
		switch op {
		case "COUNT":
			if f == "" || f == "*" {
				expr = "COUNT(*)"
			} else {
				if !reSafeIdent.MatchString(f) {
					return "", fmt.Errorf("invalid COUNT field %q", ag.Field)
				}
				expr = fmt.Sprintf("COUNT(%s)", qIdent(f))
			}
		case "COUNT_DISTINCT":
			if !reSafeIdent.MatchString(f) {
				return "", fmt.Errorf("invalid COUNT_DISTINCT field %q", ag.Field)
			}
			expr = fmt.Sprintf("COUNT(DISTINCT %s)", qIdent(f))
		case "SUM", "AVG":
			if !reSafeIdent.MatchString(f) {
				return "", fmt.Errorf("invalid %s field %q", op, ag.Field)
			}
			expr = fmt.Sprintf("%s(TRY_CAST(%s AS DOUBLE))", op, qIdent(f))
		case "MIN", "MAX":
			if !reSafeIdent.MatchString(f) {
				return "", fmt.Errorf("invalid %s field %q", op, ag.Field)
			}
			expr = fmt.Sprintf("%s(%s)", op, qIdent(f))
		case "PERCENTILE":
			if !reSafeIdent.MatchString(f) {
				return "", fmt.Errorf("invalid PERCENTILE field %q", ag.Field)
			}
			pct := 0.5
			if ag.Percentile != nil {
				pct = *ag.Percentile
			}
			if pct < 0 || pct > 1 {
				return "", fmt.Errorf("PERCENTILE must be in [0, 1], got %v", pct)
			}
			expr = fmt.Sprintf("QUANTILE_CONT(TRY_CAST(%s AS DOUBLE), %g)", qIdent(f), pct)
		default:
			return "", fmt.Errorf("unsupported aggregate op %q", ag.Op)
		}
		sel = append(sel, fmt.Sprintf("%s AS %s", expr, qIdent(outField)))
	}
	grpClause := ""
	if len(grp) > 0 {
		grpClause = " GROUP BY " + strings.Join(grp, ", ")
	}
	return fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT %s FROM %s%s`, outTbl, strings.Join(sel, ", "), inTbl, grpClause), nil
}

func buildWindowOverSQL(partBy []string, orderBy []WindowOrderField, prec, foll *int) (string, error) {
	var parts []string
	if len(partBy) > 0 {
		ps := make([]string, len(partBy))
		for i, p := range partBy {
			p = strings.TrimSpace(p)
			if !reSafeIdent.MatchString(p) {
				return "", fmt.Errorf("invalid partitionBy column %q", p)
			}
			ps[i] = qIdent(p)
		}
		parts = append(parts, "PARTITION BY "+strings.Join(ps, ", "))
	}
	if len(orderBy) > 0 {
		os := make([]string, len(orderBy))
		for i, ob := range orderBy {
			f := strings.TrimSpace(ob.Field)
			if !reSafeIdent.MatchString(f) {
				return "", fmt.Errorf("invalid windowOrderBy field %q", ob.Field)
			}
			dir := "ASC"
			if strings.EqualFold(strings.TrimSpace(ob.Direction), "DESC") {
				dir = "DESC"
			}
			os[i] = qIdent(f) + " " + dir
		}
		parts = append(parts, "ORDER BY "+strings.Join(os, ", "))
	}
	if prec != nil || foll != nil {
		p := 0
		if prec != nil {
			p = *prec
		}
		f := 0
		if foll != nil {
			f = *foll
		}
		lo := "CURRENT ROW"
		if p > 0 {
			lo = fmt.Sprintf("%d PRECEDING", p)
		}
		hi := "CURRENT ROW"
		if f > 0 {
			hi = fmt.Sprintf("%d FOLLOWING", f)
		}
		parts = append(parts, fmt.Sprintf("ROWS BETWEEN %s AND %s", lo, hi))
	}
	return strings.Join(parts, " "), nil
}

func buildWindowSQL(inTbl, outTbl string, cfg NodeConfig) (string, error) {
	wMode := strings.ToUpper(strings.TrimSpace(cfg.WindowMode))
	isDedup := wMode == "DEDUPLICATE" || (wMode == "" && len(cfg.Windows) == 1 && strings.EqualFold(strings.TrimSpace(cfg.Windows[0].Fn), "DEDUPLICATE"))
	if isDedup {
		if len(cfg.PartitionBy) == 0 {
			return "", fmt.Errorf("WINDOW DEDUPLICATE requires non-empty partitionBy")
		}
		over, err := buildWindowOverSQL(cfg.PartitionBy, cfg.WindowOrderBy, nil, nil)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT * EXCLUDE (_onto_rn) FROM (SELECT *, ROW_NUMBER() OVER (%s) AS _onto_rn FROM %s) WHERE _onto_rn = 1`,
			outTbl, over, inTbl), nil
	}
	if len(cfg.Windows) == 0 {
		return "", fmt.Errorf("WINDOW requires at least one window expression")
	}
	sel := []string{"*"}
	for _, wx := range cfg.Windows {
		outField := strings.TrimSpace(wx.OutputField)
		if !reSafeIdent.MatchString(outField) {
			return "", fmt.Errorf("invalid window outputField %q", wx.OutputField)
		}
		fn := strings.ToUpper(strings.TrimSpace(wx.Fn))
		f := strings.TrimSpace(wx.Field)
		var expr string
		switch fn {
		case "ROW_NUMBER", "RANK", "DENSE_RANK":
			over, err := buildWindowOverSQL(cfg.PartitionBy, cfg.WindowOrderBy, nil, nil)
			if err != nil {
				return "", err
			}
			expr = fmt.Sprintf("%s() OVER (%s)", fn, over)
		case "LAG", "LEAD":
			if !reSafeIdent.MatchString(f) {
				return "", fmt.Errorf("invalid %s field %q", fn, wx.Field)
			}
			over, err := buildWindowOverSQL(cfg.PartitionBy, cfg.WindowOrderBy, nil, nil)
			if err != nil {
				return "", err
			}
			off := wx.Offset
			if off <= 0 {
				off = 1
			}
			if wx.DefaultValue != "" {
				expr = fmt.Sprintf("%s(CAST(%s AS VARCHAR), %d, '%s') OVER (%s)", fn, qIdent(f), off, escLit(wx.DefaultValue), over)
			} else {
				expr = fmt.Sprintf("%s(%s, %d) OVER (%s)", fn, qIdent(f), off, over)
			}
		case "SUM", "AVG":
			if !reSafeIdent.MatchString(f) {
				return "", fmt.Errorf("invalid %s field %q", fn, wx.Field)
			}
			over, err := buildWindowOverSQL(cfg.PartitionBy, cfg.WindowOrderBy, wx.FramePreceding, wx.FrameFollowing)
			if err != nil {
				return "", err
			}
			expr = fmt.Sprintf("%s(TRY_CAST(%s AS DOUBLE)) OVER (%s)", fn, qIdent(f), over)
		case "MIN", "MAX":
			if !reSafeIdent.MatchString(f) {
				return "", fmt.Errorf("invalid %s field %q", fn, wx.Field)
			}
			over, err := buildWindowOverSQL(cfg.PartitionBy, cfg.WindowOrderBy, wx.FramePreceding, wx.FrameFollowing)
			if err != nil {
				return "", err
			}
			expr = fmt.Sprintf("%s(%s) OVER (%s)", fn, qIdent(f), over)
		case "COUNT":
			arg := "*"
			if f != "" && f != "*" {
				if !reSafeIdent.MatchString(f) {
					return "", fmt.Errorf("invalid COUNT field %q", wx.Field)
				}
				arg = qIdent(f)
			}
			over, err := buildWindowOverSQL(cfg.PartitionBy, cfg.WindowOrderBy, wx.FramePreceding, wx.FrameFollowing)
			if err != nil {
				return "", err
			}
			expr = fmt.Sprintf("COUNT(%s) OVER (%s)", arg, over)
		default:
			return "", fmt.Errorf("unsupported window function %q", wx.Fn)
		}
		sel = append(sel, fmt.Sprintf("%s AS %s", expr, qIdent(outField)))
	}
	return fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT %s FROM %s`, outTbl, strings.Join(sel, ", "), inTbl), nil
}

func safePivotColumnAlias(v string) string {
	if reSafeIdent.MatchString(v) {
		return v
	}
	var b strings.Builder
	for _, r := range strings.TrimSpace(v) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), "_")
	if s == "" {
		return "pivot_val"
	}
	if s[0] >= '0' && s[0] <= '9' {
		s = "v_" + s
	}
	if len(s) > 62 {
		s = s[:62]
	}
	return s
}

func buildPivotOrUnpivotSQL(inTbl, outTbl string, kind NodeKind, cfg NodeConfig) (string, error) {
	pm := strings.ToUpper(strings.TrimSpace(cfg.PivotMode))
	if pm == "" {
		if kind == NodeUnpivot {
			pm = "UNPIVOT"
		} else {
			pm = "PIVOT"
		}
	}
	switch pm {
	case "PIVOT":
		if !reSafeIdent.MatchString(strings.TrimSpace(cfg.PivotOnField)) {
			return "", fmt.Errorf("invalid pivotOnField %q", cfg.PivotOnField)
		}
		if !reSafeIdent.MatchString(strings.TrimSpace(cfg.PivotValueField)) {
			return "", fmt.Errorf("invalid pivotValueField %q", cfg.PivotValueField)
		}
		if len(cfg.PivotValues) == 0 {
			return "", fmt.Errorf("PIVOT requires at least one pivotValues entry")
		}
		var sel, grp []string
		for _, g := range cfg.PivotGroupBy {
			g = strings.TrimSpace(g)
			if !reSafeIdent.MatchString(g) {
				return "", fmt.Errorf("invalid pivotGroupBy column %q", g)
			}
			sel = append(sel, qIdent(g))
			grp = append(grp, qIdent(g))
		}
		agg := strings.ToUpper(strings.TrimSpace(cfg.PivotAgg))
		if agg == "" {
			agg = "SUM"
		}
		for _, pv := range cfg.PivotValues {
			colAlias := safePivotColumnAlias(pv)
			cond := fmt.Sprintf("CAST(%s AS VARCHAR) = '%s'", qIdent(strings.TrimSpace(cfg.PivotOnField)), escLit(pv))
			var expr string
			switch agg {
			case "COUNT":
				expr = fmt.Sprintf("COUNT(*) FILTER (WHERE %s)", cond)
			case "FIRST", "MIN", "MAX":
				fn := agg
				if fn == "FIRST" {
					fn = "MIN"
				}
				expr = fmt.Sprintf("%s(CASE WHEN %s THEN %s END)", fn, cond, qIdent(strings.TrimSpace(cfg.PivotValueField)))
			case "SUM", "AVG":
				expr = fmt.Sprintf("%s(CASE WHEN %s THEN TRY_CAST(%s AS DOUBLE) END)", agg, cond, qIdent(strings.TrimSpace(cfg.PivotValueField)))
			default:
				return "", fmt.Errorf("unsupported pivotAgg %q", cfg.PivotAgg)
			}
			sel = append(sel, fmt.Sprintf("%s AS %s", expr, qIdent(colAlias)))
		}
		grpClause := ""
		if len(grp) > 0 {
			grpClause = " GROUP BY " + strings.Join(grp, ", ")
		}
		return fmt.Sprintf(`CREATE TEMP TABLE %s AS SELECT %s FROM %s%s`, outTbl, strings.Join(sel, ", "), inTbl, grpClause), nil

	case "UNPIVOT":
		if len(cfg.UnpivotValueColumns) == 0 {
			return "", fmt.Errorf("UNPIVOT requires at least one unpivotValueColumns entry")
		}
		nameCol := strings.TrimSpace(cfg.UnpivotNameColumn)
		if nameCol == "" {
			nameCol = "metric_name"
		}
		if !reSafeIdent.MatchString(nameCol) {
			return "", fmt.Errorf("invalid unpivotNameColumn %q", nameCol)
		}
		valCol := strings.TrimSpace(cfg.UnpivotValueColumn)
		if valCol == "" {
			valCol = "metric_value"
		}
		if !reSafeIdent.MatchString(valCol) {
			return "", fmt.Errorf("invalid unpivotValueColumn %q", valCol)
		}
		var keepSel []string
		for _, k := range cfg.UnpivotKeepColumns {
			k = strings.TrimSpace(k)
			if !reSafeIdent.MatchString(k) {
				return "", fmt.Errorf("invalid unpivotKeepColumns entry %q", k)
			}
			keepSel = append(keepSel, qIdent(k))
		}
		branches := make([]string, 0, len(cfg.UnpivotValueColumns))
		for _, vc := range cfg.UnpivotValueColumns {
			vc = strings.TrimSpace(vc)
			if !reSafeIdent.MatchString(vc) {
				return "", fmt.Errorf("invalid unpivotValueColumns entry %q", vc)
			}
			parts := append([]string(nil), keepSel...)
			parts = append(parts, fmt.Sprintf("'%s' AS %s", escLit(vc), qIdent(nameCol)))
			parts = append(parts, fmt.Sprintf("CAST(%s AS VARCHAR) AS %s", qIdent(vc), qIdent(valCol)))
			branches = append(branches, fmt.Sprintf("SELECT %s FROM %s", strings.Join(parts, ", "), inTbl))
		}
		return fmt.Sprintf(`CREATE TEMP TABLE %s AS %s`, outTbl, strings.Join(branches, " UNION ALL ")), nil
	default:
		return "", fmt.Errorf("unsupported pivotMode %q", cfg.PivotMode)
	}
}

func resolveOutputTargetKind(outNode *PipelineNode) string {
	tk := strings.ToUpper(strings.TrimSpace(outNode.Config.TargetKind))
	if tk == "" {
		if outNode.Config.DatasetName != "" && outNode.Config.TargetObjectType == "" {
			return "ICEBERG_DATASET"
		}
		return "OBJECT_TYPE"
	}
	return tk
}

func sanitizeTransformAlias(s string) string {
	out := sanitizeViewIdent(s)
	if out == "" {
		return "input"
	}
	if out[0] >= '0' && out[0] <= '9' {
		return "in_" + out
	}
	return out
}

// exportTableToParquet streams rows from a DuckDB temp table into a local Zstd Parquet file in bounded
// 4,096-row Arrow record batches. This operates purely over the Go sql.Rows cursor so the DuckDB session
// keeps enable_external_access=false intact while avoiding full-table Go memory materialization.
func exportTableToParquet(ctx context.Context, db *sql.DB, tblName, destPath string) ([]string, map[string]string, int64, error) {
	colTypes, err := valueTypes(ctx, db, tblName)
	if err != nil {
		return nil, nil, 0, err
	}
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT * FROM %s`, tblName))
	if err != nil {
		return nil, nil, 0, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, nil, 0, err
	}
	read, err := rowReader(rows)
	if err != nil {
		return nil, nil, 0, err
	}

	if slices.Equal(cols, []string{noColumns}) {
		if !rows.Next() {
			return nil, map[string]string{}, 0, rows.Err()
		}
	}

	arrowFields := make([]arrow.Field, 0, len(cols))
	for _, c := range cols {
		var dt arrow.DataType
		switch colTypes[c] {
		case "BOOLEAN":
			dt = arrow.FixedWidthTypes.Boolean
		case "BIGINT":
			dt = arrow.PrimitiveTypes.Int64
		case "DOUBLE":
			dt = arrow.PrimitiveTypes.Float64
		default:
			dt = arrow.BinaryTypes.String
		}
		arrowFields = append(arrowFields, arrow.Field{Name: c, Type: dt, Nullable: true})
	}
	sc := arrow.NewSchema(arrowFields, nil)
	f, err := os.Create(destPath)
	if err != nil {
		return nil, nil, 0, err
	}
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	props := parquet.NewWriterProperties(parquet.WithCompression(compress.Codecs.Zstd))
	w, err := pqarrow.NewFileWriter(sc, f, props, pqarrow.DefaultWriterProps())
	if err != nil {
		return nil, nil, 0, err
	}

	const chunkRows = 4096
	alloc := memory.DefaultAllocator
	rb := array.NewRecordBuilder(alloc, sc)
	buffered := 0
	var total int64

	flush := func() error {
		if buffered == 0 {
			return nil
		}
		rec := rb.NewRecord()
		err := w.Write(rec)
		rec.Release()
		buffered = 0
		return err
	}

	for rows.Next() {
		vals, rerr := read()
		if rerr != nil {
			rb.Release()
			_ = w.Close()
			return nil, nil, 0, rerr
		}
		for i := range cols {
			appendExportArrowValue(rb.Field(i), vals[i])
		}
		buffered++
		total++
		if buffered >= chunkRows {
			if ferr := flush(); ferr != nil {
				rb.Release()
				_ = w.Close()
				return nil, nil, 0, ferr
			}
		}
	}
	if err := rows.Err(); err != nil {
		rb.Release()
		_ = w.Close()
		return nil, nil, 0, err
	}
	if err := flush(); err != nil {
		rb.Release()
		_ = w.Close()
		return nil, nil, 0, err
	}
	rb.Release()
	if err := w.Close(); err != nil {
		return nil, nil, 0, err
	}
	// pqarrow.FileWriter.Close closes the underlying io.Closer (f) automatically.
	f = nil
	return cols, colTypes, total, nil
}

func appendExportArrowValue(b array.Builder, v any) {
	if v == nil {
		b.AppendNull()
		return
	}
	switch tb := b.(type) {
	case *array.BooleanBuilder:
		switch x := v.(type) {
		case bool:
			tb.Append(x)
		case string:
			tb.Append(strings.EqualFold(strings.TrimSpace(x), "true") || strings.TrimSpace(x) == "1")
		default:
			tb.AppendNull()
		}
	case *array.Int64Builder:
		switch x := v.(type) {
		case int:
			tb.Append(int64(x))
		case int32:
			tb.Append(int64(x))
		case int64:
			tb.Append(x)
		case float32:
			tb.Append(int64(x))
		case float64:
			tb.Append(int64(x))
		default:
			tb.AppendNull()
		}
	case *array.Float64Builder:
		switch x := v.(type) {
		case float64:
			tb.Append(x)
		case float32:
			tb.Append(float64(x))
		case int:
			tb.Append(float64(x))
		case int32:
			tb.Append(float64(x))
		case int64:
			tb.Append(float64(x))
		default:
			tb.AppendNull()
		}
	case *array.StringBuilder:
		switch x := v.(type) {
		case string:
			tb.Append(x)
		case []byte:
			tb.Append(string(x))
		default:
			tb.Append(canonicalScalarString(x))
		}
	default:
		b.AppendNull()
	}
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
