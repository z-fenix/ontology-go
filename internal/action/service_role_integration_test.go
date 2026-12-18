//go:build integration

package action

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

// Services log in with a role that row-level security applies to. Looking up objects and earlier runs must name the
// organization to the database, or everything outside the default organization stays invisible.
func TestIntegrationRepeatedRequestsInAnotherOrganization(t *testing.T) {
	ctx, admin, e, _ := integrationEngine(t)
	pool := tenanttest.ServicePool(t, admin, "onto_action_test", "obj", "edits", "oms", "obj_history")

	ctx = tenant.WithOrg(ctx, "org_a")
	store := objstore.New(pool)
	e.Objects, e.Committer = store, NewPGCommitter(pool, store)
	ont := loadOntology(t)
	if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Technician", PK: "T-1"}, Changes: map[string]any{"name": "Lee", "email": "lee@x"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
				Changes: map[string]any{"summary": "check", "status": "OPEN", "tailNumber": "B-1234", "priority": 3}},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	req := assign("WO-1")
	req.IdempotencyKey = "repeat"
	first, err := e.Apply(ctx, req)
	if err != nil {
		t.Fatalf("first request: %v", err)
	}
	again, err := e.Apply(ctx, req)
	if err != nil || again.ActionRID != first.ActionRID {
		t.Fatalf("repeated request = %+v, %v; want the result of %s", again, err, first.ActionRID)
	}
	if o, err := store.Get(ctx, ont, objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}); err != nil || o.Props["status"] != "IN_PROGRESS" {
		t.Errorf("object after the action = %+v, %v", o, err)
	}
}

// The history of actions, the write-back of a run and the search for stuck runs reach every organization, each with
// its own rows only.
func TestIntegrationRunsOfAnotherOrganization(t *testing.T) {
	ctx, admin, _, _ := integrationEngine(t)
	if _, err := admin.Exec(ctx, `INSERT INTO iam.organization (id, name, display_name) VALUES ('org_a', 'org_a', 'A'), ('org_b', 'org_b', 'B')
ON CONFLICT (id) DO UPDATE SET status = 'ACTIVE'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(ctx, `DELETE FROM iam.organization WHERE id IN ('org_a', 'org_b')`) })
	pool := tenanttest.ServicePool(t, admin, "onto_action_test", "obj", "edits", "oms", "obj_history", "iam")
	ont := loadOntology(t)
	c := NewPGCommitter(pool, objstore.New(pool))
	for _, org := range []string{"default", "org_a", "org_b"} {
		if err := c.Reserve(tenant.WithOrg(ctx, org), &CommitInput{Ontology: ont, ActionRID: "ri.action." + org, ActionType: "assignLocal",
			Actor: Actor{ID: "alice", OrgID: org, Kind: ActorUser}, Result: &ApplyResult{},
			Effects: []PlannedEffect{{Kind: EffectNotify, Name: "tell", Mode: ModeSideEffect, NotifyTo: "ops"}}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := admin.Exec(ctx, `UPDATE edits.action_run SET updated_at = now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	stuck, err := c.StuckRuns(ctx, time.Minute, 10)
	if err != nil || len(stuck) != 3 || stuck[1] != (StuckRun{"ri.action.org_a", SweepWriteback, "org_a"}) {
		t.Fatalf("stuck runs = %+v, %v, want one of each organization", stuck, err)
	}

	const rid = "ri.action.org_a"
	inOrg := tenant.WithOrg(ctx, "org_a")
	if p, err := c.LoadPlan(inOrg, rid); err != nil || p.Actor.OrgID != "org_a" {
		t.Errorf("plan = %+v, %v", p, err)
	}
	if err := c.RecordEffect(inOrg, rid, EffectAttempt{Kind: EffectWebhook, Name: "erp", Mode: ModeWriteback, Attempt: 1, Status: "SUCCEEDED"}); err != nil {
		t.Errorf("record the write-back: %v", err)
	}
	if done, err := c.EffectSucceeded(inOrg, rid, "erp", ModeWriteback); err != nil || !done {
		t.Errorf("recorded write-back is done = %v, %v", done, err)
	}
	if err := c.MarkRun(inOrg, rid, StatusFailed, "WRITEBACK_FAILED", "no answer"); err != nil {
		t.Error(err)
	}
	run, err := c.GetRun(inOrg, rid)
	if err != nil || run == nil || run.Status != StatusFailed || len(run.SideEffects) != 1 {
		t.Errorf("run = %+v, %v, want it failed with one effect", run, err)
	}
	for org, want := range map[string]int{"default": 1, "org_a": 1, "org_none": 0} {
		if runs, _, err := c.ListRuns(tenant.WithOrg(ctx, org), RunFilter{}); err != nil || len(runs) != want {
			t.Errorf("%s lists %d runs (%v), want %d", org, len(runs), err, want)
		}
	}
	if err := c.TouchRun(tenant.WithOrg(ctx, "org_b"), stuck[2]); err != nil {
		t.Fatal(err)
	}
	if stuck, err = c.StuckRuns(context.Background(), time.Minute, 10); err != nil || len(stuck) != 1 || stuck[0].Org != "default" {
		t.Errorf("stuck runs = %+v, %v, want that of the default organization", stuck, err)
	}
}
