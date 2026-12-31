DROP TABLE IF EXISTS edits.workshop_action_cart;

DROP INDEX IF EXISTS edits.idx_side_effect_run_batch;

UPDATE edits.side_effect_run SET status = 'FAILED' WHERE status = 'COMPENSATED';
ALTER TABLE edits.side_effect_run DROP CONSTRAINT IF EXISTS side_effect_run_status_check;
ALTER TABLE edits.side_effect_run ADD CONSTRAINT side_effect_run_status_check
  CHECK (status IN ('PENDING', 'SUCCEEDED', 'FAILED'));

ALTER TABLE edits.side_effect_run
  DROP COLUMN IF EXISTS touched_objects,
  DROP COLUMN IF EXISTS compensate_request,
  DROP COLUMN IF EXISTS compensation_status,
  DROP COLUMN IF EXISTS batch_step_index,
  DROP COLUMN IF EXISTS batch_id;

UPDATE edits.object_writeback_status SET status = 'FAILED_DLQ' WHERE status IN ('COMPENSATED', 'FAILED');
ALTER TABLE edits.object_writeback_status DROP CONSTRAINT IF EXISTS object_writeback_status_status_check;
ALTER TABLE edits.object_writeback_status ADD CONSTRAINT object_writeback_status_status_check
  CHECK (status IN ('PENDING', 'SYNCED', 'RETRYING', 'FAILED_DLQ', 'DISCARDED'));

ALTER TABLE edits.action_job
  DROP COLUMN IF EXISTS scenario_id,
  DROP COLUMN IF EXISTS source_format,
  DROP COLUMN IF EXISTS import_filename;
