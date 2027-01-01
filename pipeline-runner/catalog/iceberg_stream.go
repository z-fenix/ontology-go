package catalog

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/arrow-go/v18/parquet"
	"github.com/apache/arrow-go/v18/parquet/compress"
	"github.com/apache/arrow-go/v18/parquet/file"
	"github.com/apache/arrow-go/v18/parquet/pqarrow"
	"github.com/apache/iceberg-go"
	"github.com/apache/iceberg-go/catalog"
	"github.com/apache/iceberg-go/table"

	"github.com/acme/ontology/pipeline-runner/engine"
)

const parquetStreamBatchSize = 4096

// ExportDatasetToParquet streams an Iceberg dataset snapshot batch-by-batch into a local Zstd Parquet file
// with constant bounded memory (never materializing full table rows in Go).
func (m *Manager) ExportDatasetToParquet(
	ctx context.Context,
	namespace, dataset, branch string,
	snapshotID int64,
	destParquetPath string,
) ([]engine.DatasetSchemaField, int64, int64, error) {
	tbl, err := m.loadTable(ctx, namespace, dataset)
	if err != nil {
		return nil, 0, 0, err
	}
	schemaFields := schemaToFields(tbl.Schema())
	var scan *table.Scan
	var resolvedSnapID int64
	switch {
	case snapshotID > 0:
		if tbl.SnapshotByID(snapshotID) == nil {
			return nil, 0, 0, engine.NewAPIError(http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "snapshot %d not found in dataset %q", snapshotID, dataset)
		}
		scan = tbl.Scan(table.WithSnapshotID(snapshotID))
		resolvedSnapID = snapshotID
	case branch != "":
		snap := tbl.SnapshotByName(branch)
		if snap == nil {
			if branch == table.MainBranch && tbl.CurrentSnapshot() == nil {
				return schemaFields, 0, 0, nil
			}
			return nil, 0, 0, engine.NewAPIError(http.StatusNotFound, "BRANCH_NOT_FOUND", "branch %q not found in dataset %q", branch, dataset)
		}
		scan, err = tbl.Scan().UseRef(branch)
		if err != nil {
			return nil, 0, 0, err
		}
		resolvedSnapID = snap.SnapshotID
	default:
		cur := tbl.CurrentSnapshot()
		if cur == nil {
			return schemaFields, 0, 0, nil
		}
		scan = tbl.Scan()
		resolvedSnapID = cur.SnapshotID
	}

	written, err := exportScanToParquet(ctx, scan, tbl.Schema(), destParquetPath)
	if err != nil {
		return nil, 0, 0, err
	}
	return schemaFields, resolvedSnapID, written, nil
}

func exportScanToParquet(ctx context.Context, scan *table.Scan, iceSchema *iceberg.Schema, destPath string) (int64, error) {
	arrowSchema, rdr, err := scan.ToArrowRecords(ctx)
	if err != nil {
		return 0, fmt.Errorf("iceberg scan to arrow: %w", err)
	}
	f, err := os.Create(destPath)
	if err != nil {
		return 0, fmt.Errorf("create scratch parquet %q: %w", destPath, err)
	}
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()

	var writer *pqarrow.FileWriter
	var totalRows int64
	props := parquet.NewWriterProperties(parquet.WithCompression(compress.Codecs.Zstd))

	for rec, rerr := range rdr {
		if rerr != nil {
			if writer != nil {
				_ = writer.Close()
			}
			return 0, rerr
		}
		if writer == nil {
			w, werr := pqarrow.NewFileWriter(rec.Schema(), f, props, pqarrow.DefaultWriterProps())
			if werr != nil {
				rec.Release()
				return 0, fmt.Errorf("open scratch parquet writer: %w", werr)
			}
			writer = w
		}
		if werr := writer.Write(rec); werr != nil {
			rec.Release()
			_ = writer.Close()
			return 0, fmt.Errorf("write arrow batch to parquet: %w", werr)
		}
		totalRows += rec.NumRows()
		rec.Release()
	}

	if writer == nil {
		if arrowSchema == nil && iceSchema != nil {
			arrowSchema = icebergSchemaToArrow(iceSchema)
		}
		if arrowSchema != nil && arrowSchema.NumFields() > 0 {
			w, werr := pqarrow.NewFileWriter(arrowSchema, f, props, pqarrow.DefaultWriterProps())
			if werr != nil {
				return 0, werr
			}
			writer = w
		}
	}
	if writer != nil {
		if err := writer.Close(); err != nil {
			return 0, err
		}
		// pqarrow.FileWriter.Close closes the underlying io.Closer (f) automatically.
		f = nil
	} else {
		if err := f.Close(); err != nil {
			f = nil
			return 0, err
		}
		f = nil
	}
	return totalRows, nil
}

