package objstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// An object of a type with a datasource can be supplied by the datasource, by pipelines, or by both:
//
//   - it exists as long as any of them supplies it;
//   - the datasource decides about the properties it supplies, pipelines about the others;
//   - when the datasource drops the object, the values of the pipelines take effect for all properties;
//   - what a user edited stays, as the conflict strategy of the type says.
//
// The columns _source_ts, _pipeline_ids, _pipeline_props and _unsourced_props keep track of this.

// unsourced returns the stored properties that a row of the datasource does not supply, sorted.
func (m *tableMeta) unsourced(props map[string]any) []string {
	out := []string{}
	for _, c := range m.cols {
		if _, ok := props[c.prop.APIName]; !ok {
			out = append(out, c.prop.APIName)
		}
	}
	slices.Sort(out)
	return out
}

// only drops the properties that are not listed from the plan.
func (p *mergePlan) only(props []string) {
	for name := range p.write {
		if !slices.Contains(props, name) {
			delete(p.write, name)
		}
	}
	p.clear = slices.DeleteFunc(p.clear, func(name string) bool { return !slices.Contains(props, name) })
}

// noteUnsourced records the properties that the datasource does not supply for pks.
func noteUnsourced(ctx context.Context, tx DB, m *tableMeta, props, pks []string) error {
	_, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET "_unsourced_props" = $3 WHERE "_org_id" = $1 AND "_pk" = ANY($2)`, m.ident),
		tenant.OrgFrom(ctx), pks, props)
	return err
}

// noteSupplied records the rows that a pipeline supplies.
func noteSupplied(ctx context.Context, tx DB, m *tableMeta, pipelineID string, rows map[string]map[string]any) error {
	if len(rows) == 0 {
		return nil
	}
	pks, values := make([]string, 0, len(rows)), make([]string, 0, len(rows))
	for _, pk := range sortedKeys(rows) {
		raw, err := json.Marshal(storable(m, rows[pk]))
		if err != nil {
			return err
		}
		pks, values = append(pks, pk), append(values, string(raw))
	}
	_, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s AS o SET
  "_pipeline_ids" = CASE WHEN $2 = ANY(o."_pipeline_ids") THEN o."_pipeline_ids" ELSE o."_pipeline_ids" || $2 END,
  "_pipeline_props" = COALESCE(o."_pipeline_props", '{}') || r.props
FROM (SELECT pk, props::jsonb FROM unnest($3::text[], $4::text[]) AS u(pk, props)) AS r
WHERE o."_org_id" = $1 AND o."_pk" = r.pk
  AND (NOT $2 = ANY(o."_pipeline_ids") OR o."_pipeline_props" IS DISTINCT FROM COALESCE(o."_pipeline_props", '{}') || r.props)`, m.ident),
		tenant.OrgFrom(ctx), pipelineID, pks, values)
	return err
}

// storable returns props as JSON that encodeValue accepts again.
func storable(m *tableMeta, props map[string]any) map[string]any {
	out := make(map[string]any, len(props))
	for name, v := range props {
		if t, ok := v.(time.Time); ok && m.byProp[name].prop.Type.Base == spec.TDate {
			v = t.UTC().Format(time.DateOnly)
		}
		out[name] = v
	}
	return out
}

// keepSuppliedArgs takes the objects that cond matches and pipelines supply out of the hands of the datasource, which no
// longer supplies them.
func (s *Store) keepSuppliedArgs(ctx context.Context, tx DB, ont *spec.CompiledOntology, m *tableMeta, cond string, condArgs []any, opts SyncOptions) error {
	args := make([]any, 0, 1+len(condArgs))
	args = append(args, tenant.OrgFrom(ctx))
	args = append(args, condArgs...)
	rows, err := tx.Query(ctx, fmt.Sprintf(`UPDATE %s SET "_source_ts" = NULL, "_unsourced_props" = '{}'
WHERE "_org_id" = $1 AND "_source_ts" IS NOT NULL AND NOT "_deleted" AND "_pipeline_ids" <> '{}' AND %s RETURNING "_pk"`, m.ident, cond),
		args...)
	if err != nil {
		return err
	}
	kept, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	source, actor := opts.origin()
	return s.applySupplied(ctx, tx, ont, m, kept, opts, source, actor)
}

