package indexer

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// DefaultDiscoverMaxTables is the default upper bound on tables returned by one metadata discovery pass.
	DefaultDiscoverMaxTables = 200
	// MaxDiscoverTablesCap is the hard ceiling on tables returned by one metadata discovery pass.
	MaxDiscoverTablesCap = 200
	// DefaultDiscoverTimeout bounds total connection + metadata query wall-clock duration.
	DefaultDiscoverTimeout = 15 * time.Second

	// DiscoverStatusReady marks a source table with a valid single-column primary key ready for direct mapping.
	DiscoverStatusReady = "READY"
	// DiscoverStatusRequiresKeySelection marks a source table with missing, composite, or non-keyable primary keys
	// that requires explicit single-column key selection or explicit skipping.
	DiscoverStatusRequiresKeySelection = "COMPOSITE_PK_REQUIRES_KEY_SELECTION"
)

var (
	// ErrDiscoveryUnsupportedKind indicates the connector kind does not support tabular metadata discovery.
	ErrDiscoveryUnsupportedKind = errors.New("connector kind does not support metadata discovery")
	// ErrDiscoveryEgressRequired indicates an egress policy store is missing for a non-default or vaulted connector.
	ErrDiscoveryEgressRequired = errors.New("egress policy store is required for connector discovery")
)

// DiscoverOptions scopes a zero-row read-only metadata discovery pass.
type DiscoverOptions struct {
	Schema              string        `json:"schema,omitempty"`
	Prefix              string        `json:"prefix,omitempty"`
	MaxTables           int           `json:"maxTables,omitempty"`
	InferHeuristicLinks bool          `json:"inferHeuristicLinks,omitempty"`
	Timeout             time.Duration `json:"-"`
}

// DiscoveredColumn describes one source column and its deterministic Ontology property suggestion.
type DiscoveredColumn struct {
	Name              string `json:"name"`
	SourceType        string `json:"sourceType"`
	OntologyType      string `json:"ontologyType"`
	Nullable          bool   `json:"nullable"`
	IsPrimaryKey      bool   `json:"isPrimaryKey,omitempty"`
	PKOrdinal         int    `json:"pkOrdinal,omitempty"`
	ValidKeyCandidate bool   `json:"validKeyCandidate"`
	SuggestedProperty string `json:"suggestedProperty"`
	Comment           string `json:"comment,omitempty"`
}

// DiscoveredForeignKey describes one single-column foreign key constraint discovered in a source catalog.
type DiscoveredForeignKey struct {
	ConstraintName   string `json:"constraintName,omitempty"`
	Column           string `json:"column"`
	ReferencedSchema string `json:"referencedSchema,omitempty"`
	ReferencedTable  string `json:"referencedTable"`
	ReferencedColumn string `json:"referencedColumn"`
}

// SuggestedLink is a deterministic LinkType candidate inferred from a discovered foreign key
// or naming-convention heuristic match.
type SuggestedLink struct {
	APIName            string  `json:"apiName"`
	FromObjectType     string  `json:"fromObjectType"`
	FromAPIName        string  `json:"fromApiName"`
	ToObjectType       string  `json:"toObjectType"`
	ToAPIName          string  `json:"toApiName"`
	ForeignKeyColumn   string  `json:"foreignKeyColumn"`
	ForeignKeyProperty string  `json:"foreignKeyProperty"`
	ReferencedTable    string  `json:"referencedTable"`
	ReferencedColumn   string  `json:"referencedColumn"`
	InferenceSource    string  `json:"inferenceSource"` // DECLARED_FK | HEURISTIC_NAMING
	Confidence         float64 `json:"confidence"`
}

// DiscoveredTable describes one discovered source table or Parquet dataset.
type DiscoveredTable struct {
	Table                       string                 `json:"table"`
	Schema                      string                 `json:"schema,omitempty"`
	Name                        string                 `json:"name"`
	Comment                     string                 `json:"comment,omitempty"`
	Status                      string                 `json:"status"`
	ExistingObjectType          string                 `json:"existingObjectType,omitempty"`
	PrimaryKeyColumns           []string               `json:"primaryKeyColumns,omitempty"`
	SuggestedObjectType         string                 `json:"suggestedObjectType"`
	SuggestedPrimaryKeyColumn   string                 `json:"suggestedPrimaryKeyColumn,omitempty"`
	SuggestedPrimaryKeyProperty string                 `json:"suggestedPrimaryKeyProperty,omitempty"`
	SuggestedTitleProperty      string                 `json:"suggestedTitleProperty,omitempty"`
	SuggestedTimestampColumn    string                 `json:"suggestedTimestampColumn,omitempty"`
	Columns                     []DiscoveredColumn     `json:"columns"`
	ForeignKeys                 []DiscoveredForeignKey `json:"foreignKeys,omitempty"`
}

// DiscoveryReport is the read-only catalog inspection result returned by DiscoverConnector.
type DiscoveryReport struct {
	Connector      string            `json:"connector"`
	ConnectorKind  string            `json:"connectorKind"`
	Truncated      bool              `json:"truncated"`
	MaxTables      int               `json:"maxTables"`
	Tables         []DiscoveredTable `json:"tables"`
	SuggestedLinks []SuggestedLink   `json:"suggestedLinks"`
}

// DiscoverConnector inspects source catalog metadata across postgres, mysql, mssql, clickhouse, and s3_parquet
// without scanning any business rows, honoring per-organization secrets and egress allowlists.
func DiscoverConnector(
	ctx context.Context,
	addr connector.Addresses,
	name string,
	conn spec.Connector,
	opts DiscoverOptions,
) (*DiscoveryReport, error) {
	kind := NormalizeDiscoverConnectorKind(conn.Kind)
	if !SupportsMetadataDiscovery(kind) {
		return nil, fmt.Errorf("%w: %q", ErrDiscoveryUnsupportedKind, conn.Kind)
	}
	maxTables := clampDiscoverMaxTables(opts.MaxTables)
	timeout := clampDiscoverTimeout(opts.Timeout)
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	opts.MaxTables = maxTables
	opts.Timeout = timeout

	switch kind {
	case "postgres":
		dsn, dial, err := resolveDiscoverySQLDSN(dctx, addr, name, conn)
		if err != nil {
			return nil, err
		}
		pool, err := OpenPostgres(dctx, dsn, dial)
		if err != nil {
			return nil, err
		}
		defer pool.Close()
		return DiscoverPostgresQuerier(dctx, name, pool, opts)
	case "mysql":
		dsn, dial, err := resolveDiscoverySQLDSN(dctx, addr, name, conn)
		if err != nil {
			return nil, err
		}
		db, err := OpenMySQL(dctx, dsn, dial)
		if err != nil {
			return nil, err
		}
		defer db.Close()
		return DiscoverMySQLDB(dctx, name, db, opts)
	case "mssql":
		dsn, dial, err := resolveDiscoverySQLDSN(dctx, addr, name, conn)
		if err != nil {
			return nil, err
		}
		db, err := OpenMSSQL(dctx, dsn, dial)
		if err != nil {
			return nil, err
		}
		defer db.Close()
		return DiscoverMSSQLDB(dctx, name, db, opts)
	case "clickhouse":
		dsn, dial, err := resolveDiscoverySQLDSN(dctx, addr, name, conn)
		if err != nil {
			return nil, err
		}
		ch, err := OpenClickHouse(dctx, dsn, conn, dial)
		if err != nil {
			return nil, err
		}
		defer ch.Close()
		return DiscoverClickHouseDB(dctx, name, ch.DB, opts)
	case "s3_parquet":
		src, err := resolveDiscoveryParquetSource(dctx, addr, name, conn, timeout)
		if err != nil {
			return nil, err
		}
		return DiscoverParquetSource(dctx, name, src, opts)
	default:
		return nil, fmt.Errorf("%w: %q", ErrDiscoveryUnsupportedKind, conn.Kind)
	}
}

// NormalizeDiscoverConnectorKind normalizes connector.kind (defaulting empty to "postgres").
func NormalizeDiscoverConnectorKind(kind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		return "postgres"
	}
	return k
}

// SupportsMetadataDiscovery reports whether kind supports zero-row HyperAuto metadata discovery.
func SupportsMetadataDiscovery(kind string) bool {
	switch NormalizeDiscoverConnectorKind(kind) {
	case "postgres", "mysql", "mssql", "clickhouse", "s3_parquet":
		return true
	default:
		return false
	}
}

func clampDiscoverMaxTables(v int) int {
	if v <= 0 {
		return DefaultDiscoverMaxTables
	}
	if v > MaxDiscoverTablesCap {
		return MaxDiscoverTablesCap
	}
	return v
}

