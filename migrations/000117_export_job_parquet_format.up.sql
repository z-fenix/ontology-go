-- Extend query.export_job format check constraint to support Apache Parquet exports.
ALTER TABLE query.export_job
  DROP CONSTRAINT IF EXISTS export_job_format_check;

ALTER TABLE query.export_job
  ADD CONSTRAINT export_job_format_check
  CHECK (format IN ('csv', 'xlsx', 'parquet'));
