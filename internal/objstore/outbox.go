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
	OutboxSourceAction     = "ACTION"
	OutboxSourceDatasource = "DATASOURCE"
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
	CausalDepth     int            `json:"causalDepth,omitempty"`
}

// EmitObjectEdited inserts a unified ObjectEdited row into edits.outbox inside tx.
func EmitObjectEdited(ctx context.Context, tx DB, objectType, pk string, p ObjectEditedPayload) error {
	orgID := p.OrgID
	if orgID == "" {
		orgID = tenant.OrgFrom(ctx)
		p.OrgID = orgID
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO edits.outbox (org_id, ontology, aggregate, aggregate_id, event_type, payload)
VALUES ($1, $2, $3, $4, 'ObjectEdited', $5)`, orgID, p.Ontology, objectType, pk, raw)
	return err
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