func clampDiscoverTimeout(d time.Duration) time.Duration {
	if d <= 0 || d > DefaultDiscoverTimeout {
		return DefaultDiscoverTimeout
	}
	return d
}

func resolveDiscoverySQLDSN(ctx context.Context, addr connector.Addresses, name string, conn spec.Connector) (string, pgconn.DialFunc, error) {
	dsn, dial, err := addr.DSN(ctx, name, conn)
	if err != nil {
		return "", nil, err
	}
	if dial != nil && addr.Egress == nil {
		return "", nil, ErrDiscoveryEgressRequired
	}
	return dsn, dial, nil
}

func resolveDiscoveryParquetSource(ctx context.Context, addr connector.Addresses, name string, conn spec.Connector, timeout time.Duration) (*ParquetSource, error) {
	org := tenant.OrgFrom(ctx)
	if org != tenant.DefaultOrgID {
		if addr.Egress == nil {
			return nil, ErrDiscoveryEgressRequired
		}
		var s3 *attachment.S3Client
		if strings.TrimSpace(conn.DSNRef) != "" {
			dsn, _, err := addr.DSN(ctx, name, conn)
			if err != nil {
				return nil, err
			}
			parsed, err := bucketAddress(dsn, conn)
			if err != nil {
				return nil, err
			}
			s3 = parsed
		} else {
			rawCred, err := addr.Credentials(ctx, conn)
			if err != nil {
				return nil, err
			}
			s3 = &attachment.S3Client{
				Endpoint:  strings.TrimSpace(conn.BaseURL),
				Region:    cmp.Or(strings.TrimSpace(conn.Region), "us-east-1"),
				Bucket:    strings.TrimSpace(conn.Bucket),
				PathStyle: true,
			}
			applyDiscoveryS3Secret(s3, rawCred)
		}
		if s3.Endpoint == "" || s3.Bucket == "" || s3.AccessKeyID == "" || s3.SecretAccessKey == "" {
			return nil, fmt.Errorf("%w: organization s3_parquet connector %q requires vault:// dsnRef or endpoint + authSecretRef", ErrNotConfigured, name)
		}
		s3.HTTP = addr.Egress.Client(timeout)
		return NewS3ParquetSource(s3, conn.Prefix), nil
	}

	// Default organization: operator environment variables (with optional vault overrides).
	prefix := operatorVariable(name)
	if strings.TrimSpace(conn.DSNRef) != "" && addr.Secrets != nil {
		if dsn, dial, err := addr.DSN(ctx, name, conn); err == nil {
			if parsed, perr := bucketAddress(dsn, conn); perr == nil {
				if dial != nil {
					if addr.Egress == nil {
						return nil, ErrDiscoveryEgressRequired
					}
					parsed.HTTP = addr.Egress.Client(timeout)
				}
				return NewS3ParquetSource(parsed, conn.Prefix), nil
			}
		}
	}
	s3 := &attachment.S3Client{
		Endpoint:        cmp.Or(strings.TrimSpace(os.Getenv(prefix+"_ENDPOINT")), strings.TrimSpace(conn.BaseURL), strings.TrimSpace(os.Getenv("ONTO_S3_ENDPOINT"))),
		Region:          cmp.Or(strings.TrimSpace(os.Getenv(prefix+"_REGION")), strings.TrimSpace(conn.Region), strings.TrimSpace(os.Getenv("ONTO_S3_REGION")), "us-east-1"),
		Bucket:          cmp.Or(strings.TrimSpace(os.Getenv(prefix+"_BUCKET")), strings.TrimSpace(conn.Bucket), strings.TrimSpace(os.Getenv("ONTO_S3_BUCKET"))),
		AccessKeyID:     cmp.Or(strings.TrimSpace(os.Getenv(prefix+"_ACCESS_KEY")), strings.TrimSpace(os.Getenv("ONTO_S3_ACCESS_KEY"))),
		SecretAccessKey: cmp.Or(strings.TrimSpace(os.Getenv(prefix+"_SECRET_KEY")), strings.TrimSpace(os.Getenv("ONTO_S3_SECRET_KEY"))),
		PathStyle:       !strings.EqualFold(cmp.Or(strings.TrimSpace(os.Getenv(prefix+"_PATH_STYLE")), strings.TrimSpace(os.Getenv("ONTO_S3_PATH_STYLE")), "true"), "false"),
	}
	if strings.TrimSpace(conn.AuthSecretRef) != "" {
		rawCred, err := addr.Credentials(ctx, conn)
		if err != nil {
			return nil, err
		}
		applyDiscoveryS3Secret(s3, rawCred)
	}
	if s3.Endpoint == "" || s3.Bucket == "" {
		return nil, fmt.Errorf("%w: set %s_ENDPOINT / ONTO_S3_ENDPOINT and bucket", ErrNotConfigured, prefix)
	}
	return NewS3ParquetSource(s3, conn.Prefix), nil
}

func applyDiscoveryS3Secret(s3 *attachment.S3Client, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	var parsed struct {
		AccessKey string `json:"accessKey"`
		SecretKey string `json:"secretKey"`
		Endpoint  string `json:"endpoint"`
		Region    string `json:"region"`
		Bucket    string `json:"bucket"`
		PathStyle *bool  `json:"pathStyle"`
	}
	if strings.HasPrefix(raw, "{") && json.Unmarshal([]byte(raw), &parsed) == nil {
		if parsed.AccessKey != "" {
			s3.AccessKeyID = parsed.AccessKey
		}
		if parsed.SecretKey != "" {
			s3.SecretAccessKey = parsed.SecretKey
		}
		if parsed.Endpoint != "" {
			s3.Endpoint = parsed.Endpoint
		}
		if parsed.Region != "" {
			s3.Region = parsed.Region
		}
		if parsed.Bucket != "" {
			s3.Bucket = parsed.Bucket
		}
		if parsed.PathStyle != nil {
			s3.PathStyle = *parsed.PathStyle
		}
		return
	}
	if ak, sk, ok := strings.Cut(raw, ":"); ok {
		s3.AccessKeyID = strings.TrimSpace(ak)
		s3.SecretAccessKey = strings.TrimSpace(sk)
	}
}

