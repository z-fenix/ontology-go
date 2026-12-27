-- Workshop zero-cache saved views & share ACLs with strict PostgreSQL 19 RLS
-- and onto_tenant_rls role grants.

CREATE SCHEMA IF NOT EXISTS query;

CREATE TABLE IF NOT EXISTS query.workshop_saved_view (
  id               TEXT        PRIMARY KEY,
  org_id           TEXT        NOT NULL DEFAULT 'default',
  ontology         TEXT        NOT NULL,
  app_name         TEXT        NOT NULL,
  page_id          TEXT        NOT NULL DEFAULT '',
  name             TEXT        NOT NULL,
  description      TEXT        NOT NULL DEFAULT '',
  visibility       TEXT        NOT NULL DEFAULT 'PRIVATE'
                               CHECK (visibility IN ('PRIVATE', 'SHARED', 'ORG')),
  owner_id         TEXT        NOT NULL,
  is_default       BOOLEAN     NOT NULL DEFAULT FALSE,
  ontology_version BIGINT      NOT NULL DEFAULT 0,
  state_json       JSONB       NOT NULL DEFAULT '{}'::jsonb,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_query_workshop_saved_view_app
  ON query.workshop_saved_view (org_id, ontology, app_name, page_id, updated_at DESC);

CREATE INDEX IF NOT EXISTS ix_query_workshop_saved_view_owner
  ON query.workshop_saved_view (org_id, ontology, owner_id);

CREATE TABLE IF NOT EXISTS query.workshop_saved_view_share (
  view_id      TEXT        NOT NULL REFERENCES query.workshop_saved_view(id) ON DELETE CASCADE,
  org_id       TEXT        NOT NULL DEFAULT 'default',
  grantee_kind TEXT        NOT NULL CHECK (grantee_kind IN ('USER', 'GROUP')),
  grantee_id   TEXT        NOT NULL,
  role         TEXT        NOT NULL DEFAULT 'VIEWER' CHECK (role IN ('VIEWER', 'EDITOR')),
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, view_id, grantee_kind, grantee_id)
);

CREATE INDEX IF NOT EXISTS ix_query_workshop_saved_view_share_grantee
  ON query.workshop_saved_view_share (org_id, grantee_kind, grantee_id);

ALTER TABLE query.workshop_saved_view ENABLE ROW LEVEL SECURITY;
ALTER TABLE query.workshop_saved_view FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON query.workshop_saved_view;
CREATE POLICY tenant_isolation ON query.workshop_saved_view
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE query.workshop_saved_view_share ENABLE ROW LEVEL SECURITY;
ALTER TABLE query.workshop_saved_view_share FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON query.workshop_saved_view_share;
CREATE POLICY tenant_isolation ON query.workshop_saved_view_share
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA query TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON query.workshop_saved_view TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON query.workshop_saved_view_share TO onto_tenant_rls;
  END IF;
END $$;
