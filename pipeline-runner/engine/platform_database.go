package engine

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// tenantRole is the database role that row-level security applies to, whatever role the address names.
const tenantRole = "onto_tenant_rls"

const defaultOrganization = "default"

var reOrganization = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func organizationOf(req JobRequest) (string, error) {
	org := strings.ToLower(strings.TrimSpace(req.OrgID))
	if org == "" {
		return defaultOrganization, nil
	}
	if !reOrganization.MatchString(org) {
		return "", NewAPIError(http.StatusBadRequest, "INVALID_ORGANIZATION", "invalid organization id %q", req.OrgID)
	}
	return org, nil
}

// platformTable says how the job of an organization reads a table of the platform's own database, which holds the
// data of all organizations. Tables of schema obj have the organization in each row. Those of staging and public
// have not, so only the default organization reads them, like the addresses of the deployment.
func platformTable(org, table string) (ofObjects bool, err error) {
	schema, _, ok := strings.Cut(table, ".")
	if !ok {
		schema = "public"
	}
	switch strings.ToLower(schema) { // DuckDB ignores the case of names
	case "obj":
		return true, nil
	case "staging", "public":
		if org == defaultOrganization {
			return false, nil
		}
		return false, NewAPIError(http.StatusForbidden, "PIPELINE_TABLE_NOT_PERMITTED",
			"table %q belongs to the deployment: organization %q reads its sources with connectors of its own", table, org)
	}
	return false, NewAPIError(http.StatusBadRequest, "PIPELINE_TABLE_NOT_PERMITTED", "table %q is not in schema obj, staging or public", table)
}

// platformAddress returns the address of the platform's own database for sessions that row-level security limits to
// org. ofObjects also has them take the role it applies to, if StrictRLS is on: the login role may be a superuser.
func (e *Engine) platformAddress(org string, ofObjects bool) (string, error) {
	settings, err := parseDatabaseAddress("postgres", e.Cfg.LocalPGDSN)
	if err != nil {
		return "", err
	}
	options := settings["options"] + " -c app.current_org_id=" + org // the last value of a setting counts
	if ofObjects && e.Cfg.StrictRLS {
		options += " -c role=" + tenantRole
	}
	settings["options"] = strings.TrimSpace(options)
	return formatDatabaseAddress("postgres", settings), nil
}

// ofOrganization is the condition for the rows of org in a table of schema obj. It holds without row-level security.
func ofOrganization(org string) string {
	return fmt.Sprintf(`"_org_id" = '%s'`, escLit(org))
}

// CheckStrictRLS reports, if strict is on, whether the role of dsn may switch to the one that row-level security
// applies to. Jobs that read objects would fail otherwise. The error names the statement for a database administrator.
func CheckStrictRLS(ctx context.Context, dsn string, strict bool) error {
	if !strict {
		return nil
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return withoutAddress(err, "postgres", dsn)
	}
	defer db.Close()
	var login string
	var exists, member bool
	err = db.QueryRowContext(ctx, `
SELECT quote_ident(current_user), r.oid IS NOT NULL, COALESCE(pg_has_role(current_user, r.oid, 'SET'), false)
FROM (SELECT 1) one LEFT JOIN pg_roles r ON r.rolname = $1`, tenantRole).Scan(&login, &exists, &member)
	switch {
	case err != nil:
		return fmt.Errorf("check strict row-level security: %w", withoutAddress(err, "postgres", dsn))
	case !exists:
		return fmt.Errorf("strict row-level security needs the database role %s: apply the migrations first", tenantRole)
	case !member:
		return fmt.Errorf("strict row-level security is on, but the database role %s may not switch to %s; run: GRANT %s TO %s;",
			login, tenantRole, tenantRole, login)
	}
	return nil
}
