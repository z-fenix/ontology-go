-- Dossiers of automations cannot be kept without their column. Their PDFs stay in object storage under reports/.
-- The rows of all organizations have to go, so the owner is exempt from row security for the moment.

DROP INDEX IF EXISTS query.ix_query_live_report_snap_dossier;
ALTER TABLE query.live_report_snapshot
  DROP CONSTRAINT IF EXISTS live_report_snapshot_origin_check;
ALTER TABLE query.live_report_snapshot NO FORCE ROW LEVEL SECURITY;
DELETE FROM query.live_report_snapshot WHERE subscription_id IS NULL;
ALTER TABLE query.live_report_snapshot FORCE ROW LEVEL SECURITY;
ALTER TABLE query.live_report_snapshot
  DROP COLUMN IF EXISTS dossier_job_id;
ALTER TABLE query.live_report_snapshot
  ALTER COLUMN subscription_id SET NOT NULL;

ALTER TABLE query.live_report_dossier_job NO FORCE ROW LEVEL SECURITY;
DELETE FROM query.live_report_dossier_job WHERE mode = 'PER_RECIPIENT';
ALTER TABLE query.live_report_dossier_job FORCE ROW LEVEL SECURITY;
ALTER TABLE query.live_report_dossier_job
  DROP CONSTRAINT IF EXISTS live_report_dossier_job_mode_check;
ALTER TABLE query.live_report_dossier_job
  ADD CONSTRAINT live_report_dossier_job_mode_check CHECK (mode IN ('SINGLE_PDF', 'BATCH_ZIP'));

ALTER TABLE automate.dead_letter
  DROP COLUMN IF EXISTS run_key;
