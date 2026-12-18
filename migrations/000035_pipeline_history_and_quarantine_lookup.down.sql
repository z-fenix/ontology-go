DROP INDEX IF EXISTS pipeline.ix_pipeline_quarantine_open_payload;

-- The earlier schema has no source for pipeline writes; DATASOURCE is the closest it knows.
ALTER TABLE obj_history.object_snapshot NO FORCE ROW LEVEL SECURITY;
UPDATE obj_history.object_snapshot SET source = 'DATASOURCE' WHERE source = 'PIPELINE';
ALTER TABLE obj_history.object_snapshot FORCE ROW LEVEL SECURITY;

ALTER TABLE obj_history.object_snapshot DROP CONSTRAINT IF EXISTS object_snapshot_source_check;
ALTER TABLE obj_history.object_snapshot ADD CONSTRAINT object_snapshot_source_check
  CHECK (source IN ('ACTION','DATASOURCE','SCENARIO_COMMIT','MIGRATION'));
