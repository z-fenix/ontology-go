package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// PGCommitter writes action_run, object edits, outbox events and side-effect rows (Spec §7.4).
// Isolation is READ COMMITTED; correctness relies on optimistic locking.
type PGCommitter struct {
	Pool    *pgxpool.Pool
	Store   *objstore.Store
	CodeGen *idgen.Engine
}

// NewPGCommitter builds a committer that takes business codes from the same database.
func NewPGCommitter(pool *pgxpool.Pool, store *objstore.Store) *PGCommitter {
	return &PGCommitter{Pool: pool, Store: store, CodeGen: idgen.NewEngine(idgen.NewPGStore(pool))}
}

const idemConstraint = "action_run_idem"

func isIdemViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == idemConstraint
}

// FindByIdempotency looks up an earlier run by (org_id, ontology, actor, action type, key).
func (c *PGCommitter) FindByIdempotency(ctx context.Context, actorID, actionType, key string) (*PriorRun, error) {
	orgID := tenant.OrgFrom(ctx)
	var pr PriorRun
	var result []byte
	err := tenant.WithReadTx(ctx, c.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT action_rid, request_hash, status, result FROM edits.action_run
WHERE org_id = $1 AND ($2 = '' OR ontology = $2) AND actor_id = $3 AND action_type = $4 AND idempotency_key = $5`,
			orgID, omsclient.OntologyFromContext(ctx), actorID, actionType, key).
			Scan(&pr.ActionRID, &pr.RequestHash, &pr.Status, &result)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(result) > 0 {
		pr.Result = &ApplyResult{}
		if err := json.Unmarshal(result, pr.Result); err != nil {
			return nil, fmt.Errorf("decode stored result: %w", err)
		}
	}
	return &pr, nil
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func marshal(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	return json.Marshal(v)
}

func insertRun(ctx context.Context, tx pgx.Tx, in *CommitInput, status string, plan []byte) error {
	orgID := tenant.OrgFrom(ctx)
	params, err := json.Marshal(in.Parameters)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
INSERT INTO edits.action_run (org_id, action_rid, ontology, ontology_ver, action_type, actor_id, actor_kind,
  on_behalf_of, idempotency_key, request_hash, parameters, status, plan, workflow_id, reverted_action_rid, undo_reason,
  purpose_id, emergency_session_id)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)`,
		orgID, in.ActionRID, in.Ontology.APIName, in.Ontology.Version, in.ActionType, in.Actor.ID, string(in.Actor.Kind),
		nullable(in.Actor.OnBehalfOf), nullable(in.IdempotencyKey), in.RequestHash, params, status, plan,
		nullable(workflowIDFor(status, in.ActionRID)), nullable(in.RevertsActionRID), in.UndoReason,
		nullable(in.Actor.Purpose), nullable(in.Actor.EmergencySessionID))
	if isIdemViolation(err) {
		return ErrIdempotencyRace
	}
	return err
}

func workflowIDFor(status, actionRID string) string {
	if status == StatusWritebackPending {
		return "action-run:" + actionRID
	}
	return ""
}

// Commit applies the edits and records a new run in one transaction.
func (c *PGCommitter) Commit(ctx context.Context, in *CommitInput) (*ApplyResult, error) {
	tx, err := c.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	if err := guardJobClaim(ctx, tx); err != nil {
		return nil, err
	}
	if err := insertRun(ctx, tx, in, "VALIDATED", nil); err != nil {
		return nil, err
	}
	if len(in.Phase1ReadVersions) > 0 {
		if err := verifyPhase1VersionsTx(ctx, tx, in.Ontology, in.Phase1ReadVersions); err != nil {
			return nil, err
		}
	}
	res, err := c.applyAndFinish(ctx, tx, in)
	if err != nil {
		return nil, err
	}
	if in.ScenarioID != "" {
		// Enforce all CRITICAL cross-object conservation invariants inside the commit transaction
		// against the merged live rows (blocking commit atomically if concurrent baseline edits
		// or scenario edits violate any CRITICAL invariant).
		checks, ierr := evaluateCrossObjectInvariantsTx(objstore.WithoutScenarioOverlay(ctx), tx, in.Ontology, true)
		if ierr != nil {
			return nil, ierr
		}
		var failed []ScenarioInvariantCheckResult
		for _, chk := range checks {
			if !chk.Passed {
				failed = append(failed, chk)
			}
		}
		if len(failed) > 0 {
			return nil, &ErrScenarioInvariantViolated{Violations: failed}
		}
	}
	return res, tx.Commit(ctx)
}

