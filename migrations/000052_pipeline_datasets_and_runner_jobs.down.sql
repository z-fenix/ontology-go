-- Rollback pipeline datasets registry and async runner lifecycle columns.

DROP INDEX IF EXISTS pipeline.ix_pipeline_run_active_heartbeat;

ALTER TABLE pipeline.run DROP CONSTRAINT IF EXISTS pipeline_run_status_check;
UPDATE pipeline.run SET status = 'FAILED' WHERE status IN ('QUEUED','CANCELLED');
ALTER TABLE pipeline.run
  ADD CONSTRAINT run_status_check
  CHECK (status IN ('RUNNING','SUCCEEDED','BLOCKED_BY_QUALITY','FAILED'));

ALTER TABLE pipeline.run
  DROP COLUMN IF EXISTS source_cursors,
  DROP COLUMN IF EXISTS iceberg_commits,
  DROP COLUMN IF EXISTS cancel_requested,
  DROP COLUMN IF EXISTS heartbeat_at,
  DROP COLUMN IF EXISTS runner_id;

ALTER TABLE pipeline.definition
  DROP COLUMN IF EXISTS snapshot_cursors;

DROP TABLE IF EXISTS pipeline.dataset;
DROP SCHEMA IF EXISTS iceberg_catalog CASCADE;
