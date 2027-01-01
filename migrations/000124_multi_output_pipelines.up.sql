-- 000124: Multi-output pipeline execution ledger and streaming file reconciliation staging table.

CREATE SCHEMA IF NOT EXISTS pipeline;
CREATE SCHEMA IF NOT EXISTS indexer;

-- 1. Per-OUTPUT branch execution stats, dataset snapshot IDs, and quality status for multi-output pipeline runs.
CREATE TABLE IF NOT EXISTS pipeline.run_output (
  id               TEXT        PRIMARY KEY,
  org_id           TEXT        NOT NULL DEFAULT 'default',
  run_id           TEXT        NOT NULL REFERENCES pipeline.run(id) ON DELETE CASCADE,
  pipeline_id      TEXT        NOT NULL,
  ontology         TEXT        NOT NULL,
  node_id          TEXT        NOT NULL,
  node_label       TEXT        NOT NULL DEFAULT '',
  target_kind      TEXT        NOT NULL CHECK (target_kind IN ('OBJECT_TYPE', 'ICEBERG_DATASET')),
  target_name      TEXT        NOT NULL,
  dataset_branch   TEXT        NOT NULL DEFAULT '',
  write_mode       TEXT        NOT NULL DEFAULT '',
  snapshot_id      BIGINT      NOT NULL DEFAULT 0,
  input_rows       BIGINT      NOT NULL DEFAULT 0,
  output_rows      BIGINT      NOT NULL DEFAULT 0,
  inserted_rows    BIGINT      NOT NULL DEFAULT 0,
  updated_rows     BIGINT      NOT NULL DEFAULT 0,
  quarantined_rows BIGINT      NOT NULL DEFAULT 0,
  status           TEXT        NOT NULL DEFAULT 'SUCCEEDED' CHECK (status IN ('SUCCEEDED', 'BLOCKED_BY_QUALITY', 'FAILED')),
  error_message    TEXT        NOT NULL DEFAULT '',
  duration_ms      INT         NOT NULL DEFAULT 0,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, run_id, node_id)
);

CREATE INDEX IF NOT EXISTS idx_pipeline_run_output_run
  ON pipeline.run_output (org_id, run_id);

CREATE INDEX IF NOT EXISTS idx_pipeline_run_output_pipe
  ON pipeline.run_output (org_id, ontology, pipeline_id, created_at DESC);

ALTER TABLE pipeline.run_output ENABLE ROW LEVEL SECURITY;
ALTER TABLE pipeline.run_output FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_isolation ON pipeline.run_output;
DROP POLICY IF EXISTS tenant_isolation ON pipeline.run_output;
CREATE POLICY tenant_isolation ON pipeline.run_output
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));

-- 2. Out-of-core per-file streaming reconciliation staging table for incremental_files full syncs.
CREATE TABLE IF NOT EXISTS indexer.file_reconcile_stage (
  org_id   TEXT        NOT NULL DEFAULT 'default',
  ontology TEXT        NOT NULL,
  source   TEXT        NOT NULL,
  epoch    BIGINT      NOT NULL,
  pk       TEXT        NOT NULL,
  row_ts   TIMESTAMPTZ NOT NULL DEFAULT 'epoch'::timestamptz,
  props    JSONB       NOT NULL DEFAULT '{}'::jsonb,
  PRIMARY KEY (org_id, ontology, source, epoch, pk)
);

ALTER TABLE indexer.file_reconcile_stage ENABLE ROW LEVEL SECURITY;
ALTER TABLE indexer.file_reconcile_stage FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_isolation ON indexer.file_reconcile_stage;
DROP POLICY IF EXISTS tenant_isolation ON indexer.file_reconcile_stage;
CREATE POLICY tenant_isolation ON indexer.file_reconcile_stage
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA pipeline, indexer TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON pipeline.run_output, indexer.file_reconcile_stage TO onto_tenant_rls;
  END IF;
END $$;
