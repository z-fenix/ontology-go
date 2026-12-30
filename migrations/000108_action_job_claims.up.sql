-- A running bulk action job belongs to the worker that claimed it for as long as the worker renews its lease. When the
-- service stops, the lease runs out and another worker goes on with the job. A RUNNING job without a lease was started
-- by a service that did not know leases yet.
ALTER TABLE edits.action_job
  ADD COLUMN IF NOT EXISTS claim_token    BIGINT  NOT NULL DEFAULT 0, -- one more for every worker that claims the job
  ADD COLUMN IF NOT EXISTS claim_attempts INTEGER NOT NULL DEFAULT 0, -- claims since progress was last recorded
  ADD COLUMN IF NOT EXISTS lease_until    TIMESTAMPTZ,                -- nobody else may claim the job before
  ADD COLUMN IF NOT EXISTS blocked_since  TIMESTAMPTZ;                -- since when the job waits for its ontology
