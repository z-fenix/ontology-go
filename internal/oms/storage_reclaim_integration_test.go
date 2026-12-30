//go:build integration

package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

const (
	reclaimCaller = "org_reclaim_caller"
	reclaimOther  = "org_reclaim_other"
	reclaimRole   = "onto_reclaim_service"
)

// reclaimFixture has two organizations with an ontology "plant" each. The services log in with a role that row-level
// security applies to, as in production.
type reclaimFixture struct {
	t      *testing.T
	admin  *pgxpool.Pool
	svc    *Service
	store  *Store
	caller context.Context
	other  context.Context
	srv    *httptest.Server
}

func newReclaimFixture(t *testing.T) *reclaimFixture {
	t.Helper()
	ctx, admin, _, _ := setup(t)
	f := &reclaimFixture{t: t, admin: admin, caller: tenant.WithOrg(ctx, reclaimCaller), other: tenant.WithOrg(ctx, reclaimOther)}
	clean := func() {
		f.exec(`DELETE FROM oms.migration_backfill_job`)
		f.exec(`DELETE FROM oms.change_proposal`)
		f.exec(`TRUNCATE oms.branch, oms.ontology_version, oms.type_registry, oms.applied_migration CASCADE`)
		f.exec(`DELETE FROM oms.ontology`)
		f.exec(`DELETE FROM iam.organization WHERE id IN ($1, $2)`, reclaimCaller, reclaimOther)
	}
	clean()
	t.Cleanup(clean)
	for _, org := range []string{reclaimCaller, reclaimOther} {
		f.exec(`INSERT INTO iam.organization (id, name, display_name) VALUES ($1, $1, $1)`, org)
	}
	pool := tenanttest.ServicePool(t, admin, reclaimRole, "oms", "iam", "edits", "query", "authz", "automate", "indexer")
	f.exec(`DROP SCHEMA obj CASCADE`) // the service creates it and owns its tables
	f.exec(`DO $$ BEGIN EXECUTE format('GRANT CREATE ON DATABASE %I TO ` + reclaimRole + `', current_database()); END $$`)
	f.store = NewStore(pool)
	f.svc = NewService(f.store)
	f.srv = httptest.NewServer(NewHandler(f.svc, f.store, auth.HeaderAuthenticator{}, []string{"sys_admin"}).Routes())
	t.Cleanup(f.srv.Close)
	return f
}

func (f *reclaimFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.admin.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("%v\n%s", err, sql)
	}
}

const reclaimLegacyNotes = "      legacyNotes: { type: string }\n"

func reclaimFiles(props, migrations string) []SourceFile {
	files := []SourceFile{
		{Path: "ontology.yaml", Content: "ontology:\n  apiName: plant\n  displayName: Plant\n  connectors:\n    erp: { kind: postgres }\n"},
		{Path: "objects.yaml", Content: `objectTypes:
  - apiName: Asset
    displayName: Asset
    primaryKey: assetId
    titleProperty: assetId
    datasource: { connector: erp, table: erp_assets }
    properties:
      assetId: { type: string, required: true }
` + props},
	}
	if migrations != "" {
		files = append(files, SourceFile{Path: "migrations.yaml", Content: "migrations:\n" + migrations})
	}
	return files
}

func (f *reclaimFixture) publish(ctx context.Context, props, migrations string) {
	f.t.Helper()
	res, err := f.svc.Publish(ctx, PublishInput{Ontology: "plant", Actor: "alice", Files: reclaimFiles(props, migrations)})
	if err != nil {
		f.t.Fatalf("publish: %v (%+v)", err, res)
	}
}

const reclaimDropLegacyNotes = "  - { type: dropProperty, objectType: Asset, property: legacyNotes }\n"

// dropLegacyNotes publishes a version with the property and one without it.
func (f *reclaimFixture) dropLegacyNotes(ctx context.Context) {
	f.t.Helper()
	f.publish(ctx, reclaimLegacyNotes, "")
	f.publish(ctx, "", reclaimDropLegacyNotes)
}

