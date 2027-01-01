package query

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

const defaultVirtualQueryTimeout = 15 * time.Second

type virtualActorCtxKey struct{}

func withVirtualActor(ctx context.Context, actor authz.ActorContext) context.Context {
	return context.WithValue(ctx, virtualActorCtxKey{}, actor)
}

func virtualActorFrom(ctx context.Context) *authz.ActorContext {
	if ctx == nil {
		return nil
	}
	if a, ok := ctx.Value(virtualActorCtxKey{}).(authz.ActorContext); ok {
		return &a
	}
	return nil
}

// IcebergDatasetMeta holds the resolved catalog namespace, default branch, and CBAC markings
// for a platform-managed Apache Iceberg dataset bound to a VIRTUAL object type.
type IcebergDatasetMeta struct {
	CatalogNamespace string
	DefaultBranch    string
	Markings         []string
}

// IcebergQueryRunner abstracts pipeline-runner's read-only zero-network DuckDB dataset query API.
type IcebergQueryRunner interface {
	QueryDataset(ctx context.Context, req pipeline.RunnerDatasetQueryRequest) (*pipeline.RunnerDatasetQueryResult, error)
}

// IcebergTimeSeriesRunner abstracts pipeline-runner's vectorized zero-network DuckDB timeseries rollup API.
type IcebergTimeSeriesRunner interface {
	TimeSeriesRollupDataset(ctx context.Context, req pipeline.RunnerTimeSeriesRollupRequest) (*pipeline.RunnerTimeSeriesRollupResult, error)
}

// VirtualTableExecutor serves zero-copy read-only queries (Get, Search, Aggregate) against
// external PostgreSQL, MySQL, ClickHouse, SQL Server, REST JSON, and hosted Iceberg datasources
// declared with `datasource.mode: VIRTUAL`.
type VirtualTableExecutor struct {
	Secrets    webhook.SecretProvider
	HTTPClient *http.Client
	// Egress decides which databases a dsnRef may point at; nil refuses all of them.
	Egress *secrets.EgressStore
	// DefaultPG serves connectors the operator points at the platform database (ONTO_DB_DSN)
	// and resolves hosted Iceberg dataset metadata from pipeline.dataset under PG 19 RLS.
	DefaultPG *pgxpool.Pool
	// Runner invokes pipeline-runner's read-only zero-network DuckDB sandbox for hosted Iceberg virtual tables.
	Runner IcebergQueryRunner
	// LookupDataset optionally overrides pipeline.dataset PG metadata resolution (for tests).
	LookupDataset func(ctx context.Context, ontology, dataset string) (*IcebergDatasetMeta, error)
	// QueryTimeout overrides ONTO_VIRTUAL_QUERY_TIMEOUT (default 15s).
	QueryTimeout time.Duration

	mu      sync.Mutex
	sources map[string]*sourcePool
}

// NewVirtualTableExecutor constructs a pooled zero-copy federated virtual table executor.
func NewVirtualTableExecutor(secretProvider webhook.SecretProvider, defaultPG *pgxpool.Pool) *VirtualTableExecutor {
	return &VirtualTableExecutor{
		Secrets:    secretProvider,
		HTTPClient: &http.Client{Timeout: 20 * time.Second},
		DefaultPG:  defaultPG,
	}
}

