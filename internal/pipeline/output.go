package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// output describes how the result rows of a pipeline become objects.
type output struct {
	pipelineID string
	ot         *spec.ObjectType
	pkField    string
	mapping    map[string]string // result column -> property; empty means same names
	appendOnly bool
}

func targetObjectType(dag *CompiledDAG) string {
	if dag.OutputNode != nil && dag.OutputNode.Config.TargetObjectType != "" {
		return dag.OutputNode.Config.TargetObjectType
	}
	return dag.Def.TargetObjectType
}

// Target is the object type that the pipeline writes, or "".
func (d *PipelineDefinition) Target() string {
	for _, n := range d.Nodes {
		if n.Kind == NodeOutput && n.Config.TargetObjectType != "" {
			return n.Config.TargetObjectType
		}
	}
	return d.TargetObjectType
}

// SuppliedProperties returns the stored properties of an object type that the pipelines among defs supply, drafts
// aside. A pipeline without a column mapping may supply any of them.
func SuppliedProperties(defs []PipelineDefinition, ot *spec.ObjectType) map[string]bool {
	out := map[string]bool{}
	for _, d := range defs {
		if d.Status == "DRAFT" {
			continue
		}
		matched := false
		mapped := false
		for _, n := range d.Nodes {
			if n.Kind != NodeOutput || strings.TrimSpace(n.Config.TargetObjectType) != ot.APIName {
				continue
			}
			matched = true
			if len(n.Config.ColumnMapping) == 0 {
				for name, p := range ot.Properties {
					if objstore.Stored(p) {
						out[name] = true
					}
				}
				mapped = true
				continue
			}
			for _, name := range n.Config.ColumnMapping {
				out[name], mapped = true, true
			}
		}
		if !matched && d.Target() == ot.APIName {
			for name, p := range ot.Properties {
				if !mapped && objstore.Stored(p) {
					out[name] = true
				}
			}
		}
	}
	return out
}

// Save stores a definition. Objects of a type that the pipeline wrote before and no longer does stay, but no longer
// count as supplied by it.
func (e *Executor) Save(ctx context.Context, ont *spec.CompiledOntology, def PipelineDefinition) (*PipelineDefinition, error) {
	prev, err := e.Store.GetDefinition(ctx, def.Ontology, def.APIName)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	saved, err := e.Store.UpsertDefinition(ctx, def)
	if err != nil || prev == nil {
		return saved, err
	}
	kept := map[string]bool{}
	for _, t := range saved.OutputObjectTypes() {
		kept[t] = true
	}
	for _, oldTarget := range prev.OutputObjectTypes() {
		if !kept[oldTarget] {
			if ferr := e.forgetTarget(ctx, ont, prev.ID, oldTarget); ferr != nil {
				return saved, ferr
			}
		}
	}
	return saved, nil
}

// Delete removes a definition. The objects it wrote stay, but no longer count as supplied by it.
func (e *Executor) Delete(ctx context.Context, ont *spec.CompiledOntology, ontology, id string) error {
	def, err := e.Store.GetDefinition(ctx, ontology, id)
	if err != nil {
		return err
	}
	if err := e.Store.DeleteDefinition(ctx, ontology, def.ID); err != nil {
		return err
	}
	return e.forget(ctx, ont, def)
}

