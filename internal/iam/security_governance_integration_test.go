//go:build integration

package iam

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/tenant"
)

// TestIntegrationSecurityGovernanceRLSAndEgressExecution verifies PG 19 strict RLS isolation on
// iam.security_governance_policy and iam.security_change_request, self-approval blocking, and
// atomic cross-admin execution of an approved EGRESS_POLICY update against oms.egress_policy.
func TestIntegrationSecurityGovernanceRLSAndEgressExecution(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	ctx := context.Background()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	orgA := "org_secgov_a_" + suffix
	orgB := "org_secgov_b_" + suffix

	store := NewPGStore(pool)
	box, err := NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(ctx, store, box, nil, "http://127.0.0.1:8087", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Ensure orgA and orgB exist in iam.organization for FK/org checks.
	for _, oid := range []string{orgA, orgB} {
		if err := store.UpsertOrganization(ctx, &Organization{
			ID: oid, Name: oid, DisplayName: oid, Status: "ACTIVE",
			AccessTokenTTLS: 900, RefreshTokenTTLS: 86400, PasswordPolicy: DefaultPasswordPolicy(),
		}); err != nil {
			t.Fatalf("upsert org %s: %v", oid, err)
		}
	}
	defer func() {
		for _, oid := range []string{orgA, orgB} {
			_, _ = pool.Exec(ctx, `DELETE FROM iam.security_change_request WHERE org_id = $1`, oid)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.security_governance_policy WHERE org_id = $1`, oid)
			_, _ = pool.Exec(ctx, `DELETE FROM oms.egress_policy WHERE org_id = $1`, oid)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.organization WHERE id = $1`, oid)
		}
	}()

	pgGov := NewPGSecurityGovernanceStore(pool)
	if _, err := pgGov.UpsertPolicy(ctx, SecurityGovernancePolicy{
		OrgID:                          orgA,
		RequireDualApprovalForSecurity: true,
		ExportMaxRows:                  2500,
		ExportApprovalThresholdRows:    250,
		ExportRequire428OnSensitive:    true,
		UpdatedBy:                      "alice",
	}); err != nil {
		t.Fatalf("upsert policy orgA: %v", err)
	}

	// Strict RLS isolation: orgB must NOT see orgA's policy.
	polB, err := pgGov.GetPolicy(ctx, orgB)
	if err != nil {
		t.Fatalf("get policy orgB: %v", err)
	}
	if polB.RequireDualApprovalForSecurity || polB.ExportMaxRows != HardExportMaxRows {
		t.Fatalf("RLS leak: orgB saw non-default policy %+v", polB)
	}

	alice := &ResolvedIdentity{
		User:  &User{ID: "u-alice-" + suffix, OrgID: orgA, Username: "alice", Status: UserStatusActive},
		Roles: []string{"sys_admin"},
	}
	secAdmin := &ResolvedIdentity{
		User:  &User{ID: "u-sec-" + suffix, OrgID: orgA, Username: "secadmin", Status: UserStatusActive},
		Roles: []string{"sys_admin"},
	}

	// Submit EGRESS_POLICY change under Four-Eyes -> 202 PENDING.
	req, _, st, code, err := svc.SubmitSecurityChangeRequest(
		ctx, alice, orgA, SecChangeEgressPolicy, orgA,
		map[string]any{
			"mode":            secrets.EgressModeAllowList,
			"allowedHosts":    []string{"hooks.corp.example.com"},
			"blockPrivateIps": true,
			"requireHttps":    true,
		},
		"Restrict egress to hooks.corp.example.com",
		"Quarterly zero-trust egress hardening change CHG-991",
		"127.0.0.1", "integration-test",
	)
	if err != nil || st != http.StatusAccepted || req.Status != SecStatusPending {
		t.Fatalf("submit egress change: st=%d code=%s err=%v req=%+v", st, code, err, req)
	}

	// Strict RLS isolation: orgB cannot see orgA's pending change request.
	if _, err := pgGov.GetChangeRequest(ctx, orgB, req.ID); err == nil {
		t.Fatalf("RLS leak: orgB read orgA change request %s", req.ID)
	}
	listB, err := pgGov.ListChangeRequests(ctx, orgB, "", "", 50)
	if err != nil || len(listB) != 0 {
		t.Fatalf("RLS leak: orgB listed %d requests (err=%v)", len(listB), err)
	}

	// Self-approval by alice must return 403 SELF_APPROVAL_FORBIDDEN.
	_, _, st, code, err = svc.DecideSecurityChangeRequest(ctx, alice, orgA, req.ID, true, "self", "127.0.0.1", "test")
	if err == nil || st != http.StatusForbidden || code != "SELF_APPROVAL_FORBIDDEN" {
		t.Fatalf("expected 403 SELF_APPROVAL_FORBIDDEN, got st=%d code=%s err=%v", st, code, err)
	}

	// Second admin approves -> atomically persists oms.egress_policy for orgA!
	updated, _, st, code, err := svc.DecideSecurityChangeRequest(ctx, secAdmin, orgA, req.ID, true, "Approved CHG-991", "127.0.0.1", "test")
	if err != nil || st != http.StatusOK || updated.Status != SecStatusExecuted {
		t.Fatalf("secadmin approve egress: st=%d code=%s err=%v updated=%+v", st, code, err, updated)
	}
	egPol, err := secrets.NewEgressStore(pool).GetPolicy(tenant.WithOrg(ctx, orgA))
	if err != nil {
		t.Fatalf("get egress policy after approval: %v", err)
	}
	if egPol.Mode != secrets.EgressModeAllowList || len(egPol.AllowedHosts) != 1 || egPol.AllowedHosts[0] != "hooks.corp.example.com" {
		t.Fatalf("expected approved egress policy persisted, got %+v", egPol)
	}
}

// The database restricts the kinds of change requests as well; it has to know each kind that the service accepts.
func TestIntegrationEveryKindOfSecurityChangeCanBeStored(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	org := "org_seckinds_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	defer func() { _, _ = pool.Exec(ctx, `DELETE FROM iam.security_change_request WHERE org_id = $1`, org) }()
	for kind := range validSecurityChangeKinds {
		if _, err := NewPGSecurityGovernanceStore(pool).CreateChangeRequest(ctx, SecurityChangeRequest{
			OrgID: org, ChangeKind: kind, RequestedBy: "alice", Justification: "every kind", Status: SecStatusPending}); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
}
