-- Persistent asynchronous bulk action jobs and external writeback drift reconciliation reports.
-- Both tables enforce PostgreSQL 19 row-level security (ENABLE + FORCE) scoped by app.current_org_id.

CREATE TABLE IF NOT EXISTS edits.action_job (
  id               TEXT        PRIMARY KEY,
  org_id           TEXT        NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
  ontology         TEXT        NOT NULL,
  branch           TEXT        NOT NULL DEFAULT 'main',
  action_type      TEXT        NOT NULL,
  actor_id         TEXT        NOT NULL,
  actor_snapshot   JSONB       NOT NULL DEFAULT '{}'::jsonb,
  mode             TEXT        NOT NULL DEFAULT 'CHUNKED' CHECK (mode IN ('CHUNKED', 'ATOMIC')),
  chunk_size       INTEGER     NOT NULL DEFAULT 100 CHECK (chunk_size >= 1 AND chunk_size <= 10000),
  status           TEXT        NOT NULL DEFAULT 'QUEUED' CHECK (status IN ('QUEUED', 'RUNNING', 'SUCCEEDED', 'PARTIAL_FAILED', 'FAILED', 'CANCELLED')),
  total_items      INTEGER     NOT NULL DEFAULT 0,
  processed_items  INTEGER     NOT NULL DEFAULT 0,
  succeeded_items  INTEGER     NOT NULL DEFAULT 0,
  failed_items     INTEGER     NOT NULL DEFAULT 0,
  payload          JSONB       NOT NULL DEFAULT '{}'::jsonb,
  action_rids      JSONB       NOT NULL DEFAULT '[]'::jsonb,
  errors_csv       TEXT        NOT NULL DEFAULT '',
  error_summary    TEXT        NOT NULL DEFAULT '',
  notification_id  TEXT        NOT NULL DEFAULT '',
  cancel_requested BOOLEAN     NOT NULL DEFAULT FALSE,
  started_at       TIMESTAMPTZ,
  finished_at      TIMESTAMPTZ,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_action_job_org_ont_created
  ON edits.action_job (org_id, ontology, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_action_job_org_status_created
  ON edits.action_job (org_id, status, created_at ASC);

ALTER TABLE edits.action_job ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.action_job FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.action_job;
CREATE POLICY tenant_isolation ON edits.action_job
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

CREATE TABLE IF NOT EXISTS edits.writeback_drift_report (
  id                     TEXT        PRIMARY KEY,
  org_id                 TEXT        NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
  ontology               TEXT        NOT NULL,
  sink_name              TEXT        NOT NULL,
  object_type            TEXT        NOT NULL,
  checked_count          INTEGER     NOT NULL DEFAULT 0,
  matched_count          INTEGER     NOT NULL DEFAULT 0,
  drifted_count          INTEGER     NOT NULL DEFAULT 0,
  missing_external_count INTEGER     NOT NULL DEFAULT 0,
  status                 TEXT        NOT NULL DEFAULT 'CLEAN' CHECK (status IN ('CLEAN', 'DRIFT_DETECTED', 'ERROR')),
  drifts                 JSONB       NOT NULL DEFAULT '[]'::jsonb,
  error_message          TEXT        NOT NULL DEFAULT '',
  triggered_by           TEXT        NOT NULL DEFAULT '',
  created_at             TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_writeback_drift_report_lookup
  ON edits.writeback_drift_report (org_id, ontology, sink_name, created_at DESC);

ALTER TABLE edits.writeback_drift_report ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.writeback_drift_report FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.writeback_drift_report;
CREATE POLICY tenant_isolation ON edits.writeback_drift_report
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE edits.side_effect_run DROP CONSTRAINT IF EXISTS side_effect_run_mode_check;
ALTER TABLE edits.side_effect_run ADD CONSTRAINT side_effect_run_mode_check
  CHECK (mode IN ('WRITEBACK', 'SIDE_EFFECT', 'COMPENSATE', 'PRE_COMMIT'));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA edits TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON edits.action_job TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON edits.writeback_drift_report TO onto_tenant_rls;
  END IF;
END $$;