func (e *Executor) forget(ctx context.Context, ont *spec.CompiledOntology, def *PipelineDefinition) error {
	for _, target := range def.OutputObjectTypes() {
		if err := e.forgetTarget(ctx, ont, def.ID, target); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) forgetTarget(ctx context.Context, ont *spec.CompiledOntology, pipelineID, target string) error {
	if e.Pool == nil || ont == nil || target == "" {
		return nil
	}
	ot := ont.ObjectTypes[target]
	if ot == nil || ot.Datasource == nil || !ot.HasMaterializedTable() {
		return nil
	}
	return tenant.WithTx(ctx, e.Pool, func(tx pgx.Tx) error {
		if err := lockPipeline(ctx, tx, pipelineID, true); err != nil { // a run under way still writes
			return err
		}
		return objstore.ForgetPipeline(ctx, tx, ont, ot.APIName, pipelineID)
	})
}

// newOutput returns nil when the pipeline has no target.
func newOutput(ont *spec.CompiledOntology, dag *CompiledDAG) (*output, error) {
	target := targetObjectType(dag)
	if target == "" || ont == nil {
		return nil, nil
	}
	ot := ont.ObjectTypes[target]
	if ot == nil {
		return nil, fmt.Errorf("target objectType %q not found in ontology %q", target, ont.APIName)
	}
	o := &output{pipelineID: dag.Def.ID, ot: ot}
	if n := dag.OutputNode; n != nil {
		o.pkField, o.mapping = n.Config.PKField, n.Config.ColumnMapping
		o.appendOnly = n.Config.WriteMode == WriteModeAppendOnly
	}
	if o.pkField == "" {
		o.pkField = ot.PrimaryKey
	}
	return o, nil
}

// pk returns the primary key of the object a row describes, or "" when the row has none.
func (o *output) pk(row map[string]any) string {
	if pk := nonEmptyStr(row[o.pkField]); pk != "" {
		return pk
	}
	if len(o.mapping) == 0 {
		return nonEmptyStr(row[o.ot.PrimaryKey])
	}
	for col, prop := range o.mapping {
		if prop == o.ot.PrimaryKey {
			return nonEmptyStr(row[col])
		}
	}
	return ""
}

func (o *output) sourceRow(row map[string]any, ts time.Time) objstore.SourceRow {
	props := map[string]any{}
	if len(o.mapping) > 0 {
		for col, name := range o.mapping {
			if v, ok := row[col]; ok && o.ot.Properties[name] != nil {
				props[name] = coercePropValue(o.ot.Properties[name], v)
			}
		}
	} else {
		for k, v := range row {
			if p := o.ot.Properties[k]; p != nil && objstore.Stored(p) {
				props[k] = coercePropValue(p, v)
			}
		}
	}
	pk := o.pk(row)
	props[o.ot.PrimaryKey] = coercePropValue(o.ot.Properties[o.ot.PrimaryKey], pk)
	return objstore.SourceRow{PK: pk, Props: props, TS: ts}
}

// materializeRows writes one batch of accepted rows inside tx. Their change events are held: the caller releases
// them when all is written. When the target ObjectType declares stateMachine with enforceOnSync=BLOCK, violating
// rows are returned as QuarantineRow entries so callers persist them to pipeline.quarantine_row.
func (e *Executor) materializeRows(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, out *output,
	rows []map[string]any, actor string, ts time.Time) (inserted, updated int, err error) {
	ins, upd, _, err := e.materializeRowsWithQuarantine(ctx, tx, ont, nil, "", out, rows, actor, ts)
	return ins, upd, err
}

func (e *Executor) materializeRowsWithQuarantine(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, dag *CompiledDAG, runID string, out *output,
	rows []map[string]any, actor string, ts time.Time) (inserted, updated int, quarantined []QuarantineRow, err error) {
	if len(rows) == 0 || e.Objects == nil {
		return 0, 0, nil, nil
	}
	src := make([]objstore.SourceRow, 0, len(rows))
	rawByIdx := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		src = append(src, out.sourceRow(r, ts))
		rawByIdx = append(rawByIdx, r)
	}
	if out.appendOnly {
		if src, err = keepNew(ctx, tx, out.ot, src); err != nil || len(src) == 0 {
			return 0, 0, nil, err
		}
	}
	if out.ot.StateMachine != nil {
		var driftSamples []objstore.StateMachineDriftSample
		var driftCount, blockCount int
		refs := make([]objstore.ObjectRef, len(src))
		for i, r := range src {
			refs[i] = objstore.ObjectRef{Type: out.ot.APIName, PK: r.PK}
		}
		existing, gerr := objstore.New(tx).GetMany(ctx, ont, refs)
		if gerr != nil {
			return 0, 0, nil, gerr
		}
		filtered := make([]objstore.SourceRow, 0, len(src))
		isBlock := out.ot.StateMachine.EffectiveEnforceOnSync() == "BLOCK"
		pipeID, pipeName, outNodeID := out.pipelineID, "", "output"
		if dag != nil {
			pipeName = dag.Def.APIName
			if dag.OutputNode != nil && dag.OutputNode.ID != "" {
				outNodeID = dag.OutputNode.ID
			}
		}
		for i, r := range src {
			cur := existing[refs[i]]
			var prevProps map[string]any
			isNew := cur == nil
			prevDeleted := cur != nil && cur.Deleted
			if cur != nil {
				prevProps = cur.Props
			}
			violated, fromSt, toSt, reason := objstore.CheckStateMachineSyncTransition(out.ot, prevProps, prevDeleted, isNew, r.Props)
			if violated {
				sample := objstore.StateMachineDriftSample{PK: r.PK, FromState: fromSt, ToState: toSt, Reason: reason, Payload: r.Props}
				if len(driftSamples) < 10 {
					driftSamples = append(driftSamples, sample)
				}
				if isBlock {
					blockCount++
					payload := r.Props
					if i < len(rawByIdx) && rawByIdx[i] != nil {
						payload = rawByIdx[i]
					}
					quarantined = append(quarantined, QuarantineRow{
						PipelineID:       pipeID,
						RunID:            runID,
						Ontology:         ont.APIName,
						PipelineName:     pipeName,
						TargetObjectType: out.ot.APIName,
						NodeID:           outNodeID,
						RuleName:         "state_machine",
						Severity:         SeverityQuarantine,
						RowPK:            r.PK,
						RowPayload:       payload,
						FailureReason:    reason,
						Status:           "QUARANTINED",
						CreatedAt:        ts,
					})
					continue
				}
				driftCount++
			}
			filtered = append(filtered, r)
		}
		if driftCount > 0 || blockCount > 0 {
			if aerr := objstore.RecordStateMachineDriftAlert(ctx, tx, ont.APIName, out.ot, driftCount, blockCount, driftSamples); aerr != nil {
				return 0, 0, nil, aerr
			}
		}
		src = filtered
		if len(src) == 0 {
			return 0, 0, quarantined, nil
		}
	}
	if err := e.applyMarkingInheritanceAndWritePolicy(ctx, tx, ont, out.ot, src, actor); err != nil {
		return 0, 0, nil, err
	}
	if out.ot.Datasource == nil {
		ins, upd, werr := e.writeObjects(ctx, tx, ont, out.ot, src, actor)
		return ins, upd, quarantined, werr
	}
	opts := objstore.SyncOptions{EmitOutbox: true, HoldEvents: true, PipelineID: out.pipelineID, PipelineActor: actor}
	st, err := e.Objects.UpsertFromSourceWith(ctx, tx, ont, out.ot.APIName, src, opts)
	if err != nil {
		return 0, 0, nil, err
	}
	if st.Skipped > 0 && !out.appendOnly {
		// An object that was created while this batch was being written is skipped. The watermark will pass its
		// row, so merge it now that it is visible. Objects that a user deleted are skipped again.
		again, err := e.Objects.UpsertFromSourceWith(ctx, tx, ont, out.ot.APIName, src, opts)
		if err != nil {
			return 0, 0, nil, err
		}
		st.Inserted += again.Inserted
		st.Updated += again.Updated
	}
	return st.Inserted, st.Updated, quarantined, nil
}

