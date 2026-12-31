package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/iceberg-go"
	"github.com/apache/iceberg-go/catalog"
	sqlcat "github.com/apache/iceberg-go/catalog/sql"
	"github.com/apache/iceberg-go/io"
	_ "github.com/apache/iceberg-go/io/gocloud/s3"
	"github.com/apache/iceberg-go/table"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/acme/ontology/pipeline-runner/engine"
)

// Config configures the PostgreSQL SQL Catalog + S3 warehouse for managed Apache Iceberg datasets.
type Config struct {
	PGDSN       string
	PGSchema    string // default "iceberg_catalog"
	S3Endpoint  string
	S3Region    string
	S3Bucket    string
	S3AccessKey string
	S3SecretKey string
	S3PathStyle bool
	Prefix      string // default "iceberg"
}

// Manager provides Apache Iceberg dataset lifecycle, atomic snapshots, branching, fast-forward merge,
// rollback, schema evolution, and time-travel / incremental scanning.
type Manager struct {
	cfg Config
	db  *sql.DB
	cat *sqlcat.Catalog
}

// Close releases the underlying SQL catalog database connection pool.
func (m *Manager) Close() error {
	if m != nil && m.db != nil {
		return m.db.Close()
	}
	return nil
}

// Open initializes the PostgreSQL-backed Apache Iceberg SQL Catalog in cfg.PGSchema.
func Open(ctx context.Context, cfg Config) (*Manager, error) {
	if strings.TrimSpace(cfg.PGDSN) == "" {
		return nil, fmt.Errorf("iceberg catalog requires PGDSN")
	}
	if strings.TrimSpace(cfg.PGSchema) == "" {
		cfg.PGSchema = "iceberg_catalog"
	}
	if strings.TrimSpace(cfg.S3Region) == "" {
		cfg.S3Region = "us-east-1"
	}
	if strings.TrimSpace(cfg.Prefix) == "" {
		cfg.Prefix = "iceberg"
	}
	// Ensure the dedicated iceberg_catalog schema exists.
	adminDB, err := sql.Open("pgx", cfg.PGDSN)
	if err != nil {
		return nil, fmt.Errorf("open postgres for iceberg schema init: %w", err)
	}
	if _, err := adminDB.ExecContext(ctx, fmt.Sprintf(`CREATE SCHEMA IF NOT EXISTS "%s"`, cfg.PGSchema)); err != nil {
		_ = adminDB.Close()
		return nil, fmt.Errorf("create iceberg schema %q: %w", cfg.PGSchema, err)
	}
	_ = adminDB.Close()

	scopedDSN, err := appendSearchPath(cfg.PGDSN, cfg.PGSchema)
	if err != nil {
		return nil, fmt.Errorf("scope catalog DSN search_path: %w", err)
	}
	catDB, err := sql.Open("pgx", scopedDSN)
	if err != nil {
		return nil, fmt.Errorf("open iceberg catalog db: %w", err)
	}
	catDB.SetMaxOpenConns(8)
	catDB.SetMaxIdleConns(2)

	props := iceberg.Properties{
		"warehouse":           fmt.Sprintf("s3://%s/%s", cfg.S3Bucket, strings.Trim(cfg.Prefix, "/")),
		"init_catalog_tables": "true",
		io.S3Region:           cfg.S3Region,
		io.S3AccessKeyID:      cfg.S3AccessKey,
		io.S3SecretAccessKey:  cfg.S3SecretKey,
	}
	if cfg.S3Endpoint != "" {
		props[io.S3EndpointURL] = cfg.S3Endpoint
	}
	if cfg.S3PathStyle {
		props[io.S3ForceVirtualAddressing] = "false"
	}
	sc, err := sqlcat.NewCatalog(ctx, "ontology_iceberg", catDB, sqlcat.Postgres, props)
	if err != nil {
		_ = catDB.Close()
		return nil, fmt.Errorf("load iceberg sql catalog: %w", err)
	}
	return &Manager{cfg: cfg, db: catDB, cat: sc}, nil
}

