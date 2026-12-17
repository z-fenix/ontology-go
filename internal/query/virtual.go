package query

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

// VirtualTableExecutor serves zero-copy read-only queries (Get, Search, Aggregate) against
// external PostgreSQL, MySQL, and REST JSON datasources declared with `datasource.mode: VIRTUAL`.
type VirtualTableExecutor struct {
	Secrets    webhook.SecretProvider
	HTTPClient *http.Client
	DefaultPG  *pgxpool.Pool

	mu         sync.Mutex
	pgPools    map[string]*pgxpool.Pool
	mysqlPools map[string]*sql.DB
}

// NewVirtualTableExecutor constructs a pooled zero-copy federated virtual table executor.
func NewVirtualTableExecutor(secrets webhook.SecretProvider, defaultPG *pgxpool.Pool) *VirtualTableExecutor {
	return &VirtualTableExecutor{
		Secrets:    secrets,
		HTTPClient: &http.Client{Timeout: 20 * time.Second},
		DefaultPG:  defaultPG,
		pgPools:    map[string]*pgxpool.Pool{},
		mysqlPools: map[string]*sql.DB{},
	}
}

// Close releases cached external PostgreSQL and MySQL pools.
func (v *VirtualTableExecutor) Close() {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for k, p := range v.pgPools {
		if p != nil && p != v.DefaultPG {
			p.Close()
		}
		delete(v.pgPools, k)
	}
	for k, db := range v.mysqlPools {
		if db != nil {
			_ = db.Close()
		}
		delete(v.mysqlPools, k)
	}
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

func (v *VirtualTableExecutor) resolveDSN(ctx context.Context, connName string, conn spec.Connector) (string, error) {
	envKey := "ONTO_SOURCE_" + strings.ToUpper(strings.ReplaceAll(connName, "-", "_")) + "_DSN"
	if dsn := strings.TrimSpace(os.Getenv(envKey)); dsn != "" {
		return dsn, nil
	}
	if conn.DSNRef != "" && v.Secrets != nil {
		if s, err := v.Secrets.Secret(ctx, conn.DSNRef); err == nil && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s), nil
		}
	}
	if strings.EqualFold(conn.Kind, "postgres") {
		if dsn := strings.TrimSpace(os.Getenv("ONTO_DB_DSN")); dsn != "" {
			return dsn, nil
		}
	}
	return "", fmt.Errorf("missing credentials for virtual connector %q (set %s or %s)", connName, envKey, conn.DSNRef)
}

func (v *VirtualTableExecutor) pgPool(ctx context.Context, connName string, conn spec.Connector) (*pgxpool.Pool, error) {
	dsn, err := v.resolveDSN(ctx, connName, conn)
	if err != nil {
		if v.DefaultPG != nil {
			return v.DefaultPG, nil
		}
		return nil, apperr.New(http.StatusServiceUnavailable, "VIRTUAL_CONNECTOR_UNAVAILABLE", "%v", err)
	}
	if v.DefaultPG != nil && strings.TrimSpace(os.Getenv("ONTO_DB_DSN")) == dsn {
		return v.DefaultPG, nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if p, ok := v.pgPools[dsn]; ok {
		return p, nil
	}
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "VIRTUAL_CONNECTOR_UNAVAILABLE", "connect postgres connector %q: %v", connName, err)
	}
	v.pgPools[dsn] = p
	return p, nil
}

func (v *VirtualTableExecutor) mysqlDB(ctx context.Context, connName string, conn spec.Connector) (*sql.DB, error) {
	dsn, err := v.resolveDSN(ctx, connName, conn)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "VIRTUAL_CONNECTOR_UNAVAILABLE", "%v", err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if db, ok := v.mysqlPools[dsn]; ok {
		return db, nil
	}
	cfg, err := indexer.ParseMySQLDriverConfig(dsn)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "VIRTUAL_CONNECTOR_UNAVAILABLE", "parse mysql connector %q: %v", connName, err)
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "VIRTUAL_CONNECTOR_UNAVAILABLE", "open mysql connector %q: %v", connName, err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(5 * time.Minute)
	v.mysqlPools[dsn] = db
	return db, nil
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

