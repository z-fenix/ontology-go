package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// output describes how the result rows of a pipeline become objects.
type output struct {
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
	o := &output{ot: ot}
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
// them when all is written.
func (e *Executor) materializeRows(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, out *output,
	rows []map[string]any, actor string, ts time.Time) (inserted, updated int, err error) {
	if len(rows) == 0 || e.Objects == nil {
		return 0, 0, nil
	}
	src := make([]objstore.SourceRow, 0, len(rows))
	for _, r := range rows {
		src = append(src, out.sourceRow(r, ts))
	}
	if out.appendOnly {
		if src, err = keepNew(ctx, tx, out.ot, src); err != nil || len(src) == 0 {
			return 0, 0, err
		}
	}
	if out.ot.Datasource == nil {
		return e.writeObjects(ctx, tx, ont, out.ot, src, actor)
	}
	opts := objstore.SyncOptions{EmitOutbox: true, HoldEvents: true, PipelineActor: actor}
	st, err := e.Objects.UpsertFromSourceWith(ctx, tx, ont, out.ot.APIName, src, opts)
	if err != nil {
		return 0, 0, err
	}
	if st.Skipped > 0 && !out.appendOnly {
		// An object that was created while this batch was being written is skipped. The watermark will pass its
		// row, so merge it now that it is visible. Objects that a user deleted are skipped again.
		again, err := e.Objects.UpsertFromSourceWith(ctx, tx, ont, out.ot.APIName, src, opts)
		if err != nil {
			return 0, 0, err
		}
		st.Inserted += again.Inserted
		st.Updated += again.Updated
	}
	return st.Inserted, st.Updated, nil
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
		if _, err := e.Objects.ApplyEdits(ctx, tx, ont, []objstore.Edit{{Op: op, Ref: refs[i], Changes: r.Props}}); err != nil {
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