func (v *VirtualTableExecutor) queryTimeout() time.Duration {
	if v != nil && v.QueryTimeout > 0 {
		return v.QueryTimeout
	}
	if raw := strings.TrimSpace(os.Getenv("ONTO_VIRTUAL_QUERY_TIMEOUT")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return defaultVirtualQueryTimeout
}

// Close releases cached external PostgreSQL and MySQL pools.
func (v *VirtualTableExecutor) Close() {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, p := range v.sources {
		p.close()
	}
	v.sources = nil
}

func (v *VirtualTableExecutor) connectorFor(ont *spec.CompiledOntology, ot *spec.ObjectType) (string, spec.Connector, error) {
	if ot == nil || ot.Datasource == nil {
		return "", spec.Connector{}, apperr.BadRequest("INVALID_VIRTUAL_TABLE", "object type has no virtual datasource")
	}
	cname := ot.Datasource.Connector
	conn, ok := ont.Connectors[cname]
	if !ok {
		return "", spec.Connector{}, apperr.New(http.StatusInternalServerError, "CONNECTOR_NOT_FOUND", "virtual datasource connector %q not found", cname)
	}
	return cname, conn, nil
}

func (v *VirtualTableExecutor) pgPool(ctx context.Context, connName string, conn spec.Connector) (*pgxpool.Pool, error) {
	p, err := v.source(ctx, connName, conn)
	if err != nil {
		return nil, err
	}
	return p.pg, nil
}

func (v *VirtualTableExecutor) mysqlDB(ctx context.Context, connName string, conn spec.Connector) (*sql.DB, error) {
	p, err := v.source(ctx, connName, conn)
	if err != nil {
		return nil, err
	}
	return p.mysql, nil
}

func (v *VirtualTableExecutor) mssqlDB(ctx context.Context, connName string, conn spec.Connector) (*sql.DB, error) {
	p, err := v.source(ctx, connName, conn)
	if err != nil {
		return nil, err
	}
	return p.mssql, nil
}

func (v *VirtualTableExecutor) clickhouseDB(ctx context.Context, connName string, conn spec.Connector) (*sql.DB, error) {
	p, err := v.source(ctx, connName, conn)
	if err != nil {
		return nil, err
	}
	return p.clickhouse, nil
}

// GetMany fetches virtual objects by primary key without reading any obj.* table.
func (v *VirtualTableExecutor) GetMany(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, pks []string) (map[objstore.ObjectRef]*objstore.Object, error) {
	if len(pks) == 0 {
		return map[objstore.ObjectRef]*objstore.Object{}, nil
	}
	objs, _, err := v.Search(ctx, ont, ot, objstore.SearchQuery{
		RestrictPKs: pks,
		Limit:       len(pks),
	})
	if err != nil {
		return nil, err
	}
	out := make(map[objstore.ObjectRef]*objstore.Object, len(objs))
	for _, o := range objs {
		out[o.Ref] = o
	}
	return out, nil
}

// Search pushes filters, RestrictedView predicates, sorting, and pagination directly down to the virtual datasource.
func (v *VirtualTableExecutor) Search(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	qctx, cancel := context.WithTimeout(ctx, v.queryTimeout())
	defer cancel()
	if ot != nil && ot.Datasource != nil && ot.Datasource.IsHostedIceberg() {
		return v.searchIceberg(qctx, ont, ot, q)
	}
	cname, conn, err := v.connectorFor(ont, ot)
	if err != nil {
		return nil, false, err
	}
	switch strings.ToLower(strings.TrimSpace(conn.Kind)) {
	case "postgres":
		return v.searchPG(qctx, ont, ot, cname, conn, q)
	case "mysql":
		return v.searchMySQL(qctx, ont, ot, cname, conn, q)
	case "clickhouse":
		return v.searchClickHouse(qctx, ont, ot, cname, conn, q)
	case "mssql":
		return v.searchMSSQL(qctx, ont, ot, cname, conn, q)
	case "rest":
		return v.searchREST(qctx, ont, ot, cname, conn, q)
	default:
		return nil, false, apperr.New(http.StatusNotImplemented, "VIRTUAL_CONNECTOR_UNSUPPORTED",
			"virtual table connector kind %q is not supported", conn.Kind)
	}
}

// Aggregate pushes groupBy + count/sum/avg/min/max and RestrictedView predicates down to the virtual datasource.
func (v *VirtualTableExecutor) Aggregate(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	qctx, cancel := context.WithTimeout(ctx, v.queryTimeout())
	defer cancel()
	if ot != nil && ot.Datasource != nil && ot.Datasource.IsHostedIceberg() {
		return v.aggregateIceberg(qctx, ont, ot, q)
	}
	cname, conn, err := v.connectorFor(ont, ot)
	if err != nil {
		return nil, false, err
	}
	switch strings.ToLower(strings.TrimSpace(conn.Kind)) {
	case "postgres":
		return v.aggregatePG(qctx, ont, ot, cname, conn, q)
	case "mysql":
		return v.aggregateMySQL(qctx, ont, ot, cname, conn, q)
	case "clickhouse":
		return v.aggregateClickHouse(qctx, ont, ot, cname, conn, q)
	case "mssql":
		return v.aggregateMSSQL(qctx, ont, ot, cname, conn, q)
	case "rest":
		return v.aggregateREST(qctx, ont, ot, cname, conn, q)
	default:
		return nil, false, apperr.New(http.StatusNotImplemented, "VIRTUAL_CONNECTOR_UNSUPPORTED",
			"virtual table connector kind %q is not supported", conn.Kind)
	}
}

// ---------- SQL Virtual Query Builder (PostgreSQL, MySQL, ClickHouse, MSSQL & DuckDB Iceberg) ----------

type sqlDialect int

const (
	dialectPG sqlDialect = iota
	dialectMySQL
	dialectClickHouse
	dialectMSSQL
	dialectDuckDB
)

func toRVDialect(d sqlDialect) authz.RVSQLDialect {
	switch d {
	case dialectMySQL:
		return authz.RVDialectMySQL
	case dialectClickHouse:
		return authz.RVDialectClickHouse
	case dialectMSSQL:
		return authz.RVDialectMSSQL
	case dialectDuckDB:
		return authz.RVDialectDuckDB
	default:
		return authz.RVDialectPGSource
	}
}

type virtualSQLBuilder struct {
	dialect sqlDialect
	ot      *spec.ObjectType
	args    []any
	types   mysqlTypes // of the columns that a search sorts by, for MySQL only
}

// mysqlTypes are the types of columns by their quoted names. How a value has to be compared depends on the column, not
// on the property: an ENUM sorts by the position of its labels, but compares with text as text.
type mysqlTypes map[string]string

type mysqlKind int

const (
	mysqlText mysqlKind = iota
	mysqlInteger
	mysqlOrdinal // sorts by a number behind the value
	mysqlFloat
	mysqlDecimal
)

func (t mysqlTypes) kind(col string) mysqlKind {
	switch name := strings.TrimPrefix(t[col], "UNSIGNED "); name {
	case "TINYINT", "SMALLINT", "MEDIUMINT", "INT", "BIGINT", "YEAR":
		return mysqlInteger
	case "ENUM", "SET", "BIT":
		return mysqlOrdinal
	case "FLOAT", "DOUBLE":
		return mysqlFloat
	case "DECIMAL":
		return mysqlDecimal
	}
	return mysqlText
}

func (b *virtualSQLBuilder) ident(name string) string {
	switch b.dialect {
	case dialectMySQL, dialectClickHouse:
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	case dialectMSSQL:
		return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
	default:
		return pgx.Identifier{name}.Sanitize()
	}
}

func (b *virtualSQLBuilder) tableIdent(name string) string {
	if b.dialect == dialectDuckDB {
		return `"iceberg_source"`
	}
	if s, t, ok := strings.Cut(name, "."); ok {
		switch b.dialect {
		case dialectMySQL, dialectClickHouse:
			if s == "public" {
				return b.ident(t)
			}
			return b.ident(s) + "." + b.ident(t)
		case dialectMSSQL:
			if s == "public" {
				return b.ident(t)
			}
			return b.ident(s) + "." + b.ident(t)
		default:
			return pgx.Identifier{s, t}.Sanitize()
		}
	}
	return b.ident(name)
}

func (b *virtualSQLBuilder) arg(val any) string {
	b.args = append(b.args, val)
	switch b.dialect {
	case dialectMySQL, dialectClickHouse:
		return "?"
	case dialectMSSQL:
		return fmt.Sprintf("@p%d", len(b.args))
	default:
		return fmt.Sprintf("$%d", len(b.args))
	}
}

func (b *virtualSQLBuilder) propCol(field string) (string, *spec.Property, error) {
	p := b.ot.Properties[field]
	if p == nil || p.IsDerived() {
		return "", nil, fmt.Errorf("%w: unknown virtual property %q on %s", objstore.ErrInvalidQuery, field, b.ot.APIName)
	}
	col := p.Column
	if col == "" {
		col = spec.ToSnake(p.APIName)
	}
	return b.ident(col), p, nil
}

func (b *virtualSQLBuilder) compileWhere(w *objstore.Where) (string, error) {
	if w == nil {
		return "", nil
	}
	switch {
	case len(w.And) > 0:
		parts := make([]string, 0, len(w.And))
		for i := range w.And {
			s, err := b.compileWhere(&w.And[i])
			if err != nil {
				return "", err
			}
			if s != "" {
				parts = append(parts, "("+s+")")
			}
		}
		return strings.Join(parts, " AND "), nil
	case len(w.Or) > 0:
		parts := make([]string, 0, len(w.Or))
		for i := range w.Or {
			s, err := b.compileWhere(&w.Or[i])
			if err != nil {
				return "", err
			}
			if s != "" {
				parts = append(parts, "("+s+")")
			}
		}
		return strings.Join(parts, " OR "), nil
	case w.Not != nil:
		s, err := b.compileWhere(w.Not)
		if err != nil {
			return "", err
		}
		return "NOT (" + s + ")", nil
	case w.Eq != nil:
		col, _, err := b.propCol(w.Eq.Field)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s = %s", col, b.arg(w.Eq.Value)), nil
	case w.Gt != nil:
		col, _, err := b.propCol(w.Gt.Field)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s > %s", col, b.arg(w.Gt.Value)), nil
	case w.Gte != nil:
		col, _, err := b.propCol(w.Gte.Field)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s >= %s", col, b.arg(w.Gte.Value)), nil
	case w.Lt != nil:
		col, _, err := b.propCol(w.Lt.Field)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s < %s", col, b.arg(w.Lt.Value)), nil
	case w.Lte != nil:
		col, _, err := b.propCol(w.Lte.Field)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s <= %s", col, b.arg(w.Lte.Value)), nil
	case w.Contains != nil:
		col, _, err := b.propCol(w.Contains.Field)
		if err != nil {
			return "", err
		}
		pat := "%" + fmt.Sprint(w.Contains.Value) + "%"
		switch b.dialect {
		case dialectPG:
			return fmt.Sprintf("CAST(%s AS TEXT) ILIKE %s", col, b.arg(pat)), nil
		case dialectDuckDB:
			return fmt.Sprintf("CAST(%s AS VARCHAR) ILIKE %s", col, b.arg(pat)), nil
		case dialectClickHouse:
			return fmt.Sprintf("ilike(toString(%s), %s)", col, b.arg(pat)), nil
		case dialectMSSQL:
			return fmt.Sprintf("LOWER(CAST(%s AS NVARCHAR(MAX))) LIKE LOWER(%s)", col, b.arg(pat)), nil
		default:
			return fmt.Sprintf("LOWER(CAST(%s AS CHAR)) LIKE LOWER(%s)", col, b.arg(pat)), nil
		}
	case w.StartsWith != nil:
		col, _, err := b.propCol(w.StartsWith.Field)
		if err != nil {
			return "", err
		}
		pat := fmt.Sprint(w.StartsWith.Value) + "%"
		switch b.dialect {
		case dialectPG:
			return fmt.Sprintf("CAST(%s AS TEXT) ILIKE %s", col, b.arg(pat)), nil
		case dialectDuckDB:
			return fmt.Sprintf("CAST(%s AS VARCHAR) ILIKE %s", col, b.arg(pat)), nil
		case dialectClickHouse:
			return fmt.Sprintf("ilike(toString(%s), %s)", col, b.arg(pat)), nil
		case dialectMSSQL:
			return fmt.Sprintf("LOWER(CAST(%s AS NVARCHAR(MAX))) LIKE LOWER(%s)", col, b.arg(pat)), nil
		default:
			return fmt.Sprintf("LOWER(CAST(%s AS CHAR)) LIKE LOWER(%s)", col, b.arg(pat)), nil
		}
	case w.In != nil:
		col, _, err := b.propCol(w.In.Field)
		if err != nil {
			return "", err
		}
		if len(w.In.Values) == 0 {
			return "1 = 0", nil
		}
		ph := make([]string, 0, len(w.In.Values))
		for _, val := range w.In.Values {
			ph = append(ph, b.arg(val))
		}
		return fmt.Sprintf("%s IN (%s)", col, strings.Join(ph, ", ")), nil
	case w.IsNull != nil:
		col, _, err := b.propCol(w.IsNull.Field)
		if err != nil {
			return "", err
		}
		return col + " IS NULL", nil
	default:
		return "", fmt.Errorf("%w: unsupported virtual where predicate", objstore.ErrInvalidQuery)
	}
}

const virtualTableAlias = "source_row"

// virtualSortKey is one column that a virtual search sorts by.
type virtualSortKey struct {
	col  string
	prop *spec.Property
	desc bool
}

// sortKeys resolves what a search is sorted by. The primary key comes last, so that no two objects tie.
func (b *virtualSQLBuilder) sortKeys(orderBy []objstore.OrderBy) (keys []virtualSortKey, pk virtualSortKey, err error) {
	for _, o := range orderBy {
		col, p, err := b.propCol(o.Field)
		if err != nil {
			return nil, pk, err
		}
		keys = append(keys, virtualSortKey{col: col, prop: p, desc: strings.EqualFold(o.Direction, "DESC")})
	}
	pk.col, pk.prop, err = b.propCol(b.ot.PrimaryKey)
	return keys, pk, err
}

// text selects a sort value as text that reads back as the very same value.
func (b *virtualSQLBuilder) text(k virtualSortKey) string {
	switch b.dialect {
	case dialectPG:
		return k.col + "::text"
	case dialectDuckDB:
		return "CAST(" + k.col + " AS VARCHAR)"
	case dialectClickHouse:
		return "toString(" + k.col + ")"
	case dialectMSSQL:
		return "CAST(" + k.col + " AS NVARCHAR(4000))"
	}
	switch b.types.kind(k.col) {
	case mysqlFloat:
		return "CAST(CAST(" + k.col + " AS DOUBLE) AS CHAR)" // a FLOAT column prints fewer digits than it has
	case mysqlOrdinal:
		return "CAST(CAST(" + k.col + " AS UNSIGNED) AS CHAR)"
	}
	return "CAST(" + k.col + " AS CHAR)"
}

// value binds the text of a sort value, or a primary key, to compare the column with. PostgreSQL reads it as the type
// of the column. MySQL would compare a number with text as floating point.
func (b *virtualSQLBuilder) value(k virtualSortKey, text string) (string, error) {
	if b.dialect == dialectPG {
		return b.arg(text), nil
	}
	if b.dialect == dialectClickHouse || b.dialect == dialectMSSQL || b.dialect == dialectDuckDB {
		switch k.prop.Type.Base {
		case spec.TInteger, spec.TLong:
			n, err := strconv.ParseInt(text, 10, 64)
			if err != nil {
				return "", fmt.Errorf("%w: %q is no value of %s", objstore.ErrInvalidQuery, text, k.prop.APIName)
			}
			return b.arg(n), nil
		case spec.TDouble:
			f, err := strconv.ParseFloat(text, 64)
			if err != nil {
				return "", fmt.Errorf("%w: %q is no value of %s", objstore.ErrInvalidQuery, text, k.prop.APIName)
			}
			return b.arg(f), nil
		default:
			return b.arg(text), nil
		}
	}
	var v any
	var err error
	switch b.types.kind(k.col) {
	case mysqlInteger, mysqlOrdinal:
		if v, err = strconv.ParseInt(text, 10, 64); err != nil {
			v, err = strconv.ParseUint(text, 10, 64)
		}
	case mysqlFloat:
		v, err = strconv.ParseFloat(text, 64)
	case mysqlDecimal:
		return "CAST(" + b.arg(text) + " AS DECIMAL(65,30))", nil
	default:
		v = text
	}
	if err != nil {
		return "", fmt.Errorf("%w: %q is no value of %s", objstore.ErrInvalidQuery, text, k.prop.APIName)
	}
	return b.arg(v), nil
}

// rangeConds are the conditions of the rows in one range after a position.
func (b *virtualSQLBuilder) rangeConds(keys []virtualSortKey, pk virtualSortKey, after *objstore.Position, r objstore.KeyRange) ([]string, error) {
	if r.Next == objstore.NextAny {
		return nil, nil
	}
	var conds []string
	compare := func(k virtualSortKey, op, text string) error {
		v, err := b.value(k, text)
		conds = append(conds, k.col+" "+op+" "+v)
		return err
	}
	for i, k := range keys[:r.Same] {
		if after.Keys[i] == nil {
			conds = append(conds, k.col+" IS NULL")
		} else if err := compare(k, "=", *after.Keys[i]); err != nil {
			return nil, err
		}
	}
	switch r.Next {
	case objstore.NextPK:
		return conds, compare(pk, ">", after.PK)
	case objstore.NextNull:
		conds = append(conds, keys[r.Same].col+" IS NULL")
	case objstore.NextNotNull:
		conds = append(conds, keys[r.Same].col+" IS NOT NULL")
	case objstore.NextAfter:
		op := ">"
		if keys[r.Same].desc {
			op = "<"
		}
		return conds, compare(keys[r.Same], op, *after.Keys[r.Same])
	}
	return conds, nil
}

// virtualRanges splits what follows the position of q. Each database keeps its own place for NULLs, which lets it sort
// with an index: PostgreSQL, ClickHouse, and DuckDB sort NULLs last in ASC; MySQL and SQL Server sort NULLs first.
func virtualRanges(dialect sqlDialect, q objstore.SearchQuery) []objstore.KeyRange {
	nullsLastAsc := dialect == dialectPG || dialect == dialectClickHouse || dialect == dialectDuckDB
	return q.After.Ranges(false, func(i int) bool {
		return strings.EqualFold(q.OrderBy[i].Direction, "DESC") == nullsLastAsc
	})
}

// weaveRestrictedView is the part of the Restricted View that the source can evaluate: all of it, or nothing. It only
// saves reading rows for nothing, as the service checks each one with inRestrictedView.
func (b *virtualSQLBuilder) weaveRestrictedView(actor *authz.ActorContext) (string, error) {
	if actor == nil || b.ot == nil || b.ot.RestrictedView == nil || len(b.ot.RestrictedView.Rules) == 0 {
		return "", nil
	}
	bound := len(b.args)
	rvSQL, bypassed, _, err := authz.CompileRestrictedViewDialectSQL(
		b.ot, *actor, toRVDialect(b.dialect), b.propCol,
		func(val any, cast string) string {
			ph := b.arg(val)
			if b.dialect == dialectPG && cast != "" {
				return ph + cast
			}
			return ph
		},
	)
	if err != nil {
		b.args = b.args[:bound] // the rules translated before the failure have bound theirs
		return "", nil
	}
	if bypassed {
		return "", nil
	}
	return rvSQL, nil
}

func virtualLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	return limit
}

