-- An audit SIEM sink keeps the kind of its last failure and the HTTP status of the receiver, instead of what the receiver
-- answered. Errors saved so far may contain such an answer, so they are cleared; a sink that still fails records its
-- error again with the next attempt.
-- Syslog neither authenticates nor signs, so its sinks no longer hold a reference to a secret.

ALTER TABLE iam.audit_siem_sink
  ADD COLUMN IF NOT EXISTS last_error_kind TEXT NOT NULL DEFAULT ''
    CHECK (last_error_kind IN ('', 'EGRESS_DENIED', 'CONNECTION_FAILED', 'SECRET_UNAVAILABLE', 'SECRET_MALFORMED', 'AUTH_REJECTED', 'RECEIVER_ERROR')),
  ADD COLUMN IF NOT EXISTS last_error_status INTEGER NOT NULL DEFAULT 0;

ALTER TABLE iam.audit_siem_sink NO FORCE ROW LEVEL SECURITY;
UPDATE iam.audit_siem_sink SET last_error = '' WHERE last_error <> '';
UPDATE iam.audit_siem_sink SET auth_secret_ref = '' WHERE kind = 'SYSLOG_TLS' AND auth_secret_ref <> '';
ALTER TABLE iam.audit_siem_sink FORCE ROW LEVEL SECURITY;
