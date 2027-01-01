package engine

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ExecuteOutOfCoreIcebergCoW performs streaming Parquet-to-Parquet Copy-on-Write MERGE or SCD_TYPE_2
// inside an isolated, air-gapped single-connection DuckDB instance configured with bounded memory_limit
// and temp_directory disk spill. Zero dataset rows are materialized into Go memory.
func ExecuteOutOfCoreIcebergCoW(
	ctx context.Context,
	mode string,
	existingParquetPath string,
	existingCols []string,
	incomingParquetPath string,
	incomingCols []string,
	outParquetPath string,
	opts IcebergWriteOptions,
) ([]string, int64, error) {
	mode = strings.ToUpper(strings.TrimSpace(mode))
	switch mode {
	case IcebergModeMerge:
		if len(opts.MergeKeys) == 0 {
			return nil, 0, NewAPIError(http.StatusBadRequest, "INVALID_MERGE_KEYS", "MERGE mode requires at least one mergeKey column")
		}
		if err := ValidateSafeDeleteWhen(opts.DeleteWhen); err != nil {
			return nil, 0, err
		}
	case IcebergModeSCDType2:
		if len(opts.BusinessKeys) == 0 {
			return nil, 0, NewAPIError(http.StatusBadRequest, "INVALID_SCD2_KEYS", "SCD_TYPE_2 mode requires at least one businessKey column")
		}
	default:
		return nil, 0, NewAPIError(http.StatusBadRequest, "INVALID_WRITE_MODE", "unsupported out-of-core CoW mode %q", mode)
	}

	tmpBase := strings.TrimSpace(opts.TempDir)
	if tmpBase == "" {
		tmpBase = filepath.Dir(outParquetPath)
	}
	spillDir, err := os.MkdirTemp(tmpBase, "duckdb-cow-spill-*")
	if err != nil {
		return nil, 0, fmt.Errorf("create cow spill dir: %w", err)
	}
	defer os.RemoveAll(spillDir)

	db, err := sql.Open("duckdb", "")
	if err != nil {
		return nil, 0, fmt.Errorf("open duckdb for iceberg CoW: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	mem := strings.TrimSpace(opts.MemoryLimit)
	if mem == "" {
		mem = "512MB"
	}
	for _, stmt := range []string{
		fmt.Sprintf(`SET memory_limit = '%s'`, escLit(mem)),
		fmt.Sprintf(`SET temp_directory = '%s'`, escLit(spillDir)),
		`SET max_temp_directory_size = '20GB'`,
		`SET threads = 2`,
		`SET preserve_insertion_order = true`,
		`SET autoinstall_known_extensions = false`,
		`SET autoload_known_extensions = false`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return nil, 0, fmt.Errorf("configure duckdb CoW (%s): %w", stmt, err)
		}
	}

	// Bind incoming Parquet view.
	incColsActual, err := bindParquetView(ctx, db, "cow_inc_raw", incomingParquetPath)
	if err != nil {
		return nil, 0, fmt.Errorf("bind incoming parquet: %w", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TEMP VIEW cow_inc_src AS SELECT * FROM cow_inc_raw`); err != nil {
		return nil, 0, fmt.Errorf("create cow_inc_src view: %w", err)
	}
	if len(incColsActual) == 0 {
		incColsActual = dedupeOrderedStrings(incomingCols)
	}
	incColSet := makeSet(incColsActual)
	incCount := countTableRows(ctx, db, "cow_inc_src")

	// Bind optional existing Parquet view.
	var extColsActual []string
	var extColSet map[string]bool
	hasExisting := false
	if strings.TrimSpace(existingParquetPath) != "" {
		extColsActual, err = bindParquetView(ctx, db, "cow_ext_src", existingParquetPath)
		if err != nil {
			return nil, 0, fmt.Errorf("bind existing parquet: %w", err)
		}
		if len(extColsActual) == 0 {
			extColsActual = dedupeOrderedStrings(existingCols)
		}
		extColSet = makeSet(extColsActual)
		if countTableRows(ctx, db, "cow_ext_src") > 0 {
			hasExisting = true
		}
	}

	// Preserve existing column types when an incoming batch has all-NULL values for a shared column
	// (preventing DuckDB CASE/UNION from promoting DOUBLE/BIGINT/BOOLEAN columns to VARCHAR).
	if hasExisting && incCount > 0 && len(incColsActual) > 0 {
		if err := alignAllNullIncomingColumnTypes(ctx, db, incColsActual, extColSet); err != nil {
			return nil, 0, err
		}
	}

	if mode == IcebergModeMerge {
		return executeOutOfCoreMerge(ctx, db, hasExisting, extColsActual, extColSet, incColsActual, incColSet, incCount, outParquetPath, opts)
	}
	return executeOutOfCoreSCD2(ctx, db, hasExisting, extColsActual, extColSet, incColsActual, incColSet, incCount, outParquetPath, opts)
}

func alignAllNullIncomingColumnTypes(ctx context.Context, db *sql.DB, incCols []string, extColSet map[string]bool) error {
	extTypes, err := describeColumnTypes(ctx, db, "cow_ext_src")
	if err != nil {
		return err
	}
	incTypes, err := describeColumnTypes(ctx, db, "cow_inc_raw")
	if err != nil {
		return err
	}
	castTo := map[string]string{}
	for _, c := range incCols {
		if !extColSet[c] {
			continue
		}
		et, it := extTypes[c], incTypes[c]
		if et == "" || et == it {
			continue
		}
		var nonNull int64
		if err := db.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM cow_inc_raw WHERE %s IS NOT NULL`, qIdent(c))).Scan(&nonNull); err != nil {
			return fmt.Errorf("count non-null incoming %q: %w", c, err)
		}
		if nonNull == 0 {
			castTo[c] = et
		}
	}
	if len(castTo) == 0 {
		return nil
	}
	proj := make([]string, len(incCols))
	for i, c := range incCols {
		if targetType, ok := castTo[c]; ok {
			proj[i] = fmt.Sprintf(`CAST(NULL AS %s) AS %s`, targetType, qIdent(c))
		} else {
			proj[i] = qIdent(c)
		}
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE OR REPLACE TEMP VIEW cow_inc_src AS SELECT %s FROM cow_inc_raw`, strings.Join(proj, ", "))); err != nil {
		return fmt.Errorf("align all-null incoming column types: %w", err)
	}
	return nil
}

func describeColumnTypes(ctx context.Context, db *sql.DB, viewName string) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`SELECT column_name, column_type FROM (DESCRIBE %s)`, viewName))
	if err != nil {
		return nil, fmt.Errorf("describe %s: %w", viewName, err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			return nil, err
		}
		out[name] = typ
	}
	return out, rows.Err()
}

func bindParquetView(ctx context.Context, db *sql.DB, viewName, path string) ([]string, error) {
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TEMP VIEW %s AS SELECT * FROM read_parquet('%s')`, viewName, escLit(path))); err != nil {
		return nil, err
	}
	return tableColumnNames(ctx, db, viewName), nil
}