func appendSearchPath(rawDSN, schema string) (string, error) {
	u, err := url.Parse(rawDSN)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (m *Manager) tableIdent(namespace, dataset string) table.Identifier {
	return catalog.ToIdentifier(namespace, dataset)
}

func (m *Manager) tableLocation(orgID, ontology, dataset string) string {
	org := strings.TrimSpace(orgID)
	if org == "" {
		org = "default"
	}
	return fmt.Sprintf("s3://%s/%s/%s/%s/%s", m.cfg.S3Bucket, strings.Trim(m.cfg.Prefix, "/"), org, ontology, dataset)
}

func (m *Manager) ensureNamespace(ctx context.Context, namespace string) error {
	ns := catalog.ToIdentifier(namespace)
	exists, err := m.cat.CheckNamespaceExists(ctx, ns)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	return m.cat.CreateNamespace(ctx, ns, iceberg.Properties{"managed_by": "ontology-pipeline-runner"})
}

// CreateDataset creates an Apache Iceberg v2 table in the PostgreSQL SQL catalog + S3 warehouse.
func (m *Manager) CreateDataset(ctx context.Context, req engine.DatasetRequest) (string, error) {
	if err := m.ensureNamespace(ctx, req.Namespace); err != nil {
		return "", fmt.Errorf("ensure namespace %q: %w", req.Namespace, err)
	}
	ident := m.tableIdent(req.Namespace, req.Dataset)
	exists, err := m.cat.CheckTableExists(ctx, ident)
	if err != nil {
		return "", err
	}
	if exists {
		tbl, err := m.cat.LoadTable(ctx, ident)
		if err != nil {
			return "", err
		}
		return tbl.Location(), nil
	}
	fields := req.Schema
	if len(fields) == 0 {
		// Minimal placeholder schema when created before first write; ADD_COLUMNS or first write evolves cleanly.
		fields = []engine.DatasetSchemaField{{ID: 1, Name: "id", Type: "string", Required: false}}
	}
	iceFields := make([]iceberg.NestedField, 0, len(fields))
	for idx, f := range fields {
		id := f.ID
		if id <= 0 {
			id = idx + 1
		}
		iceFields = append(iceFields, iceberg.NestedField{
			ID:       id,
			Name:     f.Name,
			Type:     parseIcebergType(f.Type),
			Required: f.Required,
		})
	}
	schema := iceberg.NewSchema(0, iceFields...)
	loc := m.tableLocation(req.OrgID, req.Ontology, req.Dataset)
	tbl, err := m.cat.CreateTable(ctx, ident, schema,
		catalog.WithLocation(loc),
		catalog.WithProperties(iceberg.Properties{"format-version": "2"}),
	)
	if err != nil {
		return "", fmt.Errorf("create iceberg table %s.%s: %w", req.Namespace, req.Dataset, err)
	}
	return tbl.Location(), nil
}

// DropDataset removes the Iceberg table entry from the catalog.
func (m *Manager) DropDataset(ctx context.Context, namespace, dataset string) error {
	ident := m.tableIdent(namespace, dataset)
	exists, err := m.cat.CheckTableExists(ctx, ident)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	return m.cat.DropTable(ctx, ident)
}

// InspectDataset returns schema fields, snapshot history, and branch/tag refs for an Iceberg table.
func (m *Manager) InspectDataset(ctx context.Context, namespace, dataset string) (*engine.DatasetInspectResult, error) {
	tbl, err := m.loadTable(ctx, namespace, dataset)
	if err != nil {
		return nil, err
	}
	meta := tbl.Metadata()
	res := &engine.DatasetInspectResult{
		Schema:            schemaToFields(tbl.Schema()),
		Snapshots:         []engine.DatasetSnapshot{},
		Branches:          []engine.DatasetBranch{},
		WarehouseLocation: tbl.Location(),
	}
	if cur := tbl.CurrentSnapshot(); cur != nil {
		res.CurrentSnapshotID = engine.SnapshotID(cur.SnapshotID)
	}
	for _, s := range meta.Snapshots() {
		snap := engine.DatasetSnapshot{
			SnapshotID:     engine.SnapshotID(s.SnapshotID),
			SequenceNumber: s.SequenceNumber,
			TimestampMs:    s.TimestampMs,
			ManifestList:   s.ManifestList,
		}
		if s.ParentSnapshotID != nil {
			snap.ParentSnapshotID = engine.SnapshotID(*s.ParentSnapshotID)
		}
		if s.Summary != nil {
			snap.Operation = string(s.Summary.Operation)
			if len(s.Summary.Properties) > 0 {
				snap.Summary = make(map[string]string, len(s.Summary.Properties))
				for k, v := range s.Summary.Properties {
					snap.Summary[k] = v
				}
			}
		}
		res.Snapshots = append(res.Snapshots, snap)
	}
	sort.Slice(res.Snapshots, func(i, j int) bool {
		return res.Snapshots[i].TimestampMs > res.Snapshots[j].TimestampMs
	})
	for name, ref := range meta.Refs() {
		res.Branches = append(res.Branches, engine.DatasetBranch{
			Name:       name,
			Type:       string(ref.Type),
			SnapshotID: engine.SnapshotID(ref.SnapshotID),
		})
	}
	sort.Slice(res.Branches, func(i, j int) bool {
		if res.Branches[i].Name == table.MainBranch {
			return true
		}
		if res.Branches[j].Name == table.MainBranch {
			return false
		}
		return res.Branches[i].Name < res.Branches[j].Name
	})
	return res, nil
}

// CreateBranch creates a named Iceberg branch anchored at snapshotID (or current main snapshot if 0).
func (m *Manager) CreateBranch(ctx context.Context, namespace, dataset, branch string, snapshotID int64) (*engine.DatasetBranch, error) {
	if strings.TrimSpace(branch) == "" || branch == table.MainBranch {
		return nil, engine.NewAPIError(http.StatusBadRequest, "INVALID_BRANCH", "branch name must be non-empty and not 'main'")
	}
	tbl, err := m.loadTable(ctx, namespace, dataset)
	if err != nil {
		return nil, err
	}
	if tbl.SnapshotByName(branch) != nil {
		return nil, engine.NewAPIError(http.StatusConflict, "BRANCH_EXISTS", "branch %q already exists", branch)
	}
	if snapshotID == 0 {
		cur := tbl.CurrentSnapshot()
		if cur == nil {
			return nil, engine.NewAPIError(http.StatusConflict, "EMPTY_DATASET", "dataset %q has no snapshot yet; commit data before creating a branch", dataset)
		}
		snapshotID = cur.SnapshotID
	} else if tbl.SnapshotByID(snapshotID) == nil {
		return nil, engine.NewAPIError(http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "snapshot %d not found in dataset %q", snapshotID, dataset)
	}
	ident := m.tableIdent(namespace, dataset)
	reqs := []table.Requirement{}
	if cur := tbl.CurrentSnapshot(); cur != nil {
		curID := cur.SnapshotID
		reqs = append(reqs, table.AssertRefSnapshotID(table.MainBranch, &curID))
	}
	_, _, err = m.cat.CommitTable(ctx, ident, reqs, []table.Update{
		table.NewSetSnapshotRefUpdate(branch, snapshotID, table.BranchRef, 0, 0, 0),
	})
	if err != nil {
		return nil, fmt.Errorf("create branch %q: %w", branch, err)
	}
	return &engine.DatasetBranch{Name: branch, Type: string(table.BranchRef), SnapshotID: engine.SnapshotID(snapshotID)}, nil
}

// MergeBranchFastForward atomically fast-forwards targetBranch (default "main") to fromBranch.
// If targetBranch has diverged (not an ancestor of fromBranch), it returns HTTP 409 BRANCH_DIVERGED.
func (m *Manager) MergeBranchFastForward(ctx context.Context, namespace, dataset, fromBranch, targetBranch string) (int64, error) {
	if targetBranch == "" {
		targetBranch = table.MainBranch
	}
	if fromBranch == "" || fromBranch == targetBranch {
		return 0, engine.NewAPIError(http.StatusBadRequest, "INVALID_BRANCH", "fromBranch must differ from targetBranch")
	}
	tbl, err := m.loadTable(ctx, namespace, dataset)
	if err != nil {
		return 0, err
	}
	fromSnap := tbl.SnapshotByName(fromBranch)
	if fromSnap == nil {
		return 0, engine.NewAPIError(http.StatusNotFound, "BRANCH_NOT_FOUND", "source branch %q not found", fromBranch)
	}
	targetSnap := tbl.SnapshotByName(targetBranch)
	if targetSnap != nil {
		if targetSnap.SnapshotID == fromSnap.SnapshotID {
			return fromSnap.SnapshotID, nil
		}
		if !isAncestor(tbl.Metadata(), targetSnap.SnapshotID, fromSnap.SnapshotID) {
			return 0, engine.NewAPIError(http.StatusConflict, "BRANCH_DIVERGED",
				"branch %q (snapshot %d) cannot fast-forward %q (snapshot %d): branches have diverged",
				fromBranch, fromSnap.SnapshotID, targetBranch, targetSnap.SnapshotID)
		}
	}
	tx := tbl.NewTransaction()
	if err := tx.FastForwardBranch(targetBranch, fromBranch); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "ancestor") || strings.Contains(strings.ToLower(err.Error()), "fast-forward") {
			return 0, engine.NewAPIError(http.StatusConflict, "BRANCH_DIVERGED", "%s", err.Error())
		}
		return 0, fmt.Errorf("fast-forward %s <- %s: %w", targetBranch, fromBranch, err)
	}
	updated, err := tx.Commit(ctx)
	if err != nil {
		return 0, fmt.Errorf("commit fast-forward merge: %w", err)
	}
	if s := updated.SnapshotByName(targetBranch); s != nil {
		return s.SnapshotID, nil
	}
	return fromSnap.SnapshotID, nil
}

