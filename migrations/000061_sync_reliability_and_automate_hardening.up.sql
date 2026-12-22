-- Data synchronization reliability (resumable chunked full sync, epoch-based reconciliation,
-- PostgreSQL logical replication WAL CDC state) and Automate retry policy persistence.
-- All new multi-tenant tables enforce strict PostgreSQL 19 Row-Level Security (RLS).

-- 1. Extend indexer.sync_state with chunked full-sync checkpoints and WAL CDC cursor columns.
ALTER TABLE indexer.sync_state
  ADD COLUMN IF NOT EXISTS full_sync_epoch      BIGINT      NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS full_sync_after_pk   TEXT,
  ADD COLUMN IF NOT EXISTS full_sync_started_at TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS full_sync_seen       BIGINT      NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS full_sync_max_ts     TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS full_sync_max_pk     TEXT,
  ADD COLUMN IF NOT EXISTS cdc_lsn              TEXT,
  ADD COLUMN IF NOT EXISTS cdc_slot             TEXT;

-- 2. Track primary keys observed per full-sync epoch so chunked full syncs reconcile
--    disappeared rows in SQL without holding millions of PKs in indexer process memory.
CREATE TABLE IF NOT EXISTS indexer.sync_epoch_pk (
  org_id   TEXT   NOT NULL DEFAULT 'default',
  ontology TEXT   NOT NULL,
  source   TEXT   NOT NULL,
  epoch    BIGINT NOT NULL,
  pk       TEXT   NOT NULL,
  PRIMARY KEY (org_id, ontology, source, epoch, pk)
);

ALTER TABLE indexer.sync_epoch_pk ENABLE ROW LEVEL SECURITY;
ALTER TABLE indexer.sync_epoch_pk FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON indexer.sync_epoch_pk;
CREATE POLICY tenant_isolation ON indexer.sync_epoch_pk
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));

-- 3. Allow LOGICAL_REPLICATION sync mode in oms.sync_run audit history.
DO $$
DECLARE
  con RECORD;
BEGIN
  FOR con IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'oms.sync_run'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) ILIKE '%mode%'
  LOOP
    EXECUTE format('ALTER TABLE oms.sync_run DROP CONSTRAINT IF EXISTS %I', con.conname);
  END LOOP;
END $$;

ALTER TABLE oms.sync_run
  ADD CONSTRAINT ck_oms_sync_run_mode
  CHECK (mode IN ('FULL', 'INCREMENTAL', 'TRANSFORM', 'LOGICAL_REPLICATION'));

-- 4. Extend automate.dead_letter with RETRYING status and exponential backoff scheduling metadata.
DO $$
DECLARE
  con RECORD;
BEGIN
  FOR con IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'automate.dead_letter'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) ILIKE '%status%'
  LOOP
    EXECUTE format('ALTER TABLE automate.dead_letter DROP CONSTRAINT IF EXISTS %I', con.conname);
  END LOOP;
END $$;

ALTER TABLE automate.dead_letter
  ADD CONSTRAINT ck_automate_dead_letter_status
  CHECK (status IN ('PENDING', 'RETRYING', 'REPLAYED', 'DISCARDED'));

ALTER TABLE automate.dead_letter
  ADD COLUMN IF NOT EXISTS max_attempts    INT         NOT NULL DEFAULT 1,
  ADD COLUMN IF NOT EXISTS next_retry_at   TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS last_error_code TEXT        NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS retryable       BOOLEAN     NOT NULL DEFAULT FALSE;

CREATE INDEX IF NOT EXISTS ix_automate_dead_letter_retry_due
  ON automate.dead_letter (org_id, ontology, next_retry_at)
  WHERE status = 'RETRYING';

-- 4. Grant privileges on new tables to the non-superuser strict RLS role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA indexer, automate TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE indexer.sync_epoch_pk TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE automate.dead_letter TO onto_tenant_rls;
  END IF;
END $$;
