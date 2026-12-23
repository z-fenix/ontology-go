DROP TABLE IF EXISTS pipeline.backfill_job;
DROP TABLE IF EXISTS pipeline.orchestration_event;

ALTER TABLE oms.materialization_job
  DROP COLUMN IF EXISTS cooldown_seconds,
  DROP COLUMN IF EXISTS cascade_enabled,
  DROP COLUMN IF EXISTS depends_on_datasets;

ALTER TABLE pipeline.definition
  DROP COLUMN IF EXISTS cooldown_seconds,
  DROP COLUMN IF EXISTS cascade_enabled,
  DROP COLUMN IF EXISTS depends_on_datasets;
