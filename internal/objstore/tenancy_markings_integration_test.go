//go:build integration

package objstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func applyTenant(ctx context.Context, pool *pgxpool.Pool, s *Store, ont *spec.CompiledOntology, edits ...Edit) (map[ObjectRef]int64, error) {
	var out map[ObjectRef]int64
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		var err error
		out, err = s.ApplyEdits(ctx, tx, ont, edits)
		return err
	})
	return out, err
}

func TestPostgresRLSAndMarkings(t *testing.T) {
	ctx, pool, ont, s := setup(t)

	// Ensure the non-superuser RLS role exists in the test database (normally created by migration 000020).
	_, err := pool.Exec(ctx, `DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    CREATE ROLE onto_tenant_rls NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  END IF;
END $$`)
	if err != nil {
		t.Fatalf("create onto_tenant_rls role: %v", err)
	}

	// Mark Aircraft as TenantScopeShared and re-apply DDL so Aircraft receives the shared SELECT RLS policy
	// while WorkOrder stays TENANT_ISOLATED.
	ont.ObjectTypes["Aircraft"].TenantScope = spec.TenantScopeShared
	if _, err := pool.Exec(ctx, `DROP SCHEMA IF EXISTS "obj" CASCADE`); err != nil {
		t.Fatal(err)
	}
	stmts, err := GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range stmts {
		if _, err := pool.Exec(ctx, st); err != nil {
			t.Fatalf("ddl %v\n%s", err, st)
		}
	}

	orgA := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_a"), true)
	orgB := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_b"), true)
	orgDefault := tenant.WithStrictRLS(tenant.WithOrg(ctx, "default"), true)

	// 1. Seed a SHARED Aircraft in default tenant, and isolated WorkOrders with identical PKs across org_a & org_b.
	if _, err := applyTenant(orgDefault, pool, s, ont, Edit{
		Op: OpCreate, Ref: ObjectRef{Type: "Aircraft", PK: "B-SHARED-01"},
		Changes: map[string]any{"tailNumber": "B-SHARED-01", "model": "A320neo", "status": "ACTIVE"},
	}); err != nil {
		t.Fatalf("seed shared aircraft: %v", err)
	}

	if _, err := applyTenant(orgA, pool, s, ont,
		Edit{Op: OpCreate, Ref: wo("WO-100"), Changes: map[string]any{
			"summary": "org_a open", "status": "OPEN", "priority": 1, "tailNumber": "B-SHARED-01",
			"estimatedCost": "100.00", "dueAt": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		}},
		Edit{Op: OpCreate, Ref: wo("WO-FIN"), Markings: []string{"COMPARTMENT:FINANCE"}, Changes: map[string]any{
			"summary": "org_a finance", "status": "OPEN", "priority": 2, "tailNumber": "B-SHARED-01",
			"estimatedCost": "500.00",
		}},
		Edit{Op: OpCreate, Ref: wo("WO-FIN-CN"), Markings: []string{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"}, Changes: map[string]any{
			"summary": "org_a finance cn", "status": "OPEN", "priority": 3, "tailNumber": "B-SHARED-01",
			"estimatedCost": "900.00",
		}},
	); err != nil {
		t.Fatalf("seed org_a work orders: %v", err)
	}

	// Same PK WO-100 in org_b must coexist via composite PK ("_org_id", "_pk") without colliding with org_a.
	if _, err := applyTenant(orgB, pool, s, ont,
		Edit{Op: OpCreate, Ref: wo("WO-100"), Changes: map[string]any{
			"summary": "org_b secret", "status": "OPEN", "priority": 9, "tailNumber": "B-SHARED-01",
			"estimatedCost": "9999.00",
		}},
		Edit{Op: OpCreate, Ref: wo("WO-B-ONLY"), Changes: map[string]any{
			"summary": "org_b only", "status": "OPEN", "priority": 4, "tailNumber": "B-SHARED-01",
		}},
	); err != nil {
		t.Fatalf("seed org_b work orders: %v", err)
	}

	// 2. Physical PostgreSQL RLS proof: even an UNFILTERED raw SQL SELECT under org_a sees ONLY org_a rows!
	var rawPKs []string
	if err := tenant.WithReadTx(orgA, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(orgA, `SELECT "_pk" FROM obj.mro__work_order ORDER BY "_pk"`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pk string
			if err := rows.Scan(&pk); err != nil {
				return err
			}
			rawPKs = append(rawPKs, pk)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("raw RLS select org_a: %v", err)
	}
	if len(rawPKs) != 3 || rawPKs[0] != "WO-100" || rawPKs[1] != "WO-FIN" || rawPKs[2] != "WO-FIN-CN" {
		t.Fatalf("physical RLS leaked rows to org_a: got %v", rawPKs)
	}

	// Raw cross-tenant INSERT from org_a claiming _org_id='org_b' MUST fail with SQLSTATE 42501 (RLS violation).
	err = pgx.BeginFunc(orgA, pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(orgA, tx); err != nil {
			return err
		}
		_, err := tx.Exec(orgA,
			`INSERT INTO obj.mro__work_order ("_org_id","_pk","_rid","work_order_id","summary","status","tail_number")
			 VALUES ('org_b','WO-INJECT','rid-inj','WO-INJECT','x','OPEN','B-SHARED-01')`)
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("expected PostgreSQL RLS 42501 on cross-tenant INSERT, got %v", err)
	}

	// Raw cross-tenant DELETE from org_a targeting org_b's WO-B-ONLY MUST affect 0 rows.
	var deletedRows int64
	if err := pgx.BeginFunc(orgA, pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(orgA, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(orgA, `DELETE FROM obj.mro__work_order WHERE "_pk" = 'WO-B-ONLY'`)
		if err != nil {
			return err
		}
		deletedRows = tag.RowsAffected()
		return nil
	}); err != nil {
		t.Fatalf("cross-tenant delete check: %v", err)
	}
	if deletedRows != 0 {
		t.Fatalf("physical RLS failed: org_a deleted %d rows belonging to org_b", deletedRows)
	}

	// Store-level read check: org_a gets org_a's WO-100, org_b gets org_b's WO-100, and neither sees the other's rows.
	oA, err := s.Get(orgA, ont, wo("WO-100"))
	if err != nil || oA.Props["summary"] != "org_a open" {
		t.Fatalf("org_a Get(WO-100) = %+v, err=%v", oA, err)
	}
	oB, err := s.Get(orgB, ont, wo("WO-100"))
	if err != nil || oB.Props["summary"] != "org_b secret" {
		t.Fatalf("org_b Get(WO-100) = %+v, err=%v", oB, err)
	}
	if _, err := s.Get(orgA, ont, wo("WO-B-ONLY")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("org_a should not see WO-B-ONLY, got err=%v", err)
	}

	// 3. SHARED TenantScope proof: both org_a and org_b can read default's SHARED Aircraft even under strict RLS.
	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"org_a", orgA},
		{"org_b", orgB},
	} {
		ac, err := s.Get(tc.ctx, ont, ObjectRef{Type: "Aircraft", PK: "B-SHARED-01"})
		if err != nil || ac.Props["model"] != "A320neo" {
			t.Fatalf("%s failed to read SHARED Aircraft under strict RLS: %+v, err=%v", tc.name, ac, err)
		}
		list, _, err := s.Search(tc.ctx, ont, "Aircraft", SearchQuery{})
		if err != nil || len(list) != 1 || list[0].Ref.PK != "B-SHARED-01" {
			t.Fatalf("%s Search SHARED Aircraft = %+v, err=%v", tc.name, list, err)
		}
	}

	// 4. Multi-dimensional CBAC Markings SQL pushdown (_markings <@ $N::text[]) proof (Mandatory AND).
	noneCtx := WithCallerMarkings(orgA, nil)
	finCtx := WithCallerMarkings(orgA, []string{"COMPARTMENT:FINANCE"})
	finCnCtx := WithCallerMarkings(orgA, []string{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"})

	// Caller with no markings sees only WO-100.
	rows, _, err := s.Search(noneCtx, ont, "WorkOrder", SearchQuery{})
	if err != nil || len(rows) != 1 || rows[0].Ref.PK != "WO-100" {
		t.Fatalf("no-markings Search = %+v, err=%v", rows, err)
	}
	if _, err := s.Get(noneCtx, ont, wo("WO-FIN")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no-markings Get(WO-FIN) should be blocked, got %v", err)
	}

	// Caller with only COMPARTMENT:FINANCE sees WO-100 & WO-FIN, NOT WO-FIN-CN (Mandatory AND).
	rows, _, err = s.Search(finCtx, ont, "WorkOrder", SearchQuery{})
	if err != nil || len(rows) != 2 {
		t.Fatalf("finance-only Search = %d rows (%+v), err=%v", len(rows), rows, err)
	}
	// Aggregate with RestrictPKs MUST still enforce markings and tenant isolation without arg mismatch.
	agg, _, err := s.Aggregate(finCtx, ont, "WorkOrder", AggQuery{
		RestrictPKs: []string{"WO-100", "WO-FIN", "WO-FIN-CN"},
		Metrics:     []Metric{{Op: "count"}, {Op: "sum", Field: "estimatedCost"}},
	})
	if err != nil || len(agg) != 1 || agg[0].Metrics["count"] != int64(2) || agg[0].Metrics["sum_estimatedCost"] != "600.00" {
		t.Fatalf("finance-only Aggregate with RestrictPKs = %+v, err=%v", agg, err)
	}

	// Caller holding BOTH markings sees all 3 org_a WorkOrders (and still 0 org_b WorkOrders).
	rows, _, err = s.Search(finCnCtx, ont, "WorkOrder", SearchQuery{
		RestrictPKs: []string{"WO-100", "WO-FIN", "WO-FIN-CN", "WO-B-ONLY"},
	})
	if err != nil || len(rows) != 3 {
		t.Fatalf("full-markings Search = %d rows, err=%v", len(rows), err)
	}
	if len(rows[2].Markings) != 2 {
		t.Fatalf("expected WO-FIN-CN to return 2 markings, got %v", rows[2].Markings)
	}
}
