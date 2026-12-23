-- Persisted Vertex graph views and ontology-bound live reports with sharing ACLs
-- (all tables enforce strict PostgreSQL 19 tenant RLS and grant onto_tenant_rls).

CREATE SCHEMA IF NOT EXISTS query;

-- 1. Persisted Vertex graph views (layout, node coordinates, edge filters, time-slice config).
CREATE TABLE IF NOT EXISTS query.vertex_graph_view (
  id           TEXT        PRIMARY KEY,
  org_id       TEXT        NOT NULL DEFAULT 'default',
  ontology     TEXT        NOT NULL,
  name         TEXT        NOT NULL,
  description  TEXT        NOT NULL DEFAULT '',
  tags         TEXT[]      NOT NULL DEFAULT ARRAY[]::text[],
  visibility   TEXT        NOT NULL DEFAULT 'PRIVATE'
               CHECK (visibility IN ('PRIVATE', 'SHARED', 'ORG')),
  state_json   JSONB       NOT NULL DEFAULT '{}'::jsonb,
  created_by   TEXT        NOT NULL,
  updated_by   TEXT        NOT NULL DEFAULT '',
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_query_vertex_graph_view_org_ont
  ON query.vertex_graph_view (org_id, ontology, updated_at DESC);

CREATE TABLE IF NOT EXISTS query.vertex_graph_view_share (
  view_id        TEXT        NOT NULL REFERENCES query.vertex_graph_view(id) ON DELETE CASCADE,
  org_id         TEXT        NOT NULL DEFAULT 'default',
  principal_kind TEXT        NOT NULL CHECK (principal_kind IN ('USER', 'GROUP')),
  principal_id   TEXT        NOT NULL,
  role           TEXT        NOT NULL CHECK (role IN ('VIEWER', 'EDITOR', 'OWNER')),
  granted_by     TEXT        NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (view_id, principal_kind, principal_id)
);
CREATE INDEX IF NOT EXISTS ix_query_vertex_graph_view_share_org
  ON query.vertex_graph_view_share (org_id, principal_kind, principal_id);

-- 2. Persisted ontology-bound live reports (declarative sections; never caches raw rows).
CREATE TABLE IF NOT EXISTS query.live_report (
  id            TEXT        PRIMARY KEY,
  org_id        TEXT        NOT NULL DEFAULT 'default',
  ontology      TEXT        NOT NULL,
  title         TEXT        NOT NULL,
  description   TEXT        NOT NULL DEFAULT '',
  tags          TEXT[]      NOT NULL DEFAULT ARRAY[]::text[],
  visibility    TEXT        NOT NULL DEFAULT 'PRIVATE'
                CHECK (visibility IN ('PRIVATE', 'SHARED', 'ORG')),
  sections_json JSONB       NOT NULL DEFAULT '[]'::jsonb,
  created_by    TEXT        NOT NULL,
  updated_by    TEXT        NOT NULL DEFAULT '',
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_query_live_report_org_ont
  ON query.live_report (org_id, ontology, updated_at DESC);

CREATE TABLE IF NOT EXISTS query.live_report_share (
  report_id      TEXT        NOT NULL REFERENCES query.live_report(id) ON DELETE CASCADE,
  org_id         TEXT        NOT NULL DEFAULT 'default',
  principal_kind TEXT        NOT NULL CHECK (principal_kind IN ('USER', 'GROUP')),
  principal_id   TEXT        NOT NULL,
  role           TEXT        NOT NULL CHECK (role IN ('VIEWER', 'EDITOR', 'OWNER')),
  granted_by     TEXT        NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (report_id, principal_kind, principal_id)
);
CREATE INDEX IF NOT EXISTS ix_query_live_report_share_org
  ON query.live_report_share (org_id, principal_kind, principal_id);

-- Enable & force strict PostgreSQL 19 Row-Level Security on all four tables.
ALTER TABLE query.vertex_graph_view ENABLE ROW LEVEL SECURITY;
ALTER TABLE query.vertex_graph_view FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON query.vertex_graph_view;
CREATE POLICY tenant_isolation ON query.vertex_graph_view
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE query.vertex_graph_view_share ENABLE ROW LEVEL SECURITY;
ALTER TABLE query.vertex_graph_view_share FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON query.vertex_graph_view_share;
CREATE POLICY tenant_isolation ON query.vertex_graph_view_share
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE query.live_report ENABLE ROW LEVEL SECURITY;
ALTER TABLE query.live_report FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON query.live_report;
CREATE POLICY tenant_isolation ON query.live_report
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

ALTER TABLE query.live_report_share ENABLE ROW LEVEL SECURITY;
ALTER TABLE query.live_report_share FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON query.live_report_share;
CREATE POLICY tenant_isolation ON query.live_report_share
  USING (org_id = current_setting('app.current_org_id', true))
  WITH CHECK (org_id = current_setting('app.current_org_id', true));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA query TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      query.vertex_graph_view,
      query.vertex_graph_view_share,
      query.live_report,
      query.live_report_share
    TO onto_tenant_rls;
  END IF;
END $$;
