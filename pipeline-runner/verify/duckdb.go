package verify

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "github.com/duckdb/duckdb-go/v2"
)

// DuckDBExtensionReport reports offline extension installation / loading verification results.
type DuckDBExtensionReport struct {
	DuckDBVersion     string   `json:"duckdbVersion"`
	Platform          string   `json:"platform"`
	ExtensionDir      string   `json:"extensionDir"`
	AutoinstallOff    bool     `json:"autoinstallOff"`
	Requested         []string `json:"requested"`
	Loaded            []string `json:"loaded"`
	S3SecretChecked   bool     `json:"s3SecretChecked"`
	PostgresScanReady bool     `json:"postgresScanReady"`
	MySQLReady        bool     `json:"mysqlReady,omitempty"`
	IcebergScanReady  bool     `json:"icebergScanReady,omitempty"`
	UnbundledRejected bool     `json:"unbundledRejected"`
	Passed            bool     `json:"passed"`
	DurationMs        int64    `json:"durationMs"`
	Error             string   `json:"error,omitempty"`
}

// InstallDuckDBExtensions downloads extensions into extDir during container image build (online build step).
func InstallDuckDBExtensions(ctx context.Context, extDir string, extensions []string) (*DuckDBExtensionReport, error) {
	start := time.Now()
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rep := &DuckDBExtensionReport{ExtensionDir: extDir, Requested: extensions}
	_ = db.QueryRowContext(ctx, `SELECT version()`).Scan(&rep.DuckDBVersion)
	_ = db.QueryRowContext(ctx, `PRAGMA platform`).Scan(&rep.Platform)

	if _, err := db.ExecContext(ctx, fmt.Sprintf(`SET extension_directory = '%s'`, strings.ReplaceAll(extDir, "'", "''"))); err != nil {
		return rep, err
	}
	for _, ext := range extensions {
		ext = strings.TrimSpace(ext)
		if ext == "" {
			continue
		}
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`INSTALL %s`, ext)); err != nil {
			rep.Error = fmt.Sprintf("INSTALL %s: %v", ext, err)
			rep.DurationMs = time.Since(start).Milliseconds()
			return rep, err
		}
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`LOAD %s`, ext)); err != nil {
			rep.Error = fmt.Sprintf("LOAD %s: %v", ext, err)
			rep.DurationMs = time.Since(start).Milliseconds()
			return rep, err
		}
		rep.Loaded = append(rep.Loaded, ext)
	}
	rep.Passed = true
	rep.DurationMs = time.Since(start).Milliseconds()
	return rep, nil
}

