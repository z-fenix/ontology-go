//go:build integration

package objstore

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestMigrationsKeepEditedPropertyLists upgrades a database whose object tables still list the edited properties in a
// TEXT[] column: every listed property gets the time of the object's last edit.
func TestMigrationsKeepEditedPropertyLists(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	const name = "objstore_upgrade_test"
	for _, q := range []string{`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`, `CREATE DATABASE ` + name} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { _, _ = admin.Exec(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`) }()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	if _, err := conn.Exec(ctx, `SET timezone = 'UTC'`); err != nil { // the migration writes times in the session's zone
		t.Fatal(err)
	}

	files, err := filepath.Glob("../../migrations/*.up.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations: %v", err)
	}
	slices.Sort(files)
	converted := false
	for _, file := range files {
		if strings.Contains(file, "_edited_props_and_automate_partitions") {
			converted = true
			if _, err := conn.PgConn().Exec(ctx, `
CREATE SCHEMA IF NOT EXISTS obj;
CREATE TABLE obj.work_order (
  "_pk" TEXT PRIMARY KEY, "_rid" TEXT NOT NULL UNIQUE, "_version" BIGINT NOT NULL DEFAULT 1,
  "_source_ts" TIMESTAMPTZ, "_edit_ts" TIMESTAMPTZ, "_edited_props" TEXT[] NOT NULL DEFAULT '{}',
  "_deleted" BOOLEAN NOT NULL DEFAULT false, "_created_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
  "_updated_at" TIMESTAMPTZ NOT NULL DEFAULT now(), "status" TEXT, "priority" BIGINT);
INSERT INTO obj.work_order ("_pk", "_rid", "_edit_ts", "_edited_props", "status") VALUES
  ('edited', 'r1', '2026-12-01T08:00:00Z', '{status,priority}', 'DONE'), ('untouched', 'r2', NULL, '{}', 'OPEN')`).ReadAll(); err != nil {
				t.Fatal(err)
			}
		}
		sql, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.PgConn().Exec(ctx, string(sql)).ReadAll(); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
	}
	if !converted {
		t.Fatal("the migration that converts the lists was not found")
	}

	for pk, want := range map[string]string{
		"edited":    `{"status": "2026-12-01T08:00:00+00:00", "priority": "2026-12-01T08:00:00+00:00"}`,
		"untouched": `{}`,
	} {
		var same bool
		var got string
		if err := conn.QueryRow(ctx, `SELECT "_edited_props"::text, "_edited_props" = $2::jsonb FROM obj.work_order WHERE "_pk" = $1`, pk, want).Scan(&got, &same); err != nil {
			t.Fatal(err)
		}
		if !same {
			t.Errorf("%s: edited properties = %s, want %s", pk, got, want)
		}
	}
}
