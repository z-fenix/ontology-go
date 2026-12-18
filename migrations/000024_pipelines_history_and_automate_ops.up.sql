-- Data pipeline sync runs, writeback sink cursors & DLQ, object time-travel history snapshots,
-- and enterprise automation execution history & dead-letter queue.
-- All tables enforce multi-tenant PostgreSQL Row-Level Security (RLS).

CREATE SCHEMA IF NOT EXISTS oms;
CREATE SCHEMA IF NOT EXISTS edits;
CREATE SCHEMA IF NOT EXISTS obj_history;
CREATE SCHEMA IF NOT EXISTS automate;

-- 1. Pipeline / Indexer synchronization runs & Schema Drift audit records.
CREATE TABLE IF NOT EXISTS oms.sync_run (
  id             TEXT PRIMARY KEY,
  org_id         TEXT NOT NULL DEFAULT 'default',
  ontology       TEXT NOT NULL,
  object_type    TEXT NOT NULL,
  connector      TEXT NOT NULL DEFAULT '',
  mode           TEXT NOT NULL DEFAULT 'INCREMENTAL' CHECK (mode IN ('FULL','INCREMENTAL','TRANSFORM')),
  status         TEXT NOT NULL DEFAULT 'RUNNING' CHECK (status IN ('RUNNING','SUCCEEDED','FAILED','DRIFT_DETECTED')),
  rows_synced    BIGINT NOT NULL DEFAULT 0,
  rows_deleted   BIGINT NOT NULL DEFAULT 0,
  schema_drift   JSONB NOT NULL DEFAULT '{}'::jsonb,
  error_message  TEXT NOT NULL DEFAULT '',
  triggered_by   TEXT NOT NULL DEFAULT 'indexer',
  started_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  finished_at    TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS ix_oms_sync_run_org_ont
  ON oms.sync_run (org_id, ontology, started_at DESC);
CREATE INDEX IF NOT EXISTS ix_oms_sync_run_ot
  ON oms.sync_run (org_id, ontology, object_type, started_at DESC);

-- 2. Writeback Sink delivery cursor & Dead-Letter Queue (DLQ) for idempotent external sync.
CREATE TABLE IF NOT EXISTS edits.writeback_sink_cursor (
  org_id           TEXT NOT NULL DEFAULT 'default',
  ontology         TEXT NOT NULL,
  sink_name        TEXT NOT NULL,
  last_outbox_id   BIGINT NOT NULL DEFAULT 0,
  delivered_count  BIGINT NOT NULL DEFAULT 0,
  failed_count     BIGINT NOT NULL DEFAULT 0,
  last_error       TEXT NOT NULL DEFAULT '',
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, sink_name)
);

CREATE TABLE IF NOT EXISTS edits.writeback_dlq (
  id             TEXT PRIMARY KEY,
  org_id         TEXT NOT NULL DEFAULT 'default',
  ontology       TEXT NOT NULL,
  sink_name      TEXT NOT NULL,
  outbox_id      BIGINT NOT NULL,
  object_type    TEXT NOT NULL,
  pk             TEXT NOT NULL,
  op             TEXT NOT NULL,
  payload        JSONB NOT NULL DEFAULT '{}'::jsonb,
  error_message  TEXT NOT NULL DEFAULT '',
  attempts       INT NOT NULL DEFAULT 1,
  status         TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','REPLAYED','DISCARDED')),
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, sink_name, outbox_id)
);
CREATE INDEX IF NOT EXISTS ix_edits_writeback_dlq_org_ont
  ON edits.writeback_dlq (org_id, ontology, status, created_at DESC);

-- 3. Object Time-Travel version history snapshots (captures both Action edits and Indexer syncs).
CREATE TABLE IF NOT EXISTS obj_history.object_snapshot (
  id             BIGSERIAL PRIMARY KEY,
  org_id         TEXT NOT NULL DEFAULT 'default',
  ontology       TEXT NOT NULL,
  object_type    TEXT NOT NULL,
  pk             TEXT NOT NULL,
  version        BIGINT NOT NULL DEFAULT 1,
  op             TEXT NOT NULL CHECK (op IN ('CREATE','MODIFY','DELETE','SYNC')),
  source         TEXT NOT NULL DEFAULT 'ACTION' CHECK (source IN ('ACTION','DATASOURCE','SCENARIO_COMMIT','MIGRATION')),
  actor          TEXT NOT NULL DEFAULT '',
  action_rid     TEXT NOT NULL DEFAULT '',
  before_props   JSONB,
  after_props    JSONB,
  changed_fields TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
  recorded_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_obj_history_lookup
  ON obj_history.object_snapshot (org_id, ontology, object_type, pk, recorded_at DESC, id DESC);

-- 4. Enterprise Automate execution history & Dead-Letter Queue (DLQ) for replay.
CREATE TABLE IF NOT EXISTS automate.run_history (
  id              TEXT PRIMARY KEY,
  org_id          TEXT NOT NULL DEFAULT 'default',
  ontology        TEXT NOT NULL,
  automation_name TEXT NOT NULL,
  trigger_kind    TEXT NOT NULL CHECK (trigger_kind IN ('EVENT','SCHEDULE','OBJECT_SET','TIMESERIES')),
  status          TEXT NOT NULL CHECK (status IN ('SUCCEEDED','FAILED','SKIPPED','DRY_RUN')),
  object_type     TEXT NOT NULL DEFAULT '',
  pk              TEXT NOT NULL DEFAULT '',
  action_type     TEXT NOT NULL DEFAULT '',
  action_rid      TEXT NOT NULL DEFAULT '',
  summary         TEXT NOT NULL DEFAULT '',
  error_message   TEXT NOT NULL DEFAULT '',
  causal_depth    INT NOT NULL DEFAULT 0,
  duration_ms     INT NOT NULL DEFAULT 0,
  executed_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_automate_run_history_org_ont
  ON automate.run_history (org_id, ontology, executed_at DESC);

CREATE TABLE IF NOT EXISTS automate.dead_letter (
  id              TEXT PRIMARY KEY,
  org_id          TEXT NOT NULL DEFAULT 'default',
  ontology        TEXT NOT NULL,
  automation_name TEXT NOT NULL,
  trigger_kind    TEXT NOT NULL CHECK (trigger_kind IN ('EVENT','SCHEDULE','OBJECT_SET','TIMESERIES')),
  object_type     TEXT NOT NULL DEFAULT '',
  pk              TEXT NOT NULL DEFAULT '',
  action_type     TEXT NOT NULL,
  rendered_params JSONB NOT NULL DEFAULT '{}'::jsonb,
  error_message   TEXT NOT NULL DEFAULT '',
  attempts        INT NOT NULL DEFAULT 1,
  status          TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','REPLAYED','DISCARDED')),
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  replayed_at     TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS ix_automate_dead_letter_org_ont
  ON automate.dead_letter (org_id, ontology, status, created_at DESC);

-- 5. Enable & force PostgreSQL Row-Level Security on all new multi-tenant tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'oms.sync_run',
    'edits.writeback_sink_cursor',
    'edits.writeback_dlq',
    'obj_history.object_snapshot',
    'automate.run_history',
    'automate.dead_letter'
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

-- 6. Grant privileges to the non-superuser RLS verification role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA oms, edits, obj_history, automate TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA oms, edits, obj_history, automate TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA oms, edits, obj_history, automate TO onto_tenant_rls;
  END IF;
END $$;