// PGQuerier is satisfied by *pgxpool.Pool and pgx.Tx for read-only PostgreSQL catalog queries.
type PGQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// DiscoverPostgresQuerier inspects PostgreSQL information_schema and pg_description with zero business row reads.
func DiscoverPostgresQuerier(ctx context.Context, connectorName string, q PGQuerier, opts DiscoverOptions) (*DiscoveryReport, error) {
	maxTables := clampDiscoverMaxTables(opts.MaxTables)
	schemaFilter := strings.TrimSpace(opts.Schema)

	var (
		tRows pgx.Rows
		err   error
	)
	if schemaFilter != "" {
		tRows, err = q.Query(ctx, `
SELECT t.table_schema,
       t.table_name,
       COALESCE(pg_catalog.obj_description(to_regclass(format('%I.%I', t.table_schema, t.table_name)), 'pg_class'), '') AS table_comment
FROM information_schema.tables t
WHERE t.table_schema = $1
  AND t.table_type IN ('BASE TABLE', 'VIEW', 'FOREIGN TABLE')
  AND t.table_name NOT IN ('spatial_ref_sys', 'geography_columns', 'geometry_columns', 'raster_columns', 'raster_overviews')
ORDER BY t.table_schema, t.table_name
LIMIT $2`, schemaFilter, maxTables+1)
	} else {
		tRows, err = q.Query(ctx, `
SELECT t.table_schema,
       t.table_name,
       COALESCE(pg_catalog.obj_description(to_regclass(format('%I.%I', t.table_schema, t.table_name)), 'pg_class'), '') AS table_comment
FROM information_schema.tables t
WHERE t.table_schema NOT IN (
    'pg_catalog', 'information_schema', 'pg_toast',
    'oms', 'obj', 'obj_history', 'edits', 'iam', 'audit', 'agent', 'fnhost', 'pipeline', 'notify',
    'topology', 'tiger', 'tiger_data'
  )
  AND t.table_type IN ('BASE TABLE', 'VIEW', 'FOREIGN TABLE')
  AND t.table_name NOT IN ('spatial_ref_sys', 'geography_columns', 'geometry_columns', 'raster_columns', 'raster_overviews')
ORDER BY t.table_schema, t.table_name
LIMIT $1`, maxTables+1)
	}
	if err != nil {
		return nil, fmt.Errorf("postgres metadata tables query: %w", err)
	}
	defer tRows.Close()

	var tables []DiscoveredTable
	tableIdx := map[string]int{}
	schemaSet := map[string]bool{}
	for tRows.Next() {
		var sc, tbl, comment string
		if err := tRows.Scan(&sc, &tbl, &comment); err != nil {
			return nil, fmt.Errorf("postgres scan table: %w", err)
		}
		key := sc + "." + tbl
		tableIdx[key] = len(tables)
		schemaSet[sc] = true
		tables = append(tables, DiscoveredTable{
			Table:   key,
			Schema:  sc,
			Name:    tbl,
			Comment: strings.TrimSpace(comment),
		})
	}
	if err := tRows.Err(); err != nil {
		return nil, err
	}
	truncated := false
	if len(tables) > maxTables {
		truncated = true
		tables = tables[:maxTables]
		tableIdx = make(map[string]int, len(tables))
		schemaSet = map[string]bool{}
		for i, t := range tables {
			tableIdx[t.Table] = i
			schemaSet[t.Schema] = true
		}
	}
	if len(tables) == 0 {
		return FinalizeDiscoveryReport(connectorName, "postgres", nil, maxTables, truncated), nil
	}

	schemas := make([]string, 0, len(schemaSet))
	for sc := range schemaSet {
		schemas = append(schemas, sc)
	}
	sort.Strings(schemas)

	// Columns + pg_description comments.
	cRows, err := q.Query(ctx, `
SELECT c.table_schema,
       c.table_name,
       c.column_name,
       CASE
         WHEN c.data_type IN ('numeric', 'decimal') AND c.numeric_precision IS NOT NULL AND c.numeric_scale IS NOT NULL
           THEN format('numeric(%s,%s)', c.numeric_precision, c.numeric_scale)
         WHEN c.data_type = 'USER-DEFINED' AND c.udt_name <> '' THEN c.udt_name
         ELSE c.data_type
       END AS source_type,
       (c.is_nullable = 'YES') AS nullable,
       COALESCE(pg_catalog.col_description(to_regclass(format('%I.%I', c.table_schema, c.table_name)), c.ordinal_position), '') AS col_comment
FROM information_schema.columns c
WHERE c.table_schema = ANY($1)
ORDER BY c.table_schema, c.table_name, c.ordinal_position`, schemas)
	if err != nil {
		return nil, fmt.Errorf("postgres metadata columns query: %w", err)
	}
	defer cRows.Close()
	for cRows.Next() {
		var sc, tbl, colName, srcType, comment string
		var nullable bool
		if err := cRows.Scan(&sc, &tbl, &colName, &srcType, &nullable, &comment); err != nil {
			return nil, fmt.Errorf("postgres scan column: %w", err)
		}
		idx, ok := tableIdx[sc+"."+tbl]
		if !ok {
			continue
		}
		tables[idx].Columns = append(tables[idx].Columns, DiscoveredColumn{
			Name:       colName,
			SourceType: strings.TrimSpace(srcType),
			Nullable:   nullable,
			Comment:    strings.TrimSpace(comment),
		})
	}
	if err := cRows.Err(); err != nil {
		return nil, err
	}

	// Primary keys ordered by ordinal_position.
	pkRows, err := q.Query(ctx, `
SELECT kcu.table_schema, kcu.table_name, kcu.column_name
FROM information_schema.table_constraints tc
JOIN information_schema.key_column_usage kcu
  ON tc.constraint_name = kcu.constraint_name
 AND tc.table_schema = kcu.table_schema
 AND tc.table_name = kcu.table_name
WHERE tc.constraint_type = 'PRIMARY KEY'
  AND kcu.table_schema = ANY($1)
ORDER BY kcu.table_schema, kcu.table_name, kcu.ordinal_position`, schemas)
	if err != nil {
		return nil, fmt.Errorf("postgres metadata primary keys query: %w", err)
	}
	defer pkRows.Close()
	for pkRows.Next() {
		var sc, tbl, col string
		if err := pkRows.Scan(&sc, &tbl, &col); err != nil {
			return nil, fmt.Errorf("postgres scan pk: %w", err)
		}
		if idx, ok := tableIdx[sc+"."+tbl]; ok {
			tables[idx].PrimaryKeyColumns = append(tables[idx].PrimaryKeyColumns, col)
		}
	}
	if err := pkRows.Err(); err != nil {
		return nil, err
	}

	// Single-column foreign keys.
	fkRows, err := q.Query(ctx, `
SELECT tc.constraint_name,
       kcu.table_schema,
       kcu.table_name,
       kcu.column_name,
       ccu.table_schema AS ref_schema,
       ccu.table_name AS ref_table,
       ccu.column_name AS ref_column
FROM information_schema.table_constraints tc
JOIN information_schema.key_column_usage kcu
  ON tc.constraint_name = kcu.constraint_name
 AND tc.table_schema = kcu.table_schema
 AND tc.table_name = kcu.table_name
JOIN information_schema.referential_constraints rc
  ON rc.constraint_name = tc.constraint_name
 AND rc.constraint_schema = tc.table_schema
JOIN information_schema.key_column_usage ccu
  ON ccu.constraint_name = rc.unique_constraint_name
 AND ccu.constraint_schema = rc.unique_constraint_schema
 AND ccu.ordinal_position = kcu.position_in_unique_constraint
WHERE tc.constraint_type = 'FOREIGN KEY'
  AND kcu.table_schema = ANY($1)
ORDER BY kcu.table_schema, kcu.table_name, tc.constraint_name, kcu.ordinal_position`, schemas)
	if err != nil {
		return nil, fmt.Errorf("postgres metadata foreign keys query: %w", err)
	}
	defer fkRows.Close()
	fkByConstraint := map[string][]struct {
		tableKey string
		fk       DiscoveredForeignKey
	}{}
	for fkRows.Next() {
		var cname, sc, tbl, col, rsc, rtbl, rcol string
		if err := fkRows.Scan(&cname, &sc, &tbl, &col, &rsc, &rtbl, &rcol); err != nil {
			return nil, fmt.Errorf("postgres scan fk: %w", err)
		}
		tkey := sc + "." + tbl
		if _, ok := tableIdx[tkey]; !ok {
			continue
		}
		ckey := sc + "." + tbl + "." + cname
		fkByConstraint[ckey] = append(fkByConstraint[ckey], struct {
			tableKey string
			fk       DiscoveredForeignKey
		}{
			tableKey: tkey,
			fk: DiscoveredForeignKey{
				ConstraintName:   cname,
				Column:           col,
				ReferencedSchema: rsc,
				ReferencedTable:  rsc + "." + rtbl,
				ReferencedColumn: rcol,
			},
		})
	}
	if err := fkRows.Err(); err != nil {
		return nil, err
	}
	for _, entries := range fkByConstraint {
		if len(entries) != 1 {
			continue // skip multi-column composite FKs
		}
		idx := tableIdx[entries[0].tableKey]
		tables[idx].ForeignKeys = append(tables[idx].ForeignKeys, entries[0].fk)
	}
	for i := range tables {
		sort.Slice(tables[i].ForeignKeys, func(a, b int) bool {
			if tables[i].ForeignKeys[a].Column != tables[i].ForeignKeys[b].Column {
				return tables[i].ForeignKeys[a].Column < tables[i].ForeignKeys[b].Column
			}
			return tables[i].ForeignKeys[a].ConstraintName < tables[i].ForeignKeys[b].ConstraintName
		})
	}
	return finalizeDiscoveryWithOptions(connectorName, "postgres", tables, maxTables, truncated, opts), nil
}

