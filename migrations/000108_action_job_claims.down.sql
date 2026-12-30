ALTER TABLE edits.action_job
  DROP COLUMN IF EXISTS blocked_since,
  DROP COLUMN IF EXISTS lease_until,
  DROP COLUMN IF EXISTS claim_attempts,
  DROP COLUMN IF EXISTS claim_token;
