-- Notification Center, User Preferences, External Channels (Email SMTP / Feishu / DingTalk),
-- and Durable Delivery / Dead-Letter Queue with PostgreSQL 19 Tenant RLS.
CREATE SCHEMA IF NOT EXISTS notify;

CREATE TABLE IF NOT EXISTS notify.channel (
  id             TEXT        PRIMARY KEY,
  org_id         TEXT        NOT NULL DEFAULT 'default',
  name           TEXT        NOT NULL,
  kind           TEXT        NOT NULL CHECK (kind IN ('EMAIL_SMTP', 'FEISHU', 'DINGTALK')),
  enabled        BOOLEAN     NOT NULL DEFAULT TRUE,
  event_types    TEXT[]      NOT NULL DEFAULT '{}',
  ontology_scope TEXT[]      NOT NULL DEFAULT '{}',
  config         JSONB       NOT NULL DEFAULT '{}'::jsonb,
  secret_ref     TEXT        NOT NULL DEFAULT '',
  created_by     TEXT        NOT NULL DEFAULT '',
  updated_by     TEXT        NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, name)
);

CREATE INDEX IF NOT EXISTS ix_notify_channel_org_enabled
  ON notify.channel (org_id, enabled, kind);

CREATE TABLE IF NOT EXISTS notify.inbox_item (
  id            TEXT        PRIMARY KEY,
  org_id        TEXT        NOT NULL DEFAULT 'default',
  recipient_id  TEXT        NOT NULL,
  ontology      TEXT        NOT NULL DEFAULT '',
  category      TEXT        NOT NULL CHECK (category IN ('ACTION_APPROVAL', 'SCENARIO_APPROVAL', 'AGENT_APPROVAL', 'PROPOSAL_REVIEW', 'ACTION_NOTIFY')),
  severity      TEXT        NOT NULL DEFAULT 'INFO' CHECK (severity IN ('INFO', 'WARNING', 'URGENT')),
  title         TEXT        NOT NULL,
  body          TEXT        NOT NULL DEFAULT '',
  deep_link     TEXT        NOT NULL DEFAULT '',
  resource_kind TEXT        NOT NULL DEFAULT '',
  resource_id   TEXT        NOT NULL DEFAULT '',
  requester_id  TEXT        NOT NULL DEFAULT '',
  metadata      JSONB       NOT NULL DEFAULT '{}'::jsonb,
  dedupe_key    TEXT        NOT NULL DEFAULT '',
  read_at       TIMESTAMPTZ,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_notify_inbox_dedupe
  ON notify.inbox_item (org_id, recipient_id, dedupe_key)
  WHERE dedupe_key <> '';

CREATE INDEX IF NOT EXISTS ix_notify_inbox_recipient
  ON notify.inbox_item (org_id, recipient_id, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_notify_inbox_unread
  ON notify.inbox_item (org_id, recipient_id)
  WHERE read_at IS NULL;

CREATE TABLE IF NOT EXISTS notify.user_preference (
  org_id           TEXT        NOT NULL DEFAULT 'default',
  user_id          TEXT        NOT NULL,
  category         TEXT        NOT NULL CHECK (category IN ('ACTION_APPROVAL', 'SCENARIO_APPROVAL', 'AGENT_APPROVAL', 'PROPOSAL_REVIEW', 'ACTION_NOTIFY')),
  in_app_enabled   BOOLEAN     NOT NULL DEFAULT TRUE,
  email_enabled    BOOLEAN     NOT NULL DEFAULT TRUE,
  feishu_enabled   BOOLEAN     NOT NULL DEFAULT TRUE,
  dingtalk_enabled BOOLEAN     NOT NULL DEFAULT TRUE,
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, user_id, category)
);

CREATE TABLE IF NOT EXISTS notify.delivery (
  id               TEXT        PRIMARY KEY,
  org_id           TEXT        NOT NULL DEFAULT 'default',
  inbox_item_id    TEXT        REFERENCES notify.inbox_item(id) ON DELETE SET NULL,
  channel_id       TEXT        NOT NULL REFERENCES notify.channel(id) ON DELETE CASCADE,
  channel_kind     TEXT        NOT NULL CHECK (channel_kind IN ('EMAIL_SMTP', 'FEISHU', 'DINGTALK')),
  recipient_id     TEXT        NOT NULL DEFAULT '',
  recipient_target TEXT        NOT NULL DEFAULT '',
  subject          TEXT        NOT NULL DEFAULT '',
  payload          JSONB       NOT NULL DEFAULT '{}'::jsonb,
  status           TEXT        NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'SENDING', 'SENT', 'DEAD_LETTER')),
  attempts         INTEGER     NOT NULL DEFAULT 0,
  max_attempts     INTEGER     NOT NULL DEFAULT 5,
  next_attempt_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  last_error       TEXT        NOT NULL DEFAULT '',
  dedupe_key       TEXT        NOT NULL DEFAULT '',
  sent_at          TIMESTAMPTZ,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_notify_delivery_dedupe
  ON notify.delivery (org_id, channel_id, recipient_target, dedupe_key)
  WHERE dedupe_key <> '';

CREATE INDEX IF NOT EXISTS ix_notify_delivery_due
  ON notify.delivery (org_id, status, next_attempt_at ASC)
  WHERE status = 'PENDING';

CREATE INDEX IF NOT EXISTS ix_notify_delivery_org_created
  ON notify.delivery (org_id, created_at DESC);

DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'notify.channel',
    'notify.inbox_item',
    'notify.user_preference',
    'notify.delivery'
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

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA notify TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      notify.channel,
      notify.inbox_item,
      notify.user_preference,
      notify.delivery
    TO onto_tenant_rls;
  END IF;
END $$;
