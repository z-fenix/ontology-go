//go:build integration

package oms

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/apperr"
)

// TestProposalReviewProtectionAndStaleApprovalInvalidation verifies the full submit -> review ->
// self-approval block -> stale approval invalidation -> conflict sync/resolve -> merge lifecycle
// and main branch protection enforcement.
func TestProposalReviewProtectionAndStaleApprovalInvalidation(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	_, _ = pool.Exec(ctx, `TRUNCATE oms.branch_protection, oms.change_proposal, oms.proposal_review, oms.proposal_comment CASCADE`)

	// Publish initial v1 on main before enabling protection.
	if _, err := svc.Publish(ctx, PublishInput{
		Ontology: "mro", GitCommit: "v1", Actor: "alice",
		Files: files(woYAML("")),
	}); err != nil {
		t.Fatalf("publish v1: %v", err)
	}

	// Enable PROTECTED main branch policy with 1 min approval, no self-approval, stale dismissal.
	prot, err := svc.UpdateBranchProtection(ctx, "mro", BranchProtection{
		Mode:                    ProtectionProtected,
		MinApprovals:            1,
		MinApprovalsForBreaking: 1,
		RequireBreakingAck:      true,
		DisallowSelfApproval:    true,
		DismissStaleApprovals:   true,
		ContributorGroups:       []string{"developers"},
		ReviewerGroups:          []string{"architects"},
		MergerGroups:            []string{"sys_admin"},
		BypassGroups:            []string{"ci_bot"},
	}, "alice")
	if err != nil || prot.Mode != ProtectionProtected {
		t.Fatalf("UpdateBranchProtection: %+v, %v", prot, err)
	}

	// HTTP layer enforces MAIN_BRANCH_PROTECTED and PROPOSAL_REQUIRED when protected.
	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	doJSON := func(method, path, actor, groups string, body any) *http.Response {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp
	}

	// Direct main publish by owner (not in bypassGroups) is blocked with 409 MAIN_BRANCH_PROTECTED.
	resp := doJSON(http.MethodPost, "/api/v1/ontologies/mro/versions", "alice", "sys_admin", PublishInput{
		GitCommit: "direct-v2",
		Files:     files(woYAML("    directField: { type: string }\n")),
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("direct publish on protected main = %d, want 409", resp.StatusCode)
	}

	// Contributor (developer group) creates branch feat/warranty and saves additive field.
	resp = doJSON(http.MethodPost, "/api/v1/ontologies/mro/branches", "dev_bob", "developers", map[string]string{"name": "feat/warranty"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("developer create branch = %d, want 201", resp.StatusCode)
	}
	if _, err := svc.PublishBranch(ctx, "mro", "feat/warranty", files(woYAML("    warrantyNote: { type: string }\n")), "dev_bob"); err != nil {
		t.Fatalf("publish branch: %v", err)
	}

	// Direct branch merge is blocked with 409 PROPOSAL_REQUIRED.
	resp = doJSON(http.MethodPost, "/api/v1/ontologies/mro/branches/feat/warranty/merge", "alice", "sys_admin", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("direct branch merge on protected main = %d, want 409", resp.StatusCode)
	}

	// Create and submit proposal by dev_bob.
	prop, err := svc.CreateProposal(ctx, "mro", CreateProposalInput{
		Title:             "Add warrantyNote to WorkOrder",
		Description:       "Tracks vendor warranty remarks",
		SourceBranch:      "feat/warranty",
		SubmitImmediately: true,
	}, "dev_bob")
	if err != nil || prop.Status != ProposalInReview || prop.Number != 1 {
		t.Fatalf("CreateProposal: %+v, %v", prop, err)
	}

	// Add file-anchored comment and resolve it.
	cmt, err := svc.AddProposalComment(ctx, "mro", prop.ID, AddCommentInput{
		AnchorKind: AnchorFile,
		FilePath:   "wo.yaml",
		LineNumber: 12,
		Body:       "Please verify column naming",
	}, "arch_carol")
	if err != nil || cmt.Status != CommentOpen {
		t.Fatalf("AddProposalComment: %+v, %v", cmt, err)
	}
	resolved, err := svc.ResolveProposalComment(ctx, "mro", prop.ID, cmt.ID, "dev_bob")
	if err != nil || resolved.Status != CommentResolved {
		t.Fatalf("ResolveProposalComment: %+v, %v", resolved, err)
	}

	// Self-approval by dev_bob MUST fail with 403 SELF_APPROVAL_FORBIDDEN.
	_, err = svc.ReviewProposal(ctx, "mro", prop.ID, ReviewProposalInput{Decision: ReviewApprove, Body: "self ok"}, "dev_bob")
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusForbidden || ae.Code != "SELF_APPROVAL_FORBIDDEN" {
		t.Fatalf("expected 403 SELF_APPROVAL_FORBIDDEN, got %v", err)
	}

	// Reviewer arch_carol requests changes -> blocks merge.
	detail, err := svc.ReviewProposal(ctx, "mro", prop.ID, ReviewProposalInput{
		Decision: ReviewRequestChanges,
		Body:     "Rename or document field",
	}, "arch_carol")
	if err != nil || detail.Proposal.Status != ProposalChangesRequested || detail.CanMerge {
		t.Fatalf("after REQUEST_CHANGES: status=%s canMerge=%v err=%v", detail.Proposal.Status, detail.CanMerge, err)
	}

	// Reviewer approves -> proposal becomes APPROVED and CanMerge=true.
	detail, err = svc.ReviewProposal(ctx, "mro", prop.ID, ReviewProposalInput{
		Decision: ReviewApprove,
		Body:     "Looks good now",
	}, "arch_carol")
	if err != nil || detail.Proposal.Status != ProposalApproved || !detail.CanMerge || detail.ApprovalsCount != 1 {
		t.Fatalf("after APPROVE: status=%s canMerge=%v approvals=%d err=%v",
			detail.Proposal.Status, detail.CanMerge, detail.ApprovalsCount, err)
	}

	// New commit pushed to feat/warranty MUST invalidate stale approval and reset proposal to IN_REVIEW!
	if _, err := svc.PublishBranch(ctx, "mro", "feat/warranty",
		files(woYAML("    warrantyNote: { type: string }\n    warrantyCode: { type: string }\n")), "dev_bob"); err != nil {
		t.Fatalf("second branch commit: %v", err)
	}
	detail, err = svc.GetProposalDetail(ctx, "mro", prop.ID)
	if err != nil {
		t.Fatalf("GetProposalDetail after push: %v", err)
	}
	if detail.Proposal.Status != ProposalInReview || detail.ApprovalsCount != 0 || detail.StaleApprovalsCount != 1 || detail.CanMerge {
		t.Fatalf("expected stale approval invalidation: status=%s approvals=%d stale=%d canMerge=%v",
			detail.Proposal.Status, detail.ApprovalsCount, detail.StaleApprovalsCount, detail.CanMerge)
	}

	// Attempting merge while stale MUST return 409 APPROVALS_REQUIRED.
	_, err = svc.MergeProposal(ctx, "mro", prop.ID, MergeProposalInput{}, auth.Principal{ID: "alice", Groups: []string{"sys_admin"}})
	if !errors.As(err, &ae) || ae.Code != "APPROVALS_REQUIRED" {
		t.Fatalf("expected APPROVALS_REQUIRED on stale proposal, got %v", err)
	}

	// Simulate main advancing concurrently (bypassGroups = ci_bot) causing a conflict on wo.yaml!
	resp = doJSON(http.MethodPost, "/api/v1/ontologies/mro/versions", "ci_deployer", "sys_admin,ci_bot", PublishInput{
		GitCommit: "main-v2",
		Files:     files(woYAML("    mainField: { type: string }\n")),
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("ci_bot bypass publish = %d, want 201", resp.StatusCode)
	}

	// SyncBranchFromMain detects the 3-way conflict cleanly without mutating branch.
	syncRes, err := svc.SyncBranchFromMain(ctx, "mro", "feat/warranty", "dev_bob")
	if err != nil || len(syncRes.Conflicts) != 1 || syncRes.Conflicts[0].Path != "wo.yaml" {
		t.Fatalf("expected conflict on wo.yaml, got %+v, err=%v", syncRes, err)
	}

	// ResolveBranchConflicts rejects wrong ExpectedMainVersion with 409 MAIN_VERSION_CHANGED.
	_, err = svc.ResolveBranchConflicts(ctx, "mro", "feat/warranty", ResolveConflictsInput{
		ExpectedMainVersion: 1,
		Files:               files(woYAML("    mainField: { type: string }\n    warrantyNote: { type: string }\n")),
	}, "dev_bob")
	if !errors.As(err, &ae) || ae.Code != "MAIN_VERSION_CHANGED" {
		t.Fatalf("expected MAIN_VERSION_CHANGED, got %v", err)
	}

	// Resolve conflicts against main v2 cleanly.
	resolvedSync, err := svc.ResolveBranchConflicts(ctx, "mro", "feat/warranty", ResolveConflictsInput{
		ExpectedMainVersion: 2,
		Files:               files(woYAML("    mainField: { type: string }\n    warrantyNote: { type: string }\n    warrantyCode: { type: string }\n")),
	}, "dev_bob")
	if err != nil || resolvedSync.BaseVersion != 2 || len(resolvedSync.Conflicts) != 0 {
		t.Fatalf("ResolveBranchConflicts failed: %+v, err=%v", resolvedSync, err)
	}

	// Re-approve the reconciled head version, then merge via MergeProposal.
	detail, err = svc.ReviewProposal(ctx, "mro", prop.ID, ReviewProposalInput{
		Decision: ReviewApprove,
		Body:     "Conflict resolution verified",
	}, "arch_carol")
	if err != nil || !detail.CanMerge {
		t.Fatalf("re-approve after conflict resolution failed: canMerge=%v blocking=%v err=%v",
			detail.CanMerge, detail.BlockingReasons, err)
	}

	outcome, err := svc.MergeProposal(ctx, "mro", prop.ID, MergeProposalInput{
		Justification: "Routine additive warranty fields",
	}, auth.Principal{ID: "alice", Groups: []string{"sys_admin"}})
	if err != nil || outcome.Publish == nil || outcome.Publish.Version != 3 || outcome.Proposal.Status != ProposalMerged {
		t.Fatalf("MergeProposal failed: %+v, err=%v", outcome, err)
	}
	if outcome.CheckpointID == "" {
		t.Fatalf("expected checkpointId recorded for justified merge")
	}

	// Verify iam.checkpoint_event contains the ONTOLOGY_PROPOSAL_MERGE row.
	var ckScope, ckHash string
	if err := pool.QueryRow(ctx, `SELECT scope_kind, entry_hash FROM iam.checkpoint_event WHERE id = $1`, outcome.CheckpointID).Scan(&ckScope, &ckHash); err != nil {
		t.Fatalf("query checkpoint_event: %v", err)
	}
	if ckScope != "ONTOLOGY_PROPOSAL_MERGE" || len(ckHash) != 64 {
		t.Fatalf("unexpected checkpoint row: scope=%q hashLen=%d", ckScope, len(ckHash))
	}

	// Verify oms.studio_audit persisted all new proposal & protection governance actions cleanly.
	entries, err := store.ListStudioAudit(ctx, "mro", 50)
	if err != nil {
		t.Fatalf("ListStudioAudit: %v", err)
	}
	seenActions := map[string]bool{}
	for _, e := range entries {
		seenActions[e.Action] = true
	}
	for _, reqAction := range []string{"PROTECTION_UPDATE", "PROPOSAL_CREATE", "PROPOSAL_REVIEW", "BRANCH_CONFLICT_RESOLVED", "PROPOSAL_MERGE"} {
		if !seenActions[reqAction] {
			t.Fatalf("expected studio_audit action %q to be recorded; got %+v", reqAction, seenActions)
		}
	}
}

// TestProposalBreakingChangeRequiresHTTP428Ack verifies that breaking schema changes enforce
// HTTP 428 BREAKING_CHANGE_ACK_REQUIRED unless acknowledgeBreaking=true and justification are provided.
func TestProposalBreakingChangeRequiresHTTP428Ack(t *testing.T) {
	ctx, pool, svc, _ := setup(t)
	_, _ = pool.Exec(ctx, `TRUNCATE oms.branch_protection, oms.change_proposal, oms.proposal_review, oms.proposal_comment CASCADE`)

	if _, err := svc.Publish(ctx, PublishInput{
		Ontology: "mro", GitCommit: "v1", Actor: "alice",
		Files: files(woYAML("")),
	}); err != nil {
		t.Fatalf("publish v1: %v", err)
	}
	if _, err := svc.UpdateBranchProtection(ctx, "mro", BranchProtection{
		Mode:                    ProtectionProtected,
		MinApprovals:            1,
		MinApprovalsForBreaking: 1,
		RequireBreakingAck:      true,
		DisallowSelfApproval:    true,
		DismissStaleApprovals:   true,
	}, "alice"); err != nil {
		t.Fatalf("protection: %v", err)
	}
	if _, err := svc.CreateBranch(ctx, "mro", "feat/rename-status", "alice"); err != nil {
		t.Fatalf("create branch: %v", err)
	}
	breakingFiles := append(files(woRenamed), SourceFile{Path: "migrations.yaml", Content: renameMigrations})
	if _, err := svc.PublishBranch(ctx, "mro", "feat/rename-status", breakingFiles, "alice"); err != nil {
		t.Fatalf("publish breaking branch: %v", err)
	}
	prop, err := svc.CreateProposal(ctx, "mro", CreateProposalInput{
		Title:             "Rename status to state with backfill migration",
		SourceBranch:      "feat/rename-status",
		SubmitImmediately: true,
	}, "alice")
	if err != nil {
		t.Fatalf("create proposal: %v", err)
	}
	detail, err := svc.ReviewProposal(ctx, "mro", prop.ID, ReviewProposalInput{
		Decision: ReviewApprove,
		Body:     "Verified rename migration and downstream consumers",
	}, "carol")
	if err != nil || !detail.HasBreakingChanges {
		t.Fatalf("expected HasBreakingChanges=true, got %v (err=%v)", detail.HasBreakingChanges, err)
	}

	// Merge without breaking acknowledgement MUST return 428 BREAKING_CHANGE_ACK_REQUIRED.
	_, err = svc.MergeProposal(ctx, "mro", prop.ID, MergeProposalInput{}, auth.Principal{ID: "carol", Groups: []string{"sys_admin"}})
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusPreconditionRequired || ae.Code != "BREAKING_CHANGE_ACK_REQUIRED" {
		t.Fatalf("expected 428 BREAKING_CHANGE_ACK_REQUIRED, got %v", err)
	}

	// Merge WITH acknowledgement + justification succeeds and records checkpoint hash chain!
	out, err := svc.MergeProposal(ctx, "mro", prop.ID, MergeProposalInput{
		AcknowledgeBreaking: true,
		Justification:       "Approved scheduled migration renaming status to state",
	}, auth.Principal{ID: "carol", Groups: []string{"sys_admin"}})
	if err != nil || out.Proposal.Status != ProposalMerged || out.CheckpointID == "" {
		t.Fatalf("breaking merge with ack failed: %+v, err=%v", out, err)
	}
}
