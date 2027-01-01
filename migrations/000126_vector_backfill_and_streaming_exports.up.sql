-- Resumable vector re-embedding backfill jobs, async streaming S3 export metadata,
-- and keyset history pagination index for point-in-time asOf queries.

CREATE TABLE IF NOT EXISTS oms.vector_backfill_job (
  id                TEXT        PRIMARY KEY,
  org_id            TEXT        NOT NULL DEFAULT 'default',
  ontology          TEXT        NOT NULL,
  ontology_version  BIGINT      NOT NULL DEFAULT 1,
  object_type       TEXT        NOT NULL,
  property          TEXT        NOT NULL DEFAULT '_default',
  embedding_mode    TEXT        NOT NULL DEFAULT 'live' CHECK (embedding_mode IN ('live', 'deterministic', 'text')),
  batch_size        INT         NOT NULL DEFAULT 200 CHECK (batch_size BETWEEN 1 AND 5000),
  rate_limit_rps    INT         NOT NULL DEFAULT 50 CHECK (rate_limit_rps >= 0),
  last_pk           TEXT        NOT NULL DEFAULT '',
  processed_rows    BIGINT      NOT NULL DEFAULT 0,
  total_estimated   BIGINT      NOT NULL DEFAULT 0,
  failed_rows       BIGINT      NOT NULL DEFAULT 0,
  status            TEXT        NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'RUNNING', 'PAUSED', 'SUCCEEDED', 'FAILED', 'CANCELLED')),
  error_summary     TEXT        NOT NULL DEFAULT '',
  created_by        TEXT        NOT NULL DEFAULT '',
  started_at        TIMESTAMPTZ,
  finished_at       TIMESTAMPTZ,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_oms_vector_backfill_job_claim
  ON oms.vector_backfill_job (status, updated_at ASC);

CREATE INDEX IF NOT EXISTS ix_oms_vector_backfill_job_list
  ON oms.vector_backfill_job (org_id, ontology, created_at DESC);

ALTER TABLE oms.vector_backfill_job ENABLE ROW LEVEL SECURITY;
ALTER TABLE oms.vector_backfill_job FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON oms.vector_backfill_job;
CREATE POLICY tenant_isolation ON oms.vector_backfill_job
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- Extend query.export_job with async streaming S3 progress, cursor, and artifact location.
ALTER TABLE query.export_job
  ADD COLUMN IF NOT EXISTS mode            TEXT   NOT NULL DEFAULT 'sync',
  ADD COLUMN IF NOT EXISTS processed_rows  BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS total_estimated BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS last_cursor     TEXT   NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS s3_key          TEXT   NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS byte_size       BIGINT NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS error_summary   TEXT   NOT NULL DEFAULT '';

DO $$
DECLARE
  cname text;
BEGIN
  FOR cname IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'query.export_job'::regclass
      AND contype = 'c'
      AND (pg_get_constraintdef(oid) LIKE '%PENDING_APPROVAL%' OR conname IN ('export_job_status_check', 'export_job_mode_check'))
  LOOP
    EXECUTE format('ALTER TABLE query.export_job DROP CONSTRAINT %I', cname);
  END LOOP;
END $$;

ALTER TABLE query.export_job
  ADD CONSTRAINT export_job_status_check
    CHECK (status IN ('PENDING_APPROVAL', 'APPROVED', 'RUNNING', 'COMPLETED', 'FAILED', 'REJECTED')),
  ADD CONSTRAINT export_job_mode_check
    CHECK (mode IN ('sync', 'async_stream'));

CREATE INDEX IF NOT EXISTS ix_query_export_job_s3_key
  ON query.export_job (org_id, status)
  WHERE s3_key <> '';

-- Keyset history index supporting zero-OFFSET point-in-time asOf reconstruction across large object tables.
CREATE INDEX IF NOT EXISTS ix_obj_history_snapshot_asof_keyset
  ON obj_history.object_snapshot (org_id, ontology, object_type, pk ASC, recorded_at DESC, id DESC);

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA oms, query TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON oms.vector_backfill_job, query.export_job TO onto_tenant_rls;
  END IF;
END $$;