// RunDuckDBOfflineExtensionsCheck verifies pre-bundled extensions load with autoinstall/autoload disabled (air-gapped).
func RunDuckDBOfflineExtensionsCheck(ctx context.Context, extDir string, extensions []string) (*DuckDBExtensionReport, error) {
	start := time.Now()
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rep := &DuckDBExtensionReport{
		ExtensionDir:   extDir,
		AutoinstallOff: true,
		Requested:      extensions,
	}
	_ = db.QueryRowContext(ctx, `SELECT version()`).Scan(&rep.DuckDBVersion)
	_ = db.QueryRowContext(ctx, `PRAGMA platform`).Scan(&rep.Platform)

	setupStmts := []string{
		`SET autoinstall_known_extensions = false`,
		`SET autoload_known_extensions = false`,
	}
	if extDir != "" {
		setupStmts = append(setupStmts, fmt.Sprintf(`SET extension_directory = '%s'`, strings.ReplaceAll(extDir, "'", "''")))
	}
	for _, stmt := range setupStmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			rep.Error = fmt.Sprintf("%s: %v", stmt, err)
			rep.DurationMs = time.Since(start).Milliseconds()
			return rep, err
		}
	}

	for _, ext := range extensions {
		ext = strings.TrimSpace(ext)
		if ext == "" {
			continue
		}
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`LOAD %s`, ext)); err != nil {
			rep.Error = fmt.Sprintf("offline LOAD %s failed: %v", ext, err)
			rep.DurationMs = time.Since(start).Milliseconds()
			return rep, err
		}
	}

	rows, err := db.QueryContext(ctx, `SELECT extension_name, array_to_string(aliases, ',') FROM duckdb_extensions() WHERE loaded = true ORDER BY extension_name`)
	if err != nil {
		return rep, err
	}
	defer rows.Close()
	loadedSet := map[string]bool{}
	for rows.Next() {
		var name, aliases string
		if err := rows.Scan(&name, &aliases); err != nil {
			return rep, err
		}
		rep.Loaded = append(rep.Loaded, name)
		loadedSet[name] = true
		for _, a := range strings.Split(aliases, ",") {
			if a = strings.TrimSpace(a); a != "" {
				loadedSet[a] = true
			}
		}
	}

	// Verify httpfs S3 secret registration works completely offline.
	if loadedSet["httpfs"] {
		if _, err := db.ExecContext(ctx, `
CREATE OR REPLACE SECRET test_s3_offline (
	TYPE S3,
	KEY_ID 'onto',
	SECRET 'ontorustfssecret',
	REGION 'us-east-1',
	ENDPOINT '127.0.0.1:9000',
	URL_STYLE 'path',
	USE_SSL false
)`); err != nil {
			rep.Error = fmt.Sprintf("httpfs S3 secret check failed: %v", err)
			rep.DurationMs = time.Since(start).Milliseconds()
			return rep, err
		}
		rep.S3SecretChecked = true
	}

	// Verify postgres_scanner secret type & functions are registered offline.
	if loadedSet["postgres"] || loadedSet["postgres_scanner"] {
		if _, err := db.ExecContext(ctx, `
CREATE OR REPLACE SECRET test_pg_offline (
	TYPE POSTGRES,
	HOST '127.0.0.1',
	PORT 5432,
	DATABASE 'ontology',
	USER 'onto',
	PASSWORD 'onto'
)`); err != nil {
			rep.Error = fmt.Sprintf("postgres secret check failed: %v", err)
			rep.DurationMs = time.Since(start).Milliseconds()
			return rep, err
		}
		var pgFnCount int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM duckdb_functions() WHERE function_name LIKE 'postgres%'`).Scan(&pgFnCount); err == nil && pgFnCount > 0 {
			rep.PostgresScanReady = true
		}
	}

	// Verify mysql_scanner secret type if requested.
	if loadedSet["mysql"] || loadedSet["mysql_scanner"] {
		if _, err := db.ExecContext(ctx, `
CREATE OR REPLACE SECRET test_mysql_offline (
	TYPE MYSQL,
	HOST '127.0.0.1',
	PORT 3306,
	DATABASE 'app',
	USER 'root',
	PASSWORD 'secret'
)`); err != nil {
			rep.Error = fmt.Sprintf("mysql secret check failed: %v", err)
			rep.DurationMs = time.Since(start).Milliseconds()
			return rep, err
		}
		rep.MySQLReady = true
	}

	// Verify iceberg_scan function if iceberg extension was requested.
	if loadedSet["iceberg"] {
		var iceFnCount int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM duckdb_functions() WHERE function_name = 'iceberg_scan'`).Scan(&iceFnCount); err == nil && iceFnCount > 0 {
			rep.IcebergScanReady = true
		}
	}

	// Negative test: confirm an unbundled extension cannot auto-install or load in air-gapped mode.
	if _, err := db.ExecContext(ctx, `LOAD spatial`); err != nil {
		rep.UnbundledRejected = true
	}

	for _, want := range extensions {
		if !loadedSet[want] {
			rep.Error = fmt.Sprintf("extension %q not reported as loaded", want)
			rep.DurationMs = time.Since(start).Milliseconds()
			return rep, fmt.Errorf("%s", rep.Error)
		}
	}
	rep.Passed = rep.S3SecretChecked && rep.PostgresScanReady && rep.UnbundledRejected
	if loadedSet["mysql"] && !rep.MySQLReady {
		rep.Passed = false
	}
	if loadedSet["iceberg"] && !rep.IcebergScanReady {
		rep.Passed = false
	}
	if !rep.Passed {
		rep.Error = fmt.Sprintf("functional verification incomplete: s3=%v pg=%v mysql=%v iceberg=%v unbundledRejected=%v",
			rep.S3SecretChecked, rep.PostgresScanReady, rep.MySQLReady, rep.IcebergScanReady, rep.UnbundledRejected)
		return rep, fmt.Errorf("%s", rep.Error)
	}
	rep.DurationMs = time.Since(start).Milliseconds()
	return rep, nil
}

