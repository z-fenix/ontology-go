//go:build integration

package iam

import (
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestIntegrationReservedUsernamesAreRefused(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	org := "names-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	if _, err := pool.Exec(t.Context(), `INSERT INTO iam.organization (id, name, display_name, status) VALUES ($1, $1, $1, 'ACTIVE')`, org); err != nil {
		t.Fatal(err)
	}
	store := NewPGStore(pool)
	reservedStoreContract(t, store, org)
	formerNamesStoreContract(t, store, org)

	// An account from before the names were refused can still be disabled.
	if _, err := pool.Exec(t.Context(), `INSERT INTO iam."user" (id, org_id, username, display_name, kind) VALUES ($1, $2, $1, $1, 'SERVICE')`, "client:old-"+org, org); err != nil {
		t.Fatal(err)
	}
	u, err := store.GetUser(t.Context(), "client:old-"+org)
	if err != nil {
		t.Fatal(err)
	}
	u.Status = UserStatusDisabled
	if err := store.UpsertUser(t.Context(), u); err != nil {
		t.Errorf("disable the account: %v", err)
	}
}
