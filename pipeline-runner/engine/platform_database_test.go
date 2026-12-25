package engine_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/acme/ontology/pipeline-runner/engine"
)

func previewPlatform(eng *engine.Engine, org string, cfg engine.NodeConfig, watermark string) ([]string, error) {
	res, err := eng.Execute(context.Background(), engine.JobRequest{
		RunID: "prev_platform", OrgID: org, Ontology: "isolation", Mode: "PREVIEW", Limit: 50,
		ObjectSources: map[string]engine.ObjectSourceMeta{"Order": {ObjectType: "Order", TableName: "obj.isolation__order", PKColumn: "id", Columns: []string{"id"}, ColumnNames: map[string]string{"id": "id"}}},
		Definition: engine.PipelineDefinition{ID: "pipe_platform", APIName: "platform", WatermarkColumn: "id", WatermarkValue: watermark,
			Nodes: []engine.PipelineNode{{ID: "src", Kind: engine.NodeSource, Config: cfg}}},
	})
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, row := range res.Preview.PreviewRows {
		id, _ := row["id"].(string)
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}

func TestTablesOfTheDeploymentAreRefusedBeforeTheDatabaseIsAsked(t *testing.T) {
	s := tcpSource(t)
	eng := &engine.Engine{Cfg: engine.Config{ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR"), LocalPGDSN: "postgres://onto:pw@" + s.host + "/ontology?sslmode=disable"}}
	for _, tc := range []struct {
		org, table string
		status     int
	}{
		{"acme", "staging.orders", http.StatusForbidden},
		{"acme", "STAGING.orders", http.StatusForbidden},
		{"acme", "public.orders", http.StatusForbidden},
		{"acme", "orders", http.StatusForbidden},
		{"acme", "iam.audit_log", http.StatusBadRequest},
		{"default", "iam.audit_log", http.StatusBadRequest},
		{"", "oms.tenant_secret", http.StatusBadRequest},
		{"acme' OR true --", "obj.isolation__order", http.StatusBadRequest},
		{"acme -c role=onto", "obj.isolation__order", http.StatusBadRequest},
	} {
		_, err := previewPlatform(eng, tc.org, engine.NodeConfig{SourceKind: "PG_TABLE", TableName: tc.table}, "")
		var apiErr *engine.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != tc.status {
			t.Errorf("organization %q, table %q: %v; want status %d", tc.org, tc.table, err, tc.status)
		}
	}
	if n := s.calls.Load(); n != 0 {
		t.Errorf("%d connections to the database", n)
	}
}

// Reads the database of a deployment as several organizations, with every kind of login role.
func TestJobsReadOnlyTheRowsOfTheirOrganizationLive(t *testing.T) {
	needExtensions(t)
	dsn := os.Getenv("ONTO_DB_DSN")
	if dsn == "" {
		t.Skip("ONTO_DB_DSN not set")
	}
	db := openSQL(t, "pgx", dsn)
	const table = "obj.isolation__order"
	drop := []string{
		`DROP TABLE IF EXISTS ` + table, `DROP TABLE IF EXISTS staging.isolation_order`,
		`DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'isolation_owner') THEN DROP OWNED BY isolation_owner; DROP ROLE isolation_owner; END IF; END $$`,
	}
	execSQL(t, db, drop...)
	t.Cleanup(func() { execSQL(t, db, drop...) })
	execSQL(t, db,
		`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
  CREATE ROLE onto_tenant_rls NOLOGIN NOSUPERUSER NOBYPASSRLS; END IF; END $$`,
		`CREATE ROLE isolation_owner LOGIN PASSWORD 'p@ ''w\' NOSUPERUSER NOBYPASSRLS`,
		`CREATE SCHEMA IF NOT EXISTS obj`, `CREATE SCHEMA IF NOT EXISTS staging`,
		`GRANT USAGE ON SCHEMA obj TO onto_tenant_rls, isolation_owner`,
		`CREATE TABLE `+table+` ("_org_id" TEXT NOT NULL, id TEXT, "_deleted" BOOLEAN NOT NULL DEFAULT false)`,
		// As internal/objstore declares it for the tables of object types.
		`ALTER TABLE `+table+` ENABLE ROW LEVEL SECURITY`, `ALTER TABLE `+table+` FORCE ROW LEVEL SECURITY`,
		`CREATE POLICY tenant_isolation ON `+table+` USING ("_org_id" = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))`,
		`GRANT SELECT ON `+table+` TO onto_tenant_rls`,
		`INSERT INTO `+table+` ("_org_id", id) VALUES ('default', 'D-1'), ('acme', 'A-1'), ('acme', 'A-2'), ('globex', 'G-1')`,
		`ALTER TABLE `+table+` OWNER TO isolation_owner`,
		`CREATE TABLE staging.isolation_order (id TEXT)`, `INSERT INTO staging.isolation_order VALUES ('S-1')`,
	)
	owner, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	owner.User = url.UserPassword("isolation_owner", `p@ 'w\`)

	object := engine.NodeConfig{SourceKind: "OBJECT_TYPE", ObjectType: "Order"}
	rows := engine.NodeConfig{SourceKind: "PG_TABLE", TableName: table}
	check := func(t *testing.T, address string, strict bool) {
		t.Helper()
		eng := &engine.Engine{Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2, ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR"),
			LocalPGDSN: address, StrictRLS: strict}}
		for org, want := range map[string]string{"acme": "A-1 A-2", "globex": "G-1", "default": "D-1", "": "D-1", "initech": ""} {
			for _, cfg := range []engine.NodeConfig{object, rows} {
				ids, err := previewPlatform(eng, org, cfg, "")
				if got := strings.Join(ids, " "); err != nil || got != want {
					t.Errorf("strict = %v, organization %q, %s: rows = %q, %v; want %q", strict, org, cfg.SourceKind, got, err, want)
				}
			}
		}
		for _, cfg := range []engine.NodeConfig{object, rows} { // the watermark comes on top
			if ids, err := previewPlatform(eng, "acme", cfg, "A-1"); err != nil || strings.Join(ids, " ") != "A-2" {
				t.Errorf("strict = %v, %s after A-1: rows = %q, %v; want A-2", strict, cfg.SourceKind, ids, err)
			}
		}
	}
	check(t, dsn, false)
	check(t, owner.String(), false)
	if err := engine.CheckStrictRLS(t.Context(), owner.String(), true); err == nil || !strings.Contains(err.Error(), "GRANT onto_tenant_rls TO isolation_owner") {
		t.Errorf("a login role that may not switch: %v; want the statement to run", err)
	}
	execSQL(t, db, `GRANT onto_tenant_rls TO isolation_owner WITH SET TRUE`)
	for _, address := range []string{dsn, owner.String()} {
		if err := engine.CheckStrictRLS(t.Context(), address, true); err != nil {
			t.Error(err)
		}
		check(t, address, true)
	}
	// Strict row-level security applies to a superuser as well: the policies of the table decide, not only the condition.
	execSQL(t, db, `CREATE POLICY isolation_hides ON `+table+` AS RESTRICTIVE USING (id <> 'A-2')`)
	for strict, want := range map[bool]string{false: "A-1 A-2", true: "A-1"} {
		eng := &engine.Engine{Cfg: engine.Config{ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR"), LocalPGDSN: dsn, StrictRLS: strict}}
		for _, cfg := range []engine.NodeConfig{object, rows} {
			if ids, err := previewPlatform(eng, "acme", cfg, ""); err != nil || strings.Join(ids, " ") != want {
				t.Errorf("strict = %v, %s with a hidden row: rows = %q, %v; want %q", strict, cfg.SourceKind, ids, err, want)
			}
		}
	}

	eng := &engine.Engine{Cfg: engine.Config{ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR"), LocalPGDSN: dsn, StrictRLS: true}}
	staging := engine.NodeConfig{SourceKind: "PG_TABLE", TableName: "staging.isolation_order"}
	if ids, err := previewPlatform(eng, "default", staging, ""); err != nil || strings.Join(ids, " ") != "S-1" {
		t.Errorf("the default organization reads %q, %v from staging; want S-1", ids, err)
	}
	if ids, err := previewPlatform(eng, "acme", staging, ""); err == nil {
		t.Errorf("another organization reads %q from staging", ids)
	}
}
