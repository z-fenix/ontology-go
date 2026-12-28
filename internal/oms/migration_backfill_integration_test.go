//go:build integration

package oms

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/tenant"
)

func TestTransformPropertyDualTrackBackfillEditedSkipResumeAndStrictRLSIntegration(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	for _, q := range []string{
		`DROP SCHEMA IF EXISTS obj CASCADE`,
		`DELETE FROM oms.migration_backfill_job`,
		`DELETE FROM oms.applied_migration`,
		`DELETE FROM oms.ontology_version_file`,
		`DELETE FROM oms.ontology_version`,
		`DELETE FROM oms.branch`,
		`DELETE FROM oms.ontology`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}

	orgA := "org-mig-a"
	orgB := "org-mig-b"
	ctxA := tenant.WithOrg(ctx, orgA)
	ctxB := tenant.WithOrg(ctx, orgB)

	addOrganizations(t, ctx, pool, orgA, orgB)

	store := NewStore(pool)
	svc := NewService(store)
	// Configure low thresholds for fast deterministic testing: > 5 rows triggers async 3-row batches.
	svc.SetMigrationBackfillLimits(5, 3)
	worker := NewMigrationBackfillWorker(svc, pool)
	svc.SetMigrationBackfillWorker(worker)

	// 1. Publish v1 with WorkOrder (id, priority, priorityBand)
	v1Files := []SourceFile{
		{Path: "ontology.yaml", Content: "ontology:\n  apiName: mig_it\n  displayName: Migration IT\n"},
		{Path: "object-types.yaml", Content: `
objectTypes:
  - apiName: WorkOrder
    displayName: Work Order
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      priority: { type: integer, required: true }
      priorityBand: { type: string }
`},
	}
	res1, err := svc.Publish(ctxA, PublishInput{Ontology: "mig_it", Files: v1Files, Actor: "alice"})
	if err != nil || res1.Version != 1 {
		t.Fatalf("publish v1: res=%+v err=%v", res1, err)
	}

	// Seed 4 rows (<= syncLimit 5) with 1 manually edited row for priorityBand.
	for i := 1; i <= 4; i++ {
		pk := fmt.Sprintf("WO-%03d", i)
		edited := `{}`
		band := ""
		if i == 2 {
			edited = `{"priorityBand": "2026-12-26T00:00:00Z"}`
			band = "MANUAL_KEEP"
		}
		if _, err := pool.Exec(ctx, `INSERT INTO obj.mig_it__work_order ("_org_id", "_pk", "_rid", "id", "priority", "priority_band", "_edited_props")
VALUES ($1, $2, $3, $2, $4, $5, $6::jsonb)`, orgA, pk, "ri.wo."+pk, i, band, edited); err != nil {
			t.Fatalf("seed row %s: %v", pk, err)
		}
	}

	// 2. Publish v2 with transformProperty -> <= 5 rows executes synchronously inside publish tx,
	// skipping manually edited WO-002!
	v2Files := append(v1Files, SourceFile{
		Path: "migrations.yaml",
		Content: `
migrations:
  - type: transformProperty
    id: band_sync_v2
    objectType: WorkOrder
    property: priorityBand
    expr: 'object.priority <= 2 ? "URGENT" : "NORMAL"'
`,
	})
	res2, err := svc.Publish(ctxA, PublishInput{Ontology: "mig_it", Files: v2Files, Actor: "alice"})
	if err != nil {
		t.Fatalf("publish v2 sync transform: %v", err)
	}
	if len(res2.Migrations) != 1 || res2.Migrations[0].Details["mode"] != "SYNC" {
		t.Fatalf("expected SYNC transform step, got %+v", res2.Migrations)
	}

	checkBand := func(pk, want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `SELECT COALESCE("priority_band", '') FROM obj.mig_it__work_order WHERE "_org_id" = $1 AND "_pk" = $2`, orgA, pk).Scan(&got); err != nil {
			t.Fatalf("read %s: %v", pk, err)
		}
		if got != want {
			t.Fatalf("row %s: priority_band=%q want %q", pk, got, want)
		}
	}
	checkBand("WO-001", "URGENT")
	checkBand("WO-002", "MANUAL_KEEP") // manual edit strictly protected!
	checkBand("WO-003", "NORMAL")
	checkBand("WO-004", "NORMAL")

	// 3. Seed 5 more rows (total 9 > syncLimit 5) with WO-007 manually edited -> publish v3 enqueues ASYNC_BATCHED job!
	for i := 5; i <= 9; i++ {
		pk := fmt.Sprintf("WO-%03d", i)
		edited := `{}`
		band := ""
		if i == 7 {
			edited = `{"priorityBand": "2026-12-26T00:00:00Z"}`
			band = "MANUAL_LOCKED"
		}
		if _, err := pool.Exec(ctx, `INSERT INTO obj.mig_it__work_order ("_org_id", "_pk", "_rid", "id", "priority", "priority_band", "_edited_props")
VALUES ($1, $2, $3, $2, $4, $5, $6::jsonb)`, orgA, pk, "ri.wo."+pk, i, band, edited); err != nil {
			t.Fatalf("seed row %s: %v", pk, err)
		}
	}

	v3Files := append(v1Files, SourceFile{
		Path: "migrations.yaml",
		Content: `
migrations:
  - type: transformProperty
    id: band_async_v3
    objectType: WorkOrder
    property: priorityBand
    expr: 'object.priority <= 3 ? "P1_HIGH" : "P2_STANDARD"'
`,
	})
	res3, err := svc.Publish(ctxA, PublishInput{Ontology: "mig_it", Files: v3Files, Actor: "alice"})
	if err != nil {
		t.Fatalf("publish v3 async transform: %v", err)
	}
	if len(res3.Migrations) != 1 || res3.Migrations[0].Details["mode"] != "ASYNC_BATCHED" {
		t.Fatalf("expected ASYNC_BATCHED transform step, got %+v", res3.Migrations)
	}
	jobID, _ := res3.Migrations[0].Details["jobId"].(string)
	if jobID == "" {
		t.Fatalf("expected jobId in details: %+v", res3.Migrations[0].Details)
	}

	// Strict RLS isolation: orgB sees 0 backfill jobs.
	jobsB, err := svc.ListMigrationBackfillJobs(ctxB, "mig_it")
	if err != nil {
		t.Fatalf("list orgB jobs: %v", err)
	}
	if len(jobsB) != 0 {
		t.Fatalf("strict RLS violation: orgB saw %+v", jobsB)
	}

	// Simulate FAILED state mid-stream (at last_pk='WO-003') and verify ResumeMigrationBackfillJob continues cleanly!
	if err := tenant.WithTx(ctxA, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctxA, `UPDATE oms.migration_backfill_job SET status = 'FAILED', last_pk = 'WO-003', processed_rows = 2, skipped_edited_rows = 1, last_error = 'simulated crash' WHERE org_id = $1 AND id = $2`, orgA, jobID)
		return err
	}); err != nil {
		t.Fatalf("simulate failure: %v", err)
	}
	resumedJob, err := svc.ResumeMigrationBackfillJob(ctxA, "mig_it", jobID)
	if err != nil || resumedJob.Status != BackfillStatusPending || resumedJob.LastPK != "WO-003" {
		t.Fatalf("resume job failed: job=%+v err=%v", resumedJob, err)
	}

	// Run background worker -> processes WO-004..WO-009 in 3-row batches, skips WO-007!
	worked, err := worker.ProcessOne(ctx)
	if err != nil || !worked {
		t.Fatalf("worker ProcessOne: worked=%v err=%v", worked, err)
	}

	jobsA, err := svc.ListMigrationBackfillJobs(ctxA, "mig_it")
	if err != nil || len(jobsA) != 1 {
		t.Fatalf("list orgA jobs: %+v err=%v", jobsA, err)
	}
	j := jobsA[0]
	if j.Status != BackfillStatusSucceeded || j.LastPK != "WO-009" || j.SkippedEditedRows < 2 {
		t.Fatalf("unexpected finished job state: %+v", j)
	}
	checkBand("WO-001", "URGENT") // untouched because resumed after WO-003
	checkBand("WO-002", "MANUAL_KEEP")
	checkBand("WO-004", "P2_STANDARD")
	checkBand("WO-007", "MANUAL_LOCKED") // manual edit strictly protected!
	checkBand("WO-009", "P2_STANDARD")
}

