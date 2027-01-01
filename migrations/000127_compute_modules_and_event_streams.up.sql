-- Managed persistent Compute Modules, inbound EventSubscription consumer cursors,
-- and per-object idempotent execution ledger for scheduled ObjectSet automations.

CREATE SCHEMA IF NOT EXISTS oms;
CREATE SCHEMA IF NOT EXISTS eventsub;
CREATE SCHEMA IF NOT EXISTS automate;

-- 1. Persistent Compute Modules managed by fnhost (Docker / Kubernetes / External)
CREATE TABLE IF NOT EXISTS oms.compute_module (
  id                          TEXT             PRIMARY KEY,
  org_id                      TEXT             NOT NULL DEFAULT 'default',
  ontology                    TEXT             NOT NULL,
  module_name                 TEXT             NOT NULL,
  display_name                TEXT             NOT NULL DEFAULT '',
  description                 TEXT             NOT NULL DEFAULT '',
  driver                      TEXT             NOT NULL DEFAULT 'DOCKER' CHECK (driver IN ('DOCKER', 'KUBERNETES', 'EXTERNAL')),
  image_ref                   TEXT             NOT NULL DEFAULT '',
  external_url                TEXT             NOT NULL DEFAULT '',
  container_port              INT              NOT NULL DEFAULT 8080 CHECK (container_port BETWEEN 1 AND 65535),
  health_path                 TEXT             NOT NULL DEFAULT '/healthz',
  desired_replicas            INT              NOT NULL DEFAULT 1 CHECK (desired_replicas BETWEEN 0 AND 16),
  cpu_millicores              INT              NOT NULL DEFAULT 500 CHECK (cpu_millicores BETWEEN 50 AND 64000),
  memory_mb                   INT              NOT NULL DEFAULT 512 CHECK (memory_mb BETWEEN 64 AND 262144),
  pids_limit                  INT              NOT NULL DEFAULT 128 CHECK (pids_limit BETWEEN 16 AND 8192),
  principal_id                TEXT             NOT NULL,
  env_secret_refs             JSONB            NOT NULL DEFAULT '{}'::jsonb,
  status                      TEXT             NOT NULL DEFAULT 'STOPPED' CHECK (status IN ('DEPLOYING', 'RUNNING', 'DEGRADED', 'STOPPED', 'FAILED')),
  status_reason               TEXT             NOT NULL DEFAULT '',
  token_expires_at            TIMESTAMPTZ,
  token_rotated_at            TIMESTAMPTZ,
  accumulated_compute_seconds DOUBLE PRECISION NOT NULL DEFAULT 0 CHECK (accumulated_compute_seconds >= 0),
  last_accounted_at           TIMESTAMPTZ,
  created_by                  TEXT             NOT NULL DEFAULT '',
  updated_by                  TEXT             NOT NULL DEFAULT '',
  created_at                  TIMESTAMPTZ      NOT NULL DEFAULT now(),
  updated_at                  TIMESTAMPTZ      NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, module_name)
);

CREATE INDEX IF NOT EXISTS ix_oms_compute_module_list
  ON oms.compute_module (org_id, ontology, updated_at DESC);

CREATE INDEX IF NOT EXISTS ix_oms_compute_module_reconcile
  ON oms.compute_module (status, token_expires_at ASC);

ALTER TABLE oms.compute_module ENABLE ROW LEVEL SECURITY;
ALTER TABLE oms.compute_module FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON oms.compute_module;
CREATE POLICY tenant_isolation ON oms.compute_module
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- 2. Individual container/pod/external replicas tracked for health probing & self-healing
CREATE TABLE IF NOT EXISTS oms.compute_module_replica (
  id               TEXT        PRIMARY KEY,
  org_id           TEXT        NOT NULL DEFAULT 'default',
  module_id        TEXT        NOT NULL REFERENCES oms.compute_module(id) ON DELETE CASCADE,
  ontology         TEXT        NOT NULL,
  module_name      TEXT        NOT NULL,
  replica_index    INT         NOT NULL CHECK (replica_index >= 0),
  container_handle TEXT        NOT NULL DEFAULT '',
  endpoint         TEXT        NOT NULL DEFAULT '',
  status           TEXT        NOT NULL DEFAULT 'STARTING' CHECK (status IN ('STARTING', 'HEALTHY', 'UNHEALTHY', 'RESTARTING', 'STOPPED')),
  health_failures  INT         NOT NULL DEFAULT 0 CHECK (health_failures >= 0),
  restart_count    INT         NOT NULL DEFAULT 0 CHECK (restart_count >= 0),
  last_health_at   TIMESTAMPTZ,
  last_error       TEXT        NOT NULL DEFAULT '',
  started_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (module_id, replica_index)
);

