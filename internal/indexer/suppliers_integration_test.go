//go:build integration

package indexer

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/spec"
)

// suppliers is a Part type whose datasource has no remaining_life_hours, which a pipeline computes.
type suppliers struct {
	ctx  context.Context
	pool *pgxpool.Pool
	ont  *spec.CompiledOntology
	ix   *Indexer
	exec *pipeline.Executor
}

func setupSuppliers(t *testing.T) *suppliers {
	ctx, pool, ont, ix := setup(t)
	s := &suppliers{ctx, pool, ont, ix, pipeline.NewExecutor(pool, pipeline.NewPGStore(pool))}
	clean := func() {
		exec(t, pool, `TRUNCATE pipeline.definition, pipeline.run, pipeline.quarantine_row CASCADE`)
		exec(t, pool, `DELETE FROM edits.outbox WHERE aggregate = 'Part'`)
	}
	clean()
	t.Cleanup(clean)
	exec(t, pool, `ALTER TABLE public.parts DROP COLUMN remaining_life_hours`)
	exec(t, pool, `CREATE SCHEMA IF NOT EXISTS staging`)
	exec(t, pool, `DROP TABLE IF EXISTS staging.life`)
	exec(t, pool, `CREATE TABLE staging.life (sn text, info text, hours double precision)`)
	return s
}

func (s *suppliers) pipeline(t *testing.T) string {
	t.Helper()
	def, err := s.exec.Save(s.ctx, s.ont, pipeline.PipelineDefinition{Ontology: s.ont.APIName, APIName: "life", TargetObjectType: "Part",
		Nodes: []pipeline.PipelineNode{
			{ID: "src", Kind: pipeline.NodeSource, Config: pipeline.NodeConfig{SourceKind: "PG_TABLE", TableName: "staging.life"}},
			{ID: "out", Kind: pipeline.NodeOutput, Config: pipeline.NodeConfig{TargetObjectType: "Part", PKField: "sn",
				ColumnMapping: map[string]string{"sn": "partSerialNumber", "info": "description", "hours": "remainingLifeHours"}}},
		},
		Edges: []pipeline.PipelineEdge{{ID: "e", Source: "src", Target: "out"}}})
	if err != nil {
		t.Fatal(err)
	}
	return def.ID
}