// DiscoverMySQLDB inspects MySQL information_schema with zero business row scans.
func DiscoverMySQLDB(ctx context.Context, connectorName string, db *sql.DB, opts DiscoverOptions) (*DiscoveryReport, error) {
	maxTables := clampDiscoverMaxTables(opts.MaxTables)
	schemaFilter := strings.TrimSpace(opts.Schema)

	tRows, err := db.QueryContext(ctx, `
SELECT TABLE_SCHEMA, TABLE_NAME, COALESCE(TABLE_COMMENT, '')
FROM information_schema.TABLES
WHERE TABLE_SCHEMA = COALESCE(NULLIF(?, ''), DATABASE())
  AND TABLE_TYPE IN ('BASE TABLE', 'VIEW')
ORDER BY TABLE_SCHEMA, TABLE_NAME
LIMIT ?`, schemaFilter, maxTables+1)
	if err != nil {
		return nil, fmt.Errorf("mysql metadata tables query: %w", err)
	}
	defer tRows.Close()

	var tables []DiscoveredTable
	tableIdx := map[string]int{}
	for tRows.Next() {
		var sc, tbl, comment string
		if err := tRows.Scan(&sc, &tbl, &comment); err != nil {
			return nil, fmt.Errorf("mysql scan table: %w", err)
		}
		key := sc + "." + tbl
		tableIdx[key] = len(tables)
		tables = append(tables, DiscoveredTable{
			Table:   key,
			Schema:  sc,
			Name:    tbl,
			Comment: strings.TrimSpace(comment),
		})
	}
	if err := tRows.Err(); err != nil {
		return nil, err
	}
	truncated := false
	if len(tables) > maxTables {
		truncated = true
		tables = tables[:maxTables]
		tableIdx = make(map[string]int, len(tables))
		for i, t := range tables {
			tableIdx[t.Table] = i
		}
	}
	if len(tables) == 0 {
		return FinalizeDiscoveryReport(connectorName, "mysql", nil, maxTables, truncated), nil
	}

	cRows, err := db.QueryContext(ctx, `
SELECT TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, COALESCE(COLUMN_TYPE, DATA_TYPE), (IS_NULLABLE = 'YES'), COALESCE(COLUMN_COMMENT, '')
FROM information_schema.COLUMNS
WHERE TABLE_SCHEMA = COALESCE(NULLIF(?, ''), DATABASE())
ORDER BY TABLE_SCHEMA, TABLE_NAME, ORDINAL_POSITION`, schemaFilter)
	if err != nil {
		return nil, fmt.Errorf("mysql metadata columns query: %w", err)
	}
	defer cRows.Close()
	for cRows.Next() {
		var sc, tbl, colName, colType, comment string
		var nullable bool
		if err := cRows.Scan(&sc, &tbl, &colName, &colType, &nullable, &comment); err != nil {
			return nil, fmt.Errorf("mysql scan column: %w", err)
		}
		if idx, ok := tableIdx[sc+"."+tbl]; ok {
			tables[idx].Columns = append(tables[idx].Columns, DiscoveredColumn{
				Name:       colName,
				SourceType: strings.TrimSpace(colType),
				Nullable:   nullable,
				Comment:    strings.TrimSpace(comment),
			})
		}
	}
	if err := cRows.Err(); err != nil {
		return nil, err
	}

	kRows, err := db.QueryContext(ctx, `
SELECT CONSTRAINT_NAME, TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME,
       COALESCE(REFERENCED_TABLE_SCHEMA, ''), COALESCE(REFERENCED_TABLE_NAME, ''), COALESCE(REFERENCED_COLUMN_NAME, '')
FROM information_schema.KEY_COLUMN_USAGE
WHERE TABLE_SCHEMA = COALESCE(NULLIF(?, ''), DATABASE())
  AND (CONSTRAINT_NAME = 'PRIMARY' OR REFERENCED_TABLE_NAME IS NOT NULL)
ORDER BY TABLE_SCHEMA, TABLE_NAME, CONSTRAINT_NAME, ORDINAL_POSITION`, schemaFilter)
	if err != nil {
		return nil, fmt.Errorf("mysql metadata keys query: %w", err)
	}
	defer kRows.Close()
	fkGroups := map[string][]struct {
		tkey string
		fk   DiscoveredForeignKey
	}{}
	for kRows.Next() {
		var cname, sc, tbl, col, rsc, rtbl, rcol string
		if err := kRows.Scan(&cname, &sc, &tbl, &col, &rsc, &rtbl, &rcol); err != nil {
			return nil, fmt.Errorf("mysql scan key: %w", err)
		}
		tkey := sc + "." + tbl
		idx, ok := tableIdx[tkey]
		if !ok {
			continue
		}
		if cname == "PRIMARY" {
			tables[idx].PrimaryKeyColumns = append(tables[idx].PrimaryKeyColumns, col)
		} else if rtbl != "" {
			gkey := tkey + "." + cname
			refTbl := rtbl
			if rsc != "" {
				refTbl = rsc + "." + rtbl
			}
			fkGroups[gkey] = append(fkGroups[gkey], struct {
				tkey string
				fk   DiscoveredForeignKey
			}{
				tkey: tkey,
				fk: DiscoveredForeignKey{
					ConstraintName:   cname,
					Column:           col,
					ReferencedSchema: rsc,
					ReferencedTable:  refTbl,
					ReferencedColumn: rcol,
				},
			})
		}
	}
	if err := kRows.Err(); err != nil {
		return nil, err
	}
	for _, grp := range fkGroups {
		if len(grp) != 1 {
			continue
		}
		idx := tableIdx[grp[0].tkey]
		tables[idx].ForeignKeys = append(tables[idx].ForeignKeys, grp[0].fk)
	}
	return finalizeDiscoveryWithOptions(connectorName, "mysql", tables, maxTables, truncated, opts), nil
}

// DiscoverMSSQLDB inspects SQL Server INFORMATION_SCHEMA and sys.* catalogs with zero business row scans.
func DiscoverMSSQLDB(ctx context.Context, connectorName string, db *sql.DB, opts DiscoverOptions) (*DiscoveryReport, error) {
	maxTables := clampDiscoverMaxTables(opts.MaxTables)
	schemaFilter := strings.TrimSpace(opts.Schema)

	tRows, err := db.QueryContext(ctx, `
SELECT TOP (@p1) TABLE_SCHEMA, TABLE_NAME
FROM INFORMATION_SCHEMA.TABLES
WHERE TABLE_TYPE IN ('BASE TABLE', 'VIEW')
  AND (@p2 = '' OR TABLE_SCHEMA = @p2)
  AND TABLE_SCHEMA NOT IN ('sys', 'INFORMATION_SCHEMA')
ORDER BY TABLE_SCHEMA, TABLE_NAME`, maxTables+1, schemaFilter)
	if err != nil {
		return nil, fmt.Errorf("mssql metadata tables query: %w", err)
	}
	defer tRows.Close()

	var tables []DiscoveredTable
	tableIdx := map[string]int{}
	for tRows.Next() {
		var sc, tbl string
		if err := tRows.Scan(&sc, &tbl); err != nil {
			return nil, fmt.Errorf("mssql scan table: %w", err)
		}
		key := sc + "." + tbl
		tableIdx[key] = len(tables)
		tables = append(tables, DiscoveredTable{
			Table:  key,
			Schema: sc,
			Name:   tbl,
		})
	}
	if err := tRows.Err(); err != nil {
		return nil, err
	}
	truncated := false
	if len(tables) > maxTables {
		truncated = true
		tables = tables[:maxTables]
		tableIdx = make(map[string]int, len(tables))
		for i, t := range tables {
			tableIdx[t.Table] = i
		}
	}
	if len(tables) == 0 {
		return FinalizeDiscoveryReport(connectorName, "mssql", nil, maxTables, truncated), nil
	}

	cRows, err := db.QueryContext(ctx, `
SELECT TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME,
       CASE
         WHEN DATA_TYPE IN ('decimal', 'numeric') AND NUMERIC_PRECISION IS NOT NULL AND NUMERIC_SCALE IS NOT NULL
           THEN CONCAT(DATA_TYPE, '(', NUMERIC_PRECISION, ',', NUMERIC_SCALE, ')')
         ELSE DATA_TYPE
       END,
       CASE WHEN IS_NULLABLE = 'YES' THEN 1 ELSE 0 END
FROM INFORMATION_SCHEMA.COLUMNS
WHERE (@p1 = '' OR TABLE_SCHEMA = @p1)
ORDER BY TABLE_SCHEMA, TABLE_NAME, ORDINAL_POSITION`, schemaFilter)
	if err != nil {
		return nil, fmt.Errorf("mssql metadata columns query: %w", err)
	}
	defer cRows.Close()
	for cRows.Next() {
		var sc, tbl, colName, srcType string
		var nullableInt int
		if err := cRows.Scan(&sc, &tbl, &colName, &srcType, &nullableInt); err != nil {
			return nil, fmt.Errorf("mssql scan column: %w", err)
		}
		if idx, ok := tableIdx[sc+"."+tbl]; ok {
			tables[idx].Columns = append(tables[idx].Columns, DiscoveredColumn{
				Name:       colName,
				SourceType: strings.TrimSpace(srcType),
				Nullable:   nullableInt != 0,
			})
		}
	}
	if err := cRows.Err(); err != nil {
		return nil, err
	}

	pkRows, err := db.QueryContext(ctx, `
SELECT s.name, t.name, c.name
FROM sys.key_constraints kc
JOIN sys.tables t ON kc.parent_object_id = t.object_id
JOIN sys.schemas s ON t.schema_id = s.schema_id
JOIN sys.index_columns ic ON kc.parent_object_id = ic.object_id AND kc.unique_index_id = ic.index_id
JOIN sys.columns c ON ic.object_id = c.object_id AND ic.column_id = c.column_id
WHERE kc.type = 'PK'
  AND (@p1 = '' OR s.name = @p1)
ORDER BY s.name, t.name, ic.key_ordinal`, schemaFilter)
	if err != nil {
		return nil, fmt.Errorf("mssql metadata primary keys query: %w", err)
	}
	defer pkRows.Close()
	for pkRows.Next() {
		var sc, tbl, col string
		if err := pkRows.Scan(&sc, &tbl, &col); err != nil {
			return nil, fmt.Errorf("mssql scan pk: %w", err)
		}
		if idx, ok := tableIdx[sc+"."+tbl]; ok {
			tables[idx].PrimaryKeyColumns = append(tables[idx].PrimaryKeyColumns, col)
		}
	}
	if err := pkRows.Err(); err != nil {
		return nil, err
	}

	fkRows, err := db.QueryContext(ctx, `
SELECT fk.name, ps.name, pt.name, pc.name, rs.name, rt.name, rc.name
FROM sys.foreign_key_columns fkc
JOIN sys.foreign_keys fk ON fk.object_id = fkc.constraint_object_id
JOIN sys.tables pt ON fkc.parent_object_id = pt.object_id
JOIN sys.schemas ps ON pt.schema_id = ps.schema_id
JOIN sys.columns pc ON fkc.parent_object_id = pc.object_id AND fkc.parent_column_id = pc.column_id
JOIN sys.tables rt ON fkc.referenced_object_id = rt.object_id
JOIN sys.schemas rs ON rt.schema_id = rs.schema_id
JOIN sys.columns rc ON fkc.referenced_object_id = rc.object_id AND fkc.referenced_column_id = rc.column_id
WHERE (@p1 = '' OR ps.name = @p1)
ORDER BY ps.name, pt.name, fk.name, fkc.constraint_column_id`, schemaFilter)
	if err != nil {
		return nil, fmt.Errorf("mssql metadata foreign keys query: %w", err)
	}
	defer fkRows.Close()
	fkGroups := map[string][]struct {
		tkey string
		fk   DiscoveredForeignKey
	}{}
	for fkRows.Next() {
		var cname, psc, ptbl, pcol, rsc, rtbl, rcol string
		if err := fkRows.Scan(&cname, &psc, &ptbl, &pcol, &rsc, &rtbl, &rcol); err != nil {
			return nil, fmt.Errorf("mssql scan fk: %w", err)
		}
		tkey := psc + "." + ptbl
		if _, ok := tableIdx[tkey]; !ok {
			continue
		}
		gkey := tkey + "." + cname
		fkGroups[gkey] = append(fkGroups[gkey], struct {
			tkey string
			fk   DiscoveredForeignKey
		}{
			tkey: tkey,
			fk: DiscoveredForeignKey{
				ConstraintName:   cname,
				Column:           pcol,
				ReferencedSchema: rsc,
				ReferencedTable:  rsc + "." + rtbl,
				ReferencedColumn: rcol,
			},
		})
	}
	if err := fkRows.Err(); err != nil {
		return nil, err
	}
	for _, grp := range fkGroups {
		if len(grp) != 1 {
			continue
		}
		idx := tableIdx[grp[0].tkey]
		tables[idx].ForeignKeys = append(tables[idx].ForeignKeys, grp[0].fk)
	}
	return finalizeDiscoveryWithOptions(connectorName, "mssql", tables, maxTables, truncated, opts), nil
}

