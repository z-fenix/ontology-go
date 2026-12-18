//go:build integration

package oms

import "testing"

// TestBranchLifecycle: publish v1 to main, fork a branch, publish an additive change to the
// branch, merge it (no conflicts: main did not move), then exercise the conflicting case.
func TestBranchLifecycle(t *testing.T) {
	ctx, _, svc, store := setup(t)

	v1, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c1", Actor: "u", Files: files(woYAML(""))})
	if err != nil || v1.Version != 1 {
		t.Fatalf("publish v1: %+v, %v", v1, err)
	}

	b, err := svc.CreateBranch(ctx, "mro", "feature-x", "alice")
	if err != nil {
		t.Fatalf("create branch: %v", err)
	}
	if b.BaseVersion != 1 || b.HeadVersion != 1 || b.Status != "OPEN" || b.CreatedAt.IsZero() {
		t.Fatalf("branch = %+v", b)
	}
	if _, err := svc.CreateBranch(ctx, "mro", "feature-x", "alice"); err == nil {
		t.Error("creating the same branch twice must fail")
	}
	if _, err := svc.CreateBranch(ctx, "mro", "main", "alice"); err == nil {
		t.Error("a branch named main must be rejected")
	}

	// Publish an additive property to the branch; main is untouched.
	bres, err := svc.PublishBranch(ctx, "mro", "feature-x", files(woYAML("    note: { type: string }\n")), "alice")
	if err != nil {
		t.Fatalf("publish branch: %v", err)
	}
	if bres.Version != 2 || bres.Status != StatusActive {
		t.Fatalf("branch publish = %+v", bres)
	}
	var exists bool
	store.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='obj' AND table_name='mro__work_order' AND column_name='note')`).Scan(&exists)
	if exists {
		t.Error("a branch publish must never touch obj.* DDL")
	}

	cs, err := svc.DiffBranch(ctx, "mro", "feature-x")
	if err != nil || len(cs.Changes) == 0 {
		t.Fatalf("diff branch = %+v, %v", cs, err)
	}

	mres, err := svc.MergeBranch(ctx, "mro", "feature-x", "alice")
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if len(mres.Conflicts) != 0 || mres.Publish == nil || mres.Publish.Version != 2 || mres.Publish.Status != StatusActive {
		t.Fatalf("merge result = %+v", mres)
	}
	store.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='obj' AND table_name='mro__work_order' AND column_name='note')`).Scan(&exists)
	if !exists {
		t.Error("the merge's Publish must apply DDL like any other main publish")
	}
	merged, err := svc.store.GetBranch(ctx, "mro", "feature-x")
	if err != nil || merged.Status != "MERGED" || merged.MergedVersion == nil || *merged.MergedVersion != 2 {
		t.Fatalf("branch after merge = %+v, %v", merged, err)
	}
	if _, err := svc.PublishBranch(ctx, "mro", "feature-x", files(woYAML("")), "alice"); err == nil {
		t.Error("a merged branch must not accept further publishes")
	}
}

// TestBranchMergeConflict: main and the branch both change the same file differently since the
// branch's base, so the merge must report a conflict and must not touch main.
func TestBranchMergeConflict(t *testing.T) {
	ctx, _, svc, store := setup(t)
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c1", Actor: "u", Files: files(woYAML(""))}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBranch(ctx, "mro", "feature-x", "alice"); err != nil {
		t.Fatal(err)
	}
	// Main moves on: adds property "mainNote".
	mainV2, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c2", Actor: "u",
		Files: files(woYAML("    mainNote: { type: string }\n"))})
	if err != nil || mainV2.Version != 2 {
		t.Fatalf("main v2: %+v, %v", mainV2, err)
	}
	// The branch independently adds "branchNote" to the same file.
	if _, err := svc.PublishBranch(ctx, "mro", "feature-x", files(woYAML("    branchNote: { type: string }\n")), "alice"); err != nil {
		t.Fatal(err)
	}
	mres, err := svc.MergeBranch(ctx, "mro", "feature-x", "alice")
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if len(mres.Conflicts) != 1 || mres.Conflicts[0].Path != "wo.yaml" || mres.Publish != nil {
		t.Fatalf("merge result = %+v", mres)
	}
	active, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil || active.Version != 2 {
		t.Errorf("main must be untouched by a conflicting merge: active = %+v, %v", active, err)
	}
	stillOpen, err := svc.store.GetBranch(ctx, "mro", "feature-x")
	if err != nil || stillOpen.Status != "OPEN" {
		t.Errorf("a conflicting merge must leave the branch OPEN: %+v, %v", stillOpen, err)
	}
}

// TestBranchNoStoredSource: branching from a version published before the file-storing change
// (simulated by inserting a version row directly, bypassing Publish) must fail clearly rather
// than silently forking an empty ontology.
func TestBranchNoStoredSource(t *testing.T) {
	ctx, pool, svc, _ := setup(t)
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c1", Actor: "u", Files: files(woYAML(""))}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM oms.ontology_version_file WHERE ontology = 'mro'`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateBranch(ctx, "mro", "feature-x", "alice"); err == nil {
		t.Error("branching from a version with no stored files must fail")
	}
}

// TestBranchClose: a closed branch keeps its history but accepts no publish, merge or second close.
func TestBranchClose(t *testing.T) {
	ctx, _, svc, _ := setup(t)
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c1", Actor: "u", Files: files(woYAML(""))}); err != nil {
		t.Fatalf("publish v1: %v", err)
	}
	if _, err := svc.CreateBranch(ctx, "mro", "abandon-me", "alice"); err != nil {
		t.Fatalf("create branch: %v", err)
	}
	got, err := svc.GetBranch(ctx, "mro", "abandon-me")
	if err != nil || got.Status != "OPEN" {
		t.Fatalf("get branch = %+v, %v", got, err)
	}
	closed, err := svc.CloseBranch(ctx, "mro", "abandon-me")
	if err != nil || closed.Status != "CLOSED" {
		t.Fatalf("close = %+v, %v", closed, err)
	}
	if again, _ := svc.GetBranch(ctx, "mro", "abandon-me"); again == nil || again.Status != "CLOSED" || again.HeadVersion != 1 {
		t.Errorf("after close = %+v", again)
	}
	if _, err := svc.CloseBranch(ctx, "mro", "abandon-me"); err == nil {
		t.Error("closing a closed branch must fail (BRANCH_NOT_OPEN)")
	}
	if _, err := svc.PublishBranch(ctx, "mro", "abandon-me", files(woYAML("    note: { type: string }\n")), "alice"); err == nil {
		t.Error("a closed branch must not accept publishes")
	}
	if _, err := svc.MergeBranch(ctx, "mro", "abandon-me", "alice"); err == nil {
		t.Error("a closed branch must not merge")
	}
	if _, err := svc.GetBranch(ctx, "mro", "nope"); err == nil {
		t.Error("an unknown branch must be NOT_FOUND")
	}
	if _, err := svc.CloseBranch(ctx, "mro", "nope"); err == nil {
		t.Error("closing an unknown branch must be NOT_FOUND")
	}
}
