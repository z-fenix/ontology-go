DROP INDEX IF EXISTS oms.ix_oms_package_install_active;

ALTER TABLE oms.package_install
  DROP CONSTRAINT IF EXISTS ck_oms_package_install_status,
  DROP COLUMN IF EXISTS owned_assets,
  DROP COLUMN IF EXISTS resolved_dependencies,
  DROP COLUMN IF EXISTS previous_install_id,
  DROP COLUMN IF EXISTS status;

DROP TABLE IF EXISTS oms.package_release;
DROP TABLE IF EXISTS oms.sdk_application_release;
DROP TABLE IF EXISTS oms.sdk_application;
