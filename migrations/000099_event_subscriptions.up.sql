-- Governed real-time security-trimmed event subscriptions: virtual-partition leased cursors
-- and dead-letter queue with replay-time re-authorization and strict PostgreSQL 19 RLS.

CREATE SCHEMA IF NOT EXISTS edits;

CREATE TABLE IF NOT EXISTS edits.event_subscription_cursor (
  org_id            TEXT        NOT NULL DEFAULT 'default',
  ontology          TEXT        NOT NULL,
  subscription_name TEXT        NOT NULL,
  partition_id      INT         NOT NULL DEFAULT 0,
  last_outbox_id    BIGINT      NOT NULL DEFAULT 0,
  lease_owner       TEXT        NOT NULL DEFAULT '',
  lease_until       TIMESTAMPTZ,
  delivered_count   BIGINT      NOT NULL DEFAULT 0,
  dropped_count     BIGINT      NOT NULL DEFAULT 0,
  dlq_count         BIGINT      NOT NULL DEFAULT 0,
  last_error        TEXT        NOT NULL DEFAULT '',
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, ontology, subscription_name, partition_id)
);

CREATE INDEX IF NOT EXISTS ix_edits_event_sub_cursor_ont
  ON edits.event_subscription_cursor (org_id, ontology, subscription_name);

CREATE TABLE IF NOT EXISTS edits.event_subscription_dlq (
  id                BIGSERIAL   PRIMARY KEY,
  org_id            TEXT        NOT NULL DEFAULT 'default',
  ontology          TEXT        NOT NULL,
  subscription_name TEXT        NOT NULL,
  partition_id      INT         NOT NULL DEFAULT 0,
  outbox_id         BIGINT      NOT NULL,
  object_type       TEXT        NOT NULL,
  pk                TEXT        NOT NULL,
  principal_id      TEXT        NOT NULL,
  raw_event         JSONB       NOT NULL,
  attempts          INT         NOT NULL DEFAULT 1,
  status            TEXT        NOT NULL DEFAULT 'PENDING'
                    CHECK (status IN ('PENDING', 'REPLAY_REQUESTED', 'REPLAYED', 'DROPPED_UNAUTHORIZED', 'DISCARDED')),
  last_error        TEXT        NOT NULL DEFAULT '',
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  replayed_at       TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS ix_edits_event_sub_dlq_lookup
  ON edits.event_subscription_dlq (org_id, ontology, status, created_at DESC);

CREATE INDEX IF NOT EXISTS ix_edits_event_sub_dlq_sub
  ON edits.event_subscription_dlq (org_id, ontology, subscription_name, status);

ALTER TABLE edits.event_subscription_cursor ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.event_subscription_cursor FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.event_subscription_cursor;
CREATE POLICY tenant_isolation ON edits.event_subscription_cursor
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE edits.event_subscription_dlq ENABLE ROW LEVEL SECURITY;
ALTER TABLE edits.event_subscription_dlq FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON edits.event_subscription_dlq;
CREATE POLICY tenant_isolation ON edits.event_subscription_dlq
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA edits TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON edits.event_subscription_cursor TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON edits.event_subscription_dlq TO onto_tenant_rls;
    GRANT USAGE, SELECT ON SEQUENCE edits.event_subscription_dlq_id_seq TO onto_tenant_rls;
  END IF;
END $$;
