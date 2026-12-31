-- Revert query.export_job format check constraint back to csv and xlsx.
DELETE FROM query.export_job WHERE format = 'parquet';

ALTER TABLE query.export_job
  DROP CONSTRAINT IF EXISTS export_job_format_check;

ALTER TABLE query.export_job
  ADD CONSTRAINT export_job_format_check
  CHECK (format IN ('csv', 'xlsx'));
