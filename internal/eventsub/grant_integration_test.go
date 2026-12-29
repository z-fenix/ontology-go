//go:build integration

package eventsub

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationDeliveryNeedsAGrantToTheOntology(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	base := context.Background()
	pool, err := pgxpool.New(base, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(base, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	org := "subs-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	other := org + "-b"
	for _, o := range []string{org, other} {
		exec(`INSERT INTO iam.organization (id, name, display_name) VALUES ($1, $1, $1)`, o)
		exec(`INSERT INTO iam."user" (id, org_id, username, display_name, kind) VALUES ($1 || '-id', $1, $1 || '-svc', 'S', 'SERVICE')`, o)
		t.Cleanup(func() {
			for _, table := range []string{"edits.event_subscription_dlq", "edits.event_subscription_cursor", "edits.outbox", `iam."user"`} {
				_, _ = pool.Exec(base, `DELETE FROM `+table+` WHERE org_id = $1`, o)
			}
			_, _ = pool.Exec(base, `DELETE FROM iam.organization WHERE id = $1`, o)
		})
	}
	ctx := tenant.WithStrictRLS(tenant.WithOrg(base, org), true)

	files, diags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: orders\n  displayName: Orders\n")},
		"order.yaml": {Data: []byte(`objectType:
  apiName: PurchaseOrder
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
`)},
		"hooks.yaml": {Data: []byte("webhooks:\n  - name: orderHook\n    url: \"https://orders.internal/events\"\n")},
		"events.yaml": {Data: []byte(`eventSubscriptions:
  - apiName: orderChanges
    objectType: PurchaseOrder
    principalId: svc-orders
    events: [ADDED]
    target: { webhook: orderHook }
`)},
	}, "mem")
	if diags.HasErrors(false) {
		t.Fatal(diags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatal(diags)
	}
	ont.EventSubscriptions["orderChanges"].PrincipalID = org + "-svc"
	target := &recordingTarget{}
	eng := &Engine{Pool: pool, Principals: serviceprincipal.NewPGResolver(pool), Evaluator: Evaluator{Authorizer: authz.AllowAll{}},
		Targets: target, ReadAudit: audit.NewPGReadAuditStore(pool), OwnerID: "grant-test"}

	emit := func(pk string) {
		t.Helper()
		if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
			return objstore.EmitObjectEdited(ctx, tx, "PurchaseOrder", pk, objstore.ObjectEditedPayload{Ontology: "orders",
				Source: objstore.OutboxSourceAction, Op: objstore.OpCreate, OntologyVersion: 1, After: map[string]any{"id": pk}})
		}); err != nil {
			t.Fatal(err)
		}
	}
	delivered := func(name string, want ...string) {
		t.Helper()
		var got []string
		for _, ev := range target.events {
			got = append(got, ev.PK)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: delivered %v, want %v", name, got, want)
		}
	}
	status := func() SubscriptionStatus {
		t.Helper()
		list, err := ListSubscriptionStatuses(ctx, pool, ont)
		if err != nil || len(list) != 1 {
			t.Fatalf("statuses %+v, %v", list, err)
		}
		return list[0]
	}
	waits := func(name string) {
		t.Helper()
		before := status()
		res, err := eng.FlushOntology(ctx, ont)
		if !errors.Is(err, serviceprincipal.ErrNotGranted) || res != (FlushResult{}) {
			t.Errorf("%s: %+v, %v; want ErrNotGranted", name, res, err)
		}
		if s := status(); s.LastOutboxID != before.LastOutboxID || s.Lag == 0 || !strings.Contains(s.LastError, serviceprincipal.ErrNotGranted.Error()) {
			t.Errorf("%s: %+v, want the event to wait", name, s)
		}
	}
	grants := &iam.PGServicePrincipalGrantStore{Pool: pool}
	grant := func(org, ontology string) string {
		t.Helper()
		g, err := grants.SaveServicePrincipalGrant(base, iam.ServicePrincipalGrant{OrgID: org, Ontology: ontology, PrincipalID: org + "-id"})
		if err != nil {
			t.Fatal(err)
		}
		return g.ID
	}
	revoke := func(id string) {
		t.Helper()
		if err := grants.DeleteServicePrincipalGrant(base, org, id); err != nil {
			t.Fatal(err)
		}
	}

	emit("PO-1")
	waits("no grant")
	grant(org, "invoices")
	waits("granted to another ontology")
	grant(other, "orders")
	waits("granted in another organization")

	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	worker := &Worker{Engine: eng, Load: func(context.Context) (*spec.CompiledOntology, error) { return ont, nil }}
	worker.tick(ctx)
	worker.tick(ctx)
	slog.SetDefault(previous)
	if n := strings.Count(logged.String(), "eventsub flush failed"); n != 1 {
		t.Errorf("a missing grant was logged %d times in two ticks:\n%s", n, logged.String())
	}

	id := grant(org, "orders")
	if res, err := eng.FlushOntology(ctx, ont); err != nil || res.Delivered != 1 {
		t.Errorf("granted: %+v, %v", res, err)
	}
	delivered("granted", "PO-1")
	if s := status(); s.Lag != 0 || s.LastError != "" {
		t.Errorf("granted: %+v", s)
	}

	target.fail = true
	emit("PO-2")
	if res, err := eng.FlushOntology(ctx, ont); err != nil || res.DeadLet != 1 {
		t.Fatalf("failing target: %+v, %v", res, err)
	}
	target.fail = false
	revoke(id)
	emit("PO-3")
	waits("grant revoked")
	entries, err := ListDLQ(ctx, pool, "orders", DLQStatusPending, 10)
	if err != nil || len(entries) != 1 {
		t.Fatalf("dead letters %+v, %v", entries, err)
	}
	entry, err := eng.ReplayDLQ(ctx, ont, entries[0].ID)
	if err != nil || entry.Status != DLQStatusPending || !strings.Contains(entry.LastError, serviceprincipal.ErrNotGranted.Error()) {
		t.Errorf("replay without a grant: %+v, %v", entry, err)
	}
	delivered("grant revoked", "PO-1")

	grant(org, "orders")
	if entry, err = eng.ReplayDLQ(ctx, ont, entries[0].ID); err != nil || entry.Status != DLQStatusReplayed {
		t.Errorf("replay after the grant: %+v, %v", entry, err)
	}
	if res, err := eng.FlushOntology(ctx, ont); err != nil || res.Delivered != 1 {
		t.Errorf("granted again: %+v, %v", res, err)
	}
	delivered("granted again", "PO-1", "PO-2", "PO-3")

	// The events of a disabled account do not wait, and the reason is another one.
	exec(`UPDATE iam."user" SET status = 'DISABLED' WHERE id = $1`, org+"-id")
	emit("PO-4")
	if res, err := eng.FlushOntology(ctx, ont); err != nil || res != (FlushResult{Dropped: 1}) {
		t.Errorf("disabled account: %+v, %v", res, err)
	}
	if s := status(); s.Lag != 0 || !strings.Contains(s.LastError, serviceprincipal.ErrNotActive.Error()) {
		t.Errorf("disabled account: %+v", s)
	}

	// The same goes for an account of another organization, which that organization granted to its ontology.
	ont.EventSubscriptions["orderChanges"].PrincipalID = other + "-svc"
	emit("PO-5")
	if res, err := eng.FlushOntology(ctx, ont); err != nil || res != (FlushResult{Dropped: 1}) {
		t.Errorf("account of another organization: %+v, %v", res, err)
	}
	delivered("not active", "PO-1", "PO-2", "PO-3")
}