// Search pushes filters, sorting, and pagination directly down to the virtual external datasource.
func (v *VirtualTableExecutor) Search(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	cname, conn, err := v.connectorFor(ont, ot)
	if err != nil {
		return nil, false, err
	}
	switch strings.ToLower(strings.TrimSpace(conn.Kind)) {
	case "postgres":
		return v.searchPG(ctx, ont, ot, cname, conn, q)
	case "mysql":
		return v.searchMySQL(ctx, ont, ot, cname, conn, q)
	case "rest":
		return v.searchREST(ctx, ont, ot, cname, conn, q)
	default:
		return nil, false, apperr.New(http.StatusNotImplemented, "VIRTUAL_CONNECTOR_UNSUPPORTED",
			"virtual table connector kind %q is not supported", conn.Kind)
	}
}

// Aggregate pushes groupBy + count/sum/avg/min/max down to external PG/MySQL or computes over REST JSON.
func (v *VirtualTableExecutor) Aggregate(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	cname, conn, err := v.connectorFor(ont, ot)
	if err != nil {
		return nil, false, err
	}
	switch strings.ToLower(strings.TrimSpace(conn.Kind)) {
	case "postgres":
		return v.aggregatePG(ctx, ont, ot, cname, conn, q)
	case "mysql":
		return v.aggregateMySQL(ctx, ont, ot, cname, conn, q)
	case "rest":
		return v.aggregateREST(ctx, ont, ot, cname, conn, q)
	default:
		return nil, false, apperr.New(http.StatusNotImplemented, "VIRTUAL_CONNECTOR_UNSUPPORTED",
			"virtual table connector kind %q is not supported", conn.Kind)
	}
}

// ---------- SQL Virtual Query Builder (PostgreSQL & MySQL) ----------

type sqlDialect int

const (
	dialectPG sqlDialect = iota
	dialectMySQL
)

type virtualSQLBuilder struct {
	dialect sqlDialect
	ot      *spec.ObjectType
	args    []any
}

func (b *virtualSQLBuilder) ident(name string) string {
	if b.dialect == dialectMySQL {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return pgx.Identifier{name}.Sanitize()
}

func (b *virtualSQLBuilder) tableIdent(name string) string {
	if s, t, ok := strings.Cut(name, "."); ok {
		if b.dialect == dialectMySQL {
			if s == "public" {
				return b.ident(t)
			}
			return b.ident(s) + "." + b.ident(t)
		}
		return pgx.Identifier{s, t}.Sanitize()
	}
	return b.ident(name)
}

func (b *virtualSQLBuilder) arg(val any) string {
	b.args = append(b.args, val)
	if b.dialect == dialectMySQL {
		return "?"
	}
	return fmt.Sprintf("$%d", len(b.args))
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
		if b.dialect == dialectPG {
			return fmt.Sprintf("CAST(%s AS TEXT) ILIKE %s", col, b.arg(pat)), nil
		}
		return fmt.Sprintf("LOWER(CAST(%s AS CHAR)) LIKE LOWER(%s)", col, b.arg(pat)), nil
	case w.StartsWith != nil:
		col, _, err := b.propCol(w.StartsWith.Field)
		if err != nil {
			return "", err
		}
		pat := fmt.Sprint(w.StartsWith.Value) + "%"
		if b.dialect == dialectPG {
			return fmt.Sprintf("CAST(%s AS TEXT) ILIKE %s", col, b.arg(pat)), nil
		}
		return fmt.Sprintf("LOWER(CAST(%s AS CHAR)) LIKE LOWER(%s)", col, b.arg(pat)), nil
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

func buildVirtualSearchSQL(dialect sqlDialect, ot *spec.ObjectType, q objstore.SearchQuery) (string, []any, []*spec.Property, error) {
	b := &virtualSQLBuilder{dialect: dialect, ot: ot}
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
			conds = append(conds, c)
		}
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
			if dialect == dialectPG {
				conds = append(conds, fmt.Sprintf("CAST(%s AS TEXT) IN (%s)", pkCol, strings.Join(ph, ", ")))
			} else {
				conds = append(conds, fmt.Sprintf("%s IN (%s)", pkCol, strings.Join(ph, ", ")))
			}
		}
	}

	var sb strings.Builder
	sb.WriteString("SELECT ")
	sb.WriteString(strings.Join(selectCols, ", "))
	sb.WriteString(" FROM ")
	sb.WriteString(b.tableIdent(ot.Datasource.Table))
	if len(conds) > 0 {
		sb.WriteString(" WHERE ")
		sb.WriteString(strings.Join(conds, " AND "))
	}
	if len(q.OrderBy) > 0 {
		parts := make([]string, 0, len(q.OrderBy))
		for _, ob := range q.OrderBy {
			col, _, err := b.propCol(ob.Field)
			if err != nil {
				return "", nil, nil, err
			}
			dir := "ASC"
			if strings.EqualFold(string(ob.Direction), "DESC") {
				dir = "DESC"
			}
			parts = append(parts, col+" "+dir)
		}
		sb.WriteString(" ORDER BY ")
		sb.WriteString(strings.Join(parts, ", "))
	} else if pkCol, _, err := b.propCol(ot.PrimaryKey); err == nil {
		sb.WriteString(" ORDER BY " + pkCol + " ASC")
	}

	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	sb.WriteString(" LIMIT ")
	sb.WriteString(b.arg(limit + 1))
	if q.Offset > 0 {
		sb.WriteString(" OFFSET ")
		sb.WriteString(b.arg(q.Offset))
	}
	return sb.String(), b.args, props, nil
}