// DiscoverClickHouseDB inspects ClickHouse system.tables and system.columns with zero business row scans.
func DiscoverClickHouseDB(ctx context.Context, connectorName string, db *sql.DB, opts DiscoverOptions) (*DiscoveryReport, error) {
	maxTables := clampDiscoverMaxTables(opts.MaxTables)
	schemaFilter := strings.TrimSpace(opts.Schema)

	tRows, err := db.QueryContext(ctx, `
SELECT database, name, COALESCE(primary_key, ''), COALESCE(sorting_key, ''), COALESCE(comment, '')
FROM system.tables
WHERE database = if(? = '', currentDatabase(), ?)
  AND database NOT IN ('system', 'INFORMATION_SCHEMA', 'information_schema')
ORDER BY database, name
LIMIT ?`, schemaFilter, schemaFilter, maxTables+1)
	if err != nil {
		return nil, fmt.Errorf("clickhouse metadata tables query: %w", err)
	}
	defer tRows.Close()

	var tables []DiscoveredTable
	tableIdx := map[string]int{}
	for tRows.Next() {
		var dbName, tbl, pkExpr, sortExpr, comment string
		if err := tRows.Scan(&dbName, &tbl, &pkExpr, &sortExpr, &comment); err != nil {
			return nil, fmt.Errorf("clickhouse scan table: %w", err)
		}
		key := dbName + "." + tbl
		tableIdx[key] = len(tables)
		tables = append(tables, DiscoveredTable{
			Table:             key,
			Schema:            dbName,
			Name:              tbl,
			Comment:           strings.TrimSpace(comment),
			PrimaryKeyColumns: parseClickHouseKeyExpr(cmp.Or(strings.TrimSpace(pkExpr), strings.TrimSpace(sortExpr))),
		})
	}
	if err := tRows.Err(); err != nil {
		return nil, err
	}
	truncated := false
	if len(tables) > maxTables {
		truncated = true
		tables = tables[:maxTables]
		tableIdx = make(map[string]int, len(tables))
		for i, t := range tables {
			tableIdx[t.Table] = i
		}
	}
	if len(tables) == 0 {
		return FinalizeDiscoveryReport(connectorName, "clickhouse", nil, maxTables, truncated), nil
	}

	cRows, err := db.QueryContext(ctx, `
SELECT database, table, name, type, is_in_primary_key, COALESCE(comment, '')
FROM system.columns
WHERE database = if(? = '', currentDatabase(), ?)
ORDER BY database, table, position`, schemaFilter, schemaFilter)
	if err != nil {
		return nil, fmt.Errorf("clickhouse metadata columns query: %w", err)
	}
	defer cRows.Close()
	for cRows.Next() {
		var dbName, tbl, colName, colType, comment string
		var inPK uint8
		if err := cRows.Scan(&dbName, &tbl, &colName, &colType, &inPK, &comment); err != nil {
			return nil, fmt.Errorf("clickhouse scan column: %w", err)
		}
		idx, ok := tableIdx[dbName+"."+tbl]
		if !ok {
			continue
		}
		nullable := strings.HasPrefix(strings.TrimSpace(colType), "Nullable(")
		tables[idx].Columns = append(tables[idx].Columns, DiscoveredColumn{
			Name:       colName,
			SourceType: strings.TrimSpace(colType),
			Nullable:   nullable,
			Comment:    strings.TrimSpace(comment),
		})
		if inPK != 0 && len(tables[idx].PrimaryKeyColumns) == 0 {
			tables[idx].PrimaryKeyColumns = append(tables[idx].PrimaryKeyColumns, colName)
		}
	}
	if err := cRows.Err(); err != nil {
		return nil, err
	}
	return finalizeDiscoveryWithOptions(connectorName, "clickhouse", tables, maxTables, truncated, opts), nil
}

func parseClickHouseKeyExpr(expr string) []string {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil
	}
	expr = strings.TrimPrefix(expr, "(")
	expr = strings.TrimSuffix(expr, ")")
	var cols []string
	for _, part := range strings.Split(expr, ",") {
		p := strings.TrimSpace(part)
		p = strings.Trim(p, "`\"")
		if p != "" {
			cols = append(cols, p)
		}
	}
	return cols
}

