-- Ontology-to-Iceberg Materializations, declarative Object TTL auto-archiving,
-- and HMAC-verified Webhook Push ingest receipts (all with strict PostgreSQL 19 tenant RLS).

-- 1. Scheduled / on-demand Ontology -> Iceberg Materialization jobs.
CREATE TABLE IF NOT EXISTS oms.materialization_job (
  id                   TEXT        PRIMARY KEY,
  org_id               TEXT        NOT NULL DEFAULT 'default',
  ontology             TEXT        NOT NULL,
  object_type          TEXT        NOT NULL,
  dataset_name         TEXT        NOT NULL,
  mode                 TEXT        NOT NULL DEFAULT 'INCREMENTAL'
                       CHECK (mode IN ('FULL', 'INCREMENTAL')),
  schedule_cron        TEXT        NOT NULL DEFAULT '',
  include_sensitive    BOOLEAN     NOT NULL DEFAULT FALSE,
  include_system_cols  BOOLEAN     NOT NULL DEFAULT TRUE,
  filter_json          JSONB       NOT NULL DEFAULT '{}'::jsonb,
  status               TEXT        NOT NULL DEFAULT 'ACTIVE'
                       CHECK (status IN ('ACTIVE', 'PAUSED')),
  last_snapshot_id     BIGINT      NOT NULL DEFAULT 0,
  last_cursor_ts       TIMESTAMPTZ,
  last_row_count       BIGINT      NOT NULL DEFAULT 0,
  last_run_at          TIMESTAMPTZ,
  last_error           TEXT        NOT NULL DEFAULT '',
  created_by           TEXT        NOT NULL DEFAULT '',
  updated_by           TEXT        NOT NULL DEFAULT '',
  created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, object_type, dataset_name)
);
CREATE INDEX IF NOT EXISTS ix_oms_materialization_job_org_ont
  ON oms.materialization_job (org_id, ontology, status);

-- 2. Immutable execution ledger for Materializations and declarative Object TTL archive/prune runs.
CREATE TABLE IF NOT EXISTS oms.materialization_run (
  id                      TEXT        PRIMARY KEY,
  org_id                  TEXT        NOT NULL DEFAULT 'default',
  job_id                  TEXT        NOT NULL DEFAULT '',
  ontology                TEXT        NOT NULL,
  object_type             TEXT        NOT NULL,
  dataset_name            TEXT        NOT NULL,
  kind                    TEXT        NOT NULL CHECK (kind IN ('MATERIALIZE', 'TTL_ARCHIVE')),
  mode                    TEXT        NOT NULL DEFAULT 'INCREMENTAL',
  snapshot_id             BIGINT      NOT NULL DEFAULT 0,
  exported_rows           BIGINT      NOT NULL DEFAULT 0,
  pruned_rows             BIGINT      NOT NULL DEFAULT 0,
  skipped_referenced_rows BIGINT      NOT NULL DEFAULT 0,
  skipped_active_rows     BIGINT      NOT NULL DEFAULT 0,
  markings_inherited      TEXT[]      NOT NULL DEFAULT ARRAY[]::text[],
  status                  TEXT        NOT NULL CHECK (status IN ('RUNNING', 'SUCCEEDED', 'FAILED')),
  error_message           TEXT        NOT NULL DEFAULT '',
  triggered_by            TEXT        NOT NULL DEFAULT '',
  started_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
  finished_at             TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS ix_oms_materialization_run_org_ont_time
  ON oms.materialization_run (org_id, ontology, started_at DESC, id DESC);

-- 3. Webhook Push ingest idempotency & audit receipt ledger.
CREATE TABLE IF NOT EXISTS indexer.push_ingest_receipt (
  id               TEXT        PRIMARY KEY,
  org_id           TEXT        NOT NULL DEFAULT 'default',
  ontology         TEXT        NOT NULL,
  object_type      TEXT        NOT NULL,
  connector        TEXT        NOT NULL DEFAULT '',
  idempotency_key  TEXT        NOT NULL,
  payload_sha256   TEXT        NOT NULL DEFAULT '',
  accepted_rows    INT         NOT NULL DEFAULT 0,
  inserted_rows    INT         NOT NULL DEFAULT 0,
  updated_rows     INT         NOT NULL DEFAULT 0,
  unchanged_rows   INT         NOT NULL DEFAULT 0,
  actor            TEXT        NOT NULL DEFAULT '',
  received_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, object_type, idempotency_key)
);
CREATE INDEX IF NOT EXISTS ix_indexer_push_ingest_receipt_org_time
  ON indexer.push_ingest_receipt (org_id, ontology, received_at DESC);

-- 4. Enable & force PostgreSQL Row-Level Security on all new tenant-scoped tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'oms.materialization_job',
    'oms.materialization_run',
    'indexer.push_ingest_receipt'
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

-- 5. Grant privileges to onto_tenant_rls verification role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      oms.materialization_job,
      oms.materialization_run,
      indexer.push_ingest_receipt
    TO onto_tenant_rls;
  END IF;
END $$;
