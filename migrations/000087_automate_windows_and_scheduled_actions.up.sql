-- Automate mute/digest anti-storm windows, step-indexed DLQ replay columns,
-- and deferred/cancellable scheduled actions with strict PostgreSQL 19 RLS
-- and onto_tenant_rls role grants.

CREATE TABLE IF NOT EXISTS automate.mute_window (
  org_id           TEXT        NOT NULL DEFAULT 'default',
  ontology         TEXT        NOT NULL,
  automation_name  TEXT        NOT NULL,
  scope_key        TEXT        NOT NULL,
  muted_until      TIMESTAMPTZ NOT NULL,
  last_event_id    TEXT        NOT NULL DEFAULT '',
  suppressed_count BIGINT      NOT NULL DEFAULT 0,
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, automation_name, scope_key)
);

CREATE INDEX IF NOT EXISTS ix_automate_mute_window_until
  ON automate.mute_window (org_id, ontology, muted_until);

CREATE TABLE IF NOT EXISTS automate.digest_bucket (
  id              TEXT        PRIMARY KEY,
  org_id          TEXT        NOT NULL DEFAULT 'default',
  ontology        TEXT        NOT NULL,
  automation_name TEXT        NOT NULL,
  scope_key       TEXT        NOT NULL,
  window_end      TIMESTAMPTZ NOT NULL,
  items_json      JSONB       NOT NULL DEFAULT '[]'::jsonb,
  status          TEXT        NOT NULL DEFAULT 'OPEN'
                              CHECK (status IN ('OPEN', 'FLUSHING', 'SENT')),
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  flushed_at      TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS ix_automate_digest_bucket_due
  ON automate.digest_bucket (org_id, ontology, status, window_end)
  WHERE status = 'OPEN';

CREATE INDEX IF NOT EXISTS ix_automate_digest_bucket_lookup
  ON automate.digest_bucket (org_id, ontology, automation_name, scope_key, status);

ALTER TABLE automate.dead_letter
  ADD COLUMN IF NOT EXISTS failed_step_index INT   NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS step_outputs_json JSONB NOT NULL DEFAULT '{}'::jsonb,
  ADD COLUMN IF NOT EXISTS occasion_vars_json JSONB NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE IF NOT EXISTS edits.scheduled_action (
  id                   TEXT        PRIMARY KEY,
  org_id               TEXT        NOT NULL DEFAULT 'default',
  ontology             TEXT        NOT NULL,
  action_type          TEXT        NOT NULL,
  parameters_json      JSONB       NOT NULL DEFAULT '{}'::jsonb,
  target_versions_json JSONB       NOT NULL DEFAULT '{}'::jsonb,
  actor_id             TEXT        NOT NULL,
  actor_kind           TEXT        NOT NULL DEFAULT 'user',
  actor_groups         TEXT[]      NOT NULL DEFAULT ARRAY[]::TEXT[],
  actor_roles          TEXT[]      NOT NULL DEFAULT ARRAY[]::TEXT[],
  actor_clearance      TEXT        NOT NULL DEFAULT '',
  actor_markings       TEXT[]      NOT NULL DEFAULT ARRAY[]::TEXT[],
  approval_id          TEXT        NOT NULL DEFAULT '',
  scheduled_at         TIMESTAMPTZ NOT NULL,
  status               TEXT        NOT NULL
                                   CHECK (status IN (
                                     'PENDING_APPROVAL',
                                     'SCHEDULED',
                                     'EXECUTING',
                                     'COMMITTED',
                                     'CANCELLED',
                                     'FAILED_CONFLICT',
                                     'FAILED'
                                   )),
  cancel_reason        TEXT        NOT NULL DEFAULT '',
  cancelled_by         TEXT        NOT NULL DEFAULT '',
  cancelled_at         TIMESTAMPTZ,
  action_run_id        TEXT        NOT NULL DEFAULT '',
  error_code           TEXT        NOT NULL DEFAULT '',
  error_message        TEXT        NOT NULL DEFAULT '',
  created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_edits_scheduled_action_due
  ON edits.scheduled_action (org_id, ontology, status, scheduled_at)
  WHERE status = 'SCHEDULED';

CREATE INDEX IF NOT EXISTS ix_edits_scheduled_action_approval
  ON edits.scheduled_action (org_id, ontology, approval_id)
  WHERE approval_id <> '';

CREATE INDEX IF NOT EXISTS ix_edits_scheduled_action_actor
  ON edits.scheduled_action (org_id, ontology, actor_id, created_at DESC);

ALTER TABLE automate.mute_window ENABLE ROW LEVEL SECURITY;
ALTER TABLE automate.mute_window FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON automate.mute_window;
CREATE POLICY tenant_isolation ON automate.mute_window
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE automate.digest_bucket ENABLE ROW LEVEL SECURITY;
ALTER TABLE automate.digest_bucket FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON automate.digest_bucket;
CREATE POLICY tenant_isolation ON automate.digest_bucket
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE edits.scheduled_action ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.scheduled_action FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.scheduled_action;
CREATE POLICY tenant_isolation ON edits.scheduled_action
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA automate TO onto_tenant_rls;
    GRANT USAGE ON SCHEMA edits TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON automate.mute_window TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON automate.digest_bucket TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON edits.scheduled_action TO onto_tenant_rls;
  END IF;
END $$;
