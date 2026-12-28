package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Sentinel errors for governed entity merge/unmerge lifecycle.
var (
	ErrMergeConflict          = errors.New("entity merge conflict")
	ErrUnmergeConflict        = errors.New("entity unmerge version conflict")
	ErrAlreadyUnmerged        = errors.New("entity merge already unmerged")
	ErrObjectPhysicallyErased = errors.New("object physically erased")
)

// UnmergeConflictError carries optimistic-lock details when a merged target object was concurrently modified.
type UnmergeConflictError struct {
	TargetPK        string
	ExpectedVersion int64
	CurrentVersion  int64
}

func (e *UnmergeConflictError) Error() string {
	return fmt.Sprintf("cannot unmerge: target object %q was modified after merge (expected version %d, current version %d)",
		e.TargetPK, e.ExpectedVersion, e.CurrentVersion)
}

func (e *UnmergeConflictError) Unwrap() error { return ErrUnmergeConflict }

// MergeSourceSnapshot preserves the exact pre-merge state of one merged-away source object for lossless unmerge.
type MergeSourceSnapshot struct {
	PK       string         `json:"pk"`
	Version  int64          `json:"version"`
	Props    map[string]any `json:"props"`
	Markings []string       `json:"markings,omitempty"`
	Erased   bool           `json:"erased,omitempty"` // the object was physically erased since, and its state with it
}

// MigratedLinkRecord records one foreign-key, via-object, or many-to-many link moved from sourcePk to targetPk.
type MigratedLinkRecord struct {
	Kind                 string         `json:"kind"` // FK | VIA | M2M
	LinkType             string         `json:"linkType"`
	HolderType           string         `json:"holderType,omitempty"`
	HolderPK             string         `json:"holderPk,omitempty"`
	FKProperty           string         `json:"fkProperty,omitempty"`
	OldValue             string         `json:"oldValue,omitempty"`
	NewValue             string         `json:"newValue,omitempty"`
	OldFrom              string         `json:"oldFrom,omitempty"`
	OldTo                string         `json:"oldTo,omitempty"`
	NewFrom              string         `json:"newFrom,omitempty"`
	NewTo                string         `json:"newTo,omitempty"`
	EdgeProps            map[string]any `json:"edgeProps,omitempty"`
	TargetAlreadyExisted bool           `json:"targetAlreadyExisted,omitempty"`
}

// MergeLedgerRecord represents one row in edits.object_merge_ledger.
type MergeLedgerRecord struct {
	ID                   string                `json:"id"`
	OrgID                string                `json:"orgId"`
	Ontology             string                `json:"ontology"`
	ObjectType           string                `json:"objectType"`
	TargetPK             string                `json:"targetPk"`
	SourcePKs            []string              `json:"sourcePks"`
	ErasedPKs            []string              `json:"erasedPks,omitempty"` // physically erased since; such a merge cannot be undone
	Status               string                `json:"status"`              // ACTIVE | UNMERGED
	FieldResolutions     map[string]any        `json:"fieldResolutions,omitempty"`
	TargetBeforeProps    map[string]any        `json:"targetBeforeProps,omitempty"`
	TargetBeforeMarkings []string              `json:"targetBeforeMarkings,omitempty"`
	TargetAfterVersion   int64                 `json:"targetAfterVersion"`
	SourceSnapshots      []MergeSourceSnapshot `json:"sourceSnapshots,omitempty"`
	MigratedLinks        []MigratedLinkRecord  `json:"migratedLinks,omitempty"`
	Actor                string                `json:"actor"`
	Reason               string                `json:"reason"`
	MergedAt             time.Time             `json:"mergedAt"`
	UnmergedAt           *time.Time            `json:"unmergedAt,omitempty"`
	UnmergedBy           string                `json:"unmergedBy,omitempty"`
	UnmergeReason        string                `json:"unmergeReason,omitempty"`
}

// EntityMergeTxInput configures one atomic entity merge inside a PostgreSQL transaction.
type EntityMergeTxInput struct {
	ObjectType       string
	TargetPK         string
	SourcePKs        []string
	FieldResolutions map[string]any
	// ExpectedVersions are the versions of the objects, by primary key, that the caller has checked. The merge fails
	// with ErrStale if one of them has changed since; an object that is missing here may have any version.
	ExpectedVersions map[string]int64
	Actor            string
	Reason           string
}

// EntityUnmergeTxInput configures one atomic entity unmerge inside a PostgreSQL transaction.
type EntityUnmergeTxInput struct {
	MergeID string
	Actor   string
	Reason  string
	Force   bool
	// Authorize is asked before anything is changed, and before an error tells about the state of the merge.
	Authorize func(EntityUnmergePlan) error
}

// EntityUnmergePlan is what an unmerge is about to do.
type EntityUnmergePlan struct {
	Merge       *MergeLedgerRecord
	Target      *Object        // as it is now; as it was before the merge if it no longer exists
	TargetAfter map[string]any // its properties after the unmerge
	Sources     []*Object      // the merged-away objects as they were, and as they will be again
}

// LoadActiveMergedSourcePKs returns a map of sourcePK -> targetPK for any PKs currently merged away in this tenant.
func LoadActiveMergedSourcePKs(ctx context.Context, db DB, ontology, objectType string, pks []string) (map[string]string, error) {
	if db == nil || len(pks) == 0 {
		return nil, nil
	}
	rows, err := db.Query(ctx, `
SELECT source_pk, target_pk FROM edits.object_merge_source
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND active = true AND source_pk = ANY($4)`,
		tenant.OrgFrom(ctx), ontology, objectType, pks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var src, tgt string
		if err := rows.Scan(&src, &tgt); err != nil {
			return nil, err
		}
		out[src] = tgt
	}
	return out, rows.Err()
}