func icebergSchemaToArrow(iceSchema *iceberg.Schema) *arrow.Schema {
	fields := iceSchema.Fields()
	arrowFields := make([]arrow.Field, 0, len(fields))
	for _, f := range fields {
		arrowFields = append(arrowFields, arrow.Field{
			Name:     f.Name,
			Type:     icebergToArrowType(f.Type),
			Nullable: !f.Required,
		})
	}
	return arrow.NewSchema(arrowFields, nil)
}

func arrowToIcebergType(dt arrow.DataType) iceberg.Type {
	if dt == nil {
		return iceberg.PrimitiveTypes.String
	}
	switch dt.ID() {
	case arrow.BOOL:
		return iceberg.PrimitiveTypes.Bool
	case arrow.INT8, arrow.INT16, arrow.INT32:
		return iceberg.PrimitiveTypes.Int32
	case arrow.INT64, arrow.UINT8, arrow.UINT16, arrow.UINT32, arrow.UINT64:
		return iceberg.PrimitiveTypes.Int64
	case arrow.FLOAT32:
		return iceberg.PrimitiveTypes.Float32
	case arrow.FLOAT64, arrow.DECIMAL128, arrow.DECIMAL256:
		return iceberg.PrimitiveTypes.Float64
	case arrow.TIMESTAMP:
		return iceberg.PrimitiveTypes.TimestampTz
	default:
		return iceberg.PrimitiveTypes.String
	}
}

// inspectParquetSchemaAndRows reads only the Parquet file footer/schema without loading row groups.
// When numRows == 0 or every value in a column is NULL, that column is omitted from inferredTypes so
// incremental batches with empty or all-NULL columns never falsely fail schema compatibility checks.
func inspectParquetSchemaAndRows(parquetPath string, hintCols []string, hintTypes map[string]string) ([]string, map[string]iceberg.Type, int64, error) {
	pf, err := file.OpenParquetFile(parquetPath, false)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("open parquet %q: %w", parquetPath, err)
	}
	defer pf.Close()
	fr, err := pqarrow.NewFileReader(pf, pqarrow.ArrowReadProperties{BatchSize: parquetStreamBatchSize}, memory.DefaultAllocator)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("create parquet arrow reader: %w", err)
	}
	sc, err := fr.Schema()
	if err != nil {
		return nil, nil, 0, fmt.Errorf("read parquet arrow schema: %w", err)
	}
	numRows := pf.NumRows()
	cols := make([]string, 0, sc.NumFields())
	inferred := make(map[string]iceberg.Type, sc.NumFields())
	for i := 0; i < sc.NumFields(); i++ {
		f := sc.Field(i)
		cols = append(cols, f.Name)
		if numRows > 0 && !parquetColumnAllNull(pf, fr, sc, i, numRows) {
			inferred[f.Name] = arrowToIcebergType(f.Type)
		}
	}
	if len(cols) == 0 && len(hintCols) > 0 {
		cols = append(cols, hintCols...)
	}
	return cols, inferred, numRows, nil
}

