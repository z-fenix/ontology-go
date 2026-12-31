package indexer

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	mssql "github.com/microsoft/go-mssqldb"
)

var mysqlTLSMu sync.Mutex

const (
	sourceDialTimeout  = 10 * time.Second
	sourceConnLifetime = 5 * time.Minute
	sourceConnIdleTime = time.Minute
)

var (
	// ErrInvalidAddress comes without its cause, which may quote the password.
	ErrInvalidAddress = errors.New("the address is invalid")
	// ErrPlatformDatabase means that an address leads to a database of the platform itself.
	ErrPlatformDatabase = errors.New("the address is that of an ontology platform database")
)

// OpenPostgres opens connections to a source database. Without dial the address is the operator's own choice.
// With dial it comes from an ontology: dial decides about every connection, and the platform's database is refused.
func OpenPostgres(ctx context.Context, dsn string, dial pgconn.DialFunc) (*pgxpool.Pool, error) {
	return OpenPostgresWithTLS(ctx, dsn, dial, nil)
}

// OpenPostgresWithTLS opens a PostgreSQL source pool with optional egress dialer and per-org mTLS config.
func OpenPostgresWithTLS(ctx context.Context, dsn string, dial pgconn.DialFunc, tlsCfg *tls.Config) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, ErrInvalidAddress
	}
	cfg.MaxConnLifetime, cfg.MaxConnIdleTime = sourceConnLifetime, sourceConnIdleTime
	cfg.ConnConfig.ConnectTimeout = sourceDialTimeout
	if dial != nil {
		cfg.ConnConfig.DialFunc = dial
		cfg.ConnConfig.LookupFunc = func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }
	}
	if tlsCfg != nil {
		cl := tlsCfg.Clone()
		if cl.ServerName == "" {
			cl.ServerName = cfg.ConnConfig.Host
		}
		cfg.ConnConfig.TLSConfig = cl
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil || dial == nil {
		return pool, err
	}
	// The author of an ontology chooses the table. In a platform database that could be anybody's accounts,
	// permissions or objects, past every check, so such a database is only read when the operator says so.
	var platform bool
	err = pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
               WHERE n.nspname = 'edits' AND c.relname = 'outbox')`).Scan(&platform)
	if err == nil && platform {
		err = ErrPlatformDatabase
	}
	if err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

// OpenMySQL is OpenPostgres for MySQL, which the platform does not use itself.
func OpenMySQL(ctx context.Context, dsn string, dial pgconn.DialFunc) (*sql.DB, error) {
	return OpenMySQLWithTLS(ctx, dsn, dial, nil)
}

// OpenMySQLWithTLS opens a pooled MySQL connection with optional egress dialer and per-org mTLS config.
func OpenMySQLWithTLS(ctx context.Context, dsn string, dial pgconn.DialFunc, tlsCfg *tls.Config) (*sql.DB, error) {
	cfg, err := ParseMySQLDriverConfig(dsn)
	if err != nil {
		return nil, ErrInvalidAddress
	}
	if dial != nil {
		cfg.DialFunc = dial
	}
	if tlsCfg != nil {
		key := registerMySQLTLSConfig(cfg.Addr, tlsCfg)
		cfg.TLSConfig = key
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, ErrInvalidAddress
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(sourceConnLifetime)
	db.SetConnMaxIdleTime(sourceConnIdleTime)
	if dial == nil {
		return db, nil
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// OpenMSSQL opens a pooled SQL Server connection with optional EgressStore custom dialing.
func OpenMSSQL(ctx context.Context, dsn string, dial pgconn.DialFunc) (*sql.DB, error) {
	cfg, err := ParseMSSQLDriverConfig(dsn)
	if err != nil {
		return nil, ErrInvalidAddress
	}
	connector := mssql.NewConnectorConfig(cfg)
	if dial != nil {
		connector.Dialer = mssqlHostDialer{dial: dial, host: cfg.Host}
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(sourceConnLifetime)
	db.SetConnMaxIdleTime(sourceConnIdleTime)
	if dial == nil {
		return db, nil
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func registerMySQLTLSConfig(addr string, tlsCfg *tls.Config) string {
	cl := tlsCfg.Clone()
	if cl.ServerName == "" && addr != "" {
		host := addr
		if idx := strings.LastIndexByte(addr, ':'); idx > 0 {
			host = addr[:idx]
		}
		cl.ServerName = host
	}
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s|%d|%d", cl.ServerName, len(cl.Certificates), time.Now().UnixNano())
	key := "onto_mtls_" + hex.EncodeToString(h.Sum(nil))[:16]
	mysqlTLSMu.Lock()
	_ = mysql.RegisterTLSConfig(key, cl)
	mysqlTLSMu.Unlock()
	return key
}
