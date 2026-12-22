DROP TABLE IF EXISTS agent.online_eval_result;
DROP TABLE IF EXISTS agent.online_eval_policy;
DROP TABLE IF EXISTS agent.security_event;

DROP INDEX IF EXISTS agent.ix_agent_workflow_run_temporal;
ALTER TABLE agent.workflow_run
  DROP COLUMN IF EXISTS temporal_run_id,
  DROP COLUMN IF EXISTS temporal_workflow_id,
  DROP COLUMN IF EXISTS execution_engine;

DROP INDEX IF EXISTS agent.ix_agent_session_agent_type;
ALTER TABLE agent.session
  DROP COLUMN IF EXISTS taint_reason,
  DROP COLUMN IF EXISTS tainted,
  DROP COLUMN IF EXISTS canary_token,
  DROP COLUMN IF EXISTS agent_version,
  DROP COLUMN IF EXISTS agent_type;
