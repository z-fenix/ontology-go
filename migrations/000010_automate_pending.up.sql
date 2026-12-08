-- automate-service can now trigger write-back actions (it dispatches them to Temporal like
-- action-service). A run whose write-back is still in flight when the dispatch wait ends is
-- recorded as PENDING; its outcome is in edits.action_run (action_rid).
ALTER TABLE automate.run DROP CONSTRAINT IF EXISTS run_status_check;
ALTER TABLE automate.run ADD CONSTRAINT run_status_check
  CHECK (status IN ('COMMITTED', 'PENDING', 'FAILED', 'SKIPPED'));
