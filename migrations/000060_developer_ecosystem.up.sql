-- Developer Ecosystem: per-application scoped SDKs, SDK release history,
-- tenant package release registry, and SemVer dependency / ownership lifecycle tracking.
-- All tables enforce strict PostgreSQL 19 Row-Level Security (RLS).

CREATE SCHEMA IF NOT EXISTS oms;

-- 1. Registered Developer SDK Applications scoped to an ontology resource subset.
CREATE TABLE IF NOT EXISTS oms.sdk_application (
  id                 TEXT        PRIMARY KEY,
  org_id             TEXT        NOT NULL DEFAULT 'default',
  ontology           TEXT        NOT NULL,
  api_name           TEXT        NOT NULL,
  display_name       TEXT        NOT NULL,
  description        TEXT        NOT NULL DEFAULT '',
  oauth_client_id    TEXT        NOT NULL DEFAULT '',
  object_types       TEXT[]      NOT NULL DEFAULT '{}',
  interfaces         TEXT[]      NOT NULL DEFAULT '{}',
  link_types         TEXT[]      NOT NULL DEFAULT '{}',
  action_types       TEXT[]      NOT NULL DEFAULT '{}',
  function_types     TEXT[]      NOT NULL DEFAULT '{}',
  latest_sdk_version TEXT        NOT NULL DEFAULT '0.1.0',
  created_by         TEXT        NOT NULL DEFAULT '',
  updated_by         TEXT        NOT NULL DEFAULT '',
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, ontology, api_name)
);

CREATE INDEX IF NOT EXISTS ix_oms_sdk_app_org_ont
  ON oms.sdk_application (org_id, ontology, updated_at DESC);

-- 2. Immutable SDK release snapshots tied to an application and ontology version.
CREATE TABLE IF NOT EXISTS oms.sdk_application_release (
  id               TEXT        PRIMARY KEY,
  org_id           TEXT        NOT NULL DEFAULT 'default',
  app_id           TEXT        NOT NULL REFERENCES oms.sdk_application(id) ON DELETE CASCADE,
  ontology         TEXT        NOT NULL,
  sdk_version      TEXT        NOT NULL,
  ontology_version BIGINT      NOT NULL DEFAULT 0,
  languages        TEXT[]      NOT NULL DEFAULT '{}',
  scope_snapshot   JSONB       NOT NULL DEFAULT '{}'::jsonb,
  checksum_sha256  TEXT        NOT NULL DEFAULT '',
  notes            TEXT        NOT NULL DEFAULT '',
  created_by       TEXT        NOT NULL DEFAULT '',
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, app_id, sdk_version)
);

CREATE INDEX IF NOT EXISTS ix_oms_sdk_release_app
  ON oms.sdk_application_release (org_id, app_id, created_at DESC);

-- 3. Immutable tenant-scoped Ontology Package releases (.ontopkg.tar.gz <= 32 MiB).
CREATE TABLE IF NOT EXISTS oms.package_release (
  id              TEXT        PRIMARY KEY,
  org_id          TEXT        NOT NULL DEFAULT 'default',
  package_name    TEXT        NOT NULL,
  package_version TEXT        NOT NULL,
  source_ontology TEXT        NOT NULL DEFAULT '',
  format_version  TEXT        NOT NULL DEFAULT '2',
  description     TEXT        NOT NULL DEFAULT '',
  checksum_sha256 TEXT        NOT NULL,
  archive_bytes   BYTEA       NOT NULL CHECK (octet_length(archive_bytes) <= 33554432),
  manifest        JSONB       NOT NULL DEFAULT '{}'::jsonb,
  dependencies    JSONB       NOT NULL DEFAULT '[]'::jsonb,
  owned_assets    JSONB       NOT NULL DEFAULT '{}'::jsonb,
  yanked          BOOLEAN     NOT NULL DEFAULT FALSE,
  published_by    TEXT        NOT NULL DEFAULT '',
  published_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (org_id, package_name, package_version)
);

CREATE INDEX IF NOT EXISTS ix_oms_package_release_org_name
  ON oms.package_release (org_id, package_name, published_at DESC);

-- 4. Upgrade oms.package_install to track lifecycle status, rollback chain, resolved deps, and asset ownership.
ALTER TABLE oms.package_install
  ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'ACTIVE',
  ADD COLUMN IF NOT EXISTS previous_install_id TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS resolved_dependencies JSONB NOT NULL DEFAULT '[]'::jsonb,
  ADD COLUMN IF NOT EXISTS owned_assets JSONB NOT NULL DEFAULT '{}'::jsonb;

DO $$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint WHERE conname = 'ck_oms_package_install_status'
  ) THEN
    ALTER TABLE oms.package_install
      ADD CONSTRAINT ck_oms_package_install_status
      CHECK (status IN ('ACTIVE', 'SUPERSEDED', 'ROLLED_BACK', 'UNINSTALLED'));
  END IF;
END $$;

CREATE INDEX IF NOT EXISTS ix_oms_package_install_active
  ON oms.package_install (org_id, target_ontology, status, package_name);

-- 5. Enable & force PostgreSQL 19 Row-Level Security on all new tables.
DO $$
DECLARE
  tbl TEXT;
  rls_tables TEXT[] := ARRAY[
    'oms.sdk_application',
    'oms.sdk_application_release',
    'oms.package_release'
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

-- 6. Grant table privileges to the non-superuser strict RLS role.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA oms TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON
      oms.sdk_application,
      oms.sdk_application_release,
      oms.package_release,
      oms.package_install
    TO onto_tenant_rls;
  END IF;
END $$;