// ResolveMergedTargetPK follows active merge redirection hops (up to 4 hops with cycle protection)
// to resolve a merged-away source primary key to its active master target primary key.
func (s *Store) ResolveMergedTargetPK(ctx context.Context, ontology, objectType, sourcePK string) (string, bool, error) {
	if s == nil || s.db == nil || strings.TrimSpace(sourcePK) == "" {
		return "", false, nil
	}
	orgID := tenant.OrgFrom(ctx)
	cur := sourcePK
	visited := map[string]bool{cur: true}
	var resolved string
	err := s.withReadDB(ctx, func(db DB) error {
		for hop := 0; hop < 4; hop++ {
			var next string
			err := db.QueryRow(ctx, `
SELECT target_pk FROM edits.object_merge_source
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND source_pk = $4 AND active = true
LIMIT 1`, orgID, ontology, objectType, cur).Scan(&next)
			if errors.Is(err, pgx.ErrNoRows) {
				break
			}
			if err != nil {
				return err
			}
			if next == "" || visited[next] {
				break
			}
			visited[next] = true
			cur = next
			resolved = next
		}
		return nil
	})
	if err != nil {
		return "", false, err
	}
	return resolved, resolved != "", nil
}

// ListMergeLedger lists entity merge records for one ontology (optionally filtered by objectType and status).
func ListMergeLedger(ctx context.Context, db DB, ontology, objectType, status string, limit int) ([]MergeLedgerRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	rows, err := db.Query(ctx, `
SELECT id, org_id, ontology, object_type, target_pk, source_pks, status,
       field_resolutions, target_before_props, target_before_markings, target_after_version,
       source_snapshots, migrated_links, actor, reason, merged_at, unmerged_at, unmerged_by, unmerge_reason
FROM edits.object_merge_ledger
WHERE org_id = $1 AND ontology = $2
  AND ($3 = '' OR object_type = $3)
  AND ($4 = '' OR status = $4)
ORDER BY merged_at DESC
LIMIT $5`, orgID, ontology, strings.TrimSpace(objectType), strings.ToUpper(strings.TrimSpace(status)), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MergeLedgerRecord, 0)
	for rows.Next() {
		rec, err := scanMergeLedgerRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func scanMergeLedgerRow(sc snapshotScanner) (MergeLedgerRecord, error) {
	var rec MergeLedgerRecord
	var rawRes, rawBefore, rawSources, rawLinks []byte
	err := sc.Scan(
		&rec.ID, &rec.OrgID, &rec.Ontology, &rec.ObjectType, &rec.TargetPK, &rec.SourcePKs, &rec.Status,
		&rawRes, &rawBefore, &rec.TargetBeforeMarkings, &rec.TargetAfterVersion,
		&rawSources, &rawLinks, &rec.Actor, &rec.Reason, &rec.MergedAt, &rec.UnmergedAt, &rec.UnmergedBy, &rec.UnmergeReason,
	)
	if err != nil {
		return MergeLedgerRecord{}, err
	}
	if len(rawRes) > 0 {
		_ = json.Unmarshal(rawRes, &rec.FieldResolutions)
	}
	if len(rawBefore) > 0 {
		_ = json.Unmarshal(rawBefore, &rec.TargetBeforeProps)
	}
	if len(rawSources) > 0 {
		_ = json.Unmarshal(rawSources, &rec.SourceSnapshots)
	}
	if len(rawLinks) > 0 {
		_ = json.Unmarshal(rawLinks, &rec.MigratedLinks)
	}
	for _, snap := range rec.SourceSnapshots {
		if snap.Erased {
			rec.ErasedPKs = append(rec.ErasedPKs, snap.PK)
		}
	}
	if rec.TargetBeforeProps["_erased"] == true {
		rec.ErasedPKs, rec.TargetBeforeProps = append(rec.ErasedPKs, rec.TargetPK), nil
	}
	if rec.SourcePKs == nil {
		rec.SourcePKs = []string{}
	}
	if rec.SourceSnapshots == nil {
		rec.SourceSnapshots = []MergeSourceSnapshot{}
	}
	if rec.MigratedLinks == nil {
		rec.MigratedLinks = []MigratedLinkRecord{}
	}
	return rec, nil
}

// ExecuteEntityMergeTx atomically merges one or more duplicate source objects into targetPk inside tx:
// applies field resolutions, unions CBAC markings, migrates incoming/outgoing FK, viaObjectType, and M2M links,
// soft-deletes sources, appends history snapshots & outbox events, and writes the merge ledger + active source pointers.
func ExecuteEntityMergeTx(
	ctx context.Context,
	tx pgx.Tx,
	s *Store,
	ont *spec.CompiledOntology,
	in EntityMergeTxInput,
) (*MergeLedgerRecord, error) {
	if ont == nil {
		return nil, ErrUnknownType
	}
	ot := ont.ObjectTypes[in.ObjectType]
	if ot == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownType, in.ObjectType)
	}
	if !ot.HasMaterializedTable() {
		return nil, fmt.Errorf("%w: virtual object type %q cannot be merged", ErrUnsupported, in.ObjectType)
	}
	m, err := meta(ont, in.ObjectType)
	if err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)

	// Deduplicate and sort PKs for deterministic FOR UPDATE lock ordering (deadlock-free).
	srcSet := make(map[string]bool, len(in.SourcePKs))
	sourcePKs := make([]string, 0, len(in.SourcePKs))
	for _, raw := range in.SourcePKs {
		pk := strings.TrimSpace(raw)
		if pk == "" {
			continue
		}
		if pk == in.TargetPK {
			return nil, fmt.Errorf("%w: targetPk %q cannot also be in sourcePks", ErrInvalidEdit, pk)
		}
		if !srcSet[pk] {
			srcSet[pk] = true
			sourcePKs = append(sourcePKs, pk)
		}
	}
	if len(sourcePKs) == 0 {
		return nil, fmt.Errorf("%w: at least one sourcePk is required", ErrInvalidEdit)
	}
	sort.Strings(sourcePKs)
	allPKs := append([]string{in.TargetPK}, sourcePKs...)
	sort.Strings(allPKs)

	// Reject erased or already-merged PKs.
	erased, err := loadErasedPKs(ctx, tx, ont.APIName, in.ObjectType, allPKs)
	if err != nil {
		return nil, err
	}
	for _, pk := range allPKs {
		if erased[pk] {
			return nil, fmt.Errorf("%w: %s/%s", ErrObjectPhysicallyErased, in.ObjectType, pk)
		}
	}
	alreadyMerged, err := LoadActiveMergedSourcePKs(ctx, tx, ont.APIName, in.ObjectType, allPKs)
	if err != nil {
		return nil, err
	}
	for _, pk := range allPKs {
		if tgt := alreadyMerged[pk]; tgt != "" {
			return nil, fmt.Errorf("%w: %s/%s is already merged into %s", ErrMergeConflict, in.ObjectType, pk, tgt)
		}
	}

	// Lock target and all source rows FOR UPDATE.
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE "_org_id" = $1 AND "_pk" = ANY($2) ORDER BY "_pk" ASC FOR UPDATE`, m.selectList(), m.ident), orgID, allPKs)
	if err != nil {
		return nil, err
	}
	locked := make(map[string]*Object, len(allPKs))
	for rows.Next() {
		o, err := m.scan(rows.Scan)
		if err != nil {
			rows.Close()
			return nil, err
		}
		locked[o.Ref.PK] = o
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	targetObj := locked[in.TargetPK]
	if targetObj == nil || targetObj.Deleted {
		return nil, fmt.Errorf("%w: target %s/%s", ErrNotFound, in.ObjectType, in.TargetPK)
	}
	sourceSnapshots := make([]MergeSourceSnapshot, 0, len(sourcePKs))
	unionMarks := make([]string, 0, len(ot.Markings)+len(targetObj.Markings))
	unionMarks = append(unionMarks, ot.Markings...)
	unionMarks = append(unionMarks, targetObj.Markings...)
	for _, spk := range sourcePKs {
		so := locked[spk]
		if so == nil || so.Deleted {
			return nil, fmt.Errorf("%w: source %s/%s", ErrNotFound, in.ObjectType, spk)
		}
		sourceSnapshots = append(sourceSnapshots, MergeSourceSnapshot{
			PK:       spk,
			Version:  so.Version,
			Props:    cloneMap(so.Props),
			Markings: append([]string(nil), so.Markings...),
		})
		unionMarks = append(unionMarks, so.Markings...)
	}
	mergedMarkings := dedupeSortedStrings(unionMarks)
	for _, pk := range allPKs {
		if want, ok := in.ExpectedVersions[pk]; ok && locked[pk].Version != want {
			return nil, fmt.Errorf("%w: %s/%s has version %d, expected %d", ErrStale, in.ObjectType, pk, locked[pk].Version, want)
		}
	}

	// Validate field resolutions (never allow PK changes).
	changes := make(map[string]any, len(in.FieldResolutions))
	for k, v := range in.FieldResolutions {
		if k == ot.PrimaryKey {
			return nil, fmt.Errorf("%w: cannot modify primary key %q during merge", ErrInvalidEdit, k)
		}
		if _, err := m.lookup(k); err != nil {
			return nil, err
		}
		changes[k] = v
	}

	targetBeforeProps := cloneMap(targetObj.Props)
	targetBeforeMarks := append([]string(nil), targetObj.Markings...)
	targetAfterProps := cloneMap(targetBeforeProps)
	for k, v := range changes {
		targetAfterProps[k] = v
	}

	// 1. Update target object with resolved fields and strict union of CBAC markings.
	targetRef := ObjectRef{Type: in.ObjectType, PK: in.TargetPK}
	mergeID := "mrg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	targetEdits := []Edit{{
		Op:              OpModify,
		Ref:             targetRef,
		Changes:         changes,
		Markings:        mergedMarkings,
		SetMarkings:     true,
		ExpectedVersion: targetObj.Version,
	}}
	newTargetVers, err := s.ApplyEdits(ctx, tx, ont, targetEdits)
	if err != nil {
		return nil, err
	}
	targetAfterVer := newTargetVers[targetRef]
	if targetAfterVer == 0 {
		targetAfterVer = targetObj.Version + 1
	}

	// 2. Migrate referencing FK, viaObjectType, and many-to-many join-table links.
	migratedLinks, err := migrateEntityLinksTx(ctx, tx, s, ont, in.ObjectType, in.TargetPK, sourcePKs, srcSet, in.Actor, mergeID)
	if err != nil {
		return nil, err
	}

	// 3. Soft-delete all merged-away source objects and emit history + outbox events.
	for _, snap := range sourceSnapshots {
		srcRef := ObjectRef{Type: in.ObjectType, PK: snap.PK}
		if _, err := s.ApplyEdits(ctx, tx, ont, []Edit{{
			Op:              OpDelete,
			Ref:             srcRef,
			ExpectedVersion: snap.Version,
		}}); err != nil {
			return nil, err
		}
		if err := RecordObjectSnapshot(ctx, tx, ObjectSnapshot{
			Ontology:       ont.APIName,
			ObjectType:     in.ObjectType,
			PK:             snap.PK,
			Op:             "DELETE",
			Source:         "ENTITY_MERGE",
			Actor:          in.Actor,
			ActionRID:      mergeID,
			BeforeProps:    snap.Props,
			AfterProps:     nil,
			BeforeMarkings: snap.Markings,
			AfterMarkings:  nil,
			ChangedFields:  ChangedFields(snap.Props, nil),
		}); err != nil {
			return nil, err
		}
		if err := EmitObjectEdited(ctx, tx, in.ObjectType, snap.PK, ObjectEditedPayload{
			Ontology:        ont.APIName,
			Source:          OutboxSourceAction,
			Op:              OpDelete,
			OntologyVersion: ont.Version,
			ActionRID:       mergeID,
			Before:          snap.Props,
			ChangedFields:   ChangedFields(snap.Props, nil),
		}); err != nil {
			return nil, err
		}
	}

	// 4. Record target object snapshot and outbox event.
	if err := RecordObjectSnapshot(ctx, tx, ObjectSnapshot{
		Ontology:       ont.APIName,
		ObjectType:     in.ObjectType,
		PK:             in.TargetPK,
		Op:             "MODIFY",
		Source:         "ENTITY_MERGE",
		Actor:          in.Actor,
		ActionRID:      mergeID,
		BeforeProps:    targetBeforeProps,
		AfterProps:     targetAfterProps,
		BeforeMarkings: targetBeforeMarks,
		AfterMarkings:  mergedMarkings,
		ChangedFields:  ChangedFields(targetBeforeProps, targetAfterProps),
	}); err != nil {
		return nil, err
	}
	if err := EmitObjectEdited(ctx, tx, in.ObjectType, in.TargetPK, ObjectEditedPayload{
		Ontology:        ont.APIName,
		Source:          OutboxSourceAction,
		Op:              OpModify,
		OntologyVersion: ont.Version,
		ActionRID:       mergeID,
		Before:          targetBeforeProps,
		ChangedFields:   ChangedFields(targetBeforeProps, targetAfterProps),
	}); err != nil {
		return nil, err
	}

	// 5. Persist merge ledger & active source redirection index.
	now := time.Now().UTC()
	resJSON, _ := json.Marshal(changes)
	beforeJSON, _ := json.Marshal(targetBeforeProps)
	srcJSON, _ := json.Marshal(sourceSnapshots)
	linksJSON, _ := json.Marshal(migratedLinks)

	_, err = tx.Exec(ctx, `
