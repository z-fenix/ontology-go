//go:build integration

package pipeline

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationTriggerSubscriptionCooldownQueuingAutoFiresAfterWindow(t *testing.T) {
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

	const ontName = "cooldown_queue_ont"
	const orgID = "org_cooldown_test"
	orgCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgID), true)

	defer func() {
		_ = tenant.WithTx(orgCtx, pool, func(tx pgx.Tx) error {
			_, _ = tx.Exec(orgCtx, `DELETE FROM pipeline.orchestration_event WHERE ontology = $1`, ontName)
			_, _ = tx.Exec(orgCtx, `DELETE FROM pipeline.trigger_subscription WHERE ontology = $1`, ontName)
			_, _ = tx.Exec(orgCtx, `DELETE FROM pipeline.definition WHERE ontology = $1`, ontName)
			_, _ = tx.Exec(orgCtx, `DELETE FROM pipeline.dataset WHERE ontology = $1`, ontName)
			return nil
		})
	}()

	// Seed upstream Iceberg dataset, active downstream pipeline, and trigger subscription with 60s cooldown.
	if err := tenant.WithTx(orgCtx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(orgCtx, `
INSERT INTO pipeline.dataset (id, org_id, ontology, name, catalog_namespace, table_name, branch_snapshots)
VALUES ('ds_cool_1', $1, $2, 'orders_raw', 'mro_ns', 'orders_raw', '{"main": 101}'::jsonb)`, orgID, ontName); err != nil {
			return err
		}
		if _, err := tx.Exec(orgCtx, `
INSERT INTO pipeline.definition (id, org_id, ontology, api_name, display_name, status, nodes, edges)
VALUES ('pipe_cool_1', $1, $2, 'ordersClean', 'Orders Clean', 'ACTIVE', '[]'::jsonb, '[]'::jsonb)`, orgID, ontName); err != nil {
			return err
		}
		if _, err := tx.Exec(orgCtx, `
INSERT INTO pipeline.trigger_subscription
  (id, org_id, ontology, downstream_pipeline_id, upstream_kind, upstream_name, upstream_branch, debounce_seconds, enabled)
VALUES ('tsub_cool_1', $1, $2, 'pipe_cool_1', 'ICEBERG_DATASET', 'orders_raw', 'main', 60, true)`, orgID, ontName); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed cooldown fixtures: %v", err)
	}

	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	orch := NewOrchestrator(pool, nil, nil)
	orch.NowFn = func() time.Time { return now }
	ont := &spec.CompiledOntology{APIName: ontName}

	// 1. First snapshot (101) fires immediately.
	n1, err := orch.ReconcileTriggerSubscriptions(orgCtx, ont)
	if err != nil || n1 != 1 {
		t.Fatalf("first reconcile: enqueued=%d err=%v", n1, err)
	}

	// 2. Snapshot 102 arrives 10s later (inside 60s cooldown): MUST queue pending_after_cooldown=true, NOT drop or fire early!
	now = now.Add(10 * time.Second)
	if err := tenant.WithTx(orgCtx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(orgCtx, `UPDATE pipeline.dataset SET branch_snapshots = '{"main": 102}'::jsonb WHERE id = 'ds_cool_1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	n2, err := orch.ReconcileTriggerSubscriptions(orgCtx, ont)
	if err != nil || n2 != 0 {
		t.Fatalf("reconcile inside cooldown: want 0 enqueued, got %d err=%v", n2, err)
	}
	subs, err := orch.ListTriggerSubscriptions(orgCtx, ontName)
	if err != nil || len(subs) != 1 {
		t.Fatalf("ListTriggerSubscriptions: %+v err=%v", subs, err)
	}
	if !subs[0].PendingAfterCooldown || subs[0].PendingEventToken != "snap:102" {
		t.Fatalf("expected pending_after_cooldown=true & pending_event_token=snap:102, got %+v", subs[0])
	}

	// 3. Snapshot 103 supersedes 102 while still in cooldown (at +30s): pending token updates to snap:103.
	now = now.Add(20 * time.Second)
	if err := tenant.WithTx(orgCtx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(orgCtx, `UPDATE pipeline.dataset SET branch_snapshots = '{"main": 103}'::jsonb WHERE id = 'ds_cool_1'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	n3, err := orch.ReconcileTriggerSubscriptions(orgCtx, ont)
	if err != nil || n3 != 0 {
		t.Fatalf("reconcile #3 inside cooldown: want 0 enqueued, got %d err=%v", n3, err)
	}

	// 4. Advance past 60s cooldown (+65s from initial trigger): queued snap:103 automatically dispatches and clears pending_after_cooldown!
	now = now.Add(35 * time.Second)
	n4, err := orch.ReconcileTriggerSubscriptions(orgCtx, ont)
	if err != nil || n4 != 1 {
		t.Fatalf("reconcile after cooldown expiry: want 1 enqueued, got %d err=%v", n4, err)
	}
	subsAfter, err := orch.ListTriggerSubscriptions(orgCtx, ontName)
	if err != nil || len(subsAfter) != 1 {
		t.Fatalf("ListTriggerSubscriptions after expiry: %+v err=%v", subsAfter, err)
	}
	if subsAfter[0].PendingAfterCooldown || subsAfter[0].PendingEventToken != "" || subsAfter[0].LastEventToken != "snap:103" {
		t.Fatalf("expected pending cleared and last_event_token=snap:103, got %+v", subsAfter[0])
	}
}