func (f *reclaimFixture) reclaim(body map[string]any) (int, StorageReclaimResponse, string) {
	f.t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, f.srv.URL+"/api/v1/ontologies/plant/storage/reclaim-columns", bytes.NewReader(payload))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("X-Actor-Groups", "sys_admin")
	req.Header.Set(tenant.OrgHeader, reclaimCaller)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw bytes.Buffer
	if _, err := raw.ReadFrom(resp.Body); err != nil {
		f.t.Fatal(err)
	}
	var out StorageReclaimResponse
	if resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(raw.Bytes(), &out); err != nil {
			f.t.Fatal(err)
		}
	}
	if strings.Contains(raw.String(), reclaimOther) {
		f.t.Errorf("the response names the other organization: %s", raw.String())
	}
	return resp.StatusCode, out, raw.String()
}

var reclaimForReal = map[string]any{"dryRun": false, "retainVersions": 0, "justification": "approved storage reclamation"}

func (f *reclaimFixture) hasLegacyNotes() (exists bool) {
	f.t.Helper()
	if err := f.admin.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM information_schema.columns
WHERE table_schema = 'obj' AND table_name = 'plant__asset' AND column_name = 'legacy_notes')`).Scan(&exists); err != nil {
		f.t.Fatal(err)
	}
	return exists
}

// wantKept checks that legacy_notes is reported as blocked for reason and still exists.
func (f *reclaimFixture) wantKept(status int, res StorageReclaimResponse, raw, reason string) {
	f.t.Helper()
	if status != http.StatusOK || len(res.Candidates) != 1 || res.Candidates[0].ColumnName != "legacy_notes" ||
		res.Candidates[0].Status != "BLOCKED" || res.Candidates[0].Reason != reason || res.BlockedCount != 1 || res.ReclaimedCount != 0 {
		f.t.Errorf("status %d, want legacy_notes blocked by %s: %s", status, reason, raw)
	}
	if !f.hasLegacyNotes() {
		f.t.Error("the column was dropped")
	}
}

func TestIntegrationStorageReclaimKeepsColumnsOfOtherOrganizations(t *testing.T) {
	f := newReclaimFixture(t)
	f.dropLegacyNotes(f.caller)
	f.publish(f.other, reclaimLegacyNotes, "")
	f.exec(`INSERT INTO obj.plant__asset (_org_id, _pk, _rid, asset_id, legacy_notes) VALUES ($1, 'A-1', 'ri.a1', 'A-1', 'keep me')`, reclaimOther)

	status, res, raw := f.reclaim(map[string]any{"retainVersions": 0})
	f.wantKept(status, res, raw, "used_by_another_organization")
	status, res, raw = f.reclaim(reclaimForReal)
	f.wantKept(status, res, raw, "used_by_another_organization")

	ont, err := f.store.GetActiveCompiled(f.other, "plant")
	if err != nil {
		t.Fatal(err)
	}
	obj, err := objstore.New(f.store.db).Get(f.other, ont, objstore.ObjectRef{Type: "Asset", PK: "A-1"})
	if err != nil {
		t.Fatalf("the other organization cannot read its object any more: %v", err)
	}
	if obj.Props["legacyNotes"] != "keep me" {
		t.Errorf("legacyNotes = %v", obj.Props["legacyNotes"])
	}
}

// Everything that keeps a column of the caller's own organization keeps one of another organization, too.
func TestIntegrationStorageReclaimChecksEveryUseByOtherOrganizations(t *testing.T) {
	pendingVersion := `INSERT INTO oms.ontology_version (org_id, ontology, branch, version, git_commit, checksum, compiled, changeset, status, published_by)
