-- Scheduled per-recipient security-trimmed Live Report subscriptions, multi-replica tick claims,
-- recipient-bound watermarked PDF snapshots, and REPORT_SUBSCRIPTION notification category.

-- 1. Allow REPORT_SUBSCRIPTION in notify.inbox_item and notify.user_preference category checks.
DO $$
DECLARE
  con_name TEXT;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'notify'
      AND t.relname = 'inbox_item'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%ACTION_APPROVAL%'
  LOOP
    EXECUTE format('ALTER TABLE notify.inbox_item DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE notify.inbox_item
    ADD CONSTRAINT chk_notify_inbox_item_category
    CHECK (category IN (
      'ACTION_APPROVAL',
      'SCENARIO_APPROVAL',
      'AGENT_APPROVAL',
      'PROPOSAL_REVIEW',
      'ACTION_NOTIFY',
      'COMMENT_MENTION',
      'EXTRACTION_REVIEW',
      'REPORT_SUBSCRIPTION'
    ));

  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    JOIN pg_class t ON t.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = 'notify'
      AND t.relname = 'user_preference'
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) LIKE '%ACTION_APPROVAL%'
  LOOP
    EXECUTE format('ALTER TABLE notify.user_preference DROP CONSTRAINT %I', con_name);
  END LOOP;
  ALTER TABLE notify.user_preference
    ADD CONSTRAINT chk_notify_user_preference_category
    CHECK (category IN (
      'ACTION_APPROVAL',
      'SCENARIO_APPROVAL',
      'AGENT_APPROVAL',
      'PROPOSAL_REVIEW',
      'ACTION_NOTIFY',
      'COMMENT_MENTION',
      'EXTRACTION_REVIEW',
      'REPORT_SUBSCRIPTION'
    ));
END $$;

-- 2. Scheduled Live Report subscriptions (PostgreSQL 19 strict RLS).
CREATE TABLE IF NOT EXISTS query.live_report_subscription (
  id                         TEXT        PRIMARY KEY,
  org_id                     TEXT        NOT NULL DEFAULT 'default',
  report_id                  TEXT        NOT NULL REFERENCES query.live_report(id) ON DELETE CASCADE,
  ontology                   TEXT        NOT NULL,
  name                       TEXT        NOT NULL,
  cron_expr                  TEXT        NOT NULL,
  timezone                   TEXT        NOT NULL DEFAULT 'UTC',
  recipient_users            TEXT[]      NOT NULL DEFAULT ARRAY[]::TEXT[],
  recipient_groups           TEXT[]      NOT NULL DEFAULT ARRAY[]::TEXT[],
  channel_ids                TEXT[]      NOT NULL DEFAULT ARRAY[]::TEXT[],
  attach_pdf_on_direct_email BOOLEAN     NOT NULL DEFAULT false,
  snapshot_ttl_hours         INT         NOT NULL DEFAULT 168 CHECK (snapshot_ttl_hours BETWEEN 1 AND 8760),
  enabled                    BOOLEAN     NOT NULL DEFAULT true,
  last_run_at                TIMESTAMPTZ,
  next_run_at                TIMESTAMPTZ,
  created_by                 TEXT        NOT NULL,
  created_at                 TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at                 TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_query_live_report_sub_due
  ON query.live_report_subscription (org_id, enabled, next_run_at);

CREATE INDEX IF NOT EXISTS ix_query_live_report_sub_report
  ON query.live_report_subscription (org_id, ontology, report_id);

-- 3. Multi-replica idempotency ledger for subscription schedule ticks.
CREATE TABLE IF NOT EXISTS query.live_report_subscription_tick (
  org_id          TEXT        NOT NULL DEFAULT 'default',
  subscription_id TEXT        NOT NULL REFERENCES query.live_report_subscription(id) ON DELETE CASCADE,
  tick_minute     TIMESTAMPTZ NOT NULL,
  claimed_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, subscription_id, tick_minute)
);

-- 4. Per-recipient security-trimmed watermarked PDF snapshots (strict recipient binding + TTL).
CREATE TABLE IF NOT EXISTS query.live_report_snapshot (
  id              TEXT        PRIMARY KEY,
  org_id          TEXT        NOT NULL DEFAULT 'default',
  subscription_id TEXT        NOT NULL REFERENCES query.live_report_subscription(id) ON DELETE CASCADE,
  report_id       TEXT        NOT NULL REFERENCES query.live_report(id) ON DELETE CASCADE,
  ontology        TEXT        NOT NULL,
  recipient_id    TEXT        NOT NULL,
  filename        TEXT        NOT NULL DEFAULT '',
  s3_key          TEXT        NOT NULL,
  watermark_text  TEXT        NOT NULL,
  sha256          TEXT        NOT NULL,
  size_bytes      BIGINT      NOT NULL DEFAULT 0,
  rendered_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at      TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS ix_query_live_report_snap_recipient
  ON query.live_report_snapshot (org_id, ontology, report_id, recipient_id, rendered_at DESC);

CREATE INDEX IF NOT EXISTS ix_query_live_report_snap_expires
  ON query.live_report_snapshot (org_id, expires_at);

-- 5. PostgreSQL 19 strict Row-Level Security policies & onto_tenant_rls grants.
DO $$
DECLARE
  tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY[
    'query.live_report_subscription',
    'query.live_report_subscription_tick',
    'query.live_report_snapshot'
  ]
  LOOP
    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', tbl);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('DROP POLICY IF EXISTS tenant_isolation ON %s', tbl);
    EXECUTE format(
      'CREATE POLICY tenant_isolation ON %s USING (org_id = current_setting(''app.current_org_id'', true)) WITH CHECK (org_id = current_setting(''app.current_org_id'', true))',
      tbl
    );
  END LOOP;

  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA query TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      query.live_report_subscription,
      query.live_report_subscription_tick,
      query.live_report_snapshot
    TO onto_tenant_rls;
  END IF;
END $$;
