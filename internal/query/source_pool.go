package query

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// sourcePool holds the connections to one external database.
type sourcePool struct {
	dsn string
	// policy is the egress policy the connections were opened under, nil for an address of the operator.
	policy     *secrets.EgressPolicy
	pg         *pgxpool.Pool
	mysql      *sql.DB
	mssql      *sql.DB
	clickhouse *sql.DB
}

// close returns at once; queries still running keep their connections until they finish.
func (p *sourcePool) close() {
	if p.pg != nil {
		go p.pg.Close()
	}
	if p.mysql != nil {
		go func() { _ = p.mysql.Close() }()
	}
	if p.mssql != nil {
		go func() { _ = p.mssql.Close() }()
	}
	if p.clickhouse != nil {
		go func() { _ = p.clickhouse.Close() }()
	}
}

func connectorUnavailable(name, format string, args ...any) *apperr.Error {
	return apperr.New(http.StatusServiceUnavailable, "VIRTUAL_CONNECTOR_UNAVAILABLE", "connector %q "+format, append([]any{name}, args...)...)
}

// connectorError tells the caller why a connector cannot be used, and only the log what caused it.
func connectorError(code, what, name string, err error) error {
	var unusable *connector.Error
	if !errors.As(err, &unusable) {
		return err
	}
	return apperr.New(http.StatusServiceUnavailable, code, "%s %q %s", what, name, unusable.Reason).Wrap(unusable.Unwrap())
}

func (v *VirtualTableExecutor) addresses() connector.Addresses {
	return connector.Addresses{Secrets: v.Secrets, Egress: v.Egress}
}

// source returns the connections to the database a connector points at for the caller's organization. An address that
// is not the deployment's has to be allowed by the egress policy of the organization, when a connection is opened and
// whenever the policy has changed since. There is no default: without an address, an ontology must not end up reading
// the platform's own tables.
func (v *VirtualTableExecutor) source(ctx context.Context, name string, conn spec.Connector) (*sourcePool, error) {
	dsn, dial, err := v.addresses().DSN(ctx, name, conn)
	if err != nil {
		return nil, connectorError("VIRTUAL_CONNECTOR_UNAVAILABLE", "connector", name, err)
	}
	kind := strings.ToLower(strings.TrimSpace(conn.Kind))
	key := kind + "\x00" + name
	want := &sourcePool{dsn: dsn}
	if dial != nil {
		if want.policy, err = v.Egress.GetPolicy(ctx); err != nil {
			return nil, connectorUnavailable(name, "cannot be used: the egress policy is not available").Wrap(err)
		}
		key = kind + "\x00" + tenant.OrgFrom(ctx) + "\x00" + conn.DSNRef
	} else if v.DefaultPG != nil && kind == "postgres" && want.dsn == strings.TrimSpace(os.Getenv("ONTO_DB_DSN")) {
		return &sourcePool{pg: v.DefaultPG}, nil // the operator points the connector at the platform database
	}

	if p := v.cachedSource(key, want); p != nil {
		return p, nil
	}
	switch kind {
	case "mysql":
		want.mysql, err = indexer.OpenMySQL(ctx, want.dsn, dial)
	case "mssql":
		want.mssql, err = indexer.OpenMSSQL(ctx, want.dsn, dial)
	case "clickhouse":
		var ch *indexer.ClickHouseSource
		ch, err = indexer.OpenClickHouse(ctx, want.dsn, conn, dial)
		if ch != nil {
			want.clickhouse = ch.DB
		}
	default:
		want.pg, err = indexer.OpenPostgres(ctx, want.dsn, dial)
	}
	if err != nil {
		return nil, unreachable(name, err)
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
	switch {
	case errors.As(err, &denied):
		return connectorUnavailable(name, "may not be reached: %v", denied).Wrap(err)
	case errors.Is(err, indexer.ErrInvalidAddress):
		return connectorUnavailable(name, "has an invalid address")
	case errors.Is(err, indexer.ErrPlatformDatabase):
		return connectorUnavailable(name, "points at an ontology platform database, which its dsnRef may not")
	}
	return connectorUnavailable(name, "cannot be reached").Wrap(err)
}
