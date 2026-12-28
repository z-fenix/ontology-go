//go:build integration

package iam

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

func TestOrganizationUsageIsMeasured(t *testing.T) {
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
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	org := fmt.Sprintf("org-usage-%x", time.Now().UnixNano())
	other := org + "-other"
	exec(`CREATE SCHEMA IF NOT EXISTS obj`)
	exec(`GRANT USAGE ON SCHEMA obj TO onto_tenant_rls`)
	for _, table := range []string{"usage_probe", "usage_probe_link"} {
		exec(`DROP TABLE IF EXISTS obj.` + table)
	}
	exec(`CREATE TABLE obj.usage_probe ("_org_id" TEXT NOT NULL, "_pk" TEXT NOT NULL, "_deleted" BOOLEAN NOT NULL DEFAULT false)`)
	exec(`CREATE TABLE obj.usage_probe_link ("_org_id" TEXT NOT NULL, from_pk TEXT, to_pk TEXT, "_deleted" BOOLEAN NOT NULL DEFAULT false)`)
	exec(`GRANT SELECT ON obj.usage_probe, obj.usage_probe_link TO onto_tenant_rls`)
	t.Cleanup(func() {
		exec(`DROP TABLE obj.usage_probe, obj.usage_probe_link`)
		exec(`DELETE FROM media.media_set WHERE org_id = ANY($1)`, []string{org, other})
		exec(`DELETE FROM edits.attachment WHERE org_id = ANY($1)`, []string{org, other})
		exec(`DELETE FROM agent.usage_ledger WHERE org_id = ANY($1)`, []string{org, other})
		exec(`DELETE FROM iam.organization WHERE id = ANY($1)`, []string{org, other})
	})
	for _, o := range []string{org, other} {
		exec(`INSERT INTO iam.organization (id, name, display_name) VALUES ($1, $1, $1)`, o)
		exec(`INSERT INTO iam."user" (org_id, id, username, display_name, status) VALUES ($1, $1 || '-1', $1 || '-1', 'U', 'ACTIVE'), ($1, $1 || '-2', $1 || '-2', 'U', 'ERASED')`, o)
		exec(`INSERT INTO obj.usage_probe ("_org_id", "_pk", "_deleted") VALUES ($1, 'a', false), ($1, 'b', false), ($1, 'c', true)`, o)
		exec(`INSERT INTO obj.usage_probe_link ("_org_id", from_pk, to_pk) VALUES ($1, 'a', 'b')`, o)
		exec(`INSERT INTO edits.attachment (org_id, attachment_id, ontology, s3_key, filename, size_bytes, status, uploader_id, expires_at)
VALUES ($1, $1 || '-kept', 'o', 'k', 'f', 100, 'BOUND', 'alice', now()), ($1, $1 || '-gone', 'o', 'k', 'f', 5000, 'DELETED', 'alice', now())`, o)
		exec(`INSERT INTO media.media_set (org_id, id, ontology, api_name, display_name) VALUES ($1, $1 || '-set', 'o', 'docs', 'Docs')`, o)
		exec(`INSERT INTO media.document (org_id, id, media_set_id, ontology, filename, byte_size) VALUES ($1, $1 || '-doc', $1 || '-set', 'o', 'f', 23)`, o)
		exec(`INSERT INTO agent.usage_ledger (org_id, actor_id, source_kind, cost_cny, created_at)
VALUES ($1, 'alice', 'AGENT_SESSION', 1.5, now()), ($1, 'bob', 'AIP_LOGIC', 2, now()), ($1, 'alice', 'AGENT_SESSION', 40, now() - interval '25 hours')`, o)
	}

	store := NewPGStore(pool)
	for name, strict := range map[string]bool{"shared role": false, "strict row security": true} {
		t.Run(name, func(t *testing.T) {
			ctx := tenant.WithStrictRLS(ctx, strict)
			u, err := store.MeasureOrganizationUsage(ctx, org)
			if err != nil {
				t.Fatal(err)
			}
			if u.Users != 1 || u.Objects != 2 || u.StorageBytes != 123 || u.DailyLLMCostCny != 3.5 {
				t.Errorf("users %d, objects %d, storage %d, cost %g; want 1, 2, 123 and 3.5", u.Users, u.Objects, u.StorageBytes, u.DailyLLMCostCny)
			}
			if n, err := store.CountOrganizationUsers(ctx, org); err != nil || n != 1 {
				t.Errorf("CountOrganizationUsers = %d, %v", n, err)
			}
		})
	}
}
