DROP TRIGGER IF EXISTS trg_iam_erasure_receipt_immutable ON iam.erasure_receipt;
DROP TRIGGER IF EXISTS trg_audit_read_log_immutable ON audit.read_log;
DROP TRIGGER IF EXISTS trg_iam_checkpoint_event_immutable ON iam.checkpoint_event;
DROP TRIGGER IF EXISTS trg_oms_secret_audit_immutable ON oms.secret_audit;
DROP TRIGGER IF EXISTS trg_iam_audit_log_immutable ON iam.audit_log;
DROP FUNCTION IF EXISTS audit.enforce_audit_immutability();

DELETE FROM iam.checkpoint_policy WHERE id = 'ckp_default_data_erasure';

DROP TABLE IF EXISTS edits.erased_object;
DROP TABLE IF EXISTS iam.erasure_receipt;
DROP TABLE IF EXISTS iam.audit_retention_policy;
DROP TABLE IF EXISTS audit.read_log;
DROP SCHEMA IF EXISTS audit;

ALTER TABLE oms.secret_audit
  DROP COLUMN IF EXISTS entry_hash,
  DROP COLUMN IF EXISTS prev_hash;

ALTER TABLE iam.audit_log
  DROP COLUMN IF EXISTS entry_hash,
  DROP COLUMN IF EXISTS prev_hash;
