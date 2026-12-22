-- Persistent, shareable Quiver Analysis Boards stored in PostgreSQL with tenant RLS.
CREATE SCHEMA IF NOT EXISTS query;

CREATE TABLE IF NOT EXISTS query.quiver_board (
  id          TEXT        PRIMARY KEY,
  org_id      TEXT        NOT NULL DEFAULT 'default',
  ontology    TEXT        NOT NULL,
  name        TEXT        NOT NULL,
  description TEXT        NOT NULL DEFAULT '',
  tags        TEXT[]      NOT NULL DEFAULT '{}',
  visibility  TEXT        NOT NULL DEFAULT 'PRIVATE' CHECK (visibility IN ('PRIVATE', 'SHARED', 'ORG')),
  cards       JSONB       NOT NULL DEFAULT '[]'::jsonb,
  created_by  TEXT        NOT NULL,
  updated_by  TEXT        NOT NULL DEFAULT '',
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS ix_quiver_board_org_ont
  ON query.quiver_board (org_id, ontology, updated_at DESC);

CREATE INDEX IF NOT EXISTS ix_quiver_board_owner
  ON query.quiver_board (org_id, ontology, created_by);

CREATE TABLE IF NOT EXISTS query.quiver_board_share (
  id             BIGSERIAL   PRIMARY KEY,
  org_id         TEXT        NOT NULL DEFAULT 'default',
  board_id       TEXT        NOT NULL REFERENCES query.quiver_board(id) ON DELETE CASCADE,
  principal_kind TEXT        NOT NULL CHECK (principal_kind IN ('USER', 'GROUP')),
  principal_id   TEXT        NOT NULL,
  role           TEXT        NOT NULL CHECK (role IN ('VIEWER', 'EDITOR', 'OWNER')),
  granted_by     TEXT        NOT NULL DEFAULT '',
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, board_id, principal_kind, principal_id)
);

CREATE INDEX IF NOT EXISTS ix_quiver_board_share_principal
  ON query.quiver_board_share (org_id, principal_kind, principal_id);

DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'query.quiver_board',
    'query.quiver_board_share'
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
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      query.quiver_board,
      query.quiver_board_share
    TO onto_tenant_rls;
    GRANT USAGE, SELECT ON SEQUENCE query.quiver_board_share_id_seq TO onto_tenant_rls;
  END IF;
END $$;
