-- Ontology Package Marketplace installation records and Model Studio branch audit log.
-- Strictly multi-tenant with PostgreSQL Row-Level Security (RLS).

CREATE SCHEMA IF NOT EXISTS oms;

-- 1. Installed .ontopkg.tar.gz packages per tenant organization.
CREATE TABLE IF NOT EXISTS oms.package_install (
  id                TEXT PRIMARY KEY,
  org_id            TEXT NOT NULL DEFAULT 'default',
  package_name      TEXT NOT NULL,
  package_version   TEXT NOT NULL,
  source_ontology   TEXT NOT NULL DEFAULT '',
  target_ontology   TEXT NOT NULL,
  installed_version BIGINT NOT NULL DEFAULT 0,
  checksum_sha256   TEXT NOT NULL,
  manifest          JSONB NOT NULL DEFAULT '{}'::jsonb,
  bindings          JSONB NOT NULL DEFAULT '{}'::jsonb,
  installed_by      TEXT NOT NULL DEFAULT '',
  installed_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_oms_package_install_org
  ON oms.package_install (org_id, installed_at DESC);
CREATE INDEX IF NOT EXISTS ix_oms_package_install_target
  ON oms.package_install (org_id, target_ontology, package_name);

-- 2. Model Studio branch governance audit log (branch create/save/export/merge/close).
CREATE TABLE IF NOT EXISTS oms.studio_audit (
  id         BIGSERIAL PRIMARY KEY,
  org_id     TEXT NOT NULL DEFAULT 'default',
  ontology   TEXT NOT NULL,
  branch     TEXT NOT NULL,
  action     TEXT NOT NULL CHECK (action IN ('BRANCH_CREATE','BRANCH_SAVE','BRANCH_EXPORT','BRANCH_MERGE','BRANCH_CLOSE')),
  actor      TEXT NOT NULL DEFAULT '',
  summary    TEXT NOT NULL DEFAULT '',
  details    JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_oms_studio_audit_org_ont
  ON oms.studio_audit (org_id, ontology, created_at DESC);

-- 3. Enable & force PostgreSQL Row-Level Security on both tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'oms.package_install',
    'oms.studio_audit'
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

-- 4. Grant privileges to the non-superuser RLS role when present.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA oms TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA oms TO onto_tenant_rls;
    GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA oms TO onto_tenant_rls;
  END IF;
END $$;