// keepNew returns the first row of every key that has no object yet, not even a deleted one.
func keepNew(ctx context.Context, tx pgx.Tx, ot *spec.ObjectType, rows []objstore.SourceRow) ([]objstore.SourceRow, error) {
	known, err := storedKeys(ctx, tx, ot, rows)
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	for _, r := range rows {
		if _, ok := known[r.PK]; !ok {
			known[r.PK] = false
			out = append(out, r)
		}
	}
	return out, nil
}

// storedKeys returns the keys of rows that have an object, and whether that object is deleted.
func storedKeys(ctx context.Context, tx pgx.Tx, ot *spec.ObjectType, rows []objstore.SourceRow) (map[string]bool, error) {
	pks := make([]string, 0, len(rows))
	for _, r := range rows {
		pks = append(pks, r.PK)
	}
	res, err := tx.Query(ctx, fmt.Sprintf(`SELECT "_pk", "_deleted" FROM %s WHERE "_org_id" = $1 AND "_pk" = ANY($2)`,
		pgx.Identifier(strings.Split(ot.TableName, ".")).Sanitize()), tenant.OrgFrom(ctx), pks)
	if err != nil {
		return nil, err
	}
	defer res.Close()
	out := map[string]bool{}
	for res.Next() {
		var pk string
		var deleted bool
		if err := res.Scan(&pk, &deleted); err != nil {
			return nil, err
		}
		out[pk] = deleted
	}
	return out, res.Err()
}

