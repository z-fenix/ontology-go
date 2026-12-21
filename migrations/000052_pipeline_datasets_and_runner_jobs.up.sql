-- Apache Iceberg dataset catalog schema, dataset governance registry (with Markings & RLS),
-- incremental snapshot cursors on pipeline definitions, and async runner job lifecycle fields.

CREATE SCHEMA IF NOT EXISTS iceberg_catalog;

-- 1. Managed Apache Iceberg datasets registered under each tenant/ontology.
CREATE TABLE IF NOT EXISTS pipeline.dataset (
  id                      TEXT PRIMARY KEY,
  org_id                  TEXT NOT NULL DEFAULT 'default',
  ontology                TEXT NOT NULL,
  name                    TEXT NOT NULL,
  display_name            TEXT NOT NULL DEFAULT '',
  description             TEXT NOT NULL DEFAULT '',
  catalog_namespace       TEXT NOT NULL,
  table_name              TEXT NOT NULL,
  warehouse_location      TEXT NOT NULL DEFAULT '',
  default_branch          TEXT NOT NULL DEFAULT 'main',
  markings                TEXT[] NOT NULL DEFAULT '{}'::text[],
  schema_evolution_policy TEXT NOT NULL DEFAULT 'STRICT' CHECK (schema_evolution_policy IN ('STRICT','ADD_COLUMNS')),
  last_snapshot_id        BIGINT NOT NULL DEFAULT 0,
  last_run_id             TEXT NOT NULL DEFAULT '',
  created_by              TEXT NOT NULL DEFAULT '',
  created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, name)
);
CREATE INDEX IF NOT EXISTS ix_pipeline_dataset_org_ont
  ON pipeline.dataset (org_id, ontology, updated_at DESC);

ALTER TABLE pipeline.dataset ENABLE ROW LEVEL SECURITY;
ALTER TABLE pipeline.dataset FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON pipeline.dataset;
CREATE POLICY tenant_isolation ON pipeline.dataset
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));

-- 2. Per-node incremental Iceberg snapshot cursors on pipeline.definition.
ALTER TABLE pipeline.definition
  ADD COLUMN IF NOT EXISTS snapshot_cursors JSONB NOT NULL DEFAULT '{}'::jsonb;

-- 3. Async pipeline-runner execution lifecycle fields & Iceberg commit metadata on pipeline.run.
ALTER TABLE pipeline.run
  ADD COLUMN IF NOT EXISTS runner_id        TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS heartbeat_at     TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS cancel_requested BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS iceberg_commits  JSONB NOT NULL DEFAULT '[]'::jsonb,
  ADD COLUMN IF NOT EXISTS source_cursors   JSONB NOT NULL DEFAULT '{}'::jsonb;

-- Replace original status CHECK constraint so QUEUED and CANCELLED are supported.
DO $$
DECLARE
  c RECORD;
BEGIN
  FOR c IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'pipeline.run'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%status%'
  LOOP
    EXECUTE format('ALTER TABLE pipeline.run DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;
END $$;

ALTER TABLE pipeline.run
  ADD CONSTRAINT pipeline_run_status_check
  CHECK (status IN ('QUEUED','RUNNING','SUCCEEDED','BLOCKED_BY_QUALITY','FAILED','CANCELLED'));

CREATE INDEX IF NOT EXISTS ix_pipeline_run_active_heartbeat
  ON pipeline.run (status, heartbeat_at)
  WHERE status IN ('QUEUED','RUNNING');

-- 4. Grant permissions to onto_tenant_rls role when configured.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON pipeline.dataset TO onto_tenant_rls;
    GRANT USAGE, CREATE ON SCHEMA iceberg_catalog TO onto_tenant_rls;
  END IF;
END $$;