// buildVirtualSearchSQL reads at most rows of the objects in the range r. The sort values follow the properties, as text.
func buildVirtualSearchSQL(dialect sqlDialect, types mysqlTypes, ot *spec.ObjectType, q objstore.SearchQuery, r objstore.KeyRange, rows int) (string, []any, []*spec.Property, error) {
	return buildVirtualSearchSQLWithActor(dialect, types, ot, q, r, rows, nil)
}

func buildVirtualSearchSQLWithActor(dialect sqlDialect, types mysqlTypes, ot *spec.ObjectType, q objstore.SearchQuery, r objstore.KeyRange, rows int, actor *authz.ActorContext) (string, []any, []*spec.Property, error) {
	if err := q.After.Check(len(q.OrderBy)); err != nil {
		return "", nil, nil, err
	}
	b := &virtualSQLBuilder{dialect: dialect, ot: ot, types: types}
	var props []*spec.Property
	var selectCols []string
	for _, pname := range ot.PropertyOrder {
		p := ot.Properties[pname]
		if p == nil || p.IsDerived() || p.Type.Base == spec.TVector {
			continue
		}
		col := p.Column
		if col == "" {
			col = spec.ToSnake(p.APIName)
		}
		expr := b.ident(col)
		if dialect == dialectPG && (p.Type.Base == spec.TUUID || p.Type.Base == spec.TDecimal || p.Type.Base == spec.TDate) {
			expr += "::text"
		} else if dialect == dialectClickHouse && (p.Type.Base == spec.TUUID || p.Type.Base == spec.TDecimal || p.Type.Base == spec.TDate) {
			expr = "toString(" + expr + ")"
		}
		props = append(props, p)
		selectCols = append(selectCols, expr)
	}
	var conds []string
	if q.Where != nil {
		c, err := b.compileWhere(q.Where)
		if err != nil {
			return "", nil, nil, err
		}
		if c != "" {
			conds = append(conds, "("+c+")")
		}
	}
	if rvSQL, err := b.weaveRestrictedView(actor); err != nil {
		return "", nil, nil, err
	} else if rvSQL != "" {
		conds = append(conds, "("+rvSQL+")")
	}
	if q.RestrictPKs != nil {
		if len(q.RestrictPKs) == 0 {
			conds = append(conds, "1 = 0")
		} else {
			pkCol, _, err := b.propCol(ot.PrimaryKey)
			if err != nil {
				return "", nil, nil, err
			}
			ph := make([]string, 0, len(q.RestrictPKs))
			for _, pk := range q.RestrictPKs {
				ph = append(ph, b.arg(pk))
			}
			switch dialect {
			case dialectPG:
				conds = append(conds, fmt.Sprintf("CAST(%s AS TEXT) IN (%s)", pkCol, strings.Join(ph, ", ")))
			case dialectClickHouse:
				conds = append(conds, fmt.Sprintf("toString(%s) IN (%s)", pkCol, strings.Join(ph, ", ")))
			case dialectMSSQL:
				conds = append(conds, fmt.Sprintf("CAST(%s AS NVARCHAR(4000)) IN (%s)", pkCol, strings.Join(ph, ", ")))
			case dialectDuckDB:
				conds = append(conds, fmt.Sprintf("CAST(%s AS VARCHAR) IN (%s)", pkCol, strings.Join(ph, ", ")))
			default:
				conds = append(conds, fmt.Sprintf("%s IN (%s)", pkCol, strings.Join(ph, ", ")))
			}
		}
	}
	keys, pk, err := b.sortKeys(q.OrderBy)
	if err != nil {
		return "", nil, nil, err
	}
	for _, k := range keys {
		selectCols = append(selectCols, b.text(k))
	}
	after, err := b.rangeConds(keys, pk, q.After, r)
	if err != nil {
		return "", nil, nil, err
	}
	conds = append(conds, after...)

	var sb strings.Builder
	sb.WriteString("SELECT ")
	sb.WriteString(strings.Join(selectCols, ", "))
	sb.WriteString(" FROM ")
	sb.WriteString(b.tableIdent(ot.Datasource.Table) + " AS " + virtualTableAlias)
	if len(conds) > 0 {
		sb.WriteString(" WHERE ")
		sb.WriteString(strings.Join(conds, " AND "))
	}
	// Qualified, for a bare name would mean the selected column: a number that was cast to text.
	sb.WriteString(" ORDER BY ")
	for _, k := range keys {
		sb.WriteString(virtualTableAlias + "." + k.col)
		if k.desc {
			sb.WriteString(" DESC, ")
		} else {
			sb.WriteString(" ASC, ")
		}
	}
	sb.WriteString(virtualTableAlias + "." + pk.col + " ASC")
	if dialect == dialectMSSQL {
		sb.WriteString(" OFFSET 0 ROWS FETCH NEXT " + b.arg(rows) + " ROWS ONLY")
	} else {
		sb.WriteString(" LIMIT " + b.arg(rows))
	}
	return sb.String(), b.args, props, nil
}

