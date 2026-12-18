-- Automations can ask for approval: a run may end with an open approval request, and the request remembers how long
-- the chain of automations behind it is and which call opened it, so that a repeated call does not open another.

ALTER TABLE automate.run DROP CONSTRAINT IF EXISTS run_status_check;
ALTER TABLE automate.run ADD CONSTRAINT run_status_check
  CHECK (status IN ('COMMITTED', 'PENDING', 'PENDING_APPROVAL', 'FAILED', 'SKIPPED'));
ALTER TABLE automate.run_history DROP CONSTRAINT IF EXISTS run_history_status_check;
ALTER TABLE automate.run_history ADD CONSTRAINT run_history_status_check
  CHECK (status IN ('SUCCEEDED', 'PENDING_APPROVAL', 'FAILED', 'SKIPPED', 'DRY_RUN'));

ALTER TABLE edits.approval_request
  ADD COLUMN IF NOT EXISTS causal_depth INT NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS request_key  TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS request_hash TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX IF NOT EXISTS ux_edits_approval_request_key
  ON edits.approval_request (org_id, ontology, action_type, (actor->>'ID'), request_key) WHERE request_key <> '';
