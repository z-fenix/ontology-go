package query

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	sourceDialTimeout  = 10 * time.Second
	sourceConnLifetime = 5 * time.Minute
	sourceConnIdleTime = time.Minute
)

// sourcePool holds the connections to one external database.
type sourcePool struct {
	dsn string
	// policy is the egress policy the connections were opened under, nil for an address of the operator.
	policy *secrets.EgressPolicy
	pg     *pgxpool.Pool
	mysql  *sql.DB
}

// close returns at once; queries still running keep their connections until they finish.
func (p *sourcePool) close() {
	if p.pg != nil {
		go p.pg.Close()
	}
	if p.mysql != nil {
		go func() { _ = p.mysql.Close() }()
	}
}

func connectorUnavailable(name, format string, args ...any) *apperr.Error {
	return apperr.New(http.StatusServiceUnavailable, "VIRTUAL_CONNECTOR_UNAVAILABLE", "connector %q "+format, append([]any{name}, args...)...)
}

// source returns the connections to the database a connector points at. ONTO_SOURCE_<CONNECTOR>_DSN is the operator's
// own choice. An address that comes from the ontology's dsnRef has to be allowed by the egress policy of the caller's
// organization, when a connection is opened and whenever the policy has changed since. There is no default: without
// an address, an ontology must not end up reading the platform's own tables.
func (v *VirtualTableExecutor) source(ctx context.Context, name string, conn spec.Connector) (*sourcePool, error) {
	env := "ONTO_SOURCE_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_DSN"
	kind := strings.ToLower(strings.TrimSpace(conn.Kind))
	key := kind + "\x00" + name
	want := &sourcePool{dsn: strings.TrimSpace(os.Getenv(env))}
	var dial pgconn.DialFunc
	if want.dsn == "" {
		if conn.DSNRef == "" || v.Secrets == nil {
			return nil, connectorUnavailable(name, "has no address: set %s", env)
		}
		dsn, err := v.Secrets.Secret(ctx, conn.DSNRef)
		if err == nil && strings.TrimSpace(dsn) == "" {
			err = errors.New("the secret is empty")
		}
		if err != nil {
			return nil, connectorUnavailable(name, "has no address: set %s or its dsnRef", env).Wrap(err)
		}
		want.dsn = strings.TrimSpace(dsn)
		if want.policy, err = v.Egress.GetPolicy(ctx); err != nil {
			return nil, connectorUnavailable(name, "cannot be used: the egress policy is not available").Wrap(err)
		}
		org := tenant.OrgFrom(ctx)
		key = kind + "\x00" + org + "\x00" + conn.DSNRef
		dial = func(ctx context.Context, network, addr string) (net.Conn, error) { // pools also dial on their own
			return v.Egress.DialContext(tenant.WithOrg(ctx, org), network, addr)
		}
	} else if v.DefaultPG != nil && kind == "postgres" && want.dsn == strings.TrimSpace(os.Getenv("ONTO_DB_DSN")) {
		return &sourcePool{pg: v.DefaultPG}, nil // the operator points the connector at the platform database
	}

	if p := v.cachedSource(key, want); p != nil {
		return p, nil
	}
	var err error
	if kind == "mysql" {
		err = want.openMySQL(ctx, name, dial)
	} else {
		err = want.openPostgres(ctx, name, dial)
	}
	if err != nil {
		want.close()
		return nil, err
	}
	if p := v.cachedSource(key, want); p != nil { // another request was faster
		want.close()
		return p, nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if old := v.sources[key]; old != nil {
		old.close()
	}
	if v.sources == nil {
		v.sources = map[string]*sourcePool{}
	}
	v.sources[key] = want
	return want, nil
}

// cachedSource returns the open connections for key, dropping them if the address or the egress policy changed.
func (v *VirtualTableExecutor) cachedSource(key string, want *sourcePool) *sourcePool {
	v.mu.Lock()
	defer v.mu.Unlock()
	p := v.sources[key]
	if p == nil {
		return nil
	}
	if p.dsn == want.dsn && reflect.DeepEqual(p.policy, want.policy) {
		return p
	}
	p.close()
	delete(v.sources, key)
	return nil
}

// unreachable hides connection details from the caller, except why the egress policy refused.
func unreachable(name string, err error) error {
	var denied *secrets.EgressDenied
	if errors.As(err, &denied) {
		return connectorUnavailable(name, "may not be reached: %v", denied).Wrap(err)
	}
	return connectorUnavailable(name, "cannot be reached").Wrap(err)
}

func (p *sourcePool) openPostgres(ctx context.Context, name string, dial pgconn.DialFunc) error {
	cfg, err := pgxpool.ParseConfig(p.dsn)
	if err != nil {
		return connectorUnavailable(name, "has an invalid PostgreSQL address") // the cause may quote the password
	}
	cfg.MaxConnLifetime, cfg.MaxConnIdleTime = sourceConnLifetime, sourceConnIdleTime
	cfg.ConnConfig.ConnectTimeout = sourceDialTimeout
	if dial != nil {
		cfg.ConnConfig.DialFunc = dial
		cfg.ConnConfig.LookupFunc = func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }
	}
	if p.pg, err = pgxpool.NewWithConfig(ctx, cfg); err != nil {
		return unreachable(name, err)
	}
	if dial == nil {
		return nil
	}
	// The author of an ontology chooses the table. In a platform database that could be anybody's accounts,
	// permissions or objects, past every check, so such a database is only read when the operator says so.
	var platform bool
	if err := p.pg.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
               WHERE n.nspname = 'edits' AND c.relname = 'outbox')`).Scan(&platform); err != nil {
		return unreachable(name, err)
	}
	if platform {
		return connectorUnavailable(name, "points at an ontology platform database, which its dsnRef may not")
	}
	return nil
}

func (p *sourcePool) openMySQL(ctx context.Context, name string, dial pgconn.DialFunc) error {
	cfg, err := indexer.ParseMySQLDriverConfig(p.dsn)
	if err != nil {
		return connectorUnavailable(name, "has an invalid MySQL address")
	}
	if dial != nil {
		cfg.DialFunc = dial
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return connectorUnavailable(name, "has an invalid MySQL address")
	}
	p.mysql = sql.OpenDB(connector)
	p.mysql.SetMaxOpenConns(8)
	p.mysql.SetMaxIdleConns(4)
	p.mysql.SetConnMaxLifetime(sourceConnLifetime)
	p.mysql.SetConnMaxIdleTime(sourceConnIdleTime)
	if dial == nil {
		return nil
	}
	if err := p.mysql.PingContext(ctx); err != nil {
		return unreachable(name, err)
	}
	return nil
}
