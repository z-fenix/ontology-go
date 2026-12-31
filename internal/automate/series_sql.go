package automate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

var reSQLIdentPart = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// SQLSeriesCache pools open PostgreSQL and MySQL connections for timeseries trigger evaluations
// across objects so watcher sweeps do not reconnect on every object.
type SQLSeriesCache struct {
	mu      sync.Mutex
	pgPools map[string]*pgxpool.Pool
	myDBs   map[string]*sql.DB
}

// NewSQLSeriesCache constructs an empty SQLSeriesCache.
func NewSQLSeriesCache() *SQLSeriesCache {
	return &SQLSeriesCache{
		pgPools: map[string]*pgxpool.Pool{},
		myDBs:   map[string]*sql.DB{},
	}
}

// Close releases every pooled PostgreSQL and MySQL connection.
func (c *SQLSeriesCache) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, p := range c.pgPools {
		p.Close()
		delete(c.pgPools, k)
	}
	for k, db := range c.myDBs {
		_ = db.Close()
		delete(c.myDBs, k)
	}
}

func (c *SQLSeriesCache) pgPool(ctx context.Context, key, dsn string, dial pgconn.DialFunc) (*pgxpool.Pool, bool, error) {
	if c == nil {
		p, err := indexer.OpenPostgres(ctx, dsn, dial)
		return p, true, err
	}
	c.mu.Lock()
	if p, ok := c.pgPools[key]; ok {
		c.mu.Unlock()
		return p, false, nil
	}
	c.mu.Unlock()
	p, err := indexer.OpenPostgres(ctx, dsn, dial)
	if err != nil {
		return nil, false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.pgPools[key]; ok {
		p.Close()
		return existing, false, nil
	}
	c.pgPools[key] = p
	return p, false, nil
}

func (c *SQLSeriesCache) mysqlDB(ctx context.Context, key, dsn string, dial pgconn.DialFunc) (*sql.DB, bool, error) {
	if c == nil {
		db, err := indexer.OpenMySQL(ctx, dsn, dial)
		return db, true, err
	}
	c.mu.Lock()
	if db, ok := c.myDBs[key]; ok {
		c.mu.Unlock()
		return db, false, nil
	}
	c.mu.Unlock()
	db, err := indexer.OpenMySQL(ctx, dsn, dial)
	if err != nil {
		return nil, false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.myDBs[key]; ok {
		_ = db.Close()
		return existing, false, nil
	}
	c.myDBs[key] = db
	return db, false, nil
}

// sanitizeSQLTableParts splits and strictly validates a "table" or "schema.table" identifier.
func sanitizeSQLTableParts(table string) ([]string, error) {
	raw := strings.TrimSpace(table)
	if raw == "" {
		return nil, fmt.Errorf("timeseries SQL source requires a non-empty table name")
	}
	parts := strings.Split(raw, ".")
	if len(parts) > 2 {
		return nil, fmt.Errorf("invalid timeseries table identifier %q", table)
	}
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if !reSQLIdentPart.MatchString(part) {
			return nil, fmt.Errorf("invalid timeseries table identifier %q", table)
		}
		parts[i] = part
	}
	return parts, nil
}

func pgTableIdent(table string) (string, error) {
	parts, err := sanitizeSQLTableParts(table)
	if err != nil {
		return "", err
	}
	return pgx.Identifier(parts).Sanitize(), nil
}

func mysqlTableIdent(table string) (string, error) {
	parts, err := sanitizeSQLTableParts(table)
	if err != nil {
		return "", err
	}
	quoted := make([]string, len(parts))
	for i, p := range parts {
		quoted[i] = "`" + p + "`"
	}
	return strings.Join(quoted, "."), nil
}

func buildPostgresSeriesAggSQL(table, agg string, hasWindow bool) (string, bool, error) {
	tbl, err := pgTableIdent(table)
	if err != nil {
		return "", false, err
	}
	where := `WHERE series_id = $1 AND value IS NOT NULL`
	if hasWindow {
		where = `WHERE series_id = $1 AND ts >= $2 AND ts <= $3 AND value IS NOT NULL`
	}
	switch strings.ToLower(strings.TrimSpace(agg)) {
	case "last":
		return fmt.Sprintf(`SELECT value::float8 FROM %s %s ORDER BY ts DESC LIMIT 1`, tbl, where), true, nil
	case "max":
		return fmt.Sprintf(`SELECT MAX(value::float8), COUNT(*) FROM %s %s`, tbl, where), false, nil
	case "min":
		return fmt.Sprintf(`SELECT MIN(value::float8), COUNT(*) FROM %s %s`, tbl, where), false, nil
	default: // avg
		return fmt.Sprintf(`SELECT AVG(value::float8), COUNT(*) FROM %s %s`, tbl, where), false, nil
	}
}

func buildMySQLSeriesAggSQL(table, agg string, hasWindow bool) (string, bool, error) {
	tbl, err := mysqlTableIdent(table)
	if err != nil {
		return "", false, err
	}
	where := `WHERE series_id = ? AND value IS NOT NULL`
	if hasWindow {
		where = `WHERE series_id = ? AND ts >= ? AND ts <= ? AND value IS NOT NULL`
	}
	switch strings.ToLower(strings.TrimSpace(agg)) {
	case "last":
		return fmt.Sprintf(`SELECT CAST(value AS DOUBLE) FROM %s %s ORDER BY ts DESC LIMIT 1`, tbl, where), true, nil
	case "max":
		return fmt.Sprintf(`SELECT MAX(CAST(value AS DOUBLE)), COUNT(*) FROM %s %s`, tbl, where), false, nil
	case "min":
		return fmt.Sprintf(`SELECT MIN(CAST(value AS DOUBLE)), COUNT(*) FROM %s %s`, tbl, where), false, nil
	default: // avg
		return fmt.Sprintf(`SELECT AVG(CAST(value AS DOUBLE)), COUNT(*) FROM %s %s`, tbl, where), false, nil
	}
}

func (r SeriesReader) metricPostgres(ctx context.Context, conn spec.Connector, cfg *spec.TimeSeriesConfig, seriesID string, tr *spec.AutomationTimeSeriesTrigger) (float64, bool, error) {
	addresses := connector.Addresses{Secrets: r.Secrets, Egress: r.Egress}
	dsn, dial, err := addresses.DSN(ctx, cfg.Connector, conn)
	if err != nil {
		return 0, false, err
	}
	hasWindow := tr.WindowMinutes > 0
	query, isLast, err := buildPostgresSeriesAggSQL(cfg.Table, tr.Agg, hasWindow)
	if err != nil {
		return 0, false, err
	}
	cacheKey := tenant.OrgFrom(ctx) + "|pg|" + cfg.Connector + "|" + dsn
	pool, ephemeral, err := r.SQLCache.pgPool(ctx, cacheKey, dsn, dial)
	if err != nil {
		return 0, false, err
	}
	if ephemeral {
		defer pool.Close()
	}

	args := []any{seriesID}
	if hasWindow {
		to := time.Now().UTC()
		from := to.Add(-time.Duration(tr.WindowMinutes) * time.Minute)
		args = append(args, from, to)
	}

	var val float64
	var ok bool
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL TIME ZONE 'UTC'`); err != nil {
			return err
		}
		if isLast {
			if err := tx.QueryRow(ctx, query, args...).Scan(&val); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					ok = false
					return nil
				}
				return err
			}
			ok = true
			return nil
		}
		var aggVal *float64
		var count int64
		if err := tx.QueryRow(ctx, query, args...).Scan(&aggVal, &count); err != nil {
			return err
		}
		if count == 0 || aggVal == nil {
			ok = false
			return nil
		}
		val = *aggVal
		ok = true
		return nil
	})
	return val, ok, err
}

func (r SeriesReader) metricMySQL(ctx context.Context, conn spec.Connector, cfg *spec.TimeSeriesConfig, seriesID string, tr *spec.AutomationTimeSeriesTrigger) (float64, bool, error) {
	addresses := connector.Addresses{Secrets: r.Secrets, Egress: r.Egress}
	dsn, dial, err := addresses.DSN(ctx, cfg.Connector, conn)
	if err != nil {
		return 0, false, err
	}
	hasWindow := tr.WindowMinutes > 0
	query, isLast, err := buildMySQLSeriesAggSQL(cfg.Table, tr.Agg, hasWindow)
	if err != nil {
		return 0, false, err
	}
	cacheKey := tenant.OrgFrom(ctx) + "|mysql|" + cfg.Connector + "|" + dsn
	db, ephemeral, err := r.SQLCache.mysqlDB(ctx, cacheKey, dsn, dial)
	if err != nil {
		return 0, false, err
	}
	if ephemeral {
		defer func() { _ = db.Close() }()
	}

	args := []any{seriesID}
	if hasWindow {
		to := time.Now().UTC()
		from := to.Add(-time.Duration(tr.WindowMinutes) * time.Minute)
		args = append(args, from, to)
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()

	if isLast {
		var val float64
		if err := tx.QueryRowContext(ctx, query, args...).Scan(&val); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return 0, false, nil
			}
			return 0, false, err
		}
		return val, true, nil
	}
	var aggVal sql.NullFloat64
	var count int64
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&aggVal, &count); err != nil {
		return 0, false, err
	}
	if count == 0 || !aggVal.Valid {
		return 0, false, nil
	}
	return aggVal.Float64, true, nil
}

func (r SeriesReader) pointsPostgres(ctx context.Context, conn spec.Connector, cfg *spec.TimeSeriesConfig, seriesID string, from, to time.Time, limit int) ([]TimeSeriesPoint, error) {
	addresses := connector.Addresses{Secrets: r.Secrets, Egress: r.Egress}
	dsn, dial, err := addresses.DSN(ctx, cfg.Connector, conn)
	if err != nil {
		return nil, err
	}
	tbl, err := pgTableIdent(cfg.Table)
	if err != nil {
		return nil, err
	}
	cacheKey := tenant.OrgFrom(ctx) + "|pg|" + cfg.Connector + "|" + dsn
	pool, ephemeral, err := r.SQLCache.pgPool(ctx, cacheKey, dsn, dial)
	if err != nil {
		return nil, err
	}
	if ephemeral {
		defer pool.Close()
	}
	query := fmt.Sprintf(`SELECT ts, value::float8 FROM %s WHERE series_id = $1 AND ts >= $2 AND ts <= $3 AND value IS NOT NULL ORDER BY ts ASC LIMIT $4`, tbl)
	var out []TimeSeriesPoint
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL TIME ZONE 'UTC'`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, query, seriesID, from.UTC(), to.UTC(), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ts time.Time
			var val float64
			if err := rows.Scan(&ts, &val); err != nil {
				return err
			}
			out = append(out, TimeSeriesPoint{At: ts.UTC(), Value: val})
		}
		return rows.Err()
	})
	return out, err
}