INSERT INTO edits.object_merge_ledger
  (id, org_id, ontology, object_type, target_pk, source_pks, status,
   field_resolutions, target_before_props, target_before_markings, target_after_version,
   source_snapshots, migrated_links, actor, reason, merged_at)
VALUES ($1,$2,$3,$4,$5,$6,'ACTIVE',$7::jsonb,$8::jsonb,$9,$10,$11::jsonb,$12::jsonb,$13,$14,$15)`,
		mergeID, orgID, ont.APIName, in.ObjectType, in.TargetPK, sourcePKs,
		string(resJSON), string(beforeJSON), nonNilStrings(targetBeforeMarks), targetAfterVer,
		string(srcJSON), string(linksJSON), in.Actor, strings.TrimSpace(in.Reason), now,
	)
	if err != nil {
		return nil, err
	}
	for _, spk := range sourcePKs {
		if _, err := tx.Exec(ctx, `
INSERT INTO edits.object_merge_source (org_id, ontology, object_type, source_pk, merge_id, target_pk, active, merged_at)
VALUES ($1, $2, $3, $4, $5, $6, true, $7)`,
			orgID, ont.APIName, in.ObjectType, spk, mergeID, in.TargetPK, now); err != nil {
			return nil, err
		}
	}
	if err := markCandidatesMergedTx(ctx, tx, orgID, ont.APIName, in.ObjectType, in.TargetPK, sourcePKs, mergeID, in.Actor, in.Reason, now); err != nil {
		return nil, err
	}

	return &MergeLedgerRecord{
		ID:                   mergeID,
		OrgID:                orgID,
		Ontology:             ont.APIName,
		ObjectType:           in.ObjectType,
		TargetPK:             in.TargetPK,
		SourcePKs:            sourcePKs,
		Status:               "ACTIVE",
		FieldResolutions:     changes,
		TargetBeforeProps:    targetBeforeProps,
		TargetBeforeMarkings: targetBeforeMarks,
		TargetAfterVersion:   targetAfterVer,
		SourceSnapshots:      sourceSnapshots,
		MigratedLinks:        migratedLinks,
		Actor:                in.Actor,
		Reason:               strings.TrimSpace(in.Reason),
		MergedAt:             now,
	}, nil
}

func migrateEntityLinksTx(
	ctx context.Context,
	tx pgx.Tx,
	s *Store,
	ont *spec.CompiledOntology,
	objectType, targetPK string,
	sourcePKs []string,
	srcSet map[string]bool,
	actor, mergeID string,
) ([]MigratedLinkRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	migrated := make([]MigratedLinkRecord, 0)
	linkNames := make([]string, 0, len(ont.LinkTypes))
	for name := range ont.LinkTypes {
		linkNames = append(linkNames, name)
	}
	sort.Strings(linkNames)

	for _, lname := range linkNames {
		lt := ont.LinkTypes[lname]
		if lt == nil || lt.IsCrossOntology() {
			continue
		}
		if lt.ForeignKey != nil {
			holderType := lt.ForeignKey.On
			var referencedType string
			if holderType == lt.From.ObjectType {
				referencedType = lt.To.ObjectType
			} else {
				referencedType = lt.From.ObjectType
			}
			if referencedType != objectType {
				continue
			}
			recs, err := migrateFKColumnTx(ctx, tx, s, ont, "FK", lt.APIName, holderType, lt.ForeignKey.Property, objectType, targetPK, sourcePKs, srcSet, actor, mergeID)
			if err != nil {
				return nil, err
			}
			migrated = append(migrated, recs...)
			continue
		}
		if lt.ViaObjectType != nil {
			via := lt.ViaObjectType
			if lt.From.ObjectType == objectType {
				recs, err := migrateFKColumnTx(ctx, tx, s, ont, "VIA", lt.APIName, via.ObjectType, via.FromProperty, objectType, targetPK, sourcePKs, srcSet, actor, mergeID)
				if err != nil {
					return nil, err
				}
				migrated = append(migrated, recs...)
			}
			if lt.To.ObjectType == objectType {
				recs, err := migrateFKColumnTx(ctx, tx, s, ont, "VIA", lt.APIName, via.ObjectType, via.ToProperty, objectType, targetPK, sourcePKs, srcSet, actor, mergeID)
				if err != nil {
					return nil, err
				}
				migrated = append(migrated, recs...)
			}
			continue
		}
		if isManyToMany(lt) && (lt.From.ObjectType == objectType || lt.To.ObjectType == objectType) {
			recs, err := migrateM2MLinksTx(ctx, tx, ont, lt, objectType, targetPK, sourcePKs, srcSet, orgID, actor, mergeID)
			if err != nil {
				return nil, err
			}
			migrated = append(migrated, recs...)
		}
	}
	return migrated, nil
}

func migrateFKColumnTx(
	ctx context.Context,
	tx pgx.Tx,
	s *Store,
	ont *spec.CompiledOntology,
	kind, linkType, holderType, fkProp, mergedType, targetPK string,
	sourcePKs []string,
	srcSet map[string]bool,
	actor, mergeID string,
) ([]MigratedLinkRecord, error) {
	holderOT := ont.ObjectTypes[holderType]
	if holderOT == nil || !holderOT.HasMaterializedTable() {
		return nil, nil
	}
	hm, err := meta(ont, holderType)
	if err != nil {
		return nil, err
	}
	fkCol, err := hm.lookup(fkProp)
	if err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	targetVal, err := pkToValue(fkCol.prop, targetPK)
	if err != nil {
		return nil, err
	}
	q := fmt.Sprintf(`SELECT %s FROM %s WHERE "_org_id" = $1 AND NOT "_deleted" AND %s::text = ANY($2) ORDER BY "_pk" ASC FOR UPDATE`,
		hm.selectList(), hm.ident, ident(fkCol.name))
	rows, err := tx.Query(ctx, q, orgID, sourcePKs)
	if err != nil {
		return nil, err
	}
	var holders []*Object
	for rows.Next() {
		o, err := hm.scan(rows.Scan)
		if err != nil {
			rows.Close()
			return nil, err
		}
		// Skip rows that are themselves being soft-deleted in a self-referencing merge.
		if holderType == mergedType && srcSet[o.Ref.PK] {
			continue
		}
		holders = append(holders, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]MigratedLinkRecord, 0, len(holders))
	for _, h := range holders {
		oldVal := fmt.Sprint(h.Props[fkProp])
		beforeProps := cloneMap(h.Props)
		afterProps := cloneMap(h.Props)
		afterProps[fkProp] = targetVal
		if _, err := s.ApplyEdits(ctx, tx, ont, []Edit{{
			Op:              OpModify,
			Ref:             h.Ref,
			Changes:         map[string]any{fkProp: targetVal},
			ExpectedVersion: h.Version,
		}}); err != nil {
			return nil, err
		}
		if err := RecordObjectSnapshot(ctx, tx, ObjectSnapshot{
			Ontology:       ont.APIName,
			ObjectType:     holderType,
			PK:             h.Ref.PK,
			Op:             "MODIFY",
			Source:         "ENTITY_MERGE",
			Actor:          actor,
			ActionRID:      mergeID,
			BeforeProps:    beforeProps,
			AfterProps:     afterProps,
			BeforeMarkings: h.Markings,
			AfterMarkings:  h.Markings,
			ChangedFields:  []string{fkProp},
		}); err != nil {
			return nil, err
		}
		if err := EmitObjectEdited(ctx, tx, holderType, h.Ref.PK, ObjectEditedPayload{
			Ontology:        ont.APIName,
			Source:          OutboxSourceAction,
			Op:              OpModify,
			OntologyVersion: ont.Version,
			ActionRID:       mergeID,
			Before:          beforeProps,
			ChangedFields:   []string{fkProp},
		}); err != nil {
			return nil, err
		}
		out = append(out, MigratedLinkRecord{
			Kind:       kind,
			LinkType:   linkType,
			HolderType: holderType,
			HolderPK:   h.Ref.PK,
			FKProperty: fkProp,
			OldValue:   oldVal,
			NewValue:   targetPK,
		})
	}
	return out, nil
}

func migrateM2MLinksTx(
	ctx context.Context,
	tx pgx.Tx,
	ont *spec.CompiledOntology,
	lt *spec.LinkType,
	objectType, targetPK string,
	sourcePKs []string,
	srcSet map[string]bool,
	orgID, actor, mergeID string,
) ([]MigratedLinkRecord, error) {
	tbl := tableIdent(LinkTableName(lt))
	var conds []string
	if lt.From.ObjectType == objectType {
		conds = append(conds, `"from_pk" = ANY($2)`)
	}
	if lt.To.ObjectType == objectType {
		conds = append(conds, `"to_pk" = ANY($2)`)
	}
	q := fmt.Sprintf(`SELECT "from_pk", "to_pk" FROM %s WHERE "_org_id" = $1 AND NOT "_deleted" AND (%s) ORDER BY "from_pk", "to_pk" FOR UPDATE`,
		tbl, strings.Join(conds, " OR "))
	rows, err := tx.Query(ctx, q, orgID, sourcePKs)
	if err != nil {
		return nil, err
	}
	var pairs [][2]string
	for rows.Next() {
		var fp, tp string
		if err := rows.Scan(&fp, &tp); err != nil {
			rows.Close()
			return nil, err
		}
		pairs = append(pairs, [2]string{fp, tp})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]MigratedLinkRecord, 0, len(pairs))
	for _, pair := range pairs {
		oldFrom, oldTo := pair[0], pair[1]
		edgeProps, err := GetLinkProps(ctx, tx, ont, lt.APIName, oldFrom, oldTo)
		if err != nil {
			return nil, err
		}
		newFrom, newTo := oldFrom, oldTo
		if lt.From.ObjectType == objectType && srcSet[newFrom] {
			newFrom = targetPK
		}
		if lt.To.ObjectType == objectType && srcSet[newTo] {
			newTo = targetPK
		}
		// Soft-delete old M2M edge.
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET "_deleted" = true, "_source" = 'EDIT', "_updated_at" = now() WHERE "_org_id" = $1 AND "from_pk" = $2 AND "to_pk" = $3`, tbl),
			orgID, oldFrom, oldTo); err != nil {
			return nil, err
		}
		if err := RecordLinkSnapshot(ctx, tx, LinkSnapshot{
			Ontology:    ont.APIName,
			LinkType:    lt.APIName,
			FromType:    lt.From.ObjectType,
			FromPK:      oldFrom,
			ToType:      lt.To.ObjectType,
			ToPK:        oldTo,
			Op:          "REMOVE",
			Source:      "ENTITY_MERGE",
			Actor:       actor,
			ActionRID:   mergeID,
			BeforeProps: edgeProps,
		}); err != nil {
			return nil, err
		}

		// Avoid inserting degenerate self-loop when merging both ends of a self-referencing M2M link.
		if lt.From.ObjectType == lt.To.ObjectType && newFrom == newTo {
			out = append(out, MigratedLinkRecord{
				Kind:                 "M2M",
				LinkType:             lt.APIName,
				OldFrom:              oldFrom,
				OldTo:                oldTo,
				NewFrom:              newFrom,
				NewTo:                newTo,
				EdgeProps:            edgeProps,
				TargetAlreadyExisted: true,
			})
			continue
		}

		var exists bool
		if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT EXISTS(SELECT 1 FROM %s WHERE "_org_id" = $1 AND "from_pk" = $2 AND "to_pk" = $3 AND NOT "_deleted")`, tbl),
			orgID, newFrom, newTo).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			if err := upsertM2MEdgeTx(ctx, tx, lt, orgID, newFrom, newTo, edgeProps); err != nil {
				return nil, err
			}
			if err := RecordLinkSnapshot(ctx, tx, LinkSnapshot{
				Ontology:   ont.APIName,
				LinkType:   lt.APIName,
				FromType:   lt.From.ObjectType,
				FromPK:     newFrom,
				ToType:     lt.To.ObjectType,
				ToPK:       newTo,
				Op:         "ADD",
				Source:     "ENTITY_MERGE",
				Actor:      actor,
				ActionRID:  mergeID,
				AfterProps: edgeProps,
			}); err != nil {
				return nil, err
			}
		}
		out = append(out, MigratedLinkRecord{
			Kind:                 "M2M",
			LinkType:             lt.APIName,
			OldFrom:              oldFrom,
			OldTo:                oldTo,
			NewFrom:              newFrom,
			NewTo:                newTo,
			EdgeProps:            edgeProps,
			TargetAlreadyExisted: exists,
		})
	}
	return out, nil
}

func upsertM2MEdgeTx(ctx context.Context, tx pgx.Tx, lt *spec.LinkType, orgID, fromPK, toPK string, props map[string]any) error {
	tbl := tableIdent(LinkTableName(lt))
	cols := []string{`"_org_id"`, `"from_pk"`, `"to_pk"`, `"_source"`, `"_deleted"`}
	vals := []string{"$1", "$2", "$3", "'EDIT'", "false"}
	sets := []string{`"_deleted" = false`, `"_source" = 'EDIT'`, `"_updated_at" = now()`}
	args := []any{orgID, fromPK, toPK}
	for _, pn := range lt.PropertyOrder {
		p := lt.Properties[pn]
		if p == nil || !Stored(p) {
			continue
		}
		v, ok := props[pn]
		if !ok {
			continue
		}
		enc, err := encodeValue(p, v)
		if err != nil {
			return err
		}
		args = append(args, enc)
		colIdent := ident(ColumnName(p))
		ph := placeholder(p, len(args))
		cols = append(cols, colIdent)
		vals = append(vals, ph)
		sets = append(sets, fmt.Sprintf("%s = EXCLUDED.%s", colIdent, colIdent))
	}
	q := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s) ON CONFLICT ("_org_id", "from_pk", "to_pk") DO UPDATE SET %s`,
		tbl, strings.Join(cols, ", "), strings.Join(vals, ", "), strings.Join(sets, ", "))
	_, err := tx.Exec(ctx, q, args...)
	return err
}

