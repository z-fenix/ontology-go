//go:build integration

package action

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/pkg/functionsdk"
)

// The store leaves out what the caller has no marking for. A function that reads as a service account gets such objects
// if the account may see them, and otherwise an error instead of the rest.
func TestIntegrationSystemReadWithTheAccountAndLogOfTheDatabase(t *testing.T) {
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
	org := fmt.Sprintf("sysread-%d", time.Now().UnixNano())
	exec(`INSERT INTO iam.organization (id, name, display_name) VALUES ($1, $1, $1)`, org)
	t.Cleanup(func() { _, _ = pool.Exec(base, `DELETE FROM iam.organization WHERE id = $1`, org) })
	exec(`INSERT INTO iam."user" (id, org_id, username, display_name, kind) VALUES ($1 || '-svc', $1, $1 || '-check', 'Check', 'SERVICE')`, org)
	t.Cleanup(func() { _, _ = pool.Exec(base, `DELETE FROM iam."user" WHERE org_id = $1`, org) })
	exec(`INSERT INTO iam.marking (org_id, id, category, name, display_name) VALUES ($1, $1 || '-m', 'COMPARTMENT', 'FINANCE', 'Finance')`, org)
	t.Cleanup(func() { _, _ = pool.Exec(base, `DELETE FROM iam.marking WHERE org_id = $1`, org) })

	ont := compileRegisterOntology(t, 1, "      systemReader: { principalId: "+org+"-check, objectTypes: { Invoice: [number] } }\n")
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		exec(stmt)
	}
	ctx := tenant.WithOrg(base, org)
	store := objstore.New(pool)
	var edits []objstore.Edit
	for i := range 1500 { // more than one page
		e := objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Invoice", PK: fmt.Sprintf("I-%04d", i)}, Changes: map[string]any{"number": "100"}}
		if i == 1400 {
			e.Markings, e.SetMarkings = []string{"COMPARTMENT:FINANCE"}, true
		}
		edits = append(edits, e)
	}
	if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, edits)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	log := audit.NewPGReadAuditStore(pool)
	e := &Engine{Ontologies: fakeOnt{ont}, Objects: store, Authz: fakeAuthz{}, Committer: &fakeCommitter{},
		SystemAccounts: serviceprincipal.NewPGResolver(pool), ReadAudit: log}
	var asCaller, asAccount int
	mountActionSDK(t, e, "finance_fn", "register", func(ctx context.Context, r *functionsdk.Request) ([]functionsdk.Edit, error) {
		own, err := r.Reader.Find(ctx, "Invoice", map[string]any{"number": "100"}, 0)
		if err != nil {
			return nil, err
		}
		found, _ := r.SystemReader.Find(ctx, "Invoice", map[string]any{"number": "100"})
		asCaller, asAccount = len(own), len(found)
		return nil, functionsdk.Reject("SEEN", "enough")
	})
	apply := func(want string, account int) {
		t.Helper()
		asCaller, asAccount = -1, -1
		req := registration("100")
		req.Actor.OrgID = org
		_, err := e.Apply(ctx, req)
		if code(t, err) != want || asCaller != 1499 || asAccount != account {
			t.Errorf("%v; the caller sees %d and the account %d, want %s, 1499 and %d", err, asCaller, asAccount, want, account)
		}
	}

	apply("SYSTEM_READ_NOT_GRANTED", 0)
	grants := &iam.PGServicePrincipalGrantStore{Pool: pool}
	grant, err := grants.SaveServicePrincipalGrant(ctx, iam.ServicePrincipalGrant{OrgID: org, Ontology: "register_test", PrincipalID: org + "-svc"})
	if err != nil {
		t.Fatal(err)
	}
	apply("SYSTEM_READ_INCOMPLETE", 0)
	exec(`INSERT INTO iam.principal_marking (org_id, marking_id, subject_type, subject_id) VALUES ($1, $1 || '-m', 'user', $1 || '-svc')`, org)
	apply("SEEN", 1500)
	exec(`UPDATE iam."user" SET status = 'DISABLED' WHERE id = $1 || '-svc'`, org)
	apply("SYSTEM_READ_NOT_GRANTED", 0)
	exec(`UPDATE iam."user" SET status = 'ACTIVE' WHERE id = $1 || '-svc'`, org)
	if err := grants.DeleteServicePrincipalGrant(ctx, org, grant.ID); err != nil {
		t.Fatal(err)
	}
	apply("SYSTEM_READ_NOT_GRANTED", 0)

	events, err := log.ListReads(ctx, audit.ReadAuditFilter{OrgID: org, Channel: audit.ChannelFunctionSystemRead})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ev := range events {
		got = append(got, fmt.Sprint(ev.Outcome, " ", ev.ReturnedCount, " ", ev.Actor == org+"-check", " ", ev.Metadata["requestedBy"]))
	}
	slices.Sort(got)
	if want := []string{"ALLOWED 1500 true alice", "DENIED 0 true alice"}; !slices.Equal(got, want) {
		t.Errorf("recorded %q, want %q", got, want)
	}
}
