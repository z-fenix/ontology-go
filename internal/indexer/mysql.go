package indexer

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// ParseMySQLDriverConfig accepts either URL form ("mysql://user:pass@host:3306/db?tls=true")
// or Go driver DSN form ("user:pass@tcp(host:3306)/db?tls=false") and returns a normalized
// *mysql.Config with UTC time handling, NativePasswords enabled, and InterpolateParams enabled.
func ParseMySQLDriverConfig(dsn string) (*mysql.Config, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, errors.New("empty mysql DSN")
	}
	var cfg *mysql.Config
	if strings.HasPrefix(dsn, "mysql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return nil, fmt.Errorf("invalid mysql URL: %w", err)
		}
		cfg = mysql.NewConfig()
		cfg.Net = "tcp"
		cfg.Addr = u.Host
		if !strings.Contains(cfg.Addr, ":") {
			cfg.Addr += ":3306"
		}
		cfg.User = u.User.Username()
		if pass, ok := u.User.Password(); ok {
			cfg.Passwd = pass
		}
		cfg.DBName = strings.TrimPrefix(u.Path, "/")
		q := u.Query()
		if tlsVal := q.Get("tls"); tlsVal != "" {
			cfg.TLSConfig = tlsVal
		}
	} else {
		parsed, err := mysql.ParseDSN(dsn)
		if err != nil {
			return nil, fmt.Errorf("invalid mysql DSN: %w", err)
		}
		cfg = parsed
	}
	cfg.Loc = time.UTC
	cfg.ParseTime = true
	cfg.AllowNativePasswords = true
	cfg.InterpolateParams = true
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	if _, ok := cfg.Params["time_zone"]; !ok {
		cfg.Params["time_zone"] = "'+00:00'"
	}
	return cfg, nil
}

// MySQLSource reads MySQL 5.7+ / 8.0+ / TiDB / MariaDB tables using database/sql and go-sql-driver/mysql,
// and holds optional DSN/Dial/TLS fields so syncMode: mysql_binlog can open pure-Go GTID replication streams.
type MySQLSource struct {
	DB   *sql.DB
	DSN  string
	Dial pgconn.DialFunc
	TLS  *tls.Config
}

// NewMySQLSource parses dsn and opens a pooled *sql.DB using go-sql-driver/mysql.
func NewMySQLSource(dsn string) (*MySQLSource, error) {
	return NewMySQLSourceWithTLS(dsn, nil, nil)
}

// NewMySQLSourceWithTLS opens a pooled MySQLSource with optional egress dialer and mTLS config.
func NewMySQLSourceWithTLS(dsn string, dial pgconn.DialFunc, tlsCfg *tls.Config) (*MySQLSource, error) {
	db, err := OpenMySQLWithTLS(context.Background(), dsn, dial, tlsCfg)
	if err != nil {
		return nil, err
	}
	return &MySQLSource{DB: db, DSN: dsn, Dial: dial, TLS: tlsCfg}, nil
}

// Close releases pooled MySQL connections.
func (s *MySQLSource) Close() error {
	if s == nil || s.DB == nil {
		return nil
	}
	return s.DB.Close()
}

func mysqlIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func mysqlTableIdent(name string) string {
	if s, t, ok := strings.Cut(name, "."); ok {
		if s == "public" {
			return mysqlIdent(t)
		}
		return mysqlIdent(s) + "." + mysqlIdent(t)
	}
	return mysqlIdent(name)
}

func mysqlSelectList(p *sourcePlan) string {
	parts := make([]string, 0, len(p.columns)+1)
	for _, c := range p.columns {
		parts = append(parts, mysqlIdent(c.col))
	}
	if p.tsCol != "" {
		parts = append(parts, mysqlIdent(p.tsCol))
	}
	return strings.Join(parts, ", ")
}

// Columns returns the names of the columns that the table of an object type has.
func (s *MySQLSource) Columns(ctx context.Context, p *sourcePlan) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf("SELECT * FROM %s LIMIT 0", mysqlTableIdent(p.table)))
	if err != nil {
		return nil, fmt.Errorf("mysql read %s: %w", p.table, err)
	}
	defer rows.Close()
	return rows.Columns()
}