func (s *suppliers) run(t *testing.T, id string) *pipeline.PipelineRun {
	t.Helper()
	def, err := s.exec.Store.GetDefinition(s.ctx, s.ont.APIName, id)
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.exec.Run(s.ctx, s.ont, def, "alice")
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func (s *suppliers) sync(t *testing.T) Result {
	t.Helper()
	res, err := s.ix.SyncObjectType(s.ctx, s.ont, "Part", true)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// part shows a live object as "number|description|hours", or "" when there is none.
func (s *suppliers) part(t *testing.T, pk string) string {
	t.Helper()
	o := get(t, s.ix, s.ont, "Part", pk)
	if o == nil || o.Deleted {
		return ""
	}
	return fmt.Sprintf("%v|%v|%v", o.Props["partNumber"], o.Props["description"], o.Props["remainingLifeHours"])
}

func (s *suppliers) want(t *testing.T, when, pk, want string) {
	t.Helper()
	if got := s.part(t, pk); got != want {
		t.Fatalf("%s: %s = %q, want %q", when, pk, got, want)
	}
}

func TestDatasourceAndPipelineSupplyOneObject(t *testing.T) {
	s := setupSuppliers(t)
	exec(t, s.pool, `INSERT INTO public.parts VALUES ('P-1', 'PN-1', 'pump'), ('P-2', 'PN-2', 'valve')`)
	if _, err := s.ix.SyncObjectType(s.ctx, s.ont, "Part", true); err == nil || !strings.Contains(err.Error(), "remaining_life_hours") {
		t.Fatalf("a column that nobody supplies: %v, want an error", err)
	}

	id := s.pipeline(t)
	exec(t, s.pool, `INSERT INTO staging.life VALUES ('P-1', 'pump, computed', 120), ('P-3', 'hose, computed', 30)`)
	if res := s.sync(t); res.Stats.Inserted != 2 {
		t.Fatalf("sync = %+v, want 2 inserted", res)
	}
	s.run(t, id)
	s.want(t, "each supplies its own properties", "P-1", "PN-1|pump|120")
	s.want(t, "only the pipeline supplies it", "P-3", "<nil>|hose, computed|30")

	// Neither overwrites the other, however often they run.
	version := get(t, s.ix, s.ont, "Part", "P-1").Version
	for range 2 {
		if res := s.sync(t); res.Stats.Updated != 0 || res.Stats.Deleted != 0 {
			t.Fatalf("a sync without changes: %+v", res)
		}
		if run := s.run(t, id); run.UpdatedRows != 0 || run.InsertedRows != 0 {
			t.Fatalf("a run without changes: inserted %d, updated %d", run.InsertedRows, run.UpdatedRows)
		}
	}
	if v := get(t, s.ix, s.ont, "Part", "P-1").Version; v != version {
		t.Errorf("the version went from %d to %d without a change", version, v)
	}
	exec(t, s.pool, `UPDATE public.parts SET description = 'fuel pump' WHERE part_sn = 'P-1'`)
	exec(t, s.pool, `UPDATE staging.life SET info = 'ignored', hours = 110 WHERE sn = 'P-1'`)
	s.sync(t)
	s.run(t, id)
	s.want(t, "after both changed", "P-1", "PN-1|fuel pump|110")

	// The object stays with the values of the pipeline when the datasource drops it.
	exec(t, s.pool, `DELETE FROM edits.outbox WHERE aggregate = 'Part'`)
	exec(t, s.pool, `DELETE FROM public.parts`)
	if res := s.sync(t); res.Stats.Deleted != 1 {
		t.Fatalf("sync = %+v, want P-2 deleted only", res)
	}
	s.want(t, "dropped by the datasource", "P-1", "<nil>|ignored|110")
	s.want(t, "supplied by the datasource only", "P-2", "")
	s.want(t, "supplied by the pipeline only", "P-3", "<nil>|hose, computed|30")
	var events string
	if err := s.pool.QueryRow(s.ctx, `SELECT string_agg(aggregate_id || ' ' || (payload->>'op'), ',' ORDER BY aggregate_id)
FROM edits.outbox WHERE aggregate = 'Part'`).Scan(&events); err != nil || events != "P-1 MODIFY,P-2 DELETE" {
		t.Errorf("events = %q, %v", events, err)
	}

	exec(t, s.pool, `INSERT INTO public.parts VALUES ('P-1', 'PN-9', 'new pump')`)
	s.sync(t)
	s.want(t, "supplied by both again", "P-1", "PN-9|new pump|110")

	// Without the pipeline, the datasource alone decides.
	if err := s.exec.Delete(s.ctx, s.ont, s.ont.APIName, id); err != nil {
		t.Fatal(err)
	}
	s.want(t, "after the pipeline was deleted", "P-1", "PN-9|new pump|110")
	exec(t, s.pool, `ALTER TABLE public.parts ADD COLUMN remaining_life_hours double precision`)
	exec(t, s.pool, `DELETE FROM public.parts`)
	s.sync(t)
	s.want(t, "dropped after the pipeline was deleted", "P-1", "")
	s.want(t, "never supplied by the datasource", "P-3", "<nil>|hose, computed|30")
}

func TestUserEditsOutliveEitherSupplier(t *testing.T) {
	s := setupSuppliers(t)
	id := s.pipeline(t)
	exec(t, s.pool, `INSERT INTO public.parts VALUES ('P-1', 'PN-1', 'pump'), ('P-2', 'PN-2', 'valve')`)
	exec(t, s.pool, `INSERT INTO staging.life VALUES ('P-1', 'computed', 120), ('P-2', 'computed', 60)`)
	s.sync(t)
	s.run(t, id)
	userEdit(t, s.pool, s.ix, s.ont, objstore.Edit{Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "Part", PK: "P-1"},
		Changes: map[string]any{"partNumber": "PN-USER", "remainingLifeHours": 7.5}})
	userEdit(t, s.pool, s.ix, s.ont, objstore.Edit{Op: objstore.OpDelete, Ref: objstore.ObjectRef{Type: "Part", PK: "P-2"}})
	exec(t, s.pool, `UPDATE staging.life SET hours = 100`)
	s.sync(t)
	s.run(t, id)
	s.want(t, "edited", "P-1", "PN-USER|pump|7.5")
	exec(t, s.pool, `DELETE FROM public.parts`)
	s.sync(t)
	s.want(t, "edited and dropped by the datasource", "P-1", "PN-USER|computed|7.5")
	s.want(t, "deleted by a user", "P-2", "")

	// Dropping all edits brings back what is supplied, and keeps the object.
	if _, err := objstore.DropAllEdits(s.ctx, s.pool, s.ont, "Part"); err != nil {
		t.Fatal(err)
	}
	s.want(t, "edits dropped", "P-1", "<nil>|computed|100")
}

// A pipeline can bring back an object that the datasource dropped before the pipeline supplied it.
func TestPipelineRevivesADroppedObject(t *testing.T) {
	s := setupSuppliers(t)
	id := s.pipeline(t)
	exec(t, s.pool, `INSERT INTO public.parts VALUES ('P-1', 'PN-1', 'pump')`)
	s.sync(t)
	exec(t, s.pool, `DELETE FROM public.parts`)
	s.sync(t)
	s.want(t, "dropped", "P-1", "")
	exec(t, s.pool, `INSERT INTO staging.life VALUES ('P-1', 'computed', 120), ('P-1', 'computed later', 130)`)
	s.run(t, id)
	s.want(t, "revived", "P-1", "<nil>|computed later|130")
	s.sync(t)
	s.want(t, "after the next sync", "P-1", "<nil>|computed later|130")
}

func TestRenamedPropertyStaysSupplied(t *testing.T) {
	s := setupSuppliers(t)
	id := s.pipeline(t)
	exec(t, s.pool, `INSERT INTO public.parts VALUES ('P-1', 'PN-1', 'pump')`)
	exec(t, s.pool, `INSERT INTO staging.life VALUES ('P-1', 'computed', 120)`)
	s.sync(t)
	s.run(t, id)
	// As if the property had been called otherwise when the pipeline ran.
	exec(t, s.pool, `UPDATE obj.mro__part SET "_unsourced_props" = '{lifeLeft}', "_pipeline_props" = jsonb_build_object('lifeLeft', 120, 'description', 'computed')`)
	if _, err := objstore.RenameEditedProperty(s.ctx, s.pool, s.ont, "Part", "lifeLeft", "remainingLifeHours"); err != nil {
		t.Fatal(err)
	}
	exec(t, s.pool, `UPDATE staging.life SET hours = 90`)
	s.run(t, id)
	s.want(t, "renamed", "P-1", "PN-1|pump|90")
	exec(t, s.pool, `DELETE FROM public.parts`)
	s.sync(t)
	s.want(t, "renamed and dropped by the datasource", "P-1", "<nil>|computed|90")
}