// RollbackDataset rolls targetBranch (default "main") back to snapshotID while preserving all historical snapshots.
func (m *Manager) RollbackDataset(ctx context.Context, namespace, dataset, targetBranch string, snapshotID int64) (int64, error) {
	if targetBranch == "" {
		targetBranch = table.MainBranch
	}
	if snapshotID == 0 {
		return 0, engine.NewAPIError(http.StatusBadRequest, "INVALID_SNAPSHOT", "snapshotId is required")
	}
	tbl, err := m.loadTable(ctx, namespace, dataset)
	if err != nil {
		return 0, err
	}
	if tbl.SnapshotByID(snapshotID) == nil {
		return 0, engine.NewAPIError(http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "snapshot %d not found in dataset %q", snapshotID, dataset)
	}
	tx := tbl.NewTransaction()
	if targetBranch == table.MainBranch {
		if err := tx.RollbackToSnapshot(snapshotID); err != nil {
			return 0, fmt.Errorf("rollback main to %d: %w", snapshotID, err)
		}
	} else {
		if err := tx.ReplaceBranch(targetBranch, snapshotID); err != nil {
			return 0, fmt.Errorf("rollback branch %q to %d: %w", targetBranch, snapshotID, err)
		}
	}
	if _, err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit rollback: %w", err)
	}
	return snapshotID, nil
}