// ReadChanges reads MySQL rows modified after (afterTS, afterPK) in timestamp order.
func (s *MySQLSource) ReadChanges(ctx context.Context, p *sourcePlan, afterTS *time.Time, afterPK string, limit int) ([]objstore.SourceRow, error) {
	ts, pk := mysqlIdent(p.tsCol), mysqlIdent(p.pkCol)
	var (
		where = "1=1"
		args  []any
	)
	if afterTS != nil {
		tsStr := afterTS.UTC().Format("2006-01-02 15:04:05.999999")
		where = fmt.Sprintf("(%s > ? OR (%s = ? AND CAST(%s AS CHAR) > ?))", ts, ts, pk)
		args = append(args, tsStr, tsStr, afterPK)
	}
	args = append(args, limit)
	q := fmt.Sprintf("SELECT %s FROM %s WHERE %s IS NOT NULL AND %s ORDER BY %s ASC, CAST(%s AS CHAR) ASC LIMIT ?",
		mysqlSelectList(p), mysqlTableIdent(p.table), ts, where, ts, pk)
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("mysql read %s: %w", p.table, err)
	}
	defer rows.Close()
	return scanMySQLPlanRows(p, rows)
}

// ReadPage reads one page of a full snapshot from MySQL in the order of the primary-key column, which its index gives.
func (s *MySQLSource) ReadPage(ctx context.Context, p *sourcePlan, afterPK string, limit int) ([]objstore.SourceRow, error) {
	pk := mysqlIdent(p.pkCol)
	// The first page has no key to start from: '' is a number to MySQL when the column is one.
	where, args := fmt.Sprintf("CAST(%s AS CHAR) <> ''", pk), []any{limit}
	if afterPK != "" {
		where, args = pk+" > ?", []any{afterPK, limit}
	}
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s ORDER BY %s ASC LIMIT ?",
		mysqlSelectList(p), mysqlTableIdent(p.table), where, pk), args...)
	if err != nil {
		return nil, fmt.Errorf("mysql read %s: %w", p.table, err)
	}
	defer rows.Close()
	return scanMySQLPlanRows(p, rows)
}

func (s *MySQLSource) pagesInKeyOrder() {}

// ReadLinks reads every row of a MySQL join table that names both ends of a link.
func (s *MySQLSource) ReadLinks(ctx context.Context, p *linkPlan) ([]objstore.LinkRow, error) {
	fc, tc := mysqlIdent(p.FromColumn), mysqlIdent(p.ToColumn)
	cols := []string{"CAST(" + fc + " AS CHAR)", "CAST(" + tc + " AS CHAR)"}
	for _, c := range p.columns {
		cols = append(cols, mysqlIdent(c.col))
	}
	rows, err := s.DB.QueryContext(ctx, fmt.Sprintf("SELECT %s FROM %s WHERE %s IS NOT NULL AND %s IS NOT NULL",
		strings.Join(cols, ", "), mysqlTableIdent(p.Table), fc, tc))
	if err != nil {
		return nil, fmt.Errorf("mysql read %s: %w", p.Table, err)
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
			return nil, fmt.Errorf("mysql scan %s: %w", p.Table, err)
		}
		for i, c := range p.columns {
			vals[i] = mysqlCellToValue(c.base, vals[i])
		}
		r, err := p.row(f, t, vals)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanMySQLPlanRows(p *sourcePlan, rows *sql.Rows) ([]objstore.SourceRow, error) {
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
			tv, err := normalize(spec.TTimestamp, mysqlCellToValue(spec.TTimestamp, raw[len(p.columns)]))
			if err != nil {
				return nil, fmt.Errorf("column %s: %w", p.tsCol, err)
			}
			r.TS = tv.(time.Time)
		}
		for i, c := range p.columns {
			cell := mysqlCellToValue(c.base, raw[i])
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

func mysqlCellToValue(base spec.BaseType, v any) any {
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
