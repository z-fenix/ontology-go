// Package indexer syncs datasource rows into the materialized object tables (Spec §5).
//
// Two modes share one merge path (objstore.UpsertFromSource):
//   - incremental: rows whose timestamp column passed the stored cursor are read in pages.
//   - full snapshot: every row is read; objects missing from the source are soft-deleted.
//     Object types without a timestampColumn are always synced this way.
//
// Debezium change events (debezium.go) map onto the same merge, so a Kafka consumer can be
// added without touching the merge or cursor logic.
package indexer

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// Querier is the read side of a PostgreSQL source database (satisfied by *pgxpool.Pool).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// RowSource is a dialect-neutral tabular datasource reader (implemented by PostgresSource,
// MySQLSource, and ParquetSource).
type RowSource interface {
	ReadChanges(ctx context.Context, p *sourcePlan, afterTS *time.Time, afterPK string, limit int) ([]objstore.SourceRow, error)
	ReadPage(ctx context.Context, p *sourcePlan, afterPK string, limit int) ([]objstore.SourceRow, error)
	// ReadLinks reads every row of a join table that names both ends of a link.
	ReadLinks(ctx context.Context, p *linkPlan) ([]objstore.LinkRow, error)
}

// keyOrderedSource marks a RowSource whose pages follow the order of the primary-key column in the source. The pages of
// every other source follow the key as text.
type keyOrderedSource interface{ pagesInKeyOrder() }

// PostgresSource adapts a pgx Querier to RowSource and optionally carries the raw DSN / custom
// dialer so logical replication WAL CDC can open a dedicated replication protocol connection.
// Store *PostgresSource in RowSource maps/interfaces so interface equality remains comparable
// even though Dial is a function field.
type PostgresSource struct {
	Q    Querier
	DSN  string
	Dial pgconn.DialFunc
}

func asPostgresSource(q RowSource) (PostgresSource, bool) {
	switch s := q.(type) {
	case *PostgresSource:
		if s == nil {
			return PostgresSource{}, false
		}
		return *s, true
	case PostgresSource:
		return s, true
	default:
		return PostgresSource{}, false
	}
}

func (s PostgresSource) ReadChanges(ctx context.Context, p *sourcePlan, afterTS *time.Time, afterPK string, limit int) ([]objstore.SourceRow, error) {
	return ReadChanges(ctx, s.Q, p, afterTS, afterPK, limit)
}

func (s PostgresSource) ReadPage(ctx context.Context, p *sourcePlan, afterPK string, limit int) ([]objstore.SourceRow, error) {
	return ReadPage(ctx, s.Q, p, afterPK, limit)
}

func (s PostgresSource) ReadLinks(ctx context.Context, p *linkPlan) ([]objstore.LinkRow, error) {
	return ReadLinks(ctx, s.Q, p)
}