func buildVirtualAggregateSQL(dialect sqlDialect, ot *spec.ObjectType, q objstore.AggQuery) (string, []any, error) {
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
			conds = append(conds, c)
		}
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
	sb.WriteString(" LIMIT ")
	sb.WriteString(b.arg(limit + 1))
	return sb.String(), b.args, nil
}

func (v *VirtualTableExecutor) searchPG(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.SearchQuery) ([]*objstore.Object, bool, error) {
	pool, err := v.pgPool(ctx, cname, conn)
	if err != nil {
		return nil, false, err
	}
	sqlStr, args, props, err := buildVirtualSearchSQL(dialectPG, ot, q)
	if err != nil {
		return nil, false, err
	}
	rows, err := pool.Query(ctx, sqlStr, args...)
	if err != nil {
		return nil, false, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "postgres virtual query on %s: %v", ot.APIName, err)
	}
	defer rows.Close()
	orgID := tenant.OrgFrom(ctx)
	var out []*objstore.Object
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, false, err
		}
		obj := virtualRowToObject(ont, ot, orgID, props, vals)
		out = append(out, obj)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, nil
}

func (v *VirtualTableExecutor) aggregatePG(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	pool, err := v.pgPool(ctx, cname, conn)
	if err != nil {
		return nil, false, err
	}
	sqlStr, args, err := buildVirtualAggregateSQL(dialectPG, ot, q)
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
	sqlStr, args, props, err := buildVirtualSearchSQL(dialectMySQL, ot, q)
	if err != nil {
		return nil, false, err
	}
	rows, err := db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, false, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "mysql virtual query on %s: %v", ot.APIName, err)
	}
	defer rows.Close()
	orgID := tenant.OrgFrom(ctx)
	var out []*objstore.Object
	for rows.Next() {
		rawVals := make([]any, len(props))
		ptrs := make([]any, len(props))
		for i := range rawVals {
			ptrs[i] = &rawVals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, false, err
		}
		out = append(out, virtualRowToObject(ont, ot, orgID, props, rawVals))
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	return out, more, nil
}