// parquetColumnAllNull reports whether every value in Arrow field fieldIdx across the Parquet file is NULL.
// Uses O(rowGroups) footer statistics when leaf columns map 1:1 to top-level Arrow fields, and falls back
// to a streaming single-column Arrow reader (stopping at the first non-null batch) otherwise.
func parquetColumnAllNull(pf *file.Reader, fr *pqarrow.FileReader, sc *arrow.Schema, fieldIdx int, numRows int64) bool {
	if numRows <= 0 {
		return true
	}
	meta := pf.MetaData()
	if meta != nil && meta.NumColumns() == sc.NumFields() && meta.NumRowGroups() > 0 {
		var totalNulls int64
		statsComplete := true
		for rgIdx := 0; rgIdx < meta.NumRowGroups(); rgIdx++ {
			cc, err := meta.RowGroup(rgIdx).ColumnChunk(fieldIdx)
			if err != nil {
				statsComplete = false
				break
			}
			ok, err := cc.StatsSet()
			if err != nil || !ok {
				statsComplete = false
				break
			}
			st, err := cc.Statistics()
			if err != nil || st == nil || !st.HasNullCount() {
				statsComplete = false
				break
			}
			totalNulls += st.NullCount()
		}
		if statsComplete {
			return totalNulls >= numRows
		}
	}

	recRdr, err := fr.GetRecordReader(context.Background(), []int{fieldIdx}, nil)
	if err != nil {
		return false
	}
	defer recRdr.Release()
	for recRdr.Next() {
		rec := recRdr.RecordBatch()
		if rec.NumCols() > 0 {
			col := rec.Column(0)
			if col.NullN() < col.Len() {
				return false
			}
		}
	}
	return recRdr.Err() == nil
}