func (r SeriesReader) pointsMySQL(ctx context.Context, conn spec.Connector, cfg *spec.TimeSeriesConfig, seriesID string, from, to time.Time, limit int) ([]TimeSeriesPoint, error) {
	addresses := connector.Addresses{Secrets: r.Secrets, Egress: r.Egress}
	dsn, dial, err := addresses.DSN(ctx, cfg.Connector, conn)
	if err != nil {
		return nil, err
	}
	tbl, err := mysqlTableIdent(cfg.Table)
	if err != nil {
		return nil, err
	}
	cacheKey := tenant.OrgFrom(ctx) + "|mysql|" + cfg.Connector + "|" + dsn
	db, ephemeral, err := r.SQLCache.mysqlDB(ctx, cacheKey, dsn, dial)
	if err != nil {
		return nil, err
	}
	if ephemeral {
		defer func() { _ = db.Close() }()
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	query := fmt.Sprintf(`SELECT ts, CAST(value AS DOUBLE) FROM %s WHERE series_id = ? AND ts >= ? AND ts <= ? AND value IS NOT NULL ORDER BY ts ASC LIMIT ?`, tbl)
	rows, err := tx.QueryContext(ctx, query, seriesID, from.UTC(), to.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TimeSeriesPoint
	for rows.Next() {
		var ts time.Time
		var val float64
		if err := rows.Scan(&ts, &val); err != nil {
			return nil, err
		}
		out = append(out, TimeSeriesPoint{At: ts.UTC(), Value: val})
	}
	return out, rows.Err()
}
