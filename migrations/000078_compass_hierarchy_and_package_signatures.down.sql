ALTER TABLE oms.package_install
  DROP COLUMN IF EXISTS signature_status,
  DROP COLUMN IF EXISTS signer_key_id,
  DROP COLUMN IF EXISTS signature_alg;

ALTER TABLE oms.package_release
  DROP COLUMN IF EXISTS signature_status,
  DROP COLUMN IF EXISTS signer_key_id,
  DROP COLUMN IF EXISTS signature_alg;

DROP INDEX IF EXISTS oms.ix_oms_project_org_parent;

ALTER TABLE oms.project
  DROP COLUMN IF EXISTS parent_id;
