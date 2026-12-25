-- The endpoint of an audit SIEM sink no longer holds a user name and password, which every list returned. A receiver
-- with basic authentication gets them from a vault:// secret instead, when auth_type is BASIC.
-- Credentials are removed from saved endpoints for good. Only the sinks that really sent them are disabled, together
-- with the reason: a webhook with a secret sent that instead, and syslog has no use for them.

ALTER TABLE iam.audit_siem_sink
  ADD COLUMN IF NOT EXISTS auth_type TEXT NOT NULL DEFAULT 'BEARER'
    CHECK (auth_type IN ('BEARER', 'BASIC')),
  DROP CONSTRAINT IF EXISTS audit_siem_sink_disabled_reason_check;
ALTER TABLE iam.audit_siem_sink
  ADD CONSTRAINT audit_siem_sink_disabled_reason_check CHECK (disabled_reason IN
    ('', 'ENV_SECRET_REF', 'PLAINTEXT_SECRET_REMOVED', 'ENDPOINT_NOT_HTTPS', 'ENDPOINT_CREDENTIALS_REMOVED'));

ALTER TABLE iam.audit_siem_sink NO FORCE ROW LEVEL SECURITY;
UPDATE iam.audit_siem_sink SET
  enabled = false,
  disabled_reason = 'ENDPOINT_CREDENTIALS_REMOVED'
WHERE kind = 'WEBHOOK' AND auth_secret_ref = '' AND disabled_reason <> 'PLAINTEXT_SECRET_REMOVED'
  AND endpoint ~ '^(([a-zA-Z][a-zA-Z0-9+.-]*:)?//)?[^/?#]*@';
UPDATE iam.audit_siem_sink SET
  endpoint = regexp_replace(endpoint, '^(([a-zA-Z][a-zA-Z0-9+.-]*:)?//)?[^/?#]*@', '\1'),
  updated_at = now()
WHERE endpoint ~ '^(([a-zA-Z][a-zA-Z0-9+.-]*:)?//)?[^/?#]*@';
ALTER TABLE iam.audit_siem_sink FORCE ROW LEVEL SECURITY;

ALTER TABLE iam.audit_siem_sink
  DROP CONSTRAINT IF EXISTS ck_iam_audit_siem_sink_endpoint_credentials;
ALTER TABLE iam.audit_siem_sink
  ADD CONSTRAINT ck_iam_audit_siem_sink_endpoint_credentials CHECK (
    endpoint !~ '^(([a-zA-Z][a-zA-Z0-9+.-]*:)?//)?[^/?#]*@');