// WriteRows atomically writes rows into an Apache Iceberg dataset (auto-creating the table on first write,
// enforcing STRICT / ADD_COLUMNS schema evolution, and isolating writes on named branches). types has the types of
// columns for which no row has a value; without one, such a column is created as text, which takes any later value.
// Nothing is written while the table does not exist and no columns are known.
func (m *Manager) WriteRows(
	ctx context.Context,
	orgID, ontology, namespace, dataset, branch, mode, schemaEvolution, runID string,
	columns []string,
	types map[string]string,
	rows []map[string]any,
) (int64, int64, error) {
	return m.WriteRowsWithOptions(ctx, orgID, ontology, namespace, dataset, branch, mode, schemaEvolution, runID, columns, types, rows, engine.IcebergWriteOptions{})
}

func isIcebergConflictError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "commit failed") ||
		strings.Contains(msg, "requirement failed") ||
		strings.Contains(msg, "branch ref") ||
		strings.Contains(msg, "snapshot id") && strings.Contains(msg, "expected") ||
		strings.Contains(msg, "concurrent") ||
		strings.Contains(msg, "conflict") ||
		strings.Contains(msg, "409")
}

// WriteRowsWithOptions commits rows into an Apache Iceberg v2 dataset supporting APPEND, OVERWRITE,
// Copy-on-Write MERGE (upsert + optional deleteWhen), and SCD_TYPE_2 (history tracking with _valid_from,
// _valid_to, _is_current) under optimistic concurrency conflict protection (HTTP 409 ICEBERG_COMMIT_CONFLICT).
func (m *Manager) WriteRowsWithOptions(
	ctx context.Context,
	orgID, ontology, namespace, dataset, branch, mode, schemaEvolution, runID string,
	columns []string,
	types map[string]string,
	rows []map[string]any,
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
	effectiveCols := columns
	effectiveRows := rows
	if mode == engine.IcebergModeMerge || mode == engine.IcebergModeSCDType2 {
		var existingCols []string
		var existingRows []map[string]any
		if exists && baseSnapID != 0 {
			scanRes, serr := m.ScanDataset(ctx, namespace, dataset, branch, baseSnapID, 0)
			if serr != nil {
				return 0, 0, fmt.Errorf("scan existing snapshot %d for %s: %w", baseSnapID, mode, serr)
			}
			existingCols = scanRes.Columns
			existingRows = scanRes.Rows
		}
		if mode == engine.IcebergModeMerge {
			effectiveRows, effectiveCols, err = engine.ComputeIcebergCoWMergeWithOptions(existingCols, existingRows, columns, rows, opts.MergeKeys, opts.DeleteWhen, opts.PartialUpdate)
			if err != nil {
				return 0, 0, err
			}
		} else {
			now := time.Now().UTC()
			if opts.NowFunc != nil {
				now = opts.NowFunc().UTC()
			}
			effectiveRows, effectiveCols, err = engine.ComputeIcebergCoWSCD2WithOptions(existingCols, existingRows, columns, rows, opts.BusinessKeys, opts.OrderByColumn, now, opts.CloseDeletedRows)
			if err != nil {
				return 0, 0, err
			}
			effectiveTypes[engine.SCD2ValidFromColumn] = "string"
			effectiveTypes[engine.SCD2ValidToColumn] = "string"
			effectiveTypes[engine.SCD2IsCurrentColumn] = "boolean"
		}
	}

	inferredCols, inferredTypes := inferColumnsAndTypes(effectiveCols, effectiveRows)
	newColumnType := func(col string) iceberg.Type {
		if t := inferredTypes[col]; t != nil {
			return t
		}
		return parseIcebergType(effectiveTypes[col])
	}

	if !exists {
		if len(inferredCols) == 0 && len(effectiveRows) == 0 {
			return 0, 0, nil
		}
		if len(inferredCols) == 0 {
			return 0, 0, engine.NewAPIError(http.StatusBadRequest, "EMPTY_SCHEMA", "cannot create dataset %q with zero columns", dataset)
		}
		fields := make([]iceberg.NestedField, 0, len(inferredCols))
		for i, col := range inferredCols {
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
	if len(inferredCols) > 0 {
		reconcilePolicy := schemaEvolution
		if mode == engine.IcebergModeSCDType2 && reconcilePolicy == "STRICT" {
			// Check whether only SCD2 system columns are new; if user columns are new, keep STRICT rejection.
			existingSet := map[string]bool{}
			for _, f := range tbl.Schema().Fields() {
				existingSet[f.Name] = true
			}
			onlySCD2New := true
			for _, c := range inferredCols {
				if !existingSet[c] && c != engine.SCD2ValidFromColumn && c != engine.SCD2ValidToColumn && c != engine.SCD2IsCurrentColumn {
					onlySCD2New = false
					break
				}
			}
			if onlySCD2New {
				reconcilePolicy = "ADD_COLUMNS"
			}
		}
		tbl, err = m.reconcileSchema(ctx, tbl, inferredCols, inferredTypes, newColumnType, reconcilePolicy)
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

	// Build Arrow RecordReader strictly aligned to the reconciled Iceberg schema.
	rdr, err := buildArrowRecordReader(tbl.Schema(), effectiveRows)
	if err != nil {
		return 0, 0, fmt.Errorf("encode arrow batch: %w", err)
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
	return snapID, int64(len(effectiveRows)), nil
}

func (m *Manager) reconcileSchema(
	ctx context.Context,
	tbl *table.Table,
	inferredCols []string,
	inferredTypes map[string]iceberg.Type,
	newColumnType func(col string) iceberg.Type,
	policy string,
) (*table.Table, error) {
	curSchema := tbl.Schema()
	existing := map[string]iceberg.NestedField{}
	for _, f := range curSchema.Fields() {
		existing[f.Name] = f
	}
	var toAdd []string
	for _, col := range inferredCols {
		inType := inferredTypes[col]
		if curField, ok := existing[col]; ok {
			if inType != nil && !typesCompatible(curField.Type, inType) {
				return nil, engine.NewAPIError(http.StatusUnprocessableEntity, "SCHEMA_INCOMPATIBLE",
					"column %q has incompatible type %s (table expects %s)", col, inType.String(), curField.Type.String())
			}
		} else {
			toAdd = append(toAdd, col)
		}
	}
	if len(toAdd) == 0 {
		return tbl, nil
	}
	if policy != "ADD_COLUMNS" {
		return nil, engine.NewAPIError(http.StatusUnprocessableEntity, "SCHEMA_INCOMPATIBLE",
			"strict schema policy rejects new column(s) %v; set schemaEvolution=ADD_COLUMNS to allow additive evolution", toAdd)
	}
	tx := tbl.NewTransaction()
	us := tx.UpdateSchema(true, false)
	for _, col := range toAdd {
		us.AddColumn([]string{col}, newColumnType(col), "", false, nil)
	}
	if err := us.Commit(); err != nil {
		return nil, fmt.Errorf("stage schema evolution: %w", err)
	}
	return tx.Commit(ctx)
}

// ScanDataset reads rows from an Iceberg dataset at an optional branch or historical snapshotId (Time-Travel).
func (m *Manager) ScanDataset(
	ctx context.Context,
	namespace, dataset, branch string,
	snapshotID int64,
	limit int,
) (*engine.DatasetPreviewResult, error) {
	start := time.Now()
	tbl, err := m.loadTable(ctx, namespace, dataset)
	if err != nil {
		return nil, err
	}
	res := &engine.DatasetPreviewResult{
		Dataset: dataset,
		Branch:  branch,
		Schema:  schemaToFields(tbl.Schema()),
		Columns: make([]string, 0, len(tbl.Schema().Fields())),
		Rows:    []map[string]any{},
	}
	for _, f := range tbl.Schema().Fields() {
		res.Columns = append(res.Columns, f.Name)
	}

	var scan *table.Scan
	switch {
	case snapshotID > 0:
		if tbl.SnapshotByID(snapshotID) == nil {
			return nil, engine.NewAPIError(http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "snapshot %d not found in dataset %q", snapshotID, dataset)
		}
		scan = tbl.Scan(table.WithSnapshotID(snapshotID))
		res.SnapshotID = engine.SnapshotID(snapshotID)
	case branch != "":
		snap := tbl.SnapshotByName(branch)
		if snap == nil {
			if branch == table.MainBranch && tbl.CurrentSnapshot() == nil {
				res.DurationMs = time.Since(start).Milliseconds()
				return res, nil
			}
			return nil, engine.NewAPIError(http.StatusNotFound, "BRANCH_NOT_FOUND", "branch %q not found in dataset %q", branch, dataset)
		}
		scan, err = tbl.Scan().UseRef(branch)
		if err != nil {
			return nil, err
		}
		res.SnapshotID = engine.SnapshotID(snap.SnapshotID)
	default:
		cur := tbl.CurrentSnapshot()
		if cur == nil {
			res.DurationMs = time.Since(start).Milliseconds()
			return res, nil
		}
		scan = tbl.Scan()
		res.SnapshotID = engine.SnapshotID(cur.SnapshotID)
	}

	rows, err := readScanRows(ctx, scan, limit)
	if err != nil {
		return nil, err
	}
	res.Rows = rows
	res.DurationMs = time.Since(start).Milliseconds()
	return res, nil
}

// ScanDatasetIncremental reads an Iceberg dataset incrementally from lastSnapshotID on branch.
// If lastSnapshotID == currentSnapshotID, zero rows are returned. If the history contains an
// overwrite or rollback (non-append or broken ancestry), it falls back safely to a full scan
// of currentSnapshotID and returns fallbackFull=true for telemetry logging.
func (m *Manager) ScanDatasetIncremental(
	ctx context.Context,
	namespace, dataset, branch string,
	lastSnapshotID int64,
) (rows []map[string]any, schema []engine.DatasetSchemaField, currentSnapshotID int64, fallbackFull bool, err error) {
	if branch == "" {
		branch = table.MainBranch
	}
	tbl, err := m.loadTable(ctx, namespace, dataset)
	if err != nil {
		return nil, nil, 0, false, err
	}
	snap := tbl.SnapshotByName(branch)
	if snap == nil {
		if branch == table.MainBranch && tbl.CurrentSnapshot() == nil {
			return []map[string]any{}, schemaToFields(tbl.Schema()), 0, false, nil
		}
		return nil, nil, 0, false, engine.NewAPIError(http.StatusNotFound, "BRANCH_NOT_FOUND", "branch %q not found", branch)
	}
	currentSnapshotID = snap.SnapshotID
	schema = schemaToFields(tbl.Schema())
	if lastSnapshotID == currentSnapshotID {
		return []map[string]any{}, schema, currentSnapshotID, false, nil
	}
	if lastSnapshotID == 0 {
		full, serr := m.ScanDataset(ctx, namespace, dataset, branch, currentSnapshotID, 0)
		if serr != nil {
			return nil, nil, 0, false, serr
		}
		return full.Rows, full.Schema, currentSnapshotID, false, nil
	}

	// Verify append-only linear ancestry from currentSnapshotID back to lastSnapshotID.
	meta := tbl.Metadata()
	appendOnly := isAppendOnlyAncestor(meta, lastSnapshotID, currentSnapshotID)
	if !appendOnly {
		full, serr := m.ScanDataset(ctx, namespace, dataset, branch, currentSnapshotID, 0)
		if serr != nil {
			return nil, nil, 0, true, serr
		}
		return full.Rows, full.Schema, currentSnapshotID, true, nil
	}

	// True O(delta) Iceberg manifest incremental scan: read ONLY data files added after lastSnapshotID.
	prevScan := tbl.Scan(table.WithSnapshotID(lastSnapshotID))
	prevTasks, err := prevScan.PlanFiles(ctx)
	if err != nil {
		return nil, nil, 0, false, err
	}
	prevFiles := map[string]bool{}
	for _, t := range prevTasks {
		prevFiles[t.File.FilePath()] = true
	}
	curScan := tbl.Scan(table.WithSnapshotID(currentSnapshotID))
	curTasks, err := curScan.PlanFiles(ctx)
	if err != nil {
		return nil, nil, 0, false, err
	}
	deltaTasks := make([]table.FileScanTask, 0, len(curTasks))
	for _, t := range curTasks {
		if !prevFiles[t.File.FilePath()] {
			deltaTasks = append(deltaTasks, t)
		}
	}
	if len(deltaTasks) == 0 {
		return []map[string]any{}, schema, currentSnapshotID, false, nil
	}
	_, rdr, err := curScan.ReadTasks(ctx, deltaTasks)
	if err != nil {
		return nil, nil, 0, false, fmt.Errorf("read incremental delta tasks: %w", err)
	}
	deltaRows, err := collectRecordBatches(rdr, 0)
	if err != nil {
		return nil, nil, 0, false, err
	}
	return deltaRows, schema, currentSnapshotID, false, nil
}

func (m *Manager) loadTable(ctx context.Context, namespace, dataset string) (*table.Table, error) {
	ident := m.tableIdent(namespace, dataset)
	tbl, err := m.cat.LoadTable(ctx, ident)
	if err != nil {
		if errors.Is(err, catalog.ErrNoSuchTable) || strings.Contains(strings.ToLower(err.Error()), "not found") || strings.Contains(strings.ToLower(err.Error()), "no such") {
			return nil, engine.NewAPIError(http.StatusNotFound, "DATASET_NOT_FOUND", "iceberg dataset %s.%s not found", namespace, dataset)
		}
		return nil, err
	}
	return tbl, nil
}

func isAncestor(meta table.Metadata, ancestorID, descendantID int64) bool {
	cur := descendantID
	seen := map[int64]bool{}
	for cur != 0 && !seen[cur] {
		if cur == ancestorID {
			return true
		}
		seen[cur] = true
		snap := meta.SnapshotByID(cur)
		if snap == nil || snap.ParentSnapshotID == nil {
			return false
		}
		cur = *snap.ParentSnapshotID
	}
	return false
}

func isAppendOnlyAncestor(meta table.Metadata, ancestorID, descendantID int64) bool {
	cur := descendantID
	seen := map[int64]bool{}
	for cur != 0 && !seen[cur] {
		if cur == ancestorID {
			return true
		}
		seen[cur] = true
		snap := meta.SnapshotByID(cur)
		if snap == nil {
			return false
		}
		if snap.Summary != nil && snap.Summary.Operation != table.OpAppend {
			return false
		}
		if snap.ParentSnapshotID == nil {
			return false
		}
		cur = *snap.ParentSnapshotID
	}
	return false
}

func schemaToFields(s *iceberg.Schema) []engine.DatasetSchemaField {
	if s == nil {
		return nil
	}
	out := make([]engine.DatasetSchemaField, 0, len(s.Fields()))
	for _, f := range s.Fields() {
		out = append(out, engine.DatasetSchemaField{
			ID:       f.ID,
			Name:     f.Name,
			Type:     f.Type.String(),
			Required: f.Required,
		})
	}
	return out
}

func parseIcebergType(t string) iceberg.Type {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "int", "integer", "int32":
		return iceberg.PrimitiveTypes.Int32
	case "long", "bigint", "int64":
		return iceberg.PrimitiveTypes.Int64
	case "float", "float32":
		return iceberg.PrimitiveTypes.Float32
	case "double", "float64", "decimal", "numeric":
		return iceberg.PrimitiveTypes.Float64
	case "bool", "boolean":
		return iceberg.PrimitiveTypes.Bool
	case "timestamptz", "timestamp":
		return iceberg.PrimitiveTypes.TimestampTz
	default:
		return iceberg.PrimitiveTypes.String
	}
}

func typesCompatible(existing, incoming iceberg.Type) bool {
	if existing.Equals(incoming) {
		return true
	}
	// Allow widening int32 -> int64, int -> float64, float32 -> float64, and any value in a string column.
	if existing.Equals(iceberg.PrimitiveTypes.Int64) && incoming.Equals(iceberg.PrimitiveTypes.Int32) {
		return true
	}
	if existing.Equals(iceberg.PrimitiveTypes.Float64) && (incoming.Equals(iceberg.PrimitiveTypes.Float32) || incoming.Equals(iceberg.PrimitiveTypes.Int32) || incoming.Equals(iceberg.PrimitiveTypes.Int64)) {
		return true
	}
	if existing.Equals(iceberg.PrimitiveTypes.String) {
		return true
	}
	return false
}

// inferColumnsAndTypes returns the columns of rows and their types. A column without any value has no type: an
// incremental run may find no rows at all, or only some that lack the value.
func inferColumnsAndTypes(columns []string, rows []map[string]any) ([]string, map[string]iceberg.Type) {
	colOrder := make([]string, 0, len(columns))
	seen := map[string]bool{}
	for _, c := range columns {
		if c != "" && !seen[c] {
			seen[c] = true
			colOrder = append(colOrder, c)
		}
	}
	if len(colOrder) == 0 && len(rows) > 0 {
		for k := range rows[0] {
			if !seen[k] {
				seen[k] = true
				colOrder = append(colOrder, k)
			}
		}
		sort.Strings(colOrder)
	}
	types := make(map[string]iceberg.Type, len(colOrder))
	for _, col := range colOrder {
		var inferred iceberg.Type
		for _, r := range rows {
			v, ok := r[col]
			if !ok || v == nil {
				continue
			}
			t := inferValueType(v)
			if inferred == nil {
				inferred = t
			} else if !inferred.Equals(t) {
				if (inferred.Equals(iceberg.PrimitiveTypes.Int64) && t.Equals(iceberg.PrimitiveTypes.Float64)) ||
					(inferred.Equals(iceberg.PrimitiveTypes.Float64) && t.Equals(iceberg.PrimitiveTypes.Int64)) {
					inferred = iceberg.PrimitiveTypes.Float64
				} else {
					inferred = iceberg.PrimitiveTypes.String
					break
				}
			}
		}
		if inferred != nil {
			types[col] = inferred
		}
	}
	return colOrder, types
}

func inferValueType(v any) iceberg.Type {
	switch x := v.(type) {
	case bool:
		return iceberg.PrimitiveTypes.Bool
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32:
		return iceberg.PrimitiveTypes.Int64
	case float32, float64:
		if f, ok := toFloat64(x); ok && f == float64(int64(f)) {
			// JSON numbers decode as float64; preserve float64 unless strictly integral.
			return iceberg.PrimitiveTypes.Float64
		}
		return iceberg.PrimitiveTypes.Float64
	case json.Number:
		if _, err := x.Int64(); err == nil {
			return iceberg.PrimitiveTypes.Int64
		}
		return iceberg.PrimitiveTypes.Float64
	case time.Time:
		return iceberg.PrimitiveTypes.TimestampTz
	default:
		return iceberg.PrimitiveTypes.String
	}
}

func buildArrowRecordReader(iceSchema *iceberg.Schema, rows []map[string]any) (array.RecordReader, error) {
	fields := iceSchema.Fields()
	arrowFields := make([]arrow.Field, 0, len(fields))
	for _, f := range fields {
		arrowFields = append(arrowFields, arrow.Field{
			Name:     f.Name,
			Type:     icebergToArrowType(f.Type),
			Nullable: !f.Required,
		})
	}
	sc := arrow.NewSchema(arrowFields, nil)
	alloc := memory.DefaultAllocator
	rb := array.NewRecordBuilder(alloc, sc)
	defer rb.Release()

	for i, f := range fields {
		b := rb.Field(i)
		for _, r := range rows {
			val := r[f.Name]
			appendArrowValue(b, val)
		}
	}
	rec := rb.NewRecord()
	defer rec.Release()
	return array.NewRecordReader(sc, []arrow.Record{rec})
}

func icebergToArrowType(t iceberg.Type) arrow.DataType {
	switch {
	case t.Equals(iceberg.PrimitiveTypes.Bool):
		return arrow.FixedWidthTypes.Boolean
	case t.Equals(iceberg.PrimitiveTypes.Int32):
		return arrow.PrimitiveTypes.Int32
	case t.Equals(iceberg.PrimitiveTypes.Int64):
		return arrow.PrimitiveTypes.Int64
	case t.Equals(iceberg.PrimitiveTypes.Float32):
		return arrow.PrimitiveTypes.Float32
	case t.Equals(iceberg.PrimitiveTypes.Float64):
		return arrow.PrimitiveTypes.Float64
	case t.Equals(iceberg.PrimitiveTypes.TimestampTz):
		return &arrow.TimestampType{Unit: arrow.Microsecond, TimeZone: "UTC"}
	default:
		return arrow.BinaryTypes.String
	}
}

func appendArrowValue(b array.Builder, v any) {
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
			tb.Append(strings.EqualFold(x, "true") || x == "1")
		default:
			tb.AppendNull()
		}
	case *array.Int32Builder:
		if n, ok := toInt64(v); ok {
			tb.Append(int32(n))
		} else {
			tb.AppendNull()
		}
	case *array.Int64Builder:
		if n, ok := toInt64(v); ok {
			tb.Append(n)
		} else {
			tb.AppendNull()
		}
	case *array.Float32Builder:
		if f, ok := toFloat64(v); ok {
			tb.Append(float32(f))
		} else {
			tb.AppendNull()
		}
	case *array.Float64Builder:
		if f, ok := toFloat64(v); ok {
			tb.Append(f)
		} else {
			tb.AppendNull()
		}
	case *array.TimestampBuilder:
		switch x := v.(type) {
		case time.Time:
			tb.Append(arrow.Timestamp(x.UTC().UnixMicro()))
		case string:
			if ts, err := time.Parse(time.RFC3339Nano, x); err == nil {
				tb.Append(arrow.Timestamp(ts.UTC().UnixMicro()))
			} else if ts, err := time.Parse("2006-01-02 15:04:05", x); err == nil {
				tb.Append(arrow.Timestamp(ts.UTC().UnixMicro()))
			} else {
				tb.AppendNull()
			}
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
			switch reflect.ValueOf(x).Kind() {
			case reflect.Slice, reflect.Map, reflect.Struct:
				tb.Append(engine.JSONText(x))
			default:
				tb.Append(fmt.Sprint(x))
			}
		}
	default:
		b.AppendNull()
	}
}

func readScanRows(ctx context.Context, scan *table.Scan, limit int) ([]map[string]any, error) {
	_, rdr, err := scan.ToArrowRecords(ctx)
	if err != nil {
		return nil, fmt.Errorf("iceberg scan to arrow: %w", err)
	}
	return collectRecordBatches(rdr, limit)
}

func collectRecordBatches(rdr func(func(arrow.RecordBatch, error) bool), limit int) ([]map[string]any, error) {
	rows := []map[string]any{}
	for rec, rerr := range rdr {
		if rerr != nil {
			return nil, rerr
		}
		sc := rec.Schema()
		nRows := int(rec.NumRows())
		nCols := int(rec.NumCols())
		for rowIdx := 0; rowIdx < nRows; rowIdx++ {
			if limit > 0 && len(rows) >= limit {
				rec.Release()
				return rows, nil
			}
			m := make(map[string]any, nCols)
			for colIdx := 0; colIdx < nCols; colIdx++ {
				m[sc.Field(colIdx).Name] = arrowCellValue(rec.Column(colIdx), rowIdx)
			}
			rows = append(rows, m)
		}
		rec.Release()
	}
	return rows, nil
}

func arrowCellValue(col arrow.Array, idx int) any {
	if col.IsNull(idx) {
		return nil
	}
	switch a := col.(type) {
	case *array.Boolean:
		return a.Value(idx)
	case *array.Int32:
		return int64(a.Value(idx))
	case *array.Int64:
		return a.Value(idx)
	case *array.Float32:
		return float64(a.Value(idx))
	case *array.Float64:
		return a.Value(idx)
	case *array.String:
		return a.Value(idx)
	case *array.LargeString:
		return a.Value(idx)
	case *array.Timestamp:
		return a.Value(idx).ToTime(a.DataType().(*arrow.TimestampType).Unit).UTC().Format(time.RFC3339Nano)
	default:
		return col.ValueStr(idx)
	}
}

func toInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int8:
		return int64(x), true
	case int16:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case float32:
		return int64(x), true
	case float64:
		return int64(x), true
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}
