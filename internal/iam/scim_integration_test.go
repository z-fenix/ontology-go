//go:build integration

package iam

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationSCIM2DirectorySyncAndStrictRLS(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ONTO_TEST_DSN"))
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithStrictRLS(context.Background(), true)
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	tenant.ConfigurePool(cfg)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	orgA := "scim_a_" + suffix
	orgB := "scim_b_" + suffix

	store := NewPGStore(pool)
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 7)
	}
	box, err := NewSecretBox(key)
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{
		Store:      store,
		Compliance: NewPGComplianceStore(pool),
		Box:        box,
		Issuer:     "http://127.0.0.1:8087",
	}

	for _, org := range []string{orgA, orgB} {
		if _, err := pool.Exec(ctx, `INSERT INTO iam.organization (id, name, display_name, status) VALUES ($1, $1, $1, 'ACTIVE') ON CONFLICT (id) DO NOTHING`, org); err != nil {
			t.Fatalf("create org %s: %v", org, err)
		}
	}

	t.Cleanup(func() {
		cctx := context.Background()
		tx, err := pool.Begin(cctx)
		if err == nil {
			_, _ = tx.Exec(cctx, `SET LOCAL session_replication_role = 'replica'`)
			for _, org := range []string{orgA, orgB} {
				_, _ = tx.Exec(cctx, `DELETE FROM iam.audit_log WHERE org_id = $1`, org)
				_, _ = tx.Exec(cctx, `DELETE FROM iam.scim_token WHERE org_id = $1`, org)
				_, _ = tx.Exec(cctx, `DELETE FROM iam.organization WHERE id = $1`, org)
			}
			_ = tx.Commit(cctx)
		}
	})

	tokA, secretA, err := svc.CreateSCIMToken(ctx, orgA, "okta-org-a", "PG strict RLS sync", "admin", 30, "127.0.0.1", "test")
	if err != nil {
		t.Fatalf("CreateSCIMToken(orgA): %v", err)
	}
	_, secretB, err := svc.CreateSCIMToken(ctx, orgB, "entra-org-b", "PG strict RLS sync B", "admin", 30, "127.0.0.1", "test")
	if err != nil {
		t.Fatalf("CreateSCIMToken(orgB): %v", err)
	}

	// Strict PG 19 RLS check on iam.scim_token: orgB cannot list orgA's token, and cannot revoke orgA's token.
	listB, err := store.ListSCIMTokens(ctx, orgB)
	if err != nil || len(listB) != 1 || listB[0].OrgID != orgB {
		t.Fatalf("strict RLS ListSCIMTokens(orgB) failed: list=%+v err=%v", listB, err)
	}
	if err := store.RevokeSCIMToken(ctx, orgB, tokA.ID); err != ErrNotFound {
		t.Fatalf("strict RLS violation: orgB revoked orgA token (err=%v)", err)
	}

	// AuthenticateSCIMToken resolves orgA under strict RLS single-hash lookup policy!
	handler := NewHandler(svc).Routes()
	// Propagate strict RLS on HTTP requests via a tiny middleware wrapper.
	strictHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(tenant.WithStrictRLS(r.Context(), true)))
	})

	createUser := doSCIMReq(t, strictHandler, http.MethodPost, "/scim/v2/Users", secretA, map[string]any{
		"schemas":     []string{SCIMSchemaUser, SCIMSchemaEnterpriseUser},
		"externalId":  "pg-ext-1-" + suffix,
		"userName":    "pg_scim_" + suffix + "@acme.test",
		"displayName": "PG SCIM User",
		"emails":      []map[string]any{{"value": "pg_scim_" + suffix + "@acme.test", "primary": true}},
		SCIMSchemaEnterpriseUser: map[string]any{
			"department":     "Supply Chain",
			"employeeNumber": "PG-001",
		},
	})
	if createUser.Code != http.StatusCreated {
		t.Fatalf("PG SCIM create user = %d %s", createUser.Code, createUser.Body.String())
	}
	var created scimUserResource
	_ = json.Unmarshal(createUser.Body.Bytes(), &created)

	// Confirm orgB cannot view orgA's user via SCIM.
	if resp := doSCIMReq(t, strictHandler, http.MethodGet, "/scim/v2/Users/"+created.ID, secretB, nil); resp.Code != http.StatusNotFound {
		t.Fatalf("expected 404 cross-org GET user, got %d", resp.Code)
	}

	// Create session + PAT on PG, then deactivate via PATCH active=false -> verify both revoked in PG!
	_ = store.CreateSession(ctx, &Session{
		ID: "pg_sess_" + suffix, UserID: created.ID, OrgID: orgA,
		ExpiresAt: time.Now().UTC().Add(time.Hour),
	})
	_ = store.CreatePAT(ctx, &PersonalAccessToken{
		ID: "pg_pat_" + suffix, UserID: created.ID, OrgID: orgA,
		Name: "pg-cli", Prefix: "onto_pat_pg", TokenHash: "pg_pat_hash_" + suffix,
	})

	deact := doSCIMReq(t, strictHandler, http.MethodPatch, "/scim/v2/Users/"+created.ID, secretA, map[string]any{
		"schemas":    []string{SCIMSchemaPatchOp},
		"Operations": []map[string]any{{"op": "replace", "value": map[string]any{"active": false}}},
	})
	if deact.Code != http.StatusOK {
		t.Fatalf("PG SCIM patch active=false = %d %s", deact.Code, deact.Body.String())
	}
	if sess, _ := store.ListSessions(ctx, created.ID, true); len(sess) != 0 {
		t.Fatalf("expected 0 active sessions in PG after SCIM deactivation, got %d", len(sess))
	}
	if pats, _ := store.ListPATs(ctx, created.ID); len(pats) != 1 || pats[0].RevokedAt == nil {
		t.Fatalf("expected PAT revoked in PG after SCIM deactivation, got %+v", pats)
	}

	// Verify last_used_at was updated on tokA under strict RLS.
	listA, err := store.ListSCIMTokens(ctx, orgA)
	if err != nil || len(listA) != 1 || listA[0].LastUsedAt == nil {
		t.Fatalf("expected last_used_at touched on tokA, got %+v err=%v", listA, err)
	}
}