// DiscoverParquetSource inspects S3/local Apache Parquet datasets by reading ONLY each dataset's
// trailing Parquet Footer FileMetaData via HTTP Range GET (zero row-group scans).
func DiscoverParquetSource(ctx context.Context, connectorName string, src *ParquetSource, opts DiscoverOptions) (*DiscoveryReport, error) {
	if src == nil || src.Storage == nil {
		return nil, errors.New("parquet source has no storage configured")
	}
	maxTables := clampDiscoverMaxTables(opts.MaxTables)
	basePrefix := strings.Trim(src.BasePrefix, "/")
	optPrefix := strings.Trim(opts.Prefix, "/")
	listPrefix := basePrefix
	if optPrefix != "" {
		if listPrefix != "" {
			listPrefix = listPrefix + "/" + optPrefix
		} else {
			listPrefix = optPrefix
		}
	}
	keys, err := src.Storage.ListObjects(ctx, listPrefix)
	if err != nil {
		return nil, fmt.Errorf("s3_parquet list objects under %q: %w", listPrefix, err)
	}
	datasetKeys := map[string][]string{}
	for _, k := range keys {
		if !strings.HasSuffix(strings.ToLower(k), ".parquet") {
			continue
		}
		rel := k
		if basePrefix != "" {
			rel = strings.TrimPrefix(rel, basePrefix+"/")
		}
		ds := parquetDatasetNameFromKey(rel)
		if ds == "" {
			continue
		}
		datasetKeys[ds] = append(datasetKeys[ds], k)
	}
	names := make([]string, 0, len(datasetKeys))
	for ds := range datasetKeys {
		names = append(names, ds)
	}
	sort.Strings(names)
	truncated := false
	if len(names) > maxTables {
		truncated = true
		names = names[:maxTables]
	}

	rr, hasRange := src.Storage.(ParquetRangeReader)
	tables := make([]DiscoveredTable, 0, len(names))
	for _, ds := range names {
		dsKeys := datasetKeys[ds]
		sort.Strings(dsKeys)
		latestKey := dsKeys[len(dsKeys)-1]
		var cols []SourceColumnMeta
		if hasRange {
			cols, _, _, err = InspectParquetFooterColumns(ctx, rr, latestKey)
			if err != nil {
				return nil, err
			}
		} else {
			data, gerr := src.Storage.GetObject(ctx, latestKey, src.maxBytes())
			if gerr != nil {
				return nil, fmt.Errorf("parquet footer inspect %q: %w", latestKey, gerr)
			}
			cols, err = parquetSchemaColumns(strings.NewReader(string(data)), int64(len(data)))
			if err != nil {
				return nil, err
			}
		}
		dcols := make([]DiscoveredColumn, 0, len(cols))
		for _, c := range cols {
			dcols = append(dcols, DiscoveredColumn{
				Name:       c.Name,
				SourceType: c.SourceType,
				Nullable:   true,
			})
		}
		shortName := ds
		if idx := strings.LastIndex(ds, "/"); idx >= 0 {
			shortName = ds[idx+1:]
		}
		tables = append(tables, DiscoveredTable{
			Table:   ds,
			Name:    shortName,
			Columns: dcols,
			// Parquet files do not carry enforced relational PK constraints; require explicit user selection.
			PrimaryKeyColumns: nil,
		})
	}
	return finalizeDiscoveryWithOptions(connectorName, "s3_parquet", tables, maxTables, truncated, opts), nil
}

func parquetDatasetNameFromKey(rel string) string {
	rel = strings.Trim(strings.TrimSpace(rel), "/")
	if rel == "" {
		return ""
	}
	parts := strings.Split(rel, "/")
	if len(parts) == 1 {
		return strings.TrimSuffix(parts[0], ".parquet")
	}
	// Strip filename and any Hive partition folders (key=value).
	dirs := parts[:len(parts)-1]
	kept := make([]string, 0, len(dirs))
	for _, seg := range dirs {
		if strings.Contains(seg, "=") {
			break
		}
		if seg != "" {
			kept = append(kept, seg)
		}
	}
	if len(kept) == 0 {
		return strings.TrimSuffix(parts[len(parts)-1], ".parquet")
	}
	return strings.Join(kept, "/")
}

func finalizeDiscoveryWithOptions(connectorName, connectorKind string, tables []DiscoveredTable, maxTables int, truncated bool, opts DiscoverOptions) *DiscoveryReport {
	rep := FinalizeDiscoveryReport(connectorName, connectorKind, tables, maxTables, truncated)
	if opts.InferHeuristicLinks {
		AppendHeuristicSuggestedLinks(rep)
	}
	return rep
}

// FinalizeDiscoveryReport applies deterministic Ontology type mapping, identifier normalization,
// composite/missing primary-key status enforcement, watermark detection, and FK link derivation.
func FinalizeDiscoveryReport(connectorName, connectorKind string, tables []DiscoveredTable, maxTables int, truncated bool) *DiscoveryReport {
	kind := NormalizeDiscoverConnectorKind(connectorKind)
	usedOTNames := map[string]bool{}
	tableByKey := map[string]*DiscoveredTable{}
	tableByName := map[string]*DiscoveredTable{}

	outTables := make([]DiscoveredTable, len(tables))
	for i := range tables {
		t := tables[i]
		baseName := t.Name
		if baseName == "" {
			baseName = t.Table
			if dot := strings.LastIndex(baseName, "."); dot >= 0 {
				baseName = baseName[dot+1:]
			}
			if slash := strings.LastIndex(baseName, "/"); slash >= 0 {
				baseName = baseName[slash+1:]
			}
		}
		t.Name = baseName
		otName := ToPascalIdentifier(baseName)
		if usedOTNames[otName] {
			if t.Schema != "" {
				otName = ToPascalIdentifier(t.Schema + "_" + baseName)
			}
			for n := 2; usedOTNames[otName]; n++ {
				otName = fmt.Sprintf("%s%d", ToPascalIdentifier(baseName), n)
			}
		}
		usedOTNames[otName] = true
		t.SuggestedObjectType = otName

		pkOrder := map[string]int{}
		for idx, pkc := range t.PrimaryKeyColumns {
			pkOrder[strings.ToLower(pkc)] = idx + 1
		}

		usedProps := map[string]bool{}
		colByLower := map[string]int{}
		var tsCandidate string
		for j := range t.Columns {
			c := &t.Columns[j]
			c.OntologyType = MapSourceTypeToOntology(kind, c.SourceType)
			c.ValidKeyCandidate = IsValidPrimaryKeyOntologyType(c.OntologyType)
			if ord, ok := pkOrder[strings.ToLower(c.Name)]; ok {
				c.IsPrimaryKey = true
				c.PKOrdinal = ord
			}
			prop := ToCamelIdentifier(c.Name)
			if usedProps[prop] {
				for n := 2; usedProps[fmt.Sprintf("%s%d", prop, n)]; n++ {
				}
				for n := 2; ; n++ {
					cand := fmt.Sprintf("%s%d", prop, n)
					if !usedProps[cand] {
						prop = cand
						break
					}
				}
			}
			usedProps[prop] = true
			c.SuggestedProperty = prop
			colByLower[strings.ToLower(c.Name)] = j

			if tsCandidate == "" && c.OntologyType == string(spec.TTimestamp) && isWatermarkColumnName(c.Name) {
				tsCandidate = c.Name
			}
		}
		t.SuggestedTimestampColumn = tsCandidate

		if len(t.PrimaryKeyColumns) == 1 {
			if idx, ok := colByLower[strings.ToLower(t.PrimaryKeyColumns[0])]; ok && t.Columns[idx].ValidKeyCandidate {
				t.Status = DiscoverStatusReady
				t.SuggestedPrimaryKeyColumn = t.Columns[idx].Name
				t.SuggestedPrimaryKeyProperty = t.Columns[idx].SuggestedProperty
			} else {
				t.Status = DiscoverStatusRequiresKeySelection
				t.SuggestedPrimaryKeyColumn = ""
				t.SuggestedPrimaryKeyProperty = ""
			}
		} else {
			t.Status = DiscoverStatusRequiresKeySelection
			t.SuggestedPrimaryKeyColumn = ""
			t.SuggestedPrimaryKeyProperty = ""
		}

		t.SuggestedTitleProperty = chooseTitleProperty(t.Columns, t.SuggestedPrimaryKeyProperty)
		outTables[i] = t
	}

	for i := range outTables {
		tableByKey[strings.ToLower(outTables[i].Table)] = &outTables[i]
		tableByName[strings.ToLower(outTables[i].Name)] = &outTables[i]
	}

	// Derive deterministic SuggestedLinks from discovered foreign keys where both ends are discovered.
	usedLinkAPI := map[string]bool{}
	usedNavOnOT := map[string]map[string]bool{}
	for _, t := range outTables {
		m := map[string]bool{}
		for _, c := range t.Columns {
			m[c.SuggestedProperty] = true
		}
		usedNavOnOT[t.SuggestedObjectType] = m
	}

	var links []SuggestedLink
	for i := range outTables {
		child := &outTables[i]
		for _, fk := range child.ForeignKeys {
			parent := tableByKey[strings.ToLower(fk.ReferencedTable)]
			if parent == nil {
				refShort := fk.ReferencedTable
				if dot := strings.LastIndex(refShort, "."); dot >= 0 {
					refShort = refShort[dot+1:]
				}
				parent = tableByName[strings.ToLower(refShort)]
			}
			if parent == nil {
				continue
			}
			var fkCol *DiscoveredColumn
			for k := range child.Columns {
				if strings.EqualFold(child.Columns[k].Name, fk.Column) {
					fkCol = &child.Columns[k]
					break
				}
			}
			if fkCol == nil {
				continue
			}
			// From side (on child): singular navigation name towards parent.
			fromBase := lowerFirst(parent.SuggestedObjectType)
			if child.SuggestedObjectType == parent.SuggestedObjectType {
				stripped := strings.TrimSuffix(strings.TrimSuffix(fkCol.SuggestedProperty, "Id"), "ID")
				if stripped != "" && stripped != fkCol.SuggestedProperty {
					fromBase = ToCamelIdentifier(stripped)
				} else {
					fromBase = "parent" + parent.SuggestedObjectType
				}
			}
			fromNav := uniqueNavName(usedNavOnOT[child.SuggestedObjectType], fromBase, "Ref")

			// To side (on parent): plural navigation name towards child.
			toBase := SuggestPlural(lowerFirst(child.SuggestedObjectType))
			if child.SuggestedObjectType == parent.SuggestedObjectType {
				toBase = "child" + SuggestPlural(child.SuggestedObjectType)
			}
			toNav := uniqueNavName(usedNavOnOT[parent.SuggestedObjectType], toBase, "Items")

			apiBase := lowerFirst(child.SuggestedObjectType) + parent.SuggestedObjectType
			apiName := apiBase
			for n := 2; usedLinkAPI[apiName]; n++ {
				apiName = fmt.Sprintf("%s%d", apiBase, n)
			}
			usedLinkAPI[apiName] = true
			usedNavOnOT[child.SuggestedObjectType][fromNav] = true
			usedNavOnOT[parent.SuggestedObjectType][toNav] = true

			links = append(links, SuggestedLink{
				APIName:            apiName,
				FromObjectType:     child.SuggestedObjectType,
				FromAPIName:        fromNav,
				ToObjectType:       parent.SuggestedObjectType,
				ToAPIName:          toNav,
				ForeignKeyColumn:   fkCol.Name,
				ForeignKeyProperty: fkCol.SuggestedProperty,
				ReferencedTable:    parent.Table,
				ReferencedColumn:   fk.ReferencedColumn,
				InferenceSource:    "DECLARED_FK",
				Confidence:         1.0,
			})
		}
	}
	if links == nil {
		links = []SuggestedLink{}
	}
	return &DiscoveryReport{
		Connector:      connectorName,
		ConnectorKind:  kind,
		Truncated:      truncated,
		MaxTables:      clampDiscoverMaxTables(maxTables),
		Tables:         outTables,
		SuggestedLinks: links,
	}
}