func buildVirtualAggregateSQL(dialect sqlDialect, ot *spec.ObjectType, q objstore.AggQuery) (string, []any, error) {
	return buildVirtualAggregateSQLWithActor(dialect, ot, q, nil)
}

func buildVirtualAggregateSQLWithActor(dialect sqlDialect, ot *spec.ObjectType, q objstore.AggQuery, actor *authz.ActorContext) (string, []any, error) {
	b := &virtualSQLBuilder{dialect: dialect, ot: ot}
	var selectParts []string
	var groupCols []string
	for _, gf := range q.GroupBy {
		col, _, err := b.propCol(gf)
		if err != nil {
			return "", nil, err
		}
		selectParts = append(selectParts, col)
		groupCols = append(groupCols, col)
	}
	for _, m := range q.Metrics {
		op := strings.ToLower(strings.TrimSpace(string(m.Op)))
		switch op {
		case "count":
			if m.Field == "" {
				selectParts = append(selectParts, "COUNT(*)")
			} else {
				col, _, err := b.propCol(m.Field)
				if err != nil {
					return "", nil, err
				}
				selectParts = append(selectParts, fmt.Sprintf("COUNT(%s)", col))
			}
		case "sum", "avg", "min", "max":
			col, _, err := b.propCol(m.Field)
			if err != nil {
				return "", nil, err
			}
			selectParts = append(selectParts, fmt.Sprintf("%s(%s)", strings.ToUpper(op), col))
		default:
			return "", nil, fmt.Errorf("%w: unsupported aggregate op %q", objstore.ErrInvalidQuery, m.Op)
		}
	}
	if len(selectParts) == 0 {
		selectParts = []string{"COUNT(*)"}
	}
	var conds []string
	if q.Where != nil {
		c, err := b.compileWhere(q.Where)
		if err != nil {
			return "", nil, err
		}
		if c != "" {
			conds = append(conds, "("+c+")")
		}
	}
	if rvSQL, err := b.weaveRestrictedView(actor); err != nil {
		return "", nil, err
	} else if rvSQL != "" {
		conds = append(conds, "("+rvSQL+")")
	}
	if q.RestrictPKs != nil {
		if len(q.RestrictPKs) == 0 {
			conds = append(conds, "1 = 0")
		} else {
			pkCol, _, err := b.propCol(ot.PrimaryKey)
			if err != nil {
				return "", nil, err
			}
			ph := make([]string, 0, len(q.RestrictPKs))
			for _, pk := range q.RestrictPKs {
				ph = append(ph, b.arg(pk))
			}
			conds = append(conds, fmt.Sprintf("%s IN (%s)", pkCol, strings.Join(ph, ", ")))
		}
	}

	var sb strings.Builder
	sb.WriteString("SELECT ")
	sb.WriteString(strings.Join(selectParts, ", "))
	sb.WriteString(" FROM ")
	sb.WriteString(b.tableIdent(ot.Datasource.Table))
	if len(conds) > 0 {
		sb.WriteString(" WHERE ")
		sb.WriteString(strings.Join(conds, " AND "))
	}
	if len(groupCols) > 0 {
		sb.WriteString(" GROUP BY ")
		sb.WriteString(strings.Join(groupCols, ", "))
		sb.WriteString(" ORDER BY ")
		sb.WriteString(strings.Join(groupCols, ", "))
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	if dialect == dialectMSSQL {
		if len(groupCols) > 0 {
			sb.WriteString(" OFFSET 0 ROWS FETCH NEXT ")
			sb.WriteString(b.arg(limit + 1))
			sb.WriteString(" ROWS ONLY")
		}
	} else {
		sb.WriteString(" LIMIT ")
		sb.WriteString(b.arg(limit + 1))
	}
	return sb.String(), b.args, nil
}

func (v *VirtualTableExecutor) searchPG(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	pool, err := v.pgPool(ctx, cname, conn)
	if err != nil {
		return nil, false, err
	}
	return searchVirtualRangesWithActor(dialectPG, nil, ont, ot, tenant.OrgFrom(ctx), q, virtualActorFrom(ctx), func(sqlStr string, args []any, columns int, row func([]any)) error {
		rows, err := pool.Query(ctx, sqlStr, args...)
		if err != nil {
			return apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "postgres virtual query on %s: %v", ot.APIName, err)
		}
		defer rows.Close()
		for rows.Next() {
			vals, err := rows.Values()
			if err != nil {
				return err
			}
			row(vals)
		}
		return rows.Err()
	})
}

// searchVirtualRanges reads one page, range by range. query runs a statement and hands each row to row.
func searchVirtualRanges(dialect sqlDialect, types mysqlTypes, ont *spec.CompiledOntology, ot *spec.ObjectType, orgID string, q objstore.SearchQuery,
	query func(sqlStr string, args []any, columns int, row func([]any)) error) ([]*objstore.Object, bool, error) {
	return searchVirtualRangesWithActor(dialect, types, ont, ot, orgID, q, nil, query)
}

