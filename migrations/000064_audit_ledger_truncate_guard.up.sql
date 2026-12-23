-- The audit and compliance receipt ledgers cannot be emptied.
-- The triggers of migration 000051 inspect rows (BEFORE UPDATE OR DELETE), and TRUNCATE does not touch rows.
-- Unlike DELETE there is no way for the retention purge either: TRUNCATE would also drop records inside the >=180d retention floor.
-- Also forbid DELETE and TRUNCATE on iam.audit_archive_receipt (added in 000063) while allowing ARCHIVED -> PRUNED status updates.
CREATE OR REPLACE FUNCTION audit.refuse_audit_truncate()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
  RAISE EXCEPTION 'AUDIT_LOG_IMMUTABLE: truncating compliance ledger %.% is prohibited',
    TG_TABLE_SCHEMA, TG_TABLE_NAME USING ERRCODE = '55000';
END;
$$;

CREATE OR REPLACE FUNCTION audit.refuse_archive_receipt_delete()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
  RAISE EXCEPTION 'AUDIT_LOG_IMMUTABLE: deleting compliance receipt from %.% is prohibited',
    TG_TABLE_SCHEMA, TG_TABLE_NAME USING ERRCODE = '55000';
END;
$$;

DROP TRIGGER IF EXISTS trg_iam_audit_log_no_truncate ON iam.audit_log;
CREATE TRIGGER trg_iam_audit_log_no_truncate
  BEFORE TRUNCATE ON iam.audit_log
  FOR EACH STATEMENT EXECUTE FUNCTION audit.refuse_audit_truncate();

DROP TRIGGER IF EXISTS trg_oms_secret_audit_no_truncate ON oms.secret_audit;
CREATE TRIGGER trg_oms_secret_audit_no_truncate
  BEFORE TRUNCATE ON oms.secret_audit
  FOR EACH STATEMENT EXECUTE FUNCTION audit.refuse_audit_truncate();

DROP TRIGGER IF EXISTS trg_iam_checkpoint_event_no_truncate ON iam.checkpoint_event;
CREATE TRIGGER trg_iam_checkpoint_event_no_truncate
  BEFORE TRUNCATE ON iam.checkpoint_event
  FOR EACH STATEMENT EXECUTE FUNCTION audit.refuse_audit_truncate();

DROP TRIGGER IF EXISTS trg_audit_read_log_no_truncate ON audit.read_log;
CREATE TRIGGER trg_audit_read_log_no_truncate
  BEFORE TRUNCATE ON audit.read_log
  FOR EACH STATEMENT EXECUTE FUNCTION audit.refuse_audit_truncate();

DROP TRIGGER IF EXISTS trg_iam_erasure_receipt_no_truncate ON iam.erasure_receipt;
CREATE TRIGGER trg_iam_erasure_receipt_no_truncate
  BEFORE TRUNCATE ON iam.erasure_receipt
  FOR EACH STATEMENT EXECUTE FUNCTION audit.refuse_audit_truncate();

DROP TRIGGER IF EXISTS trg_iam_audit_archive_receipt_no_truncate ON iam.audit_archive_receipt;
CREATE TRIGGER trg_iam_audit_archive_receipt_no_truncate
  BEFORE TRUNCATE ON iam.audit_archive_receipt
  FOR EACH STATEMENT EXECUTE FUNCTION audit.refuse_audit_truncate();

DROP TRIGGER IF EXISTS trg_iam_audit_archive_receipt_no_delete ON iam.audit_archive_receipt;
CREATE TRIGGER trg_iam_audit_archive_receipt_no_delete
  BEFORE DELETE ON iam.audit_archive_receipt
  FOR EACH ROW EXECUTE FUNCTION audit.refuse_archive_receipt_delete();