func addOrganizations(t *testing.T, ctx context.Context, pool *pgxpool.Pool, orgs ...string) {
	t.Helper()
	for _, org := range orgs {
		if _, err := pool.Exec(ctx, `INSERT INTO iam.organization (id, name, display_name, status) VALUES ($1, $1, $1, 'ACTIVE') ON CONFLICT DO NOTHING`, org); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM iam.organization WHERE id = ANY($1)`, orgs); err != nil {
			t.Error(err)
		}
	})
}

// priceStore publishes objects with a price, more than two of which are transformed in the background, two at a time.
type priceStore struct {
	ctx    context.Context
	pool   *pgxpool.Pool
	svc    *Service
	worker *MigrationBackfillWorker
}

func newPriceStore(t *testing.T, org string) priceStore {
	t.Helper()
	ctx, pool, svc, _ := setup(t)
	if _, err := pool.Exec(ctx, `DELETE FROM oms.migration_backfill_job`); err != nil {
		t.Fatal(err)
	}
	if org != tenant.DefaultOrgID {
		addOrganizations(t, ctx, pool, org)
		ctx = tenant.WithOrg(ctx, org)
	}
	svc.SetMigrationBackfillLimits(2, 2)
	return priceStore{ctx, pool, svc, NewMigrationBackfillWorker(svc, pool)}
}

// publish publishes the prices with a number of optional properties, and a transformProperty with this id and
// expression if there is one.
func (s priceStore) publish(extra int, id, expr string, dryRun bool) (*PublishResult, error) {
	more := ""
	for i := range extra {
		more += fmt.Sprintf("      note%d: { type: string }\n", i)
	}
	files := []SourceFile{
		{Path: "ontology.yaml", Content: "ontology:\n  apiName: shop\n  displayName: Shop\n"},
		{Path: "object-types.yaml", Content: `
objectTypes:
  - apiName: Item
    displayName: Item
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      quantity: { type: integer }
      price: { type: integer }
` + more},
	}
	if expr != "" {
		files = append(files, SourceFile{Path: "migrations.yaml", Content: fmt.Sprintf(
			"migrations:\n  - { type: transformProperty, id: %q, objectType: Item, property: price, expr: %q }\n", id, expr)})
	}
	return s.svc.Publish(s.ctx, PublishInput{Ontology: "shop", Files: files, Actor: "alice", DryRun: dryRun})
}

func (s priceStore) step(t *testing.T, extra int, id, expr string, dryRun bool) MigrationStep {
	t.Helper()
	res, err := s.publish(extra, id, expr, dryRun)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Migrations) != 1 {
		t.Fatalf("migrations: %+v", res.Migrations)
	}
	return res.Migrations[0]
}

// add stores objects I-1, I-2 and so on with the price 5 and these quantities.
func (s priceStore) add(t *testing.T, quantities ...int) {
	t.Helper()
	for i, q := range quantities {
		if _, err := s.pool.Exec(s.ctx, `INSERT INTO obj.shop__item ("_org_id", "_pk", "_rid", "id", "quantity", "price") VALUES ($1, $2, 'ri.' || $1 || $2, $2, $3, 5)`,
			tenant.OrgFrom(s.ctx), fmt.Sprintf("I-%d", i+1), q); err != nil {
			t.Fatal(err)
		}
	}
}

func (s priceStore) wantPrices(t *testing.T, want ...int64) {
	t.Helper()
	rows, err := s.pool.Query(s.ctx, `SELECT "price" FROM obj.shop__item WHERE "_org_id" = $1 ORDER BY "_pk"`, tenant.OrgFrom(s.ctx))
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("prices = %v, want %v", got, want)
	}
}

func (s priceStore) job(t *testing.T) MigrationBackfillJob {
	t.Helper()
	jobs, err := s.svc.ListMigrationBackfillJobs(s.ctx, "shop")
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs: %+v, %v", jobs, err)
	}
	return jobs[0]
}

func (s priceStore) wantJob(t *testing.T, status, lastPK string) {
	t.Helper()
	if j := s.job(t); j.Status != status || j.LastPK != lastPK {
		t.Fatalf("job is %s after %q (%s), want %s after %q", j.Status, j.LastPK, j.LastError, status, lastPK)
	}
}

// setJob changes the job behind the back of its worker.
func (s priceStore) setJob(t *testing.T, set string) {
	t.Helper()
	err := tenant.WithTx(s.ctx, s.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(s.ctx, `UPDATE oms.migration_backfill_job SET `+set+` WHERE org_id = $1`, tenant.OrgFrom(s.ctx))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTransformPropertyRunsOnceIntegration(t *testing.T) {
	s := newPriceStore(t, tenant.DefaultOrgID)
	if _, err := s.publish(0, "", "", false); err != nil {
		t.Fatal(err)
	}
	s.add(t, 1, 1)
	const cents = "object.price * 100"
	if st := s.step(t, 0, "cents", cents, false); st.Status != StepApplied {
		t.Fatalf("first publish: %+v", st)
	}
	s.wantPrices(t, 500, 500)

	// The declaration stays in the sources of the next versions.
	for _, dryRun := range []bool{true, false} {
		if st := s.step(t, 1, "cents", cents, dryRun); st.Status != StepAlreadyApplied {
			t.Errorf("same migration, dry run %v: %+v", dryRun, st)
		}
	}
	s.wantPrices(t, 500, 500)

	for _, dryRun := range []bool{true, false} {
		if _, err := s.publish(2, "cents", "object.price * 10", dryRun); errCode(err) != "MIGRATION_CHANGED" {
			t.Errorf("changed expression, dry run %v: %v", dryRun, err)
		}
	}
	s.wantPrices(t, 500, 500)
	if st := s.step(t, 2, "tenfold", "object.price * 10", false); st.Status != StepApplied {
		t.Errorf("another id: %+v", st)
	}
	s.wantPrices(t, 5000, 5000)
}

// recordAsRelease100 rewrites the records of the transforms as release 1.0.0 wrote them: per version, without the
// expression.
func (s priceStore) recordAsRelease100(t *testing.T) {
	t.Helper()
	for _, q := range []string{
		`UPDATE oms.migration_backfill_job SET migration_key = migration_key || '@' || ontology_version WHERE migration_key NOT LIKE '%@%'`,
		`UPDATE oms.applied_migration SET migration_key = migration_key || '@' || version, details = details - 'expr' WHERE migration_key NOT LIKE '%@%'`,
	} {
		if _, err := s.pool.Exec(s.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
}

func (s priceStore) runMigration(t *testing.T, name string) {
	t.Helper()
	sql, err := os.ReadFile("../../migrations/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(s.ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
}

func (s priceStore) recordedKeys(t *testing.T) []string {
	t.Helper()
	rows, err := s.pool.Query(s.ctx, `SELECT migration_key FROM oms.applied_migration WHERE org_id = $1 ORDER BY version, migration_key`, tenant.OrgFrom(s.ctx))
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestTransformsOfRelease100DoNotRunAgainIntegration(t *testing.T) {
	const runsOnce = "000100_transform_property_runs_once.up.sql"
	const cents = "object.price * 100"
	for name, tc := range map[string]struct{ org, id, key string }{
		"by id":                 {tenant.DefaultOrgID, "cents", "id:cents"},
		"by what it transforms": {"org-transform", "", "transformProperty:Item:price::"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newPriceStore(t, tc.org)
			if _, err := s.publish(0, "", "", false); err != nil {
				t.Fatal(err)
			}
			s.add(t, 1, 1)
			for extra := range 2 { // each publish transforms the prices
				s.step(t, extra, tc.id, cents, false)
				s.recordAsRelease100(t)
			}
			s.wantPrices(t, 50000, 50000)

			for range 2 { // another run changes nothing
				s.runMigration(t, runsOnce)
				if got, want := s.recordedKeys(t), []string{tc.key + "@2", tc.key}; !slices.Equal(got, want) {
					t.Fatalf("recorded %v, want %v", got, want)
				}
			}
			if st := s.step(t, 2, tc.id, cents, false); st.Status != StepAlreadyApplied {
				t.Errorf("publish after the upgrade: %+v", st)
			}
			if _, err := s.publish(3, tc.id, "object.price * 10", false); errCode(err) != "MIGRATION_CHANGED" {
				t.Errorf("changed expression: %v", err)
			}
			s.wantPrices(t, 50000, 50000)
		})
	}

	// Release 1.0.0 queued another backfill with every publish. Only what is left of the first one has to be done.
	for name, tc := range map[string]struct {
		batches int // of the first backfill that were done before the upgrade
		lastPK  string
	}{
		"none begun":     {0, ""},
		"first begun":    {1, "I-2"},
		"first complete": {3, "I-5"},
	} {
		t.Run("queued backfills, "+name, func(t *testing.T) {
			s := newPriceStore(t, "org-transform")
			if _, err := s.publish(0, "", "", false); err != nil {
				t.Fatal(err)
			}
			s.add(t, 1, 1, 1, 1, 1)
			for extra := range 3 {
				s.step(t, extra, "cents", cents, false)
				s.recordAsRelease100(t)
			}
			want := []int64{5, 5, 5, 5, 5}
			for i := range min(2*tc.batches, len(want)) {
				want[i] = 500
			}
			status := map[int]string{0: BackfillStatusPending, 1: BackfillStatusRunning, 3: BackfillStatusSucceeded}[tc.batches]
			for _, q := range []string{
				`UPDATE obj.shop__item SET "price" = 500 WHERE "_pk" <= '` + tc.lastPK + `'`,
				`UPDATE oms.migration_backfill_job SET status = '` + status + `', last_pk = '` + tc.lastPK + `', processed_rows = ` +
					fmt.Sprint(min(2*tc.batches, len(want))) + `, updated_at = now() - interval '1 hour' WHERE ontology_version = 2`,
			} {
				if _, err := s.pool.Exec(s.ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			s.wantPrices(t, want...)

			s.runMigration(t, runsOnce)
			s.wantJob(t, status, tc.lastPK)
			for {
				worked, err := s.worker.ProcessOne(s.ctx)
				if err != nil {
					t.Fatal(err)
				}
				if !worked {
					break
				}
			}
			s.wantJob(t, BackfillStatusSucceeded, "I-5")
			if st := s.step(t, 3, "cents", cents, false); st.Status != StepAlreadyApplied {
				t.Errorf("publish after the upgrade: %+v", st)
			}
			s.wantPrices(t, 500, 500, 500, 500, 500)
		})
	}

	t.Run("failed backfill", func(t *testing.T) {
		s := newPriceStore(t, "org-transform")
		if _, err := s.publish(0, "", "", false); err != nil {
			t.Fatal(err)
		}
		s.add(t, 1, 1, 1, 0, 1)
		s.step(t, 0, "unit", "object.price * 100 / object.quantity", false)
		if _, err := s.worker.ProcessOne(s.ctx); err == nil {
			t.Fatal("the division by zero did not fail")
		}
		s.recordAsRelease100(t)
		s.runMigration(t, runsOnce)

		// It goes on where it stopped, instead of starting again.
		if st := s.step(t, 1, "unit", "object.quantity == 0 ? 0 : object.price * 100 / object.quantity", false); st.Status != StepApplied {
			t.Errorf("publish with a corrected expression: %+v", st)
		}
		if worked, err := s.worker.ProcessOne(s.ctx); !worked || err != nil {
			t.Fatalf("worked %v, %v", worked, err)
		}
		s.wantJob(t, BackfillStatusSucceeded, "I-5")
		s.wantPrices(t, 500, 500, 500, 0, 500)
	})
}

// Where the sources are published for the first time, the data arrives later and is as the source has it.
func TestTransformPropertyDeclaredWithItsObjectTypeNeverRunsIntegration(t *testing.T) {
	s := newPriceStore(t, tenant.DefaultOrgID)
	if st := s.step(t, 0, "cents", "object.price * 100", false); st.Status != StepSkipped {
		t.Fatalf("first publish: %+v", st)
	}
	s.add(t, 1)
	if st := s.step(t, 1, "cents", "object.price * 100", false); st.Status != StepAlreadyApplied {
		t.Fatalf("second publish: %+v", st)
	}
	s.wantPrices(t, 5)
}

func TestTransformPropertyGoesOnWithACorrectedExpressionIntegration(t *testing.T) {
	s := newPriceStore(t, tenant.DefaultOrgID)
	if _, err := s.publish(0, "", "", false); err != nil {
		t.Fatal(err)
	}
	s.add(t, 1, 1, 1, 0, 1)
	s.step(t, 0, "unit", "object.price * 100 / object.quantity", false)
	if _, err := s.worker.ProcessOne(s.ctx); err == nil {
		t.Fatal("the division by zero did not fail")
	}
	s.wantJob(t, BackfillStatusFailed, "I-2")
	s.wantPrices(t, 500, 500, 5, 5, 5)

	const corrected = "object.quantity == 0 ? 0 : object.price * 100 / object.quantity"
	if st := s.step(t, 1, "unit", corrected, true); st.Status != StepPending {
		t.Errorf("dry run: %+v", st)
	}
	s.wantJob(t, BackfillStatusFailed, "I-2")
	if st := s.step(t, 1, "unit", corrected, false); st.Status != StepApplied {
		t.Errorf("publish: %+v", st)
	}
	if worked, err := s.worker.ProcessOne(s.ctx); !worked || err != nil {
		t.Fatalf("worked %v, %v", worked, err)
	}
	s.wantJob(t, BackfillStatusSucceeded, "I-5")
	s.wantPrices(t, 500, 500, 500, 0, 500)
	if st := s.step(t, 2, "unit", corrected, false); st.Status != StepAlreadyApplied {
		t.Errorf("publish after the correction: %+v", st)
	}
}

func TestBackfillWorkerServesEveryOrganizationIntegration(t *testing.T) {
	s := newPriceStore(t, "org-backfill")
	if _, err := s.publish(0, "", "", false); err != nil {
		t.Fatal(err)
	}
	s.add(t, 1, 1, 1)
	s.step(t, 0, "cents", "object.price * 100", false)

	// Row-level security applies to the login of a service, unless it is a superuser.
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DROP ROLE IF EXISTS "onto-backfill"`)
	exec(`CREATE ROLE "onto-backfill" LOGIN PASSWORD 'onto' NOSUPERUSER`)
	t.Cleanup(func() { exec(`DROP ROLE "onto-backfill"`) })
	exec(`GRANT ` + pgx.Identifier{s.pool.Config().ConnConfig.User}.Sanitize() + ` TO "onto-backfill"`)
	cfg := s.pool.Config()
	cfg.ConnConfig.User, cfg.ConnConfig.Password = "onto-backfill", "onto"
	tenant.ConfigurePool(cfg)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	svc := NewService(NewStore(pool))
	svc.SetMigrationBackfillLimits(2, 2)
	worker := NewMigrationBackfillWorker(svc, pool)

	if worked, err := worker.ProcessOne(ctx); !worked || err != nil {
		t.Fatalf("worked %v, %v", worked, err)
	}
	s.wantJob(t, BackfillStatusSucceeded, "I-3")
	s.wantPrices(t, 500, 500, 500)
	if worked, err := worker.ProcessOne(ctx); worked || err != nil {
		t.Errorf("with nothing left to do: worked %v, %v", worked, err)
	}
}

