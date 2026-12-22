-- Extend agent.eval_suite to allow AGENT_TYPE targets and persist declarative LLM-as-a-Judge configuration.
ALTER TABLE agent.eval_suite
  DROP CONSTRAINT IF EXISTS eval_suite_target_kind_check;

ALTER TABLE agent.eval_suite
  ADD CONSTRAINT eval_suite_target_kind_check
  CHECK (target_kind IN ('AIP_LOGIC', 'AGENT_SESSION', 'AGENT_TYPE'));

ALTER TABLE agent.eval_suite
  ADD COLUMN IF NOT EXISTS llm_judge JSONB;