// DuckDBBenchConfig configures the >=50 GB logical out-of-core memory-bounded benchmark.
type DuckDBBenchConfig struct {
	WorkDir           string
	MemoryLimit       string // e.g. "2GB"
	MaxTempSize       string // e.g. "20GB"
	Threads           int
	Partitions        int   // number of Parquet files generated
	RowsPerPartition  int64 // rows per Parquet file (e.g. 25 * 10,000,000 = 250,000,000 rows >= 50 GB uncompressed)
	DistinctAssets    int64 // cardinality for high-cardinality GROUP BY / JOIN
	KeepWorkDir       bool
}

// DuckDBBenchReport captures exact logical/compressed sizes, spill metrics, peak RSS, and query timings.
type DuckDBBenchReport struct {
	DuckDBVersion           string  `json:"duckdbVersion"`
	MemoryLimit             string  `json:"memoryLimit"`
	Threads                 int     `json:"threads"`
	Partitions              int     `json:"partitions"`
	TotalRows               int64   `json:"totalRows"`
	ParquetUncompressedGB   float64 `json:"parquetUncompressedGB"`
	ParquetCompressedGB     float64 `json:"parquetCompressedGB"`
	CompressionRatio        float64 `json:"compressionRatio"`
	GenerateSeconds         float64 `json:"generateSeconds"`
	AggSortSeconds          float64 `json:"aggSortSeconds"`
	AggDistinctGroups        int64   `json:"aggDistinctGroups"`
	AggOutputRows            int64   `json:"aggOutputRows"`
	PayloadBytesEvaluated    int64   `json:"payloadBytesEvaluated"`
	HashJoinSeconds          float64 `json:"hashJoinSeconds"`
	HashJoinMatchedRows      int64   `json:"hashJoinMatchedRows"`
	PeakSpillMB              float64 `json:"peakSpillMB"`
	PeakProcessRSSMB         float64 `json:"peakProcessRssMB"`
	LogicalThroughputGBPerS float64 `json:"logicalThroughputGBPerS"`
	Passed                  bool    `json:"passed"`
	Error                   string  `json:"error,omitempty"`
}

