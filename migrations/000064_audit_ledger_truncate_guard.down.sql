DROP TRIGGER IF EXISTS trg_iam_audit_archive_receipt_no_delete ON iam.audit_archive_receipt;
DROP TRIGGER IF EXISTS trg_iam_audit_archive_receipt_no_truncate ON iam.audit_archive_receipt;
DROP TRIGGER IF EXISTS trg_iam_erasure_receipt_no_truncate ON iam.erasure_receipt;
DROP TRIGGER IF EXISTS trg_audit_read_log_no_truncate ON audit.read_log;
DROP TRIGGER IF EXISTS trg_iam_checkpoint_event_no_truncate ON iam.checkpoint_event;
DROP TRIGGER IF EXISTS trg_oms_secret_audit_no_truncate ON oms.secret_audit;
DROP TRIGGER IF EXISTS trg_iam_audit_log_no_truncate ON iam.audit_log;
DROP FUNCTION IF EXISTS audit.refuse_archive_receipt_delete();
DROP FUNCTION IF EXISTS audit.refuse_audit_truncate();
