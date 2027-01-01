-- Revert resumable vector backfill table, async streaming export columns, and asOf keyset index.

DROP INDEX IF EXISTS obj_history.ix_obj_history_snapshot_asof_keyset;
DROP INDEX IF EXISTS query.ix_query_export_job_s3_key;

DELETE FROM query.export_job WHERE status IN ('RUNNING', 'FAILED') OR mode = 'async_stream';

ALTER TABLE query.export_job
  DROP CONSTRAINT IF EXISTS export_job_status_check,
  DROP CONSTRAINT IF EXISTS export_job_mode_check;

ALTER TABLE query.export_job
  ADD CONSTRAINT export_job_status_check
    CHECK (status IN ('PENDING_APPROVAL', 'APPROVED', 'COMPLETED', 'REJECTED'));

ALTER TABLE query.export_job
  DROP COLUMN IF EXISTS error_summary,
  DROP COLUMN IF EXISTS byte_size,
  DROP COLUMN IF EXISTS s3_key,
  DROP COLUMN IF EXISTS last_cursor,
  DROP COLUMN IF EXISTS total_estimated,
  DROP COLUMN IF EXISTS processed_rows,
  DROP COLUMN IF EXISTS mode;

DROP INDEX IF EXISTS oms.ix_oms_vector_backfill_job_list;
DROP INDEX IF EXISTS oms.ix_oms_vector_backfill_job_claim;
DROP TABLE IF EXISTS oms.vector_backfill_job;
