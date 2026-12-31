-- A dossier that an automation makes for a recipient is stored like the PDF of a report subscription: bound to that
-- recipient and deleted after its expiry. A snapshot therefore belongs to a subscription or to a dossier job.

ALTER TABLE query.live_report_dossier_job
  DROP CONSTRAINT IF EXISTS live_report_dossier_job_mode_check;
ALTER TABLE query.live_report_dossier_job
  ADD CONSTRAINT live_report_dossier_job_mode_check CHECK (mode IN ('SINGLE_PDF', 'BATCH_ZIP', 'PER_RECIPIENT'));

ALTER TABLE query.live_report_snapshot
  ALTER COLUMN subscription_id DROP NOT NULL;
ALTER TABLE query.live_report_snapshot
  ADD COLUMN IF NOT EXISTS dossier_job_id TEXT REFERENCES query.live_report_dossier_job(id) ON DELETE CASCADE;
ALTER TABLE query.live_report_snapshot
  DROP CONSTRAINT IF EXISTS live_report_snapshot_origin_check;
ALTER TABLE query.live_report_snapshot
  ADD CONSTRAINT live_report_snapshot_origin_check CHECK ((subscription_id IS NULL) <> (dossier_job_id IS NULL));

CREATE INDEX IF NOT EXISTS ix_query_live_report_snap_dossier
  ON query.live_report_snapshot (dossier_job_id) WHERE dossier_job_id IS NOT NULL;

-- A retry of a failed automation run asks for the dossiers of that run, which may exist although the run failed.
ALTER TABLE automate.dead_letter
  ADD COLUMN IF NOT EXISTS run_key TEXT NOT NULL DEFAULT '';
