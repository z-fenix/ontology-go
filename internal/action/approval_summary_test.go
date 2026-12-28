package action

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestApprovalCommentValidationAndCrossOntologySummary(t *testing.T) {
	store := NewMemApprovalStore()
	dels := NewMemApprovalDelegationStore()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	eng := &Engine{
		Approvals:   store,
		Delegations: dels,
		Now:         func() time.Time { return now },
	}
	ctx := tenant.WithOrg(context.Background(), tenant.DefaultOrgID)
	req1 := &ApprovalRequest{
		ID:           "apr_supply_1",
		RID:          "ri.approval.supply.1",
		OrgID:        tenant.DefaultOrgID,
		Ontology:     "supply_chain",
		ActionType:   "expediteOrder",
		Status:       StatusPendingApproval,
		CurrentStage: 0,
		Stages: []RequestStage{
			{ApprovalStage: spec.ApprovalStage{Name: "ops_lead", ApproverGroups: []string{"supply_ops"}, RequiredApprovals: 1}},
		},
		Actor:     Actor{ID: "bob", OrgID: tenant.DefaultOrgID, Kind: ActorUser},
		CreatedAt: now.Add(-10 * time.Minute),
		UpdatedAt: now.Add(-10 * time.Minute),
	}
	req2 := &ApprovalRequest{
		ID:           "apr_mro_1",
		RID:          "ri.approval.mro.1",
		OrgID:        tenant.DefaultOrgID,
		Ontology:     "mro",
		ActionType:   "groundAircraft",
		Status:       StatusPendingApproval,
		CurrentStage: 0,
		Stages: []RequestStage{
			{ApprovalStage: spec.ApprovalStage{Name: "mro_lead", ApproverGroups: []string{"mro_approvers"}, RequiredApprovals: 1}},
		},
		Actor:     Actor{ID: "alice", OrgID: tenant.DefaultOrgID, Kind: ActorUser},
		CreatedAt: now.Add(-5 * time.Minute),
		UpdatedAt: now.Add(-5 * time.Minute),
	}
	if err := store.Create(ctx, req1); err != nil {
		t.Fatalf("create req1: %v", err)
	}
	if err := store.Create(ctx, req2); err != nil {
		t.Fatalf("create req2: %v", err)
	}

	// Empty rejection comment is refused with REJECTION_COMMENT_REQUIRED.
	approver := Actor{ID: "carol", OrgID: tenant.DefaultOrgID, Kind: ActorUser, Groups: []string{"supply_ops"}}
	if _, err := eng.DecideApproval(ctx, "supply_chain", "apr_supply_1", approver, "REJECT", "   "); err == nil || apperr.As(err).Code != "REJECTION_COMMENT_REQUIRED" {
		t.Fatalf("expected REJECTION_COMMENT_REQUIRED, got %v", err)
	}
	// Comment > 500 runes is refused with COMMENT_TOO_LONG.
	if _, err := eng.DecideApproval(ctx, "supply_chain", "apr_supply_1", approver, "REJECT", strings.Repeat("意", 501)); err == nil || apperr.As(err).Code != "COMMENT_TOO_LONG" {
		t.Fatalf("expected COMMENT_TOO_LONG, got %v", err)
	}

	// Cross-ontology listing via GET /api/v1/approvals returns both ontologies and total count.
	h := &Handler{
		Engine: eng,
		Identity: func(r *http.Request) (Actor, error) {
			var groups []string
			for _, g := range strings.Split(r.Header.Get("X-Onto-Groups"), ",") {
				if g = strings.TrimSpace(g); g != "" {
					groups = append(groups, g)
				}
			}
			return Actor{
				ID:     r.Header.Get("X-Onto-Actor"),
				OrgID:  tenant.DefaultOrgID,
				Kind:   ActorUser,
				Groups: groups,
			}, nil
		},
	}
	rec := httptest.NewRecorder()
	httpReq := httptest.NewRequest(http.MethodGet, "/api/v1/approvals", nil)
	httpReq.Header.Set("X-Onto-Actor", "alice")
	httpReq.Header.Set("X-Onto-Groups", "platform_admin")
	h.Routes().ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/approvals status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Total     int            `json:"total"`
		Approvals []ApprovalView `json:"approvals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode approvals: %v", err)
	}
	if payload.Total != 2 || len(payload.Approvals) != 2 {
		t.Fatalf("expected 2 cross-ontology approvals, got total=%d len=%d", payload.Total, len(payload.Approvals))
	}
	for _, av := range payload.Approvals {
		if av.ID == "apr_mro_1" {
			if av.CanDecide || len(av.CannotDecideReasons) == 0 || av.CannotDecideReasons[0] != "SELF_APPROVAL_FORBIDDEN" {
				t.Fatalf("expected SELF_APPROVAL_FORBIDDEN first for own request, got %+v", av)
			}
		}
		if len(av.CurrentStageAssignees) == 0 {
			t.Fatalf("expected currentStageAssignees populated on %s", av.ID)
		}
	}
}

func TestDelegationDurationCapNoAdminDelegationAndSerializedVoting(t *testing.T) {
	store := NewMemApprovalStore()
	dels := NewMemApprovalDelegationStore()
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	eng := &Engine{
		Approvals:   store,
		Delegations: dels,
		Now:         func() time.Time { return now },
	}
	ctx := tenant.WithOrg(context.Background(), tenant.DefaultOrgID)
	admin := Actor{ID: "alice", OrgID: tenant.DefaultOrgID, Kind: ActorUser, Groups: []string{"platform_admin", "sys_admin", "supply_ops"}}

	// Platform admin cannot create a delegation on behalf of another user.
	if _, err := eng.CreateApprovalDelegation(ctx, admin, CreateApprovalDelegationRequest{
		DelegatorID: "bob",
		DelegateID:  "carol",
		StartsAt:    now,
		EndsAt:      now.Add(48 * time.Hour),
	}); err == nil || apperr.As(err).Code != "DELEGATION_FORBIDDEN" {
		t.Fatalf("expected DELEGATION_FORBIDDEN when admin creates for someone else, got %v", err)
	}

	// Duration > 90 days is rejected.
	if _, err := eng.CreateApprovalDelegation(ctx, admin, CreateApprovalDelegationRequest{
		DelegateID: "carol",
		StartsAt:   now,
		EndsAt:     now.Add(91 * 24 * time.Hour),
	}); err == nil || apperr.As(err).Code != "DELEGATION_DURATION_EXCEEDED" {
		t.Fatalf("expected DELEGATION_DURATION_EXCEEDED, got %v", err)
	}

	// Valid delegation strips platform_admin/sys_admin so delegate only inherits supply_ops.
	del, err := eng.CreateApprovalDelegation(ctx, admin, CreateApprovalDelegationRequest{
		DelegateID: "carol",
		StartsAt:   now.Add(-time.Hour),
		EndsAt:     now.Add(7 * 24 * time.Hour),
		Reason:     "annual leave",
	})
	if err != nil {
		t.Fatalf("create valid delegation: %v", err)
	}
	if del.EffectiveStatus != DelegationStatusActive {
		t.Fatalf("expected ACTIVE effectiveStatus, got %q", del.EffectiveStatus)
	}
	for _, g := range del.DelegatorGroups {
		if g == "platform_admin" || g == "sys_admin" {
			t.Fatalf("platform_admin/sys_admin must not be stored in delegated groups: %v", del.DelegatorGroups)
		}
	}

	// Stage requiring finance_approvers (NOT supply_ops) must NOT be satisfied by carol via alice's platform_admin status.
	reqFinance := &ApprovalRequest{
		ID:           "apr_fin_1",
		RID:          "ri.approval.fin.1",
		OrgID:        tenant.DefaultOrgID,
		Ontology:     "supply_chain",
		ActionType:   "approveBudget",
		Status:       StatusPendingApproval,
		CurrentStage: 0,
		Stages: []RequestStage{
			{ApprovalStage: spec.ApprovalStage{Name: "finance", ApproverGroups: []string{"finance_approvers"}, RequiredApprovals: 1}},
		},
		Actor:     Actor{ID: "dave", OrgID: tenant.DefaultOrgID, Kind: ActorUser},
		CreatedAt: now,
		UpdatedAt: now,
	}
	_ = store.Create(ctx, reqFinance)
	carol := Actor{ID: "carol", OrgID: tenant.DefaultOrgID, Kind: ActorUser}
	view := eng.viewFor(ctx, carol, reqFinance)
	if view.CanDecide {
		t.Fatal("delegate must NOT inherit platform_admin standing to decide unrelated stages")
	}

	// Concurrent stage voting on a 2-approver stage must serialize cleanly without losing either vote.
	reqTwo := &ApprovalRequest{
		ID:           "apr_two_1",
		RID:          "ri.approval.two.1",
		OrgID:        tenant.DefaultOrgID,
		Ontology:     "supply_chain",
		ActionType:   "expediteOrder",
		Status:       StatusPendingApproval,
		CurrentStage: 0,
		Stages: []RequestStage{
			{ApprovalStage: spec.ApprovalStage{Name: "dual", ApproverGroups: []string{"supply_ops"}, RequiredApprovals: 2}},
			{ApprovalStage: spec.ApprovalStage{Name: "final", ApproverGroups: []string{"vp_ops"}, RequiredApprovals: 1}},
		},
		Actor:     Actor{ID: "dave", OrgID: tenant.DefaultOrgID, Kind: ActorUser},
		CreatedAt: now,
		UpdatedAt: now,
	}
	_ = store.Create(ctx, reqTwo)
	v1 := Actor{ID: "ops1", OrgID: tenant.DefaultOrgID, Kind: ActorUser, Groups: []string{"supply_ops"}}
	v2 := Actor{ID: "ops2", OrgID: tenant.DefaultOrgID, Kind: ActorUser, Groups: []string{"supply_ops"}}
	var wg sync.WaitGroup
	wg.Add(2)
	errs := make(chan error, 2)
	for _, voter := range []Actor{v1, v2} {
		go func(a Actor) {
			defer wg.Done()
			_, err := eng.DecideApproval(ctx, "supply_chain", "apr_two_1", a, "APPROVE", "ok")
			errs <- err
		}(voter)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent approval failed: %v", err)
		}
	}
	got, err := eng.GetApproval(ctx, "supply_chain", "apr_two_1")
	if err != nil {
		t.Fatalf("reload approval: %v", err)
	}
	if got.CurrentStage != 1 || len(got.Decisions) != 2 {
		t.Fatalf("expected stage 1 with 2 recorded decisions, got stage=%d decisions=%d", got.CurrentStage, len(got.Decisions))
	}
}