// applySupplied gives pks the values of the pipelines for every property that neither the datasource supplies nor a
// user edited. What the pipelines do not supply either becomes empty. source and actor go into the history.
func (s *Store) applySupplied(ctx context.Context, tx DB, ont *spec.CompiledOntology, m *tableMeta, pks []string, opts SyncOptions, source, actor string) error {
	for part := range slices.Chunk(pks, syncChunk) {
		state, err := loadState(ctx, tx, m, part, true)
		if err != nil {
			return err
		}
		supplied, err := loadSupplied(ctx, tx, m, part)
		if err != nil {
			return err
		}
		var writes []rowWrite
		var plans []mergePlan
		for _, pk := range part {
			st := state[pk]
			if st == nil {
				continue
			}
			plan := mergePlan{write: map[string]any{}}
			for _, c := range m.cols {
				name := c.prop.APIName
				if _, edited := st.edited[name]; edited || name == m.ot.PrimaryKey || st.sourced && !slices.Contains(st.unsourced, name) {
					continue
				}
				v := supplied[pk][name]
				if _, err := encodeValue(c.prop, v); err != nil { // of the type the property had before a migration
					slog.WarnContext(ctx, "objstore: the value a pipeline supplied no longer fits the property",
						"objectType", m.ot.APIName, "property", name, "err", err)
					v = nil
				}
				plan.write[name] = v
			}
			w, err := updateSource(ctx, m, SourceRow{PK: pk}, plan, true)
			if err != nil {
				return fmt.Errorf("%s/%s: %w", m.ot.APIName, pk, err)
			}
			writes, plans = append(writes, w), append(plans, plan)
		}
		written, err := writeRows(ctx, tx, m.ot.APIName, writes)
		if err != nil {
			return err
		}
		var log changeLog
		for i, w := range writes {
			if !written[i] {
				continue
			}
			before, after := state[w.pk].props, cloneMap(state[w.pk].props)
			maps.Copy(after, plans[i].write)
			fields := ChangedFields(before, plans[i].write)
			log.snapshots = append(log.snapshots, ObjectSnapshot{Ontology: ont.APIName, ObjectType: m.ot.APIName, PK: w.pk, Op: "SYNC",
				Source: source, Actor: actor, BeforeProps: before, AfterProps: after, ChangedFields: fields})
			if opts.EmitOutbox && len(fields) > 0 {
				log.events = append(log.events, objectEvent{w.pk, ObjectEditedPayload{Ontology: ont.APIName, Source: OutboxSourceDatasource,
					Op: OpModify, OntologyVersion: ont.Version, InitialSync: opts.InitialSync, Before: before, ChangedFields: fields}})
			}
		}
		if err := log.write(ctx, tx, m.ot.APIName, opts); err != nil {
			return err
		}
	}
	return nil
}

func loadSupplied(ctx context.Context, tx DB, m *tableMeta, pks []string) (map[string]map[string]any, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT "_pk", "_pipeline_props"::text FROM %s
WHERE "_org_id" = $1 AND "_pk" = ANY($2) AND "_pipeline_props" IS NOT NULL`, m.ident), tenant.OrgFrom(ctx), pks)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]any{}
	var pk, raw string
	_, err = pgx.ForEachRow(rows, []any{&pk, &raw}, func() error {
		dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
		dec.UseNumber() // keeps the digits of large numbers
		props := map[string]any{}
		out[pk] = props
		return dec.Decode(&props)
	})
	return out, err
}

// ForgetPipeline ends the supply of a pipeline that no longer writes objects of typ. The objects stay, but from now on
// the datasource alone decides about those that it supplies as well.
func ForgetPipeline(ctx context.Context, tx DB, ont *spec.CompiledOntology, typ, pipelineID string) error {
	m, err := sourceMeta(ont, typ)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET "_pipeline_ids" = array_remove("_pipeline_ids", $2),
  "_pipeline_props" = CASE WHEN "_pipeline_ids" <> ARRAY[$2] THEN "_pipeline_props" END
WHERE "_org_id" = $1 AND $2 = ANY("_pipeline_ids")`, m.ident), tenant.OrgFrom(ctx), pipelineID)
	return err
}

// renameSupplied renames a property in what pipelines and the datasource supply.
func renameSupplied(ctx context.Context, tx DB, m *tableMeta, from, to string) error {
	_, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET "_unsourced_props" = array_replace("_unsourced_props", $2, $3),
  "_pipeline_props" = CASE WHEN "_pipeline_props" ? $2 THEN ("_pipeline_props" - $2) || jsonb_build_object($3::text, "_pipeline_props" -> $2) ELSE "_pipeline_props" END
WHERE "_org_id" = $1 AND ("_pipeline_props" ? $2 OR $2 = ANY("_unsourced_props"))`, m.ident), tenant.OrgFrom(ctx), from, to)
	return err
}
