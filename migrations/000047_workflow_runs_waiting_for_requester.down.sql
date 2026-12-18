DROP INDEX IF EXISTS agent.ix_agent_workflow_run_waiting_for_requester;
-- Before, such runs had failed and were retried by whoever started them.
ALTER TABLE agent.workflow_run NO FORCE ROW LEVEL SECURITY;
UPDATE agent.workflow_run SET
  status = 'FAILED',
  finished_at = now(),
  node_states = (SELECT jsonb_object_agg(key, CASE WHEN value->>'status' = 'WAITING_FOR_REQUESTER'
    THEN value || '{"status": "FAILED"}' ELSE value END) FROM jsonb_each(node_states))
WHERE status = 'WAITING_FOR_REQUESTER';
ALTER TABLE agent.workflow_run FORCE ROW LEVEL SECURITY;
ALTER TABLE agent.workflow_run DROP CONSTRAINT IF EXISTS workflow_run_status_check;
ALTER TABLE agent.workflow_run ADD CONSTRAINT workflow_run_status_check
  CHECK (status IN ('RUNNING', 'WAITING_APPROVAL', 'SUCCEEDED', 'FAILED', 'CANCELLED'));
