package indexer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// ParseClickHouseOptions parses a ClickHouse DSN (clickhouse://, http://, https://) into
// pure-Go clickhouse-go/v2 Options with optional custom egress DialContext.
func ParseClickHouseOptions(dsn string, conn spec.Connector, dial pgconn.DialFunc) (*clickhouse.Options, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, errors.New("empty clickhouse DSN")
	}
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		// Fallback manual URL parsing for simple host:port/db URLs.
		u, uerr := url.Parse(dsn)
		if uerr != nil || u.Host == "" {
			return nil, fmt.Errorf("invalid clickhouse DSN: %w", err)
		}
		proto := clickhouse.Native
		if u.Scheme == "http" || u.Scheme == "https" {
			proto = clickhouse.HTTP
		}
		dbName := strings.Trim(u.Path, "/")
		if dbName == "" {
			dbName = strings.TrimSpace(conn.Database)
		}
		if dbName == "" {
			dbName = "default"
		}
		var user, pass string
		if u.User != nil {
			user = u.User.Username()
			pass, _ = u.User.Password()
		}
		opts = &clickhouse.Options{
			Addr:     []string{u.Host},
			Protocol: proto,
			Auth: clickhouse.Auth{
				Database: dbName,
				Username: user,
				Password: pass,
			},
			DialTimeout: sourceDialTimeout,
		}
	}
	if opts.Auth.Database == "" && strings.TrimSpace(conn.Database) != "" {
		opts.Auth.Database = strings.TrimSpace(conn.Database)
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = sourceDialTimeout
	}
	if dial != nil {
		opts.DialContext = func(ctx context.Context, addr string) (net.Conn, error) {
			return dial(ctx, "tcp", addr)
		}
	}
	return opts, nil
}

// ClickHouseSource reads ClickHouse tables over pure-Go native TCP or HTTP protocol using
// official github.com/ClickHouse/clickhouse-go/v2 (CGO_ENABLED=0).
type ClickHouseSource struct {
	DB *sql.DB
}

// OpenClickHouse opens a pooled *sql.DB backed by clickhouse-go/v2 with optional EgressStore dialing.
func OpenClickHouse(ctx context.Context, dsn string, conn spec.Connector, dial pgconn.DialFunc) (*ClickHouseSource, error) {
	opts, err := ParseClickHouseOptions(dsn, conn, dial)
	if err != nil {
		return nil, err
	}
	db := clickhouse.OpenDB(opts)
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(sourceConnLifetime)
	db.SetConnMaxIdleTime(sourceConnIdleTime)
	if dial != nil {
		if err := db.PingContext(ctx); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return &ClickHouseSource{DB: db}, nil
}

// Close releases pooled ClickHouse connections.
func (s *ClickHouseSource) Close() error {
	if s == nil || s.DB == nil {
		return nil
	}
	return s.DB.Close()
}

func chIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func chTableIdent(name string) string {
	if db, tbl, ok := strings.Cut(name, "."); ok {
		if db == "public" {
			return chIdent(tbl)
		}
		return chIdent(db) + "." + chIdent(tbl)
	}
	return chIdent(name)
}

func chSelectColumns(columns []column) []string {
	parts := make([]string, 0, len(columns)+1)
	for _, c := range columns {
		expr := chIdent(c.col)
		switch c.base {
		case spec.TUUID, spec.TDecimal, spec.TDate:
			expr = "toString(" + expr + ")"
		}
		parts = append(parts, expr)
	}
	return parts
}

func chSelectList(p *sourcePlan) string {
	parts := chSelectColumns(p.columns)
	if p.tsCol != "" {
		parts = append(parts, chIdent(p.tsCol))
	}
	return strings.Join(parts, ", ")
}

// Columns returns the column names of the ClickHouse source table.
func (s *ClickHouseSource) Columns(ctx context.Context, p *sourcePlan) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf("SELECT * FROM %s LIMIT 0", chTableIdent(p.table)))
	if err != nil {
		return nil, fmt.Errorf("clickhouse read %s: %w", p.table, err)
	}
	defer rows.Close()
	return rows.Columns()
}