// AppendHeuristicSuggestedLinks inspects discovered tables without declared foreign keys (such as
// ClickHouse, S3 Parquet, or legacy relational schemas) and appends HEURISTIC_NAMING candidate links
// where a non-PK column matches a target table's singular/plural name plus "_id"/"Id" AND has an
// exact OntologyType match against the target table's single primary key.
func AppendHeuristicSuggestedLinks(rep *DiscoveryReport) {
	if rep == nil || len(rep.Tables) < 2 {
		return
	}
	usedLinkAPI := map[string]bool{}
	usedNavOnOT := map[string]map[string]bool{}
	declaredEdge := map[string]bool{}
	for _, t := range rep.Tables {
		m := map[string]bool{}
		for _, c := range t.Columns {
			m[c.SuggestedProperty] = true
		}
		usedNavOnOT[t.SuggestedObjectType] = m
	}
	for _, l := range rep.SuggestedLinks {
		usedLinkAPI[l.APIName] = true
		if m := usedNavOnOT[l.FromObjectType]; m != nil {
			m[l.FromAPIName] = true
		}
		if m := usedNavOnOT[l.ToObjectType]; m != nil {
			m[l.ToAPIName] = true
		}
		declaredEdge[strings.ToLower(l.FromObjectType+"|"+l.ForeignKeyColumn+"|"+l.ToObjectType)] = true
	}

	type targetEntry struct {
		table  *DiscoveredTable
		pkCol  *DiscoveredColumn
		tokens []string
	}
	var targets []targetEntry
	for i := range rep.Tables {
		t := &rep.Tables[i]
		toks := heuristicTableTokens(t.Name, t.SuggestedObjectType)
		var pkCol *DiscoveredColumn
		if t.SuggestedPrimaryKeyColumn != "" {
			for j := range t.Columns {
				if strings.EqualFold(t.Columns[j].Name, t.SuggestedPrimaryKeyColumn) {
					pkCol = &t.Columns[j]
					break
				}
			}
		} else {
			// For keyless tabular formats (e.g. S3 Parquet / ClickHouse without explicit PK),
			// allow matching a single valid key column named "id" or "<table_stem>_id".
			for j := range t.Columns {
				c := &t.Columns[j]
				if !c.ValidKeyCandidate {
					continue
				}
				if strings.EqualFold(c.Name, "id") {
					pkCol = c
					break
				}
				if stem, ok := extractHeuristicFKStem(c.Name); ok && slicesContainsFold(toks, stem) {
					pkCol = c
					break
				}
			}
		}
		if pkCol == nil {
			continue
		}
		targets = append(targets, targetEntry{table: t, pkCol: pkCol, tokens: toks})
	}

	for i := range rep.Tables {
		child := &rep.Tables[i]
		for j := range child.Columns {
			col := &child.Columns[j]
			if col.IsPrimaryKey || strings.EqualFold(col.Name, child.SuggestedPrimaryKeyColumn) {
				continue
			}
			stem, ok := extractHeuristicFKStem(col.Name)
			if !ok {
				continue
			}
			for _, tgt := range targets {
				if tgt.table.Table == child.Table || tgt.table.SuggestedObjectType == child.SuggestedObjectType {
					continue
				}
				if !strings.EqualFold(col.OntologyType, tgt.pkCol.OntologyType) {
					continue
				}
				if !slicesContainsFold(tgt.tokens, stem) {
					continue
				}
				edgeKey := strings.ToLower(child.SuggestedObjectType + "|" + col.Name + "|" + tgt.table.SuggestedObjectType)
				if declaredEdge[edgeKey] {
					continue
				}
				declaredEdge[edgeKey] = true

				fromNav := uniqueNavName(usedNavOnOT[child.SuggestedObjectType], lowerFirst(tgt.table.SuggestedObjectType), "Ref")
				toNav := uniqueNavName(usedNavOnOT[tgt.table.SuggestedObjectType], SuggestPlural(lowerFirst(child.SuggestedObjectType)), "Items")
				apiBase := lowerFirst(child.SuggestedObjectType) + tgt.table.SuggestedObjectType
				apiName := apiBase
				for n := 2; usedLinkAPI[apiName]; n++ {
					apiName = fmt.Sprintf("%s%d", apiBase, n)
				}
				usedLinkAPI[apiName] = true
				usedNavOnOT[child.SuggestedObjectType][fromNav] = true
				usedNavOnOT[tgt.table.SuggestedObjectType][toNav] = true

				rep.SuggestedLinks = append(rep.SuggestedLinks, SuggestedLink{
					APIName:            apiName,
					FromObjectType:     child.SuggestedObjectType,
					FromAPIName:        fromNav,
					ToObjectType:       tgt.table.SuggestedObjectType,
					ToAPIName:          toNav,
					ForeignKeyColumn:   col.Name,
					ForeignKeyProperty: col.SuggestedProperty,
					ReferencedTable:    tgt.table.Table,
					ReferencedColumn:   tgt.pkCol.Name,
					InferenceSource:    "HEURISTIC_NAMING",
					Confidence:         0.8,
				})
				break
			}
		}
	}
}

func heuristicTableTokens(rawName, pascalOT string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		norm := normalizeHeuristicToken(s)
		if norm != "" && !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	base := strings.TrimSpace(rawName)
	if dot := strings.LastIndex(base, "."); dot >= 0 {
		base = base[dot+1:]
	}
	add(base)
	add(singularizeHeuristicToken(base))
	add(pascalOT)
	add(singularizeHeuristicToken(pascalOT))
	return out
}

