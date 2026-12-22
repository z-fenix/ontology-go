-- Revert data synchronization reliability and Automate retry policy schema changes.

DROP INDEX IF EXISTS automate.ix_automate_dead_letter_retry_due;

UPDATE automate.dead_letter SET status = 'PENDING' WHERE status = 'RETRYING';

ALTER TABLE automate.dead_letter
  DROP CONSTRAINT IF EXISTS ck_automate_dead_letter_status;

ALTER TABLE automate.dead_letter
  ADD CONSTRAINT dead_letter_status_check
  CHECK (status IN ('PENDING', 'REPLAYED', 'DISCARDED'));

ALTER TABLE automate.dead_letter
  DROP COLUMN IF EXISTS retryable,
  DROP COLUMN IF EXISTS last_error_code,
  DROP COLUMN IF EXISTS next_retry_at,
  DROP COLUMN IF EXISTS max_attempts;

UPDATE oms.sync_run SET mode = 'INCREMENTAL' WHERE mode = 'LOGICAL_REPLICATION';

ALTER TABLE oms.sync_run
  DROP CONSTRAINT IF EXISTS ck_oms_sync_run_mode;

ALTER TABLE oms.sync_run
  ADD CONSTRAINT sync_run_mode_check
  CHECK (mode IN ('FULL', 'INCREMENTAL', 'TRANSFORM'));

DROP TABLE IF EXISTS indexer.sync_epoch_pk;

ALTER TABLE indexer.sync_state
  DROP COLUMN IF EXISTS cdc_slot,
  DROP COLUMN IF EXISTS cdc_lsn,
  DROP COLUMN IF EXISTS full_sync_max_pk,
  DROP COLUMN IF EXISTS full_sync_max_ts,
  DROP COLUMN IF EXISTS full_sync_seen,
  DROP COLUMN IF EXISTS full_sync_started_at,
  DROP COLUMN IF EXISTS full_sync_after_pk,
  DROP COLUMN IF EXISTS full_sync_epoch;
