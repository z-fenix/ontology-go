package tenant

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ConfigurePool makes every connection name the organization of the context it is acquired with. Row-level security
// applies to a service's login role as well, so without this a statement outside a tenant transaction would see the
// rows of the default organization only, whatever organization the request belongs to.
func ConfigurePool(cfg *pgxpool.Config) {
	before := cfg.BeforeAcquire
	cfg.BeforeAcquire = func(ctx context.Context, conn *pgx.Conn) bool {
		return nameOrg(ctx, conn) && (before == nil || before(ctx, conn))
	}
}

// nameOrg sets the session's organization, unless the connection already carries it. ApplyTx sets it for a single
// transaction on top. It reports false if the connection cannot be used.
func nameOrg(ctx context.Context, conn *pgx.Conn) bool {
	org, err := NormalizeOrgID(OrgFrom(ctx))
	if err != nil {
		org = DefaultOrgID // ApplyTx rejects the name; a plain statement finds nothing of an organization that cannot exist
	}
	state := conn.PgConn().CustomData()
	named, _ := state[RLSConfigVar].(string)
	if named == org || named == "" && org == DefaultOrgID {
		return true
	}
	if _, err := conn.Exec(ctx, `SELECT set_config($1, $2, false)`, RLSConfigVar, org); err != nil {
		return false
	}
	state[RLSConfigVar] = org
	return true
}
