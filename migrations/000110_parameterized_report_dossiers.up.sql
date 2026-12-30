-- Parameterized live report dossier templates and watermarked dossier generation ledger.

ALTER TABLE query.live_report
  ADD COLUMN IF NOT EXISTS parameters_json JSONB NOT NULL DEFAULT '[]'::jsonb;

ALTER TABLE query.live_report_subscription
  ADD COLUMN IF NOT EXISTS parameters_json JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE IF NOT EXISTS query.live_report_dossier_job (
  id               TEXT        PRIMARY KEY,
  org_id           TEXT        NOT NULL DEFAULT 'default',
  ontology         TEXT        NOT NULL,
  report_id        TEXT        NOT NULL REFERENCES query.live_report(id) ON DELETE CASCADE,
  mode             TEXT        NOT NULL CHECK (mode IN ('SINGLE_PDF', 'BATCH_ZIP')),
  target_type      TEXT        NOT NULL DEFAULT '',
  object_count     INTEGER     NOT NULL DEFAULT 0,
  redacted_columns TEXT[]      NOT NULL DEFAULT ARRAY[]::text[],
  markings_seen    TEXT[]      NOT NULL DEFAULT ARRAY[]::text[],
  watermark_digest TEXT        NOT NULL DEFAULT '',
  justification    TEXT        NOT NULL DEFAULT '',
  status           TEXT        NOT NULL DEFAULT 'COMPLETED'
                   CHECK (status IN ('COMPLETED', 'FAILED')),
  requested_by     TEXT        NOT NULL,
  error_message    TEXT        NOT NULL DEFAULT '',
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_query_live_report_dossier_job_report
  ON query.live_report_dossier_job (org_id, ontology, report_id, created_at DESC);

ALTER TABLE query.live_report_dossier_job ENABLE ROW LEVEL SECURITY;
ALTER TABLE query.live_report_dossier_job FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON query.live_report_dossier_job;
CREATE POLICY tenant_isolation ON query.live_report_dossier_job
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA query TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON query.live_report_dossier_job TO onto_tenant_rls;
  END IF;
END $$;