// CommitBatch applies multiple action runs in a single atomic PostgreSQL transaction.
// Any failure rolls back every run in the batch.
func (c *PGCommitter) CommitBatch(ctx context.Context, inputs []*CommitInput) ([]*ApplyResult, error) {
	tx, err := c.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	if err := guardJobClaim(ctx, tx); err != nil {
		return nil, err
	}
	for _, in := range inputs {
		if len(in.Phase1ReadVersions) > 0 {
			if err := verifyPhase1VersionsTx(ctx, tx, in.Ontology, in.Phase1ReadVersions); err != nil {
				return nil, err
			}
		}
	}
	results := make([]*ApplyResult, 0, len(inputs))
	anyScenario := false
	ontsByName := map[string]*spec.CompiledOntology{}
	for _, in := range inputs {
		if in.ScenarioID != "" {
			anyScenario = true
		}
		if in.Ontology != nil && in.Ontology.APIName != "" {
			ontsByName[in.Ontology.APIName] = in.Ontology
		}
		if err := insertRun(ctx, tx, in, "VALIDATED", nil); err != nil {
			return nil, err
		}
		res, err := c.applyAndFinish(ctx, tx, in)
		if err != nil {
			return nil, err
		}
		results = append(results, res)
	}
	if anyScenario || len(ontsByName) > 1 {
		names := make([]string, 0, len(ontsByName))
		for name := range ontsByName {
			names = append(names, name)
		}
		sort.Strings(names)
		var failed []ScenarioInvariantCheckResult
		invCtx := objstore.WithoutScenarioOverlay(ctx)
		for _, name := range names {
			checks, ierr := evaluateCrossObjectInvariantsTx(invCtx, tx, ontsByName[name], true)
			if ierr != nil {
				return nil, ierr
			}
			for _, chk := range checks {
				if !chk.Passed {
					failed = append(failed, chk)
				}
			}
		}
		if len(failed) > 0 {
			return nil, &ErrScenarioInvariantViolated{Violations: failed}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return results, nil
}

// Reserve records a write-back run as WRITEBACK_PENDING with its plan. Nothing is edited yet.
func (c *PGCommitter) Reserve(ctx context.Context, in *CommitInput) error {
	plan, err := json.Marshal(NewPlan(in))
	if err != nil {
		return err
	}
	tx, err := c.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	if err := guardJobClaim(ctx, tx); err != nil {
		return err
	}
	if err := insertRun(ctx, tx, in, StatusWritebackPending, plan); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CommitReserved commits a WRITEBACK_PENDING run. It is idempotent: if the run is already
// COMMITTED (e.g. an activity retry after a lost reply) the stored result is returned.
func (c *PGCommitter) CommitReserved(ctx context.Context, in *CommitInput) (*ApplyResult, error) {
	tx, err := c.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	var status string
	var stored []byte
	if err := tx.QueryRow(ctx, `SELECT status, result FROM edits.action_run WHERE org_id = $1 AND action_rid = $2 FOR UPDATE`,
		orgID, in.ActionRID).Scan(&status, &stored); err != nil {
		return nil, err
	}
	switch status {
	case StatusCommitted:
		var res ApplyResult
		if err := json.Unmarshal(stored, &res); err != nil {
			return nil, err
		}
		return &res, nil
	case StatusWritebackPending:
	default:
		return nil, fmt.Errorf("%w: run %s is %s", ErrRunState, in.ActionRID, status)
	}
	res, err := c.applyAndFinish(ctx, tx, in)
	if err != nil {
		return nil, err
	}
	return res, tx.Commit(ctx)
}

// applyAndFinish applies edits, writes object_edit + outbox + side-effect rows, and marks the run
// COMMITTED, all inside tx. The write-back effect itself is not re-recorded (it already ran).
func (c *PGCommitter) applyAndFinish(ctx context.Context, tx pgx.Tx, in *CommitInput) (*ApplyResult, error) {
	if in.ScenarioID != "" && c.CodeGen != nil {
		promoted, err := promoteDraftEdits(ctx, tx, in.Ontology, c.CodeGen, in.Edits)
		if err != nil {
			return nil, err
		}
		if len(promoted) > 0 && in.Result != nil {
			in.Result.Edits = summarize(in.Edits)
			in.Result.PromotedCodes = promoted
		}
	}
	// Capture pre-edit joinTable edge properties for UPDATE_LINK/UNLINK before applying mutations.
	beforeLinkProps := make(map[int]map[string]any)
	for i, ed := range in.Edits {
		if ed.Op == objstore.OpUpdateLink || ed.Op == objstore.OpUnlink {
			if lp, lerr := objstore.GetLinkProps(ctx, tx, in.Ontology, ed.LinkType, ed.Ref.PK, ed.Target.PK); lerr == nil && len(lp) > 0 {
				beforeLinkProps[i] = lp
			}
		}
	}
	newVersions, err := c.Store.ApplyEdits(ctx, tx, in.Ontology, in.Edits)
	if err != nil {
		return nil, err
	}
	var maxEdit int64
	for idx, ed := range in.Edits {
		var changes, before any
		var beforeMap map[string]any
		var changedFields []string
		var linkType string
		var beforeVer, afterVer *int64
		var beforeMarks, afterMarks []string
		var beforeLinkJSON []byte
		switch ed.Op {
		case objstore.OpLink, objstore.OpUpdateLink, objstore.OpUnlink:
			linkType = ed.LinkType
			m := map[string]any{"target": map[string]string{"type": ed.Target.Type, "pk": ed.Target.PK}}
			if len(ed.Changes) > 0 {
				m["properties"] = ed.Changes
			}
			changes = m
			if lp := beforeLinkProps[idx]; len(lp) > 0 {
				beforeLinkJSON, err = marshal(lp)
				if err != nil {
					return nil, err
				}
			}
			// For FK-backed links, capture holder version progression as well.
			if lt := in.Ontology.LinkTypes[ed.LinkType]; lt != nil && lt.ForeignKey != nil {
				holder := ed.Ref
				if lt.ForeignKey.On == lt.To.ObjectType && lt.From.ObjectType != lt.To.ObjectType {
					holder = ed.Target
				}
				if bv := in.BeforeVersions[holder]; bv > 0 {
					v := bv
					beforeVer = &v
				}
				if av := newVersions[holder]; av > 0 {
					v := av
					afterVer = &v
				}
			}
		default:
			ch := ed.Changes
			if ch == nil {
				ch = map[string]any{}
			}
			changes = ch
			if b, ok := in.Before[ed.Ref]; ok {
				before = b
				beforeMap = b
			}
			if bv := in.BeforeVersions[ed.Ref]; bv > 0 {
				v := bv
				beforeVer = &v
			}
			if av := newVersions[ed.Ref]; av > 0 {
				v := av
				afterVer = &v
			}
			if bm, ok := in.BeforeMarkings[ed.Ref]; ok {
				beforeMarks = bm
			}
			if ed.SetMarkings || ed.Op == objstore.OpCreate {
				afterMarks = ed.Markings
			} else {
				afterMarks = beforeMarks
			}
			switch ed.Op {
			case objstore.OpCreate:
				changedFields = objstore.ChangedFields(nil, ch)
				beforeMap = nil
			case objstore.OpModify:
				changedFields = objstore.ChangedFields(beforeMap, ch)
			case objstore.OpDelete:
				changedFields = objstore.ChangedFields(nil, beforeMap)
			}
		}
		cj, err := marshal(changes)
		if err != nil {
			return nil, err
		}
		bj, err := marshal(before)
		if err != nil {
			return nil, err
		}
		orgID := tenant.OrgFrom(ctx)
		var id int64
		if err := tx.QueryRow(ctx, `
INSERT INTO edits.object_edit (org_id, ontology, action_rid, object_type, object_pk, op, changes, before, link_type,
  before_version, after_version, before_markings, after_markings, before_link_props)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) RETURNING edit_id`,
			orgID, in.Ontology.APIName, in.ActionRID, ed.Ref.Type, ed.Ref.PK, string(ed.Op), cj, bj, nullable(linkType),
			beforeVer, afterVer, beforeMarks, afterMarks, beforeLinkJSON).Scan(&id); err != nil {
			return nil, err
		}
		if id > maxEdit {
			maxEdit = id
		}
		var afterProps map[string]any
		if ed.Op == objstore.OpCreate || ed.Op == objstore.OpModify || ed.Op == objstore.OpDelete {
			switch ed.Op {
			case objstore.OpCreate:
				afterProps = make(map[string]any, len(ed.Changes))
				for k, v := range ed.Changes {
					afterProps[k] = v
				}
			case objstore.OpModify:
				afterProps = make(map[string]any, len(beforeMap)+len(ed.Changes))
				for k, v := range beforeMap {
					afterProps[k] = v
				}
				for k, v := range ed.Changes {
					afterProps[k] = v
				}
			case objstore.OpDelete:
				afterProps = nil
			}
			histSource := "ACTION"
			if in.ScenarioID != "" {
				histSource = "SCENARIO_COMMIT"
			}
			if err := objstore.RecordObjectSnapshot(ctx, tx, objstore.ObjectSnapshot{
				Ontology:       in.Ontology.APIName,
				ObjectType:     ed.Ref.Type,
				PK:             ed.Ref.PK,
				Op:             string(ed.Op),
				Source:         histSource,
				Actor:          in.Actor.ID,
				ActionRID:      in.ActionRID,
				BeforeProps:    beforeMap,
				AfterProps:     afterProps,
				BeforeMarkings: beforeMarks,
				AfterMarkings:  afterMarks,
				ChangedFields:  changedFields,
			}); err != nil {
				return nil, err
			}
			if removedMarks := authz.RemovedMarkings(beforeMarks, afterMarks); len(removedMarks) > 0 {
				if _, cerr := audit.AppendCheckpointEventTx(ctx, tx, audit.CheckpointEventInput{
					OrgID:         orgID,
					ScopeKind:     "MARKING_DECLASSIFY",
					Actor:         in.Actor.ID,
					ActorRoles:    in.Actor.Roles,
					ResourceType:  ed.Ref.Type,
					ResourceID:    ed.Ref.PK,
					ActionName:    in.ActionType,
					Justification: strings.TrimSpace(in.Actor.Justification),
					Outcome:       "ALLOWED",
					Metadata: map[string]any{
						"eventType":       "MARKING_DECLASSIFY",
						"ontology":        in.Ontology.APIName,
						"actionRid":       in.ActionRID,
						"beforeMarkings":  authz.NormalizeMarkings(beforeMarks),
						"afterMarkings":   authz.NormalizeMarkings(afterMarks),
						"removedMarkings": removedMarks,
					},
				}); cerr != nil {
					return nil, cerr
				}
			}
		} else if ed.Op == objstore.OpLink || ed.Op == objstore.OpUpdateLink || ed.Op == objstore.OpUnlink {
			if lt := in.Ontology.LinkTypes[ed.LinkType]; lt != nil && lt.JoinTable != nil {
				histSource := "ACTION"
				if in.ScenarioID != "" {
					histSource = "SCENARIO_COMMIT"
				}
				linkOp := "ADD"
				var afterLP map[string]any
				switch ed.Op {
				case objstore.OpLink:
					linkOp = "ADD"
					afterLP = ed.Changes
				case objstore.OpUpdateLink:
					linkOp = "UPDATE"
					afterLP = make(map[string]any, len(beforeLinkProps[idx])+len(ed.Changes))
					for k, v := range beforeLinkProps[idx] {
						afterLP[k] = v
					}
					for k, v := range ed.Changes {
						afterLP[k] = v
					}
				case objstore.OpUnlink:
					linkOp = "REMOVE"
				}
				if err := objstore.RecordLinkSnapshot(ctx, tx, objstore.LinkSnapshot{
					Ontology:    in.Ontology.APIName,
					LinkType:    ed.LinkType,
					FromType:    lt.From.ObjectType,
					FromPK:      ed.Ref.PK,
					ToType:      lt.To.ObjectType,
					ToPK:        ed.Target.PK,
					Op:          linkOp,
					Source:      histSource,
					Actor:       in.Actor.ID,
					ActionRID:   in.ActionRID,
					BeforeProps: beforeLinkProps[idx],
					AfterProps:  afterLP,
				}); err != nil {
					return nil, err
				}
			}
		}
		outboxID, err := objstore.EmitObjectEditedID(ctx, tx, ed.Ref.Type, ed.Ref.PK, objstore.ObjectEditedPayload{
			Ontology:        in.Ontology.APIName,
			Source:          objstore.OutboxSourceAction,
			Op:              ed.Op,
			OntologyVersion: in.Ontology.Version,
			ActionRID:       in.ActionRID,
			EditID:          id,
			ChangedFields:   changedFields,
			Before:          beforeMap,
			After:           afterProps,
			BeforeMarkings:  beforeMarks,
			AfterMarkings:   afterMarks,
			CausalDepth:     in.CausalDepth,
		})
		if err != nil {
			return nil, err
		}
		if ed.Op == objstore.OpCreate || ed.Op == objstore.OpModify || ed.Op == objstore.OpDelete {
			if err := recordPendingWritebackStatusTx(ctx, tx, orgID, in.Ontology, ed.Ref.Type, ed.Ref.PK, string(ed.Op), outboxID); err != nil {
				return nil, err
			}
		}
	}

	// Atomically bind any STAGING attachments referenced by these edits inside tx so both
	// synchronous commits and Temporal async write-backs never leave committed attachments STAGING.
	if err := bindAttachmentsTx(ctx, tx, in.Ontology, in.Edits); err != nil {
		return nil, err
	}

	res := *in.Result
	res.ActionRID = in.ActionRID
	res.BatchID = in.BatchID
	res.Status = StatusCommitted
	if maxEdit > 0 {
		res.ConsistencyToken = fmt.Sprintf("edit:%d", maxEdit)
	}
	resJSON, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO edits.outbox (org_id, ontology, aggregate, aggregate_id, event_type, payload)
VALUES ($1,$2,'action_run',$3,'ActionCommitted',$4)`, orgID, in.Ontology.APIName, in.ActionRID, resJSON); err != nil {
		return nil, err
	}
	if in.PreCommitEffect != nil && in.PreCommitEffect.Mode == string(spec.WebhookPreCommit) {
		if _, err := tx.Exec(ctx, `INSERT INTO edits.side_effect_run (org_id, action_rid, kind, name, mode, attempt, status)
VALUES ($1,$2,$3,$4,$5,1,'SUCCEEDED') ON CONFLICT (action_rid, name, mode) DO NOTHING`,
			orgID, in.ActionRID, in.PreCommitEffect.Kind, in.PreCommitEffect.Name, in.PreCommitEffect.Mode); err != nil {
			return nil, err
		}
	}
	touchedRefs := touchedObjectRefsForEdits(in.Edits)
	var touchedJSON []byte
	if len(touchedRefs) > 0 {
		touchedJSON, _ = json.Marshal(touchedRefs)
	}
	for _, ef := range in.Effects {
		if ef.Mode == ModeWriteback {
			if in.BatchID == "" {
				continue
			}
			req, err := marshal(effectRequest(ef))
			if err != nil {
				return nil, err
			}
			compReq, err := marshal(ef.Compensate)
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO edits.side_effect_run
  (org_id, action_rid, kind, name, mode, status, request, batch_id, batch_step_index, compensate_request, touched_objects)
VALUES ($1,$2,$3,$4,$5,'PENDING',$6,$7,$8,$9,$10) ON CONFLICT (action_rid, name, mode) DO NOTHING`,
				orgID, in.ActionRID, ef.Kind, ef.Name, ef.Mode, req, in.BatchID, in.BatchStepIndex, compReq, touchedJSON); err != nil {
				return nil, err
			}
			if err := upsertWebhookWritebackStatusTx(ctx, tx, orgID, in.Ontology.APIName, webhookSinkName(ef.Name), touchedRefs, "PENDING", ""); err != nil {
				return nil, err
			}
			continue
		}
		req, err := marshal(effectRequest(ef))
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO edits.side_effect_run (org_id, action_rid, kind, name, mode, status, request)
VALUES ($1,$2,$3,$4,$5,'PENDING',$6) ON CONFLICT (action_rid, name, mode) DO NOTHING`,
			orgID, in.ActionRID, ef.Kind, ef.Name, ef.Mode, req); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE edits.action_run SET status='COMMITTED', committed_at=now(), updated_at=now(), result=$3
WHERE org_id=$1 AND action_rid=$2`, orgID, in.ActionRID, resJSON); err != nil {
		return nil, err
	}
	if in.RevertsActionRID != "" {
		tag, err := tx.Exec(ctx, `UPDATE edits.action_run
SET status = 'UNDONE', undone_by_rid = $3, updated_at = now()
WHERE org_id = $1 AND action_rid = $2 AND status = 'COMMITTED' AND undone_by_rid IS NULL`,
			orgID, in.RevertsActionRID, in.ActionRID)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			return nil, ErrAlreadyUndone
		}
	}
	if in.ScenarioID != "" {
		tag, err := tx.Exec(ctx, `
UPDATE edits.scenario
SET status = 'COMMITTED',
    approved_by = COALESCE(NULLIF($4, ''), approved_by),
    commit_action_rid = $5,
    committed_at = now(),
    updated_at = now()
WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3 AND status IN ('OPEN', 'PENDING_APPROVAL')`,
			orgID, in.Ontology.APIName, in.ScenarioID, in.ScenarioActor, in.ActionRID)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			return nil, objstore.ErrScenarioState
		}
		if len(in.ScenarioMerges) > 0 {
			if err := recordScenarioMergeLedgerTx(ctx, tx, orgID, in, newVersions); err != nil {
				return nil, err
			}
		}
	}
	return &res, nil
}

