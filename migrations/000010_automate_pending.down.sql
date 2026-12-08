DELETE FROM automate.run WHERE status = 'PENDING';
ALTER TABLE automate.run DROP CONSTRAINT IF EXISTS run_status_check;
ALTER TABLE automate.run ADD CONSTRAINT run_status_check
  CHECK (status IN ('COMMITTED', 'FAILED', 'SKIPPED'));