func (v *VirtualTableExecutor) aggregateMySQL(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, q objstore.AggQuery) ([]objstore.AggRow, bool, error) {
	db, err := v.mysqlDB(ctx, cname, conn)
	if err != nil {
		return nil, false, err
	}
	sqlStr, args, err := buildVirtualAggregateSQL(dialectMySQL, ot, q)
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

// ---------- REST JSON Virtual Table Federation ----------

func (v *VirtualTableExecutor) fetchRESTRecords(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType, cname string, conn spec.Connector, w *objstore.Where) ([]*objstore.Object, error) {
	base := strings.TrimSpace(conn.BaseURL)
	if envURL := strings.TrimSpace(os.Getenv("ONTO_SOURCE_" + strings.ToUpper(strings.ReplaceAll(cname, "-", "_")) + "_URL")); envURL != "" {
		base = envURL
	}
	if base == "" {
		return nil, apperr.New(http.StatusServiceUnavailable, "VIRTUAL_CONNECTOR_UNAVAILABLE", "rest connector %q has no baseUrl", cname)
	}
	pathSuffix := ot.Datasource.Endpoint
	if pathSuffix == "" {
		pathSuffix = ot.Datasource.Table
	}
	fullURL := strings.TrimRight(base, "/") + "/" + strings.TrimLeft(pathSuffix, "/")
	parsedURL, err := url.Parse(fullURL)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "invalid rest connector URL %q: %v", fullURL, err)
	}
	// Push down simple top-level equality predicates as query parameters when present.
	if w != nil && w.Eq != nil {
		qp := parsedURL.Query()
		qp.Set(w.Eq.Field, fmt.Sprint(w.Eq.Value))
		parsedURL.RawQuery = qp.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	for k, val := range conn.Headers {
		req.Header.Set(k, val)
	}
	if conn.AuthSecretRef != "" && v.Secrets != nil {
		if tok, serr := v.Secrets.Secret(ctx, conn.AuthSecretRef); serr == nil && strings.TrimSpace(tok) != "" {
			if strings.Contains(tok, " ") {
				req.Header.Set("Authorization", tok)
			} else {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
		}
	}
	client := v.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "rest virtual fetch %s: %v", parsedURL.String(), err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 400 {
		return nil, apperr.New(http.StatusBadGateway, "VIRTUAL_QUERY_FAILED", "rest virtual endpoint %s returned %d", parsedURL.String(), resp.StatusCode)
	}

	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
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
			ok, err := objstore.EvalWhere(ot, o.Props, q.Where)
			if err != nil {
				return nil, false, err
			}
			if !ok {
				continue
			}
		}
		filtered = append(filtered, o)
	}
	sortVirtualObjects(filtered, ot, q.OrderBy)
	if q.Offset >= len(filtered) {
		return []*objstore.Object{}, false, nil
	}
	filtered = filtered[q.Offset:]
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	more := len(filtered) > limit
	if more {
		filtered = filtered[:limit]
	}
	return filtered, more, nil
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
		if f, ok := parseNumberAny(v); ok {
			return int64(f)
		}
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

func sortVirtualObjects(objs []*objstore.Object, ot *spec.ObjectType, orderBy []objstore.OrderBy) {
	if len(orderBy) == 0 {
		sort.Slice(objs, func(i, j int) bool { return objs[i].Ref.PK < objs[j].Ref.PK })
		return
	}
	sort.SliceStable(objs, func(i, j int) bool {
		for _, ob := range orderBy {
			a, b := objs[i].Props[ob.Field], objs[j].Props[ob.Field]
			cmp := compareVirtualVals(a, b)
			if cmp != 0 {
				if strings.EqualFold(string(ob.Direction), "DESC") {
					return cmp > 0
				}
				return cmp < 0
			}
		}
		return objs[i].Ref.PK < objs[j].Ref.PK
	})
}

func compareVirtualVals(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}
	if af, aok := parseNumberAny(a); aok {
		if bf, bok := parseNumberAny(b); bok {
			if af < bf {
				return -1
			}
			if af > bf {
				return 1
			}
			return 0
		}
	}
	as, bs := fmt.Sprint(a), fmt.Sprint(b)
	if as < bs {
		return -1
	}
	if as > bs {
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

func (a virtualStoreAdapter) Links(_ context.Context, _ *spec.CompiledOntology, _ objstore.ObjectRef, _ string, _ int) ([]*objstore.Object, error) {
	return []*objstore.Object{}, nil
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
	if def.Base != nil && def.Base.ObjectType != "" {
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