// RunDuckDB50GBBenchmark generates a ZSTD-compressed multi-file Parquet dataset whose Parquet metadata
// uncompressed volume is >= 50 GB (while staying ~3-5 GB on disk), then executes high-cardinality
// out-of-core GROUP BY + ORDER BY + Parquet output AND a 2M-row dimension HASH JOIN under a strict
// DuckDB memory_limit (default 2GB) while continuously sampling temp_directory spill and process RSS.
func RunDuckDB50GBBenchmark(ctx context.Context, cfg DuckDBBenchConfig) (*DuckDBBenchReport, error) {
	if cfg.MemoryLimit == "" {
		cfg.MemoryLimit = "2GB"
	}
	if cfg.MaxTempSize == "" {
		cfg.MaxTempSize = "20GB"
	}
	if cfg.Threads <= 0 {
		cfg.Threads = 4
	}
	if cfg.Partitions <= 0 {
		cfg.Partitions = 25
	}
	if cfg.RowsPerPartition <= 0 {
		cfg.RowsPerPartition = 10_000_000 // 25 * 10M = 250M rows (~55+ GB uncompressed)
	}
	if cfg.DistinctAssets <= 0 {
		cfg.DistinctAssets = 2_000_000
	}

	workDir := cfg.WorkDir
	if workDir == "" {
		var err error
		workDir, err = os.MkdirTemp("", "duckdb-50gb-bench-*")
		if err != nil {
			return nil, err
		}
	} else if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, err
	}
	if !cfg.KeepWorkDir {
		defer os.RemoveAll(workDir)
	}

	dataDir := filepath.Join(workDir, "parquet")
	spillDir := filepath.Join(workDir, "spill")
	outPath := filepath.Join(workDir, "agg_out.parquet")
	dimPath := filepath.Join(workDir, "dim_assets.parquet")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(spillDir, 0o755); err != nil {
		return nil, err
	}

	rep := &DuckDBBenchReport{
		MemoryLimit: cfg.MemoryLimit,
		Threads:     cfg.Threads,
		Partitions:  cfg.Partitions,
		TotalRows:   int64(cfg.Partitions) * cfg.RowsPerPartition,
	}

	// Generate ZSTD Parquet partitions (~53+ GiB uncompressed logical data, ~1.4-4 GiB on disk) + 2M-row dimension table.
	genStart := time.Now()
	genDB, err := sql.Open("duckdb", "")
	if err != nil {
		return nil, err
	}
	_ = genDB.QueryRowContext(ctx, `SELECT version()`).Scan(&rep.DuckDBVersion)
	_, _ = genDB.ExecContext(ctx, fmt.Sprintf(`SET memory_limit = '%s'; SET threads = %d; SET temp_directory = '%s';`,
		cfg.MemoryLimit, cfg.Threads, strings.ReplaceAll(spillDir, "'", "''")))

	// Dimension table: 2,000,000 distinct assets (~120 MB uncompressed)
	dimSQL := fmt.Sprintf(`
COPY (
	SELECT
		'ASSET-' || lpad(CAST(i AS VARCHAR), 8, '0') AS asset_id,
		'FLEET-' || CAST(i %% 64 AS VARCHAR) AS fleet_code,
		CAST((i %% 5) + 1 AS DOUBLE) * 1.15 AS cost_multiplier
	FROM range(0, %d) t(i)
) TO '%s' (FORMAT PARQUET, COMPRESSION ZSTD, ROW_GROUP_SIZE 500000);`,
		cfg.DistinctAssets, strings.ReplaceAll(dimPath, "'", "''"))
	if _, err := genDB.ExecContext(ctx, dimSQL); err != nil {
		_ = genDB.Close()
		return rep, fmt.Errorf("generate dimension parquet: %w", err)
	}

	// Fact partitions: each row ~280+ bytes uncompressed (unique per-row payload avoids Parquet dictionary collapse while ZSTD keeps disk footprint compact).
	for p := 0; p < cfg.Partitions; p++ {
		partPath := filepath.Join(dataDir, fmt.Sprintf("part_%03d.parquet", p))
		offset := int64(p) * cfg.RowsPerPartition
		partSQL := fmt.Sprintf(`
COPY (
	SELECT
		CAST(%d + i AS BIGINT) AS event_id,
		CAST((i %% 16) AS INTEGER) AS tenant_key,
		'ASSET-' || lpad(CAST(((%d + i * 2654435761) %% %d) AS VARCHAR), 8, '0') AS asset_id,
		'WO-2026-' || lpad(CAST((%d + i) %% 5000000 AS VARCHAR), 8, '0') AS work_order_ref,
		CASE (i %% 6)
			WHEN 0 THEN 'ENGINE_OVERHAUL'
			WHEN 1 THEN 'AVIONICS_CHECK'
			WHEN 2 THEN 'LANDING_GEAR'
			WHEN 3 THEN 'HYDRAULIC_VALVE'
			WHEN 4 THEN 'CABIN_PRESSURE'
			ELSE 'AIRFRAME_INSPECT'
		END AS category,
		'TELEMETRY_RECORD_V1|STATION=PVG-H3|CLASS=INTERNAL|SPEC=A350-900-MRO-BASELINE|ENGINE=TRENT-XWB-84|ZONE=BAY04|CHECK=C-CHECK-2026|PART=' || CAST(%d AS VARCHAR) || '|EVT=' || lpad(CAST(%d + i AS VARCHAR), 12, '0') || '|PADDING_BLOCK_0123456789ABCDEF0123456789ABCDEF' AS payload_text,
		CAST(((i %% 10000) + 1) AS DOUBLE) * 0.37 AS metric_value,
		TIMESTAMP '2026-01-01 00:00:00' + to_seconds(CAST((i %% 2592000) AS BIGINT)) AS created_ts
	FROM range(0, %d) t(i)
) TO '%s' (FORMAT PARQUET, COMPRESSION ZSTD, ROW_GROUP_SIZE 250000);`,
			offset, p*997, cfg.DistinctAssets, offset, p, offset, cfg.RowsPerPartition, strings.ReplaceAll(partPath, "'", "''"))
		if _, err := genDB.ExecContext(ctx, partSQL); err != nil {
			_ = genDB.Close()
			return rep, fmt.Errorf("generate partition %d: %w", p, err)
		}
	}

	// Read authoritative Parquet metadata totals across all generated partitions.
	globPattern := strings.ReplaceAll(filepath.Join(dataDir, "part_*.parquet"), "'", "''")
	var uncompBytes, compBytes int64
	if err := genDB.QueryRowContext(ctx, fmt.Sprintf(`
SELECT CAST(SUM(total_uncompressed_size) AS BIGINT), CAST(SUM(total_compressed_size) AS BIGINT)
FROM parquet_metadata('%s')`, globPattern)).Scan(&uncompBytes, &compBytes); err != nil {
		_ = genDB.Close()
		return rep, fmt.Errorf("read parquet_metadata: %w", err)
	}
	_ = genDB.Close()

	const gib = 1024.0 * 1024.0 * 1024.0
	rep.ParquetUncompressedGB = float64(uncompBytes) / gib
	rep.ParquetCompressedGB = float64(compBytes) / gib
	if compBytes > 0 {
		rep.CompressionRatio = float64(uncompBytes) / float64(compBytes)
	}
	rep.GenerateSeconds = time.Since(genStart).Seconds()

	// Execute heavy out-of-core queries under strict memory_limit with background spill & RSS monitor.
	benchDB, err := sql.Open("duckdb", "")
	if err != nil {
		return rep, err
	}
	defer benchDB.Close()

	for _, pragma := range []string{
		fmt.Sprintf(`SET memory_limit = '%s'`, cfg.MemoryLimit),
		fmt.Sprintf(`SET temp_directory = '%s'`, strings.ReplaceAll(spillDir, "'", "''")),
		fmt.Sprintf(`SET max_temp_directory_size = '%s'`, cfg.MaxTempSize),
		fmt.Sprintf(`SET threads = %d`, cfg.Threads),
		`SET preserve_insertion_order = false`,
	} {
		if _, err := benchDB.ExecContext(ctx, pragma); err != nil {
			return rep, fmt.Errorf("set %s: %w", pragma, err)
		}
	}

	monCtx, stopMon := context.WithCancel(ctx)
	var peakSpillBytes, peakRSSBytes int64
	var monWG sync.WaitGroup
	monWG.Add(1)
	go func() {
		defer monWG.Done()
		tk := time.NewTicker(200 * time.Millisecond)
		defer tk.Stop()
		sample := func() {
			if sz := dirSizeBytes(spillDir); sz > peakSpillBytes {
				peakSpillBytes = sz
			}
			if _, pk := currentAndPeakRSSBytes(); pk > peakRSSBytes {
				peakRSSBytes = pk
			}
		}
		sample()
		for {
			select {
			case <-monCtx.Done():
				sample()
				return
			case <-tk.C:
				sample()
			}
		}
	}()

	const mib = 1024.0 * 1024.0
	finalizeMetrics := func() {
		stopMon()
		monWG.Wait()
		rep.PeakSpillMB = float64(peakSpillBytes) / mib
		rep.PeakProcessRSSMB = float64(peakRSSBytes) / mib
	}

	// Query 1: Full >=50GB scan (forces full decode of payload_text via LENGTH) + high-cardinality GROUP BY (12M groups: asset_id x category) + external ORDER BY + Parquet write!
	q1Start := time.Now()
	q1SQL := fmt.Sprintf(`
COPY (
	SELECT
		asset_id,
		category,
		COUNT(*) AS cnt,
		SUM(metric_value) AS total_metric,
		SUM(LENGTH(payload_text)) AS payload_bytes,
		MIN(work_order_ref) AS first_wo,
		MAX(created_ts) AS last_ts
	FROM read_parquet('%s')
	GROUP BY asset_id, category
	ORDER BY total_metric DESC, asset_id ASC
) TO '%s' (FORMAT PARQUET, COMPRESSION ZSTD);`,
		globPattern, strings.ReplaceAll(outPath, "'", "''"))
	if _, err := benchDB.ExecContext(ctx, q1SQL); err != nil {
		finalizeMetrics()
		rep.Error = fmt.Sprintf("Query 1 (GROUP BY + ORDER BY) failed: %v", err)
		return rep, err
	}
	rep.AggSortSeconds = time.Since(q1Start).Seconds()

	if err := benchDB.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(*), COUNT(DISTINCT asset_id), CAST(SUM(payload_bytes) AS BIGINT) FROM read_parquet('%s')`,
		strings.ReplaceAll(outPath, "'", "''"))).Scan(&rep.AggOutputRows, &rep.AggDistinctGroups, &rep.PayloadBytesEvaluated); err != nil {
		finalizeMetrics()
		return rep, fmt.Errorf("verify agg output: %w", err)
	}

	// Query 2: Hash Join of >=50GB Parquet fact dataset (scanning full payload_text) with 2,000,000-row asset dimension table + fleet aggregation.
	q2Start := time.Now()
	var matchedRows int64
	var fleetWeightedSum float64
	var joinPayloadBytes int64
	q2SQL := fmt.Sprintf(`
