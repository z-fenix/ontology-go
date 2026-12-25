-- The sinks stay disabled, and secrets removed from them do not come back.
ALTER TABLE iam.audit_siem_sink
  DROP CONSTRAINT IF EXISTS ck_iam_audit_siem_sink_https,
  DROP CONSTRAINT IF EXISTS ck_iam_audit_siem_sink_secret_ref,
  DROP COLUMN IF EXISTS disabled_reason;
