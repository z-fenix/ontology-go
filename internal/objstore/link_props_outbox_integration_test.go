//go:build integration

package objstore

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/tenant"
)

func TestLinkPropertiesAndOutboxNotify(t *testing.T) {
	ctx, pool, ont, s := setup(t)
	ctx = tenant.WithOrg(ctx, "default")

	acRef := ObjectRef{Type: "Aircraft", PK: "9V-EDGE"}
	partRef := ObjectRef{Type: "Part", PK: "SN-EDGE-1"}

	// Seed an Aircraft and a Part for join-table link edge property round-trip verification.
	if _, err := applyTenant(ctx, pool, s, ont,
		Edit{
			Op:      OpCreate,
			Ref:     acRef,
			Changes: map[string]any{"tailNumber": "9V-EDGE", "model": "A350-900", "status": "ACTIVE"},
		},
		Edit{
			Op:      OpCreate,
			Ref:     partRef,
			Changes: map[string]any{"partSerialNumber": "SN-EDGE-1", "partNumber": "PN-EDGE-9", "description": "APU"},
		},
	); err != nil {
		t.Fatalf("seed aircraft & part: %v", err)
	}

	// 1. OpLink with typed edge properties.
	if _, err := applyTenant(ctx, pool, s, ont, Edit{
		Op:       OpLink,
		Ref:      acRef,
		LinkType: "aircraftParts",
		Target:   partRef,
		Changes: map[string]any{
			"quantity":        2,
			"installPosition": "TAIL-BAY-1",
			"unitCost":        "15250.50",
		},
	}); err != nil {
		t.Fatalf("OpLink with edge properties: %v", err)
	}

	items, err := s.LinksScoped(ctx, ont, acRef, "parts", 10, nil)
	if err != nil {
		t.Fatalf("LinksScoped after OpLink: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 linked part, got %d", len(items))
	}
	ep := items[0].EdgeProps
	if ep["quantity"] != int64(2) || ep["installPosition"] != "TAIL-BAY-1" || ep["unitCost"] != "15250.50" {
		t.Fatalf("unexpected EdgeProps after OpLink: %#v", ep)
	}

	// 2. OpUpdateLink mutates selected edge columns while preserving untouched ones.
	if _, err := applyTenant(ctx, pool, s, ont, Edit{
		Op:       OpUpdateLink,
		Ref:      acRef,
		LinkType: "aircraftParts",
		Target:   partRef,
		Changes: map[string]any{
			"quantity":        4,
			"installPosition": "TAIL-BAY-2",
		},
	}); err != nil {
		t.Fatalf("OpUpdateLink: %v", err)
	}

	items, err = s.LinksScoped(ctx, ont, acRef, "parts", 10, nil)
	if err != nil {
		t.Fatalf("LinksScoped after OpUpdateLink: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("expected 1 linked part after update, got %d", len(items))
	}
	ep = items[0].EdgeProps
	if ep["quantity"] != int64(4) || ep["installPosition"] != "TAIL-BAY-2" || ep["unitCost"] != "15250.50" {
		t.Fatalf("unexpected EdgeProps after OpUpdateLink: %#v", ep)
	}

	// 3. OpUnlink soft-deletes the link row.
	if _, err := applyTenant(ctx, pool, s, ont, Edit{
		Op:       OpUnlink,
		Ref:      acRef,
		LinkType: "aircraftParts",
		Target:   partRef,
	}); err != nil {
		t.Fatalf("OpUnlink: %v", err)
	}
	items, err = s.LinksScoped(ctx, ont, acRef, "parts", 10, nil)
	if err != nil {
		t.Fatalf("LinksScoped after OpUnlink: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("expected 0 linked parts after OpUnlink, got %d", len(items))
	}

	// 4. Transactional edits.outbox + pg_notify('onto_outbox') delivery.
	if _, err := pool.Exec(ctx, `
		CREATE SCHEMA IF NOT EXISTS edits;
		CREATE TABLE IF NOT EXISTS edits.outbox (
			id BIGSERIAL PRIMARY KEY,
			org_id TEXT NOT NULL DEFAULT 'default',
			ontology TEXT NOT NULL DEFAULT '',
			aggregate TEXT NOT NULL,
			aggregate_id TEXT NOT NULL,
			event_type TEXT NOT NULL,
			payload JSONB NOT NULL,
			created_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		t.Fatalf("ensure edits.outbox: %v", err)
	}

	listener, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire listener: %v", err)
	}
	defer listener.Release()
	if _, err := listener.Exec(ctx, `LISTEN `+OutboxNotifyChannel); err != nil {
		t.Fatalf("LISTEN %s: %v", OutboxNotifyChannel, err)
	}

	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return EmitObjectEdited(ctx, tx, "Aircraft", "9V-EDGE", ObjectEditedPayload{
			OrgID:           "default",
			Ontology:        ont.APIName,
			Source:          OutboxSourceAction,
			Op:              OpModify,
			OntologyVersion: 2,
			ChangedFields:   []string{"status"},
		})
	}); err != nil {
		t.Fatalf("EmitObjectEdited: %v", err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	n, err := listener.Conn().WaitForNotification(waitCtx)
	if err != nil {
		t.Fatalf("WaitForNotification: %v", err)
	}
	if n.Channel != OutboxNotifyChannel {
		t.Fatalf("expected channel %s, got %s", OutboxNotifyChannel, n.Channel)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(n.Payload), &payload); err != nil {
		t.Fatalf("unmarshal notify payload: %v", err)
	}
	if payload["ontology"] != ont.APIName || payload["objectType"] != "Aircraft" || payload["pk"] != "9V-EDGE" || payload["orgId"] != "default" {
		t.Fatalf("unexpected notify payload: %#v", payload)
	}
	if seq, ok := payload["seq"].(float64); !ok || seq <= 0 {
		t.Fatalf("expected positive seq in notify payload, got %#v", payload["seq"])
	}
}