func recordScenarioMergeLedgerTx(ctx context.Context, tx pgx.Tx, orgID string, in *CommitInput, newVersions map[objstore.ObjectRef]int64) error {
	now := time.Now().UTC()
	for _, m := range in.ScenarioMerges {
		if m.ObjectType == "" || m.TargetPK == "" || len(m.SourcePKs) == 0 {
			continue
		}
		mergeID := "mrg_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		tRef := objstore.ObjectRef{Type: m.ObjectType, PK: m.TargetPK}
		resJSON, _ := json.Marshal(nonNilPropMap(m.FieldResolutions))
		beforeJSON, _ := json.Marshal(nonNilPropMap(in.Before[tRef]))
		beforeMarks := in.BeforeMarkings[tRef]
		if beforeMarks == nil {
			beforeMarks = []string{}
		}
		afterVer := newVersions[tRef]
		if afterVer == 0 {
			afterVer = in.BeforeVersions[tRef] + 1
		}
		srcSnaps := make([]map[string]any, 0, len(m.SourcePKs))
		for _, spk := range m.SourcePKs {
			sRef := objstore.ObjectRef{Type: m.ObjectType, PK: spk}
			srcSnaps = append(srcSnaps, map[string]any{
				"pk":       spk,
				"props":    nonNilPropMap(in.Before[sRef]),
				"markings": in.BeforeMarkings[sRef],
			})
		}
		srcJSON, _ := json.Marshal(srcSnaps)
		if _, err := tx.Exec(ctx, `
INSERT INTO edits.object_merge_ledger
  (id, org_id, ontology, object_type, target_pk, source_pks, status,
   field_resolutions, target_before_props, target_before_markings, target_after_version,
   source_snapshots, migrated_links, actor, reason, merged_at)
VALUES ($1,$2,$3,$4,$5,$6,'ACTIVE',$7::jsonb,$8::jsonb,$9,$10,$11::jsonb,'[]'::jsonb,$12,$13,$14)`,
			mergeID, orgID, in.Ontology.APIName, m.ObjectType, m.TargetPK, m.SourcePKs,
			string(resJSON), string(beforeJSON), beforeMarks, afterVer, string(srcJSON),
			in.Actor.ID, strings.TrimSpace(m.Reason), now); err != nil {
			return err
		}
		for _, spk := range m.SourcePKs {
			if _, err := tx.Exec(ctx, `
INSERT INTO edits.object_merge_source (org_id, ontology, object_type, source_pk, merge_id, target_pk, active, merged_at)
VALUES ($1, $2, $3, $4, $5, $6, true, $7)
ON CONFLICT DO NOTHING`,
				orgID, in.Ontology.APIName, m.ObjectType, spk, mergeID, m.TargetPK, now); err != nil {
				return err
			}
			lpk, rpk := objstore.CanonicalPair(m.TargetPK, spk)
			if lpk != rpk {
				_, _ = tx.Exec(ctx, `
UPDATE edits.entity_resolution_candidate
SET status = 'MERGED', merge_id = $6, decided_by = $7, decided_at = $8, decision_reason = $9, updated_at = $8
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND left_pk = $4 AND right_pk = $5`,
					orgID, in.Ontology.APIName, m.ObjectType, lpk, rpk, mergeID, in.Actor.ID, now, strings.TrimSpace(m.Reason))
			}
		}
	}
	return nil
}

func nonNilPropMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func bindAttachmentsTx(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, edits []objstore.Edit) error {
	if ont == nil {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	for _, ed := range edits {
		if ed.Op != objstore.OpCreate && ed.Op != objstore.OpModify {
			continue
		}
		ot := ont.ObjectTypes[ed.Ref.Type]
		if ot == nil {
			continue
		}
		for propName, val := range ed.Changes {
			p := ot.Properties[propName]
			if p == nil || p.Type.Base != spec.TAttachment {
				continue
			}
			attID, ok := val.(string)
			if !ok || attID == "" {
				continue
			}
			inherited := authz.UnionMarkings(ot.Markings, p.Markings, ed.Markings)
			if inherited == nil {
				inherited = []string{}
			}
			if _, err := tx.Exec(ctx, `
UPDATE edits.attachment
SET status = 'BOUND', bound_object_type = $4, bound_object_pk = $5, bound_property = $6, bound_at = now(),
    markings = COALESCE((SELECT array_agg(DISTINCT m ORDER BY m) FROM unnest(markings || $7::text[]) AS m), '{}'::text[])
WHERE org_id = $1 AND ontology = $2 AND attachment_id = $3 AND status = 'STAGING'`,
				orgID, ont.APIName, attID, ed.Ref.Type, ed.Ref.PK, propName, inherited); err != nil {
				return err
			}
		}
	}
	return nil
}

// effectRequest is the audit form of an effect (no secrets: auth holds only the secret reference).
// notifyRequest is how a notification is stored in edits.side_effect_run.request. Rows written
// before notifications carried data have only notifyTo and template, which still decode.
type notifyRequest struct {
	NotifyTo   string         `json:"notifyTo"`
	Template   string         `json:"template"`
	ActionType string         `json:"actionType,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
}

func effectRequest(ef PlannedEffect) any {
	if ef.Request != nil {
		return ef.Request
	}
	return notifyRequest{NotifyTo: ef.NotifyTo, Template: ef.Template, ActionType: ef.ActionType, Data: ef.NotifyData}
}

// LoadPlan returns a reserved or committed run's plan.
func (c *PGCommitter) LoadPlan(ctx context.Context, actionRID string) (*Plan, error) {
	var raw []byte
	var orgID string
	var err error
	if explicitOrg := tenant.OrgFromExplicit(ctx); explicitOrg != "" {
		err = c.Pool.QueryRow(ctx, `SELECT org_id, plan FROM edits.action_run WHERE org_id = $1 AND action_rid = $2`, explicitOrg, actionRID).Scan(&orgID, &raw)
	} else {
		err = c.Pool.QueryRow(ctx, `SELECT org_id, plan FROM edits.action_run WHERE action_rid = $1`, actionRID).Scan(&orgID, &raw)
	}
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("run %s has no plan", actionRID)
	}
	var p Plan
	if err := exactjson.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	if p.Actor.OrgID == "" && orgID != "" {
		p.Actor.OrgID = orgID
	}
	return &p, nil
}

// LoadEffects returns the planned effects of a committed run (from side_effect_run requests).
func (c *PGCommitter) LoadEffects(ctx context.Context, actionRID string) ([]PlannedEffect, error) {
	rows, err := c.Pool.Query(ctx, `SELECT kind, name, mode, request FROM edits.side_effect_run
WHERE action_rid = $1 AND mode = 'SIDE_EFFECT' ORDER BY id`, actionRID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PlannedEffect
	for rows.Next() {
		var ef PlannedEffect
		var req []byte
		if err := rows.Scan(&ef.Kind, &ef.Name, &ef.Mode, &req); err != nil {
			return nil, err
		}
		if ef.Kind == EffectWebhook && len(req) > 0 {
			if err := exactjson.Unmarshal(req, &ef.Request); err != nil {
				return nil, err
			}
		} else if len(req) > 0 {
			var n notifyRequest
			_ = exactjson.Unmarshal(req, &n)
			ef.NotifyTo, ef.Template, ef.ActionType, ef.NotifyData = n.NotifyTo, n.Template, n.ActionType, n.Data
		}
		out = append(out, ef)
	}
	return out, rows.Err()
}

// RecordEffect upserts one side_effect_run row (unique on action_rid, name, mode).
func (c *PGCommitter) RecordEffect(ctx context.Context, actionRID string, a EffectAttempt) error {
	req, err := marshal(a.Request)
	if err != nil {
		return err
	}
	resp, err := marshal(a.Response)
	if err != nil {
		return err
	}
	var errJSON []byte
	if a.Error != "" {
		errJSON, _ = json.Marshal(map[string]string{"message": a.Error})
	}
	_, err = c.Pool.Exec(ctx, `
INSERT INTO edits.side_effect_run (org_id, action_rid, kind, name, mode, attempt, status, request, response, error)
VALUES (COALESCE((SELECT org_id FROM edits.action_run WHERE action_rid = $1), $2),$1,$3,$4,$5,$6,$7,$8,$9,$10)
ON CONFLICT (action_rid, name, mode) DO UPDATE SET attempt = EXCLUDED.attempt, status = EXCLUDED.status,
  request = COALESCE(EXCLUDED.request, edits.side_effect_run.request), response = EXCLUDED.response,
  error = EXCLUDED.error, updated_at = now()`,
		actionRID, tenant.OrgFrom(ctx), a.Kind, a.Name, a.Mode, a.Attempt, a.Status, req, resp, errJSON)
	return err
}

// EffectSucceeded reports whether an effect already succeeded (activity retries skip re-sending).
func (c *PGCommitter) EffectSucceeded(ctx context.Context, actionRID, name, mode string) (bool, error) {
	var status string
	err := c.Pool.QueryRow(ctx, `SELECT status FROM edits.side_effect_run WHERE action_rid=$1 AND name=$2 AND mode=$3`,
		actionRID, name, mode).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return status == "SUCCEEDED", err
}

// MarkRun sets a run's status and error. It never downgrades a COMMITTED run.
func (c *PGCommitter) MarkRun(ctx context.Context, actionRID, status, code, message string) error {
	var errJSON []byte
	if code != "" || message != "" {
		errJSON, _ = json.Marshal(map[string]string{"errorCode": code, "message": message})
	}
	_, err := c.Pool.Exec(ctx, `UPDATE edits.action_run SET status=$2, error=COALESCE($3, error), updated_at=now()
WHERE action_rid=$1 AND status <> 'COMMITTED'`, actionRID, status, errJSON)
	return err
}

// GetRun returns a stored run with its side-effect status.
func (c *PGCommitter) GetRun(ctx context.Context, actionRID string) (*RunRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	var rr RunRecord
	var result, errJSON []byte
	err := c.Pool.QueryRow(ctx, `SELECT action_rid, ontology, ontology_ver, action_type, actor_id, COALESCE(on_behalf_of, ''), status,
  COALESCE(purpose_id, ''), COALESCE(emergency_session_id, ''),
  COALESCE(reverted_action_rid, ''), COALESCE(undone_by_rid, ''), COALESCE(undo_reason, ''), result, error
FROM edits.action_run WHERE org_id = $1 AND action_rid = $2`, orgID, actionRID).Scan(
		&rr.ActionRID, &rr.Ontology, &rr.OntologyVersion, &rr.ActionType, &rr.ActorID, &rr.OnBehalfOf, &rr.Status,
		&rr.PurposeID, &rr.EmergencySessionID,
		&rr.RevertedActionRID, &rr.UndoneByRID, &rr.UndoReason, &result, &errJSON)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(result) > 0 {
		rr.Result = &ApplyResult{}
		if err := json.Unmarshal(result, rr.Result); err != nil {
			return nil, err
		}
	}
	if len(errJSON) > 0 {
		_ = json.Unmarshal(errJSON, &rr.Error)
	}
	rows, err := c.Pool.Query(ctx, `SELECT kind, name, mode, status, attempt, COALESCE(batch_id, ''), batch_step_index, COALESCE(compensation_status, '') FROM edits.side_effect_run
WHERE org_id = $1 AND action_rid = $2 ORDER BY id`, orgID, actionRID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rr.SideEffects = []SideEffectRecord{}
	for rows.Next() {
		var s SideEffectRecord
		if err := rows.Scan(&s.Kind, &s.Name, &s.Mode, &s.Status, &s.Attempt, &s.BatchID, &s.BatchStepIndex, &s.CompensationStatus); err != nil {
			return nil, err
		}
		rr.SideEffects = append(rr.SideEffects, s)
	}
	return &rr, rows.Err()
}

func sinkAcceptsCommitOp(sink *spec.WritebackSink, op string) bool {
	if sink == nil || !sink.Enabled {
		return false
	}
	if len(sink.Operations) == 0 {
		return true
	}
	u := strings.ToUpper(op)
	for _, allowed := range sink.Operations {
		if strings.ToUpper(allowed) == u {
			return true
		}
	}
	return false
}

// recordPendingWritebackStatusTx marks every enabled WritebackSink matching (objectType, op)
// as PENDING inside the mainline action commit transaction. CoW Scenario staging never enters
// applyAndFinish and therefore never pollutes edits.object_writeback_status.
func recordPendingWritebackStatusTx(ctx context.Context, tx pgx.Tx, orgID string, ont *spec.CompiledOntology, objectType, pk, op string, outboxID int64) error {
	if ont == nil || len(ont.WritebackSinks) == 0 {
		return nil
	}
	var sinkNames []string
	for name, sink := range ont.WritebackSinks {
		if sink != nil && sink.ObjectType == objectType && sinkAcceptsCommitOp(sink, op) {
			sinkNames = append(sinkNames, name)
		}
	}
	if len(sinkNames) == 0 {
		return nil
	}
	sort.Strings(sinkNames)
	for _, sinkName := range sinkNames {
		if _, err := tx.Exec(ctx, `
INSERT INTO edits.object_writeback_status
  (org_id, ontology, object_type, pk, sink_name, status, last_outbox_id, attempts, last_error, updated_at)
VALUES ($1, $2, $3, $4, $5, 'PENDING', $6, 0, '', now())
ON CONFLICT (org_id, ontology, object_type, pk, sink_name) DO UPDATE SET
  status = 'PENDING',
  last_outbox_id = EXCLUDED.last_outbox_id,
  attempts = 0,
  last_error = '',
  updated_at = now()
WHERE edits.object_writeback_status.last_outbox_id <= EXCLUDED.last_outbox_id`,
			orgID, ont.APIName, objectType, pk, sinkName, outboxID); err != nil {
			return err
		}
	}
	return nil
}
