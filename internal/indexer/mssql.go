package indexer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// ParseMSSQLDriverConfig parses either URL form ("sqlserver://user:pass@host:1433?database=db")
// or ADO/ODBC form ("server=host;port=1433;user id=sa;password=...;database=db") using go-mssqldb's
// native pure-Go msdsn parser.
func ParseMSSQLDriverConfig(dsn string) (msdsn.Config, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return msdsn.Config{}, errors.New("empty mssql DSN")
	}
	cfg, err := msdsn.Parse(dsn)
	if err != nil {
		return msdsn.Config{}, fmt.Errorf("invalid mssql DSN: %w", err)
	}
	if strings.TrimSpace(cfg.Host) == "" {
		return msdsn.Config{}, errors.New("mssql DSN missing host")
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = sourceDialTimeout
	}
	return cfg, nil
}

// mssqlHostDialer adapts a tenant EgressStore dial function to go-mssqldb's HostDialer interface
// so DNS resolution and TCP dialing both stay inside the egress allowlist boundary.
type mssqlHostDialer struct {
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
	host string
}

func (d mssqlHostDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return d.dial(ctx, network, addr)
}

func (d mssqlHostDialer) HostName() string {
	return d.host
}

// MSSQLSource reads Microsoft SQL Server (2016+ / Azure SQL) tables over pure-Go TDS via
// database/sql and github.com/microsoft/go-mssqldb.
type MSSQLSource struct {
	DB *sql.DB
}

// NewMSSQLSource parses dsn and opens a pooled *sql.DB using go-mssqldb.
func NewMSSQLSource(dsn string) (*MSSQLSource, error) {
	cfg, err := ParseMSSQLDriverConfig(dsn)
	if err != nil {
		return nil, err
	}
	connector := mssql.NewConnectorConfig(cfg)
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(sourceConnLifetime)
	db.SetConnMaxIdleTime(sourceConnIdleTime)
	return &MSSQLSource{DB: db}, nil
}

// Close releases pooled SQL Server connections.
func (s *MSSQLSource) Close() error {
	if s == nil || s.DB == nil {
		return nil
	}
	return s.DB.Close()
}

func mssqlIdent(name string) string {
	return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
}

func mssqlTableIdent(name string) string {
	if s, t, ok := strings.Cut(name, "."); ok {
		if s == "public" {
			return mssqlIdent(t)
		}
		return mssqlIdent(s) + "." + mssqlIdent(t)
	}
	return mssqlIdent(name)
}

func mssqlSelectColumns(columns []column) []string {
	parts := make([]string, 0, len(columns)+1)
	for _, c := range columns {
		expr := mssqlIdent(c.col)
		switch c.base {
		case spec.TUUID:
			// Cast UNIQUEIDENTIFIER to canonical hyphenated text so TDS byte-order quirks never leak.
			expr = "CAST(" + expr + " AS NVARCHAR(64))"
		case spec.TDecimal:
			expr = "CAST(" + expr + " AS NVARCHAR(128))"
		}
		parts = append(parts, expr)
	}
	return parts
}

func mssqlSelectList(p *sourcePlan) string {
	parts := mssqlSelectColumns(p.columns)
	if p.tsCol != "" {
		parts = append(parts, mssqlIdent(p.tsCol))
	}
	return strings.Join(parts, ", ")
}

// Columns returns the column names present on the SQL Server source table.
func (s *MSSQLSource) Columns(ctx context.Context, p *sourcePlan) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf("SELECT TOP (0) * FROM %s", mssqlTableIdent(p.table)))
	if err != nil {
		return nil, fmt.Errorf("mssql read %s: %w", p.table, err)
	}
	defer rows.Close()
	return rows.Columns()
}

// ReadChanges reads SQL Server rows modified after (afterTS, afterPK) in timestamp order.
func (s *MSSQLSource) ReadChanges(ctx context.Context, p *sourcePlan, afterTS *time.Time, afterPK string, limit int) ([]objstore.SourceRow, error) {
	ts, pk := mssqlIdent(p.tsCol), mssqlIdent(p.pkCol)
	var (
		q    string
		args []any
	)
	if afterTS != nil {
		tsUTC := afterTS.UTC()
		// The same rows as "ts > @p2 OR (ts = @p2 AND pk > @p3)", with a comparison that bounds the index scan by itself;
		// SQL Server has no row comparison. The driver sends @p2 as DATETIMEOFFSET, whatever type the column has, and a
		// cached plan then scans the whole table. RECOMPILE plans each batch for its own cursor.
		q = fmt.Sprintf(
			"SELECT TOP (@p1) %s FROM %s WHERE %s IS NOT NULL AND %s >= @p2 AND (%s > @p2 OR CAST(%s AS NVARCHAR(4000)) > @p3) ORDER BY %s ASC, CAST(%s AS NVARCHAR(4000)) ASC OPTION (RECOMPILE)",
			mssqlSelectList(p), mssqlTableIdent(p.table), ts, ts, ts, pk, ts, pk,
		)
		args = []any{limit, tsUTC, afterPK}
	} else {
		q = fmt.Sprintf(
			"SELECT TOP (@p1) %s FROM %s WHERE %s IS NOT NULL ORDER BY %s ASC, CAST(%s AS NVARCHAR(4000)) ASC",
			mssqlSelectList(p), mssqlTableIdent(p.table), ts, ts, pk,
		)
		args = []any{limit}
	}
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("mssql read %s: %w", p.table, err)
	}
	defer rows.Close()
	return scanMSSQLPlanRows(p, rows)
}