// writeObjects creates and updates objects of a type without a datasource. Like a datasource sync it records
// history, emits change events and leaves deleted objects deleted.
func (e *Executor) writeObjects(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, ot *spec.ObjectType,
	rows []objstore.SourceRow, actor string) (inserted, updated int, err error) {
	refs := make([]objstore.ObjectRef, len(rows))
	for i, r := range rows {
		refs[i] = objstore.ObjectRef{Type: ot.APIName, PK: r.PK}
	}
	stored, err := storedKeys(ctx, tx, ot, rows)
	if err != nil {
		return 0, 0, err
	}
	existing, err := objstore.New(tx).GetMany(ctx, ont, refs)
	if err != nil {
		return 0, 0, err
	}
	state := make(map[string]map[string]any, len(existing))
	for ref, obj := range existing {
		props := map[string]any{}
		for name, v := range obj.Props {
			if p := ot.Properties[name]; p != nil && objstore.Stored(p) {
				props[name] = v
			}
		}
		state[ref.PK] = props
	}
	for i, r := range rows {
		if stored[r.PK] {
			continue
		}
		before, exists := state[r.PK]
		op, changed := objstore.OpCreate, objstore.ChangedFields(nil, r.Props)
		if exists {
			op, changed = objstore.OpModify, changedProps(ot, before, r.Props)
			if len(changed) == 0 {
				continue
			}
		}
		after := maps.Clone(before)
		if after == nil {
			after = map[string]any{}
		}
		maps.Copy(after, r.Props)
		var existingMarks []string
		if curObj := existing[refs[i]]; curObj != nil {
			existingMarks = curObj.Markings
		}
		finalMarks := authz.UnionMarkings(existingMarks, r.Markings)
		edit := objstore.Edit{Op: op, Ref: refs[i], Changes: r.Props}
		if len(finalMarks) > 0 {
			edit.Markings = finalMarks
			edit.SetMarkings = true
		}
		if _, err := e.Objects.ApplyEdits(ctx, tx, ont, []objstore.Edit{edit}); err != nil {
			return inserted, updated, err
		}
		if err := objstore.RecordObjectSnapshot(ctx, tx, objstore.ObjectSnapshot{
			Ontology: ont.APIName, ObjectType: ot.APIName, PK: r.PK, Op: "SYNC", Source: "PIPELINE", Actor: actor,
			BeforeProps: before, AfterProps: after, ChangedFields: changed,
		}); err != nil {
			return inserted, updated, fmt.Errorf("record history of %s/%s: %w", ot.APIName, r.PK, err)
		}
		if err := objstore.HoldObjectEdited(ctx, tx, ot.APIName, r.PK, objstore.ObjectEditedPayload{
			Ontology: ont.APIName, Source: objstore.OutboxSourceDatasource, Op: op, OntologyVersion: ont.Version,
			ChangedFields: changed, Before: before,
		}); err != nil {
			return inserted, updated, err
		}
		state[r.PK] = after
		if exists {
			updated++
		} else {
			inserted++
		}
	}
	return inserted, updated, nil
}

// changedProps returns the properties of next that differ from cur.
func changedProps(ot *spec.ObjectType, cur, next map[string]any) []string {
	out := []string{}
	for _, name := range objstore.ChangedFields(cur, next) {
		if !sameStored(ot.Properties[name], cur[name], next[name]) {
			out = append(out, name)
		}
	}
	return out
}

// sameStored reports whether two spellings of a value are stored as the same one.
func sameStored(p *spec.Property, a, b any) bool {
	if p == nil || a == nil || b == nil {
		return a == nil && b == nil
	}
	switch p.Type.Base {
	case spec.TDecimal:
		x, xok := new(big.Rat).SetString(nonEmptyStr(a))
		y, yok := new(big.Rat).SetString(nonEmptyStr(b))
		return xok && yok && x.Cmp(y) == 0
	case spec.TTimestamp:
		x, xok := asTime(a)
		y, yok := asTime(b)
		return xok && yok && x.Equal(y)
	case spec.TDate:
		x, y := nonEmptyStr(a), nonEmptyStr(b)
		if t, ok := a.(time.Time); ok {
			x = t.UTC().Format(time.DateOnly)
		}
		if t, ok := b.(time.Time); ok {
			y = t.UTC().Format(time.DateOnly)
		}
		return x == y
	}
	x, xerr := json.Marshal(a)
	y, yerr := json.Marshal(b)
	return xerr == nil && yerr == nil && string(x) == string(y)
}

