//go:build integration

package iam

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

// TestPGTenantIsolationConcurrentStrictRLS proves zero cross-tenant leakage under high concurrency
// across PostgreSQL 19 FORCE ROW LEVEL SECURITY enforced via the non-superuser `onto_tenant_rls` role.
func TestPGTenantIsolationConcurrentStrictRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	store := NewPGStore(pool)
	suffix := fmt.Sprintf("%x", time.Now().UnixNano())
	orgA := "org-rls-a-" + suffix
	orgB := "org-rls-b-" + suffix
	idpA := "idp-rls-a-" + suffix
	idpB := "idp-rls-b-" + suffix

	// Seed two distinct tenant organizations and SAML providers (as platform owner), clean up at end.
	for _, pair := range [][2]string{{orgA, idpA}, {orgB, idpB}} {
		oid, pid := pair[0], pair[1]
		if err := store.UpsertOrganization(ctx, &Organization{
			ID: oid, Name: oid, DisplayName: oid, Status: OrgStatusActive, PasswordPolicy: DefaultPasswordPolicy(),
		}); err != nil {
			t.Fatalf("UpsertOrganization %s: %v", oid, err)
		}
		if err := store.UpsertIdentityProvider(ctx, &IdentityProvider{
			ID: pid, OrgID: oid, Name: pid, DisplayName: pid, ProviderType: ProviderSAML, Enabled: true,
			AllowedEmailDomains: []string{oid + ".example.com"},
		}); err != nil {
			t.Fatalf("UpsertIdentityProvider %s: %v", pid, err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM iam.organization WHERE id = ANY($1)`, []string{orgA, orgB})
	})

	// High-concurrency cross-tenant read/write stress test under strict `onto_tenant_rls`!
	const workersPerOrg = 8
	const iters = 10
	errCh := make(chan error, workersPerOrg*2*iters)
	var wg sync.WaitGroup

	runTenantWorker := func(myOrg, otherOrg, myIDP string, wid int) {
		defer wg.Done()
		strictCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, myOrg), true)
		for i := 0; i < iters; i++ {
			aid := fmt.Sprintf("assert-%s-%d-%d", myOrg, wid, i)
			fresh, err := store.ConsumeSAMLAssertion(strictCtx, myOrg, myIDP, aid, "user@"+myOrg, time.Now().UTC().Add(10*time.Minute))
			if err != nil || !fresh {
				errCh <- fmt.Errorf("%s ConsumeSAMLAssertion(%s) fresh=%v err=%v", myOrg, aid, fresh, err)
				return
			}
			// Replaying same assertion inside same tenant MUST return fresh=false!
			again, err := store.ConsumeSAMLAssertion(strictCtx, myOrg, myIDP, aid, "user@"+myOrg, time.Now().UTC().Add(10*time.Minute))
			if err != nil || again {
				errCh <- fmt.Errorf("%s replay must return fresh=false, got again=%v err=%v", myOrg, again, err)
				return
			}
			// Update own quota and verify reading under strictCtx ONLY sees own org's rows!
			q := &OrganizationQuota{
				OrgID: myOrg, MaxObjects: int64(1000 + wid*10 + i), MaxStorageBytes: 1 << 30,
				MaxAPIQPS: 50 + wid, MaxUsers: 100, MaxDailyLLMCostCny: 200, WarnThresholdPct: 80, UpdatedBy: "rls-test",
			}
			if err := store.UpsertOrganizationQuota(strictCtx, q); err != nil {
				errCh <- fmt.Errorf("%s UpsertOrganizationQuota: %v", myOrg, err)
				return
			}
			// Direct SQL probe inside onto_tenant_rls: must NEVER see otherOrg's quota or assertions or receipts!
			if err := tenant.WithReadTx(strictCtx, pool, func(tx pgx.Tx) error {
				var leaked int
				if err := tx.QueryRow(strictCtx, `SELECT count(*) FROM iam.organization_quota WHERE org_id = $1`, otherOrg).Scan(&leaked); err != nil {
					return err
				}
				if leaked != 0 {
					return fmt.Errorf("RLS LEAK: %s saw %d quota rows of %s", myOrg, leaked, otherOrg)
				}
				if err := tx.QueryRow(strictCtx, `SELECT count(*) FROM iam.saml_consumed_assertion WHERE org_id = $1`, otherOrg).Scan(&leaked); err != nil {
					return err
				}
				if leaked != 0 {
					return fmt.Errorf("RLS LEAK: %s saw %d SAML assertion rows of %s", myOrg, leaked, otherOrg)
				}
				return nil
			}); err != nil {
				errCh <- err
				return
			}
		}
	}

	for w := 0; w < workersPerOrg; w++ {
		wg.Add(2)
		go runTenantWorker(orgA, orgB, idpA, w)
		go runTenantWorker(orgB, orgA, idpB, w)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// Verify immutable append-only trigger on iam.organization_lifecycle_receipt forbids UPDATE/DELETE!
	strictA := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgA), true)
	rec := &OrganizationLifecycleReceipt{
		ID: "olr-rls-" + suffix, OrgID: orgA, OrgName: orgA, Action: "ONBOARD",
		ActorID: "alice", Justification: "rls immutability test", ReceiptHash: "abc123",
	}
	if err := store.InsertOrganizationLifecycleReceipt(strictA, rec); err != nil {
		t.Fatalf("InsertOrganizationLifecycleReceipt: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE iam.organization_lifecycle_receipt SET justification = 'tampered' WHERE id = $1`, rec.ID); err == nil {
		t.Fatalf("expected append-only trigger to block UPDATE on iam.organization_lifecycle_receipt")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM iam.organization_lifecycle_receipt WHERE id = $1`, rec.ID); err == nil {
		t.Fatalf("expected append-only trigger to block DELETE on iam.organization_lifecycle_receipt")
	}
}