func checkRequiredKeysNotNull(ctx context.Context, db *sql.DB, viewName string, colSet map[string]bool, keys []string, whereClause string) error {
	for _, k := range keys {
		if !colSet[k] {
			return NewAPIError(http.StatusBadRequest, "MISSING_KEY_VALUE", "row is missing required key column %q", k)
		}
		q := fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE %s IS NULL`, viewName, qIdent(k))
		if whereClause != "" {
			q = fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE (%s) AND %s IS NULL`, viewName, whereClause, qIdent(k))
		}
		var n int64
		if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil {
			return fmt.Errorf("check non-null key %q on %s: %w", k, viewName, err)
		}
		if n > 0 {
			return NewAPIError(http.StatusBadRequest, "MISSING_KEY_VALUE", "row is missing required key column %q", k)
		}
	}
	return nil
}

func executeOutOfCoreMerge(
	ctx context.Context,
	db *sql.DB,
	hasExisting bool,
	extCols []string,
	extColSet map[string]bool,
	incCols []string,
	incColSet map[string]bool,
	incCount int,
	outParquetPath string,
	opts IcebergWriteOptions,
) ([]string, int64, error) {
	if incCount > 0 {
		if err := checkRequiredKeysNotNull(ctx, db, "cow_inc_src", incColSet, opts.MergeKeys, ""); err != nil {
			return nil, 0, err
		}
	}
	if hasExisting {
		if err := checkRequiredKeysNotNull(ctx, db, "cow_ext_src", extColSet, opts.MergeKeys, ""); err != nil {
			return nil, 0, err
		}
	}

	delSQL, err := CompileDeleteWhenDuckDBSQLForColumns(opts.DeleteWhen, "", incColSet)
	if err != nil {
		return nil, 0, err
	}

	keyPartExprs := make([]string, len(opts.MergeKeys))
	for i, k := range opts.MergeKeys {
		keyPartExprs[i] = fmt.Sprintf(`CAST(%s AS VARCHAR)`, qIdent(k))
	}
	keyPart := strings.Join(keyPartExprs, ", ")

	outCols := dedupeOrderedStrings(append(append([]string(nil), extCols...), incCols...))
	if len(outCols) == 0 {
		return nil, 0, NewAPIError(http.StatusBadRequest, "EMPTY_SCHEMA", "MERGE output has zero columns")
	}

	var selectSQL string
	if !hasExisting {
		proj := make([]string, len(outCols))
		for i, c := range outCols {
			if incColSet[c] {
				proj[i] = qIdent(c)
			} else {
				proj[i] = fmt.Sprintf(`CAST(NULL AS VARCHAR) AS %s`, qIdent(c))
			}
		}
		selectSQL = fmt.Sprintf(`
WITH inc_num AS (
  SELECT *, ROW_NUMBER() OVER () AS _onto_inc_seq, (%s) AS _onto_del
  FROM cow_inc_src
),
inc_dedup AS (
  SELECT *, ROW_NUMBER() OVER (PARTITION BY %s ORDER BY _onto_inc_seq DESC) AS _onto_rn
  FROM inc_num
)
SELECT %s
FROM inc_dedup
WHERE _onto_rn = 1 AND NOT COALESCE(_onto_del, FALSE)
ORDER BY _onto_inc_seq`, delSQL, keyPart, strings.Join(proj, ", "))
	} else {
		joinConds := make([]string, len(opts.MergeKeys))
		for i, k := range opts.MergeKeys {
			joinConds[i] = fmt.Sprintf(`CAST(e.%s AS VARCHAR) = CAST(i.%s AS VARCHAR)`, qIdent(k), qIdent(k))
		}
		proj := make([]string, len(outCols))
		for i, c := range outCols {
			inExt := extColSet[c]
			inInc := incColSet[c]
			qc := qIdent(c)
			switch {
			case inExt && inInc:
				proj[i] = fmt.Sprintf(`CASE WHEN i._onto_inc_seq IS NOT NULL THEN i.%s ELSE e.%s END AS %s`, qc, qc, qc)
			case inExt && !inInc:
				if opts.PartialUpdate {
					proj[i] = fmt.Sprintf(`e.%s AS %s`, qc, qc)
				} else {
					proj[i] = fmt.Sprintf(`CASE WHEN i._onto_inc_seq IS NOT NULL THEN NULL ELSE e.%s END AS %s`, qc, qc)
				}
			default: // !inExt && inInc
				proj[i] = fmt.Sprintf(`i.%s AS %s`, qc, qc)
			}
		}
		selectSQL = fmt.Sprintf(`
WITH ext_num AS (
  SELECT *, ROW_NUMBER() OVER () AS _onto_ext_seq
  FROM cow_ext_src
),
ext_dedup AS (
  SELECT * FROM (
    SELECT *, ROW_NUMBER() OVER (PARTITION BY %s ORDER BY _onto_ext_seq DESC) AS _onto_rn
    FROM ext_num
  ) WHERE _onto_rn = 1
),
inc_num AS (
  SELECT *, ROW_NUMBER() OVER () AS _onto_inc_seq, (%s) AS _onto_del
  FROM cow_inc_src
),
inc_dedup AS (
  SELECT * FROM (
    SELECT *, ROW_NUMBER() OVER (PARTITION BY %s ORDER BY _onto_inc_seq DESC) AS _onto_rn
    FROM inc_num
  ) WHERE _onto_rn = 1
)
SELECT %s
FROM ext_dedup e
FULL OUTER JOIN inc_dedup i ON %s
WHERE i._onto_inc_seq IS NULL OR NOT COALESCE(i._onto_del, FALSE)
ORDER BY COALESCE(e._onto_ext_seq, 9223372036854775807), COALESCE(i._onto_inc_seq, 0)`,
			keyPart, delSQL, keyPart, strings.Join(proj, ", "), strings.Join(joinConds, " AND "))
	}

	copySQL := fmt.Sprintf(`COPY (%s) TO '%s' (FORMAT PARQUET, COMPRESSION ZSTD)`, selectSQL, escLit(outParquetPath))
	if _, err := db.ExecContext(ctx, copySQL); err != nil {
		return nil, 0, fmt.Errorf("duckdb out-of-core MERGE: %w", err)
	}
	var written int64
	if err := db.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM read_parquet('%s')`, escLit(outParquetPath))).Scan(&written); err != nil {
		return nil, 0, fmt.Errorf("count merged parquet rows: %w", err)
	}
	return outCols, written, nil
}

func executeOutOfCoreSCD2(
	ctx context.Context,
	db *sql.DB,
	hasExisting bool,
	extCols []string,
	extColSet map[string]bool,
	incCols []string,
	incColSet map[string]bool,
	incCount int,
	outParquetPath string,
	opts IcebergWriteOptions,
) ([]string, int64, error) {
	if incCount > 0 {
		if err := checkRequiredKeysNotNull(ctx, db, "cow_inc_src", incColSet, opts.BusinessKeys, ""); err != nil {
			return nil, 0, err
		}
	}
	activePred := "TRUE"
	if hasExisting && extColSet[SCD2IsCurrentColumn] {
		activePred = fmt.Sprintf(`COALESCE(TRY_CAST(%s AS BOOLEAN), LOWER(TRIM(CAST(%s AS VARCHAR))) IN ('true', '1'), TRUE)`,
			qIdent(SCD2IsCurrentColumn), qIdent(SCD2IsCurrentColumn))
	}
	if hasExisting {
		if err := checkRequiredKeysNotNull(ctx, db, "cow_ext_src", extColSet, opts.BusinessKeys, activePred); err != nil {
			return nil, 0, err
		}
	}

	batchTS := time.Now().UTC()
	if opts.NowFunc != nil {
		batchTS = opts.NowFunc().UTC()
	}
	batchTSStr := batchTS.Format(time.RFC3339Nano)
	batchTSDuck := batchTS.Format("2006-01-02 15:04:05.999999")

	scdSysSet := map[string]bool{
		SCD2ValidFromColumn: true,
		SCD2ValidToColumn:   true,
		SCD2IsCurrentColumn: true,
	}
	var userCols []string
	seenUser := map[string]bool{}
	for _, c := range append(append([]string(nil), extCols...), incCols...) {
		if c == "" || scdSysSet[c] || seenUser[c] {
			continue
		}
		seenUser[c] = true
		userCols = append(userCols, c)
	}
	if len(userCols) == 0 {
		return nil, 0, NewAPIError(http.StatusBadRequest, "EMPTY_SCHEMA", "SCD_TYPE_2 output has zero business columns")
	}
	outCols := append(append([]string(nil), userCols...), SCD2ValidFromColumn, SCD2ValidToColumn, SCD2IsCurrentColumn)

	bkSet := makeSet(opts.BusinessKeys)
	var hashCols []string
	for _, c := range userCols {
		if !bkSet[c] {
			hashCols = append(hashCols, c)
		}
	}
	sort.Strings(hashCols)

	buildPayloadHash := func(alias string, present map[string]bool) string {
		if len(hashCols) == 0 {
			return `sha256('')`
		}
		parts := make([]string, 0, len(hashCols))
		for _, c := range hashCols {
			if !present[c] {
				continue
			}
			ref := qIdent(c)
			if alias != "" {
				ref = alias + "." + ref
			}
			parts = append(parts, fmt.Sprintf(`CASE WHEN %s IS NULL THEN '' ELSE '%s' || chr(0) || CAST(%s AS VARCHAR) || chr(1) END`,
				ref, escLit(c), ref))
		}
		if len(parts) == 0 {
			return `sha256('')`
		}
		return fmt.Sprintf(`sha256(%s)`, strings.Join(parts, " || "))
	}

	keyPart := func(alias string) string {
		ps := make([]string, len(opts.BusinessKeys))
		for i, k := range opts.BusinessKeys {
			if alias != "" {
				ps[i] = fmt.Sprintf(`CAST(%s.%s AS VARCHAR)`, alias, qIdent(k))
			} else {
				ps[i] = fmt.Sprintf(`CAST(%s AS VARCHAR)`, qIdent(k))
			}
		}
		return strings.Join(ps, ", ")
	}
	keyJoin := func(a, b string) string {
		cs := make([]string, len(opts.BusinessKeys))
		for i, k := range opts.BusinessKeys {
			cs[i] = fmt.Sprintf(`CAST(%s.%s AS VARCHAR) = CAST(%s.%s AS VARCHAR)`, a, qIdent(k), b, qIdent(k))
		}
		return strings.Join(cs, " AND ")
	}

	orderExpr := "_onto_inc_seq ASC"
	if oc := strings.TrimSpace(opts.OrderByColumn); oc != "" && incColSet[oc] {
		qoc := qIdent(oc)
		orderExpr = fmt.Sprintf(`TRY_CAST(%s AS DOUBLE) ASC NULLS FIRST, CAST(%s AS VARCHAR) ASC NULLS FIRST, _onto_inc_seq ASC`, qoc, qoc)
	}

	effTSExpr := fmt.Sprintf(`CASE WHEN _grp_cnt = 1 OR _grp_rn = 1 THEN '%s' ELSE regexp_replace(regexp_replace(strftime(CAST('%s' AS TIMESTAMP) + ((_grp_rn - 1) * INTERVAL 1 MILLISECOND), '%%Y-%%m-%%dT%%H:%%M:%%S.%%fZ'), '(\.[0-9]*?[1-9])0+Z$', '\1Z'), '\.0+Z$', 'Z') END`,
		escLit(batchTSStr), escLit(batchTSDuck))

	incHashExpr := buildPayloadHash("", incColSet)
	extHashExpr := buildPayloadHash("", extColSet)

	// Project userCols cleanly from a source alias (casting missing columns to NULL).
	projUser := func(alias string, present map[string]bool) string {
		ps := make([]string, len(userCols))
		for i, c := range userCols {
			qc := qIdent(c)
			if present[c] {
				if alias != "" {
					ps[i] = fmt.Sprintf(`%s.%s AS %s`, alias, qc, qc)
				} else {
					ps[i] = qc
				}
			} else {
				ps[i] = fmt.Sprintf(`NULL AS %s`, qc)
			}
		}
		return strings.Join(ps, ", ")
	}

	var extCTEs string
	var extValidFromExpr string
	if hasExisting {
		if extColSet[SCD2ValidFromColumn] {
			extValidFromExpr = fmt.Sprintf(`CAST(e.%s AS VARCHAR)`, qIdent(SCD2ValidFromColumn))
		} else {
			extValidFromExpr = fmt.Sprintf(`'%s'`, escLit(batchTSStr))
		}
		extValidToExpr := "CAST(NULL AS VARCHAR)"
		if extColSet[SCD2ValidToColumn] {
			extValidToExpr = fmt.Sprintf(`CAST(e.%s AS VARCHAR)`, qIdent(SCD2ValidToColumn))
		}
		extCTEs = fmt.Sprintf(`
ext_num AS (
  SELECT *, ROW_NUMBER() OVER () AS _onto_ext_seq FROM cow_ext_src
),
ext_closed AS (
  SELECT %s, %s AS %s, %s AS %s, FALSE AS %s
  FROM ext_num e
  WHERE NOT (%s)
),
ext_active_all AS (
  SELECT *, %s AS _payload_hash,
         ROW_NUMBER() OVER (PARTITION BY %s ORDER BY _onto_ext_seq DESC) AS _act_rn
  FROM ext_num
  WHERE %s
),
ext_active AS (
  SELECT * FROM ext_active_all WHERE _act_rn = 1
),`,
			projUser("e", extColSet),
			extValidFromExpr, qIdent(SCD2ValidFromColumn),
			extValidToExpr, qIdent(SCD2ValidToColumn),
			qIdent(SCD2IsCurrentColumn),
			activePred,
			extHashExpr,
			keyPart(""),
			activePred,
		)
	} else {
		extValidFromExpr = fmt.Sprintf(`'%s'`, escLit(batchTSStr))
		nullKeys := make([]string, len(opts.BusinessKeys))
		for i, k := range opts.BusinessKeys {
			nullKeys[i] = fmt.Sprintf(`CAST(NULL AS VARCHAR) AS %s`, qIdent(k))
		}
		extCTEs = fmt.Sprintf(`
ext_closed AS (
  SELECT %s, CAST(NULL AS VARCHAR) AS %s, CAST(NULL AS VARCHAR) AS %s, FALSE AS %s
  WHERE FALSE
),
ext_active AS (
  SELECT %s, CAST(NULL AS VARCHAR) AS _payload_hash, CAST(NULL AS BIGINT) AS _onto_ext_seq
  WHERE FALSE
),`,
			projUser("", map[string]bool{}),
			qIdent(SCD2ValidFromColumn), qIdent(SCD2ValidToColumn), qIdent(SCD2IsCurrentColumn),
			strings.Join(nullKeys, ", "),
		)
	}

	var extActiveOutputSQL string
	if hasExisting {
		closeMissingBranch := ""
		if opts.CloseDeletedRows {
			closeMissingBranch = fmt.Sprintf(`WHEN ik._present IS NULL THEN '%s' `, escLit(batchTSStr))
		}
		closeMissingIsCur := ""
		if opts.CloseDeletedRows {
			closeMissingIsCur = `WHEN ik._present IS NULL THEN FALSE `
		}
		extActiveOutputSQL = fmt.Sprintf(`
UNION ALL
SELECT %s,
       %s AS %s,
       CASE WHEN fc._first_ts IS NOT NULL THEN fc._first_ts %sELSE CAST(NULL AS VARCHAR) END AS %s,
       CASE WHEN fc._first_ts IS NOT NULL THEN FALSE %sELSE TRUE END AS %s
FROM ext_active e
LEFT JOIN first_change fc ON %s
LEFT JOIN inc_keys ik ON %s`,
			projUser("e", extColSet),
			extValidFromExpr, qIdent(SCD2ValidFromColumn),
			closeMissingBranch, qIdent(SCD2ValidToColumn),
			closeMissingIsCur, qIdent(SCD2IsCurrentColumn),
			keyJoin("e", "fc"),
			keyJoin("e", "ik"),
		)
	}

	incKeySelect := make([]string, len(opts.BusinessKeys))
	for i, k := range opts.BusinessKeys {
		incKeySelect[i] = qIdent(k)
	}
	incKeyCols := strings.Join(incKeySelect, ", ")

	selectSQL := fmt.Sprintf(`
WITH %s
inc_num AS (
  SELECT *, ROW_NUMBER() OVER () AS _onto_inc_seq, %s AS _payload_hash
  FROM cow_inc_src
),
inc_ordered AS (
  SELECT *,
         ROW_NUMBER() OVER (PARTITION BY %s ORDER BY %s) AS _grp_rn,
         COUNT(*) OVER (PARTITION BY %s) AS _grp_cnt
  FROM inc_num
),
inc_ts AS (
  SELECT *, %s AS _eff_ts
  FROM inc_ordered
),
inc_with_prev AS (
  SELECT i.*,
         CASE WHEN i._grp_rn = 1 THEN e._payload_hash
              ELSE LAG(i._payload_hash) OVER (PARTITION BY %s ORDER BY i._grp_rn)
         END AS _prev_hash
  FROM inc_ts i
  LEFT JOIN ext_active e ON %s
),
inc_changes AS (
  SELECT * FROM inc_with_prev
  WHERE _prev_hash IS NULL OR _payload_hash <> _prev_hash
),
inc_changes_ver AS (
  SELECT *,
         LEAD(_eff_ts) OVER (PARTITION BY %s ORDER BY _grp_rn) AS _next_eff_ts
  FROM inc_changes
),
first_change AS (
  SELECT %s, MIN(_eff_ts) AS _first_ts
  FROM inc_changes
  GROUP BY %s
),
inc_keys AS (
  SELECT DISTINCT %s, TRUE AS _present
  FROM cow_inc_src
)
SELECT * FROM ext_closed
%s
UNION ALL
SELECT %s,
       _eff_ts AS %s,
       _next_eff_ts AS %s,
       (_next_eff_ts IS NULL) AS %s
FROM inc_changes_ver`,
		extCTEs,
		incHashExpr,
		keyPart(""), orderExpr,
		keyPart(""),
		effTSExpr,
		keyPart("i"),
		keyJoin("i", "e"),
		keyPart(""),
		incKeyCols,
		incKeyCols,
		incKeyCols,
		extActiveOutputSQL,
		projUser("", incColSet),
		qIdent(SCD2ValidFromColumn),
		qIdent(SCD2ValidToColumn),
		qIdent(SCD2IsCurrentColumn),
	)

	copySQL := fmt.Sprintf(`COPY (%s) TO '%s' (FORMAT PARQUET, COMPRESSION ZSTD)`, selectSQL, escLit(outParquetPath))
	if _, err := db.ExecContext(ctx, copySQL); err != nil {
		return nil, 0, fmt.Errorf("duckdb out-of-core SCD_TYPE_2: %w", err)
	}
	var written int64
	if err := db.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM read_parquet('%s')`, escLit(outParquetPath))).Scan(&written); err != nil {
		return nil, 0, fmt.Errorf("count scd2 parquet rows: %w", err)
	}
	return outCols, written, nil
}

func dedupeOrderedStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func makeSet(in []string) map[string]bool {
	m := make(map[string]bool, len(in))
	for _, s := range in {
		m[s] = true
	}
	return m
}