func searchVirtualRangesWithActor(dialect sqlDialect, types mysqlTypes, ont *spec.CompiledOntology, ot *spec.ObjectType, orgID string, q objstore.SearchQuery, actor *authz.ActorContext,
	query func(sqlStr string, args []any, columns int, row func([]any)) error) ([]*objstore.Object, bool, error) {
	limit := virtualLimit(q.Limit)
	var out []*objstore.Object
	for _, r := range virtualRanges(dialect, q) {
		sqlStr, args, props, err := buildVirtualSearchSQLWithActor(dialect, types, ot, q, r, limit+1-len(out), actor)
		if err != nil {
			return nil, false, err
		}
		if err := query(sqlStr, args, len(props)+len(q.OrderBy), func(vals []any) {
			o := virtualRowToObject(ont, ot, orgID, props, vals[:len(props)])
			o.Position = &objstore.Position{PK: o.Ref.PK}
			for _, v := range vals[len(props):] {
				o.Position.Keys = append(o.Position.Keys, columnText(v))
			}
			out = append(out, o)
		}); err != nil {
			return nil, false, err
		}
		if len(out) > limit {
			return out[:limit], true, nil
		}
	}
	return out, false, nil
}

// columnText is the value of a column that was selected as text.
func columnText(v any) *string {
	var s string
	switch x := v.(type) {
	case nil:
		return nil
	case []byte:
		s = string(x)
	default:
		s = fmt.Sprint(x)
	}
	return &s
}

func (v *VirtualTableExecutor) aggregatePG(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	pool, err := v.pgPool(ctx, cname, conn)
	if err != nil {
		return nil, false, err
	}
	sqlStr, args, err := buildVirtualAggregateSQLWithActor(dialectPG, ot, q, virtualActorFrom(ctx))
	if err != nil {
		return nil, false, err
	}
	rows, err := pool.Query(ctx, sqlStr, args...)
	if err != nil {
		return nil, false, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "postgres virtual aggregate on %s: %v", ot.APIName, err)
	}
	defer rows.Close()
	var out []objstore.AggRow
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, false, err
		}
		out = append(out, buildAggRow(q, vals))
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	trunc := len(out) > limit
	if trunc {
		out = out[:limit]
	}
	return out, trunc, nil
}

func (v *VirtualTableExecutor) searchMySQL(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	db, err := v.mysqlDB(ctx, cname, conn)
	if err != nil {
		return nil, false, err
	}
	types, err := sortColumnTypes(ctx, db, ot, q.OrderBy)
	if err != nil {
		return nil, false, err
	}
	return searchVirtualRangesWithActor(dialectMySQL, types, ont, ot, tenant.OrgFrom(ctx), q, virtualActorFrom(ctx), func(sqlStr string, args []any, columns int, row func([]any)) error {
		rows, err := db.QueryContext(ctx, sqlStr, args...)
		if err != nil {
			return apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "mysql virtual query on %s: %v", ot.APIName, err)
		}
		defer rows.Close()
		for rows.Next() {
			vals := make([]any, columns)
			ptrs := make([]any, columns)
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return err
			}
			row(vals)
		}
		return rows.Err()
	})
}

// sortColumnTypes asks MySQL for the types of the columns that a search sorts by.
func sortColumnTypes(ctx context.Context, db *sql.DB, ot *spec.ObjectType, orderBy []objstore.OrderBy) (mysqlTypes, error) {
	b := &virtualSQLBuilder{dialect: dialectMySQL, ot: ot}
	keys, pk, err := b.sortKeys(orderBy)
	if err != nil {
		return nil, err
	}
	var cols []string
	for _, k := range append(keys, pk) {
		cols = append(cols, k.col)
	}
	rows, err := db.QueryContext(ctx, "SELECT "+strings.Join(cols, ", ")+" FROM "+b.tableIdent(ot.Datasource.Table)+" LIMIT 0")
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "mysql virtual query on %s: %v", ot.APIName, err)
	}
	defer rows.Close()
	found, err := rows.ColumnTypes()
	if err != nil {
		return nil, err
	}
	out := mysqlTypes{}
	for i, t := range found {
		out[cols[i]] = t.DatabaseTypeName()
	}
	return out, rows.Err()
}

func (v *VirtualTableExecutor) aggregateMySQL(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	db, err := v.mysqlDB(ctx, cname, conn)
	if err != nil {
		return nil, false, err
	}
	sqlStr, args, err := buildVirtualAggregateSQLWithActor(dialectMySQL, ot, q, virtualActorFrom(ctx))
	if err != nil {
		return nil, false, err
	}
	rows, err := db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, false, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "mysql virtual aggregate on %s: %v", ot.APIName, err)
	}
	defer rows.Close()
	ncols := len(q.GroupBy) + len(q.Metrics)
	if ncols == 0 {
		ncols = 1
	}
	var out []objstore.AggRow
	for rows.Next() {
		rawVals := make([]any, ncols)
		ptrs := make([]any, ncols)
		for i := range rawVals {
			ptrs[i] = &rawVals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, false, err
		}
		out = append(out, buildAggRow(q, rawVals))
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	trunc := len(out) > limit
	if trunc {
		out = out[:limit]
	}
	return out, trunc, nil
}

// ---------- ClickHouse, SQL Server (MSSQL), and Hosted Apache Iceberg Virtual Table Federation ----------

func (v *VirtualTableExecutor) searchSQLDB(
	ctx context.Context,
	dialect sqlDialect,
	dialectName string,
	db *sql.DB,
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	q objstore.SearchQuery,
) ([]*objstore.Object, bool, error) {
	return searchVirtualRangesWithActor(dialect, nil, ont, ot, tenant.OrgFrom(ctx), q, virtualActorFrom(ctx), func(sqlStr string, args []any, columns int, row func([]any)) error {
		rows, err := db.QueryContext(ctx, sqlStr, args...)
		if err != nil {
			return apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "%s virtual query on %s: %v", dialectName, ot.APIName, err)
		}
		defer rows.Close()
		for rows.Next() {
			vals := make([]any, columns)
			ptrs := make([]any, columns)
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return err
			}
			row(vals)
		}
		return rows.Err()
	})
}

func (v *VirtualTableExecutor) aggregateSQLDB(
	ctx context.Context,
	dialect sqlDialect,
	dialectName string,
	db *sql.DB,
	ot *spec.ObjectType,
	q objstore.AggQuery,
) ([]objstore.AggRow, bool, error) {
	sqlStr, args, err := buildVirtualAggregateSQLWithActor(dialect, ot, q, virtualActorFrom(ctx))
	if err != nil {
		return nil, false, err
	}
	rows, err := db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, false, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "%s virtual aggregate on %s: %v", dialectName, ot.APIName, err)
	}
	defer rows.Close()
	ncols := len(q.GroupBy) + len(q.Metrics)
	if ncols == 0 {
		ncols = 1
	}
	var out []objstore.AggRow
	for rows.Next() {
		rawVals := make([]any, ncols)
		ptrs := make([]any, ncols)
		for i := range rawVals {
			ptrs[i] = &rawVals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, false, err
		}
		out = append(out, buildAggRow(q, rawVals))
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	trunc := len(out) > limit
	if trunc {
		out = out[:limit]
	}
	return out, trunc, nil
}

func (v *VirtualTableExecutor) searchClickHouse(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	db, err := v.clickhouseDB(ctx, cname, conn)
	if err != nil {
		return nil, false, err
	}
	return v.searchSQLDB(ctx, dialectClickHouse, "clickhouse", db, ont, ot, q)
}

func (v *VirtualTableExecutor) aggregateClickHouse(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	db, err := v.clickhouseDB(ctx, cname, conn)
	if err != nil {
		return nil, false, err
	}
	return v.aggregateSQLDB(ctx, dialectClickHouse, "clickhouse", db, ot, q)
}

func (v *VirtualTableExecutor) searchMSSQL(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	db, err := v.mssqlDB(ctx, cname, conn)
	if err != nil {
		return nil, false, err
	}
	return v.searchSQLDB(ctx, dialectMSSQL, "mssql", db, ont, ot, q)
}

