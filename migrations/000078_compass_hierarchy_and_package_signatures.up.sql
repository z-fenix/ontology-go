-- Compass multi-level folder hierarchy (max 8 levels, cycle-checked, monotonic CBAC markings inheritance)
-- and dual-profile digital signature metadata (ed25519 / sm2-sm3) for ontology packages.
-- All altered tables already enforce strict PostgreSQL 19 ENABLE/FORCE ROW LEVEL SECURITY with onto_tenant_rls grants.

ALTER TABLE oms.project
  ADD COLUMN IF NOT EXISTS parent_id TEXT REFERENCES oms.project(id) ON DELETE RESTRICT;

CREATE INDEX IF NOT EXISTS ix_oms_project_org_parent
  ON oms.project (org_id, parent_id);

ALTER TABLE oms.package_release
  ADD COLUMN IF NOT EXISTS signature_alg    TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS signer_key_id    TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS signature_status TEXT NOT NULL DEFAULT 'UNSIGNED';

ALTER TABLE oms.package_install
  ADD COLUMN IF NOT EXISTS signature_alg    TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS signer_key_id    TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS signature_status TEXT NOT NULL DEFAULT 'UNSIGNED';
