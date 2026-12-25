-- Errors and references to secrets that were removed do not come back.
ALTER TABLE iam.audit_siem_sink
  DROP COLUMN IF EXISTS last_error_status,
  DROP COLUMN IF EXISTS last_error_kind;