CREATE INDEX IF NOT EXISTS ix_oms_compute_module_replica_module
  ON oms.compute_module_replica (org_id, module_id, replica_index ASC);

ALTER TABLE oms.compute_module_replica ENABLE ROW LEVEL SECURITY;
ALTER TABLE oms.compute_module_replica FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON oms.compute_module_replica;
CREATE POLICY tenant_isolation ON oms.compute_module_replica
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- 3. Persistent consumer-group cursors for inbound EventSubscription SSE / Pull streams
CREATE TABLE IF NOT EXISTS eventsub.consumer_cursor (
  org_id            TEXT        NOT NULL DEFAULT 'default',
  ontology          TEXT        NOT NULL,
  subscription_name TEXT        NOT NULL,
  consumer_group    TEXT        NOT NULL DEFAULT 'default',
  last_outbox_id    BIGINT      NOT NULL DEFAULT 0 CHECK (last_outbox_id >= 0),
  acked_by          TEXT        NOT NULL DEFAULT '',
  delivered_count   BIGINT      NOT NULL DEFAULT 0 CHECK (delivered_count >= 0),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, subscription_name, consumer_group)
);

CREATE INDEX IF NOT EXISTS ix_eventsub_consumer_cursor_lookup
  ON eventsub.consumer_cursor (org_id, ontology, subscription_name, updated_at DESC);

ALTER TABLE eventsub.consumer_cursor ENABLE ROW LEVEL SECURITY;
ALTER TABLE eventsub.consumer_cursor FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON eventsub.consumer_cursor;
CREATE POLICY tenant_isolation ON eventsub.consumer_cursor
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- 4. Per-(tick, object_pk) idempotent execution ledger for scheduled ObjectSet sweep automations
CREATE TABLE IF NOT EXISTS automate.schedule_object_run (
  org_id         TEXT        NOT NULL DEFAULT 'default',
  ontology       TEXT        NOT NULL,
  automation     TEXT        NOT NULL,
  scheduled_at   TIMESTAMPTZ NOT NULL,
  object_type    TEXT        NOT NULL,
  object_pk      TEXT        NOT NULL,
  execution_mode TEXT        NOT NULL DEFAULT 'FOR_EACH_OBJECT' CHECK (execution_mode IN ('FOR_EACH_OBJECT', 'ATOMIC_BATCH')),
  status         TEXT        NOT NULL DEFAULT 'CLAIMED' CHECK (status IN ('CLAIMED', 'SUCCEEDED', 'PENDING_APPROVAL', 'FAILED', 'SKIPPED')),
  action_rid     TEXT        NOT NULL DEFAULT '',
  error_summary  TEXT        NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, automation, scheduled_at, object_type, object_pk)
);

CREATE INDEX IF NOT EXISTS ix_automate_schedule_object_run_lookup
  ON automate.schedule_object_run (org_id, ontology, automation, scheduled_at DESC);

ALTER TABLE automate.schedule_object_run ENABLE ROW LEVEL SECURITY;
ALTER TABLE automate.schedule_object_run FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON automate.schedule_object_run;
CREATE POLICY tenant_isolation ON automate.schedule_object_run
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

-- 5. Allow PLATFORM_EVENT trigger_kind in automate.run_history and automate.dead_letter
ALTER TABLE automate.run_history
  DROP CONSTRAINT IF EXISTS ck_automate_run_history_trigger_kind;
ALTER TABLE automate.run_history
  ADD CONSTRAINT ck_automate_run_history_trigger_kind
  CHECK (trigger_kind IN ('EVENT', 'SCHEDULE', 'OBJECT_SET', 'TIMESERIES', 'GEOFENCE', 'PLATFORM_EVENT'));

ALTER TABLE automate.dead_letter
  DROP CONSTRAINT IF EXISTS ck_automate_dead_letter_trigger_kind;
ALTER TABLE automate.dead_letter
  ADD CONSTRAINT ck_automate_dead_letter_trigger_kind
  CHECK (trigger_kind IN ('EVENT', 'SCHEDULE', 'OBJECT_SET', 'TIMESERIES', 'GEOFENCE', 'PLATFORM_EVENT'));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA oms, eventsub, automate TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      oms.compute_module,
      oms.compute_module_replica,
      eventsub.consumer_cursor,
      automate.schedule_object_run
    TO onto_tenant_rls;
  END IF;
END $$;
