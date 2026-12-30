//go:build integration

package iam

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationAccessRecertificationAndExpiringGrantsRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect PG: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		t.Fatalf("strict RLS role onto_tenant_rls unavailable: %v", err)
	}

	const (
		orgA = "org_recert_alpha"
		orgB = "org_recert_beta"
	)

	cleanup := func() {
		for _, org := range []string{orgA, orgB} {
			octx := tenant.WithStrictRLS(tenant.WithOrg(ctx, org), true)
			_ = tenant.WithTx(octx, pool, func(tx pgx.Tx) error {
				_, _ = tx.Exec(octx, `DELETE FROM iam.access_review_item WHERE org_id = $1`, org)
				_, _ = tx.Exec(octx, `DELETE FROM iam.access_review_campaign WHERE org_id = $1`, org)
				_, _ = tx.Exec(octx, `DELETE FROM iam.cipher_license WHERE org_id = $1`, org)
				return nil
			})
			_, _ = pool.Exec(ctx, `DELETE FROM iam.principal_marking WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.marking WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.role_assignment WHERE role_id IN (SELECT id FROM iam.role WHERE org_id = $1)`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.role WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.user_group WHERE group_id IN (SELECT id FROM iam."group" WHERE org_id = $1)`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam."user" WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam."group" WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.audit_log WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.organization WHERE id = $1`, org)
		}
	}
	cleanup()
	t.Cleanup(cleanup)

	for _, org := range []string{orgA, orgB} {
		if _, err := pool.Exec(ctx, `INSERT INTO iam.organization (id, name, display_name) VALUES ($1, $1, $1)`, org); err != nil {
			t.Fatalf("seed org %s: %v", org, err)
		}
	}

	store := NewPGStore(pool)
	box, err := NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("secret box: %v", err)
	}
	svc, err := NewService(ctx, store, box, nil, "http://127.0.0.1:8087", []string{"ontology"})
	if err != nil {
		t.Fatalf("new iam service: %v", err)
	}

	// Seed users, groups, roles, markings, and cipher licenses in orgA and orgB.
	for _, u := range []*User{
		{ID: "u_recert_reviewer", OrgID: orgA, Username: "recert_reviewer_a", DisplayName: "Reviewer A", Status: "ACTIVE"},
		{ID: "u_recert_target", OrgID: orgA, Username: "recert_target_a", DisplayName: "Target A", Status: "ACTIVE"},
		{ID: "u_recert_beta", OrgID: orgB, Username: "recert_user_b", DisplayName: "User B", Status: "ACTIVE"},
	} {
		if err := store.UpsertUser(ctx, u); err != nil {
			t.Fatalf("upsert user %s: %v", u.ID, err)
		}
	}
	gA := &Group{ID: "g_recert_a", OrgID: orgA, Name: "recert_ops_a", DisplayName: "Recert Ops A"}
	if err := store.UpsertGroup(ctx, gA); err != nil {
		t.Fatalf("upsert group: %v", err)
	}
	rA := &Role{ID: "r_recert_a", OrgID: orgA, Name: "recert_admin_a", DisplayName: "Recert Admin A"}
	if err := store.UpsertRole(ctx, rA); err != nil {
		t.Fatalf("upsert role: %v", err)
	}
	mA := &Marking{ID: "m_recert_a", OrgID: orgA, Category: "COMPARTMENT", Name: "TOP_SECRET_A", DisplayName: "Top Secret A"}
	if err := store.UpsertMarking(ctx, mA); err != nil {
		t.Fatalf("upsert marking: %v", err)
	}

	// 1. Expiring Grants: seed 1 expired + 1 active grant across all 4 grant tables.
	past := time.Now().UTC().Add(-2 * time.Minute)
	future := time.Now().UTC().Add(48 * time.Hour)

	if err := store.AddGroupMemberWithExpiry(ctx, gA.ID, "u_recert_target", &past); err != nil {
		t.Fatalf("add expired group member: %v", err)
	}
	if err := store.AddGroupMemberWithExpiry(ctx, gA.ID, "u_recert_reviewer", &future); err != nil {
		t.Fatalf("add active group member: %v", err)
	}
	if err := store.AddRoleAssignment(ctx, RoleAssignment{RoleID: rA.ID, SubjectType: "user", SubjectID: "u_recert_target", ExpiresAt: &past}); err != nil {
		t.Fatalf("add expired role assignment: %v", err)
	}
	if err := store.AddRoleAssignment(ctx, RoleAssignment{RoleID: rA.ID, SubjectType: "user", SubjectID: "u_recert_reviewer", ExpiresAt: &future}); err != nil {
		t.Fatalf("add active role assignment: %v", err)
	}
	if err := store.AddMarkingAssignment(ctx, MarkingAssignment{OrgID: orgA, MarkingID: mA.ID, SubjectType: "user", SubjectID: "u_recert_target", ExpiresAt: &past}); err != nil {
		t.Fatalf("add expired marking: %v", err)
	}
	if err := store.AddMarkingAssignment(ctx, MarkingAssignment{OrgID: orgA, MarkingID: mA.ID, SubjectType: "user", SubjectID: "u_recert_reviewer", ExpiresAt: &future}); err != nil {
		t.Fatalf("add active marking: %v", err)
	}
	// Seed expired & active cipher licenses under strict RLS.
	cCtxA := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgA), true)
	if err := tenant.WithTx(cCtxA, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(cCtxA, `
INSERT INTO iam.cipher_license (id, org_id, ontology, channel, principal_kind, principal_id, permissions, granted_by, expires_at)
VALUES
  ('cl_exp_a', $1, 'mro', 'piiVault', 'USER', 'u_recert_target', ARRAY['DECRYPT'], 'admin', $2),
  ('cl_act_a', $1, 'mro', 'piiVault', 'USER', 'u_recert_reviewer', ARRAY['DECRYPT'], 'admin', $3)`, orgA, past, future)
		return err
	}); err != nil {
		t.Fatalf("seed cipher licenses: %v", err)
	}

	sweepRes, err := svc.SweepExpiredGrants(ctx, orgA)
	if err != nil {
		t.Fatalf("SweepExpiredGrants: %v", err)
	}
	if sweepRes.GroupMembersRevoked != 1 || sweepRes.RolesRevoked != 1 || sweepRes.MarkingsRevoked != 1 || sweepRes.CipherRevoked != 1 || sweepRes.TotalRevoked != 4 {
		t.Fatalf("unexpected sweep counts: %+v", sweepRes)
	}

	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM iam.audit_log WHERE org_id = $1 AND action = 'grant.expired_revoked'`, orgA).Scan(&auditCount); err != nil || auditCount < 4 {
		t.Fatalf("expected >=4 grant.expired_revoked audit rows, got %d (err=%v)", auditCount, err)
	}

	// Re-grant active marking + role to u_recert_target so the recertification campaign has BOTH reviewer & target grants.
	if err := store.AddMarkingAssignment(ctx, MarkingAssignment{OrgID: orgA, MarkingID: mA.ID, SubjectType: "user", SubjectID: "u_recert_target", ExpiresAt: &future}); err != nil {
		t.Fatalf("re-grant active marking to target: %v", err)
	}

	// 2. Create Access Recertification Campaign in orgA (scopeKind=MARKING).
	det, err := svc.CreateAccessReviewCampaign(ctx, orgA, "recert_reviewer_a", CreateAccessReviewCampaignInput{
		Name:        "Q4 High-Sensitivity Marking Recertification",
		Description: "Quarterly review of TOP_SECRET_A",
		ScopeKind:   "MARKING",
		ScopeTarget: mA.Name,
	})
	if err != nil {
		t.Fatalf("CreateAccessReviewCampaign: %v", err)
	}
	if len(det.Items) != 2 {
		t.Fatalf("expected 2 snapshotted marking items (reviewer + target), got %d", len(det.Items))
	}

	// Verify strict PG 19 FORCE RLS isolation: orgB sees 0 campaigns from orgA.
	listB, err := svc.ListAccessReviewCampaigns(ctx, orgB)
	if err != nil {
		t.Fatalf("ListAccessReviewCampaigns(orgB): %v", err)
	}
	if len(listB) != 0 {
		t.Fatalf("RLS leak! orgB saw %d campaign(s) belonging to orgA", len(listB))
	}
	if _, err := svc.GetAccessReviewCampaign(ctx, orgB, det.Campaign.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("RLS leak! orgB GetAccessReviewCampaign err = %v, want pgx.ErrNoRows", err)
	}

	// 3. Separation of duties: reviewer MUST NOT decide their own grant (errSelfReviewForbidden).
	reviewerIdentity, err := svc.ResolveIdentity(ctx, "u_recert_reviewer")
	if err != nil {
		t.Fatalf("ResolveIdentity(reviewer): %v", err)
	}
	targetIdentity, err := svc.ResolveIdentity(ctx, "u_recert_target")
	if err != nil {
		t.Fatalf("ResolveIdentity(target): %v", err)
	}

	var reviewerItemID, targetItemID string
	for _, it := range det.Items {
		if it.SubjectID == "u_recert_reviewer" {
			reviewerItemID = it.ID
		} else if it.SubjectID == "u_recert_target" {
			targetItemID = it.ID
		}
	}
	if _, err := svc.DecideAccessReviewItem(ctx, orgA, det.Campaign.ID, reviewerItemID, reviewerIdentity, "KEEP", "trying self approve"); !errors.Is(err, errSelfReviewForbidden) {
		t.Fatalf("expected errSelfReviewForbidden on self-review, got %v", err)
	}

	// Sealing while items remain PENDING MUST return errCampaignHasPendingItems.
	if _, err := svc.SealAccessReviewCampaign(ctx, orgA, det.Campaign.ID, "recert_reviewer_a"); !errors.Is(err, errCampaignHasPendingItems) {
		t.Fatalf("expected errCampaignHasPendingItems, got %v", err)
	}

	// Valid peer decisions: reviewer REVOKEs target's marking; target KEEPs reviewer's marking.
	if _, err := svc.DecideAccessReviewItem(ctx, orgA, det.Campaign.ID, targetItemID, reviewerIdentity, "REVOKE", "project completed"); err != nil {
		t.Fatalf("decide target REVOKE: %v", err)
	}
	if _, err := svc.DecideAccessReviewItem(ctx, orgA, det.Campaign.ID, reviewerItemID, targetIdentity, "KEEP", "ongoing owner"); err != nil {
		t.Fatalf("decide reviewer KEEP: %v", err)
	}

	// 4. Seal campaign #1 (SHA-256) and verify target's marking is atomically revoked while reviewer's remains!
	sealed1, err := svc.SealAccessReviewCampaign(ctx, orgA, det.Campaign.ID, "recert_reviewer_a")
	if err != nil {
		t.Fatalf("SealAccessReviewCampaign #1: %v", err)
	}
	if sealed1.Campaign.Status != "SEALED" || sealed1.Campaign.KeptCount != 1 || sealed1.Campaign.RevokedCount != 1 || sealed1.Campaign.ReceiptHash == "" || sealed1.Campaign.HashAlgorithm != "SHA-256" {
		t.Fatalf("unexpected sealed campaign #1: %+v", sealed1.Campaign)
	}
	var targetMarkingStillThere int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM iam.principal_marking WHERE org_id = $1 AND marking_id = $2 AND subject_id = 'u_recert_target'`, orgA, mA.ID).Scan(&targetMarkingStillThere)
	if targetMarkingStillThere != 0 {
		t.Fatalf("expected target marking to be revoked on seal, count=%d", targetMarkingStillThere)
	}

	// 5. Seal campaign #2 under GM profile (SM3) and verify PrevReceiptHash chains directly to campaign #1!
	t.Setenv(ontocrypto.EnvProfile, string(ontocrypto.ProfileGM))
	det2, err := svc.CreateAccessReviewCampaign(ctx, orgA, "recert_reviewer_a", CreateAccessReviewCampaignInput{
		Name:        "SM3 Chained Follow-Up Recertification",
		ScopeKind:   "MARKING",
		ScopeTarget: mA.Name,
	})
	if err != nil {
		t.Fatalf("CreateAccessReviewCampaign #2: %v", err)
	}
	for _, it := range det2.Items {
		if _, err := svc.DecideAccessReviewItem(ctx, orgA, det2.Campaign.ID, it.ID, targetIdentity, "KEEP", "confirmed"); err != nil {
			t.Fatalf("decide campaign #2 item: %v", err)
		}
	}
	sealed2, err := svc.SealAccessReviewCampaign(ctx, orgA, det2.Campaign.ID, "recert_target_a")
	if err != nil {
		t.Fatalf("SealAccessReviewCampaign #2: %v", err)
	}
	if sealed2.Campaign.HashAlgorithm != "SM3" || sealed2.Campaign.PrevReceiptHash != sealed1.Campaign.ReceiptHash || len(sealed2.Campaign.ReceiptHash) != 64 {
		t.Fatalf("expected SM3 receipt chained to %s, got alg=%s prev=%s hash=%s",
			sealed1.Campaign.ReceiptHash, sealed2.Campaign.HashAlgorithm, sealed2.Campaign.PrevReceiptHash, sealed2.Campaign.ReceiptHash)
	}
}
