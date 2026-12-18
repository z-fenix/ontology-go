//go:build integration

package iam

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ownKeys keeps signing keys out of the database: the keys there belong to another master key.
type ownKeys struct {
	Store
	keys *MemStore
}

func (s ownKeys) ListSigningKeys(ctx context.Context) ([]SigningKey, error) {
	return s.keys.ListSigningKeys(ctx)
}

func (s ownKeys) CreateSigningKey(ctx context.Context, sk *SigningKey) error {
	return s.keys.CreateSigningKey(ctx, sk)
}

// Requires ONTO_TEST_DSN with migrations applied.
func TestFederationStateInPostgreSQL(t *testing.T) {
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
	store := NewPGStore(pool)
	run := strconv.FormatInt(time.Now().UnixNano(), 36)
	idp, subject := "idp-"+run, "newcomer-"+run
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM iam.identity_provider WHERE id IN ($1, 'linked-' || $1)`, idp)
		_, _ = pool.Exec(ctx, `DELETE FROM iam.user WHERE username=$1`, subject)
	})
	checkSignInAcrossReplicas(t, ownKeys{store, NewMemStore()}, idp, subject)

	for state, expires := range map[string]time.Time{"live-" + run: time.Now().Add(time.Minute), "stale-" + run: time.Now().Add(-time.Second)} {
		if err := store.CreateFederationState(ctx, &FederationState{State: state, ProviderID: idp, ReturnTo: "/r", LinkUserID: "u", LinkSession: "s", ExpiresAt: expires}); err != nil {
			t.Fatal(err)
		}
	}
	var stored int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM iam.federation_state WHERE state_hash=$1`, "live-"+run).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("the state itself is stored (%d, %v), want only its hash", stored, err)
	}
	if _, err := store.ConsumeFederationState(ctx, "stale-"+run); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired state: %v, want ErrNotFound", err)
	}
	st, err := store.ConsumeFederationState(ctx, "live-"+run)
	if err != nil || st.ProviderID != idp || st.ReturnTo != "/r" || st.LinkUserID != "u" || st.LinkSession != "s" {
		t.Errorf("live state = %+v, %v", st, err)
	}
	if _, err := store.ConsumeFederationState(ctx, "live-"+run); !errors.Is(err, ErrNotFound) {
		t.Errorf("state used twice: %v, want ErrNotFound", err)
	}
}
