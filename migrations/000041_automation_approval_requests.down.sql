DROP INDEX IF EXISTS edits.ux_edits_approval_request_key;
ALTER TABLE edits.approval_request
  DROP COLUMN IF EXISTS causal_depth,
  DROP COLUMN IF EXISTS request_key,
  DROP COLUMN IF EXISTS request_hash;

-- The older statuses have none for an open approval request.
DO $$
DECLARE
  tbl TEXT;
BEGIN
  FOREACH tbl IN ARRAY ARRAY['automate.run', 'automate.run_history'] LOOP
    EXECUTE format('ALTER TABLE %s NO FORCE ROW LEVEL SECURITY', tbl);
    EXECUTE format('UPDATE %s SET status = ''SKIPPED'' WHERE status = ''PENDING_APPROVAL''', tbl);
    EXECUTE format('ALTER TABLE %s FORCE ROW LEVEL SECURITY', tbl);
  END LOOP;
END $$;
ALTER TABLE automate.run DROP CONSTRAINT IF EXISTS run_status_check;
ALTER TABLE automate.run ADD CONSTRAINT run_status_check
  CHECK (status IN ('COMMITTED', 'PENDING', 'FAILED', 'SKIPPED'));
ALTER TABLE automate.run_history DROP CONSTRAINT IF EXISTS run_history_status_check;
ALTER TABLE automate.run_history ADD CONSTRAINT run_history_status_check
  CHECK (status IN ('SUCCEEDED', 'FAILED', 'SKIPPED', 'DRY_RUN'));