// ExecuteEntityUnmergeTx reverses an ACTIVE entity merge inside tx, enforcing optimistic version locking
// unless Force is explicitly true.
func ExecuteEntityUnmergeTx(
	ctx context.Context,
	tx pgx.Tx,
	s *Store,
	ont *spec.CompiledOntology,
	in EntityUnmergeTxInput,
) (*MergeLedgerRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	row := tx.QueryRow(ctx, `
SELECT id, org_id, ontology, object_type, target_pk, source_pks, status,
       field_resolutions, target_before_props, target_before_markings, target_after_version,
       source_snapshots, migrated_links, actor, reason, merged_at, unmerged_at, unmerged_by, unmerge_reason
FROM edits.object_merge_ledger
WHERE org_id = $1 AND ontology = $2 AND id = $3
FOR UPDATE`, orgID, ont.APIName, in.MergeID)
	rec, err := scanMergeLedgerRow(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: merge %s", ErrNotFound, in.MergeID)
	}
	if err != nil {
		return nil, err
	}
	m, err := meta(ont, rec.ObjectType)
	if errors.Is(err, ErrUnknownType) {
		return nil, fmt.Errorf("%w: merge %s", ErrNotFound, in.MergeID)
	}
	if err != nil {
		return nil, err
	}
	tRow := tx.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE "_org_id" = $1 AND "_pk" = $2 FOR UPDATE`, m.selectList(), m.ident), orgID, rec.TargetPK)
	curTarget, err := m.scan(tRow.Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		curTarget = nil
	} else if err != nil {
		return nil, err
	}

	// The target gets back its properties; with Force only those that the merge changed, to keep later changes.
	restoreChanges := make(map[string]any)
	restoredBefore := normalizeSnapshotProps(m.ot, rec.TargetBeforeProps, rec.TargetPK)
	if !in.Force {
		for k, v := range restoredBefore {
			if k == m.ot.PrimaryKey {
				continue
			}
			if _, ok := m.byProp[k]; ok {
				restoreChanges[k] = v
			}
		}
	} else {
		for k := range rec.FieldResolutions {
			if k == m.ot.PrimaryKey {
				continue
			}
			if _, ok := m.byProp[k]; ok {
				restoreChanges[k] = restoredBefore[k]
			}
		}
	}

	if in.Authorize != nil {
		plan := EntityUnmergePlan{Merge: &rec, Target: curTarget}
		if plan.Target == nil {
			plan.Target = &Object{Ref: ObjectRef{Type: rec.ObjectType, PK: rec.TargetPK}, Props: restoredBefore, Markings: rec.TargetBeforeMarkings}
		}
		plan.TargetAfter = cloneMap(plan.Target.Props)
		for k, v := range restoreChanges {
			plan.TargetAfter[k] = v
		}
		for _, snap := range rec.SourceSnapshots {
			plan.Sources = append(plan.Sources, &Object{Ref: ObjectRef{Type: rec.ObjectType, PK: snap.PK},
				Props: normalizeSnapshotProps(m.ot, snap.Props, snap.PK), Markings: snap.Markings})
		}
		if err := in.Authorize(plan); err != nil {
			return nil, err
		}
	}

	if rec.Status != "ACTIVE" {
		return nil, fmt.Errorf("%w: merge %s is already %s", ErrAlreadyUnmerged, rec.ID, rec.Status)
	}
	allPKs := append([]string{rec.TargetPK}, rec.SourcePKs...)
	erased, err := loadErasedPKs(ctx, tx, ont.APIName, rec.ObjectType, allPKs)
	if err != nil {
		return nil, err
	}
	for _, pk := range allPKs {
		if erased[pk] || slices.Contains(rec.ErasedPKs, pk) { // there may be no tombstone, or not any more
			return nil, fmt.Errorf("%w: cannot unmerge because %s/%s was physically erased", ErrObjectPhysicallyErased, rec.ObjectType, pk)
		}
	}
	if curTarget == nil {
		return nil, fmt.Errorf("%w: target %s/%s", ErrNotFound, rec.ObjectType, rec.TargetPK)
	}
	if curTarget.Version != rec.TargetAfterVersion && !in.Force {
		return nil, &UnmergeConflictError{
			TargetPK:        rec.TargetPK,
			ExpectedVersion: rec.TargetAfterVersion,
			CurrentVersion:  curTarget.Version,
		}
	}

	// 1. Restore merged-away source objects.
	for _, snap := range rec.SourceSnapshots {
		restoredProps := normalizeSnapshotProps(m.ot, snap.Props, snap.PK)
		if _, err := s.ApplyEdits(ctx, tx, ont, []Edit{{
			Op:          OpCreate,
			Ref:         ObjectRef{Type: rec.ObjectType, PK: snap.PK},
			Changes:     restoredProps,
			Markings:    snap.Markings,
			SetMarkings: true,
			Restore:     true,
		}}); err != nil {
			return nil, err
		}
		if err := RecordObjectSnapshot(ctx, tx, ObjectSnapshot{
			Ontology:      ont.APIName,
			ObjectType:    rec.ObjectType,
			PK:            snap.PK,
			Op:            "CREATE",
			Source:        "ENTITY_MERGE",
			Actor:         in.Actor,
			ActionRID:     rec.ID + ":unmerge",
			AfterProps:    restoredProps,
			AfterMarkings: snap.Markings,
			ChangedFields: ChangedFields(nil, restoredProps),
		}); err != nil {
			return nil, err
		}
		if err := EmitObjectEdited(ctx, tx, rec.ObjectType, snap.PK, ObjectEditedPayload{
			Ontology:        ont.APIName,
			Source:          OutboxSourceAction,
			Op:              OpCreate,
			OntologyVersion: ont.Version,
			ActionRID:       rec.ID + ":unmerge",
			ChangedFields:   ChangedFields(nil, restoredProps),
		}); err != nil {
			return nil, err
		}
	}

	// 2. Restore target object pre-merge properties & markings.
	afterTargetProps := cloneMap(curTarget.Props)
	for k, v := range restoreChanges {
		afterTargetProps[k] = v
	}
	if _, err := s.ApplyEdits(ctx, tx, ont, []Edit{{
		Op:              OpModify,
		Ref:             ObjectRef{Type: rec.ObjectType, PK: rec.TargetPK},
		Changes:         restoreChanges,
		Markings:        rec.TargetBeforeMarkings,
		SetMarkings:     true,
		ExpectedVersion: curTarget.Version,
	}}); err != nil {
		return nil, err
	}
	if err := RecordObjectSnapshot(ctx, tx, ObjectSnapshot{
		Ontology:       ont.APIName,
		ObjectType:     rec.ObjectType,
		PK:             rec.TargetPK,
		Op:             "MODIFY",
		Source:         "ENTITY_MERGE",
		Actor:          in.Actor,
		ActionRID:      rec.ID + ":unmerge",
		BeforeProps:    curTarget.Props,
		AfterProps:     afterTargetProps,
		BeforeMarkings: curTarget.Markings,
		AfterMarkings:  rec.TargetBeforeMarkings,
		ChangedFields:  ChangedFields(curTarget.Props, afterTargetProps),
	}); err != nil {
		return nil, err
	}
	if err := EmitObjectEdited(ctx, tx, rec.ObjectType, rec.TargetPK, ObjectEditedPayload{
		Ontology:        ont.APIName,
		Source:          OutboxSourceAction,
		Op:              OpModify,
		OntologyVersion: ont.Version,
		ActionRID:       rec.ID + ":unmerge",
		Before:          curTarget.Props,
		ChangedFields:   ChangedFields(curTarget.Props, afterTargetProps),
	}); err != nil {
		return nil, err
	}

	// 3. Reverse migrated links (FK, VIA, M2M).
	for _, ml := range rec.MigratedLinks {
		switch ml.Kind {
		case "FK", "VIA":
			hm, herr := meta(ont, ml.HolderType)
			if herr != nil {
				continue
			}
			fkCol, ferr := hm.lookup(ml.FKProperty)
			if ferr != nil {
				continue
			}
			oldVal, verr := pkToValue(fkCol.prop, ml.OldValue)
			if verr != nil {
				continue
			}
			hRow := tx.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE "_org_id" = $1 AND "_pk" = $2 AND NOT "_deleted" FOR UPDATE`, hm.selectList(), hm.ident), orgID, ml.HolderPK)
			ho, serr := hm.scan(hRow.Scan)
			if serr != nil {
				continue
			}
			if fmt.Sprint(ho.Props[ml.FKProperty]) != ml.NewValue {
				continue
			}
			beforeProps := cloneMap(ho.Props)
			afterProps := cloneMap(ho.Props)
			afterProps[ml.FKProperty] = oldVal
			if _, err := s.ApplyEdits(ctx, tx, ont, []Edit{{
				Op:              OpModify,
				Ref:             ho.Ref,
				Changes:         map[string]any{ml.FKProperty: oldVal},
				ExpectedVersion: ho.Version,
			}}); err != nil {
				return nil, err
			}
			if err := RecordObjectSnapshot(ctx, tx, ObjectSnapshot{
				Ontology:       ont.APIName,
				ObjectType:     ml.HolderType,
				PK:             ho.Ref.PK,
				Op:             "MODIFY",
				Source:         "ENTITY_MERGE",
				Actor:          in.Actor,
				ActionRID:      rec.ID + ":unmerge",
				BeforeProps:    beforeProps,
				AfterProps:     afterProps,
				BeforeMarkings: ho.Markings,
				AfterMarkings:  ho.Markings,
				ChangedFields:  []string{ml.FKProperty},
			}); err != nil {
				return nil, err
			}
			if err := EmitObjectEdited(ctx, tx, ml.HolderType, ho.Ref.PK, ObjectEditedPayload{
				Ontology:        ont.APIName,
				Source:          OutboxSourceAction,
				Op:              OpModify,
				OntologyVersion: ont.Version,
				ActionRID:       rec.ID + ":unmerge",
				Before:          beforeProps,
				ChangedFields:   []string{ml.FKProperty},
			}); err != nil {
				return nil, err
			}
		case "M2M":
			lt := ont.LinkTypes[ml.LinkType]
			if lt == nil || !isManyToMany(lt) {
				continue
			}
			tbl := tableIdent(LinkTableName(lt))
			if err := upsertM2MEdgeTx(ctx, tx, lt, orgID, ml.OldFrom, ml.OldTo, ml.EdgeProps); err != nil {
				return nil, err
			}
			if err := RecordLinkSnapshot(ctx, tx, LinkSnapshot{
				Ontology:   ont.APIName,
				LinkType:   lt.APIName,
				FromType:   lt.From.ObjectType,
				FromPK:     ml.OldFrom,
				ToType:     lt.To.ObjectType,
				ToPK:       ml.OldTo,
				Op:         "ADD",
				Source:     "ENTITY_MERGE",
				Actor:      in.Actor,
				ActionRID:  rec.ID + ":unmerge",
				AfterProps: ml.EdgeProps,
			}); err != nil {
				return nil, err
			}
			if !ml.TargetAlreadyExisted {
				if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET "_deleted" = true, "_source" = 'EDIT', "_updated_at" = now() WHERE "_org_id" = $1 AND "from_pk" = $2 AND "to_pk" = $3`, tbl),
					orgID, ml.NewFrom, ml.NewTo); err != nil {
					return nil, err
				}
				if err := RecordLinkSnapshot(ctx, tx, LinkSnapshot{
					Ontology:    ont.APIName,
					LinkType:    lt.APIName,
					FromType:    lt.From.ObjectType,
					FromPK:      ml.NewFrom,
					ToType:      lt.To.ObjectType,
					ToPK:        ml.NewTo,
					Op:          "REMOVE",
					Source:      "ENTITY_MERGE",
					Actor:       in.Actor,
					ActionRID:   rec.ID + ":unmerge",
					BeforeProps: ml.EdgeProps,
				}); err != nil {
					return nil, err
				}
			}
		}
	}

	// 4. Mark ledger UNMERGED and deactivate source redirection pointers.
	now := time.Now().UTC()
	if _, err := tx.Exec(ctx, `
UPDATE edits.object_merge_ledger
SET status = 'UNMERGED', unmerged_at = $4, unmerged_by = $5, unmerge_reason = $6
WHERE org_id = $1 AND ontology = $2 AND id = $3`,
		orgID, ont.APIName, rec.ID, now, in.Actor, strings.TrimSpace(in.Reason)); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
UPDATE edits.object_merge_source
SET active = false
WHERE org_id = $1 AND ontology = $2 AND merge_id = $3`,
		orgID, ont.APIName, rec.ID); err != nil {
		return nil, err
	}
	if err := reopenCandidatesUnmergedTx(ctx, tx, orgID, ont.APIName, rec.ID, in.Actor, in.Reason, now); err != nil {
		return nil, err
	}

	rec.Status = "UNMERGED"
	rec.UnmergedAt = &now
	rec.UnmergedBy = in.Actor
	rec.UnmergeReason = strings.TrimSpace(in.Reason)
	return &rec, nil
}

func dedupeSortedStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
