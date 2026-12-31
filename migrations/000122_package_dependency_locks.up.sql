-- Persistent cross-package asset ownership locks for atomic SemVer package installations.
-- Enforces unique ownership of every domain asset within a tenant target ontology so concurrent
-- multi-package installs cannot silently overwrite assets owned by another active package.

CREATE TABLE IF NOT EXISTS oms.package_asset_lock (
  org_id          TEXT        NOT NULL DEFAULT 'default',
  target_ontology TEXT        NOT NULL,
  asset_kind      TEXT        NOT NULL,
  asset_name      TEXT        NOT NULL,
  package_name    TEXT        NOT NULL,
  package_version TEXT        NOT NULL,
  install_id      TEXT        NOT NULL REFERENCES oms.package_install(id) ON DELETE CASCADE,
  locked_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, target_ontology, asset_kind, asset_name)
);

CREATE INDEX IF NOT EXISTS ix_oms_package_asset_lock_pkg
  ON oms.package_asset_lock (org_id, target_ontology, package_name);

CREATE INDEX IF NOT EXISTS ix_oms_package_asset_lock_install
  ON oms.package_asset_lock (org_id, install_id);

-- Backfill ownership locks from currently ACTIVE package installs so upgrades retain strict ownership guarantees.
INSERT INTO oms.package_asset_lock (
  org_id, target_ontology, asset_kind, asset_name, package_name, package_version, install_id, locked_at
)
SELECT
  pi.org_id,
  pi.target_ontology,
  kind_map.asset_kind,
  asset_val.name,
  pi.package_name,
  pi.package_version,
  pi.id,
  pi.installed_at
FROM oms.package_install pi
CROSS JOIN LATERAL (
  VALUES
    ('objectType',     pi.owned_assets -> 'objectTypes'),
    ('interface',      pi.owned_assets -> 'interfaces'),
    ('sharedProperty', pi.owned_assets -> 'sharedProperties'),
    ('linkType',       pi.owned_assets -> 'linkTypes'),
    ('actionType',     pi.owned_assets -> 'actionTypes'),
    ('functionType',   pi.owned_assets -> 'functionTypes'),
    ('objectView',     pi.owned_assets -> 'objectViews'),
    ('workshopApp',    pi.owned_assets -> 'workshopApps'),
    ('skillType',      pi.owned_assets -> 'skillTypes'),
    ('agentType',      pi.owned_assets -> 'agentTypes'),
    ('codeRule',       pi.owned_assets -> 'codeRules')
) AS kind_map(asset_kind, arr)
CROSS JOIN LATERAL jsonb_array_elements_text(
  CASE WHEN jsonb_typeof(kind_map.arr) = 'array' THEN kind_map.arr ELSE '[]'::jsonb END
) AS asset_val(name)
WHERE pi.status = 'ACTIVE'
  AND btrim(asset_val.name) <> ''
ON CONFLICT (org_id, target_ontology, asset_kind, asset_name) DO NOTHING;

ALTER TABLE oms.package_asset_lock ENABLE ROW LEVEL SECURITY;
ALTER TABLE oms.package_asset_lock FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON oms.package_asset_lock;
CREATE POLICY tenant_isolation ON oms.package_asset_lock
  USING (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'))
  WITH CHECK (org_id = COALESCE(NULLIF(current_setting('app.current_org_id', true), ''), 'default'));

DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'onto_tenant_rls') THEN
    GRANT USAGE ON SCHEMA oms TO onto_tenant_rls;
    GRANT SELECT, INSERT, UPDATE, DELETE ON oms.package_asset_lock TO onto_tenant_rls;
  END IF;
END $$;
