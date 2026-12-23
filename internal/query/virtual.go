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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

// VirtualTableExecutor serves zero-copy read-only queries (Get, Search, Aggregate) against
// external PostgreSQL, MySQL, and REST JSON datasources declared with `datasource.mode: VIRTUAL`.
type VirtualTableExecutor struct {
	Secrets    webhook.SecretProvider
	HTTPClient *http.Client
	// Egress decides which databases a dsnRef may point at; nil refuses all of them.
	Egress *secrets.EgressStore
	// DefaultPG serves connectors the operator points at the platform database (ONTO_DB_DSN).
	DefaultPG *pgxpool.Pool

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
	if b.dialect == dialectPG {
		return k.col + "::text"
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
// with an index: PostgreSQL takes them as the greatest values, MySQL as the smallest.
func virtualRanges(dialect sqlDialect, q objstore.SearchQuery) []objstore.KeyRange {
	return q.After.Ranges(false, func(i int) bool {
		return strings.EqualFold(q.OrderBy[i].Direction, "DESC") == (dialect == dialectPG)
	})
}

func virtualLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	return limit
}

// buildVirtualSearchSQL reads at most rows of the objects in the range r. The sort values follow the properties, as text.
func buildVirtualSearchSQL(dialect sqlDialect, types mysqlTypes, ot *spec.ObjectType, q objstore.SearchQuery, r objstore.KeyRange, rows int) (string, []any, []*spec.Property, error) {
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
	sb.WriteString(virtualTableAlias + "." + pk.col + " ASC LIMIT " + b.arg(rows))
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
			conds = append(conds, "("+c+")")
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
	return searchVirtualRanges(dialectPG, nil, ont, ot, tenant.OrgFrom(ctx), q, func(sqlStr string, args []any, columns int, row func([]any)) error {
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
	limit := virtualLimit(q.Limit)
	var out []*objstore.Object
	for _, r := range virtualRanges(dialect, q) {
		sqlStr, args, props, err := buildVirtualSearchSQL(dialect, types, ot, q, r, limit+1-len(out))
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
	types, err := sortColumnTypes(ctx, db, ot, q.OrderBy)
	if err != nil {
		return nil, false, err
	}
	return searchVirtualRanges(dialectMySQL, types, ont, ot, tenant.OrgFrom(ctx), q, func(sqlStr string, args []any, columns int, row func([]any)) error {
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
	}
	return v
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
