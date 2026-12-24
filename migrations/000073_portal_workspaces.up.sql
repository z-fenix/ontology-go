-- Operational portal workspaces (Carbon-style role- and group-scoped app launchers)
-- with strict PostgreSQL 19 Row-Level Security and onto_tenant_rls grants.

CREATE TABLE IF NOT EXISTS oms.portal_workspace (
  id                   TEXT        PRIMARY KEY,
  org_id               TEXT        NOT NULL DEFAULT 'default',
  slug                 TEXT        NOT NULL,
  display_name         TEXT        NOT NULL,
  description          TEXT        NOT NULL DEFAULT '',
  icon                 TEXT        NOT NULL DEFAULT 'layout-grid',
  target_roles         TEXT[]      NOT NULL DEFAULT ARRAY[]::text[],
  target_groups        TEXT[]      NOT NULL DEFAULT ARRAY[]::text[],
  default_item         JSONB       NOT NULL DEFAULT '{}'::jsonb,
  pinned_apps          JSONB       NOT NULL DEFAULT '[]'::jsonb,
  pinned_reports       JSONB       NOT NULL DEFAULT '[]'::jsonb,
  pinned_agents        JSONB       NOT NULL DEFAULT '[]'::jsonb,
  show_inbox           BOOLEAN     NOT NULL DEFAULT true,
  allow_console_switch BOOLEAN     NOT NULL DEFAULT false,
  sort_order           INT         NOT NULL DEFAULT 0,
  updated_by           TEXT        NOT NULL DEFAULT '',
  created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  CONSTRAINT uq_oms_portal_workspace_org_slug UNIQUE (org_id, slug)
);

CREATE INDEX IF NOT EXISTS ix_oms_portal_workspace_org_sort
  ON oms.portal_workspace (org_id, sort_order ASC, updated_at DESC);

ALTER TABLE oms.portal_workspace ENABLE ROW LEVEL SECURITY;
ALTER TABLE oms.portal_workspace FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON oms.portal_workspace;
CREATE POLICY tenant_isolation ON oms.portal_workspace
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA oms TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON oms.portal_workspace TO onto_tenant_rls;
  END IF;
END $$;
