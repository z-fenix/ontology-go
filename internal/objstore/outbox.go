package objstore

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"

	"github.com/acme/ontology/internal/tenant"
)

// Outbox event sources for ObjectEdited events.
const (
	OutboxSourceAction           = "ACTION"
	OutboxSourceDatasource       = "DATASOURCE"
	OutboxSourceQuarantineReplay = "QUARANTINE_REPLAY"
)

// ObjectEditedPayload is the unified payload written to edits.outbox for every effective object
// mutation, whether initiated by an Action (PGCommitter) or by a Datasource sync (Indexer).
type ObjectEditedPayload struct {
	OrgID           string         `json:"orgId,omitempty"`
	Ontology        string         `json:"ontology,omitempty"`
	Source          string         `json:"source"`
	Op              EditOp         `json:"op"`
	OntologyVersion int64          `json:"ontologyVersion"`
	InitialSync     bool           `json:"initialSync,omitempty"`
	ActionRID       string         `json:"actionRid,omitempty"`
	EditID          int64          `json:"editId,omitempty"`
	ChangedFields   []string       `json:"changedFields,omitempty"`
	Before          map[string]any `json:"before,omitempty"`
	After           map[string]any `json:"after,omitempty"`
	BeforeMarkings  []string       `json:"beforeMarkings,omitempty"`
	AfterMarkings   []string       `json:"afterMarkings,omitempty"`
	CausalDepth     int            `json:"causalDepth,omitempty"`
}

// OutboxNotifyChannel is the PostgreSQL LISTEN/NOTIFY channel fired on every edits.outbox insert.
const OutboxNotifyChannel = "onto_outbox"

// objectEvent is the ObjectEdited event of one object.
type objectEvent struct {
	pk      string
	payload ObjectEditedPayload
}

// EmitObjectEdited inserts a unified ObjectEdited row into edits.outbox inside tx and fires a
// lightweight transactional pg_notify so Live ObjectSet SSE subscribers wake immediately on commit.
// From here until tx ends, consumers of the outbox wait for it; a transaction that goes on for long uses
// HoldObjectEdited instead.
func EmitObjectEdited(ctx context.Context, tx DB, objectType, pk string, p ObjectEditedPayload) error {
	return insertEvents(ctx, tx, insertOutbox, objectType, []objectEvent{{pk, p}})
}

// EmitObjectEditedID inserts one ObjectEdited row into edits.outbox, notifies listeners, and returns
// the assigned outbox sequence ID so callers can correlate per-object writeback status rows in tx.
func EmitObjectEditedID(ctx context.Context, tx DB, objectType, pk string, p ObjectEditedPayload) (int64, error) {
	org, raw, err := encodeObjectEdited(ctx, &p)
	if err != nil {
		return 0, err
	}
	var outboxID int64
	err = tx.QueryRow(ctx, `WITH e AS (
  INSERT INTO edits.outbox (org_id, ontology, aggregate, aggregate_id, event_type, payload)
  VALUES ($1, $2, $3, $4, 'ObjectEdited', $5::jsonb)
  RETURNING *
)
SELECT e.id FROM e, LATERAL pg_notify('`+OutboxNotifyChannel+`', jsonb_build_object('seq', e.id, 'orgId', e.org_id, 'ontology', e.ontology,
  'objectType', e.aggregate, 'pk', e.aggregate_id, 'op', e.payload->>'op')::text)`, org, p.Ontology, objectType, pk, string(raw)).Scan(&outboxID)
	return outboxID, err
}

// newEvents are the events that insertEvents passes, in their order.
const newEvents = `unnest($2::text[], $3::text[], $4::text[], $5::text[]) WITH ORDINALITY AS n(org_id, ontology, pk, payload, position)
  ORDER BY n.position`

const insertOutbox = `WITH e AS (
  INSERT INTO edits.outbox (org_id, ontology, aggregate, aggregate_id, event_type, payload)
  SELECT n.org_id, n.ontology, $1, n.pk, 'ObjectEdited', n.payload::jsonb FROM ` + newEvents + ` RETURNING *
)` + notifyOutbox

const insertHeldEvents = `INSERT INTO edits.held_event (org_id, ontology, aggregate, aggregate_id, payload)
  SELECT n.org_id, n.ontology, $1, n.pk, n.payload::jsonb FROM ` + newEvents

// insertEvents runs insert, which is insertOutbox or insertHeldEvents, for events of objects of one type.
func insertEvents(ctx context.Context, tx DB, insert, objectType string, events []objectEvent) error {
	n := len(events)
	orgs, ontologies, pks, payloads := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	for i, e := range events {
		org, raw, err := encodeObjectEdited(ctx, &e.payload)
		if err != nil {
			return err
		}
		orgs[i], ontologies[i], pks[i], payloads[i] = org, e.payload.Ontology, e.pk, string(raw)
	}
	_, err := tx.Exec(ctx, insert, objectType, orgs, ontologies, pks, payloads)
	return err
}

// notifyOutbox announces the new outbox rows e.
const notifyOutbox = `
SELECT pg_notify('` + OutboxNotifyChannel + `', jsonb_build_object('seq', id, 'orgId', org_id, 'ontology', ontology,
  'objectType', aggregate, 'pk', aggregate_id, 'op', payload->>'op')::text) FROM e`

// HoldObjectEdited keeps an ObjectEdited event back until ReleaseHeldEvents is called in the same transaction, so
// that consumers of the outbox do not have to wait for a long transaction.
func HoldObjectEdited(ctx context.Context, tx DB, objectType, pk string, p ObjectEditedPayload) error {
	return insertEvents(ctx, tx, insertHeldEvents, objectType, []objectEvent{{pk, p}})
}

// ReleaseHeldEvents writes the events held in tx to the outbox, in the order they were held. Call it last.
func ReleaseHeldEvents(ctx context.Context, tx DB) error {
	_, err := tx.Exec(ctx, `WITH held AS (
  DELETE FROM edits.held_event RETURNING *
), e AS (
  INSERT INTO edits.outbox (org_id, ontology, aggregate, aggregate_id, event_type, payload)
  SELECT org_id, ontology, aggregate, aggregate_id, 'ObjectEdited', payload FROM held ORDER BY id RETURNING *
)`+notifyOutbox)
	return err
}

func encodeObjectEdited(ctx context.Context, p *ObjectEditedPayload) (orgID string, raw []byte, err error) {
	if p.OrgID == "" {
		p.OrgID = tenant.OrgFrom(ctx)
	}
	raw, err = json.Marshal(p)
	return p.OrgID, raw, err
}

// ChangedFields returns the sorted property names whose values differ between before and changes.
// For a CREATE (before == nil), every non-nil key in changes is reported as changed.
func ChangedFields(before, changes map[string]any) []string {
	if len(changes) == 0 {
		return nil
	}
	var out []string
	for k, afterVal := range changes {
		if before == nil {
			if afterVal != nil {
				out = append(out, k)
			}
			continue
		}
		if beforeVal, exists := before[k]; !exists || !valuesEqual(beforeVal, afterVal) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func valuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if af, aok := toFloat64(a); aok {
		if bf, bok := toFloat64(b); bok {
			return af == bf
		}
	}
	return reflect.DeepEqual(a, b)
}
