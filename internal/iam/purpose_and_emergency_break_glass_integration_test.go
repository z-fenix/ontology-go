//go:build integration

package iam

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pquerna/otp/totp"

	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationPurposeBreakGlassAndRecertificationStrictRLS(t *testing.T) {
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
		orgA = "org_pbac_alpha"
		orgB = "org_pbac_beta"
	)

	cleanup := func() {
		for _, org := range []string{orgA, orgB} {
			octx := tenant.WithStrictRLS(tenant.WithOrg(ctx, org), true)
			_ = tenant.WithTx(octx, pool, func(tx pgx.Tx) error {
				_, _ = tx.Exec(octx, `DELETE FROM iam.access_review_item WHERE org_id = $1`, org)
				_, _ = tx.Exec(octx, `DELETE FROM iam.access_review_campaign WHERE org_id = $1`, org)
				_, _ = tx.Exec(octx, `DELETE FROM iam.emergency_access_session WHERE org_id = $1`, org)
				_, _ = tx.Exec(octx, `DELETE FROM iam.purpose_grant WHERE org_id = $1`, org)
				_, _ = tx.Exec(octx, `DELETE FROM iam.access_purpose WHERE org_id = $1`, org)
				return nil
			})
			_, _ = pool.Exec(ctx, `DELETE FROM iam.role_assignment WHERE role_id IN (SELECT id FROM iam.role WHERE org_id = $1)`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.role WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.user_group WHERE group_id IN (SELECT id FROM iam."group" WHERE org_id = $1)`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam."user" WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam."group" WHERE org_id = $1`, org)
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
	svc, err := NewService(ctx, store, box, nil, "http://127.0.0.1:8087", []string{"mro"})
	if err != nil {
		t.Fatalf("new iam service: %v", err)
	}

	for _, u := range []*User{
		{ID: "u_pbac_resp", OrgID: orgA, Username: "pbac_responder_a", DisplayName: "Responder A", Status: "ACTIVE", Attributes: map[string]any{"emergency_responder": true}},
		{ID: "u_pbac_rev", OrgID: orgA, Username: "pbac_reviewer_a", DisplayName: "Reviewer A", Status: "ACTIVE"},
		{ID: "u_pbac_target", OrgID: orgA, Username: "pbac_target_a", DisplayName: "Target A", Status: "ACTIVE"},
		{ID: "u_pbac_beta", OrgID: orgB, Username: "pbac_user_b", DisplayName: "User B", Status: "ACTIVE"},
	} {
		if err := store.UpsertUser(ctx, u); err != nil {
			t.Fatalf("upsert user %s: %v", u.ID, err)
		}
	}

	// 1. Strict RLS isolation on iam.access_purpose & iam.purpose_grant.
	pStore := NewPGPurposeStore(pool)
	if _, err := pStore.UpsertAccessPurpose(ctx, AccessPurpose{
		OrgID: orgA, Code: "CLINICAL_CARE", DisplayName: "Clinical Care", AllowedOntologies: []string{"mro"}, Status: "ACTIVE", CreatedBy: "pbac_reviewer_a",
	}); err != nil {
		t.Fatalf("upsert purpose orgA: %v", err)
	}
	if _, err := pStore.UpsertAccessPurpose(ctx, AccessPurpose{
		OrgID: orgB, Code: "BETA_ONLY", DisplayName: "Beta Only", AllowedOntologies: []string{"mro"}, Status: "ACTIVE", CreatedBy: "pbac_user_b",
	}); err != nil {
		t.Fatalf("upsert purpose orgB: %v", err)
	}
	listA, err := pStore.ListAccessPurposes(ctx, orgA)
	if err != nil || len(listA) != 1 || listA[0].Code != "CLINICAL_CARE" {
		t.Fatalf("orgA purposes strict RLS failed: list=%+v err=%v", listA, err)
	}
	listB, err := pStore.ListAccessPurposes(ctx, orgB)
	if err != nil || len(listB) != 1 || listB[0].Code != "BETA_ONLY" {
		t.Fatalf("orgB purposes strict RLS failed: list=%+v err=%v", listB, err)
	}

	// Grant CLINICAL_CARE to u_pbac_target (valid) and an already-expired grant to u_pbac_resp.
	future := time.Now().UTC().Add(4 * time.Hour)
	past := time.Now().UTC().Add(-2 * time.Minute)
	if _, err := pStore.UpsertPurposeGrant(ctx, PurposeGrant{
		OrgID: orgA, PurposeCode: "CLINICAL_CARE", SubjectType: "user", SubjectID: "u_pbac_target", ExpiresAt: &future, ApprovalRef: "CHG-701", GrantedBy: "pbac_reviewer_a",
	}); err != nil {
		t.Fatalf("grant future purpose: %v", err)
	}
	if _, err := pStore.UpsertPurposeGrant(ctx, PurposeGrant{
		OrgID: orgA, PurposeCode: "CLINICAL_CARE", SubjectType: "user", SubjectID: "u_pbac_resp", ExpiresAt: &past, ApprovalRef: "CHG-700", GrantedBy: "pbac_reviewer_a",
	}); err != nil {
		t.Fatalf("grant expired purpose: %v", err)
	}

	// 2. Expiring grant sweeper removes the expired purpose grant and retains the active one.
	swept, err := svc.SweepExpiredGrants(ctx, orgA)
	if err != nil {
		t.Fatalf("SweepExpiredGrants: %v", err)
	}
	if swept.PurposesRevoked != 1 {
		t.Fatalf("expected PurposesRevoked=1, got %+v", swept)
	}
	grantsA, err := pStore.ListPurposeGrants(ctx, orgA, "", "")
	if err != nil || len(grantsA) != 1 || grantsA[0].SubjectID != "u_pbac_target" {
		t.Fatalf("expected only active target grant after sweep, got %+v err=%v", grantsA, err)
	}

	// 3. Access Recertification campaign with scopeKind=PURPOSE_GRANT revokes target's grant on seal.
	det, err := svc.CreateAccessReviewCampaign(ctx, orgA, "pbac_reviewer_a", CreateAccessReviewCampaignInput{
		Name:      "Q4 PBAC Purpose Recertification",
		ScopeKind: "PURPOSE_GRANT",
	})
	if err != nil || len(det.Items) != 1 || det.Items[0].GrantKind != "PURPOSE_GRANT" {
		t.Fatalf("create PURPOSE_GRANT campaign failed: det=%+v err=%v", det, err)
	}
	revID, err := svc.ResolveIdentity(ctx, "u_pbac_rev")
	if err != nil {
		t.Fatalf("resolve reviewer: %v", err)
	}
	if _, err := svc.DecideAccessReviewItem(ctx, orgA, det.Campaign.ID, det.Items[0].ID, revID, "REVOKE", "Access no longer needed"); err != nil {
		t.Fatalf("decide REVOKE: %v", err)
	}
	if _, err := svc.SealAccessReviewCampaign(ctx, orgA, det.Campaign.ID, "pbac_reviewer_a"); err != nil {
		t.Fatalf("seal campaign: %v", err)
	}
	grantsAfterSeal, _ := pStore.ListPurposeGrants(ctx, orgA, "", "")
	if len(grantsAfterSeal) != 0 {
		t.Fatalf("expected PURPOSE_GRANT revoked upon campaign seal, still found %+v", grantsAfterSeal)
	}

	// 4. Break-Glass Emergency Access: MFA enroll -> activate -> RLS isolation -> revoke -> self-review blocked -> second-admin review.
	enroll, err := svc.startMFAEnrollment(ctx, "u_pbac_resp")
	if err != nil {
		t.Fatalf("startMFAEnrollment: %v", err)
	}
	code, err := totp.GenerateCode(enroll.Secret, time.Now().UTC())
	if err != nil {
		t.Fatalf("totp: %v", err)
	}
	if _, err := svc.confirmMFAEnrollment(ctx, "u_pbac_resp", code, "127.0.0.1", "it"); err != nil {
		t.Fatalf("confirmMFAEnrollment: %v", err)
	}

	sess, err := svc.ActivateEmergencyAccess(ctx, "u_pbac_resp", ActivateEmergencyAccessInput{
		IncidentTicket:  "INC-PG19-42",
		Justification:   "Production clinical outage requiring immediate audited emergency access",
		MFACode:         code,
		DurationMinutes: 30,
		GrantedPurposes: []string{"CLINICAL_CARE"},
	}, "127.0.0.1", "it")
	if err != nil {
		t.Fatalf("ActivateEmergencyAccess: %v", err)
	}
	// Cross-tenant RLS isolation: orgB must see 0 sessions!
	emgStore := NewPGEmergencyAccessStore(pool)
	sessB, err := emgStore.ListEmergencySessions(ctx, orgB)
	if err != nil || len(sessB) != 0 {
		t.Fatalf("RLS leak: orgB saw emergency sessions: %+v err=%v", sessB, err)
	}
	// RuntimePolicy exposes active Break-Glass session and purpose.
	pol, err := svc.RuntimePolicy(ctx)
	if err != nil {
		t.Fatalf("RuntimePolicy: %v", err)
	}
	if rt, ok := pol.EmergencySessions[orgA+":pbac_responder_a"]; !ok || rt.SessionID != sess.ID || !slices.Contains(rt.GrantedPurposes, "CLINICAL_CARE") {
		t.Fatalf("RuntimePolicy missing active Break-Glass session: %+v", pol.EmergencySessions)
	}

	// Revoke -> self-review rejected -> second-admin review succeeds.
	if _, err := svc.RevokeEmergencyAccess(ctx, orgA, sess.ID, "pbac_reviewer_a", "Incident resolved early", "127.0.0.1", "it"); err != nil {
		t.Fatalf("RevokeEmergencyAccess: %v", err)
	}
	respID, _ := svc.ResolveIdentity(ctx, "u_pbac_resp")
	if _, err := svc.ReviewEmergencyAccess(ctx, orgA, sess.ID, respID, "Attempting self review should be denied", "127.0.0.1", "it"); !errors.Is(err, errSelfReviewForbidden) {
		t.Fatalf("expected errSelfReviewForbidden on responder self-review, got %v", err)
	}
	reviewed, err := svc.ReviewEmergencyAccess(ctx, orgA, sess.ID, revID, "Verified all Break-Glass read/action logs cleanly.", "127.0.0.1", "it")
	if err != nil || reviewed.Status != EmergencyStatusReviewed {
		t.Fatalf("second-admin review failed: reviewed=%+v err=%v", reviewed, err)
	}
}
