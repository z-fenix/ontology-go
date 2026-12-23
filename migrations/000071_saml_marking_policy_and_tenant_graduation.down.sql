DROP TRIGGER IF EXISTS trg_forbid_lifecycle_receipt_mutation ON iam.organization_lifecycle_receipt;
DROP FUNCTION IF EXISTS iam.forbid_lifecycle_receipt_mutation();

DROP TABLE IF EXISTS iam.organization_lifecycle_receipt;
DROP TABLE IF EXISTS iam.organization_quota;
DROP TABLE IF EXISTS iam.saml_consumed_assertion;

DROP INDEX IF EXISTS iam.ix_iam_identity_provider_domains;
ALTER TABLE iam.identity_provider
  DROP COLUMN IF EXISTS allowed_email_domains;

ALTER TABLE iam.identity_provider
  DROP CONSTRAINT IF EXISTS identity_provider_provider_type_check;
ALTER TABLE iam.identity_provider
  ADD CONSTRAINT identity_provider_provider_type_check
  CHECK (provider_type IN ('OIDC', 'GITHUB', 'WECOM', 'DINGTALK', 'FEISHU', 'LDAP'));

ALTER TABLE iam.organization
  DROP COLUMN IF EXISTS offboarded_at,
  DROP COLUMN IF EXISTS suspended_reason,
  DROP COLUMN IF EXISTS suspended_at;

ALTER TABLE iam.organization
  DROP CONSTRAINT IF EXISTS organization_status_check;
ALTER TABLE iam.organization
  ADD CONSTRAINT organization_status_check
  CHECK (status IN ('ACTIVE', 'DISABLED'));
