-- Stateless PostgreSQL-backed MCP resource subscriptions for multi-replica deployments,
-- Media Set S3 prefix watch cursors, and extraction/RAG PII redaction policy storage.
-- All tenant tables enforce PostgreSQL 19 row-level security (ENABLE + FORCE) scoped by app.current_org_id.

CREATE SCHEMA IF NOT EXISTS mcp;

CREATE TABLE IF NOT EXISTS mcp.resource_subscription (
  id               TEXT        PRIMARY KEY,
  org_id           TEXT        NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
  session_digest   TEXT        NOT NULL,
  principal_id     TEXT        NOT NULL,
  uri              TEXT        NOT NULL,
  resource_kind    TEXT        NOT NULL,
  ontology         TEXT        NOT NULL,
  object_type      TEXT        NOT NULL DEFAULT '',
  pk               TEXT        NOT NULL DEFAULT '',
  last_fingerprint TEXT        NOT NULL DEFAULT '',
  expires_at       TIMESTAMPTZ NOT NULL,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, session_digest, uri)
);

CREATE INDEX IF NOT EXISTS idx_mcp_resource_subscription_session
  ON mcp.resource_subscription (org_id, session_digest, expires_at DESC);

CREATE INDEX IF NOT EXISTS idx_mcp_resource_subscription_target
  ON mcp.resource_subscription (org_id, ontology, object_type, pk);

ALTER TABLE mcp.resource_subscription ENABLE ROW LEVEL SECURITY;
ALTER TABLE mcp.resource_subscription FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON mcp.resource_subscription;
CREATE POLICY tenant_isolation ON mcp.resource_subscription
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE media.media_set
  ADD COLUMN IF NOT EXISTS s3_watch         JSONB,
  ADD COLUMN IF NOT EXISTS redaction_policy JSONB;

CREATE TABLE IF NOT EXISTS media.s3_watch_cursor (
  id           TEXT        PRIMARY KEY,
  org_id       TEXT        NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
  ontology     TEXT        NOT NULL,
  media_set_id TEXT        NOT NULL REFERENCES media.media_set(id) ON DELETE CASCADE,
  object_key   TEXT        NOT NULL,
  etag         TEXT        NOT NULL DEFAULT '',
  byte_size    BIGINT      NOT NULL DEFAULT 0,
  document_id  TEXT        NOT NULL DEFAULT '',
  last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, media_set_id, object_key)
);

CREATE INDEX IF NOT EXISTS idx_media_s3_watch_cursor_lookup
  ON media.s3_watch_cursor (org_id, ontology, media_set_id, last_seen_at DESC);

ALTER TABLE media.s3_watch_cursor ENABLE ROW LEVEL SECURITY;
ALTER TABLE media.s3_watch_cursor FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON media.s3_watch_cursor;
CREATE POLICY tenant_isolation ON media.s3_watch_cursor
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA mcp TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON mcp.resource_subscription TO onto_tenant_rls;
    GRANT USAGE ON SCHEMA media TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON media.s3_watch_cursor TO onto_tenant_rls;
  END IF;
END $$;
