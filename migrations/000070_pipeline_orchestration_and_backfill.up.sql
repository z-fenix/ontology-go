-- Event-driven dataset cascade orchestration and controlled topological backfill jobs
-- (strict PostgreSQL 19 tenant RLS enforced and granted to onto_tenant_rls).

-- 1. Extend pipeline.definition and oms.materialization_job with dataset dependency orchestration metadata.
ALTER TABLE pipeline.definition
  ADD COLUMN IF NOT EXISTS depends_on_datasets JSONB   NOT NULL DEFAULT '[]'::jsonb,
  ADD COLUMN IF NOT EXISTS cascade_enabled     BOOLEAN NOT NULL DEFAULT true,
  ADD COLUMN IF NOT EXISTS cooldown_seconds    INT     NOT NULL DEFAULT 0;

ALTER TABLE oms.materialization_job
  ADD COLUMN IF NOT EXISTS depends_on_datasets JSONB   NOT NULL DEFAULT '[]'::jsonb,
  ADD COLUMN IF NOT EXISTS cascade_enabled     BOOLEAN NOT NULL DEFAULT true,
  ADD COLUMN IF NOT EXISTS cooldown_seconds    INT     NOT NULL DEFAULT 0;

-- 2. Idempotent dataset cascade orchestration event ledger.
--    Unique key (org_id, upstream_dataset, upstream_snapshot_id, target_kind, target_id)
--    guarantees exactly-once enqueueing per upstream Iceberg snapshot commit.
CREATE TABLE IF NOT EXISTS pipeline.orchestration_event (
  id                   TEXT        PRIMARY KEY,
  org_id               TEXT        NOT NULL DEFAULT 'default',
  ontology             TEXT        NOT NULL,
  upstream_dataset     TEXT        NOT NULL,
  upstream_snapshot_id BIGINT      NOT NULL,
  target_kind          TEXT        NOT NULL CHECK (target_kind IN ('PIPELINE', 'MATERIALIZATION')),
  target_id            TEXT        NOT NULL,
  target_name          TEXT        NOT NULL DEFAULT '',
  cascade_depth        INT         NOT NULL DEFAULT 0 CHECK (cascade_depth >= 0),
  status               TEXT        NOT NULL DEFAULT 'PENDING'
                       CHECK (status IN ('PENDING', 'DISPATCHED', 'SKIPPED_COOLDOWN', 'SKIPPED_MAX_DEPTH', 'FAILED')),
  triggered_run_id     TEXT        NOT NULL DEFAULT '',
  reason               TEXT        NOT NULL DEFAULT '',
  created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  processed_at         TIMESTAMPTZ,
  CONSTRAINT uq_pipeline_orchestration_event_idemp
    UNIQUE (org_id, upstream_dataset, upstream_snapshot_id, target_kind, target_id)
);

CREATE INDEX IF NOT EXISTS ix_pipeline_orchestration_event_pending
  ON pipeline.orchestration_event (org_id, ontology, status, created_at ASC);

CREATE INDEX IF NOT EXISTS ix_pipeline_orchestration_event_target_recent
  ON pipeline.orchestration_event (org_id, ontology, target_kind, target_id, processed_at DESC);

-- 3. Controlled topological backfill job table.
CREATE TABLE IF NOT EXISTS pipeline.backfill_job (
  id                 TEXT        PRIMARY KEY,
  org_id             TEXT        NOT NULL DEFAULT 'default',
  ontology           TEXT        NOT NULL,
  root_dataset       TEXT        NOT NULL DEFAULT '',
  target_pipeline_id TEXT        NOT NULL DEFAULT '',
  from_snapshot_id   BIGINT      NOT NULL DEFAULT 0,
  to_snapshot_id     BIGINT      NOT NULL DEFAULT 0,
  from_time          TIMESTAMPTZ,
  to_time            TIMESTAMPTZ,
  plan_nodes         JSONB       NOT NULL DEFAULT '[]'::jsonb,
  completed_nodes    JSONB       NOT NULL DEFAULT '[]'::jsonb,
  failed_node        TEXT        NOT NULL DEFAULT '',
  status             TEXT        NOT NULL DEFAULT 'PLANNED'
                     CHECK (status IN ('PLANNED', 'RUNNING', 'SUCCEEDED', 'FAILED', 'CANCELLED')),
  progress_pct       INT         NOT NULL DEFAULT 0 CHECK (progress_pct >= 0 AND progress_pct <= 100),
  triggered_by       TEXT        NOT NULL DEFAULT '',
  error_message      TEXT        NOT NULL DEFAULT '',
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  finished_at        TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS ix_pipeline_backfill_job_org_ont
  ON pipeline.backfill_job (org_id, ontology, created_at DESC);

-- Enable & force strict PostgreSQL 19 Row-Level Security.
ALTER TABLE pipeline.orchestration_event ENABLE ROW LEVEL SECURITY;
ALTER TABLE pipeline.orchestration_event FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON pipeline.orchestration_event;
CREATE POLICY tenant_isolation ON pipeline.orchestration_event
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE pipeline.backfill_job ENABLE ROW LEVEL SECURITY;
ALTER TABLE pipeline.backfill_job FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON pipeline.backfill_job;
CREATE POLICY tenant_isolation ON pipeline.backfill_job
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA pipeline TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      pipeline.orchestration_event,
      pipeline.backfill_job
    TO onto_tenant_rls;
  END IF;
END $$;