// writeRowsToTempParquet streams an in-memory row slice into a local Zstd Parquet file in bounded chunks
// so WriteRowsWithOptions shares the exact streaming out-of-core WriteParquetWithOptions pipeline.
func writeRowsToTempParquet(destPath string, columns []string, types map[string]string, rows []map[string]any) ([]string, error) {
	inferredCols, inferredTypes := inferColumnsAndTypes(columns, rows)
	if len(inferredCols) == 0 {
		return nil, nil
	}
	arrowFields := make([]arrow.Field, 0, len(inferredCols))
	for _, col := range inferredCols {
		iceType := inferredTypes[col]
		if iceType == nil {
			iceType = parseIcebergType(types[col])
		}
		arrowFields = append(arrowFields, arrow.Field{
			Name:     col,
			Type:     icebergToArrowType(iceType),
			Nullable: true,
		})
	}
	sc := arrow.NewSchema(arrowFields, nil)
	f, err := os.Create(destPath)
	if err != nil {
		return nil, err
	}
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	props := parquet.NewWriterProperties(parquet.WithCompression(compress.Codecs.Zstd))
	w, err := pqarrow.NewFileWriter(sc, f, props, pqarrow.DefaultWriterProps())
	if err != nil {
		return nil, err
	}
	alloc := memory.DefaultAllocator
	if len(rows) > 0 {
		for start := 0; start < len(rows); start += parquetStreamBatchSize {
			end := start + parquetStreamBatchSize
			if end > len(rows) {
				end = len(rows)
			}
			chunk := rows[start:end]
			rb := array.NewRecordBuilder(alloc, sc)
			for i, col := range inferredCols {
				b := rb.Field(i)
				for _, r := range chunk {
					appendArrowValue(b, r[col])
				}
			}
			rec := rb.NewRecord()
			rb.Release()
			if werr := w.Write(rec); werr != nil {
				rec.Release()
				_ = w.Close()
				return nil, werr
			}
			rec.Release()
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	// pqarrow.FileWriter.Close closes the underlying io.Closer (f) automatically.
	f = nil
	return inferredCols, nil
}

// WriteParquetWithOptions commits a local Parquet file into an Apache Iceberg v2 dataset using constant-memory
// streaming Arrow RecordReaders and DuckDB out-of-core Parquet-to-Parquet CoW execution for MERGE and SCD_TYPE_2.
func (m *Manager) WriteParquetWithOptions(
	ctx context.Context,
	orgID, ontology, namespace, dataset, branch, mode, schemaEvolution, runID string,
	parquetPath string,
	columns []string,
	types map[string]string,
	opts engine.IcebergWriteOptions,
) (int64, int64, error) {
	if branch == "" {
		branch = table.MainBranch
	}
	mode = strings.ToUpper(strings.TrimSpace(mode))
	if mode == "" {
		mode = engine.IcebergModeAppend
	}
	switch mode {
	case engine.IcebergModeAppend, engine.IcebergModeOverwrite, engine.IcebergModeMerge, engine.IcebergModeSCDType2:
	default:
		return 0, 0, engine.NewAPIError(http.StatusBadRequest, "INVALID_WRITE_MODE",
			"unsupported Iceberg write mode %q (expected APPEND, OVERWRITE, MERGE, or SCD_TYPE_2)", mode)
	}
	if mode == engine.IcebergModeMerge {
		if len(opts.MergeKeys) == 0 {
			return 0, 0, engine.NewAPIError(http.StatusBadRequest, "INVALID_MERGE_KEYS", "MERGE mode requires non-empty mergeKeys")
		}
		if err := engine.ValidateSafeDeleteWhen(opts.DeleteWhen); err != nil {
			return 0, 0, err
		}
	}
	if mode == engine.IcebergModeSCDType2 && len(opts.BusinessKeys) == 0 {
		return 0, 0, engine.NewAPIError(http.StatusBadRequest, "INVALID_SCD2_KEYS", "SCD_TYPE_2 mode requires non-empty businessKeys")
	}
	schemaEvolution = strings.ToUpper(strings.TrimSpace(schemaEvolution))
	if schemaEvolution == "" {
		schemaEvolution = "STRICT"
	}
	if err := m.ensureNamespace(ctx, namespace); err != nil {
		return 0, 0, err
	}
	ident := m.tableIdent(namespace, dataset)

	exists, err := m.cat.CheckTableExists(ctx, ident)
	if err != nil {
		return 0, 0, err
	}
	var tbl *table.Table
	var baseSnapID int64
	if exists {
		tbl, err = m.cat.LoadTable(ctx, ident)
		if err != nil {
			return 0, 0, err
		}
		if s := tbl.SnapshotByName(branch); s != nil {
			baseSnapID = s.SnapshotID
		} else if branch == table.MainBranch && tbl.CurrentSnapshot() != nil {
			baseSnapID = tbl.CurrentSnapshot().SnapshotID
		}
		if opts.ExpectedParentSnapshotID != 0 && int64(opts.ExpectedParentSnapshotID) != baseSnapID {
			return 0, 0, engine.NewAPIError(http.StatusConflict, "ICEBERG_COMMIT_CONFLICT",
				"dataset %q branch %q head snapshot %d diverged from expected parent snapshot %d",
				dataset, branch, baseSnapID, int64(opts.ExpectedParentSnapshotID))
		}
	} else if opts.ExpectedParentSnapshotID != 0 {
		return 0, 0, engine.NewAPIError(http.StatusConflict, "ICEBERG_COMMIT_CONFLICT",
			"dataset %q does not exist yet (expected parent snapshot %d)", dataset, int64(opts.ExpectedParentSnapshotID))
	}

	effectiveTypes := make(map[string]string, len(types)+3)
	for k, v := range types {
		effectiveTypes[k] = v
	}

	// Empty schema + empty parquet fast path for non-existing table.
	if parquetPath == "" {
		if !exists {
			return 0, 0, nil
		}
		// Existing table with zero-row write: nothing to append/overwrite unless CoW closeDeletedRows applies.
		if mode == engine.IcebergModeAppend {
			return baseSnapID, 0, nil
		}
	}

	cowDir, err := os.MkdirTemp("", "iceberg-cow-*")
	if err != nil {
		return 0, 0, fmt.Errorf("create iceberg CoW workdir: %w", err)
	}
	defer os.RemoveAll(cowDir)

	if parquetPath == "" && exists {
		// Create a 0-row Parquet with the existing table schema so MERGE/SCD2/OVERWRITE can proceed cleanly.
		emptyPath := filepath.Join(cowDir, "empty_inc.parquet")
		existingNames := make([]string, 0, len(tbl.Schema().Fields()))
		for _, f := range tbl.Schema().Fields() {
			existingNames = append(existingNames, f.Name)
		}
		if _, err := writeRowsToTempParquet(emptyPath, existingNames, effectiveTypes, nil); err != nil {
			return 0, 0, err
		}
		parquetPath = emptyPath
	}

	effectivePath := parquetPath
	effectiveCols, inferredTypes, numRows, err := inspectParquetSchemaAndRows(effectivePath, columns, effectiveTypes)
	if err != nil {
		return 0, 0, err
	}

	if mode == engine.IcebergModeMerge || mode == engine.IcebergModeSCDType2 {
		existingParquetPath := ""
		var existingCols []string
		if exists && baseSnapID != 0 {
			for _, f := range tbl.Schema().Fields() {
				existingCols = append(existingCols, f.Name)
			}
			extPath := filepath.Join(cowDir, "existing.parquet")
			extRows, serr := exportScanToParquet(ctx, tbl.Scan(table.WithSnapshotID(baseSnapID)), tbl.Schema(), extPath)
			if serr != nil {
				return 0, 0, fmt.Errorf("stream existing snapshot %d for %s: %w", baseSnapID, mode, serr)
			}
			if extRows > 0 {
				existingParquetPath = extPath
			}
		}
		mergedPath := filepath.Join(cowDir, "merged.parquet")
		cowOpts := opts
		if cowOpts.TempDir == "" {
			cowOpts.TempDir = cowDir
		}
		outCols, writtenRows, cowErr := engine.ExecuteOutOfCoreIcebergCoW(
			ctx, mode, existingParquetPath, existingCols, effectivePath, effectiveCols, mergedPath, cowOpts,
		)
		if cowErr != nil {
			return 0, 0, cowErr
		}
		effectivePath = mergedPath
		effectiveCols, inferredTypes, numRows, err = inspectParquetSchemaAndRows(effectivePath, outCols, effectiveTypes)
		if err != nil {
			return 0, 0, err
		}
		if numRows != writtenRows {
			numRows = writtenRows
		}
		if mode == engine.IcebergModeSCDType2 {
			effectiveTypes[engine.SCD2ValidFromColumn] = "string"
			effectiveTypes[engine.SCD2ValidToColumn] = "string"
			effectiveTypes[engine.SCD2IsCurrentColumn] = "boolean"
		}
	}

	newColumnType := func(col string) iceberg.Type {
		if t := inferredTypes[col]; t != nil {
			return t
		}
		return parseIcebergType(effectiveTypes[col])
	}

	if !exists {
		if len(effectiveCols) == 0 && numRows == 0 {
			return 0, 0, nil
		}
		if len(effectiveCols) == 0 {
			return 0, 0, engine.NewAPIError(http.StatusBadRequest, "EMPTY_SCHEMA", "cannot create dataset %q with zero columns", dataset)
		}
		fields := make([]iceberg.NestedField, 0, len(effectiveCols))
		for i, col := range effectiveCols {
			fields = append(fields, iceberg.NestedField{
				ID:       i + 1,
				Name:     col,
				Type:     newColumnType(col),
				Required: false,
			})
		}
		schema := iceberg.NewSchema(0, fields...)
		loc := m.tableLocation(orgID, ontology, dataset)
		tbl, err = m.cat.CreateTable(ctx, ident, schema,
			catalog.WithLocation(loc),
			catalog.WithProperties(iceberg.Properties{"format-version": "2"}),
		)
		if err != nil {
			return 0, 0, fmt.Errorf("auto-create iceberg table %s.%s: %w", namespace, dataset, err)
		}
	}

	// Enforce schema evolution policy (STRICT vs ADD_COLUMNS); SCD2 system columns are always allowed to evolve cleanly.
	if len(effectiveCols) > 0 {
		reconcilePolicy := schemaEvolution
		if mode == engine.IcebergModeSCDType2 && reconcilePolicy == "STRICT" {
			existingSet := map[string]bool{}
			for _, f := range tbl.Schema().Fields() {
				existingSet[f.Name] = true
			}
			onlySCD2New := true
			for _, c := range effectiveCols {
				if !existingSet[c] && c != engine.SCD2ValidFromColumn && c != engine.SCD2ValidToColumn && c != engine.SCD2IsCurrentColumn {
					onlySCD2New = false
					break
				}
			}
			if onlySCD2New {
				reconcilePolicy = "ADD_COLUMNS"
			}
		}
		tbl, err = m.reconcileSchema(ctx, tbl, effectiveCols, inferredTypes, newColumnType, reconcilePolicy)
		if err != nil {
			return 0, 0, err
		}
	}

	// Ensure target branch exists if writing to a non-main branch.
	if branch != table.MainBranch && tbl.SnapshotByName(branch) == nil {
		if cur := tbl.CurrentSnapshot(); cur != nil {
			if _, berr := m.CreateBranch(ctx, namespace, dataset, branch, cur.SnapshotID); berr != nil {
				return 0, 0, berr
			}
			tbl, err = m.cat.LoadTable(ctx, ident)
			if err != nil {
				return 0, 0, err
			}
			if s := tbl.SnapshotByName(branch); s != nil {
				baseSnapID = s.SnapshotID
			}
		}
	}

	// Optimistic concurrency check immediately prior to committing CoW snapshot.
	if exists && (mode == engine.IcebergModeMerge || mode == engine.IcebergModeSCDType2 || opts.ExpectedParentSnapshotID != 0) {
		freshTbl, ferr := m.cat.LoadTable(ctx, ident)
		if ferr == nil {
			var curID int64
			if s := freshTbl.SnapshotByName(branch); s != nil {
				curID = s.SnapshotID
			} else if branch == table.MainBranch && freshTbl.CurrentSnapshot() != nil {
				curID = freshTbl.CurrentSnapshot().SnapshotID
			}
			if curID != baseSnapID {
				return 0, 0, engine.NewAPIError(http.StatusConflict, "ICEBERG_COMMIT_CONFLICT",
					"concurrent commit detected on dataset %q branch %q (expected parent snapshot %d, observed %d)",
					dataset, branch, baseSnapID, curID)
			}
			tbl = freshTbl
		}
	}

	rdr, err := newParquetSchemaAlignedRecordReader(ctx, tbl.Schema(), effectivePath, parquetStreamBatchSize)
	if err != nil {
		return 0, 0, fmt.Errorf("open streaming arrow record reader: %w", err)
	}
	defer rdr.Release()

	var tx *table.Transaction
	if branch == table.MainBranch || tbl.SnapshotByName(branch) == nil {
		tx = tbl.NewTransaction()
	} else {
		tx, err = tbl.NewTransactionOnBranch(branch)
		if err != nil {
			return 0, 0, fmt.Errorf("open transaction on branch %q: %w", branch, err)
		}
	}

	props := iceberg.Properties{
		"ontology.run_id": runID,
		"ontology.mode":   mode,
		"ontology.branch": branch,
	}
	if len(opts.MergeKeys) > 0 {
		props["ontology.merge_keys"] = strings.Join(opts.MergeKeys, ",")
	}
	if len(opts.BusinessKeys) > 0 {
		props["ontology.business_keys"] = strings.Join(opts.BusinessKeys, ",")
	}
	switch mode {
	case engine.IcebergModeOverwrite, engine.IcebergModeMerge, engine.IcebergModeSCDType2:
		if err := tx.Overwrite(ctx, rdr, props); err != nil {
			if isIcebergConflictError(err) {
				return 0, 0, engine.NewAPIError(http.StatusConflict, "ICEBERG_COMMIT_CONFLICT", "%s", err.Error())
			}
			return 0, 0, fmt.Errorf("iceberg %s overwrite: %w", strings.ToLower(mode), err)
		}
	default:
		if err := tx.Append(ctx, rdr, props); err != nil {
			if isIcebergConflictError(err) {
				return 0, 0, engine.NewAPIError(http.StatusConflict, "ICEBERG_COMMIT_CONFLICT", "%s", err.Error())
			}
			return 0, 0, fmt.Errorf("iceberg append: %w", err)
		}
	}
	committed, err := tx.Commit(ctx)
	if err != nil {
		if isIcebergConflictError(err) {
			return 0, 0, engine.NewAPIError(http.StatusConflict, "ICEBERG_COMMIT_CONFLICT", "%s", err.Error())
		}
		return 0, 0, fmt.Errorf("commit iceberg transaction: %w", err)
	}
	var snapID int64
	if s := committed.SnapshotByName(branch); s != nil {
		snapID = s.SnapshotID
	} else if cur := committed.CurrentSnapshot(); cur != nil {
		snapID = cur.SnapshotID
	}
	return snapID, numRows, nil
}

// parquetAlignedRecordReader streams Parquet batches through Arrow and projects/casts each batch
// onto the exact reconciled Iceberg Arrow schema without buffering the full dataset in memory.
type parquetAlignedRecordReader struct {
	refCount  atomic.Int64
	schema    *arrow.Schema
	iceFields []iceberg.NestedField
	pf        *file.Reader
	pqRdr     pqarrow.RecordReader
	cur       arrow.RecordBatch
	emitted   bool
	err       error
}

func newParquetSchemaAlignedRecordReader(ctx context.Context, iceSchema *iceberg.Schema, parquetPath string, batchSize int) (array.RecordReader, error) {
	if batchSize <= 0 {
		batchSize = parquetStreamBatchSize
	}
	pf, err := file.OpenParquetFile(parquetPath, false)
	if err != nil {
		return nil, err
	}
	fr, err := pqarrow.NewFileReader(pf, pqarrow.ArrowReadProperties{BatchSize: int64(batchSize)}, memory.DefaultAllocator)
	if err != nil {
		_ = pf.Close()
		return nil, err
	}
	pqRdr, err := fr.GetRecordReader(ctx, nil, nil)
	if err != nil {
		_ = pf.Close()
		return nil, err
	}
	r := &parquetAlignedRecordReader{
		schema:    icebergSchemaToArrow(iceSchema),
		iceFields: iceSchema.Fields(),
		pf:        pf,
		pqRdr:     pqRdr,
	}
	r.refCount.Store(1)
	return r, nil
}

func (r *parquetAlignedRecordReader) Retain() {
	r.refCount.Add(1)
}

func (r *parquetAlignedRecordReader) Release() {
	if r.refCount.Add(-1) == 0 {
		if r.cur != nil {
			r.cur.Release()
			r.cur = nil
		}
		if r.pqRdr != nil {
			r.pqRdr.Release()
			r.pqRdr = nil
		}
		if r.pf != nil {
			_ = r.pf.Close()
			r.pf = nil
		}
	}
}

func (r *parquetAlignedRecordReader) Schema() *arrow.Schema {
	return r.schema
}

func (r *parquetAlignedRecordReader) Next() bool {
	if r.cur != nil {
		r.cur.Release()
		r.cur = nil
	}
	if r.pqRdr == nil {
		return false
	}
	if r.pqRdr.Next() {
		src := r.pqRdr.RecordBatch()
		r.cur = alignArrowBatchToIcebergSchema(src, r.schema, r.iceFields)
		r.emitted = true
		return true
	}
	if err := r.pqRdr.Err(); err != nil {
		r.err = err
		return false
	}
	// Preserve 0-row empty batch emission for OVERWRITE/APPEND when Parquet has 0 rows (matches buildArrowRecordReader).
	if !r.emitted {
		r.emitted = true
		rb := array.NewRecordBuilder(memory.DefaultAllocator, r.schema)
		r.cur = rb.NewRecordBatch()
		rb.Release()
		return true
	}
	return false
}

func (r *parquetAlignedRecordReader) Record() arrow.RecordBatch {
	return r.cur
}

func (r *parquetAlignedRecordReader) RecordBatch() arrow.RecordBatch {
	return r.cur
}

func (r *parquetAlignedRecordReader) Err() error {
	return r.err
}

func alignArrowBatchToIcebergSchema(src arrow.RecordBatch, targetSchema *arrow.Schema, iceFields []iceberg.NestedField) arrow.RecordBatch {
	srcSchema := src.Schema()
	srcIndex := make(map[string]int, srcSchema.NumFields())
	for i := 0; i < srcSchema.NumFields(); i++ {
		srcIndex[srcSchema.Field(i).Name] = i
	}
	nRows := int(src.NumRows())
	rb := array.NewRecordBuilder(memory.DefaultAllocator, targetSchema)
	defer rb.Release()

	for i, f := range iceFields {
		b := rb.Field(i)
		srcIdx, ok := srcIndex[f.Name]
		if !ok {
			for rowIdx := 0; rowIdx < nRows; rowIdx++ {
				b.AppendNull()
			}
			continue
		}
		col := src.Column(srcIdx)
		for rowIdx := 0; rowIdx < nRows; rowIdx++ {
			appendArrowValue(b, arrowCellValue(col, rowIdx))
		}
	}
	return rb.NewRecordBatch()
}