// ReadPage reads one page of a full snapshot from SQL Server in the order of the primary-key column, which its index
// gives.
func (s *MSSQLSource) ReadPage(ctx context.Context, p *sourcePlan, afterPK string, limit int) ([]objstore.SourceRow, error) {
	pk := mssqlIdent(p.pkCol)
	where, args := fmt.Sprintf("CAST(%s AS NVARCHAR(4000)) <> N''", pk), []any{limit}
	if afterPK != "" {
		after, err := s.asColumn(ctx, p, "@p2")
		if err != nil {
			return nil, err
		}
		where, args = pk+" > "+after, []any{limit, afterPK}
	}
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf("SELECT TOP (@p1) %s FROM %s WHERE %s ORDER BY %s ASC",
		mssqlSelectList(p), mssqlTableIdent(p.table), where, pk), args...)
	if err != nil {
		return nil, fmt.Errorf("mssql read %s: %w", p.table, err)
	}
	defer rows.Close()
	return scanMSSQLPlanRows(p, rows)
}

func (s *MSSQLSource) pagesInKeyOrder() {}

var (
	reMSSQLType      = regexp.MustCompile(`^[a-z0-9_]+( ?\([a-z0-9, ]+\))?$`)
	reMSSQLCollation = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
)

// asColumn returns the SQL expression that gives a text parameter the type and the collation of the primary-key column.
// Without it SQL Server compares a VARCHAR column as NVARCHAR, whose order can differ from that of the index.
func (s *MSSQLSource) asColumn(ctx context.Context, p *sourcePlan, param string) (string, error) {
	var typ string
	var collation sql.NullString
	if err := s.DB.QueryRowContext(ctx, "SELECT system_type_name, collation_name FROM sys.dm_exec_describe_first_result_set(@p1, NULL, 0)",
		fmt.Sprintf("SELECT %s FROM %s", mssqlIdent(p.pkCol), mssqlTableIdent(p.table))).Scan(&typ, &collation); err != nil {
		return "", fmt.Errorf("mssql read the type of %s.%s: %w", p.table, p.pkCol, err)
	}
	if !reMSSQLType.MatchString(typ) || collation.Valid && !reMSSQLCollation.MatchString(collation.String) {
		return "", fmt.Errorf("mssql read %s: primary-key column %s has the unsupported type %q %q", p.table, p.pkCol, typ, collation.String)
	}
	if collation.Valid {
		param += " COLLATE " + collation.String
	}
	return "CAST(" + param + " AS " + typ + ")", nil
}

// ReadLinks reads every row of a SQL Server join table that names both ends of a link.
func (s *MSSQLSource) ReadLinks(ctx context.Context, p *linkPlan) ([]objstore.LinkRow, error) {
	fc, tc := mssqlIdent(p.FromColumn), mssqlIdent(p.ToColumn)
	cols := append([]string{"CAST(" + fc + " AS NVARCHAR(4000))", "CAST(" + tc + " AS NVARCHAR(4000))"}, mssqlSelectColumns(p.columns)...)
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s IS NOT NULL AND %s IS NOT NULL",
		strings.Join(cols, ", "), mssqlTableIdent(p.Table), fc, tc))
	if err != nil {
		return nil, fmt.Errorf("mssql read %s: %w", p.Table, err)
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
			return nil, fmt.Errorf("mssql scan %s: %w", p.Table, err)
		}
		for i, c := range p.columns {
			vals[i] = mssqlCellToValue(c.base, vals[i])
		}
		r, err := p.row(f, t, vals)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanMSSQLPlanRows(p *sourcePlan, rows *sql.Rows) ([]objstore.SourceRow, error) {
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
			tv, err := normalize(spec.TTimestamp, mssqlCellToValue(spec.TTimestamp, raw[len(p.columns)]))
			if err != nil {
				return nil, fmt.Errorf("column %s: %w", p.tsCol, err)
			}
			r.TS = tv.(time.Time)
		}
		for i, c := range p.columns {
			cell := mssqlCellToValue(c.base, raw[i])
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

func mssqlCellToValue(base spec.BaseType, v any) any {
	if v == nil {
		return nil
	}
	if b, ok := v.([]byte); ok {
		s := string(b)
		if base == spec.TBoolean {
			switch s {
			case "1", "true", "TRUE", "\x01":
				return true
			case "0", "false", "FALSE", "\x00":
				return false
			}
		}
		return s
	}
	if base == spec.TBoolean {
		if n, ok := v.(int64); ok {
			return n != 0
		}
	}
	return v
}