func normalizeHeuristicToken(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func singularizeHeuristicToken(s string) string {
	low := strings.ToLower(strings.TrimSpace(s))
	switch {
	case strings.HasSuffix(low, "ies") && len(low) > 4:
		return low[:len(low)-3] + "y"
	case strings.HasSuffix(low, "ses") || strings.HasSuffix(low, "xes") || strings.HasSuffix(low, "zes") || strings.HasSuffix(low, "ches") || strings.HasSuffix(low, "shes"):
		return low[:len(low)-2]
	case strings.HasSuffix(low, "s") && !strings.HasSuffix(low, "ss") && len(low) > 2:
		return low[:len(low)-1]
	default:
		return low
	}
}

func extractHeuristicFKStem(colName string) (string, bool) {
	trimmed := strings.TrimSpace(colName)
	low := strings.ToLower(trimmed)
	switch {
	case strings.HasSuffix(low, "_id") && len(low) > 3:
		return normalizeHeuristicToken(trimmed[:len(trimmed)-3]), true
	case strings.HasSuffix(low, "_code") && len(low) > 5:
		return normalizeHeuristicToken(trimmed[:len(trimmed)-5]), true
	case strings.HasSuffix(trimmed, "Id") && len(trimmed) > 2:
		return normalizeHeuristicToken(trimmed[:len(trimmed)-2]), true
	case strings.HasSuffix(trimmed, "ID") && len(trimmed) > 2:
		return normalizeHeuristicToken(trimmed[:len(trimmed)-2]), true
	default:
		return "", false
	}
}

func slicesContainsFold(items []string, want string) bool {
	for _, it := range items {
		if strings.EqualFold(it, want) {
			return true
		}
	}
	return false
}

func uniqueNavName(used map[string]bool, base, fallbackSuffix string) string {
	cand := ToCamelIdentifier(base)
	if !used[cand] {
		return cand
	}
	candWithSuffix := cand + fallbackSuffix
	if !used[candWithSuffix] {
		return candWithSuffix
	}
	for n := 2; ; n++ {
		next := fmt.Sprintf("%s%d", candWithSuffix, n)
		if !used[next] {
			return next
		}
	}
}

func lowerFirst(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

func isWatermarkColumnName(col string) bool {
	lc := strings.ToLower(strings.TrimSpace(col))
	switch lc {
	case "updated_at", "modified_at", "last_updated_at", "last_modified_at", "last_modified", "updatedat", "modifiedat", "update_time", "mtime":
		return true
	}
	return false
}

func chooseTitleProperty(cols []DiscoveredColumn, pkProp string) string {
	preferred := []string{"name", "title", "displayName", "label", "code", "fullName", "summary"}
	for _, want := range preferred {
		for _, c := range cols {
			if strings.EqualFold(c.SuggestedProperty, want) && c.OntologyType == string(spec.TString) {
				return c.SuggestedProperty
			}
		}
	}
	for _, c := range cols {
		lc := strings.ToLower(c.Name)
		if (strings.HasSuffix(lc, "_name") || strings.HasSuffix(lc, "_title")) && c.OntologyType == string(spec.TString) {
			return c.SuggestedProperty
		}
	}
	if pkProp != "" {
		return pkProp
	}
	for _, c := range cols {
		if c.OntologyType == string(spec.TString) {
			return c.SuggestedProperty
		}
	}
	if len(cols) > 0 {
		return cols[0].SuggestedProperty
	}
	return ""
}

// IsValidPrimaryKeyOntologyType reports whether ontologyType satisfies spec OT001 for an ObjectType primaryKey.
func IsValidPrimaryKeyOntologyType(ontologyType string) bool {
	t := strings.ToLower(strings.TrimSpace(ontologyType))
	switch spec.BaseType(t) {
	case spec.TString, spec.TUUID, spec.TInteger, spec.TLong:
		return true
	default:
		return false
	}
}

var reDecimalPrecision = regexp.MustCompile(`(?i)(?:decimal|numeric)\s*\(\s*(\d+)\s*(?:,\s*(\d+)\s*)?\)`)

// MapSourceTypeToOntology deterministically maps source column types across PostgreSQL, MySQL, SQL Server,
// ClickHouse, and Apache Parquet to valid Ontology spec property types.
func MapSourceTypeToOntology(kind, sourceType string) string {
	raw := strings.TrimSpace(sourceType)
	if raw == "" {
		return string(spec.TString)
	}
	// Strip ClickHouse Nullable(...) / LowCardinality(...) wrappers iteratively.
	for {
		low := strings.ToLower(raw)
		if strings.HasPrefix(low, "nullable(") && strings.HasSuffix(raw, ")") {
			raw = strings.TrimSpace(raw[len("nullable(") : len(raw)-1])
			continue
		}
		if strings.HasPrefix(low, "lowcardinality(") && strings.HasSuffix(raw, ")") {
			raw = strings.TrimSpace(raw[len("lowcardinality(") : len(raw)-1])
			continue
		}
		break
	}
	low := strings.ToLower(raw)

	if strings.Contains(low, "uuid") || strings.Contains(low, "uniqueidentifier") {
		return string(spec.TUUID)
	}
	if low == "bool" || low == "boolean" || low == "bit" || strings.HasPrefix(low, "tinyint(1)") {
		return string(spec.TBoolean)
	}
	if strings.Contains(low, "geography") || strings.Contains(low, "geometry") || low == "point" {
		if strings.Contains(low, "point") || low == "geography" {
			return string(spec.TGeoPoint)
		}
		return string(spec.TString)
	}
	if m := reDecimalPrecision.FindStringSubmatch(raw); m != nil {
		p, _ := strconv.Atoi(m[1])
		s := 0
		if len(m) > 2 && m[2] != "" {
			s, _ = strconv.Atoi(m[2])
		}
		if p >= 1 && p <= 38 && s >= 0 && s <= p {
			return fmt.Sprintf("decimal(%d,%d)", p, s)
		}
		return "decimal(18,4)"
	}
	if strings.HasPrefix(low, "decimal") || strings.HasPrefix(low, "numeric") || low == "money" || low == "smallmoney" {
		return "decimal(18,4)"
	}
	if strings.Contains(low, "timestamp") || strings.Contains(low, "datetime") {
		return string(spec.TTimestamp)
	}
	if low == "date" || low == "date32" || strings.HasPrefix(low, "date(") {
		return string(spec.TDate)
	}
	// Parquet / SQL integer & floating-point types.
	switch {
	case strings.HasPrefix(low, "bigint"), strings.HasPrefix(low, "int8"), strings.HasPrefix(low, "int64"),
		strings.HasPrefix(low, "uint64"), strings.HasPrefix(low, "uint32"), low == "bigserial":
		return string(spec.TLong)
	case low == "int", low == "integer", strings.HasPrefix(low, "int("), strings.HasPrefix(low, "int4"),
		strings.HasPrefix(low, "int2"), strings.HasPrefix(low, "int16"), strings.HasPrefix(low, "int32"),
		strings.HasPrefix(low, "smallint"), strings.HasPrefix(low, "mediumint"), strings.HasPrefix(low, "tinyint"),
		strings.HasPrefix(low, "uint8"), strings.HasPrefix(low, "uint16"), low == "serial", low == "smallserial":
		return string(spec.TInteger)
	case strings.HasPrefix(low, "double"), strings.HasPrefix(low, "float"), low == "real":
		return string(spec.TDouble)
	}
	_ = kind
	return string(spec.TString)
}

// ToPascalIdentifier normalizes an arbitrary source table name to a valid Ontology typeName (^[A-Z][a-zA-Z0-9]*$).
func ToPascalIdentifier(raw string) string {
	words := splitIdentWords(raw)
	if len(words) == 0 {
		return "ObjectEntity"
	}
	var b strings.Builder
	for _, w := range words {
		if w == "" {
			continue
		}
		r := []rune(strings.ToLower(w))
		r[0] = unicode.ToUpper(r[0])
		b.WriteString(string(r))
	}
	out := b.String()
	if out == "" || out[0] < 'A' || out[0] > 'Z' {
		out = "Obj" + out
	}
	return out
}

// ToCamelIdentifier normalizes an arbitrary source column name to a valid Ontology memberName (^[a-z][a-zA-Z0-9]*$).
func ToCamelIdentifier(raw string) string {
	words := splitIdentWords(raw)
	if len(words) == 0 {
		return "col"
	}
	var b strings.Builder
	for i, w := range words {
		if w == "" {
			continue
		}
		r := []rune(strings.ToLower(w))
		if i > 0 {
			r[0] = unicode.ToUpper(r[0])
		}
		b.WriteString(string(r))
	}
	out := b.String()
	if out == "" || out[0] < 'a' || out[0] > 'z' {
		out = "col" + strings.ToUpper(out[:min(1, len(out))]) + out[min(1, len(out)):]
	}
	return out
}

func splitIdentWords(raw string) []string {
	var words []string
	var cur []rune
	runes := []rune(raw)
	flush := func() {
		if len(cur) > 0 {
			words = append(words, string(cur))
			cur = cur[:0]
		}
	}
	for i, r := range runes {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			flush()
			continue
		}
		if len(cur) > 0 && r >= 'A' && r <= 'Z' {
			prev := cur[len(cur)-1]
			nextLower := i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
			if (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9') || (prev >= 'A' && prev <= 'Z' && nextLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

// SuggestPlural builds a clean English plural navigation name for FK reverse links.
func SuggestPlural(singular string) string {
	if singular == "" {
		return "items"
	}
	low := strings.ToLower(singular)
	if strings.HasSuffix(low, "s") || strings.HasSuffix(low, "x") || strings.HasSuffix(low, "z") ||
		strings.HasSuffix(low, "ch") || strings.HasSuffix(low, "sh") {
		return singular + "es"
	}
	if strings.HasSuffix(low, "y") && len(singular) > 1 {
		prev := low[len(low)-2]
		if !strings.ContainsRune("aeiou", rune(prev)) {
			return singular[:len(singular)-1] + "ies"
		}
	}
	return singular + "s"
}