// Columns returns the names of the columns that the table or query of an object type has.
func (s PostgresSource) Columns(ctx context.Context, p *sourcePlan) ([]string, error) {
	rows, err := s.Q.Query(ctx, fmt.Sprintf(`SELECT * FROM %s WHERE false`, p.fromClause()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for _, fd := range rows.FieldDescriptions() {
		out = append(out, fd.Name)
	}
	rows.Close()
	return out, rows.Err()
}

func ident(parts ...string) string { return pgx.Identifier(parts).Sanitize() }

func tableIdent(name string) string {
	if s, t, ok := strings.Cut(name, "."); ok {
		return ident(s, t)
	}
	return ident(name)
}

// column maps one property to its source column.
type column struct {
	prop string
	col  string
	base spec.BaseType
}

// sourcePlan is what the indexer reads for one datasource binding of an object type.
type sourcePlan struct {
	ot           *spec.ObjectType
	ds           *spec.Datasource
	sourceID     string
	table        string
	transformSQL string
	driftPolicy  string
	pkCol        string
	tsCol        string
	columns      []column
}

func planFor(ot *spec.ObjectType) (*sourcePlan, error) {
	dss := ot.EffectiveDatasources()
	if len(dss) == 0 {
		return nil, fmt.Errorf("object type %s has no datasource", ot.APIName)
	}
	return planForDatasource(ot, dss[0], 0)
}

func planForDatasource(ot *spec.ObjectType, ds *spec.Datasource, idx int) (*sourcePlan, error) {
	if ds == nil {
		return nil, fmt.Errorf("object type %s has no datasource", ot.APIName)
	}
	transform := strings.TrimSpace(ds.TransformSQL)
	if transform != "" {
		if err := spec.ValidateReadOnlyTransformSQL(transform); err != nil {
			return nil, fmt.Errorf("object type %s: %w", ot.APIName, err)
		}
		transform = strings.TrimSuffix(transform, ";")
	}
	driftPolicy := strings.ToUpper(strings.TrimSpace(ds.SchemaDriftPolicy))
	if driftPolicy == "" {
		driftPolicy = "WARN"
	}
	sourceID := ""
	if ot.IsMultiDatasource() {
		sourceID = ds.EffectiveID(idx)
	}
	p := &sourcePlan{
		ot:           ot,
		ds:           ds,
		sourceID:     sourceID,
		table:        ds.Table,
		transformSQL: transform,
		driftPolicy:  driftPolicy,
		tsCol:        ds.TimestampColumn,
	}
	for _, name := range ot.PropertyOrder {
		prop := ot.Properties[name]
		if prop.Type.Base == spec.TVector || prop.DerivedFrom != "" || prop.IsDerived() {
			continue // derived values are computed, not read from the source
		}
		col, ok := ds.ContributesProperty(ot, name)
		if !ok {
			continue
		}
		p.columns = append(p.columns, column{prop: name, col: col, base: prop.Type.Base})
		if name == ot.PrimaryKey {
			p.pkCol = col
		}
	}
	if p.pkCol == "" {
		return nil, fmt.Errorf("object type %s: primary key %q has no source column", ot.APIName, ot.PrimaryKey)
	}
	return p, nil
}

// fileColumns names the columns that are read from the files of the datasource.
func (p *sourcePlan) fileColumns() []string {
	out := make([]string, 0, len(p.columns)+1)
	for _, c := range p.columns {
		out = append(out, c.col)
	}
	if p.tsCol != "" {
		out = append(out, p.tsCol)
	}
	return out
}

func (p *sourcePlan) fromClause() string {
	if p.transformSQL != "" {
		return "(" + p.transformSQL + ") AS _onto_transform"
	}
	return tableIdent(p.table)
}

// selectList casts numeric and date-like columns to text so values reach objstore in the
// representation its encoder expects, independent of pgx's type mapping.
func (p *sourcePlan) selectList() string {
	parts := selectColumns(p.columns)
	if p.tsCol != "" {
		parts = append(parts, ident(p.tsCol))
	}
	return strings.Join(parts, ", ")
}

func selectColumns(columns []column) []string {
	parts := make([]string, 0, len(columns)+1)
	for _, c := range columns {
		expr := ident(c.col)
		switch c.base {
		case spec.TUUID, spec.TDecimal, spec.TDate:
			expr += "::text"
		case spec.TInteger, spec.TLong:
			expr += "::bigint"
		case spec.TDouble:
			expr += "::double precision"
		case spec.TGeoPoint, spec.TGeoShape, spec.TArray, spec.TStruct, spec.TTimeSeries:
			expr = "to_jsonb(" + expr + ")::text"
		}
		parts = append(parts, expr)
	}
	return parts
}

func (p *sourcePlan) scan(rows pgx.Rows) (objstore.SourceRow, error) {
	vals := make([]any, len(p.columns))
	dest := make([]any, 0, len(p.columns)+1)
	for i := range vals {
		dest = append(dest, &vals[i])
	}
	var ts *time.Time
	if p.tsCol != "" {
		dest = append(dest, &ts)
	}
	if err := rows.Scan(dest...); err != nil {
		return objstore.SourceRow{}, err
	}
	r := objstore.SourceRow{Props: make(map[string]any, len(p.columns)), TS: time.Now().UTC()}
	if ts != nil {
		r.TS = ts.UTC()
	}
	for i, c := range p.columns {
		v, err := normalize(c.base, vals[i])
		if err != nil {
			return r, fmt.Errorf("column %s: %w", c.col, err)
		}
		r.Props[c.prop] = v
		if c.prop == p.ot.PrimaryKey {
			r.PK = fmt.Sprint(v)
		}
	}
	return r, nil
}

// ReadChanges reads rows changed after (afterTS, afterPK) in timestamp order, at most limit.
func ReadChanges(ctx context.Context, q Querier, p *sourcePlan, afterTS *time.Time, afterPK string, limit int) ([]objstore.SourceRow, error) {
	ts, pk := ident(p.tsCol), ident(p.pkCol)
	where, args := "TRUE", []any{}
	if afterTS != nil {
		// A row comparison bounds the index scan in every plan. Written as "ts > $1 OR (ts = $1 AND pk > $2)", the
		// generic plan of the prepared statement reads the whole index for each batch.
		where = fmt.Sprintf("(%s, %s::text) > ($1, $2)", ts, pk)
		args = append(args, *afterTS, afterPK)
	}
	sql := fmt.Sprintf(`SELECT %s FROM %s WHERE %s IS NOT NULL AND %s ORDER BY %s, %s::text LIMIT %d`,
		p.selectList(), p.fromClause(), ts, where, ts, pk, limit)
	return collect(ctx, q, p, sql, args...)
}

// ReadPage reads one page of a full snapshot in primary-key order.
func ReadPage(ctx context.Context, q Querier, p *sourcePlan, afterPK string, limit int) ([]objstore.SourceRow, error) {
	pk := ident(p.pkCol)
	sql := fmt.Sprintf(`SELECT %s FROM %s WHERE %s::text > $1 ORDER BY %s::text LIMIT %d`,
		p.selectList(), p.fromClause(), pk, pk, limit)
	return collect(ctx, q, p, sql, afterPK)
}

func collect(ctx context.Context, q Querier, p *sourcePlan, sql string, args ...any) ([]objstore.SourceRow, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", p.table, err)
	}
	defer rows.Close()
	var out []objstore.SourceRow
	for rows.Next() {
		r, err := p.scan(rows)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p.table, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// linkPlan is what the indexer reads for one many-to-many link: both ends, and the edge properties that the join
// table's columnMapping names.
type linkPlan struct {
	*spec.JoinTable
	columns []column
}

func linkPlanFor(lt *spec.LinkType) *linkPlan {
	p := &linkPlan{JoinTable: lt.JoinTable}
	for _, name := range lt.PropertyOrder {
		prop := lt.Properties[name]
		if col := lt.JoinTable.ColumnMapping[name]; col != "" && objstore.Stored(prop) {
			p.columns = append(p.columns, column{prop: name, col: col, base: prop.Type.Base})
		}
	}
	return p
}

func (p *linkPlan) row(from, to string, vals []any) (objstore.LinkRow, error) {
	r := objstore.LinkRow{From: from, To: to}
	if len(p.columns) > 0 {
		r.Props = make(map[string]any, len(p.columns))
	}
	for i, c := range p.columns {
		v, err := normalize(c.base, vals[i])
		if err != nil {
			return r, fmt.Errorf("read %s: column %s of %s -> %s: %w", p.Table, c.col, from, to, err)
		}
		r.Props[c.prop] = v
	}
	return r, nil
}

// ReadLinks reads every row of a PostgreSQL join table that names both ends of a link.
func ReadLinks(ctx context.Context, q Querier, p *linkPlan) ([]objstore.LinkRow, error) {
	from, to := ident(p.FromColumn), ident(p.ToColumn)
	cols := append([]string{from + "::text", to + "::text"}, selectColumns(p.columns)...)
	rows, err := q.Query(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE %s IS NOT NULL AND %s IS NOT NULL`,
		strings.Join(cols, ", "), tableIdent(p.Table), from, to))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", p.Table, err)
	}
	defer rows.Close()
	var out []objstore.LinkRow
	for rows.Next() {
		var f, t string
		vals := make([]any, len(p.columns))
		dest := []any{&f, &t}
		for i := range vals {
			dest = append(dest, &vals[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("read %s: %w", p.Table, err)
		}
		r, err := p.row(f, t, vals)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", p.Table, err)
	}
	return out, nil
}
