-- Credentials removed from endpoints do not come back, and their sinks stay disabled. A sink with basic authentication
-- is disabled too, because the previous release would send its password as a bearer token.
ALTER TABLE iam.audit_siem_sink NO FORCE ROW LEVEL SECURITY;
UPDATE iam.audit_siem_sink SET enabled = false WHERE auth_type = 'BASIC';
UPDATE iam.audit_siem_sink SET disabled_reason = '' WHERE disabled_reason = 'ENDPOINT_CREDENTIALS_REMOVED';
ALTER TABLE iam.audit_siem_sink FORCE ROW LEVEL SECURITY;

ALTER TABLE iam.audit_siem_sink
  DROP CONSTRAINT IF EXISTS ck_iam_audit_siem_sink_endpoint_credentials,
  DROP CONSTRAINT IF EXISTS audit_siem_sink_disabled_reason_check,
  DROP COLUMN IF EXISTS auth_type;
ALTER TABLE iam.audit_siem_sink
  ADD CONSTRAINT audit_siem_sink_disabled_reason_check CHECK (disabled_reason IN
    ('', 'ENV_SECRET_REF', 'PLAINTEXT_SECRET_REMOVED', 'ENDPOINT_NOT_HTTPS'));