func (v *VirtualTableExecutor) aggregateMSSQL(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	db, err := v.mssqlDB(ctx, cname, conn)
	if err != nil {
		return nil, false, err
	}
	return v.aggregateSQLDB(ctx, dialectMSSQL, "mssql", db, ot, q)
}

func (v *VirtualTableExecutor) resolveHostedIcebergDataset(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType) (*IcebergDatasetMeta, string, bool, error) {
	return v.resolveHostedIcebergDatasetByName(ctx, ont, ot.Datasource.Dataset, ot.Datasource.DatasetBranch)
}

func (v *VirtualTableExecutor) resolveHostedIcebergDatasetByName(ctx context.Context, ont *spec.CompiledOntology, rawDataset, pinnedBranch string) (*IcebergDatasetMeta, string, bool, error) {
	dsName := strings.TrimSpace(rawDataset)
	var meta *IcebergDatasetMeta
	if v.LookupDataset != nil {
		var err error
		meta, err = v.LookupDataset(ctx, ont.APIName, dsName)
		if err != nil {
			return nil, "", false, err
		}
	} else if v.DefaultPG != nil {
		orgID := tenant.OrgFrom(ctx)
		var m IcebergDatasetMeta
		err := tenant.WithReadTx(ctx, v.DefaultPG, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
SELECT catalog_namespace, default_branch, markings
FROM pipeline.dataset
WHERE org_id = $1 AND ontology = $2 AND name = $3`, orgID, ont.APIName, dsName).Scan(
				&m.CatalogNamespace, &m.DefaultBranch, &m.Markings,
			)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", false, apperr.New(http.StatusServiceUnavailable, "VIRTUAL_CONNECTOR_UNAVAILABLE",
				"hosted iceberg dataset %q not found in ontology %q", dsName, ont.APIName)
		}
		if err != nil {
			return nil, "", false, err
		}
		meta = &m
	} else {
		return nil, "", false, apperr.New(http.StatusServiceUnavailable, "VIRTUAL_CONNECTOR_UNAVAILABLE",
			"hosted iceberg dataset catalog is not configured for %q", dsName)
	}
	if meta == nil {
		return nil, "", false, apperr.New(http.StatusServiceUnavailable, "VIRTUAL_CONNECTOR_UNAVAILABLE",
			"hosted iceberg dataset %q not found", dsName)
	}
	// Enforce dataset-level dual-mode CBAC Markings against the caller's markings before querying DuckDB.
	if len(meta.Markings) > 0 {
		callerMarks, _ := objstore.CallerMarkingsFrom(ctx)
		if !authz.SatisfiesMarkings(callerMarks, meta.Markings) {
			return nil, "", false, apperr.New(http.StatusForbidden, "MARKING_NOT_HELD",
				"caller lacks required markings for hosted iceberg dataset %q", dsName)
		}
	}
	// Resolve Iceberg branch: pinned datasetBranch takes precedence; otherwise propagate X-Onto-Branch
	// with automatic fallback to main when the draft branch has not forked this dataset yet.
	branch := strings.TrimSpace(pinnedBranch)
	fallback := false
	if branch == "" {
		reqBranch := strings.TrimSpace(tenant.BranchFrom(ctx))
		if reqBranch != "" && reqBranch != tenant.DefaultBranch {
			branch = reqBranch
			fallback = true
		} else if strings.TrimSpace(meta.DefaultBranch) != "" {
			branch = strings.TrimSpace(meta.DefaultBranch)
		} else {
			branch = tenant.DefaultBranch
		}
	}
	return meta, branch, fallback, nil
}

func (v *VirtualTableExecutor) icebergRunner() (IcebergQueryRunner, error) {
	if v != nil && v.Runner != nil {
		return v.Runner, nil
	}
	if rc := pipeline.NewRunnerClientFromEnv(); rc != nil {
		return rc, nil
	}
	return nil, apperr.New(http.StatusServiceUnavailable, "VIRTUAL_CONNECTOR_UNAVAILABLE",
		"pipeline-runner is not configured for hosted iceberg virtual table queries")
}

func (v *VirtualTableExecutor) icebergTimeSeriesRunner() (IcebergTimeSeriesRunner, error) {
	if v != nil && v.Runner != nil {
		if tsRunner, ok := v.Runner.(IcebergTimeSeriesRunner); ok {
			return tsRunner, nil
		}
	}
	if rc := pipeline.NewRunnerClientFromEnv(); rc != nil {
		return rc, nil
	}
	return nil, apperr.New(http.StatusServiceUnavailable, "TIMESERIES_SOURCE_UNAVAILABLE",
		"pipeline-runner is not configured for hosted iceberg timeseries queries")
}

func (v *VirtualTableExecutor) searchIceberg(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	meta, branch, fallback, err := v.resolveHostedIcebergDataset(ctx, ont, ot)
	if err != nil {
		return nil, false, err
	}
	runner, err := v.icebergRunner()
	if err != nil {
		return nil, false, err
	}
	dsName := strings.TrimSpace(ot.Datasource.Dataset)
	return searchVirtualRangesWithActor(dialectDuckDB, nil, ont, ot, tenant.OrgFrom(ctx), q, virtualActorFrom(ctx), func(sqlStr string, args []any, columns int, row func([]any)) error {
		res, qerr := runner.QueryDataset(ctx, pipeline.RunnerDatasetQueryRequest{
			OrgID:          tenant.OrgFrom(ctx),
			Ontology:       ont.APIName,
			Namespace:      meta.CatalogNamespace,
			Dataset:        dsName,
			Branch:         branch,
			FallbackToMain: fallback,
			SQL:            sqlStr,
			Args:           args,
		})
		if qerr != nil {
			return apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "hosted iceberg virtual query on %s: %v", ot.APIName, qerr)
		}
		for _, r := range res.Rows {
			row(r)
		}
		return nil
	})
}

func (v *VirtualTableExecutor) aggregateIceberg(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	meta, branch, fallback, err := v.resolveHostedIcebergDataset(ctx, ont, ot)
	if err != nil {
		return nil, false, err
	}
	runner, err := v.icebergRunner()
	if err != nil {
		return nil, false, err
	}
	sqlStr, args, err := buildVirtualAggregateSQLWithActor(dialectDuckDB, ot, q, virtualActorFrom(ctx))
	if err != nil {
		return nil, false, err
	}
	res, err := runner.QueryDataset(ctx, pipeline.RunnerDatasetQueryRequest{
		OrgID:          tenant.OrgFrom(ctx),
		Ontology:       ont.APIName,
		Namespace:      meta.CatalogNamespace,
		Dataset:        strings.TrimSpace(ot.Datasource.Dataset),
		Branch:         branch,
		FallbackToMain: fallback,
		SQL:            sqlStr,
		Args:           args,
	})
	if err != nil {
		return nil, false, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "hosted iceberg virtual aggregate on %s: %v", ot.APIName, err)
	}
	out := make([]objstore.AggRow, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, buildAggRow(q, r))
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	trunc := len(out) > limit
	if trunc {
		out = out[:limit]
	}
	return out, trunc, nil
}

// ---------- REST JSON Virtual Table Federation ----------

func (v *VirtualTableExecutor) fetchRESTRecords(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, w *objstore.Where) ([]*objstore.Object, error) {
	base, err := v.addresses().BaseURL(ctx, cname, conn)
	if err != nil {
		return nil, connectorError("VIRTUAL_CONNECTOR_UNAVAILABLE", "rest connector", cname, err)
	}
	pathSuffix := ot.Datasource.Endpoint
	if pathSuffix == "" {
		pathSuffix = ot.Datasource.Table
	}
	parsedURL, err := base.Join(pathSuffix)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "invalid rest connector URL: %v", err)
	}
	// Push down simple top-level equality predicates as query parameters when present.
	if w != nil && w.Eq != nil {
		qp := parsedURL.Query()
		qp.Set(w.Eq.Field, fmt.Sprint(w.Eq.Value))
		parsedURL.RawQuery = qp.Encode()
	}

	// When pagination is configured on the REST connector, fetch all pages via shared FetchRESTPages.
	if conn.Pagination != nil && conn.Pagination.Mode != "" && conn.Pagination.Mode != "none" {
		authHdr, aerr := v.addresses().Authorization(ctx, conn)
		if aerr != nil {
			return nil, connectorError("VIRTUAL_CONNECTOR_UNAVAILABLE", "rest connector", cname, aerr)
		}
		extraQ := parsedURL.Query()
		httpClient := v.addresses().Client(ctx, v.HTTPClient)
		if httpClient == nil {
			httpClient = &http.Client{Timeout: 30 * time.Second}
		}
		pageItems, perr := indexer.FetchRESTPages(ctx, httpClient, base, pathSuffix, authHdr, conn.Headers, conn.Pagination, extraQ, ot.Datasource.ItemsPath)
		if perr != nil {
			return nil, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "rest paginated fetch %s: %v",
				requestTarget(base, cname, parsedURL), perr).Wrap(perr)
		}
		orgID := tenant.OrgFrom(ctx)
		out := make([]*objstore.Object, 0, len(pageItems))
		for _, m := range pageItems {
			props := make(map[string]any, len(ot.PropertyOrder))
			for _, pname := range ot.PropertyOrder {
				p := ot.Properties[pname]
				if p == nil || p.IsDerived() {
					continue
				}
				var raw any
				if val, ok := m[p.Column]; ok {
					raw = val
				} else if val, ok := m[pname]; ok {
					raw = val
				}
				if n, ok := raw.(json.Number); ok && pname == ot.PrimaryKey && p.Type.Base == spec.TString {
					raw = n.String()
				} else if p.Type.Base != spec.TInteger && p.Type.Base != spec.TLong {
					raw = plainNumbers(raw)
				}
				props[pname] = normalizeVirtualValue(p, raw)
			}
			pk := fmt.Sprint(props[ot.PrimaryKey])
			if pk == "" || pk == "<nil>" {
				continue
			}
			out = append(out, &objstore.Object{
				Ref:     objstore.ObjectRef{Type: ot.APIName, PK: pk},
				OrgID:   orgID,
				RID:     fmt.Sprintf("ri.%s.%s.%s", ont.APIName, spec.ToSnake(ot.APIName), pk),
				Version: 1,
				Props:   props,
			})
		}
		return out, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return nil, err
	}
	if err := v.prepare(req, cname, conn); err != nil {
		return nil, connectorError("VIRTUAL_CONNECTOR_UNAVAILABLE", "rest connector", cname, err)
	}
	resp, err := v.httpClient(req).Do(req)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "rest virtual fetch %s: %s",
			requestTarget(base, cname, parsedURL), requestFailure(base, err)).Wrap(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return nil, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "rest virtual endpoint %s returned %d", requestTarget(base, cname, parsedURL), resp.StatusCode)
	}

	var decoded any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber() // a key may have more digits than a float64
	err = dec.Decode(&decoded)
	if err == nil {
		if _, end := dec.Token(); end != io.EOF {
			err = errors.New("there is more than one value")
		}
	}
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "decode rest JSON response: %v", err)
	}
	items, err := extractRESTArray(decoded, ot.Datasource.ItemsPath)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "%v", err)
	}

	orgID := tenant.OrgFrom(ctx)
	out := make([]*objstore.Object, 0, len(items))
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		props := make(map[string]any, len(ot.PropertyOrder))
		for _, pname := range ot.PropertyOrder {
			p := ot.Properties[pname]
			if p == nil || p.IsDerived() {
				continue
			}
			var raw any
			if val, ok := m[p.Column]; ok {
				raw = val
			} else if val, ok := m[pname]; ok {
				raw = val
			}
			if n, ok := raw.(json.Number); ok && pname == ot.PrimaryKey && p.Type.Base == spec.TString {
				raw = n.String()
			} else if p.Type.Base != spec.TInteger && p.Type.Base != spec.TLong {
				raw = plainNumbers(raw)
			}
			props[pname] = normalizeVirtualValue(p, raw)
		}
		pk := fmt.Sprint(props[ot.PrimaryKey])
		if pk == "" || pk == "<nil>" {
			continue
		}
		out = append(out, &objstore.Object{
			Ref:     objstore.ObjectRef{Type: ot.APIName, PK: pk},
			OrgID:   orgID,
			RID:     fmt.Sprintf("ri.%s.%s.%s", ont.APIName, spec.ToSnake(ot.APIName), pk),
			Version: 1,
			Props:   props,
		})
	}
	return out, nil
}

func (v *VirtualTableExecutor) searchREST(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	all, err := v.fetchRESTRecords(ctx, ont, ot, cname, conn, q.Where)
	if err != nil {
		return nil, false, err
	}
	var pkAllow map[string]bool
	if q.RestrictPKs != nil {
		pkAllow = make(map[string]bool, len(q.RestrictPKs))
		for _, pk := range q.RestrictPKs {
			pkAllow[pk] = true
		}
	}
	filtered := make([]*objstore.Object, 0, len(all))
	for _, o := range all {
		if pkAllow != nil && !pkAllow[o.Ref.PK] {
			continue
		}
		if q.Where != nil {
			ok, err := evalWhereForActor(ctx, ot, o.Props, q.Where)
			if err != nil {
				return nil, false, err
			}
			if !ok {
				continue
			}
		}
		filtered = append(filtered, o)
	}
	return pageObjects(filtered, q, compareVirtualVals)
}

func (v *VirtualTableExecutor) aggregateREST(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	objs, _, err := v.searchREST(ctx, ont, ot, cname, conn, objstore.SearchQuery{
		Where:       q.Where,
		RestrictPKs: q.RestrictPKs,
		Limit:       MaxAggregateObjects,
	})
	if err != nil {
		return nil, false, err
	}
	type bucket struct {
		group map[string]any
		objs  []*objstore.Object
	}
	buckets := map[string]*bucket{}
	var order []string
	for _, o := range objs {
		g := map[string]any{}
		var keyParts []string
		for _, gf := range q.GroupBy {
			g[gf] = o.Props[gf]
			keyParts = append(keyParts, fmt.Sprint(o.Props[gf]))
		}
		k := strings.Join(keyParts, "\x00")
		bk := buckets[k]
		if bk == nil {
			bk = &bucket{group: g}
			buckets[k] = bk
			order = append(order, k)
		}
		bk.objs = append(bk.objs, o)
	}
	sort.Strings(order)
	rows := make([]objstore.AggRow, 0, len(order))
	for _, k := range order {
		bk := buckets[k]
		metricsOut := map[string]any{}
		for _, m := range q.Metrics {
			name := m.Name
			if name == "" {
				name = string(m.Op)
			}
			metricsOut[name] = computeVirtualMetric(bk.objs, m)
		}
		rows = append(rows, objstore.AggRow{Group: bk.group, Metrics: metricsOut})
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	trunc := len(rows) > limit
	if trunc {
		rows = rows[:limit]
	}
	return rows, trunc, nil
}

func computeVirtualMetric(objs []*objstore.Object, m objstore.Metric) any {
	op := strings.ToLower(strings.TrimSpace(string(m.Op)))
	if op == "count" {
		if m.Field == "" {
			return int64(len(objs))
		}
		var n int64
		for _, o := range objs {
			if o.Props[m.Field] != nil {
				n++
			}
		}
		return n
	}
	var vals []float64
	for _, o := range objs {
		if f, ok := parseNumberAny(o.Props[m.Field]); ok {
			vals = append(vals, f)
		}
	}
	if len(vals) == 0 {
		return nil
	}
	switch op {
	case "sum":
		var sum float64
		for _, x := range vals {
			sum += x
		}
		return math.Round(sum*1e6) / 1e6
	case "avg":
		var sum float64
		for _, x := range vals {
			sum += x
		}
		return math.Round((sum/float64(len(vals)))*1e6) / 1e6
	case "min":
		mn := vals[0]
		for _, x := range vals[1:] {
			if x < mn {
				mn = x
			}
		}
		return mn
	case "max":
		mx := vals[0]
		for _, x := range vals[1:] {
			if x > mx {
				mx = x
			}
		}
		return mx
	}
	return nil
}

func extractRESTArray(root any, itemsPath string) ([]any, error) {
	if arr, ok := root.([]any); ok && itemsPath == "" {
		return arr, nil
	}
	cur := root
	if itemsPath != "" {
		for _, seg := range strings.Split(itemsPath, ".") {
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("itemsPath %q: expected object at %q", itemsPath, seg)
			}
			cur = m[seg]
		}
		if arr, ok := cur.([]any); ok {
			return arr, nil
		}
		return nil, fmt.Errorf("itemsPath %q did not resolve to a JSON array", itemsPath)
	}
	if m, ok := root.(map[string]any); ok {
		for _, k := range []string{"data", "items", "records", "rows"} {
			if arr, ok := m[k].([]any); ok {
				return arr, nil
			}
		}
	}
	return nil, errors.New("REST virtual response is not a JSON array (configure datasource.itemsPath)")
}

func virtualRowToObject(ont *spec.CompiledOntology, ot *spec.ObjectType, orgID string, props []*spec.Property, vals []any) *objstore.Object {
	pm := make(map[string]any, len(props))
	for i, p := range props {
		if i < len(vals) {
			pm[p.APIName] = normalizeVirtualValue(p, vals[i])
		}
	}
	pk := fmt.Sprint(pm[ot.PrimaryKey])
	return &objstore.Object{
		Ref:     objstore.ObjectRef{Type: ot.APIName, PK: pk},
		OrgID:   orgID,
		RID:     fmt.Sprintf("ri.%s.%s.%s", ont.APIName, spec.ToSnake(ot.APIName), pk),
		Version: 1,
		Props:   pm,
	}
}

func normalizeVirtualValue(p *spec.Property, v any) any {
	if v == nil {
		return nil
	}
	if b, ok := v.([]byte); ok {
		v = string(b)
	}
	switch p.Type.Base {
	case spec.TInteger, spec.TLong:
		return wholeNumber(v)
	case spec.TDouble:
		if f, ok := parseNumberAny(v); ok {
			return f
		}
	case spec.TDecimal:
		return fmt.Sprint(v)
	case spec.TBoolean:
		switch x := v.(type) {
		case bool:
			return x
		case int64:
			return x != 0
		case string:
			return strings.EqualFold(x, "true") || x == "1"
		}
	case spec.TTimestamp:
		if t, ok := v.(time.Time); ok {
			return t.UTC()
		}
	case spec.TDate:
		if t, ok := v.(time.Time); ok {
			return t.UTC().Format("2006-01-02")
		}
	case spec.TArray:
		return arrayElements(v)
	}
	return v
}

// arrayElements reads an array as []any. MySQL and SQL Server have no arrays and keep them as JSON; the driver of
// ClickHouse returns a slice of the element type.
func arrayElements(v any) any {
	if text, ok := v.(string); ok {
		var items []any
		if json.Unmarshal([]byte(text), &items) == nil && items != nil {
			return items
		}
		return v
	}
	if _, ok := v.([]any); ok || reflect.TypeOf(v).Kind() != reflect.Slice {
		return v
	}
	slice := reflect.ValueOf(v)
	items := make([]any, slice.Len())
	for i := range items {
		e := slice.Index(i)
		if e.Kind() == reflect.Pointer { // of a nullable type
			if e.IsNil() {
				continue
			}
			e = e.Elem()
		}
		items[i] = e.Interface()
	}
	return items
}

// wholeNumber reads v as an integer without going through floating point, which would confuse keys above 2^53.
func wholeNumber(v any) any {
	switch x := v.(type) {
	case int64:
		return x
	case uint64:
		if x > math.MaxInt64 {
			return x
		}
		return int64(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
			return n
		}
	}
	if f, ok := parseNumberAny(v); ok {
		return int64(f)
	}
	return v
}

// plainNumbers turns the numbers of a decoded JSON value into float64, as the decoder does unless told otherwise.
func plainNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	case []any:
		for i := range x {
			x[i] = plainNumbers(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = plainNumbers(x[k])
		}
	}
	return v
}

func parseNumberAny(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}

func buildAggRow(q objstore.AggQuery, vals []any) objstore.AggRow {
	group := map[string]any{}
	for i, gf := range q.GroupBy {
		if i < len(vals) {
			v := vals[i]
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			group[gf] = v
		}
	}
	metricsOut := map[string]any{}
	offset := len(q.GroupBy)
	for i, m := range q.Metrics {
		name := m.Name
		if name == "" {
			name = string(m.Op)
		}
		if offset+i < len(vals) {
			v := vals[offset+i]
			if b, ok := v.([]byte); ok {
				if f, err := strconv.ParseFloat(string(b), 64); err == nil {
					v = f
				} else {
					v = string(b)
				}
			}
			metricsOut[name] = v
		}
	}
	return objstore.AggRow{Group: group, Metrics: metricsOut}
}

// compareVirtualVals orders the values of a REST source: NULL, then numbers, then text.
func compareVirtualVals(a, b any, desc bool) int {
	if desc {
		a, b = b, a
	}
	if a == nil || b == nil {
		return cmp.Compare(boolInt(a != nil), boolInt(b != nil))
	}
	af, aNumber := parseNumberAny(a)
	bf, bNumber := parseNumberAny(b)
	switch {
	case aNumber && bNumber:
		return cmp.Compare(af, bf)
	case aNumber != bNumber:
		return cmp.Compare(boolInt(bNumber), boolInt(aNumber))
	}
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// virtualStoreAdapter adapts VirtualTableExecutor to query.Store so Get, Search, and Aggregate
// share the exact same OpenFGA visibility, CBAC Markings, and redaction pipeline as materialized objects.
type virtualStoreAdapter struct {
	exec *VirtualTableExecutor
}

func (a virtualStoreAdapter) GetMany(ctx context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	byType := map[string][]string{}
	for _, r := range refs {
		byType[r.Type] = append(byType[r.Type], r.PK)
	}
	out := map[objstore.ObjectRef]*objstore.Object{}
	for typ, pks := range byType {
		ot := ont.ObjectTypes[typ]
		if ot == nil {
			continue
		}
		m, err := a.exec.GetMany(ctx, ont, ot, pks)
		if err != nil {
			return nil, err
		}
		for k, v := range m {
			out[k] = v
		}
	}
	return out, nil
}

// Links is never asked: what is linked to a virtual object may be stored elsewhere, see federatedLinks.
func (a virtualStoreAdapter) Links(_ context.Context, _ *spec.CompiledOntology, from objstore.ObjectRef, nav string, _ int) ([]*objstore.Object, error) {
	return nil, fmt.Errorf("%w: following %s from virtual table %s in one data source", objstore.ErrUnsupported, nav, from.Type)
}

func (a virtualStoreAdapter) Search(ctx context.Context, ont *spec.CompiledOntology, typ string, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	ot := ont.ObjectTypes[typ]
	if ot == nil {
		return nil, false, objstore.ErrUnknownType
	}
	return a.exec.Search(ctx, ont, ot, q)
}

func (a virtualStoreAdapter) Aggregate(ctx context.Context, ont *spec.CompiledOntology, typ string, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	ot := ont.ObjectTypes[typ]
	if ot == nil {
		return nil, false, objstore.ErrUnknownType
	}
	return a.exec.Aggregate(ctx, ont, ot, q)
}

// extractSimpleVirtualObjectSet unwraps a Base or nested Filter(Base) ObjectSet targeting a virtual table.
func extractSimpleVirtualObjectSet(ont *spec.CompiledOntology, def *objstore.ObjectSetDef) (string, *objstore.Where, bool) {
	if def == nil {
		return "", nil, false
	}
	if def.Base != nil && def.Base.ObjectType != "" && !def.Base.Static {
		ot := ont.ObjectTypes[def.Base.ObjectType]
		if ot != nil && ot.IsVirtualTable() {
			return ot.APIName, nil, true
		}
		return "", nil, false
	}
	if def.Filter != nil {
		otName, innerW, ok := extractSimpleVirtualObjectSet(ont, &def.Filter.From)
		if !ok {
			return "", nil, false
		}
		if innerW == nil {
			return otName, def.Filter.Where, true
		}
		if def.Filter.Where == nil {
			return otName, innerW, true
		}
		return otName, &objstore.Where{And: []objstore.Where{*innerW, *def.Filter.Where}}, true
	}
	return "", nil, false
}
