//go:build integration

package serviceprincipal_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationOntologyReadsOnlyAsAccountsGrantedToIt(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	base := context.Background()
	pool, err := pgxpool.New(base, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(base, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	org := "grants-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	other := org + "-b"
	for _, o := range []string{org, other} {
		exec(`INSERT INTO iam.organization (id, name, display_name) VALUES ($1, $1, $1)`, o)
		t.Cleanup(func() { _, _ = pool.Exec(base, `DELETE FROM iam.organization WHERE id = $1`, o) })
		exec(`INSERT INTO iam."user" (id, org_id, username, display_name, kind, clearance) VALUES ($1 || '-id', $1, $1 || '-svc', 'S', 'SERVICE', 'CONFIDENTIAL')`, o)
		t.Cleanup(func() { _, _ = pool.Exec(base, `DELETE FROM iam."user" WHERE org_id = $1`, o) })
	}
	// An account whose username is the ID of another one, which does not get its grant.
	exec(`INSERT INTO iam."user" (id, org_id, username, display_name, kind) VALUES ($1 || '-decoy', $1, $1 || '-target', 'D', 'SERVICE'), ($1 || '-target', $1, $1 || '-real', 'R', 'SERVICE')`, org)

	r := serviceprincipal.NewPGResolver(pool)
	grants := &iam.PGServicePrincipalGrantStore{Pool: pool}
	ctx := tenant.WithStrictRLS(tenant.WithOrg(base, org), true)
	account := org + "-svc"
	check := func(name string, ctx context.Context, ontology, principal string, want error) {
		t.Helper()
		p, err := r.ResolveGranted(ctx, ontology, principal)
		if !errors.Is(err, want) || (want == nil) != (p != nil && err == nil) {
			t.Errorf("%s: %+v, %v; want %v", name, p, err, want)
		}
	}

	check("before the grant", ctx, "finance", account, serviceprincipal.ErrNotGranted)
	check("unknown account", ctx, "finance", "nobody", serviceprincipal.ErrNotActive)
	g, err := grants.SaveServicePrincipalGrant(ctx, iam.ServicePrincipalGrant{OrgID: org, Ontology: "finance", PrincipalID: org + "-id", GrantedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if again, err := grants.SaveServicePrincipalGrant(ctx, iam.ServicePrincipalGrant{OrgID: org, Ontology: "finance", PrincipalID: org + "-id", Description: "again"}); err != nil || again.ID != g.ID {
		t.Errorf("second grant %+v, %v", again, err)
	}
	if _, err := grants.SaveServicePrincipalGrant(ctx, iam.ServicePrincipalGrant{OrgID: org, Ontology: "finance", PrincipalID: org + "-decoy"}); err != nil {
		t.Fatal(err)
	}
	check("by username", ctx, "finance", account, nil)
	check("by ID", ctx, "finance", org+"-id", nil)
	check("another ontology", ctx, "mro", account, serviceprincipal.ErrNotGranted)
	check("another organization", tenant.WithStrictRLS(tenant.WithOrg(base, other), true), "finance", other+"-svc", serviceprincipal.ErrNotGranted)
	check("account of another organization", ctx, "finance", other+"-svc", serviceprincipal.ErrNotActive)
	check("account with the ID that a granted one has as username", ctx, "finance", org+"-real", serviceprincipal.ErrNotGranted)
	if p, err := r.ResolveGranted(ctx, "finance", account); err != nil || p.Username != account || p.Clearance != "CONFIDENTIAL" {
		t.Errorf("profile %+v, %v", p, err)
	}
	if got, err := r.Ungranted(ctx, "finance", []string{account, org + "-real", "nobody"}); err != nil || !slices.Equal(got, []string{org + "-real", "nobody"}) {
		t.Errorf("ungranted %v, %v", got, err)
	}
	if list, err := grants.ListServicePrincipalGrants(tenant.WithStrictRLS(base, true), other, ""); err != nil || len(list) != 0 {
		t.Errorf("the other organization sees %v, %v", list, err)
	}

	exec(`UPDATE iam."user" SET status = 'DISABLED' WHERE id = $1`, org+"-id")
	check("disabled", ctx, "finance", account, serviceprincipal.ErrNotActive)
	exec(`UPDATE iam."user" SET status = 'ACTIVE' WHERE id = $1`, org+"-id")
	if err := grants.DeleteServicePrincipalGrant(ctx, other, g.ID); !errors.Is(err, iam.ErrNotFound) {
		t.Errorf("another organization revokes the grant: %v", err)
	}
	if err := grants.DeleteServicePrincipalGrant(ctx, org, g.ID); err != nil {
		t.Fatal(err)
	}
	check("revoked", ctx, "finance", account, serviceprincipal.ErrNotGranted)
}