SELECT $1, ontology, branch, 9, git_commit, 'pending', compiled, changeset, 'PENDING', published_by
FROM oms.ontology_version WHERE org_id = $2 AND version = 1`
	for _, tc := range []struct {
		name string
		use  func(f *reclaimFixture)
		want string
	}{
		{"retained version", func(f *reclaimFixture) { f.dropLegacyNotes(f.other) }, "used_by_another_organization"},
		{"version that is being published", func(f *reclaimFixture) {
			f.publish(f.other, "", "")
			f.exec(pendingVersion, reclaimOther, reclaimCaller)
		}, "used_by_another_organization"},
		{"open branch", func(f *reclaimFixture) {
			f.publish(f.other, "", "")
			f.draft(f.other, "notes")
		}, "used_by_another_organization"},
		{"running backfill", func(f *reclaimFixture) {
			f.publish(f.other, "", "")
			f.backfill(reclaimOther, "RUNNING")
		}, "used_by_another_organization"},
		{"suspended organization", func(f *reclaimFixture) {
			f.publish(f.other, reclaimLegacyNotes, "")
			f.exec(`UPDATE iam.organization SET status = 'SUSPENDED' WHERE id = $1`, reclaimOther)
		}, "used_by_another_organization"},
		{"own version that is being published", func(f *reclaimFixture) { f.exec(pendingVersion, reclaimCaller, reclaimCaller) }, "publish_in_progress"},
		{"nothing", func(f *reclaimFixture) {
			f.publish(f.other, "", "")
			f.backfill(reclaimOther, "SUCCEEDED")
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReclaimFixture(t)
			f.dropLegacyNotes(f.caller)
			tc.use(f)
			status, res, raw := f.reclaim(reclaimForReal)
			if tc.want != "" {
				f.wantKept(status, res, raw, tc.want)
				return
			}
			if status != http.StatusOK || res.ReclaimedCount != 1 || res.BlockedCount != 0 || f.hasLegacyNotes() {
				t.Errorf("status %d, want legacy_notes reclaimed: %s", status, raw)
			}
		})
	}
}

// draft opens a branch that has the property.
func (f *reclaimFixture) draft(ctx context.Context, name string) {
	f.t.Helper()
	if _, err := f.svc.CreateBranch(ctx, "plant", name, "alice"); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.svc.PublishBranch(ctx, "plant", name, reclaimFiles(reclaimLegacyNotes, ""), "alice"); err != nil {
		f.t.Fatal(err)
	}
}

func (f *reclaimFixture) backfill(org, status string) {
	f.t.Helper()
	f.exec(`INSERT INTO oms.migration_backfill_job (id, org_id, ontology, ontology_version, migration_key, object_type, property, mode, status)
VALUES ('reclaim-test', $1, 'plant', 1, 'reclaim-test', 'Asset', 'assetId', 'DEFAULT_VALUE', $2)`, org, status)
}

// Columns that only another organization has had are none of the caller's business.
func TestIntegrationStorageReclaimHidesColumnsOfOtherOrganizations(t *testing.T) {
	f := newReclaimFixture(t)
	f.publish(f.other, "      secretFormula: { type: string }\n", "")
	f.publish(f.caller, "", "")
	status, res, raw := f.reclaim(map[string]any{})
	if status != http.StatusOK || len(res.Candidates) != 0 || strings.Contains(raw, "secret") {
		t.Errorf("status %d, want no candidates: %s", status, raw)
	}
}

// A check that cannot be made must not count as "not in use".
func TestIntegrationStorageReclaimStopsWhenAUseCannotBeChecked(t *testing.T) {
	revoke := func(table string) func(f *reclaimFixture) {
		return func(f *reclaimFixture) { f.exec(`REVOKE SELECT ON ` + table + ` FROM ` + reclaimRole) }
	}
	for name, spoil := range map[string]func(f *reclaimFixture){
		"branches":                revoke("oms.branch"),
		"proposals":               revoke("oms.change_proposal"),
		"backfills":               revoke("oms.migration_backfill_job"),
		"organizations":           revoke("iam.organization"),
		"branch without its head": func(f *reclaimFixture) { f.exec(`UPDATE oms.branch SET head_version = 99`) },
		"unreadable branch": func(f *reclaimFixture) {
			f.exec(`UPDATE oms.ontology_version SET compiled = '[]' WHERE branch <> 'main'`)
		},
		"unreadable version": func(f *reclaimFixture) {
			f.exec(`UPDATE oms.ontology_version SET compiled = '[]' WHERE org_id = $1 AND branch = 'main'`, reclaimOther)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReclaimFixture(t)
			f.dropLegacyNotes(f.caller)
			f.publish(f.other, "", "")
			if _, err := f.svc.CreateBranch(f.caller, "plant", "unrelated", "alice"); err != nil {
				t.Fatal(err)
			}
			spoil(f)
			status, _, raw := f.reclaim(reclaimForReal)
			if status != http.StatusServiceUnavailable || !strings.Contains(raw, "COLUMN_USE_UNKNOWN") {
				t.Errorf("status %d, want 503 COLUMN_USE_UNKNOWN: %s", status, raw)
			}
			if !f.hasLegacyNotes() {
				t.Error("the column was dropped")
			}
		})
	}
}

// The oldest active proposal counts, however many newer ones there are.
func TestIntegrationStorageReclaimSeesProposalsBehindManyOthers(t *testing.T) {
	f := newReclaimFixture(t)
	f.dropLegacyNotes(f.caller)
	f.draft(f.caller, "notes")
	if _, err := f.svc.CreateProposal(f.caller, "plant", CreateProposalInput{Title: "Notes", SourceBranch: "notes"}, "alice"); err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO oms.change_proposal (id, org_id, ontology, number, title, source_branch, status, author_id)
SELECT 'reclaim-' || n, $1, 'plant', 1000 + n, 'closed', 'closed-' || n, 'CLOSED', 'alice' FROM generate_series(1, 250) n`, reclaimCaller)
	status, res, raw := f.reclaim(reclaimForReal)
	f.wantKept(status, res, raw, "referenced_by_active_proposal")
}

