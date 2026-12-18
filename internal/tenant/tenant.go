// Package tenant manages multi-tenant organization context and PostgreSQL Row-Level Security (RLS)
// transaction scoping across all platform microservices.
package tenant

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// DefaultOrgID is the default organization assigned to legacy single-tenant rows and dev mode.
	DefaultOrgID = "default"
	// RLSConfigVar is the PostgreSQL session GUC read by RLS policies (`current_setting('app.current_org_id', true)`).
	RLSConfigVar = "app.current_org_id"
	// RLSRole is the non-superuser NOBYPASSRLS database role used when enforcing strict RLS inside transactions.
	RLSRole = "onto_tenant_rls"
	// OrgHeader is the explicit HTTP header honored for dev-header auth and platform_admin cross-tenant switching.
	OrgHeader = "X-Org-Id"
)

var validOrgRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

type orgKey struct{}
type rlsKey struct{}

// NormalizeOrgID validates and normalizes an organization identifier.
// Empty input returns DefaultOrgID so single-tenant callers upgrade transparently.
func NormalizeOrgID(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return DefaultOrgID, nil
	}
	if !validOrgRe.MatchString(s) {
		return "", fmt.Errorf("invalid organization id %q: must match %s", raw, validOrgRe.String())
	}
	return s, nil
}

// WithOrg attaches orgID to ctx. An empty orgID normalizes to DefaultOrgID.
func WithOrg(ctx context.Context, orgID string) context.Context {
	s := strings.ToLower(strings.TrimSpace(orgID))
	if s == "" {
		s = DefaultOrgID
	}
	return context.WithValue(ctx, orgKey{}, s)
}

// OrgFrom returns the active organization ID from ctx, defaulting to DefaultOrgID.
func OrgFrom(ctx context.Context) string {
	if ctx == nil {
		return DefaultOrgID
	}
	if s, ok := ctx.Value(orgKey{}).(string); ok && s != "" {
		return s
	}
	return DefaultOrgID
}

// OrgFromExplicit returns the explicitly attached organization ID or "" if none was set on ctx.
func OrgFromExplicit(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(orgKey{}).(string)
	return s
}

// WithStrictRLS toggles SET LOCAL ROLE onto_tenant_rls inside ApplyTx/WithTx transactions
// so PostgreSQL enforces RLS policies even when the pool connects as a superuser in development.
func WithStrictRLS(ctx context.Context, strict bool) context.Context {
	return context.WithValue(ctx, rlsKey{}, strict)
}

// StrictRLSFrom reports whether strict role-downgraded RLS enforcement is requested on ctx,
// falling back to the ONTO_STRICT_RLS environment toggle when unset on ctx.
func StrictRLSFrom(ctx context.Context) bool {
	if ctx != nil {
		if v, ok := ctx.Value(rlsKey{}).(bool); ok {
			return v
		}
	}
	return StrictRLSEnabledByEnv()
}

// StrictRLSEnabledByEnv reports whether ONTO_STRICT_RLS is set to true/1/yes.
func StrictRLSEnabledByEnv() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("ONTO_STRICT_RLS")))
	return v == "true" || v == "1" || v == "yes"
}

// ApplyTx sets the transaction-local PostgreSQL tenant GUC (`app.current_org_id`) using parameterized
// set_config(..., true). When strict RLS is enabled on ctx, it also executes SET LOCAL ROLE onto_tenant_rls.
func ApplyTx(ctx context.Context, tx pgx.Tx) error {
	orgID := OrgFrom(ctx)
	if _, err := NormalizeOrgID(orgID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT set_config($1, $2, true)`, RLSConfigVar, orgID); err != nil {
		return fmt.Errorf("set tenant rls context: %w", err)
	}
	if StrictRLSFrom(ctx) {
		if _, err := tx.Exec(ctx, `SET LOCAL ROLE `+RLSRole); err != nil {
			return fmt.Errorf("set local rls role: %w", err)
		}
	}
	return nil
}

// ApplyStrictRLSTx sets both `app.current_org_id` and `SET LOCAL ROLE onto_tenant_rls` inside tx.
func ApplyStrictRLSTx(ctx context.Context, tx pgx.Tx) error {
	return ApplyTx(WithStrictRLS(ctx, true), tx)
}

// CheckStrictRLS reports, when strict RLS is enabled, whether the pool's login role may switch to RLSRole. Every
// tenant transaction would fail otherwise, so services check it once at start. The error names the statement
// a database administrator has to run.
func CheckStrictRLS(ctx context.Context, pool *pgxpool.Pool) error {
	if !StrictRLSFrom(ctx) {
		return nil
	}
	var login string
	var exists, member bool
	err := pool.QueryRow(ctx, `
SELECT current_user, r.oid IS NOT NULL, COALESCE(pg_has_role(current_user, r.oid, 'SET'), false)
FROM (SELECT 1) one LEFT JOIN pg_roles r ON r.rolname = $1`, RLSRole).Scan(&login, &exists, &member)
	switch {
	case err != nil:
		return fmt.Errorf("check strict row-level security: %w", err)
	case !exists:
		return fmt.Errorf("strict row-level security needs the database role %s: apply the migrations first", RLSRole)
	case !member:
		return fmt.Errorf("strict row-level security is on, but the database role %q may not switch to %s; run: GRANT %s TO %s;",
			login, RLSRole, RLSRole, pgx.Identifier{login}.Sanitize())
	}
	return nil
}

// WithTx runs fn inside a PostgreSQL transaction scoped to the active tenant on ctx.
func WithTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return WithTxOptions(ctx, pool, pgx.TxOptions{}, fn)
}

// WithReadTx runs fn inside a read-only PostgreSQL transaction scoped to the active tenant on ctx.
func WithReadTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	return WithTxOptions(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, fn)
}

// WithTxOptions begins a transaction with opts, binds tenant RLS context, runs fn, and commits on nil error.
func WithTxOptions(ctx context.Context, pool *pgxpool.Pool, opts pgx.TxOptions, fn func(pgx.Tx) error) error {
	tx, err := pool.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := ApplyTx(ctx, tx); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
