//go:build integration

package action

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/tenant"
)

// Services log in with a role that row-level security applies to. Looking up objects and earlier runs must name the
// organization to the database, or everything outside the default organization stays invisible.
func TestIntegrationRepeatedRequestsInAnotherOrganization(t *testing.T) {
	ctx, admin, e, _ := integrationEngine(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	const role = "onto_action_test"
	drop := `DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '` + role + `') THEN
  DROP OWNED BY ` + role + `; DROP ROLE ` + role + `; END IF; END $$`
	exec(drop)
	exec(`CREATE ROLE ` + role + ` LOGIN PASSWORD 'onto' NOSUPERUSER NOBYPASSRLS`)
	t.Cleanup(func() { exec(drop) })
	for _, schema := range []string{"obj", "edits", "oms", "obj_history"} {
		exec(`GRANT USAGE ON SCHEMA ` + schema + ` TO ` + role)
		exec(`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA ` + schema + ` TO ` + role)
		exec(`GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA ` + schema + ` TO ` + role)
	}
	cfg := admin.Config().Copy()
	cfg.ConnConfig.User, cfg.ConnConfig.Password = role, "onto"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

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
