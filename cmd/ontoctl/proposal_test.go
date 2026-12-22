package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

const proposalBase = "/api/v1/ontologies/mro/proposals"

func TestProposalLifecycleCommands(t *testing.T) {
	t.Setenv("ONTO_TOKEN", "tok")
	propJSON := map[string]any{
		"id": "pr_001", "number": 1, "ontology": "mro", "sourceBranch": "feat-safety",
		"targetBranch": "main", "title": "Add safety score", "status": "IN_REVIEW",
		"authorId": "alice", "sourceHeadVersion": 2, "baseMainVersion": 1,
	}
	srv, f := newFakeBranchOMS(t, map[string]func() (int, any){
		"POST " + proposalBase: reply(http.StatusCreated, propJSON),
		"GET " + proposalBase:  reply(http.StatusOK, map[string]any{"proposals": []any{propJSON}}),
		"GET " + proposalBase + "/pr_001": reply(http.StatusOK, map[string]any{
			"proposal":          propJSON,
			"canMerge":          true,
			"approvalsCount":    1,
			"requiredApprovals": 1,
			"checks": []any{
				map[string]any{"name": "compile_diagnostics", "status": "PASS", "summary": "0 errors"},
				map[string]any{"name": "merge_conflicts", "status": "PASS", "summary": "no conflicts"},
			},
			"reviews": []any{
				map[string]any{"id": "rev_1", "reviewerId": "bob", "decision": "APPROVE", "branchHeadVersion": 2},
			},
			"globalDiff": map[string]any{
				"ontology": "mro", "branch": "feat-safety", "mainVersion": 1, "headVersion": 2,
				"changeset":             map[string]any{"changes": []any{map[string]any{"kind": "add_property", "path": "objectTypes.WorkOrder.properties.safetyScore"}}},
				"pipelines":             []any{map[string]any{"assetKind": "PIPELINE", "name": "ingest_wo", "changeKind": "MODIFIED"}},
				"linkedIcebergDatasets": []any{"wo_gold"},
			},
		}),
		"POST " + proposalBase + "/pr_001/submit": reply(http.StatusOK, propJSON),
		"POST " + proposalBase + "/pr_001/reviews": reply(http.StatusCreated, map[string]any{
			"id": "rev_1", "reviewerId": "bob", "decision": "APPROVE", "branchHeadVersion": 2,
		}),
		"POST " + proposalBase + "/pr_001/comments": reply(http.StatusCreated, map[string]any{
			"id": "cmt_1", "authorId": "bob", "anchorKind": "FILE", "body": "LGTM", "status": "OPEN",
		}),
		"POST " + proposalBase + "/pr_001/merge": reply(http.StatusOK, map[string]any{
			"proposal":     map[string]any{"id": "pr_001", "status": "MERGED"},
			"publish":      map[string]any{"version": 2, "status": "ACTIVE"},
			"checkpointId": "chk_123",
		}),
		"POST " + proposalBase + "/pr_001/promote-iceberg": reply(http.StatusOK, map[string]any{
			"promoted": []any{"wo_gold"},
		}),
		"POST " + proposalBase + "/pr_001/close": reply(http.StatusOK, map[string]any{
			"id": "pr_001", "status": "CLOSED",
		}),
	})

	out, err := run("proposal", "create", "feat-safety", "--title", "Add safety score", "--promote-iceberg", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "created proposal #1 pr_001 (IN_REVIEW)") {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if f.calls[0].body["sourceBranch"] != "feat-safety" || f.calls[0].body["promoteIcebergBranches"] != true {
		t.Fatalf("unexpected create body: %+v", f.calls[0].body)
	}
	out, err = run("proposal", "list", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "pr_001") || !strings.Contains(out, "feat-safety") {
		t.Fatalf("list: %v\n%s", err, out)
	}
	out, err = run("proposal", "show", "pr_001", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "compile_diagnostics") || !strings.Contains(out, "ingest_wo") || !strings.Contains(out, "wo_gold") {
		t.Fatalf("show: %v\n%s", err, out)
	}
	out, err = run("proposal", "submit", "pr_001", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "submitted proposal pr_001 (IN_REVIEW)") {
		t.Fatalf("submit: %v\n%s", err, out)
	}
	out, err = run("proposal", "review", "pr_001", "--decision", "approve", "--body", "looks good", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "recorded APPROVE review rev_1") {
		t.Fatalf("review: %v\n%s", err, out)
	}
	out, err = run("proposal", "comment", "pr_001", "--body", "LGTM", "--file-path", "object-types/wo.yaml", "--line", "12", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "added comment cmt_1") {
		t.Fatalf("comment: %v\n%s", err, out)
	}
	out, err = run("proposal", "merge", "pr_001", "--ack-breaking", "--justification", "approved", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "merged proposal pr_001 -> main version 2") || !strings.Contains(out, "checkpoint: chk_123") {
		t.Fatalf("merge: %v\n%s", err, out)
	}
	out, err = run("proposal", "promote-iceberg", "pr_001", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "promoted 1 iceberg dataset(s)") {
		t.Fatalf("promote-iceberg: %v\n%s", err, out)
	}
	out, err = run("proposal", "close", "pr_001", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "closed proposal pr_001 (CLOSED)") {
		t.Fatalf("close: %v\n%s", err, out)
	}
	if len(f.calls) != 9 {
		t.Fatalf("expected 9 HTTP calls, got %d", len(f.calls))
	}
}

func TestBranchSyncGlobalDiffAndProtection(t *testing.T) {
	srv, _ := newFakeBranchOMS(t, map[string]func() (int, any){
		"POST " + branchBase + "/feat-a/sync-main": reply(http.StatusOK, map[string]any{
			"ontology": "mro", "branch": "feat-a", "mainVersion": 5, "baseVersion": 5, "headVersion": 6,
		}),
		"POST " + branchBase + "/feat-conflict/sync-main": reply(http.StatusConflict, map[string]any{
			"ontology": "mro", "branch": "feat-conflict", "mainVersion": 5,
			"conflicts": []any{map[string]any{"path": "object-types/wo.yaml", "base": "a", "ours": "b", "theirs": "c"}},
		}),
		"GET " + branchBase + "/feat-a/global-diff": reply(http.StatusOK, map[string]any{
			"ontology": "mro", "branch": "feat-a", "mainVersion": 5, "headVersion": 6,
			"pipelines": []any{map[string]any{"assetKind": "PIPELINE", "name": "sync_wo", "changeKind": "ADDED"}},
			"runtimes":  []any{map[string]any{"assetKind": "FUNCTION_RUNTIME", "name": "ts", "changeKind": "MODIFIED"}},
			"codeRules": []any{map[string]any{"assetKind": "CODE_RULE", "name": "wo_code", "changeKind": "MODIFIED"}},
		}),
		"GET /api/v1/ontologies/mro/branch-protection": reply(http.StatusOK, map[string]any{
			"ontology": "mro", "mode": "PROTECTED", "minApprovals": 2, "minApprovalsForBreaking": 2,
		}),
		"PUT /api/v1/ontologies/mro/branch-protection": reply(http.StatusOK, map[string]any{
			"ontology": "mro", "mode": "PROTECTED", "minApprovals": 2, "minApprovalsForBreaking": 3,
		}),
	})

	out, err := run("branch", "sync", "feat-a", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "synced branch feat-a with main v5") {
		t.Fatalf("sync: %v\n%s", err, out)
	}
	out, err = run("branch", "sync", "feat-conflict", "--oms", srv.URL)
	if !errors.Is(err, errFailed) || !strings.Contains(out, "CONFLICT object-types/wo.yaml") {
		t.Fatalf("sync conflict: %v\n%s", err, out)
	}
	out, err = run("branch", "global-diff", "feat-a", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "sync_wo") || !strings.Contains(out, "wo_code") {
		t.Fatalf("global-diff: %v\n%s", err, out)
	}
	out, err = run("branch", "protection", "get", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "mode=PROTECTED") || !strings.Contains(out, "minApprovals=2") {
		t.Fatalf("protection get: %v\n%s", err, out)
	}
	out, err = run("branch", "protection", "set", "--mode", "PROTECTED", "--min-approvals", "2", "--min-approvals-breaking", "3", "--oms", srv.URL)
	if err != nil || !strings.Contains(out, "minApprovalsForBreaking=3") {
		t.Fatalf("protection set: %v\n%s", err, out)
	}
}