func TestBackfillGoesOnAfterItsWorkerHasGoneIntegration(t *testing.T) {
	s := newPriceStore(t, tenant.DefaultOrgID)
	if _, err := s.publish(0, "", "", false); err != nil {
		t.Fatal(err)
	}
	s.add(t, 1, 1, 1, 1, 1)
	s.step(t, 0, "cents", "object.price * 100", false)
	left := s.job(t)

	// The worker of another replica has transformed the first batch.
	if _, err := s.pool.Exec(s.ctx, `UPDATE obj.shop__item SET "price" = 500 WHERE "_pk" <= 'I-2'`); err != nil {
		t.Fatal(err)
	}
	s.setJob(t, `status = 'RUNNING', last_pk = 'I-2', processed_rows = 2, updated_at = clock_timestamp()`)
	if worked, err := s.worker.ProcessOne(s.ctx); worked || err != nil {
		t.Fatalf("took over a job that is being worked on: %v, %v", worked, err)
	}
	s.setJob(t, `updated_at = now() - interval '2 minutes'`)
	if worked, err := s.worker.ProcessOne(s.ctx); !worked || err != nil {
		t.Fatalf("worked %v, %v", worked, err)
	}
	s.wantJob(t, BackfillStatusSucceeded, "I-5")
	s.wantPrices(t, 500, 500, 500, 500, 500)

	// The other worker was only slow, and goes on where it was.
	s.setJob(t, `status = 'RUNNING'`)
	if err := s.worker.executeClaimedJob(s.ctx, left); !errors.Is(err, errBackfillTaken) {
		t.Errorf("err = %v, want %v", err, errBackfillTaken)
	}
	s.wantPrices(t, 500, 500, 500, 500, 500)
}

