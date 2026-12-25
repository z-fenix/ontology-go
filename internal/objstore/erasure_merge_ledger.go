package objstore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// erasedTargetProps replaces the properties of an erased merge target in the ledger.
const erasedTargetProps = `{"_erased": true}`

// scrubMergeLedger removes what entity merges recorded of an erased object, and returns the number of changed records:
//
//   - of a merge it took part in, as the target or as a source: its properties and markings, the links it had or took
//     over, and all values chosen for the target, since each may come from any of the merged objects. Who merged which
//     keys stays on record, and so do the states of the other objects, until those are erased themselves. The merge
//     cannot be undone any more, see MergeLedgerRecord.ErasedPKs.
//   - of a merge that moved a link of it: that link. Undoing the merge would bring the link back otherwise.
//
// It has to run after the object and its links are deleted: that waits for a merge in progress, whose record would be
// missed before.
func scrubMergeLedger(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, objectType, pk string) (int64, error) {
	type record struct {
		ID           string
		ObjectType   string
		TargetPK     string
		SourcePKs    []string
		Resolutions  json.RawMessage
		BeforeProps  json.RawMessage
		BeforeMarks  []string
		Snapshots    []json.RawMessage // not decoded further, so that what stays is unchanged
		MigratedLink []json.RawMessage
	}
	rows, err := tx.Query(ctx, `
SELECT id, object_type, target_pk, source_pks, field_resolutions, target_before_props, target_before_markings, source_snapshots, migrated_links
FROM edits.object_merge_ledger
WHERE org_id = $1 AND ontology = $2 AND (
  object_type = $3 AND (target_pk = $4 OR $4 = ANY(source_pks))
  OR jsonb_path_exists(migrated_links,
    '$[*] ? (@.holderPk == $pk || @.oldFrom == $pk || @.oldTo == $pk || @.newFrom == $pk || @.newTo == $pk)',
    jsonb_build_object('pk', $4::text)))
ORDER BY id
FOR UPDATE`, tenant.OrgFrom(ctx), ont.APIName, objectType, pk)
	if err != nil {
		return 0, err
	}
	records, err := pgx.CollectRows(rows, pgx.RowToStructByPos[record])
	if err != nil {
		return 0, err
	}
	var scrubbed int64
	for _, r := range records {
		isTarget := r.ObjectType == objectType && r.TargetPK == pk
		isSource := r.ObjectType == objectType && slices.Contains(r.SourcePKs, pk)
		if isTarget {
			r.BeforeProps, r.BeforeMarks = json.RawMessage(erasedTargetProps), []string{}
		}
		if isTarget || isSource {
			r.Resolutions = json.RawMessage(`{}`)
		}
		if isSource {
			for i, raw := range r.Snapshots {
				var snap struct {
					PK      string `json:"pk"`
					Version int64  `json:"version"`
				}
				if err := json.Unmarshal(raw, &snap); err != nil {
					return 0, fmt.Errorf("merge %s: source snapshot: %w", r.ID, err)
				}
				if snap.PK != pk {
					continue
				}
				if r.Snapshots[i], err = json.Marshal(MergeSourceSnapshot{PK: pk, Version: snap.Version, Props: map[string]any{}, Erased: true}); err != nil {
					return 0, err
				}
			}
		}
		links := make([]json.RawMessage, 0, len(r.MigratedLink))
		for _, raw := range r.MigratedLink {
			var link MigratedLinkRecord
			if err := json.Unmarshal(raw, &link); err != nil {
				return 0, fmt.Errorf("merge %s: migrated link: %w", r.ID, err)
			}
			if !link.involves(ont, r.ObjectType, objectType, pk) {
				links = append(links, raw)
			}
		}
		if !isTarget && !isSource && len(links) == len(r.MigratedLink) {
			continue // a link of another object with the same key
		}
		if _, err := tx.Exec(ctx, `
UPDATE edits.object_merge_ledger
SET field_resolutions = $3, target_before_props = $4, target_before_markings = $5, source_snapshots = $6, migrated_links = $7
WHERE org_id = $1 AND id = $2`,
			tenant.OrgFrom(ctx), r.ID, r.Resolutions, r.BeforeProps, nonNilStrings(r.BeforeMarks), r.Snapshots, links); err != nil {
			return 0, err
		}
		scrubbed++
	}
	return scrubbed, nil
}

// involves reports whether the link, moved by a merge of objects of mergedType, was or is one of the object.
func (l *MigratedLinkRecord) involves(ont *spec.CompiledOntology, mergedType, objectType, pk string) bool {
	if l.Kind != "M2M" {
		return l.HolderType == objectType && l.HolderPK == pk ||
			mergedType == objectType && (l.OldValue == pk || l.NewValue == pk)
	}
	from, to := l.OldFrom == pk || l.NewFrom == pk, l.OldTo == pk || l.NewTo == pk
	lt := ont.LinkTypes[l.LinkType]
	if lt == nil { // removed from the ontology since, so that only the key is known
		return from || to
	}
	return from && lt.From.ObjectType == objectType || to && lt.To.ObjectType == objectType
}