SELECT CAST(SUM(cnt) AS BIGINT), SUM(weighted_sum), CAST(SUM(payload_bytes) AS BIGINT)
FROM (
	SELECT
		d.fleet_code,
		COUNT(*) AS cnt,
		SUM(f.metric_value * d.cost_multiplier) AS weighted_sum,
		SUM(LENGTH(f.payload_text)) AS payload_bytes
	FROM read_parquet('%s') f
	INNER JOIN read_parquet('%s') d ON f.asset_id = d.asset_id
	GROUP BY d.fleet_code
)`, globPattern, strings.ReplaceAll(dimPath, "'", "''"))
	if err := benchDB.QueryRowContext(ctx, q2SQL).Scan(&matchedRows, &fleetWeightedSum, &joinPayloadBytes); err != nil {
		finalizeMetrics()
		rep.Error = fmt.Sprintf("Query 2 (50GB Hash Join) failed: %v", err)
		return rep, err
	}
	rep.HashJoinSeconds = time.Since(q2Start).Seconds()
	rep.HashJoinMatchedRows = matchedRows

	finalizeMetrics()
	if rep.AggSortSeconds > 0 {
		rep.LogicalThroughputGBPerS = rep.ParquetUncompressedGB / rep.AggSortSeconds
	}
	if rep.ParquetUncompressedGB < 50.0 {
		rep.Error = fmt.Sprintf("uncompressed Parquet size %.2f GiB is below 50.0 GiB requirement", rep.ParquetUncompressedGB)
		return rep, fmt.Errorf("%s", rep.Error)
	}
	if rep.HashJoinMatchedRows != rep.TotalRows {
		rep.Error = fmt.Sprintf("hash join row count mismatch: got %d want %d", rep.HashJoinMatchedRows, rep.TotalRows)
		return rep, fmt.Errorf("%s", rep.Error)
	}
	if rep.PayloadBytesEvaluated != joinPayloadBytes || rep.PayloadBytesEvaluated < 35_000_000_000 {
		rep.Error = fmt.Sprintf("payload scan verification mismatch: q1=%d q2=%d", rep.PayloadBytesEvaluated, joinPayloadBytes)
		return rep, fmt.Errorf("%s", rep.Error)
	}
	rep.Passed = true
	return rep, nil
}

func dirSizeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
