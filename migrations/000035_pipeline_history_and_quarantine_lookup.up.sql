-- Pipeline runs record object history under their own source, and find records that are already quarantined.

ALTER TABLE obj_history.object_snapshot DROP CONSTRAINT IF EXISTS object_snapshot_source_check;
ALTER TABLE obj_history.object_snapshot ADD CONSTRAINT object_snapshot_source_check
  CHECK (source IN ('ACTION','DATASOURCE','SCENARIO_COMMIT','MIGRATION','PIPELINE'));

CREATE INDEX IF NOT EXISTS ix_pipeline_quarantine_open_payload
  ON pipeline.quarantine_row (org_id, pipeline_id, md5(row_payload::text)) WHERE status = 'QUARANTINED';
