//go:build integration

package eventsub

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type recordingTarget struct {
	mu      sync.Mutex
	fail    bool
	events  []DeliveredEvent
	failErr error
}

func (r *recordingTarget) Open(_ context.Context, _ *spec.CompiledOntology, _ *spec.EventSubscription) (Target, error) {
	return r, nil
}

func (r *recordingTarget) Deliver(_ context.Context, ev DeliveredEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail {
		if r.failErr != nil {
			return r.failErr
		}
		return errors.New("downstream webhook 503")
	}
	r.events = append(r.events, ev)
	return nil
}

func (r *recordingTarget) Close() {}

func TestIntegrationEventSubscriptionFlushAuditAndDLQReplayRevocation(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), tenant.DefaultOrgID), true)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Clean event subscription & outbox tables for supply ontology.
	for _, stmt := range []string{
		`DELETE FROM edits.event_subscription_dlq WHERE ontology = 'supply'`,
		`DELETE FROM edits.event_subscription_cursor WHERE ontology = 'supply'`,
		`DELETE FROM edits.outbox WHERE ontology = 'supply'`,
		`DELETE FROM iam.user_group WHERE user_id = 'usr_svc_eventsub_it'`,
		`DELETE FROM iam.principal_marking WHERE subject_id = 'usr_svc_eventsub_it'`,
		`DELETE FROM iam."user" WHERE id = 'usr_svc_eventsub_it'`,
		`INSERT INTO iam.organization (id, name, display_name) VALUES ('default', 'default', 'Default') ON CONFLICT (id) DO NOTHING`,
		`INSERT INTO iam."user" (id, org_id, username, display_name, kind, status, clearance, attributes)
		 VALUES ('usr_svc_eventsub_it', 'default', 'svc-apac-ops-it', 'APAC Ops Event Consumer', 'SERVICE', 'ACTIVE', 'INTERNAL', '{"department":"ops-apac"}'::jsonb)`,
		`INSERT INTO iam.service_principal_grant (id, org_id, ontology, principal_id) VALUES ('spg_eventsub_it', 'default', 'supply', 'usr_svc_eventsub_it')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}

	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: supply
  displayName: Supply
  cipherChannels:
    - apiName: pii
      defaultMaskPattern: last4
`)},
		"objects.yaml": {Data: []byte(`objectType:
  apiName: SupplyAlert
  primaryKey: alertId
  titleProperty: alertId
  restrictedView:
    combine: ALL
    rules:
      - name: dept
        expr: "department == actor.department"
  properties:
    alertId: { type: string, required: true }
    region: { type: string }
    department: { type: string }
    severity: { type: string }
    secretMargin: { type: string, sensitivity: RESTRICTED }
    contactPhone: { type: string, cipher: { channel: pii, maskPattern: last4 } }
`)},
		"webhooks.yaml": {Data: []byte(`webhooks:
  - name: apacOpsWebhook
    url: "https://ops.internal/events"
`)},
		"events.yaml": {Data: []byte(`eventSubscriptions:
  - apiName: apacAlerts
    objectType: SupplyAlert
    principalId: svc-apac-ops-it
    filter: { eq: { field: region, value: APAC } }
    events: [ADDED, MODIFIED, REMOVED]
    target: { webhook: apacOpsWebhook }
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}

	tgt := &recordingTarget{}
	readAudit := audit.NewPGReadAuditStore(pool)
	eng := &Engine{
		Pool:       pool,
		Principals: serviceprincipal.NewPGResolver(pool),
		Evaluator:  Evaluator{Authorizer: authz.AllowAll{}},
		Targets:    tgt,
		ReadAudit:  readAudit,
		OwnerID:    "it-worker",
	}

	// Emit one authorized APAC alert and one unauthorized EMEA alert.
	err = tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		if err := objstore.EmitObjectEdited(ctx, tx, "SupplyAlert", "AL-APAC-1", objstore.ObjectEditedPayload{
			Ontology:        "supply",
			Source:          objstore.OutboxSourceAction,
			Op:              objstore.OpCreate,
			OntologyVersion: 1,
			After: map[string]any{
				"alertId":      "AL-APAC-1",
				"region":       "APAC",
				"department":   "ops-apac",
				"severity":     "CRITICAL",
				"secretMargin": "$5M",
				"contactPhone": secrets.CipherEnvelopePrefix + "secret-phone",
			},
		}); err != nil {
			return err
		}
		return objstore.EmitObjectEdited(ctx, tx, "SupplyAlert", "AL-EMEA-1", objstore.ObjectEditedPayload{
			Ontology:        "supply",
			Source:          objstore.OutboxSourceAction,
			Op:              objstore.OpCreate,
			OntologyVersion: 1,
			After: map[string]any{
				"alertId": "AL-EMEA-1", "region": "EMEA", "department": "ops-emea", "severity": "CRITICAL",
			},
		})
	})
	if err != nil {
		t.Fatalf("emit outbox: %v", err)
	}

	// 1. Flush succeeds for AL-APAC-1, silently drops AL-EMEA-1, masks Cipher, strips secretMargin, and logs audit.read_log.
	res, err := eng.FlushOntology(ctx, ont)
	if err != nil {
		t.Fatalf("FlushOntology: %v", err)
	}
	if res.Delivered != 1 || res.Dropped != 1 || res.DeadLet != 0 {
		t.Fatalf("flush counts = %+v, want delivered=1 dropped=1 dlq=0", res)
	}
	if len(tgt.events) != 1 || tgt.events[0].PK != "AL-APAC-1" || tgt.events[0].EventType != "ADDED" {
		t.Fatalf("delivered events = %+v", tgt.events)
	}
	if _, leaked := tgt.events[0].Properties["secretMargin"]; leaked {
		t.Fatalf("secretMargin leaked in delivered event: %+v", tgt.events[0].Properties)
	}
	if phone, _ := tgt.events[0].Properties["contactPhone"].(string); strings.Contains(phone, secrets.CipherEnvelopePrefix) {
		t.Fatalf("raw cipher envelope leaked: %q", phone)
	}
	reads, err := readAudit.ListReads(ctx, audit.ReadAuditFilter{
		Ontology: "supply", Channel: "event_subscription", ObjectPK: "AL-APAC-1", Limit: 10,
	})
	if err != nil || len(reads) == 0 {
		t.Fatalf("expected audit.read_log row for channel=event_subscription, got len=%d err=%v", len(reads), err)
	}

	// 2. Simulate downstream outage -> event lands in edits.event_subscription_dlq.
	tgt.fail = true
	err = tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		return objstore.EmitObjectEdited(ctx, tx, "SupplyAlert", "AL-APAC-2", objstore.ObjectEditedPayload{
			Ontology:        "supply",
			Source:          objstore.OutboxSourceAction,
			Op:              objstore.OpCreate,
			OntologyVersion: 1,
			After: map[string]any{
				"alertId": "AL-APAC-2", "region": "APAC", "department": "ops-apac", "severity": "HIGH",
			},
		})
	})
	if err != nil {
		t.Fatalf("emit AL-APAC-2: %v", err)
	}
	res2, err := eng.FlushOntology(ctx, ont)
	if err != nil || res2.DeadLet != 1 {
		t.Fatalf("expected 1 DLQ row on target failure, got res=%+v err=%v", res2, err)
	}
	dlqItems, err := ListDLQ(ctx, pool, "supply", DLQStatusPending, 10)
	if err != nil || len(dlqItems) != 1 || dlqItems[0].PK != "AL-APAC-2" {
		t.Fatalf("ListDLQ = %+v err=%v", dlqItems, err)
	}

	// 3. Revoke service principal access (DISABLE user in iam.user), restore target, and replay DLQ:
	//    Replay MUST re-authorize live and drop as DROPPED_UNAUTHORIZED with ZERO outbound delivery!
	if _, err := pool.Exec(ctx, `UPDATE iam."user" SET status = 'DISABLED' WHERE id = 'usr_svc_eventsub_it'`); err != nil {
		t.Fatalf("disable service principal: %v", err)
	}
	tgt.fail = false
	beforeDelivered := len(tgt.events)
	replayed, err := eng.ReplayDLQ(ctx, ont, dlqItems[0].ID)
	if err != nil {
		t.Fatalf("ReplayDLQ: %v", err)
	}
	if replayed.Status != DLQStatusDroppedUnauthorized {
		t.Fatalf("expected DROPPED_UNAUTHORIZED after revoking principal, got %+v", replayed)
	}
	if len(tgt.events) != beforeDelivered {
		t.Fatalf("unauthorized DLQ replay must NOT push externally; got %d events (was %d)", len(tgt.events), beforeDelivered)
	}
}
