-- A workflow run whose next step needs credentials of whoever started it, which the platform cannot issue when an
-- external identity provider signs users in. It goes on when they come back.
ALTER TABLE agent.workflow_run DROP CONSTRAINT IF EXISTS workflow_run_status_check;
ALTER TABLE agent.workflow_run ADD CONSTRAINT workflow_run_status_check
  CHECK (status IN ('RUNNING', 'WAITING_APPROVAL', 'WAITING_FOR_REQUESTER', 'SUCCEEDED', 'FAILED', 'CANCELLED'));
CREATE INDEX IF NOT EXISTS ix_agent_workflow_run_waiting_for_requester
  ON agent.workflow_run (org_id, triggered_by) WHERE status = 'WAITING_FOR_REQUESTER';