// ReadChanges reads ClickHouse rows modified after (afterTS, afterPK) in watermark order.
func (s *ClickHouseSource) ReadChanges(ctx context.Context, p *sourcePlan, afterTS *time.Time, afterPK string, limit int) ([]objstore.SourceRow, error) {
	ts, pk := chIdent(p.tsCol), chIdent(p.pkCol)
	var (
		q    string
		args []any
	)
	if afterTS != nil {
		// The driver cuts a time.Time to whole seconds, which would read every row of that second again.
		const at = "toDateTime64(?, 9, 'UTC')"
		q = fmt.Sprintf(
			"SELECT %s FROM %s WHERE %s IS NOT NULL AND (%s > "+at+" OR (%s = "+at+" AND toString(%s) > ?)) ORDER BY %s ASC, toString(%s) ASC LIMIT %d",
			chSelectList(p), chTableIdent(p.table), ts, ts, ts, pk, ts, pk, limit,
		)
		tsStr := afterTS.UTC().Format("2006-01-02 15:04:05.000000000")
		args = []any{tsStr, tsStr, afterPK}
	} else {
		q = fmt.Sprintf(
			"SELECT %s FROM %s WHERE %s IS NOT NULL ORDER BY %s ASC, toString(%s) ASC LIMIT %d",
			chSelectList(p), chTableIdent(p.table), ts, ts, pk, limit,
		)
	}
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("clickhouse read %s: %w", p.table, err)
	}
	defer rows.Close()
	return scanClickHousePlanRows(p, rows)
}

// ReadPage reads one page of a full ClickHouse snapshot in primary-key order.
func (s *ClickHouseSource) ReadPage(ctx context.Context, p *sourcePlan, afterPK string, limit int) ([]objstore.SourceRow, error) {
	pk := chIdent(p.pkCol)
	q := fmt.Sprintf(
		"SELECT %s FROM %s WHERE toString(%s) > ? ORDER BY toString(%s) ASC LIMIT %d",
		chSelectList(p), chTableIdent(p.table), pk, pk, limit,
	)
	rows, err := s.DB.QueryContext(ctx, q, afterPK)
	if err != nil {
		return nil, fmt.Errorf("clickhouse read %s: %w", p.table, err)
	}
	defer rows.Close()
	return scanClickHousePlanRows(p, rows)
}

// ReadLinks reads every row of a ClickHouse join table naming both ends of a link.
func (s *ClickHouseSource) ReadLinks(ctx context.Context, p *linkPlan) ([]objstore.LinkRow, error) {
	fc, tc := chIdent(p.FromColumn), chIdent(p.ToColumn)
	cols := append([]string{"toString(" + fc + ")", "toString(" + tc + ")"}, chSelectColumns(p.columns)...)
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s IS NOT NULL AND %s IS NOT NULL",
		strings.Join(cols, ", "), chTableIdent(p.Table), fc, tc))
	if err != nil {
		return nil, fmt.Errorf("clickhouse read %s: %w", p.Table, err)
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
			return nil, fmt.Errorf("clickhouse scan %s: %w", p.Table, err)
		}
		for i, c := range p.columns {
			vals[i] = chCellToValue(c.base, vals[i])
		}
		r, err := p.row(f, t, vals)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanClickHousePlanRows(p *sourcePlan, rows *sql.Rows) ([]objstore.SourceRow, error) {
	wantCols := len(p.columns)
	if p.tsCol != "" {
		wantCols++
	}
	var out []objstore.SourceRow
	for rows.Next() {
		raw := make([]any, wantCols)
		dest := make([]any, wantCols)
		for i := range raw {
			dest[i] = &raw[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		r := objstore.SourceRow{Props: make(map[string]any, len(p.columns)), TS: time.Now().UTC()}
		if p.tsCol != "" && raw[len(p.columns)] != nil {
			tv, err := normalize(spec.TTimestamp, chCellToValue(spec.TTimestamp, raw[len(p.columns)]))
			if err != nil {
				return nil, fmt.Errorf("column %s: %w", p.tsCol, err)
			}
			r.TS = tv.(time.Time)
		}
		for i, c := range p.columns {
			cell := chCellToValue(c.base, raw[i])
			v, err := normalize(c.base, cell)
			if err != nil {
				return nil, fmt.Errorf("column %s: %w", c.col, err)
			}
			r.Props[c.prop] = v
			if c.prop == p.ot.PrimaryKey && v != nil {
				r.PK = fmt.Sprint(v)
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func chCellToValue(base spec.BaseType, v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case []byte:
		return string(x)
	case uint8:
		if base == spec.TBoolean {
			return x != 0
		}
		return int64(x)
	case uint16:
		return int64(x)
	case uint32:
		return int64(x)
	case uint64:
		if base == spec.TString {
			return strconv.FormatUint(x, 10)
		}
		return int64(x)
	case int8:
		return int64(x)
	case int16:
		return int64(x)
	case int32:
		return int64(x)
	case float32:
		return float64(x)
	default:
		return v
	}
}
