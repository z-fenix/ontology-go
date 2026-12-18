-- Multi-source declarative Pipeline Builder DAG definitions, execution telemetry runs,
-- and Data Quality Expectations quarantine dead-letter rows.
-- All tables enforce multi-tenant PostgreSQL Row-Level Security (RLS).

CREATE SCHEMA IF NOT EXISTS pipeline;

-- 1. Multi-source DAG Pipeline definitions.
CREATE TABLE IF NOT EXISTS pipeline.definition (
  id                 TEXT PRIMARY KEY,
  org_id             TEXT NOT NULL DEFAULT 'default',
  ontology           TEXT NOT NULL,
  api_name           TEXT NOT NULL,
  display_name       TEXT NOT NULL DEFAULT '',
  description        TEXT NOT NULL DEFAULT '',
  target_object_type TEXT NOT NULL DEFAULT '',
  nodes              JSONB NOT NULL DEFAULT '[]'::jsonb,
  edges              JSONB NOT NULL DEFAULT '[]'::jsonb,
  schedule_cron      TEXT NOT NULL DEFAULT '',
  watermark_column   TEXT NOT NULL DEFAULT '',
  watermark_value    TEXT NOT NULL DEFAULT '',
  status             TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE','PAUSED','DRAFT')),
  created_by         TEXT NOT NULL DEFAULT '',
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, api_name)
);
CREATE INDEX IF NOT EXISTS ix_pipeline_definition_org_ont
  ON pipeline.definition (org_id, ontology, updated_at DESC);

-- 2. Pipeline preview & materialization execution telemetry.
CREATE TABLE IF NOT EXISTS pipeline.run (
  id                 TEXT PRIMARY KEY,
  org_id             TEXT NOT NULL DEFAULT 'default',
  pipeline_id        TEXT NOT NULL REFERENCES pipeline.definition(id) ON DELETE CASCADE,
  ontology           TEXT NOT NULL,
  pipeline_name      TEXT NOT NULL,
  mode               TEXT NOT NULL DEFAULT 'RUN' CHECK (mode IN ('PREVIEW','RUN','REPLAY')),
  status             TEXT NOT NULL DEFAULT 'SUCCEEDED' CHECK (status IN ('RUNNING','SUCCEEDED','BLOCKED_BY_QUALITY','FAILED')),
  target_object_type TEXT NOT NULL DEFAULT '',
  input_rows         INT NOT NULL DEFAULT 0,
  output_rows        INT NOT NULL DEFAULT 0,
  inserted_rows      INT NOT NULL DEFAULT 0,
  updated_rows       INT NOT NULL DEFAULT 0,
  warning_rows       INT NOT NULL DEFAULT 0,
  quarantined_rows   INT NOT NULL DEFAULT 0,
  compiled_sql       TEXT NOT NULL DEFAULT '',
  node_metrics       JSONB NOT NULL DEFAULT '[]'::jsonb,
  quality_report     JSONB NOT NULL DEFAULT '{}'::jsonb,
  watermark_before   TEXT NOT NULL DEFAULT '',
  watermark_after    TEXT NOT NULL DEFAULT '',
  error_message      TEXT NOT NULL DEFAULT '',
  triggered_by       TEXT NOT NULL DEFAULT '',
  duration_ms        INT NOT NULL DEFAULT 0,
  started_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  finished_at        TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS ix_pipeline_run_org_pipe
  ON pipeline.run (org_id, pipeline_id, started_at DESC);
CREATE INDEX IF NOT EXISTS ix_pipeline_run_org_ont
  ON pipeline.run (org_id, ontology, started_at DESC);

-- 3. Data Quality Expectations quarantine dead-letter rows for dirty records.
CREATE TABLE IF NOT EXISTS pipeline.quarantine_row (
  id                 TEXT PRIMARY KEY,
  org_id             TEXT NOT NULL DEFAULT 'default',
  pipeline_id        TEXT NOT NULL REFERENCES pipeline.definition(id) ON DELETE CASCADE,
  run_id             TEXT NOT NULL,
  ontology           TEXT NOT NULL,
  pipeline_name      TEXT NOT NULL,
  target_object_type TEXT NOT NULL DEFAULT '',
  node_id            TEXT NOT NULL,
  rule_name          TEXT NOT NULL,
  severity           TEXT NOT NULL DEFAULT 'QUARANTINE' CHECK (severity IN ('WARN','QUARANTINE','FAIL')),
  row_pk             TEXT NOT NULL DEFAULT '',
  row_payload        JSONB NOT NULL DEFAULT '{}'::jsonb,
  failure_reason     TEXT NOT NULL,
  status             TEXT NOT NULL DEFAULT 'QUARANTINED' CHECK (status IN ('QUARANTINED','REPLAYED','DISCARDED')),
  replayed_by        TEXT NOT NULL DEFAULT '',
  replayed_at        TIMESTAMPTZ,
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_pipeline_quarantine_org_ont_status
  ON pipeline.quarantine_row (org_id, ontology, status, created_at DESC);
CREATE INDEX IF NOT EXISTS ix_pipeline_quarantine_pipe
  ON pipeline.quarantine_row (org_id, pipeline_id, created_at DESC);

-- 4. Enable & force PostgreSQL Row-Level Security on all pipeline tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'pipeline.definition',
    'pipeline.run',
    'pipeline.quarantine_row'
  ];
BEGIN
  FOREACH tbl IN ARRAY rls_tables LOOP
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %s', tbl);
    EXECUTE format(
      'CREATE POLICY tenant_isolation ON %s USING (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default'')) WITH CHECK (org_id = COALESCE(NULLIF(current_setting(''app.current_org_id'', true), ''''), ''default''))',
      tbl
    );
  END LOOP;
END $$;

-- 5. Grant privileges to the non-superuser RLS verification role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA pipeline TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA pipeline TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA pipeline TO onto_tenant_rls;
  END IF;
END $$;
