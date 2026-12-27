-- Batched online migration backfill jobs for large object tables (>10,000 rows) with strict
-- PostgreSQL 19 RLS and onto_tenant_rls role grants.

CREATE SCHEMA IF NOT EXISTS oms;

CREATE TABLE IF NOT EXISTS oms.migration_backfill_job (
  id                  TEXT        PRIMARY KEY,
  org_id              TEXT        NOT NULL DEFAULT 'default',
  ontology            TEXT        NOT NULL,
  ontology_version    BIGINT      NOT NULL,
  migration_key       TEXT        NOT NULL,
  object_type         TEXT        NOT NULL,
  property            TEXT        NOT NULL,
  mode                TEXT        NOT NULL CHECK (mode IN ('TRANSFORM_EXPR', 'DEFAULT_VALUE')),
  expr                TEXT        NOT NULL DEFAULT '',
  default_value       JSONB,
  status              TEXT        NOT NULL CHECK (status IN ('PENDING', 'RUNNING', 'SUCCEEDED', 'FAILED')),
  total_estimated     BIGINT      NOT NULL DEFAULT 0,
  processed_rows      BIGINT      NOT NULL DEFAULT 0,
  skipped_edited_rows BIGINT      NOT NULL DEFAULT 0,
  last_pk             TEXT        NOT NULL DEFAULT '',
  last_error          TEXT        NOT NULL DEFAULT '',
  created_by          TEXT        NOT NULL DEFAULT '',
  started_at          TIMESTAMPTZ,
  finished_at         TIMESTAMPTZ,
  created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, migration_key)
);

CREATE INDEX IF NOT EXISTS ix_oms_migration_backfill_job_claim
  ON oms.migration_backfill_job (status, updated_at ASC);

CREATE INDEX IF NOT EXISTS ix_oms_migration_backfill_job_list
  ON oms.migration_backfill_job (org_id, ontology, created_at DESC);

ALTER TABLE oms.migration_backfill_job ENABLE ROW LEVEL SECURITY;
ALTER TABLE oms.migration_backfill_job FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON oms.migration_backfill_job;
CREATE POLICY tenant_isolation ON oms.migration_backfill_job
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA oms TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON oms.migration_backfill_job TO onto_tenant_rls;
  END IF;
END $$;
