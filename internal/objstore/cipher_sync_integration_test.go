//go:build integration

package objstore_test

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
)

// Every synchronisation delivers all values again. An encrypted one that is the same as before must not count as a
// change: it would give the object a new version, a snapshot and an event each time.
func TestSyncKeepsUnchangedEncryptedValues(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	oldKey, newKey := []byte("0123456789abcdef0123456789abcdef"), []byte("fedcba9876543210fedcba9876543210")
	vault := func(key []byte, retired ...[]byte) *secrets.Store {
		v, err := secrets.NewStoreWithPrevious(nil, key, retired)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	const (
		single = "  datasource: { connector: crm, table: customers, primaryKeyColumn: id }\n"
		two    = "  datasources:\n    - { id: crm, connector: crm, table: customers, primaryKeyColumn: id, lifecycle: PRIMARY, priority: 100 }\n" +
			"    - { id: shop, connector: crm, table: buyers, primaryKeyColumn: id, lifecycle: PRIMARY, priority: 50 }\n"
	)
	for name, tc := range map[string]struct {
		datasource string
		opts       objstore.SyncOptions
	}{
		"one datasource":                {single, objstore.SyncOptions{EmitOutbox: true}},
		"one datasource without events": {single, objstore.SyncOptions{}},
		"several datasources":           {two, objstore.SyncOptions{SourceID: "crm", EmitOutbox: true}},
		"pipeline":                      {single, objstore.SyncOptions{PipelineID: "p1", EmitOutbox: true}},
	} {
		t.Run(name, func(t *testing.T) {
			ontology := "sync_" + strconv.FormatInt(time.Now().UnixNano(), 36)
			files, diags := spec.LoadFS(fstest.MapFS{
				"ontology.yaml": {Data: []byte("ontology:\n  apiName: " + ontology + "\n  displayName: Sync\n  connectors:\n    crm: { type: postgres }\n  cipherChannels:\n    - apiName: piiVault\n")},
				"customer.yaml": {Data: []byte("objectType:\n  apiName: Customer\n  primaryKey: id\n  titleProperty: name\n" + tc.datasource +
					"  properties:\n    id: { type: string, required: true }\n    name: { type: string }\n    phone: { type: string, cipher: { channel: piiVault, maskPattern: last4 } }\n")},
			}, ".")
			ont, compiled := spec.Compile(files)
			if diags = append(diags, compiled...); diags.HasErrors(false) {
				t.Fatal(diags)
			}
			ont.Version = 1
			ddl, err := objstore.PlanDDL(nil, ont)
			if err != nil {
				t.Fatal(err)
			}
			for _, stmt := range ddl {
				if _, err := pool.Exec(ctx, stmt); err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			table := ont.ObjectTypes["Customer"].TableName
			t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+table+" CASCADE") })

			store, ts := objstore.New(pool), time.Now().UTC().Truncate(time.Microsecond)
			sync := func(v *secrets.Store, phones ...string) objstore.SyncStats {
				t.Helper()
				store.CipherSealer = v.SealCipherUpdate
				ts = ts.Add(time.Minute)
				var rows []objstore.SourceRow
				for i, phone := range phones {
					pk := "C-" + strconv.Itoa(i)
					rows = append(rows, objstore.SourceRow{PK: pk, TS: ts, Props: map[string]any{"id": pk, "name": "n", "phone": phone}})
				}
				var st objstore.SyncStats
				if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
					st, err = store.UpsertFromSourceWith(ctx, tx, ont, "Customer", rows, tc.opts)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return st
			}
			check := func(step string, got, want objstore.SyncStats, v *secrets.Store, wantPhones, wantVersions string) {
				t.Helper()
				if got != want {
					t.Errorf("%s: %+v, want %+v", step, got, want)
				}
				rows, err := pool.Query(ctx, "SELECT phone, _version::text FROM "+table+" ORDER BY _pk")
				if err != nil {
					t.Fatal(err)
				}
				var phones, versions []string
				for rows.Next() {
					var phone, version string
					if err := rows.Scan(&phone, &version); err != nil {
						t.Fatal(err)
					}
					if phone, _, err = v.OpenCipherValue(ctx, "piiVault", phone); err != nil {
						t.Errorf("%s: %v", step, err)
					}
					phones, versions = append(phones, phone), append(versions, version)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				if p, n := strings.Join(phones, " "), strings.Join(versions, " "); p != wantPhones || n != wantVersions {
					t.Errorf("%s: phones %q in versions %q, want %q in %q", step, p, n, wantPhones, wantVersions)
				}
			}

			before := vault(oldKey)
			check("first", sync(before, "13800000001", "13800000002"), objstore.SyncStats{Inserted: 2}, before, "13800000001 13800000002", "1 1")
			check("same values", sync(before, "13800000001", "13800000002"), objstore.SyncStats{Unchanged: 2}, before, "13800000001 13800000002", "1 1")
			check("one change", sync(before, "13800000001", "13900000002"), objstore.SyncStats{Updated: 1, Unchanged: 1}, before, "13800000001 13900000002", "1 2")
			// A new key replaces the ciphertext once, so that the retired one is no longer needed for it.
			rotating, after := vault(newKey, oldKey), vault(newKey)
			check("new key", sync(rotating, "13800000001", "13900000002"), objstore.SyncStats{Updated: 2}, after, "13800000001 13900000002", "2 3")
			check("same values, new key", sync(rotating, "13800000001", "13900000002"), objstore.SyncStats{Unchanged: 2}, after, "13800000001 13900000002", "2 3")
		})
	}
}