// Another organization starts to use the column after the scan and before the ALTER TABLE.
func TestIntegrationStorageReclaimNoticesAPublishAfterTheScan(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		commit       bool
	}{
		{"finished in time", "used_by_another_organization", true},
		{"still running", "column_use_check_failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReclaimFixture(t)
			f.dropLegacyNotes(f.caller)
			f.publish(f.other, "", "")
			ctx := context.Background()
			tx, err := f.admin.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			// What Publish does until it commits the new version: the scan does not see it.
			for _, sql := range []string{
				`SELECT 1 FROM oms.ontology WHERE org_id = $1 AND api_name = 'plant' FOR UPDATE`,
				`INSERT INTO oms.ontology_version (org_id, ontology, branch, version, git_commit, checksum, compiled, changeset, status, published_by)
SELECT $1, ontology, branch, 2, git_commit, 'new', compiled, changeset, 'PENDING', published_by
FROM oms.ontology_version WHERE org_id = '` + reclaimCaller + `' AND version = 1`,
			} {
				if _, err := tx.Exec(ctx, sql, reclaimOther); err != nil {
					t.Fatal(err)
				}
			}
			type answer struct {
				status int
				res    StorageReclaimResponse
				raw    string
			}
			done := make(chan answer, 1)
			go func() {
				var a answer
				a.status, a.res, a.raw = f.reclaim(reclaimForReal)
				done <- a
			}()
			if tc.commit {
				f.waitForLock()
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			a := <-done
			f.wantKept(a.status, a.res, a.raw, tc.reason)
		})
	}
}

// While a column is being dropped, no organization can go back to a version that has it.
func TestIntegrationStorageReclaimHoldsOffActivations(t *testing.T) {
	f := newReclaimFixture(t)
	f.dropLegacyNotes(f.caller)
	f.publish(f.other, "", "")
	ctx := context.Background()
	reader, err := f.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(ctx) }()
	if _, err := reader.Exec(ctx, `LOCK TABLE obj.plant__asset IN ACCESS SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		_, _, raw := f.reclaim(reclaimForReal)
		done <- raw
	}()
	f.waitForLock()
	err = pgx.BeginFunc(ctx, f.admin, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '200ms'`); err != nil {
			return err
		}
		return f.store.Activate(f.other, tx, "plant", 1)
	})
	if err == nil || !strings.Contains(err.Error(), "lock timeout") {
		t.Errorf("activation during the reclaim: err = %v, want a lock timeout", err)
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if raw := <-done; f.hasLegacyNotes() {
		t.Errorf("the column is still there: %s", raw)
	}
}

// waitForLock returns once the service waits for a lock.
func (f *reclaimFixture) waitForLock() {
	f.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := f.admin.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
WHERE usename = $1 AND wait_event_type = 'Lock')`, reclaimRole).Scan(&waiting); err != nil {
			f.t.Fatal(err)
		}
		if waiting {
			return
		}
	}
	f.t.Fatal("the reclaim never waited for a lock")
}
