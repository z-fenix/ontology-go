-- Revert Enterprise Compliance Ops & SCIM 2.0 Directory Sync schema changes.

DROP TABLE IF EXISTS iam.scim_token;

DROP INDEX IF EXISTS iam.ux_iam_user_org_external_id;
ALTER TABLE iam."user"
  DROP COLUMN IF EXISTS external_id;

DROP TABLE IF EXISTS iam.audit_archive_receipt;

ALTER TABLE iam.audit_retention_policy
  DROP COLUMN IF EXISTS prune_after_archive,
  DROP COLUMN IF EXISTS archive_cron,
  DROP COLUMN IF EXISTS auto_archive_enabled;