func TestBackfillIsGivenBackWhenTheServiceStopsIntegration(t *testing.T) {
	s := newPriceStore(t, tenant.DefaultOrgID)
	if _, err := s.publish(0, "", "", false); err != nil {
		t.Fatal(err)
	}
	s.add(t, 1, 1, 1)
	s.step(t, 0, "cents", "object.price * 100", false)

	// The second batch waits for an object that somebody else has locked.
	tx, err := s.pool.Begin(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(s.ctx) //nolint:errcheck
	if _, err := tx.Exec(s.ctx, `SELECT 1 FROM obj.shop__item WHERE "_pk" = 'I-3' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(s.ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		_, err := s.worker.ProcessOne(ctx)
		done <- err
	}()
	for deadline := time.Now().Add(20 * time.Second); s.job(t).LastPK != "I-2"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the first batch did not finish")
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Errorf("stopping: %v", err)
	}
	if err := tx.Rollback(s.ctx); err != nil {
		t.Fatal(err)
	}
	s.wantJob(t, BackfillStatusPending, "I-2")
	if worked, err := s.worker.ProcessOne(s.ctx); !worked || err != nil {
		t.Fatalf("worked %v, %v", worked, err)
	}
	s.wantJob(t, BackfillStatusSucceeded, "I-3")
	s.wantPrices(t, 500, 500, 500)
}
