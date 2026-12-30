-- 000111: Incremental file sync manifest, cross-pipeline event-driven trigger subscriptions,
-- and managed function contract test gate configuration.

CREATE TABLE IF NOT EXISTS pipeline.trigger_subscription (
  id                     TEXT        PRIMARY KEY,
  org_id                 TEXT        NOT NULL DEFAULT 'default',
  ontology               TEXT        NOT NULL,
  downstream_pipeline_id TEXT        NOT NULL REFERENCES pipeline.definition(id) ON DELETE CASCADE,
  upstream_kind          TEXT        NOT NULL CHECK (upstream_kind IN ('ICEBERG_DATASET', 'OBJECT_TYPE')),
  upstream_name          TEXT        NOT NULL,
  upstream_branch        TEXT        NOT NULL DEFAULT 'main',
  debounce_seconds       INT         NOT NULL DEFAULT 15 CHECK (debounce_seconds >= 0 AND debounce_seconds <= 86400),
  enabled                BOOLEAN     NOT NULL DEFAULT true,
  last_event_token       TEXT        NOT NULL DEFAULT '',
  last_triggered_at      TIMESTAMPTZ,
  created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, downstream_pipeline_id, upstream_kind, upstream_name, upstream_branch)
);

CREATE INDEX IF NOT EXISTS idx_pipeline_trigger_sub_upstream
  ON pipeline.trigger_subscription (org_id, ontology, upstream_kind, upstream_name, enabled);

CREATE INDEX IF NOT EXISTS idx_pipeline_trigger_sub_downstream
  ON pipeline.trigger_subscription (org_id, downstream_pipeline_id);

ALTER TABLE pipeline.trigger_subscription ENABLE ROW LEVEL SECURITY;
ALTER TABLE pipeline.trigger_subscription FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_isolation ON pipeline.trigger_subscription;
CREATE POLICY org_isolation ON pipeline.trigger_subscription
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

GRANT SELECT, INSERT, UPDATE, DELETE ON pipeline.trigger_subscription TO onto_tenant_rls;

ALTER TABLE pipeline.definition
  ADD COLUMN IF NOT EXISTS triggers_json JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE IF NOT EXISTS indexer.file_sync_manifest (
  org_id         TEXT        NOT NULL DEFAULT 'default',
  ontology       TEXT        NOT NULL,
  object_type    TEXT        NOT NULL,
  connector_name TEXT        NOT NULL,
  file_key       TEXT        NOT NULL,
  file_size      BIGINT      NOT NULL DEFAULT 0,
  fingerprint    TEXT        NOT NULL,
  row_count      BIGINT      NOT NULL DEFAULT 0,
  synced_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, object_type, connector_name, file_key)
);

CREATE INDEX IF NOT EXISTS idx_file_sync_manifest_lookup
  ON indexer.file_sync_manifest (org_id, ontology, object_type, connector_name, synced_at DESC);

ALTER TABLE indexer.file_sync_manifest ENABLE ROW LEVEL SECURITY;
ALTER TABLE indexer.file_sync_manifest FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS org_isolation ON indexer.file_sync_manifest;
CREATE POLICY org_isolation ON indexer.file_sync_manifest
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

GRANT SELECT, INSERT, UPDATE, DELETE ON indexer.file_sync_manifest TO onto_tenant_rls;

ALTER TABLE oms.branch_protection
  ADD COLUMN IF NOT EXISTS function_test_gate_mode TEXT NOT NULL DEFAULT 'OFF'
    CHECK (function_test_gate_mode IN ('OFF', 'WARN', 'BLOCK'));