func asTime(v any) (time.Time, bool) {
	if t, ok := v.(time.Time); ok {
		return t, true
	}
	t, err := time.Parse(time.RFC3339Nano, nonEmptyStr(v))
	return t, err == nil
}

// applyMarkingInheritanceAndWritePolicy resolves automatic marking inheritance (defaultMarkings
// plus FK parent markings) and enforces object-level writePolicy across pipeline object writes.
func (e *Executor) applyMarkingInheritanceAndWritePolicy(
	ctx context.Context,
	tx pgx.Tx,
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	rows []objstore.SourceRow,
	actor string,
) error {
	if ot == nil || len(rows) == 0 {
		return nil
	}
	callerMarkings, enforceCallerMarkings := objstore.CallerMarkingsFrom(ctx)
	if ot.MarkingInheritance != nil {
		var parentResolutions []authz.ParentLinkResolution
		for _, linkRef := range ot.MarkingInheritance.InheritFromLinks {
			if res, ok := authz.ResolveParentLinkTarget(ont, ot, linkRef); ok && res.FKProperty != "" {
				parentResolutions = append(parentResolutions, res)
			}
		}
		parentMap := map[objstore.ObjectRef]*objstore.Object{}
		if len(parentResolutions) > 0 {
			seenRef := map[objstore.ObjectRef]bool{}
			var parentRefs []objstore.ObjectRef
			for _, r := range rows {
				for _, res := range parentResolutions {
					if fv, ok := r.Props[res.FKProperty]; ok && fv != nil {
						pkStr := strings.TrimSpace(nonEmptyStr(fv))
						if pkStr != "" {
							ref := objstore.ObjectRef{Type: res.ParentType, PK: pkStr}
							if !seenRef[ref] {
								seenRef[ref] = true
								parentRefs = append(parentRefs, ref)
							}
						}
					}
				}
			}
			if len(parentRefs) > 0 {
				loaded, err := objstore.New(tx).GetMany(ctx, ont, parentRefs)
				if err != nil {
					return err
				}
				parentMap = loaded
			}
		}
		for i := range rows {
			var parentMarks []string
			for _, res := range parentResolutions {
				if fv, ok := rows[i].Props[res.FKProperty]; ok && fv != nil {
					pkStr := strings.TrimSpace(nonEmptyStr(fv))
					if pkStr != "" {
						ref := objstore.ObjectRef{Type: res.ParentType, PK: pkStr}
						if pot := ont.ObjectTypes[res.ParentType]; pot != nil {
							parentMarks = authz.UnionMarkings(parentMarks, pot.Markings)
						}
						if po := parentMap[ref]; po != nil {
							parentMarks = authz.UnionMarkings(parentMarks, po.Markings)
						}
					}
				}
			}
			finalMarks := authz.UnionMarkings(rows[i].Markings, ot.MarkingInheritance.DefaultMarkings, parentMarks)
			if enforceCallerMarkings && len(finalMarks) > 0 {
				if missing := authz.MissingMarkings(callerMarkings, finalMarks); len(missing) > 0 {
					return authz.MarkingForbiddenError("MARKING_INHERITANCE_FORBIDDEN",
						fmt.Sprintf("pipeline write to %s/%s requires inherited CBAC markings %v not held by caller", ot.APIName, rows[i].PK, missing),
						missing, ot.APIName, rows[i].PK)
				}
			}
			rows[i].Markings = finalMarks
		}
	}
	if ot.WritePolicy != nil && enforceCallerMarkings {
		p, hasPrincipal := auth.PrincipalFrom(ctx)
		var ac authz.ActorContext
		if hasPrincipal {
			ac = authz.ActorFromPrincipal(p)
		} else {
			ac = authz.ActorContext{ID: actor, OrgID: tenant.OrgFrom(ctx)}
		}
		for _, r := range rows {
			allowed, _, failedExpr, err := authz.MatchWritePolicy(ot, "CREATE", ac, r.Props)
			if err != nil {
				return err
			}
			if !allowed {
				return apperr.New(403, "WRITE_POLICY_DENIED",
					"pipeline write to %s/%s denied by object writePolicy", ot.APIName, r.PK).WithDetails(map[string]any{
					"objectType": ot.APIName,
					"primaryKey": r.PK,
					"operation":  "CREATE",
					"rule":       failedExpr,
				})
			}
		}
	}
	return nil
}
