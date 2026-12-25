-- An audit SIEM sink names its secret only by a vault:// entry of the organization, and a webhook uses https only.
-- Sinks saved with anything else are disabled together with the reason, until an administrator corrects them. Their
-- cursors stay, so delivery then goes on where it stopped. A secret stored in plain text is removed for good; the name
-- of an environment variable stays, to show what has to be replaced.

ALTER TABLE iam.audit_siem_sink
  ADD COLUMN IF NOT EXISTS disabled_reason TEXT NOT NULL DEFAULT ''
    CHECK (disabled_reason IN ('', 'ENV_SECRET_REF', 'PLAINTEXT_SECRET_REMOVED', 'ENDPOINT_NOT_HTTPS'));

ALTER TABLE iam.audit_siem_sink NO FORCE ROW LEVEL SECURITY;
UPDATE iam.audit_siem_sink SET
  enabled = false,
  disabled_reason = CASE
    WHEN auth_secret_ref LIKE 'env://%' THEN 'ENV_SECRET_REF'
    WHEN auth_secret_ref <> '' AND auth_secret_ref NOT LIKE 'vault://%' THEN 'PLAINTEXT_SECRET_REMOVED'
    ELSE 'ENDPOINT_NOT_HTTPS'
  END,
  auth_secret_ref = CASE
    WHEN auth_secret_ref LIKE 'env://%' OR auth_secret_ref LIKE 'vault://%' THEN auth_secret_ref
    ELSE ''
  END,
  updated_at = now()
WHERE (auth_secret_ref <> '' AND auth_secret_ref NOT LIKE 'vault://%')
   OR (kind = 'WEBHOOK' AND endpoint !~* '^https://');
ALTER TABLE iam.audit_siem_sink FORCE ROW LEVEL SECURITY;

ALTER TABLE iam.audit_siem_sink
  DROP CONSTRAINT IF EXISTS ck_iam_audit_siem_sink_secret_ref,
  DROP CONSTRAINT IF EXISTS ck_iam_audit_siem_sink_https;
ALTER TABLE iam.audit_siem_sink
  ADD CONSTRAINT ck_iam_audit_siem_sink_secret_ref CHECK (
    auth_secret_ref = '' OR auth_secret_ref LIKE 'vault://%' OR (NOT enabled AND auth_secret_ref LIKE 'env://%')),
  ADD CONSTRAINT ck_iam_audit_siem_sink_https CHECK (
    kind <> 'WEBHOOK' OR NOT enabled OR endpoint ~* '^https://');
